package vectordb

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// magic identifies the vector segment file so Open can reject unrelated/corrupt files.
var segMagic = [8]byte{'V', 'S', 'E', 'G', '1', 0, 0, 0}

// SegmentStore persists vectors as first-class entities keyed by node ID in a dedicated binary segment file that is kept
// separate from the graph's node/relationship records. On disk the vectors are laid out as contiguous fixed-width float32
// records (one per entity), which is the "segment" format: it supports O(1) random access by record offset and fast sequential
// or chunked-parallel scans without deserializing any surrounding graph structure. The in-memory map mirrors the file so both
// lookups stay cheap; Save rewrites the segment atomically (temp file + rename).
type SegmentStore struct {
	mu   sync.RWMutex
	path string
	dim  int
	vecs map[uint64][]float32 // logical contents: node ID -> vector. Callers treat returned slices as immutable.
}

// New constructs an empty segment store rooted at path with the given dimensionality (0 lets the first Put infer it). The file,
// if present, is not read until Open or Save; use Open to load an existing index into memory.
func New(path string, dim int) *SegmentStore {
	return &SegmentStore{path: path, dim: dim, vecs: make(map[uint64][]float32)}
}

// Path returns the backing file location.
func (s *SegmentStore) Path() string { return s.path }

// Open reads an existing segment file into memory if it exists. A missing file yields an empty store; a present file whose
// dimensionality disagrees with dim (when dim is non-zero) is an error, since mixed-width vectors cannot share one index.
func (s *SegmentStore) Open() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := os.Stat(s.path); os.IsNotExist(err) {
		return nil // nothing to load; start empty
	} else if err != nil {
		return fmt.Errorf("vectordb: stat %s: %w", s.path, err)
	}
	buf, err := os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("vectordb: read %s: %w", s.path, err)
	}
	dim, vecs, err := unpackSegment(buf)
	if err != nil {
		return fmt.Errorf("vectordb: decode %s: %w", s.path, err)
	}
	if s.dim == 0 {
		s.dim = dim
	} else if dim != 0 && dim != s.dim {
		return fmt.Errorf("vectordb: dimension mismatch: file has %d, store expects %d", dim, s.dim)
	}
	s.vecs = vecs
	return nil
}

// Save atomically rewrites the segment file from current in-memory contents. Vectors are written sorted by node ID so the on-
// disk order is deterministic across runs (stable for tests and incremental tooling).
func (s *SegmentStore) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	buf := packSegment(s.dim, s.vecs)
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("vectordb: mkdir for %s: %w", s.path, err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return fmt.Errorf("vectordb: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return fmt.Errorf("vectordb: rename to %s: %w", s.path, err)
	}
	return nil
}

// Put stores (or replaces) the vector for node ID. The slice is copied so later mutation by the caller cannot corrupt stored
// state. The first non-empty Put fixes the store's dimensionality; subsequent Puts of a different length are rejected.
func (s *SegmentStore) Put(id uint64, v []float32) error {
	if len(v) == 0 {
		return fmt.Errorf("vectordb: empty vector for node %d", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.dim == 0 {
		s.dim = len(v)
	} else if s.dim != len(v) {
		return fmt.Errorf("vectordb: dimension mismatch: store has %d, got %d", s.dim, len(v))
	}
	c := make([]float32, len(v))
	copy(c, v)
	s.vecs[id] = c
	return nil
}

// Get returns the stored vector for node ID. The returned slice is owned by the store and must not be mutated by the caller; a
// copy can be taken if mutation is required.
func (s *SegmentStore) Get(id uint64) ([]float32, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.vecs[id]
	return v, ok
}

// Remove deletes the vector for node ID, if present. It reports whether anything was removed.
func (s *SegmentStore) Remove(id uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.vecs[id]; !ok {
		return false
	}
	delete(s.vecs, id)
	return true
}

// Has reports whether node ID currently has a vector.
func (s *SegmentStore) Has(id uint64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.vecs[id]
	return ok
}

// Count returns the number of vectors currently stored.
func (s *SegmentStore) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.vecs)
}

