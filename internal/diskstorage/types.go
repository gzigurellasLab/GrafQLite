package diskstorage

import (
	"container/list"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Record layout constants. Node and relationship records are fixed-size blocks of uint64 fields, so an element is located
// in O(1) by offset = id * recordSize with no intermediate index — the core requirement of the native layout. Variable-length
// data (labels, properties, relationship type) lives in a separate overflow file referenced from each record by byte offset.
const (
	nodeRecSize = 5 * 8 // valid, firstOut, firstIn, payloadOff, payloadLen
	relRecSize  = 9 * 8 // valid, start, end, nextOut, prevOut, nextIn, prevIn, payloadOff, payloadLen

	nullID = ^uint64(0) // sentinel for "no next/prev" in an adjacency chain (IDs never take this value)
)

// meta is the small fixed header persisted so a reopened engine resumes ID allocation and overflow writes where it left off.
type meta struct {
	nodeNext  uint64
	relNext   uint64
	propsNext uint64 // first free byte in the props file
}

// DiskStorageEngine is a page-backed, disk-persistent implementation of graph.StorageEngine. Core node/relationship records
// live as fixed-size blocks addressed by offset; variable-length labels/properties live in an overflow file referenced from
// each record; adjacency chains (first + next/prev pointers) let GetNeighbors traverse a node's incident edges by pointer-
// hopping on disk rather than scanning all relationships. RAM is bounded by the page-cache size, not by the number of records.
type DiskStorageEngine struct {
	dir        string
	nodesPM    *PageManager // nodes.bin  — fixed node records
	relsPM     *PageManager // rels.bin   — fixed relationship records
	propsPM    *PageManager // props.bin  — variable-length overflow (labels + properties)
	cacheLimit int          // max pages cached per file; bounds RAM regardless of record count

	objCacheLimit  int        // identity-cache bound: max decoded *Node/*Relationship kept for object stability
	nodeLRU        *list.List // LRU recency for the node identity cache (front = oldest)
	relLRU         *list.List // LRU recency for the relationship identity cache (front = oldest)
	nodeObj        map[uint64]*graph.Node
	relObj         map[uint64]*graph.Relationship
	vectors        map[uint64][]float32 // first-class vector entities keyed by node ID (embeddings)
	ann            *annCache            // lazily-built HNSW index over vectors; invalidated on any vector mutation
	derivedIndexMu sync.Mutex
	spatialNodes   map[string][]spatialValueEntry
	spatialRels    map[string][]spatialValueEntry
	rangeNodes     map[string][]rangeValueEntry
	rangeRels      map[string][]rangeValueEntry
	textNodes      map[string]textPostings
	textRels       map[string]textPostings

	m       meta  // ID allocation + overflow cursor, persisted to meta.bin on Flush
	copyErr error // deferred clone error; Clone cannot change the StorageEngine interface to return errors
}

// NewDiskStorage opens (or creates) a disk-backed engine rooted at dir. cacheLimit bounds the page cache per record file; a
// value <= 0 uses a sensible default (~256 pages each). The directory holds nodes.bin, rels.bin, props.bin and meta.bin.
// defaultObjectCache bounds the decoded-object identity cache. It is deliberately modest so that
// resident RAM stays small and fixed (independent of graph size) rather than growing with the number of
// nodes/relationships; it only needs to cover a single query's working set, because delete semantics rely on
// stable *Node/*Relationship pointers just for entities touched by one statement. Evicted objects are
// transparently re-read from disk.
const defaultObjectCache = 1 << 15 // 32768 decoded objects (~tens of MB)

func NewDiskStorage(dir string, cacheLimit int) (*DiskStorageEngine, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("diskstorage: mkdir %s: %w", dir, err)
	}
	if cacheLimit <= 0 {
		cacheLimit = 256
	}
	nodesPM, err := NewPageManager(filepath.Join(dir, "nodes.bin"), cacheLimit)
	if err != nil {
		return nil, err
	}
	relsPM, err := NewPageManager(filepath.Join(dir, "rels.bin"), cacheLimit)
	if err != nil {
		_ = nodesPM.Close()
		return nil, err
	}
	propsPM, err := NewPageManager(filepath.Join(dir, "props.bin"), cacheLimit*2) // overflow benefits from a larger cache
	if err != nil {
		_ = relsPM.Close()
		_ = nodesPM.Close()
		return nil, err
	}

	e := &DiskStorageEngine{
		dir:           dir,
		nodesPM:       nodesPM,
		relsPM:        relsPM,
		propsPM:       propsPM,
		cacheLimit:    cacheLimit,
		objCacheLimit: defaultObjectCache,
		nodeObj:       map[uint64]*graph.Node{},
		relObj:        map[uint64]*graph.Relationship{},
		vectors:       map[uint64][]float32{},
		nodeLRU:       list.New(),
		relLRU:        list.New(),
		ann:           newAnnCache(),
	}
	if err := e.loadMeta(); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// SetObjectCacheLimit overrides the decoded-object identity cache bound. A larger value keeps more entities
// resident for pointer-stable delete semantics at the cost of RAM; a smaller value bounds memory tighter.
func (e *DiskStorageEngine) SetObjectCacheLimit(n int) {
	if n > 0 {
		e.objCacheLimit = n
	}
}

// loadMeta reads the persisted allocation cursor; a missing or short file means a fresh store.
func (e *DiskStorageEngine) loadMeta() error {
	buf, err := os.ReadFile(filepath.Join(e.dir, "meta.bin"))
	if err != nil {
		return nil // first run: zero meta
	}
	if len(buf) < 3*8 {
		return fmt.Errorf("diskstorage: short meta.bin (%d bytes)", len(buf))
	}
	e.m.nodeNext = binary.LittleEndian.Uint64(buf[0:8])
	e.m.relNext = binary.LittleEndian.Uint64(buf[8:16])
	e.m.propsNext = binary.LittleEndian.Uint64(buf[16:24])
	return nil
}

// writeMeta persists the allocation cursor so a reopened engine resumes where it left off. Called from Flush at commit time.
func (e *DiskStorageEngine) writeMeta() error {
	buf := make([]byte, 3*8)
	binary.LittleEndian.PutUint64(buf[0:8], e.m.nodeNext)
	binary.LittleEndian.PutUint64(buf[8:16], e.m.relNext)
	binary.LittleEndian.PutUint64(buf[16:24], e.m.propsNext)
	f, err := os.OpenFile(filepath.Join(e.dir, "meta.bin"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("diskstorage: open meta: %w", err)
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return fmt.Errorf("diskstorage: write meta: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("diskstorage: fsync meta: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("diskstorage: write meta: %w", err)
	}
	return nil
}

// Flush makes all pages and allocation metadata durable without closing the engine.
// A successful transaction commit calls this explicitly; Close also calls it.
func (e *DiskStorageEngine) Flush() error {
	if e.copyErr != nil {
		return e.copyErr
	}
	if err := e.nodesPM.Flush(); err != nil {
		return err
	}
	if err := e.relsPM.Flush(); err != nil {
		return err
	}
	if err := e.propsPM.Flush(); err != nil {
		return err
	}
	return e.writeMeta()
}

// Close flushes all record/overflow pages and the allocation cursor to disk, then releases the files. After a successful
// Close, reopening the same directory recovers every committed node and relationship without any external log replay.
func (e *DiskStorageEngine) Close() error {
	flushErr := e.Flush()
	e1 := e.nodesPM.Close()
	e2 := e.relsPM.Close()
	e3 := e.propsPM.Close()
	if flushErr != nil {
		return flushErr
	}
	switch {
	case e1 != nil:
		return e1
	case e2 != nil:
		return e2
	default:
		return e3
	}
}

// Compile-time proof that DiskStorageEngine satisfies the storage abstraction, so any dropped method fails at build time.
var _ graph.StorageEngine = (*DiskStorageEngine)(nil)
