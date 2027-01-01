package db

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

func limited(t *testing.T, settings ...string) {
	t.Helper()
	for _, setting := range settings {
		if err := cypher.SetAtStartup(setting); err != nil {
			t.Fatal(err)
		}
		name, _, _ := strings.Cut(setting, "=")
		t.Cleanup(func() { _ = cypher.SetAtStartup(name + "=0B") })
	}
}

func needsTooMuch(t *testing.T, err error, setting string) {
	t.Helper()
	if !errors.As(err, new(*memlimit.Error)) || !strings.Contains(err.Error(), setting) {
		t.Errorf("got %v, want an error about %s", err, setting)
	}
}

func TestMemoryOfOneTransaction(t *testing.T) {
	limited(t, "db.memory.transaction.max=10m")
	d := openTestDB(t)
	mustQuery(t, d, "UNWIND range(1, 1000) AS i CREATE (:P {i: i})")
	for _, query := range []string{
		"UNWIND range(1, 1000000) AS i RETURN size(collect(i))",
		"UNWIND range(1, 1000000) AS i RETURN i",
		"UNWIND range(1, 1000000) AS i WITH collect(i) AS list RETURN size(list)",
		"UNWIND range(1, 100000) AS i CREATE (:M {i: i})",
		"UNWIND range(1, 100) AS i CREATE (:M {i: reduce(s = 'x', k IN range(1, 18) | s + s)})",
		"MATCH (a:P), (b:P) WITH a, b ORDER BY a.i + b.i RETURN a.i",
		"MATCH (a:P), (b:P) RETURN a, b",
		"CALL () { UNWIND range(1, 1000000) AS i RETURN i } RETURN i",
	} {
		_, err := d.Query(query)
		if err == nil {
			t.Errorf("%s: no error", query)
			continue
		}
		needsTooMuch(t, err, "db.memory.transaction.max")
	}
	for _, query := range []string{
		"UNWIND range(1, 1000000) AS i RETURN count(i)",
		"UNWIND range(1, 1000) AS i CREATE (:M {i: i})",
		"UNWIND range(1, 50) AS x CALL () { UNWIND range(1, 5000) AS i RETURN count(i) AS n } RETURN sum(n)",
		"UNWIND range(1, 60000) AS i CALL (i) { CREATE (:M {i: i}) } IN TRANSACTIONS OF 1000 ROWS",
	} {
		if _, err := d.Query(query); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	if used := cypher.MemoryOfTransactions(); used != 0 {
		t.Errorf("%d bytes are still in use", used)
	}
}

func TestMemoryOfAllTransactions(t *testing.T) {
	const create = "UNWIND range(1, 50000) AS i CREATE (:M {i: i})"
	for _, setting := range []string{"db.memory.transaction.total.max", "dbms.memory.transaction.total.max"} {
		t.Run(setting, func(t *testing.T) {
			limited(t, setting+"=21m")
			d := openTestDB(t)
			run := func(txn *WorkingTxn) error {
				query, err := cypher.Parse(create)
				must(t, err)
				_, err = d.RunWorking(txn, query, create, cypher.Params{})
				return err
			}
			first, second := d.BeginWorking(), d.BeginWorking()
			must(t, run(first))
			must(t, run(second))
			third := d.BeginWorking()
			needsTooMuch(t, run(third), setting)
			d.ReleaseWorkingTxnLocks(third)
			d.ReleaseWorkingTxnLocks(second)
			must(t, run(first)) // in the place of the second
			must(t, d.CommitWorking(first))
			if used := cypher.MemoryOfTransactions(); used != 0 {
				t.Errorf("%d bytes are still in use", used)
			}
		})
	}
}
