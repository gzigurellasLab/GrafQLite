package boltserver

import (
	"fmt"
	"sync"
	"testing"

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
