package db

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// statement runs a query in a transaction.
func statement(d *DB, transaction *WorkingTxn, query string) ([][]any, error) {
	parsed, err := cypher.Parse(query)
	if err != nil {
		return nil, err
	}
	result, err := d.RunWorking(transaction, parsed, query, cypher.Params{})
	if err != nil {
		return nil, err
	}
	return result.Rows, nil
}

// inTransaction runs queries in a transaction, again after a deadlock.
func inTransaction(d *DB, queries ...string) error {
	for {
		transaction := d.BeginWorking()
		var err error
		for _, query := range queries {
			if _, err = statement(d, transaction, query); err != nil {
				break
			}
		}
		if err == nil {
			err = d.CommitWorking(transaction)
		}
		d.ReleaseWorkingTxnLocks(transaction)
		if !errors.As(err, new(*DeadlockError)) {
			return err
		}
	}
}

// bothFormats runs a test on an empty database of each format.
func bothFormats(t *testing.T, test func(t *testing.T, d *DB)) {
	bothPaths(t, func(t *testing.T, path string) {
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		test(t, d)
	})
}

func bothPaths(t *testing.T, test func(t *testing.T, path string)) {
	t.Run("directory", func(t *testing.T) { test(t, filepath.Join(t.TempDir(), "test")) })
	t.Run("single file", func(t *testing.T) { test(t, filepath.Join(t.TempDir(), "test.gqlite")) })
}

// together calls work 15 times in each of 8 goroutines.
func together(t *testing.T, work func(i int) error) {
	t.Helper()
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			for i := range 15 {
				if err := work(worker*100 + i); err != nil {
					t.Error(err)
				}
			}
		})
	}
	group.Wait()
}

// Each query adds 1. None may write a value that it computed from an old one.
func TestNoUpdateIsLost(t *testing.T) {
	const c = "MATCH (c:C) "
	const lock = c + "SET c.locked = true"
	bothFormats(t, func(t *testing.T, d *DB) {
		for _, query := range []string{
			c + "SET c.n = c.n + 1",
			c + "SET c += {n: c.n + 1}",
			c + "SET c = {n: c.n + 1}",
			c + "SET c.n = coalesce(c.n, 0) + 1",
			c + "SET c.n = CASE WHEN c.n >= 0 THEN c.n + 1 ELSE 0 END",
			c + "WITH c, c.n AS n SET c.n = n + 1",
			c + "SET c.list = coalesce(c.list, []) + 1 SET c.n = size(c.list)",
			c + "FOREACH (x IN [1] | SET c.n = c.n + x)",
			c + "CALL (c) { SET c.n = c.n + 1 }",
			c + "CALL (c) { SET c.n = c.n + 1 } IN TRANSACTIONS",
			"MERGE (c:C) ON MATCH SET c.n = c.n + 1",
			"MATCH (a:A) MATCH (c:C) SET a.n = a.n - 1, c.n = c.n + 1",
			"MATCH (c:C)-[r:R]->() SET r.n = r.n + 1 WITH c, r.n AS n SET c.n = n",
		} {
			mustQuery(t, d, "MATCH (n) DETACH DELETE n")
			mustQuery(t, d, "CREATE (:A {n: 120}), (:C {n: 0})-[:R {n: 0}]->()")
			together(t, func(i int) error {
				if i%2 == 0 || strings.Contains(query, "IN TRANSACTIONS") {
					_, err := d.Query(query)
					return err
				}
				return inTransaction(d, lock, "MATCH (c:C) RETURN c.n", query)
			})
			if n := rowsOf(t, d, "MATCH (c:C) RETURN c.n")[0][0]; n != int64(120) {
				t.Errorf("120 times %s: %v", query, n)
			}
		}
		if n := rowsOf(t, d, "MATCH (n) RETURN count(n)")[0][0]; n != int64(3) {
			t.Errorf("%v nodes, want 3", n)
		}
	})
}

// A client reads the value and writes the next one, after a query that locks the
// node without changing it.
func TestLockedValueDoesNotChange(t *testing.T) {
	bothFormats(t, func(t *testing.T, d *DB) {
		for _, lock := range []string{"SET c.locked = true", "REMOVE c.locked", "SET c.n = c.n", "SET c:C", "REMOVE c:Other"} {
			mustQuery(t, d, "MATCH (c) DELETE c")
			mustQuery(t, d, "CREATE (:C {n: 0, locked: true})")
			together(t, func(int) error {
				transaction := d.BeginWorking()
				defer d.ReleaseWorkingTxnLocks(transaction)
				rows, err := statement(d, transaction, "MATCH (c:C) "+lock+" RETURN c.n")
				if err != nil {
					return err
				}
				if _, err := statement(d, transaction, fmt.Sprintf("MATCH (c:C) SET c.n = %d", rows[0][0].(int64)+1)); err != nil {
					return err
				}
				return d.CommitWorking(transaction)
			})
			if n := rowsOf(t, d, "MATCH (c:C) RETURN c.n")[0][0]; n != int64(120) {
				t.Errorf("120 times after %s: %v", lock, n)
			}
		}
	})
}

