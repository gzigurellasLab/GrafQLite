package db

import (
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/storage"
)

func (d *DB) Begin() *Snapshot {
	snap, g := d.ds.Snapshot()
	return &Snapshot{g: g, ts: snap}
}

// Snapshot is a point-in-time, read-only view of committed data for MVCC reads. It holds an immutable graph
// reference and the commit LSN at which it was taken; concurrent writes after capture do not affect it.
type Snapshot struct {
	g  *graph.Graph
	ts uint64 // commit LSN observed when the snapshot was taken
}

// CommitID returns the commit (LSN) this snapshot reflects — its MVCC version for isolation bookkeeping.
func (s *Snapshot) CommitID() uint64 { return s.ts }

// WorkingTxn is a mutable working copy of the committed graph backing an explicit transaction. Statements run against
// Work so they observe each other's writes; Before and BaseLSN are captured atomically at begin so the accumulated
// mutations can later be diffed and published atomically (commit) or simply dropped (rollback). This mirrors Neo4j's
// explicit-transaction model on top of the MVCC store.
type WorkingTxn struct {
	Before  *graph.Graph // committed snapshot at begin — the diff baseline
	Work    *graph.Graph // mutable working copy statements execute against
	BaseLSN uint64       // LSN the eventual commit is validated against
}

// BeginWorking captures an MVCC snapshot of the current committed state and returns a private working copy for it. Run
// Cypher statements against txn.Work (via cypher.ExecParams) to accumulate changes; publish them with CommitWorking or drop
// the txn to roll back.
func (d *DB) BeginWorking() *WorkingTxn {
	snap, before := d.ds.Snapshot()
	return &WorkingTxn{Before: before, Work: graph.Clone(before), BaseLSN: snap}
}

// CommitWorking atomically publishes the mutations observed between txn.Before and txn.Work by diffing them and committing
// against txn.BaseLSN. It returns an error (e.g. a write conflict) if the store rejects the commit; on error the caller
// should treat the transaction as rolled back.
func (d *DB) CommitWorking(txn *WorkingTxn) error {
	if err := d.ensureWritable(); err != nil {
		return err
	}
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	if err := validateConstraints(txn.Work, d.constraints); err != nil {
		return err
	}
	return d.ds.CommitTx(txn.BaseLSN, storage.DiffGraphs(txn.Before, txn.Work))
}

type IsolationLevel int

const (
	// ReadCommitted captures a fresh MVCC snapshot at the start of every statement, so later statements observe
	// commits that land between them — Cypher/Neo4j per-statement read semantics.
	ReadCommitted IsolationLevel = iota
	// SnapshotIsolation pins the MVCC version captured when the transaction opened and serves every statement from
	// that single immutable view: reads are internally consistent and phantom-free for the life of the txn.
	SnapshotIsolation
)

func (l IsolationLevel) String() string {
	switch l {
	case ReadCommitted:
		return "READ_COMMITTED"
	default:
		return "SNAPSHOT"
	}
}

// Txn is a read-only transaction honoring an isolation level over the MVCC store. It never mutates shared state,
// so it is safe for concurrent use; mutating statements are issued through DB.Query and commit optimistically.
type Txn struct {
	d     *DB
	level IsolationLevel
	pin   *Snapshot // pinned view, populated only under SnapshotIsolation
}

// OpenTxn starts a read transaction at the given isolation level. Under SnapshotIsolation it captures the current
// committed version immediately; under ReadCommitted each statement captures its own fresh snapshot on execution.
func (d *DB) OpenTxn(level IsolationLevel) *Txn {
	t := &Txn{d: d, level: level}
	if level == SnapshotIsolation {
		t.pin = d.Begin() // pin the version now; all statements read from it
	}
	return t
}

// Query executes a read statement within the transaction under its isolation level and returns the result.
func (t *Txn) Query(src string, p cypher.Params) (*cypher.Result, error) {
	q, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	snap := t.pin    // SnapshotIsolation: reuse the pinned view...
	if snap == nil { // ReadCommitted: capture a fresh snapshot for this statement
		snap = t.d.Begin()
	}
	return cypher.ExecParams(snap.g, q, p)
}

// CommitID reports the MVCC version this transaction reads from — the pinned version under SnapshotIsolation, or
// 0 under ReadCommitted (which has no single fixed version). Useful for asserting isolation behavior.
func (t *Txn) CommitID() uint64 {
	if t.pin != nil {
		return t.pin.CommitID()
	}
	return 0
}

// Close ends the transaction. Snapshots are immutable and need no cleanup; this mirrors a typical transaction
// lifecycle so callers can signal intent. It always succeeds.
func (t *Txn) Close() error { return nil }
