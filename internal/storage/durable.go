package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"graphdb/internal/graph"
	"graphdb/internal/wal"
)

// DurableStore is a log-first persistence layer: each commit appends its batch of mutations to the
// write-ahead log and fsyncs them BEFORE applying the changes in memory, so a crash after a commit
// can be replayed exactly on recovery. A periodic checkpoint folds committed state into a whole-graph
// snapshot so the WAL stays small. This replaces a pure clone-and-swap (in-memory-only) write path
// with one that is durable across process death and power loss.
// version is an immutable committed state: a log sequence number bound to exactly one graph image. Publishing and
// reading it as a single atomic value keeps the LSN and its graph consistent for all observers.
type commitState struct {
	lsn uint64
	g   *graph.Graph
}

type DurableStore struct {
	dir      string
	snapPath string // <dir>/snapshot.bin — last checkpointed whole-graph image
	walDir   string // <dir>/wal        — append-only log segments
	log      *wal.Log
	snap     atomic.Pointer[commitState] // the committed state: (LSN, graph) bundled and published as ONE atomic value,
	// so a reader always observes a consistent pair — never a newer LSN with an older graph
	// (that skew was what let concurrent writers re-allocate a just-created ID and lose updates).

	evMu          sync.Mutex        // guards entityVersion during the (only) serialized writer step: commit
	entityVersion map[uint64]uint64 // per-entity last-modifying commit LSN, for optimistic conflict detection

	newGraph func() *graph.Graph // factory for empty/recovered graphs; defaults to the in-memory engine
	mu       sync.Mutex          // serializes WAL writes, checkpointing, and close
	closed   bool
}

// OpenDurable opens (or creates) a durable store rooted at dir. It loads any existing checkpoint
// snapshot, replays every complete WAL frame onto it to reconstruct committed state, and positions
// the writer past the last good frame — so opening after an unclean shutdown is itself recovery.
// OpenDurable opens (or creates) a durable store rooted at dir, backed by the default in-memory storage engine.
func OpenDurable(dir string, maxSegmentBytes int64) (*DurableStore, error) {
	return OpenDurableWith(dir, maxSegmentBytes, nil)
}

// OpenDurableWith is like OpenDurable but lets the caller choose which StorageEngine backs the store's graphs. A nil
// newEngine uses the default in-memory engine; pass a factory returning another StorageEngine (e.g., a disk-backed one)
// to inject it without changing this package's public API for existing callers. This is the seam that lets the database
// manager select its storage implementation.
func OpenDurableWith(dir string, maxSegmentBytes int64, newEngine func() graph.StorageEngine) (*DurableStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("storage: create dir: %w", err)
	}
	walDir := filepath.Join(dir, "wal")
	ds := &DurableStore{
		dir:           dir,
		snapPath:      filepath.Join(dir, "snapshot.bin"),
		walDir:        walDir,
		entityVersion: map[uint64]uint64{},
		newGraph:      defaultNewGraph(newEngine),
	}

	g, err := loadCheckpoint(ds.snapPath, ds.newGraph)
	if err != nil {
		return nil, err
	}
	frames, err := wal.Recover(walDir)
	if err != nil {
		return nil, fmt.Errorf("storage: recover WAL: %w", err)
	}
	recLSN := uint64(0) // highest LSN replayed; published with the recovered graph as one version
	for _, fr := range frames {
		ms, derr := UnmarshalMutations(fr.Payload)
		if derr != nil {
			break // a corrupt record stops replay; the LSN stays at the last good one
		}
		if err := ApplyMutations(g, ms); err != nil {
			return nil, fmt.Errorf("storage: replay frame %d: %w", fr.LSN, err)
		}
		for id := range mutationWriteSet(ms) {
			ds.entityVersion[id] = fr.LSN // record which commit last touched each entity
		}
		recLSN = fr.LSN
	}

	log, err := wal.Open(walDir, maxSegmentBytes)
	if err != nil {
		return nil, fmt.Errorf("storage: open WAL writer: %w", err)
	}
	ds.log = log
	g.BuildIndex()
	ds.snap.Store(&commitState{lsn: recLSN, g: g}) // publish the recovered state as one atomic version
	return ds, nil
}

// Graph returns the store's current graph (snapshot state plus all committed mutations). It is a
// Graph returns the latest committed graph as a stable snapshot for readers. The pointer is read atomically,
// so a caller keeps a consistent view even if a concurrent commit swaps in a newer version afterwards.
func (ds *DurableStore) Graph() *graph.Graph {
	if v := ds.snap.Load(); v != nil && v.g != nil {
		return v.g
	}
	return ds.newGraph() // before the first publish (defensive; Open always stores a graph)
}