// A constraint holds whatever happens at the same time, and MERGE finds what
// another transaction creates.
func TestConstraintsHoldBetweenWrites(t *testing.T) {
	bothFormats(t, func(t *testing.T, d *DB) {
		mustQuery(t, d, "CREATE CONSTRAINT FOR (n:U) REQUIRE n.k IS UNIQUE")
		mustQuery(t, d, "UNWIND range(0, 7) AS i CREATE (:U {i: i})")
		constraint := func(err error) error {
			if failure := new(CommandError); errors.As(err, &failure) && failure.Code == constraintViolated {
				return nil
			}
			return err
		}
		together(t, func(i int) error {
			query := strings.NewReplacer("$i", string(rune('0'+i/100)), "$k", string(rune('a'+i%100))).Replace("MATCH (n:U {i: $i}) SET n.k = '$k'")
			if i%2 == 0 {
				_, err := d.Query(query)
				return constraint(err)
			}
			return constraint(inTransaction(d, query))
		})
		if counts := rowsOf(t, d, "MATCH (n:U) WHERE n.k IS NOT NULL RETURN count(n.k) - count(DISTINCT n.k)")[0][0]; counts != int64(0) {
			t.Errorf("%v values twice", counts)
		}
		together(t, func(i int) error {
			query := "MERGE (n:U {k: " + string(rune('0'+i%10)) + "}) ON CREATE SET n.n = 1 ON MATCH SET n.n = n.n + 1"
			if i%2 == 0 {
				_, err := d.Query(query)
				return err
			}
			return inTransaction(d, query)
		})
		if counts := rowsOf(t, d, "MATCH (n:U) WHERE n.n > 0 RETURN count(n), sum(n.n)")[0]; counts[0] != int64(10) || counts[1] != int64(120) {
			t.Errorf("nodes and matches of MERGE: %v", counts)
		}
	})
}

func TestIDsStayTrueAfterCommit(t *testing.T) {
	bothFormats(t, func(t *testing.T, d *DB) {
		mustQuery(t, d, "CREATE (:Hub)")
		var mutex sync.Mutex
		ids := map[any]any{}
		together(t, func(i int) error {
			const create = "MATCH (h:Hub) CREATE (h)-[r:R]->(n:N) SET r.n = id(n), n.r = id(r) RETURN id(n), id(r)"
			var rows [][]any
			if i%2 == 0 {
				result, err := d.Query(create)
				if err != nil {
					return err
				}
				rows = result.Rows
			} else {
				transaction := d.BeginWorking()
				defer d.ReleaseWorkingTxnLocks(transaction)
				var err error
				if rows, err = statement(d, transaction, create); err != nil {
					return err
				}
				if err := d.CommitWorking(transaction); err != nil {
					return err
				}
			}
			mutex.Lock()
			defer mutex.Unlock()
			ids[rows[0][0]] = rows[0][1]
			return nil
		})
		rows := rowsOf(t, d, "MATCH (h:Hub)-[r:R]->(n) RETURN id(n), id(r), r.n, n.r")
		if len(rows) != 120 || len(ids) != 120 {
			t.Fatalf("%d relationships, %d IDs", len(rows), len(ids))
		}
		for _, row := range rows {
			if ids[row[0]] != row[1] || row[2] != row[0] || row[3] != row[1] {
				t.Fatalf("node, relationship and what they say: %v, result: %v", row, ids[row[0]])
			}
		}
	})
}

