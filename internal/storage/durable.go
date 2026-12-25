package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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

	evMu                    sync.Mutex        // guards version maps during the serialized writer step
	entityVersion           map[uint64]uint64 // per-entity last-modifying commit LSN, for bookkeeping
	entityStructuralVersion map[uint64]uint64 // last create/delete/label/relationship/vector mutation; property writes rebase over one another

	newGraph func() *graph.Graph // factory for empty/recovered graphs; defaults to the in-memory engine
	mu       sync.Mutex          // serializes WAL writes, checkpointing, and close
	closed   bool
	limits   Limits
	lock     *os.File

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
	DefaultMaxMutationPayloadBytes int64 = 64 << 20 // 64 MiB per transaction
	DefaultMaxSnapshotBytes        int64 = 1 << 30  // 1 GiB per checkpoint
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

func openDurableWithHooks(dir string, maxSegmentBytes int64, newEngine func() graph.StorageEngine, limits Limits, hooks *wal.FaultHooks) (*DurableStore, error) {
	return openDurableWithRecoveryHook(dir, maxSegmentBytes, newEngine, limits, hooks, nil)
}

// openDurableWithRecoveryHook is a test-only seam for process-crash tests. The
// callback runs after each WAL frame has been replayed, before the recovered
// state is published and the writer is reopened.
func openDurableWithRecoveryHook(dir string, maxSegmentBytes int64, newEngine func() graph.StorageEngine, limits Limits, hooks *wal.FaultHooks, afterFrame func(uint64)) (*DurableStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("storage: create dir: %w", err)
	}
	lock, err := acquireStoreLock(dir)
	if err != nil {
		return nil, err
	}
	walDir := filepath.Join(dir, "wal")
	ds := &DurableStore{
		dir:                     dir,
		snapPath:                filepath.Join(dir, "snapshot.bin"),
		walDir:                  walDir,
		entityVersion:           map[uint64]uint64{},
		entityStructuralVersion: map[uint64]uint64{},
		newGraph:                defaultNewGraph(newEngine),
		limits:                  limits,
		lock:                    lock,
	}
	opened := false
	defer func() {
		if !opened {
			releaseStoreLock(ds.lock)
		}
	}()

	g, err := loadCheckpoint(ds.snapPath, ds.newGraph, limits.MaxSnapshotBytes)
	if err != nil {
		return nil, err
	}
	if err := migrateCheckpoint(ds.snapPath, g); err != nil {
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
			return nil, fmt.Errorf("storage: recover WAL frame %d: %w", fr.LSN, derr)
		}
		if err := ApplyMutations(g, ms); err != nil {
			return nil, fmt.Errorf("storage: replay frame %d: %w", fr.LSN, err)
		}
		for id := range mutationWriteSet(ms) {
			ds.entityVersion[id] = fr.LSN // record which commit last touched each entity
		}
		for id := range mutationStructuralSet(ms) {
			ds.entityStructuralVersion[id] = fr.LSN
		}
		recLSN = fr.LSN
		if afterFrame != nil {
			afterFrame(fr.LSN)
		}
	}

	log, err := wal.OpenWithHooks(walDir, maxSegmentBytes, hooks)
	if err != nil {
		return nil, fmt.Errorf("storage: open WAL writer: %w", err)
	}
	ds.log = log
	g.BuildIndex()
	ds.snap.Store(&commitState{lsn: recLSN, g: g}) // publish the recovered state as one atomic version
	opened = true
	return ds, nil
}

