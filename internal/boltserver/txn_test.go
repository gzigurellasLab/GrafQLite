package boltserver

import (
	"fmt"
	"sync"
	"testing"
	"time"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// TestExplicitTransactionRollback verifies the BEGIN / ROLLBACK and BEGIN / COMMIT protocol paths: a write made inside a
// rolled-back transaction must not persist, while one that is committed must. This exercises msgBegin/msgRollback/
// msgCommit on top of the working-copy store (no executor change).
func TestExplicitTransactionRollback(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	countProbe := func() any {
		recs := runQuery(t, drv, `MATCH (n:RollbackProbe) RETURN count(n) AS c`, nil)
		return col(t, recs[0], "c")
	}

	// BEGIN + write, then ROLLBACK → nothing persisted.
	tx, err := sess.BeginTransaction()
	if err != nil {
		t.Fatalf("begin txn: %v", err)
	}
	res, err := tx.Run(`CREATE (:RollbackProbe {x: 1})`, nil)
	if err != nil {
		t.Fatalf("run in txn: %v", err)
	}
	if _, err := res.Consume(); err != nil {
		t.Fatalf("consume in txn: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	assertVal(t, countProbe(), int64(0))

	// BEGIN + write + COMMIT → persisted.
	tx2, err := sess.BeginTransaction()
	if err != nil {
		t.Fatalf("begin txn (commit): %v", err)
	}
	res2, err := tx2.Run(`CREATE (:RollbackProbe {x: 1})`, nil)
	if err != nil {
		t.Fatalf("run in txn (commit): %v", err)
	}
	if _, err := res2.Consume(); err != nil {
		t.Fatalf("consume in txn (commit): %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	assertVal(t, countProbe(), int64(1))

	sess.Close()
}

func TestTerminateExplicitTransactionOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	peer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer peer.Close()
	observer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer observer.Close()

	tx, err := peer.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if result, err := tx.Run("CREATE (:TerminateProbe {value: 1})", nil); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}

	result, err := observer.Run("SHOW TRANSACTIONS", nil)
	if err != nil {
		t.Fatal(err)
	}
	var transactionID string
	for result.Next() {
		if query, ok := result.Record().Get("currentQuery"); ok && query == "CREATE (:TerminateProbe {value: 1})" {
			value, ok := result.Record().Get("transactionId")
			if !ok {
				t.Fatal("SHOW TRANSACTIONS row has no transactionId")
			}
			transactionID, ok = value.(string)
			if !ok {
				t.Fatalf("transactionId type = %T", value)
			}
			break
		}
	}
	if err := result.Err(); err != nil {
		t.Fatal(err)
	}
	if transactionID == "" {
		t.Fatal("peer transaction was not visible in SHOW TRANSACTIONS")
	}
	terminated, err := observer.Run("TERMINATE TRANSACTION '"+transactionID+"'", nil)
	if err != nil {
		t.Fatal(err)
	}
	if record, err := terminated.Single(); err != nil {
		t.Fatal(err)
	} else if message, _ := record.Get("message"); message != "Transaction terminated." {
		t.Fatalf("termination message = %v", message)
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("terminated transaction committed successfully")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("termination commit error = %T %v", err, err)
	}
}

func TestTerminateRunningQueryOverBolt(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	peer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer peer.Close()
	observer := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	defer observer.Close()

	errCh := make(chan error, 1)
	go func() {
		result, err := peer.Run("RETURN range(1, 100000000) AS values", nil)
		if err == nil {
			_, err = result.Consume()
		}
		errCh <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	var transactionID string
	for transactionID == "" && time.Now().Before(deadline) {
		result, err := observer.Run("SHOW TRANSACTIONS", nil)
		if err != nil {
			t.Fatal(err)
		}
		for result.Next() {
			query, _ := result.Record().Get("currentQuery")
			if query == "RETURN range(1, 100000000) AS values" {
				value, _ := result.Record().Get("transactionId")
				transactionID, _ = value.(string)
				break
			}
		}
		if err := result.Err(); err != nil {
			t.Fatal(err)
		}
		if transactionID == "" {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if transactionID == "" {
		t.Fatal("running query was not visible in SHOW TRANSACTIONS")
	}
	termination, err := observer.Run("TERMINATE TRANSACTION $id", map[string]any{"id": transactionID})
	if err != nil {
		t.Fatal(err)
	}
	if record, err := termination.Single(); err != nil {
		t.Fatal(err)
	} else if message, _ := record.Get("message"); message != "Transaction terminated." {
		t.Fatalf("termination message = %v", message)
	}
	if err := <-errCh; err == nil {
		t.Fatal("running query completed after termination")
	} else if neoErr, ok := err.(*neo4j.Neo4jError); !ok || neoErr.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Fatalf("running query error = %T %v", err, err)
	}
}

// TestConcurrentSessions runs many goroutines, each with its own Bolt session issuing auto-commit writes concurrently, and
// verifies every write lands exactly once — proving the protocol layer is safe for multiple simultaneous sessions (the
// server serializes writers on the store's write mutex; readers observe MVCC snapshots).
func TestConcurrentSessions(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	const workers = 8
	const perWorker = 40 // distinct (g,k) nodes each → total workers*perWorker
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
			defer sess.Close()
			for k := 0; k < perWorker; k++ {
				res, err := sess.Run(`CREATE (:ConcProbe {g: $g, k: $k})`, map[string]any{"g": int64(g), "k": int64(k)})
				if err != nil {
					errCh <- fmt.Errorf("worker %d create %d: %w", g, k, err)
					return
				}
				if _, err := res.Consume(); err != nil {
					errCh <- fmt.Errorf("worker %d consume %d: %w", g, k, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Error(e)
	}

	recs := runQuery(t, drv, `MATCH (n:ConcProbe) RETURN count(n) AS c`, nil)
	assertVal(t, col(t, recs[0], "c"), int64(workers*perWorker))
}