// The second query runs while the first transaction is open, and ends after it.
func TestQueryWaitsForTransaction(t *testing.T) {
	const set = "MATCH (n:N {i: 1}) SET n.v = n.v + 1 RETURN n.v"
	const link = "MATCH (a:N {i: 1}), (b:N {i: 3}) MERGE (a)-[:Q]->(b)"
	const merge = "MERGE (n:U {k: 9}) ON CREATE SET n.v = 0 ON MATCH SET n.v = 1 RETURN n.v"
	for _, test := range []struct {
		first, second string
		want          any // of the second query, or an error
		check         string
		after         any
	}{
		{set, set, int64(2), "MATCH (n:N {i: 1}) RETURN n.v", int64(2)},
		{"MATCH (n:N {i: 1}) SET n.v = 5", "MATCH (n:N {i: 1}) WHERE n.v = 0 SET n.v = 9 RETURN n.v", nil, "MATCH (n:N {i: 1}) RETURN n.v", int64(5)},
		{"MATCH (n:N {i: 1}) SET n:A", "MATCH (n:N {i: 1}) SET n:B", nil, "MATCH (n:A:B) RETURN count(n)", int64(1)},
		{link, link, nil, "MATCH ()-[r:Q]->() RETURN count(r)", int64(1)},
		{"MATCH (n:N {i: 1}) DETACH DELETE n", set, nil, "MATCH (n:N) RETURN count(n)", int64(2)},
		{"MATCH (n:N {i: 1}) DETACH DELETE n", "MATCH (n:N {i: 1}) DETACH DELETE n", nil, "MATCH (n:N) RETURN count(n)", int64(2)},
		{"MATCH (n:N {i: 1}) DETACH DELETE n", link, nil, "MATCH ()-[r]->() RETURN count(r)", int64(0)},
		{"MATCH (a:N {i: 1}), (b:N {i: 3}) CREATE (a)-[:Q]->(b)", "MATCH (n:N {i: 1}) DETACH DELETE n", nil, "MATCH ()-[r]->() RETURN count(r)", int64(0)},
		{merge, merge, int64(1), "MATCH (n:U {k: 9}) RETURN count(n)", int64(1)},
		{"CREATE (:U {k: 9})", "CREATE (:U {k: 9})", constraintViolated, "MATCH (n:U {k: 9}) RETURN count(n)", int64(1)},
		{"MATCH (n:U {k: 1}) DELETE n", "CREATE (:U {k: 1, new: true}) RETURN 1", int64(1), "MATCH (n:U {k: 1}) RETURN n.new", true},
	} {
		for _, own := range []bool{false, true} {
			d := openTestDB(t)
			mustQuery(t, d, "CREATE CONSTRAINT FOR (n:U) REQUIRE n.k IS UNIQUE")
			mustQuery(t, d, "CREATE (:N {i: 1, v: 0})-[:R]->(:N {i: 2}), (:N {i: 3}), (:U {k: 1})")
			first := d.BeginWorking()
			if _, err := statement(d, first, test.first); err != nil {
				t.Fatal(err)
			}
			var got any
			done := make(chan struct{})
			go func() {
				defer close(done)
				var rows [][]any
				var err error
				if own {
					second := d.BeginWorking()
					defer d.ReleaseWorkingTxnLocks(second)
					if rows, err = statement(d, second, test.second); err == nil {
						err = d.CommitWorking(second)
					}
				} else if result, failure := d.Query(test.second); failure == nil {
					rows = result.Rows
				} else {
					err = failure
				}
				if failure := new(CommandError); errors.As(err, &failure) {
					got = failure.Code
				} else if err != nil {
					got = err
				} else if len(rows) != 0 {
					got = rows[0][0]
				}
			}()
			select {
			case <-done:
				t.Errorf("%s does not wait for %s", test.second, test.first)
			case <-time.After(30 * time.Millisecond):
			}
			if err := d.CommitWorking(first); err != nil {
				t.Errorf("%s: %v", test.first, err)
			}
			<-done
			if got != test.want {
				t.Errorf("%s after %s = %v, want %v", test.second, test.first, got, test.want)
			}
			if after := rowsOf(t, d, test.check)[0][0]; after != test.after {
				t.Errorf("%s after %s: %s = %v, want %v", test.second, test.first, test.check, after, test.after)
			}
		}
	}
}

// A transaction reads what others commit, next to its own changes.
func TestTransactionReadsCommittedData(t *testing.T) {
	bothFormats(t, func(t *testing.T, d *DB) {
		mustQuery(t, d, "CREATE (:N {i: 1, v: 0}), (:N {i: 2, v: 0})")
		transaction := d.BeginWorking()
		read := func(want ...int64) {
			t.Helper()
			rows, err := statement(d, transaction, "MATCH (n:N) RETURN count(n), sum(n.v)")
			if err != nil || rows[0][0] != want[0] || rows[0][1] != want[1] {
				t.Fatalf("got %v, %v, want %v", rows, err, want)
			}
		}
		read(2, 0)
		mustQuery(t, d, "MATCH (n:N {i: 1}) SET n.v = 5")
		read(2, 5)
		if _, err := statement(d, transaction, "MATCH (n:N {i: 2}) SET n.v = 10 CREATE (:N {v: 100})"); err != nil {
			t.Fatal(err)
		}
		mustQuery(t, d, "CREATE (:N {v: 1000})")
		read(4, 1115)
		if err := d.CommitWorking(transaction); err != nil {
			t.Fatal(err)
		}
		if rows := rowsOf(t, d, "MATCH (n:N) RETURN count(n), sum(n.v)"); rows[0][1] != int64(1115) {
			t.Fatal(rows)
		}
	})
}

// A transaction that has not locked its changes cannot overwrite others.
func TestCommitWithoutLocksFindsConflict(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE (:N {v: 0})")
	transaction := d.BeginWorking()
	if err := transaction.Work.SetNodeProp(0, "v", int64(1)); err != nil {
		t.Fatal(err)
	}
	mustQuery(t, d, "MATCH (n:N) SET n.v = 5")
	if err := d.CommitWorking(transaction); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("commit = %v, want a conflict", err)
	}
}