// LSN returns the highest committed log sequence number.
func (ds *DurableStore) LSN() uint64 {
	if v := ds.snap.Load(); v != nil {
		return v.lsn
	}
	return 0
}

// Snapshot atomically returns the current committed (LSN, graph) pair. Writers capture both at once here so their base
// version and their before-state can never skew apart — the consistency guarantee that keeps optimistic conflict
// detection sound under concurrency.
func (ds *DurableStore) Snapshot() (uint64, *graph.Graph) {
	if v := ds.snap.Load(); v != nil {
		return v.lsn, v.g
	}
	return 0, ds.newGraph()
}

// NodeCount / RelCount are convenience accessors over the recovered graph.
func (ds *DurableStore) NodeCount() int { return ds.Graph().NodeCount() }
func (ds *DurableStore) RelCount() int  { return ds.Graph().RelCount() }

// Commit durably records a batch of mutations: it appends one LSN-tagged frame to the log and
// fsyncs it, then applies the mutations in memory. Because the log write precedes the in-memory
// apply, a crash anywhere after a successful Commit still yields the committed state on reopen.
func (ds *DurableStore) Commit(ms []Mutation) error {
	if len(ms) == 0 {
		return nil
	}
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return errors.New("storage: store is closed")
	}
	n := ds.LSN() + 1
	if err := ds.log.Append(n, MarshalMutations(ms)); err != nil {
		return fmt.Errorf("storage: log commit %d: %w", n, err)
	}
	next := graph.Clone(ds.Graph())
	if err := ApplyMutations(next, ms); err != nil {
		return fmt.Errorf("storage: apply commit %d: %w", n, err)
	}
	next.BuildIndex()                            // readers of the published version must never build a shared index lazily
	ds.snap.Store(&commitState{lsn: n, g: next}) // publish (LSN, graph) as one atomic value
	return nil
}

// CommitDelta appends and fsyncs a delta frame and publishes the corresponding graph in one serialized
// operation. It intentionally applies the delta itself so callers cannot leave the LSN ahead of memory.
func (ds *DurableStore) CommitDelta(ms []Mutation) error {
	if len(ms) == 0 {
		return nil
	}
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return errors.New("storage: store is closed")
	}
	next := graph.Clone(ds.Graph())
	if err := ApplyMutations(next, ms); err != nil {
		return fmt.Errorf("storage: apply delta: %w", err)
	}
	n := ds.LSN() + 1
	if err := ds.log.Append(n, MarshalMutations(ms)); err != nil {
		return fmt.Errorf("storage: log commit %d: %w", n, err)
	}
	next.BuildIndex()
	ds.snap.Store(&commitState{lsn: n, g: next})
	return nil
}

// SwapGraph atomically publishes next as the new committed graph version. It is retained for internal migration
// callers; new code should prefer Commit or CommitDelta, which couple WAL durability and graph publication.
func (ds *DurableStore) SwapGraph(next *graph.Graph) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return
	}
	next.BuildIndex() // ensure readers see a fully-built index on the published version
	ds.snap.Store(&commitState{lsn: ds.LSN(), g: next})
}

// ErrConflict reports that a transaction cannot commit because a concurrent commit modified an entity in its
// write set after the transaction's snapshot was taken. The caller may retry against a fresh snapshot.
var ErrConflict = errors.New("storage: write conflict with a concurrent commit")

// CommitTx optimistically commits delta (the changes a writer computed on base) as multi-writer ACID. Writers
// execute their queries concurrently; only this final step is serialized, so it validates that no concurrent
// commit touched any entity in the write set after base, rebases the delta onto the latest committed version
// (merging disjoint concurrent writes), appends one WAL frame, updates per-entity versions, and publishes. On a
// conflict it returns ErrConflict without publishing or logging.
func (ds *DurableStore) CommitTx(base uint64, delta []Mutation) error {
	if len(delta) == 0 {
		return nil
	}
	writeSet := mutationWriteSet(delta)

	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return errors.New("storage: store is closed")
	}
	ds.evMu.Lock()
	defer ds.evMu.Unlock() // serialize only the commit decision; query execution happens outside this lock

	cur := ds.LSN()
	for id := range writeSet {
		if v, ok := ds.entityVersion[id]; ok && v > base {
			return ErrConflict // a concurrent commit touched this entity after our snapshot
		}
	}
	// Rebase onto the latest committed version so disjoint concurrent commits are preserved.
	next := graph.Clone(ds.Graph())
	if err := ApplyMutations(next, delta); err != nil {
		return fmt.Errorf("storage: apply transaction on base %d: %w", base, err)
	}

	n := cur + 1
	if err := ds.log.Append(n, MarshalMutations(delta)); err != nil { // durability point (fsynced)
		return fmt.Errorf("storage: log commit %d: %w", n, err)
	}
	next.BuildIndex()
	for id := range writeSet {
		ds.entityVersion[id] = n
	}
	ds.snap.Store(&commitState{lsn: n, g: next}) // publish (LSN, graph) as ONE atomic value — no skew window for readers
	return nil
}

