package db

import (
	"errors"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

func (d *DB) Begin() *Snapshot {
	snap, g := d.ds.Snapshot()
	return &Snapshot{g: g, ts: snap}
}

// GraphSnapshot returns an isolated mutable copy of the latest committed graph.
// It is intended for preflight analysis that must evaluate query semantics
// without publishing changes to the database.
func (d *DB) GraphSnapshot() *graph.Graph {
	_, snapshot := d.ds.Snapshot()
	return graph.Clone(snapshot)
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
	Before        *graph.Graph // committed snapshot at begin — the diff baseline
	Work          *graph.Graph // mutable working copy statements execute against
	BaseLSN       uint64       // LSN the eventual commit is validated against
	StartedAt     time.Time    // fixed transaction clock for Cypher temporal functions
	lockOwner     uint64
	transactionID string
	schema        *workingSchema // private schema, after the first schema command
	usedSchema    bool
	usedWrite     bool
	origin        transactionOrigin // of its last query
	memory        *cypher.TransactionMemory
}

// BeginWorking captures an MVCC snapshot of the current committed state and returns a private working copy for it. Run
// Cypher statements against txn.Work (via cypher.ExecParams) to accumulate changes; publish them with CommitWorking or drop
// the txn to roll back.
func (d *DB) BeginWorking(transactionIDs ...string) *WorkingTxn {
	snap, before := d.ds.Snapshot()
	owner := newWriteLockOwner()
	transactionID := TransactionID(d.databaseName, "", owner)
	if len(transactionIDs) > 0 && transactionIDs[0] != "" {
		transactionID = transactionIDs[0]
	}
	work := graph.Clone(before)
	work.AllowLateDeletes()
	return &WorkingTxn{Before: before, Work: work, BaseLSN: snap, StartedAt: time.Now(), lockOwner: owner, transactionID: transactionID, memory: cypher.NewTransactionMemory(&d.memory), origin: transactionOrigin{started: time.Now()}}
}

// CommitWorking commits the changes of a transaction. After an error the caller
// should treat the transaction as rolled back.
func (d *DB) CommitWorking(txn *WorkingTxn) error {
	defer d.ReleaseWorkingTxnLocks(txn)
	d.accessMu.RLock()
	defer d.accessMu.RUnlock()
	return d.commitWorkingWithAccessHeld(txn)
}

// writer returns the writer of the transaction.
func (txn *WorkingTxn) writer(wait lockWait) writer {
	return writer{owner: txn.lockOwner, transactionID: txn.transactionID, wait: wait, origin: txn.origin}
}

// LockWorkingTxnWrites locks what the transaction has changed.
func (d *DB) LockWorkingTxnWrites(txn *WorkingTxn) error {
	d.known.add(storage.DiffGraphs(txn.Before, txn.Work))
	_, err := d.lockChanges(txn.writer(waitForLocks(nil)), txn.Before, txn.Work)
	return err
}

// ReleaseWorkingTxnLocks is for the end of a transaction, also without a commit.
func (d *DB) ReleaseWorkingTxnLocks(txn *WorkingTxn) {
	if txn != nil {
		txn.memory.Release()
	}
	if txn != nil && txn.lockOwner != 0 && d.writeLocks != nil {
		d.writeLocks.release(txn.lockOwner)
	}
}

// commitWorkingWithAccessHeld publishes a write while its caller holds
// accessMu.RLock, either directly or for the duration of a surrounding query.
func (d *DB) commitWorkingWithAccessHeld(txn *WorkingTxn) error {
	if txn.schema != nil {
		return d.commitSchema(txn.schema) // such a transaction has no writes
	}
	if len(storage.DiffGraphs(txn.Before, txn.Work)) == 0 {
		return nil
	}
	if d.readOnly.Load() {
		return errReadOnly
	}
	w := txn.writer(d.waitWithAccess(nil))
	err := d.publish(&w, txn.BaseLSN, txn.Before, txn.Work)
	if errors.Is(err, storage.ErrStale) && d.changedElsewhere(txn.BaseLSN) {
		return ErrLeaderChanged
	}
	return err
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
	d         *DB
	level     IsolationLevel
	pin       *Snapshot // pinned view, populated only under SnapshotIsolation
	startedAt time.Time
}

// OpenTxn starts a read transaction at the given isolation level. Under SnapshotIsolation it captures the current
// committed version immediately; under ReadCommitted each statement captures its own fresh snapshot on execution.
func (d *DB) OpenTxn(level IsolationLevel) *Txn {
	t := &Txn{d: d, level: level, startedAt: time.Now()}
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
	return cypher.ExecParams(snap.g, q, withTransactionTime(p, t.startedAt))
}

// withTransactionTime gives each explicit transaction one immutable temporal
// clock without mutating the caller's parameter map. The reserved value is
// always supplied by the transaction, never trusted from user parameters.
func withTransactionTime(params cypher.Params, startedAt time.Time) cypher.Params {
	result := make(cypher.Params, len(params)+1)
	for key, value := range params {
		result[key] = value
	}
	result[cypher.TransactionTimeParam] = startedAt
	return result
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
