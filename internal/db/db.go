// Package db provides the top-level database facade: a durable store (snapshot plus write-ahead log)
// and a Cypher query entry point. Read queries observe the committed in-memory cache under a shared
// lock; mutating queries run on a clone, append their delta to the WAL (fsynced), then swap the
// validated result into place — so writes are durable across crashes without re-serializing the whole
// graph per statement.
package db

import (
	"errors"

	"fmt"
	"graphdb/internal/cypher"
	"graphdb/internal/graph"
	"graphdb/internal/storage"
	"os"
)

const walSegmentBytes int64 = 1 << 20 // rotate WAL segments at ~1 MiB

// DB is a graph database backed by a durable snapshot + write-ahead log. Reads take an MVCC snapshot of the
// committed version (an atomic pointer load) and run against it without blocking, so many readers proceed
// concurrently. Writers are serialized on wmu: each builds its result on a clone, appends the delta to the
// WAL, then atomically publishes the new committed version — giving writers linearizability and readers
// snapshot isolation.
type DB struct {
	ds *storage.DurableStore
}

// Open opens (or creates) the database rooted at path, backed by the default in-memory storage engine.
func Open(path string) (*DB, error) { return openWith(path, nil) }

// OpenWith opens (or creates) the database rooted at path and lets the caller choose which StorageEngine backs it. A nil
// newEngine uses the default in-memory engine; pass a factory returning another graph.StorageEngine (for example a
// disk-backed one) to select that backend without changing any query API. This is how the manager injects its chosen
// storage implementation.
func OpenWith(path string, newEngine func() graph.StorageEngine) (*DB, error) {
	return openWith(path, newEngine)
}

func openWith(path string, newEngine func() graph.StorageEngine) (*DB, error) {
	ds, err := storage.OpenDurableWith(path, walSegmentBytes, newEngine)
	if err != nil {
		return nil, err
	}
	return &DB{ds: ds}, nil
}

// Path returns the database root directory.
func (d *DB) Path() string { return d.ds.Path() }

// Close releases the underlying store handle.
func (d *DB) Close() error { return d.ds.Close() }

// Stats summarizes the database from a lock-free MVCC snapshot: counts, distinct labels, and relationship
// types.
func (d *DB) Stats() Stats {
	g := d.ds.Graph()
	return Stats{Nodes: g.NodeCount(), Relationships: g.RelCount(), Labels: g.Labels(), Types: g.Types()}
}

// Stats is a point-in-time summary of database contents.
type Stats struct {
	Nodes         int      `json:"nodes"`
	Relationships int      `json:"relationships"`
	Labels        []string `json:"labels"`
	Types         []string `json:"types"`
}

// Query parses and executes a Cypher statement. Mutating statements are committed durably; read
// statements observe the committed graph.
func (d *DB) Query(src string) (*cypher.Result, error) {
	return d.QueryParams(src, nil)
}

// QueryParams parses and executes a Cypher statement with query parameters.
func (d *DB) QueryParams(src string, p cypher.Params) (*cypher.Result, error) {
	q, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	if cypher.HasCreate(q) {
		// Multi-writer: execute on a private clone with no global lock held (writers run concurrently), then
		// commit optimistically. On a write conflict we retry against a fresh snapshot; bounded so a livelock
		// cannot spin forever.
		// Conflicts are transient (a retried CREATE re-clones a fresh base and allocates new IDs), so we retry
		// until success. The cap is only a safety bound against pathological livelock; finite workloads always
		// terminate well before it because each retry advances the base past prior concurrent commits.
		const maxAttempts = 100_000
		var lastErr error
		for range maxAttempts {
			// Capture the base version and its graph atomically so they can never skew apart; a skewed pair would let a
			// writer re-allocate an ID another commit just created and pass conflict detection (a lost update).
			base, before := d.ds.Snapshot()
			next := graph.Clone(before)
			res, err := cypher.ExecParams(next, q, p)
			if err != nil {
				return res, err // failed write: nothing is logged or applied
			}
			delta := storage.DiffGraphs(before, next)
			if len(delta) == 0 && os.Getenv("GDB_DBG_COMMIT") != "" {
				fmt.Fprintf(os.Stderr, "EMPTY-DELTA write base=%d beforeNodes=%d nextNodes=%d\n", base, before.NodeCount(), next.NodeCount())
			}
			cerr := d.ds.CommitTx(base, delta)
			if cerr == nil {
				return res, nil
			}
			lastErr = cerr
			if !errors.Is(cerr, storage.ErrConflict) {
				return res, cerr // non-conflict error: do not retry
			}
			// conflict: another commit touched our write set; loop to rebase and try again
		}
		return nil, lastErr
	}
	// Read: run against a consistent MVCC snapshot of the committed state. No lock is taken, so concurrent
	// reads never block each other or writers.
	snap := d.Begin()
	res, err := cypher.ExecParams(snap.g, q, p)
	return res, err
}

// Begin starts a read transaction, capturing an MVCC snapshot of the current committed state: an immutable
// graph reference plus the commit LSN at which it was taken. Reads run against this frozen view; commits that
// land after Begin() are invisible to it (snapshot isolation). The returned Snapshot is safe for concurrent use.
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
	return d.ds.CommitTx(txn.BaseLSN, storage.DiffGraphs(txn.Before, txn.Work))
}

// IsolationLevel selects how a read transaction observes committed data. Both levels are backed by MVCC
// snapshots of the durable store; they differ only in when each statement's snapshot is captured.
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
