package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/wal"
)

// DurableStore is a log-first persistence layer: each commit validates and applies its batch to a
// private clone, appends that known-valid batch to the write-ahead log, fsyncs it, and only then
// publishes the clone. A crash after a successful commit can therefore be replayed exactly on
// recovery, while a rejected mutation never reaches the WAL. A periodic checkpoint folds committed
// state into a whole-graph snapshot so the WAL stays small.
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

	newGraph func() *graph.Graph // factory for empty/recovered graphs; defaults to the in-memory engine
	mu       sync.Mutex          // serializes WAL writes, checkpointing, and close
	closed   bool

	checkpointing sync.Mutex // held during checkpoints, and taken before mu
	checkpoints   checkpointCounter
	minimumLog    int64        // see checkpointIsDue
	snapshotSize  atomic.Int64 // of the last checkpoint
	changes       int64        // the bytes of the log behind it
	notBefore     int64        // the changes from which a checkpoint is tried again after an error
	automatic     bool         // checkpointIfDueLocked has started one

	oldLog uint32 // the snapshot contains the segments before this one
	limits Limits
	lock   *os.File

	// testAfterWAL is deliberately unexported and nil in production. Tests use
	// it to inject a process crash after the WAL durability point but before the
	// in-memory publication, covering the most important commit crash window.
	testAfterWAL func()
	// testBeforeCheckpointWrite injects deterministic storage failures such as
	// ENOSPC before a snapshot byte reaches the temporary file.
	testBeforeCheckpointWrite func([]byte) error
	// testBeforeCheckpointSync injects a deterministic fsync failure after the
	// temporary snapshot has been fully written but before it can be published.
	testBeforeCheckpointSync func([]byte) error
	// testAfterCheckpointRename injects a process crash after the new snapshot
	// and its parent directory are durable, but before the WAL is reset.
	testAfterCheckpointRename func()
}

// Limits bounds persistent records produced by one store. The defaults are
// deliberately generous, but finite: callers get a deterministic error
// instead of an unbounded allocation or WAL frame.
type Limits struct {
	MaxMutationPayloadBytes int64
	MaxSnapshotBytes        int64
}

const (
	DefaultMaxMutationPayloadBytes int64 = 2 << 30 // per transaction, because the length has 32 bits
	DefaultMaxSnapshotBytes        int64 = 1 << 40 // per database, more than the memory holds
)

var defaultLimits = Limits{
	MaxMutationPayloadBytes: DefaultMaxMutationPayloadBytes,
	MaxSnapshotBytes:        DefaultMaxSnapshotBytes,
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
	return OpenDurableWithOptions(dir, maxSegmentBytes, newEngine, defaultLimits, nil)
}

// OpenDurableWithOptions is OpenDurableWith with explicit persistent-size
// limits. Zero values select the documented defaults.
func OpenDurableWithOptions(dir string, maxSegmentBytes int64, newEngine func() graph.StorageEngine, limits Limits, hooks *wal.FaultHooks) (*DurableStore, error) {
	if limits.MaxMutationPayloadBytes <= 0 {
		limits.MaxMutationPayloadBytes = DefaultMaxMutationPayloadBytes
	}
	if limits.MaxSnapshotBytes <= 0 {
		limits.MaxSnapshotBytes = DefaultMaxSnapshotBytes
	}
	return openDurableWithRecoveryHook(dir, maxSegmentBytes, newEngine, limits, hooks, nil)
}

// OpenDurableWithHooks is the deterministic fault-injection seam used by
// durability tests. Production code should use OpenDurable/OpenDurableWith.
func OpenDurableWithHooks(dir string, maxSegmentBytes int64, newEngine func() graph.StorageEngine, hooks *wal.FaultHooks) (*DurableStore, error) {
	return OpenDurableWithOptions(dir, maxSegmentBytes, newEngine, defaultLimits, hooks)
}