// mutationWriteSet returns every entity (node or relationship) ID that any mutation in ms touches. It sizes the
// lock scope and drives conflict detection.
func mutationWriteSet(ms []Mutation) map[uint64]struct{} {
	set := make(map[uint64]struct{}, len(ms))
	for _, m := range ms {
		switch m.Op {
		case opCreateNode, opDeleteNode, opSetProp, opRemoveProp, opAddLabel, opRemoveLabel:
			set[m.ID] = struct{}{}
		case opCreateRel, opDeleteRel:
			set[m.ID] = struct{}{}
			if m.Start != 0 {
				set[m.Start] = struct{}{}
			}
			if m.End != 0 {
				set[m.End] = struct{}{}
			}
		}
	}
	return set
}

// Path returns the database root directory this store is persisted under.
func (ds *DurableStore) Path() string { return ds.dir }

// Checkpoint writes the current graph as a new whole-graph snapshot and then discards WAL segments
// that no longer contain un-checkpointed frames. This bounds log growth while preserving recovery
// of any commits made after the checkpoint.
func (ds *DurableStore) Checkpoint() error {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return errors.New("storage: store is closed")
	}
	g := ds.Graph()
	if err := ValidateSnapshot(g); err != nil {
		return fmt.Errorf("storage: checkpoint validation: %w", err)
	}
	buf := MarshalBytes(g)
	tmp := ds.snapPath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) //nolint:gosec
	if err != nil {
		return fmt.Errorf("storage: open snapshot temp: %w", err)
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return fmt.Errorf("storage: write snapshot: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("storage: fsync snapshot: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("storage: write snapshot: %w", err)
	}
	if err := os.Rename(tmp, ds.snapPath); err != nil { // atomic replace on POSIX
		return fmt.Errorf("storage: rename snapshot: %w", err)
	}
	// Persist the directory entry so a crash cannot lose the rename itself.
	if dir, err := os.Open(ds.dir); err == nil {
		syncErr := dir.Sync()
		closeErr := dir.Close()
		if syncErr != nil {
			return fmt.Errorf("storage: fsync snapshot directory: %w", syncErr)
		}
		if closeErr != nil {
			return fmt.Errorf("storage: close snapshot directory: %w", closeErr)
		}
	} else {
		return fmt.Errorf("storage: open snapshot directory: %w", err)
	}
	// The snapshot now holds all committed state; clear the log and start fresh so recovery reads
	// from the snapshot until new frames arrive.
	return ds.log.Reset()
}

// Close flushes and closes the WAL writer.
func (ds *DurableStore) Close() error {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return nil
	}
	ds.closed = true
	return ds.log.Close()
}

// defaultNewGraph returns the factory used to build empty/recovered graphs: in-memory by default, or the engine type
// supplied via OpenDurableWith's newEngine for injection.
func defaultNewGraph(newEngine func() graph.StorageEngine) func() *graph.Graph {
	return func() *graph.Graph {
		if newEngine == nil {
			return graph.New()
		}
		return graph.NewWithEngine(newEngine())
	}
}

// loadCheckpoint reads a prior whole-graph checkpoint, returning an empty graph when none exists yet.
func loadCheckpoint(snapPath string, newEmpty func() *graph.Graph) (*graph.Graph, error) {
	buf, err := os.ReadFile(snapPath)
	if err != nil {
		if os.IsNotExist(err) {
			return newEmpty(), nil // first run: start from an empty graph of the chosen engine type
		}
		return nil, fmt.Errorf("storage: read snapshot: %w", err)
	}
	g, err := Unmarshal(buf)
	if err != nil {
		return nil, fmt.Errorf("storage: decode snapshot: %w", err)
	}
	return g, nil
}