func acquireStoreLock(dir string) (*os.File, error) {
	path := filepath.Join(dir, "database.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("storage: open database lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, fmt.Errorf("storage: database is already open: %s", dir)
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
	if ds.closed {
		return errors.New("storage: store is closed")
	}
	n := ds.LSN() + 1
	next := graph.Clone(ds.Graph())
	if err := ApplyMutations(next, ms); err != nil {
		return fmt.Errorf("storage: apply commit %d: %w", n, err)
	}
	next.BuildIndex() // readers of the published version must never build a shared index lazily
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
	for id := range mutationWriteSet(ms) {
		ds.entityVersion[id] = n
	}
	for id := range mutationStructuralSet(ms) {
		ds.entityStructuralVersion[id] = n
	}
	ds.snap.Store(&commitState{lsn: n, g: next}) // publish (LSN, graph) as one atomic value
	return nil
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
	conflictSet := mutationConflictSet(delta)

	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return errors.New("storage: store is closed")
	}
	ds.evMu.Lock()
	defer ds.evMu.Unlock() // serialize only the commit decision; query execution happens outside this lock

	cur := ds.LSN()
	current := ds.Graph()
	// Neo4j treats a property write that raced with a delete as a successful
	// no-op: the row-lock winner removes the entity, and the losing write does
	// not resurrect it or surface a client-visible conflict.  Keep structural
	// conflicts strict for every other mutation, but discard only property
	// mutations whose target disappeared in a later commit.
	drop := staleDeletedPropertyMutations(current, base, delta, ds.entityStructuralVersion)
	for id := range conflictSet {
		if v, ok := ds.entityStructuralVersion[id]; ok && v > base {
			if drop[id] {
				continue
			}
			return ErrConflict // a concurrent structural commit touched this entity after our snapshot
		}
	}
	if len(drop) > 0 {
		filtered := make([]Mutation, 0, len(delta))
		for _, m := range delta {
			if drop[m.ID] && (m.Op == opSetProp || m.Op == opRemoveProp) {
				continue
			}
			filtered = append(filtered, m)
		}
		delta = filtered
		if len(delta) == 0 {
			return nil
		}
	}
	// Rebase onto the latest committed version so disjoint concurrent commits are preserved.
	next := graph.Clone(ds.Graph())
	delta = rebaseCreatedIDs(next, delta)
	writeSet = mutationWriteSet(delta)
	structuralSet := mutationStructuralSet(delta)
	if err := ApplyMutations(next, delta); err != nil {
		return fmt.Errorf("storage: apply transaction on base %d: %w", base, err)
	}

	n := cur + 1
	logDelta := make([]Mutation, len(delta))
	copy(logDelta, delta)
	for i := range logDelta {
		if logDelta[i].Additive {
			if logDelta[i].Entity == entityNode {
				if n := next.Node(logDelta[i].ID); n != nil {
					logDelta[i].Value = n.Props[logDelta[i].Key]
				}
			} else if r := next.Rel(logDelta[i].ID); r != nil {
				logDelta[i].Value = r.Props[logDelta[i].Key]
			}
		}
		logDelta[i].Additive = false
		logDelta[i].Delta = nil
	}
	payload := MarshalMutations(logDelta)
	if int64(len(payload)) > ds.limits.MaxMutationPayloadBytes {
		return fmt.Errorf("storage: transaction payload is %d bytes; maximum is %d", len(payload), ds.limits.MaxMutationPayloadBytes)
	}
	if err := ds.log.Append(n, payload); err != nil { // durability point (fsynced)
		return fmt.Errorf("storage: log commit %d: %w", n, err)
	}
	if ds.testAfterWAL != nil {
		ds.testAfterWAL()
	}
	next.BuildIndex()
	for id := range writeSet {
		ds.entityVersion[id] = n
	}
	for id := range structuralSet {
		ds.entityStructuralVersion[id] = n
	}
	ds.snap.Store(&commitState{lsn: n, g: next}) // publish (LSN, graph) as ONE atomic value — no skew window for readers
	return nil
}

// staleDeletedPropertyMutations identifies property-only writes whose entity
// was structurally deleted after base.  A transaction that also changes the
// entity structurally must remain a conflict: silently dropping part of that
// transaction would change its atomic meaning.
func staleDeletedPropertyMutations(current *graph.Graph, base uint64, delta []Mutation, structural map[uint64]uint64) map[uint64]bool {
	propertyOnly := make(map[uint64]bool)
	for _, m := range delta {
		if m.Op != opSetProp && m.Op != opRemoveProp {
			continue
		}
		idExists := (m.Entity == entityNode && current.Node(m.ID) != nil) ||
			(m.Entity == entityRel && current.Rel(m.ID) != nil)
		if !idExists {
			if version, ok := structural[m.ID]; ok && version > base {
				propertyOnly[m.ID] = true
			}
		}
	}
	if len(propertyOnly) == 0 {
		return nil
	}
	for _, m := range delta {
		for id := range propertyOnly {
			if mutationTouchesEntity(m, id) && m.Op != opSetProp && m.Op != opRemoveProp {
				delete(propertyOnly, id)
			}
		}
	}
	return propertyOnly
}

func mutationTouchesEntity(m Mutation, id uint64) bool {
	switch m.Op {
	case opCreateRel:
		return m.ID == id || m.Start == id || m.End == id
	case opSetProp, opRemoveProp:
		return m.ID == id
	default:
		return m.ID == id
	}
}

