package main

import (
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// stop asks the server to stop, as systemd and Docker do, and returns a channel
// for its end.
func (p *testProcess) stop() <-chan error {
	p.t.Helper()
	if err := p.command.Process.Signal(syscall.SIGTERM); err != nil {
		p.t.Fatal(err)
	}
	command, ended := p.command, make(chan error, 1)
	p.command = nil
	p.t.Cleanup(func() { _ = command.Process.Kill() })
	go func() { ended <- command.Wait() }()
	return ended
}

func ends(t *testing.T, ended <-chan error, limit time.Duration) {
	t.Helper()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the server ended with %v", err)
		}
	case <-time.After(limit):
		t.Fatalf("the server still runs after %s", limit)
	}
}

func TestStopWaitsForTransactions(t *testing.T) {
	server := startAlone(t)
	server.waitFor("neo4j", "RETURN 1 AS n", int64(1))
	driver := connect(t, server, "neo4j", "secret-of-all")
	idle := driver.NewSession(t.Context(), neo4j.SessionConfig{})
	if _, err := idle.Run(t.Context(), "RETURN 1", nil); err != nil {
		t.Fatal(err)
	}
	_ = idle.Close(t.Context())
	session := driver.NewSession(t.Context(), neo4j.SessionConfig{})
	transaction, err := session.BeginTransaction(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transaction.Run(t.Context(), "CREATE (:Late)", nil); err != nil {
		t.Fatal(err)
	}
	ended := server.stop()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		client, err := net.Dial("tcp", "localhost:"+server.ports[0])
		if err != nil {
			break
		}
		_ = client.Close()
		if time.Now().After(deadline) {
			t.Fatal("the server still takes new clients")
		}
	}
	if _, err := transaction.Run(t.Context(), "CREATE (:Later)", nil); err != nil {
		t.Errorf("a transaction that was open: %v", err)
	}
	if err := transaction.Commit(t.Context()); err != nil {
		t.Errorf("its commit: %v", err)
	}
	ends(t, ended, 3*time.Second)
	server.start()
	server.waitFor("neo4j", "MATCH (n) RETURN count(n) AS n", int64(2))
}

func TestStopEndsLongTransactions(t *testing.T) {
	server := startAlone(t, "db.shutdown_transaction_end_timeout=300ms")
	server.waitFor("neo4j", "RETURN 1 AS n", int64(1))
	driver := connect(t, server, "neo4j", "secret-of-all")
	failed := make(chan error, 1)
	go func() {
		session := driver.NewSession(t.Context(), neo4j.SessionConfig{})
		result, err := session.Run(t.Context(), "UNWIND range(1, 1000000000000) AS x WITH x WHERE x < 0 RETURN count(x)", nil)
		if err == nil {
			_, err = result.Consume(t.Context())
		}
		failed <- err
	}()
	server.waitFor("neo4j", "SHOW TRANSACTIONS YIELD currentQuery WHERE currentQuery STARTS WITH 'UNWIND' RETURN count(*) AS n", int64(1))
	began := time.Now()
	ends(t, server.stop(), 5*time.Second)
	if waited := time.Since(began); waited < 300*time.Millisecond {
		t.Errorf("the server waited only %s", waited)
	}
	if err := <-failed; err == nil {
		t.Error("the query did not fail")
	}
}