// Dim returns the store's vector dimensionality (0 until a non-empty Put or Open has fixed it).
func (s *SegmentStore) Dim() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.dim
}

// ForEach invokes fn once per stored vector in ascending node-ID order. It holds the read lock for the whole iteration, so fn
// must not call back into this store (to avoid a deadlock on the RWMutex).
func (s *SegmentStore) ForEach(fn func(id uint64, v []float32)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]uint64, 0, len(s.vecs))
	for id := range s.vecs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		fn(id, s.vecs[id])
	}
}

// All returns a snapshot copy of every stored vector (node ID -> copied slice), for callers that need to build or rebuild an
// index without holding the store's lock.
func (s *SegmentStore) All() map[uint64][]float32 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[uint64][]float32, len(s.vecs))
	for id, v := range s.vecs {
		c := make([]float32, len(v))
		copy(c, v)
		out[id] = c
	}
	return out
}

// packSegment serializes dim and all vectors into the contiguous binary segment format: an 8-byte magic, a u32 dimensionality,
// a u64 count, then (sorted by node ID) one record per vector of [u64 id][dim x float32 little-endian].
func packSegment(dim int, vecs map[uint64][]float32) []byte {
	ids := make([]uint64, 0, len(vecs))
	for id := range vecs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	const stride = 8 // u64 id; the float payload follows and is dim-dependent
	buf := make([]byte, 0, len(segMagic)+4+8+len(vecs)*(stride+dim*4))
	buf = append(buf, segMagic[:]...)
	var tmp [8]byte
	binary.LittleEndian.PutUint32(tmp[:4], uint32(dim))
	buf = append(buf, tmp[:4]...)
	binary.LittleEndian.PutUint64(tmp[:], uint64(len(ids)))
	buf = append(buf, tmp[:]...)
	for _, id := range ids {
		v := vecs[id]
		binary.LittleEndian.PutUint64(tmp[:], id)
		buf = append(buf, tmp[:]...)
		fbuf := make([]byte, len(v)*4)
		for i, f := range v {
			binary.LittleEndian.PutUint32(fbuf[i*4:], math.Float32bits(f))
		}
		buf = append(buf, fbuf...)
	}
	return buf
}

// unpackSegment is the inverse of packSegment: it validates the header and dimensionality, then reconstructs every vector. It
// returns 0 for dim when the file holds no vectors (an empty but well-formed segment).
func unpackSegment(buf []byte) (dim int, vecs map[uint64][]float32, err error) {
	if len(buf) < len(segMagic)+4+8 {
		return 0, nil, fmt.Errorf("truncated header")
	}
	if !bytesEqual(buf[:len(segMagic)], segMagic[:]) {
		return 0, nil, fmt.Errorf("bad magic")
	}
	dim = int(binary.LittleEndian.Uint32(buf[len(segMagic):]))
	count := binary.LittleEndian.Uint64(buf[len(segMagic)+4:])

	const stride = 8
	recBytes := uint64(stride + dim*4)
	expected := uint64(len(segMagic)) + 12 + recBytes*count
	if expected != uint64(len(buf)) {
		return 0, nil, fmt.Errorf("size mismatch: header promises %d bytes, got %d", expected, len(buf))
	}

	vecs = make(map[uint64][]float32, count)
	pos := len(segMagic) + 12 // skip magic (8) + dim u32 (4) + count u64 (8)
	for i := uint64(0); i < count; i++ {
		id := binary.LittleEndian.Uint64(buf[pos:])
		pos += stride
		v := make([]float32, dim)
		for d := 0; d < dim; d++ {
			v[d] = math.Float32frombits(binary.LittleEndian.Uint32(buf[pos:]))
			pos += 4
		}
		vecs[id] = v
	}
	return dim, vecs, nil
}

// bytesEqual is a small dependency-free constant-size-ish comparison for the header magic.
func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
