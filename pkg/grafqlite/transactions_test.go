package grafqlite_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func count(t *testing.T, database *grafqlite.DB, label string) any {
	t.Helper()
	return rowOf(t, database, "MATCH (n:"+label+") RETURN count(n)", nil)[0]
}

func TestTransactions(t *testing.T) {
	database := open(t)
	begin := func() *grafqlite.Tx {
		tx, err := database.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	run := func(tx *grafqlite.Tx, query string, params grafqlite.Params) [][]any {
		t.Helper()
		result, err := tx.QueryParams(query, params)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return result.Rows
	}

	tx := begin()
	run(tx, "CREATE (:A {on: $on})", grafqlite.Params{"on": grafqlite.DateOf(2024, 1, 2)})
	if got := run(tx, "MATCH (n:A) RETURN n.on", nil); !reflect.DeepEqual(got, [][]any{{grafqlite.DateOf(2024, 1, 2)}}) {
		t.Errorf("the transaction sees %v", got)
	}
	if got := count(t, database, "A"); got != int64(0) {
		t.Errorf("others see %v before the commit", got)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := count(t, database, "A"); got != int64(1) {
		t.Errorf("others see %v after the commit", got)
	}
	if _, err := tx.Query("RETURN 1"); err == nil {
		t.Error("a query runs after the commit")
	}
	if err := tx.Commit(); err == nil {
		t.Error("a second commit succeeds")
	}
	if err := tx.Rollback(); err != nil {
		t.Errorf("a rollback after the commit, as defer does: %v", err)
	}

	tx = begin()
	run(tx, "CREATE (:B)", nil)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := count(t, database, "B"); got != int64(0) {
		t.Errorf("%v nodes after the rollback", got)
	}

	// An error ends a transaction, as in Neo4j.
	tx = begin()
	run(tx, "CREATE (:C)", nil)
	if _, err := tx.Query("RETURN 1/0"); err == nil {
		t.Fatal("1/0 succeeds")
	}
	if _, err := tx.Query("RETURN 1"); err == nil {
		t.Error("a query runs after an error")
	}
	if err := tx.Commit(); err == nil {
		t.Error("a transaction with an error commits")
	}
	if got := count(t, database, "C"); got != int64(0) {
		t.Errorf("%v nodes of a transaction with an error", got)
	}

	// Schema commands belong to the transaction too.
	tx = begin()
	run(tx, "CREATE INDEX of_tx FOR (n:A) ON (n.on)", nil)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if result, err := database.Query("SHOW INDEXES YIELD name WHERE name = 'of_tx'"); err != nil || len(result.Rows) != 0 {
		t.Errorf("index after the rollback: %v %v", result.Rows, err)
	}
	for _, query := range []string{"CALL { CREATE (:D) } IN TRANSACTIONS", "FOO", "USE other RETURN 1"} {
		tx = begin()
		var got *grafqlite.Error
		if _, err := tx.Query(query); !errors.As(err, &got) || got.Code == "" {
			t.Errorf("%s: %v", query, err)
		}
		tx.Rollback()
	}
}

func TestTransactionRunsAgainAfterDeadlock(t *testing.T) {
	database := open(t)
	if _, err := database.Query("UNWIND [0, 1] AS i CREATE (:Counter {i: i, n: 0})"); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			for range 5 {
				if err := database.Transaction(context.Background(), func(tx *grafqlite.Tx) error {
					for i := range 2 {
						params := grafqlite.Params{"i": (worker + i) % 2}
						result, err := tx.QueryParams("MATCH (c:Counter {i: $i}) SET c.n = c.n RETURN c.n", params)
						if err != nil {
							return err
						}
						params["n"] = result.Rows[0][0].(int64) + 1
						if _, err := tx.QueryParams("MATCH (c:Counter {i: $i}) SET c.n = $n", params); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	group.Wait()
	if got := rowOf(t, database, "MATCH (c:Counter) RETURN collect(c.n)", nil)[0]; !reflect.DeepEqual(got, []any{int64(40), int64(40)}) {
		t.Errorf("40 increments give %v", got)
	}
	own := errors.New("own error")
	calls := 0
	err := database.Transaction(context.Background(), func(tx *grafqlite.Tx) error {
		calls++
		if _, err := tx.Query("CREATE (:E)"); err != nil {
			return err
		}
		return own
	})
	if err != own || calls != 1 || count(t, database, "E") != int64(0) {
		t.Errorf("error %v after %d calls", err, calls)
	}
	func() {
		defer func() { recover() }()
		database.Transaction(context.Background(), func(tx *grafqlite.Tx) error {
			tx.Query("MATCH (c:Counter) SET c.n = 0")
			panic("stop")
		})
	}()
	if _, err := database.Query("MATCH (c:Counter) SET c.n = 1"); err != nil {
		t.Errorf("after a panic: %v", err)
	}
}

func TestContextStopsQueries(t *testing.T) {
	database := open(t)
	const long = "UNWIND range(1, 100000) AS a UNWIND range(1, 100000) AS b RETURN sum(a * b)"
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := database.QueryContext(ctx, long, nil)
	var got *grafqlite.Error
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &got) || got.Code != "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration" {
		t.Errorf("time limit: %v", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	tx, err := database.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Query(long); !errors.Is(err, context.Canceled) || !errors.As(err, &got) || got.Code != "Neo.ClientError.Transaction.Terminated" {
		t.Errorf("cancelled: %v", err)
	}
	if err := tx.Commit(); err == nil {
		t.Error("a cancelled transaction commits")
	}
	if _, err := database.QueryContext(ctx, "CREATE (:F)", nil); !errors.Is(err, context.Canceled) || count(t, database, "F") != int64(0) {
		t.Errorf("a query of an ended context: %v", err)
	}
	holder, err := database.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if _, err := database.Query("CREATE (:G {n: 0})"); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Query("MATCH (n:G) SET n.n = 1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := database.QueryContext(ctx, "MATCH (n:G) SET n.n = 2", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a query that waits for a lock: %v", err)
	}
	if spent := time.Since(started); spent > 5*time.Second {
		t.Errorf("the queries end after %v", spent)
	}
}
