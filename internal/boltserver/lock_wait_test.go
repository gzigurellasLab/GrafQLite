package boltserver

import (
	"errors"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j/db"
)

// startedTransaction returns a transaction that has changed the node i.
func startedTransaction(t *testing.T, driver neo4j.Driver, i int, configurers ...func(*neo4j.TransactionConfig)) neo4j.Transaction {
	t.Helper()
	session := driver.NewSession(neo4j.SessionConfig{})
	t.Cleanup(func() { _ = session.Close() })
	transaction, err := session.BeginTransaction(configurers...)
	if err == nil {
		err = change(transaction, i)
	}
	if err != nil {
		t.Fatal(err)
	}
	return transaction
}

func change(transaction neo4j.Transaction, i int) error {
	result, err := transaction.Run(`MATCH (n:N {i: $i}) SET n.x = 1`, map[string]any{"i": i})
	if err == nil {
		_, err = result.Consume()
	}
	return err
}

func codeOf(err error) string {
	var failure *db.Neo4jError
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

func TestDeadlockEndsOneTransaction(t *testing.T) {
	address, stop := startServer(t)
	defer stop()
	driver := newDriver(t, address)
	defer driver.Close()
	runQuery(t, driver, `UNWIND [1, 2] AS i CREATE (:N {i: i})`, nil)
	first, second := startedTransaction(t, driver, 1), startedTransaction(t, driver, 2)
	done := make(chan error)
	go func() { done <- change(first, 2) }()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	err := change(second, 1)
	if codeOf(err) != "Neo.TransientError.Transaction.DeadlockDetected" || !neo4j.IsRetryable(err) || time.Since(start) > 5*time.Second {
		t.Fatalf("second transaction after %s: %v", time.Since(start), err)
	}
	if err := <-done; err != nil {
		t.Fatalf("first transaction: %v", err)
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestTimeLimitEndsWaitForLock(t *testing.T) {
	address, stop := startServer(t)
	defer stop()
	driver := newDriver(t, address)
	defer driver.Close()
	runQuery(t, driver, `UNWIND [1, 2] AS i CREATE (:N {i: i})`, nil)
	startedTransaction(t, driver, 1)
	err := change(startedTransaction(t, driver, 2, neo4j.WithTxTimeout(200*time.Millisecond)), 1)
	if codeOf(err) != "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration" {
		t.Fatalf("wait after the time limit: %v", err)
	}
}
