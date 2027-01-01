package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// Clients move money between accounts and write receipts while servers are
// killed or frozen. No confirmed receipt is lost, none is there twice, a client
// always sees its last one, and the accounts always have the same sum.
func TestClientsWhileServersFail(t *testing.T) {
	const accounts, sum = 10, int64(1000)
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3")
	for _, server := range servers {
		server.start()
	}
	servers[0].waitFor("system", "SHOW DATABASE neo4j YIELD currentPrimariesCount RETURN DISTINCT currentPrimariesCount", int64(3))
	servers[0].run("neo4j", "neo4j", fmt.Sprintf(`UNWIND range(1, %d) AS id MERGE (:Account {id: id, amount: 100})`, accounts))

	stop := make(chan struct{})
	var clients sync.WaitGroup
	var mutex sync.Mutex
	var confirmed []int64
	for client := range 4 {
		clients.Go(func() {
			ctx := context.Background()
			driver, err := neo4j.NewDriverWithContext("neo4j://localhost:"+servers[client%3].ports[0], neo4j.BasicAuth("neo4j", "secret-of-all", ""),
				func(c *neo4j.Config) {
					c.SocketConnectTimeout = 2 * time.Second
					c.ConnectionAcquisitionTimeout = 3 * time.Second
					c.AddressResolver = func(neo4j.ServerAddress) (all []neo4j.ServerAddress) {
						for _, server := range servers {
							all = append(all, neo4j.NewServerAddress("localhost", server.ports[0]))
						}
						return all
					}
				})
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = driver.Close(ctx) }()
			var bookmarks neo4j.Bookmarks
			last := int64(-1)
			for number := int64(client); ; number += 4 {
				select {
				case <-stop:
					return
				default:
				}
				found, amount, marks, err := moveMoney(ctx, driver, bookmarks, number, last)
				if amount != 0 && amount != sum {
					t.Errorf("the accounts have %d", amount)
				}
				if amount != 0 && last >= 0 && !found {
					t.Errorf("client %d does not see its receipt %d", client, last)
				}
				if err != nil {
					time.Sleep(20 * time.Millisecond)
					continue
				}
				last, bookmarks = number, marks
				mutex.Lock()
				confirmed = append(confirmed, number)
				mutex.Unlock()
			}
		})
	}
	confirmedSoFar := func() int {
		mutex.Lock()
		defer mutex.Unlock()
		return len(confirmed)
	}
	// The clients go on after each failure.
	goOn := func(after string) {
		before := confirmedSoFar()
		for deadline := time.Now().Add(30 * time.Second); confirmedSoFar() < before+20; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				close(stop)
				t.Fatalf("the clients do not go on after %s", after)
			}
		}
	}
	random := rand.New(rand.NewPCG(1, 2))
	goOn("the start")
	for round := range 9 {
		server := servers[random.IntN(3)]
		switch round % 3 {
		case 0:
			server.kill()
			goOn("the loss of one server")
			server.start()
		case 1:
			if err := server.command.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			goOn("a server that does not answer")
			if err := server.command.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
		case 2:
			for _, server := range servers {
				server.kill()
			}
			for _, server := range servers {
				server.start()
			}
		}
		goOn("the return of the servers")
	}
	close(stop)
	clients.Wait()

	slices.Sort(confirmed)
	list := strings.ReplaceAll(fmt.Sprint(confirmed), " ", ",")
	for _, server := range servers {
		server.waitFor("neo4j", fmt.Sprintf(`MATCH (r:Receipt) WHERE r.number IN %s RETURN count(r) + 1000000 * count(DISTINCT r.number)`, list), int64(len(confirmed))*1000001)
		server.waitFor("neo4j", `MATCH (a:Account) RETURN sum(a.amount)`, sum)
	}
	var copies []string
	for _, server := range servers {
		copies = append(copies, fmt.Sprint(server.run("bolt", "neo4j", `MATCH (r:Receipt) RETURN r.number ORDER BY r.number`),
			server.run("bolt", "neo4j", `MATCH (a:Account) RETURN a.amount ORDER BY a.id`)))
	}
	if copies[0] != copies[1] || copies[1] != copies[2] {
		t.Error("the servers have different data")
	}
	t.Logf("%d confirmed transactions", len(confirmed))
}

// moveMoney writes a receipt and moves one unit, in one transaction. It returns
// whether the last receipt is there, and the sum of the accounts.
func moveMoney(ctx context.Context, driver neo4j.DriverWithContext, bookmarks neo4j.Bookmarks, number, last int64) (found bool, amount int64, after neo4j.Bookmarks, err error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "neo4j", Bookmarks: bookmarks})
	defer func() { _ = session.Close(ctx) }()
	tx, err := session.BeginTransaction(ctx)
	if err != nil {
		return false, 0, nil, err
	}
	defer func() { _ = tx.Close(ctx) }()
	result, err := tx.Run(ctx, `MATCH (a:Account) WITH sum(a.amount) AS amount RETURN amount, EXISTS { (:Receipt {number: $last}) } AS found`, map[string]any{"last": last})
	if err != nil {
		return false, 0, nil, err
	}
	record, err := result.Single(ctx)
	if err != nil {
		return false, 0, nil, err
	}
	amount, found = record.Values[0].(int64), record.Values[1].(bool)
	result, err = tx.Run(ctx, `MATCH (from:Account {id: $number % 10 + 1}), (to:Account {id: $number / 10 % 10 + 1})
		SET from.amount = from.amount - 1 SET to.amount = to.amount + 1
		CREATE (:Receipt {number: $number})`, map[string]any{"number": number})
	if err == nil {
		_, err = result.Consume(ctx)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	return found, amount, session.LastBookmarks(), err
}