// openDurableWithRecoveryHook is a test-only seam for process-crash tests. The
// callback runs after each WAL frame has been replayed, before the recovered
// state is published and the writer is reopened.
func openDurableWithRecoveryHook(dir string, maxSegmentBytes int64, newEngine func() graph.StorageEngine, limits Limits, hooks *wal.FaultHooks, afterFrame func(uint64)) (*DurableStore, error) {
	if err := ensureDirectoryDurable(dir, syncDirectory); err != nil {
		return nil, fmt.Errorf("storage: create dir: %w", err)
	}
	lock, err := acquireStoreLock(dir)
	if err != nil {
		return nil, err
	}
	walDir := filepath.Join(dir, "wal")
	ds := &DurableStore{
		dir:        dir,
		snapPath:   filepath.Join(dir, "snapshot.bin"),
		walDir:     walDir,
		newGraph:   defaultNewGraph(newEngine),
		limits:     limits,
		minimumLog: defaultMinimumLog,
		lock:       lock,
	}
	opened := false
	defer func() {
		if !opened {
			releaseStoreLock(ds.lock)
		}
	}()

	if err := ds.finishCheckpoint(); err != nil {
		return nil, err
	}
	g, err := loadCheckpoint(ds.snapPath, ds.newGraph, limits.MaxSnapshotBytes)
	if err != nil {
		return nil, err
	}
	if err := migrateCheckpoint(ds.snapPath, g); err != nil {
		return nil, err
	}
	if info, err := os.Stat(ds.snapPath); err == nil {
		ds.snapshotSize.Store(info.Size())
	}
	frames, err := wal.Recover(walDir)
	if err != nil {
		return nil, fmt.Errorf("storage: recover WAL: %w", err)
	}
	recLSN := uint64(0) // highest LSN replayed; published with the recovered graph as one version
	for _, fr := range frames {
		ms, derr := UnmarshalMutations(fr.Payload)
		if derr != nil {
			return nil, fmt.Errorf("storage: recover WAL frame %d: %w", fr.LSN, derr)
		}
		if err := ApplyMutations(g, ms); err != nil {
			return nil, fmt.Errorf("storage: replay frame %d: %w", fr.LSN, err)
		}
		recLSN = fr.LSN
		ds.changes += int64(len(fr.Payload))
		if afterFrame != nil {
			afterFrame(fr.LSN)
		}
	}

	log, err := wal.OpenWithHooks(walDir, maxSegmentBytes, hooks)
	if err != nil {
		return nil, fmt.Errorf("storage: open WAL writer: %w", err)
	}
	ds.log = log
	g.Publish()
	ds.snap.Store(&commitState{lsn: recLSN, g: g}) // publish the recovered state as one atomic version
	opened = true
	return ds, nil
}

// ErrAlreadyOpen is the reason when another process, or this one, uses the
// files of a database.
var ErrAlreadyOpen = errors.New("already open")

func acquireStoreLock(dir string) (*os.File, error) {
	path := filepath.Join(dir, "database.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("storage: open database lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, fmt.Errorf("storage: database is %w: %s", ErrAlreadyOpen, dir)
		}
		return nil, fmt.Errorf("storage: acquire database lock: %w", err)
	}
	return f, nil
}

func releaseStoreLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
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

// Commit durably records a batch of mutations: it first applies the batch to a private clone for
// validation, then appends one LSN-tagged frame to the log and fsyncs it, and finally publishes the
// clone. A crash anywhere after a successful Commit still yields the committed state on reopen;
// an invalid batch is rejected before it can create a recoverable WAL frame.
func (ds *DurableStore) Commit(ms []Mutation) error {
	if len(ms) == 0 {
		return nil
	}
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.commitLocked(ms)
}

// CommitTx is Commit for changes to the version base. It returns ErrConflict if
// that is not the current version.
func (ds *DurableStore) CommitTx(base uint64, delta []Mutation) error {
	if len(delta) == 0 {
		return nil
	}
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if base != ds.LSN() {
		return ErrConflict
	}
	return ds.commitLocked(delta)
}

func (ds *DurableStore) commitLocked(ms []Mutation) error {
	if ds.closed {
		return errClosedStore
	}
	n := ds.LSN() + 1
	next := graph.Clone(ds.Graph())
	if err := ApplyMutations(next, ms); err != nil {
		return fmt.Errorf("storage: apply commit %d: %w", n, err)
	}
	next.Publish() // readers of the published version must never build a shared index lazily
	payload := MarshalMutations(ms)
	if int64(len(payload)) > ds.limits.MaxMutationPayloadBytes {
		return fmt.Errorf("storage: transaction payload is %d bytes; maximum is %d", len(payload), ds.limits.MaxMutationPayloadBytes)
	}
	if err := ds.log.Append(n, payload); err != nil {
		return fmt.Errorf("storage: log commit %d: %w", n, err)
	}
	if ds.testAfterWAL != nil {
		ds.testAfterWAL()
	}
	ds.snap.Store(&commitState{lsn: n, g: next}) // publish (LSN, graph) as one atomic value
	ds.changes += int64(len(payload))
	ds.checkpointIfDueLocked()
	return nil
}

