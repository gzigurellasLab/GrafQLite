package db

import (
	"testing"
)

func countP(t *testing.T, d *DB) int64 {
	t.Helper()
	res, err := d.Query(`MATCH (n:P) RETURN count(*) AS c`)
	if err != nil {
		t.Fatalf("count query: %v", err)
	}
	c, ok := res.Rows[0][0].(int64)
	if !ok {
		t.Fatalf("unexpected count row %+v", res.Rows)
	}
	return c
}

// TestSnapshotIsolationTxn verifies that a Snapshot-isolated transaction pins its version: writes committed after
// the txn opened are invisible, and repeated reads within the txn stay consistent (phantom-free).
func TestSnapshotIsolationTxn(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	for range 3 { // seed three nodes
		if _, err := d.Query(`CREATE (:P)`); err != nil {
			t.Fatal(err)
		}
	}

	txn := d.OpenTxn(SnapshotIsolation)
	defer txn.Close() //nolint:errcheck
	if got := countIn(t, txn); got != 3 {
		t.Fatalf("snapshot txn sees %d nodes, want 3", got)
	}
	pinned := txn.CommitID()
	if pinned == 0 {
		t.Fatal("snapshot txn should pin a nonzero commit version")
	}

	// A write lands after the txn opened: invisible to the pinned view.
	if _, err := d.Query(`CREATE (:P)`); err != nil {
		t.Fatal(err)
	}
	if got := countIn(t, txn); got != 3 { // still 3 — phantom-free and consistent across statements
		t.Fatalf("snapshot txn changed to %d after a later write (want frozen at 3)", got)
	}
	if got := countP(t, d); got != 4 { // fresh reads see the new node
		t.Fatalf("fresh read should see 4 nodes, saw %d", got)
	}
	if txn.CommitID() != pinned {
		t.Fatal("snapshot txn version must remain fixed for its lifetime")
	}
}

// TestReadCommittedTxn verifies that a Read-Committed transaction re-snapshots per statement: a second statement
// observes commits that landed after the first.
func TestReadCommittedTxn(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	for range 3 { // seed three nodes
		if _, err := d.Query(`CREATE (:P)`); err != nil {
			t.Fatal(err)
		}
	}

	txn := d.OpenTxn(ReadCommitted)
	defer txn.Close() //nolint:errcheck
	if got := countIn(t, txn); got != 3 {
		t.Fatalf("read-committed txn first read sees %d nodes, want 3", got)
	}
	if txn.CommitID() != 0 {
		t.Fatal("read-committed txn should not pin a single version")
	}

	// A write lands between the two statements of the same transaction.
	if _, err := d.Query(`CREATE (:P)`); err != nil {
		t.Fatal(err)
	}
	if got := countIn(t, txn); got != 4 { // second statement re-snapshots and sees it
		t.Fatalf("read-committed txn second read should see 4 nodes (fresh snapshot), saw %d", got)
	}
}

func countIn(t *testing.T, txn *Txn) int64 {
	t.Helper()
	res, err := txn.Query(`MATCH (n:P) RETURN count(*) AS c`, nil)
	if err != nil {
		t.Fatalf("txn count query: %v", err)
	}
	c, ok := res.Rows[0][0].(int64)
	if !ok {
		t.Fatalf("unexpected txn count row %+v", res.Rows)
	}
	return c
}
