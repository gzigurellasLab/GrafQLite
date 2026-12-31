package graph

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/tidwall/btree"

	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

// ErrEmptyVector is returned when a zero-length vector is supplied to SetVector or SearchVector; such values carry no
// information and would make ANN search ill-defined.
var ErrEmptyVector = errors.New("graph: empty vector")

// ErrDimMismatch reports an attempt to store a vector whose dimensionality differs from vectors already present on the
// engine. All vectors in an engine must share one dimension for ANN search to be well-defined.
type ErrDimMismatch struct {
	Want int // expected dimensionality (existing vectors)
	Got  int // supplied vector's dimensionality
}

func (e *ErrDimMismatch) Error() string {
	return fmt.Sprintf("graph: vector dimension mismatch: want %d, got %d", e.Want, e.Got)
}

// VectorQuery configures an ANN search over the engine's stored vectors. Zero-value fields take sensible defaults
// (Cosine metric, ef = max(2*k, 16)).
type VectorQuery struct {
	K              int
	Ef             int
	Metric         vectordb.Metric
	M              int // HNSW max-neighbor parameter; zero uses the engine default.
	EfConstruction int // HNSW build candidate width; zero uses the engine default.
}

type annKey struct {
	metric         vectordb.Metric
	m              int
	efConstruction int
}

// VectorHit is one result of an ANN search: the node ID carrying the nearest vector and its distance to the query.
// Hits are returned nearest-first (ascending Distance).
type VectorHit struct {
	ID       uint64
	Distance float64
}

// annCache lazily builds and caches a vectordb.HNSW index over the engine's current vectors so repeated ANN searches
// do not rebuild the graph. A vector mutation (SetVector/DeleteVector) replaces the cache.
type annCache struct {
	mu      sync.Mutex
	indexes map[annKey]*vectordb.Index
}

func newAnnCache() *annCache {
	return &annCache{indexes: make(map[annKey]*vectordb.Index)}
}

// build returns a fresh HNSW index over vecs for metric, or reuses the cached one when still valid for the same
// dimensionality. Each metric needs its own topology because HNSW neighbor selection depends on the distance function.
func (c *annCache) build(vecs *btree.Map[uint64, []float32], metric vectordb.Metric, m, efConstruction int) (*vectordb.Index, int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	_, first, _ := vecs.Min()
	dim := len(first)
	key := annKey{metric: metric, m: m, efConstruction: efConstruction}
	if c.indexes[key] != nil {
		return c.indexes[key], dim
	}

	store := vectordb.New("", dim) // empty on-disk store used purely as a vector resolver for the index build
	vecs.Scan(func(id uint64, v []float32) bool {
		_ = store.Put(id, v)
		return true
	})
	idx := vectordb.NewIndex(vectordb.Config{M: m, EfConstruction: efConstruction, Metric: metric}, store)
	idx.Rebuild() // bulk lock-free build + connectivity repair

	c.indexes[key] = idx
	return idx, dim
}

// --- Vector entity access (first-class entities keyed by node ID) -------------------------------

// SetVector stores v as the vector entity for node id, replacing any existing one. The dimension is fixed by the first
// vector set on a given engine; mixing dimensions returns an error so ANN search stays well-defined. A copy of v is
// stored so later mutation by the caller does not corrupt the stored value.
func (s *InMemoryStorage) SetVector(id uint64, v []float32) error {
	if len(v) == 0 {
		return ErrEmptyVector
	}
	existing, exists := s.vectors.Get(id)
	if !exists {
		_, existing, exists = s.vectors.Min()
	}
	if exists && len(existing) != len(v) {
		return &ErrDimMismatch{Want: len(existing), Got: len(v)}
	}
	s.published = false
	s.vectors.Set(id, slices.Clone(v))
	s.vectorChanged(id)
	return nil
}

// vectorChanged leaves the search index to the versions that still have the
// vectors that it was built from.
func (s *InMemoryStorage) vectorChanged(id uint64) {
	s.changedVectors.Insert(id)
	if s.recentVectors != nil {
		s.recentVectors.Insert(id)
	}
	s.ann = newAnnCache()
}

// GetVector returns the vector entity for node id and whether it is present. The returned slice is a copy; mutating it
// does not affect stored state.
func (s *InMemoryStorage) GetVector(id uint64) ([]float32, bool) {
	v, ok := s.vectors.Get(id)
	if !ok {
		return nil, false
	}
	return append([]float32(nil), v...), true
}

// DeleteVector removes the vector entity for node id (no-op when absent).
func (s *InMemoryStorage) DeleteVector(id uint64) {
	if _, exists := s.vectors.Delete(id); exists {
		s.published = false
		s.vectorChanged(id)
	}
}

// AllVectors returns a copy of every stored vector keyed by node ID. The returned map (and its slices) are copies.
func (s *InMemoryStorage) AllVectors() map[uint64][]float32 {
	out := make(map[uint64][]float32, s.vectors.Len())
	s.vectors.Scan(func(id uint64, v []float32) bool {
		out[id] = slices.Clone(v)
		return true
	})
	return out
}

// SearchVector performs an approximate nearest-neighbour search over the engine's stored vectors and returns up to k
// hits nearest-first under q. The HNSW index is rebuilt transparently after any vector mutation, so results always
// reflect current state; recall improves with a larger ef (q.Ef).
func (s *InMemoryStorage) SearchVector(q []float32, opts VectorQuery) ([]VectorHit, error) {
	if len(q) == 0 {
		return nil, ErrEmptyVector
	}
	k := opts.K
	if k <= 0 {
		k = 10
	}
	metric := opts.Metric
	if metric == 0 {
		metric = vectordb.Cosine
	}
	idx, dim := s.ann.build(s.vectors, metric, opts.M, opts.EfConstruction)
	res := idx.Search(q, k, opts.Ef)
	hits := make([]VectorHit, 0, len(res))
	for _, r := range res {
		if dim > 0 && math.IsInf(r.Distance, 0) {
			continue // zero-norm vector under cosine: distance undefined; skip rather than rank it first/last oddly
		}
		hits = append(hits, VectorHit{ID: r.ID, Distance: r.Distance})
	}
	return hits, nil
}
