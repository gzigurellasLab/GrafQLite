package boltserver

import (
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/metrics"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// The manual has each metric, in the order of the names.
func TestMetricsAreDocumented(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	manual, err := os.ReadFile("../../docs/metrics.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	all := append(NewServer(database, "test").Metrics(), reachMetrics(0, 0)...)
	for _, metric := range memberMetrics(&db.RaftMember{}, false) {
		metric.Name = "database.neo4j." + metric.Name
		all = append(all, metric)
	}
	for _, metric := range all {
		section, name := "database", strings.TrimPrefix(metric.Name, "database.neo4j.")
		if name == metric.Name {
			if section, name, _ = strings.Cut(metric.Name, "."); section != "dbms" {
				continue // those of the system database are the same
			}
		}
		meaning := strings.ToLower(metric.Help[:1]) + strings.TrimSuffix(metric.Help[1:], ".")
		kind := map[metrics.Kind]string{metrics.Gauge: "gauge", metrics.Counter: "counter", metrics.Histogram: "histogram"}[metric.Kind]
		rows[section] = append(rows[section], fmt.Sprintf("| `%s` | %s | %s |", name, kind, meaning))
	}
	for section, title := range map[string]string{"dbms": "\n## Metrics of the server\n", "database": "\n## Metrics of a database\n"} {
		_, text, _ := strings.Cut(string(manual), title)
		text, _, _ = strings.Cut(text, "\n## ")
		documented := slices.DeleteFunc(strings.Split(text, "\n"), func(line string) bool { return !strings.HasPrefix(line, "| `") })
		slices.Sort(rows[section])
		if !slices.Equal(documented, rows[section]) {
			t.Errorf("the table of docs/metrics.md is not\n%s", strings.Join(rows[section], "\n"))
		}
	}
}

func TestEndsOfTransactionsAreCounted(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "test")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = listener.Close(); _ = database.Close() }()
	driver := newDriver(t, "bolt://"+listener.Addr().String())
	defer func() { _ = driver.Close() }()
	session := driver.NewSession(neo4j.SessionConfig{})
	defer func() { _ = session.Close() }()
	slow := `UNWIND range(1, 100000000) AS i RETURN sum(i)`
	if _, err := neo4j.Collect(session.Run(slow, nil, neo4j.WithTxTimeout(50*time.Millisecond))); err == nil {
		t.Error("the time has no limit")
	}
	transaction, err := session.BeginTransaction(neo4j.WithTxTimeout(50 * time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = transaction.Run(`CREATE ()`, nil); err == nil {
		_, err = neo4j.Collect(transaction.Run(slow, nil))
	}
	if err == nil {
		t.Error("the time has no limit")
	}
	_ = transaction.Close()
	a := server.transactions.of("neo4j")
	deadline := time.Now().Add(5 * time.Second)
	for {
		a.mu.Lock()
		active, rolledBack, terminated, failed := a.active, a.rolledBack, a.terminated, a.failed
		a.mu.Unlock()
		if active == 0 && rolledBack == [2]int{1, 1} && terminated == rolledBack && failed == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d active, %v rolled back, %v terminated, %d failed queries", active, rolledBack, terminated, failed)
		}
		time.Sleep(10 * time.Millisecond)
	}
	transactionOf := a.begin()
	transactionOf.end(false, deadlockCode)
	transactionOf.end(false, deadlockCode)
	if a.deadlocked != 1 || a.active != 0 {
		t.Errorf("%d deadlocks, %d active", a.deadlocked, a.active)
	}
}
