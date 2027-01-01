package boltserver

import (
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// countingProxy passes connections on to a server.
type countingProxy struct {
	address string

	mu       sync.Mutex
	accepted int
	open     map[net.Conn]bool
}

func newCountingProxy(t *testing.T, target string) *countingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxy := &countingProxy{address: listener.Addr().String(), open: map[net.Conn]bool{}}
	t.Cleanup(func() { _ = listener.Close(); proxy.cut() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			proxy.mu.Lock()
			proxy.accepted++
			proxy.open[client] = true
			proxy.mu.Unlock()
			go func() {
				_, _ = io.Copy(server, client)
				_ = server.Close()
				proxy.mu.Lock()
				delete(proxy.open, client)
				proxy.mu.Unlock()
			}()
			go func() {
				_, _ = io.Copy(client, server)
				_ = client.Close()
			}()
		}
	}()
	return proxy
}

func (p *countingProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for client := range p.open {
		_ = client.Close()
	}
}

func (p *countingProxy) counts() (accepted, open int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted, len(p.open)
}

func TestConnectionsOfRemoteAliasesAreReused(t *testing.T) {
	connect, run := compositeServerWithDrivers(t)
	proxy := newCountingProxy(t, connect("neo4j").Target().Host)
	at := `AT 'bolt://` + proxy.address + `' USER neo4j PASSWORD `
	for _, name := range []string{"far", "films.far"} {
		if got := run("system", `CREATE ALIAS `+name+` FOR DATABASE old `+at+`'password' DRIVER {ssl_enforced: false}`); got != "" {
			t.Fatal(got)
		}
	}
	for range 5 {
		for _, query := range []string{"RETURN 1 AS x", "BEGIN RETURN 1 AS x"} {
			if got := run("far", query); got != "1" {
				t.Fatal(got)
			}
		}
	}
	if accepted, open := proxy.counts(); accepted != 1 || open != 1 {
		t.Errorf("10 queries: %d connections, %d open", accepted, open)
	}
	if got := run("films", "UNWIND range(1, 20) AS x CALL (x) { USE films.far RETURN x AS y } RETURN sum(y)"); got != "210" {
		t.Error(got)
	}
	if accepted, _ := proxy.counts(); accepted > 2 {
		t.Errorf("20 subqueries: %d connections", accepted)
	}

	// The other server has started again.
	proxy.cut()
	if got := run("far", "RETURN 1 AS x"); got != "1" {
		t.Errorf("after the loss of the connection: %s", got)
	}

	// Another password needs another login.
	if got := run("system", `ALTER ALIAS far SET DATABASE TARGET old `+at+`'wrong-password'`); got != "" {
		t.Fatal(got)
	}
	if got := run("far", "RETURN 1 AS x"); !strings.Contains(got, "Neo4jError") {
		t.Errorf("wrong password: %s", got)
	}
}

func TestClosedServerLeavesNoRemoteConnections(t *testing.T) {
	target, _ := compositeServerWithDrivers(t)
	proxy := newCountingProxy(t, target("neo4j").Target().Host)
	t.Run("server", func(t *testing.T) {
		_, run := compositeServerWithDrivers(t)
		run("system", `CREATE ALIAS far FOR DATABASE old AT 'bolt://`+proxy.address+`' USER neo4j PASSWORD 'password' DRIVER {ssl_enforced: false}`)
		if got := run("far", "RETURN 1 AS x"); got != "1" {
			t.Fatal(got)
		}
	})
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, open := proxy.counts(); open == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("a connection is still open")
		}
	}
}
