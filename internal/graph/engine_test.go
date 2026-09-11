package graph

import "testing"

// Compile-time proof that the in-memory backend satisfies both abstraction contracts, so a regression that drops a method
// from InMemoryStorage or memTxn fails to build rather than surfacing at runtime.
var (
	_ StorageEngine = (*InMemoryStorage)(nil)
	_ StorageTxn    = (*memTxn)(nil)
)

// TestTxRollbackRestoresState verifies that a rolled-back transaction leaves the engine exactly as it was before Begin:
// writes made through the txn are visible immediately (read-your-writes) but discarded on Rollback.
func TestTxRollbackRestoresState(t *testing.T) {
	e := NewInMemory()

	tx := e.Begin()
	if _, err := tx.AddNode([]string{"A"}, Properties{}); err != nil {
		t.Fatalf("AddNode in txn: %v", err)
	}
	if n := e.NodeCount(); n != 1 {
		t.Fatalf("txn should observe its own write; NodeCount=%d, want 1", n)
	}

	tx.Rollback()
	if n := e.NodeCount(); n != 0 {
		t.Fatalf("after Rollback NodeCount=%d, want 0 (write must be discarded)", n)
	}
	if ids := e.AllNodeIDs(); len(ids) != 0 {
		t.Fatalf("after Rollback AllNodeIDs=%v, want empty", ids)
	}
}

// TestTxCommitKeepsState verifies that a committed transaction's writes persist on the engine.
func TestTxCommitKeepsState(t *testing.T) {
	e := NewInMemory()

	tx := e.Begin()
	id, err := tx.AddNode([]string{"A"}, Properties{"x": int64(7)})
	if err != nil {
		t.Fatalf("AddNode in txn: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	if n := e.NodeCount(); n != 1 {
		t.Fatalf("after Commit NodeCount=%d, want 1", n)
	}
	n := e.GetNode(id)
	if n == nil || n.Props["x"] != int64(7) {
		t.Fatalf("committed node missing or wrong props: %+v", n)
	}
}