// mutationWriteSet returns every entity (node or relationship) ID that any mutation in ms touches.
func mutationWriteSet(ms []Mutation) map[uint64]struct{} {
	set := make(map[uint64]struct{}, len(ms))
	for _, m := range ms {
		switch m.Op {
		case opCreateNode, opDeleteNode, opSetProp, opRemoveProp, opAddLabel, opRemoveLabel, opSetVector, opDeleteVector:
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

// MutationLockKeys returns stable entity keys for the rows touched by a
// mutation batch. Relationship creation also locks its endpoint nodes so a
// concurrent delete/update cannot race the new edge's endpoint validation.
func MutationLockKeys(ms []Mutation) []string {
	set := make(map[string]struct{}, len(ms)*2)
	add := func(entity entityKind, id uint64) {
		set[fmt.Sprintf("%d:%d", entity, id)] = struct{}{}
	}
	for _, mutation := range ms {
		entity := mutation.Entity
		if mutation.Op == opCreateRel || mutation.Op == opDeleteRel {
			// Create/delete relationship mutations do not carry Entity because
			// their operation already determines the entity kind. Treating the
			// zero value as a node both conflates ID spaces and reports a
			// relationship lock as NODE through db.listLocks().
			entity = entityRel
		}
		add(entity, mutation.ID)
		if mutation.Op == opCreateRel {
			if mutation.Start != 0 {
				add(entityNode, mutation.Start)
			}
			if mutation.End != 0 {
				add(entityNode, mutation.End)
			}
		}
	}
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// mutationConflictSet omits the local identity of relationships created by a
// transaction. Concurrent relationship writes can allocate the same local ID
// from one snapshot; rebaseCreatedIDs gives the later commit a fresh ID.
// Node-create IDs remain conflict-checked because the DB layer uses that
// serialization point to make uniqueness constraints single-winner. Endpoint
// IDs remain present so a concurrent node deletion still conflicts.
func mutationConflictSet(ms []Mutation) map[uint64]struct{} {
	set := mutationWriteSet(ms)
	for _, m := range ms {
		if m.Op == opCreateRel {
			delete(set, m.ID)
		}
	}
	return set
}

// mutationStructuralSet returns entities whose existence, labels, endpoints,
// or vector identity changed. Property deltas are intentionally excluded:
// DiffGraphs emits them per key, so CommitTx can rebase concurrent property
// writes in the same serialized order as Neo4j row locks. Structural changes
// still conflict with stale property transactions unless the target has been
// deleted; that specific case is handled as a successful no-op by CommitTx.
func mutationStructuralSet(ms []Mutation) map[uint64]struct{} {
	set := make(map[uint64]struct{}, len(ms))
	for _, m := range ms {
		switch m.Op {
		case opCreateNode, opDeleteNode, opAddLabel, opRemoveLabel, opSetVector, opDeleteVector:
			set[m.ID] = struct{}{}
		case opCreateRel, opDeleteRel:
			set[m.ID] = struct{}{}
		}
	}
	return set
}

// rebaseCreatedIDs prevents concurrent transactions from overwriting one
// another when both allocated the same node or relationship ID from a shared
// snapshot. It also rewrites references in the same mutation batch.
func rebaseCreatedIDs(g *graph.Graph, ms []Mutation) []Mutation {
	nodeRemap := make(map[uint64]uint64)
	relRemap := make(map[uint64]uint64)
	usedNodes := make(map[uint64]struct{})
	usedRels := make(map[uint64]struct{})
	nextNode, nextRel := g.NextNodeID(), g.NextRelID()
	allocNode := func(id uint64) uint64 {
		if g.Node(id) == nil {
			if _, used := usedNodes[id]; !used {
				usedNodes[id] = struct{}{}
				return id
			}
		}
		for g.Node(nextNode) != nil {
			nextNode++
		}
		for {
			if _, used := usedNodes[nextNode]; !used {
				id := nextNode
				usedNodes[id] = struct{}{}
				nextNode++
				return id
			}
			nextNode++
		}
	}
	allocRel := func(id uint64) uint64 {
		if g.Rel(id) == nil {
			if _, used := usedRels[id]; !used {
				usedRels[id] = struct{}{}
				return id
			}
		}
		for g.Rel(nextRel) != nil {
			nextRel++
		}
		for {
			if _, used := usedRels[nextRel]; !used {
				id := nextRel
				usedRels[id] = struct{}{}
				nextRel++
				return id
			}
			nextRel++
		}
	}
	for _, m := range ms {
		switch m.Op {
		case opCreateNode:
			if id := allocNode(m.ID); id != m.ID {
				nodeRemap[m.ID] = id
			}
		case opCreateRel:
			if id := allocRel(m.ID); id != m.ID {
				relRemap[m.ID] = id
			}
		}
	}
	result := make([]Mutation, len(ms))
	copy(result, ms)
	for i := range result {
		m := &result[i]
		nodeID := m.Op == opCreateNode || m.Op == opDeleteNode || m.Op == opAddLabel || m.Op == opRemoveLabel || m.Op == opSetVector || m.Op == opDeleteVector || ((m.Op == opSetProp || m.Op == opRemoveProp) && m.Entity == entityNode)
		if nodeID {
			if id, ok := nodeRemap[m.ID]; ok {
				m.ID = id
			}
		}
		relID := m.Op == opCreateRel || m.Op == opDeleteRel || ((m.Op == opSetProp || m.Op == opRemoveProp) && m.Entity == entityRel)
		if relID {
			if id, ok := relRemap[m.ID]; ok {
				m.ID = id
			}
		}
		if m.Op == opCreateRel {
			if id, ok := nodeRemap[m.Start]; ok {
				m.Start = id
			}
			if id, ok := nodeRemap[m.End]; ok {
				m.End = id
			}
		}
	}
	return result
}

// Path returns the database root directory this store is persisted under.
func (ds *DurableStore) Path() string { return ds.dir }

// Checkpoint writes the current graph as a new whole-graph snapshot and then discards WAL segments
// that no longer contain un-checkpointed frames. This bounds log growth while preserving recovery
// of any commits made after the checkpoint.
func (ds *DurableStore) Checkpoint() error {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.checkpointLocked()
}

// Close flushes and closes the WAL writer.
func (ds *DurableStore) Close() error {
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