// ErrConflict reports that a transaction cannot commit because of another
// commit after its version was read.
var ErrConflict = errors.New("storage: write conflict with a concurrent commit")

// ErrStale is an ErrConflict of a write that has its locks now. The caller runs
// it again on the current version, and it then succeeds.
var ErrStale = fmt.Errorf("%w: the data has changed since the query read it", ErrConflict)

// Rebase returns a version of current with the changes between before and after.
// The caller makes sure that current still has the data that they depend on.
func Rebase(current, before, after *graph.Graph) (*graph.Graph, error) {
	delta := DiffGraphs(before, after)
	for i := range delta {
		m := &delta[i]
		if m.Op == opCreateNode && current.Node(m.ID) != nil || m.Op == opCreateRel && current.Rel(m.ID) != nil {
			return nil, ErrConflict // an engine that does not reserve IDs
		}
	}
	rebased := graph.Clone(current)
	rebased.AllowLateDeletes()
	if err := ApplyMutations(rebased, delta); err != nil {
		return nil, err
	}
	return rebased, nil
}

// Path returns the database root directory this store is persisted under.
func (ds *DurableStore) Path() string { return ds.dir }

// Checkpoints returns what the checkpoints since the opening were.
func (ds *DurableStore) Checkpoints() Checkpoints { return ds.checkpoints.get() }

// Close flushes and closes the WAL writer.
func (ds *DurableStore) Close() error {
	ds.checkpointing.Lock()
	defer ds.checkpointing.Unlock()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return nil
	}
	ds.closed = true
	err := ds.log.Close()
	releaseStoreLock(ds.lock)
	ds.lock = nil
	return err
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
func loadCheckpoint(snapPath string, newEmpty func() *graph.Graph, maxBytes int64) (*graph.Graph, error) {
	buf, err := os.ReadFile(snapPath)
	if err != nil {
		if os.IsNotExist(err) {
			return newEmpty(), nil // first run: start from an empty graph of the chosen engine type
		}
		return nil, fmt.Errorf("storage: read snapshot: %w", err)
	}
	if int64(len(buf)) > maxBytes {
		return nil, fmt.Errorf("storage: snapshot is %d bytes; maximum is %d", len(buf), maxBytes)
	}
	g, err := Unmarshal(buf)
	if err != nil {
		return nil, fmt.Errorf("storage: decode snapshot: %w", err)
	}
	return g, nil
}

// migrateCheckpoint upgrades the legacy v1 snapshot layout to the current v2
// layout after it has been validated by Unmarshal. The replace is atomic and
// the containing directory is synced before recovery proceeds to the WAL.
func migrateCheckpoint(snapPath string, g *graph.Graph) error {
	return migrateCheckpointWithHook(snapPath, g, nil)
}

// migrateCheckpointWithHook is the same migration path with a test-only seam
// immediately after the atomic rename and before the containing directory is
// synced. The hook is nil in production.
func migrateCheckpointWithHook(snapPath string, g *graph.Graph, beforeDirectorySync func() error) error {
	data, err := os.ReadFile(snapPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("storage: read snapshot version: %w", err)
	}
	if len(data) < 12 || binary.BigEndian.Uint32(data[8:12]) != 1 {
		return nil
	}
	if err := ValidateSnapshot(g); err != nil {
		return fmt.Errorf("storage: migrate snapshot validation: %w", err)
	}
	tmp := snapPath + ".migration.tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) //nolint:gosec
	if err != nil {
		return fmt.Errorf("storage: open migration temp: %w", err)
	}
	if _, err := f.Write(MarshalBytes(g)); err != nil {
		_ = f.Close()
		return fmt.Errorf("storage: write migrated snapshot: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("storage: fsync migrated snapshot: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("storage: close migrated snapshot: %w", err)
	}
	if err := os.Rename(tmp, snapPath); err != nil {
		return fmt.Errorf("storage: replace migrated snapshot: %w", err)
	}
	if beforeDirectorySync != nil {
		if err := beforeDirectorySync(); err != nil {
			return fmt.Errorf("storage: migration directory sync: %w", err)
		}
	}
	dir, err := os.Open(filepath.Dir(snapPath))
	if err != nil {
		return fmt.Errorf("storage: open migration directory: %w", err)
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return fmt.Errorf("storage: fsync migration directory: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("storage: close migration directory: %w", closeErr)
	}
	return nil
}
