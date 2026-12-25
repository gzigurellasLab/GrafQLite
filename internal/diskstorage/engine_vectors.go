package diskstorage

import (
	"math"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

// annCache lazily builds and caches a vectordb.HNSW index over the engine's current vectors so repeated ANN searches do not
// rebuild the graph. It is invalidated on any vector mutation (SetVector/DeleteVector) and rebuilt on demand.
type annCache struct {
	mu      sync.Mutex
	indexes map[annKey]*vectordb.Index
	dim     int
	stale   bool
}

type annKey struct {
	metric         vectordb.Metric
	m              int
	efConstruction int
}

func newAnnCache() *annCache {
	return &annCache{indexes: make(map[annKey]*vectordb.Index), stale: true}
}

func (c *annCache) invalidate() {
	c.mu.Lock()
	c.stale = true
	c.indexes = make(map[annKey]*vectordb.Index)
	c.mu.Unlock()
}

// build returns a fresh HNSW index over vecs, or reuses the cached one when still valid for the same dimensionality.
func (c *annCache) build(vecs map[uint64][]float32, metric vectordb.Metric, m, efConstruction int) (*vectordb.Index, int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	dim := 0
	if len(vecs) > 0 {
		for _, v := range vecs {
			dim = len(v)
			break
		}
	}
	key := annKey{metric: metric, m: m, efConstruction: efConstruction}
	if !c.stale && c.indexes != nil && c.indexes[key] != nil && dim == c.dim {
		return c.indexes[key], dim
	}

	store := vectordb.New("", dim) // empty on-disk store used purely as a vector resolver for the index build
	for id, v := range vecs {
		_ = store.Put(id, v)
	}
	idx := vectordb.NewIndex(vectordb.Config{M: m, EfConstruction: efConstruction, Metric: metric}, store)
	idx.Rebuild() // bulk lock-free build + connectivity repair

	if c.indexes == nil {
		c.indexes = make(map[annKey]*vectordb.Index)
	}
	c.indexes[key] = idx
	c.dim = dim
	c.stale = false
	return idx, dim
}

// --- Vector entity access (first-class entities keyed by node ID) -------------------------------

// SetVector stores v as the vector entity for node id, replacing any existing one. The dimension is fixed by the first
// vector set; mixing dimensions returns graph.ErrDimMismatch so ANN search stays well-defined. A copy of v is stored.
func (e *DiskStorageEngine) SetVector(id uint64, v []float32) error {
	if len(v) == 0 {
		return graph.ErrEmptyVector
	}
	if existing, ok := e.vectors[id]; !ok {
		for _, other := range e.vectors {
			if len(other) != len(v) {
				return &graph.ErrDimMismatch{Want: len(other), Got: len(v)}
			}
			break
		}
		e.vectors[id] = append([]float32(nil), v...)
	} else if len(existing) != len(v) {
		return &graph.ErrDimMismatch{Want: len(existing), Got: len(v)}
	} else {
		copy(e.vectors[id], v)
	}
	e.ann.invalidate()
	return nil
}

// GetVector returns the vector entity for node id and whether it is present (a copy).
func (e *DiskStorageEngine) GetVector(id uint64) ([]float32, bool) {
	v, ok := e.vectors[id]
	if !ok {
		return nil, false
	}
	return append([]float32(nil), v...), true
}

// DeleteVector removes the vector entity for node id (no-op when absent).
func (e *DiskStorageEngine) DeleteVector(id uint64) {
	if _, ok := e.vectors[id]; ok {
		delete(e.vectors, id)
		e.ann.invalidate()
	}
}

// AllVectors returns a copy of every stored vector keyed by node ID.
func (e *DiskStorageEngine) AllVectors() map[uint64][]float32 {
	out := make(map[uint64][]float32, len(e.vectors))
	for id, v := range e.vectors {
		out[id] = append([]float32(nil), v...)
	}
	return out
}

// SearchVector performs an approximate nearest-neighbour search over the engine's stored vectors and returns up to k hits
// nearest-first under q. The HNSW index is rebuilt transparently after any vector mutation, so results reflect current state.
func (e *DiskStorageEngine) SearchVector(q []float32, opts graph.VectorQuery) ([]graph.VectorHit, error) {
	if len(q) == 0 {
		return nil, graph.ErrEmptyVector
	}
	k := opts.K
	if k <= 0 {
		k = 10
	}
	metric := opts.Metric
	if metric == 0 {
		metric = vectordb.Cosine
	}
	vecs := e.AllVectors()
	idx, dim := e.ann.build(vecs, metric, opts.M, opts.EfConstruction)
	res := idx.Search(q, k, opts.Ef)
	hits := make([]graph.VectorHit, 0, len(res))
	for _, r := range res {
		if dim > 0 && math.IsInf(r.Distance, 0) {
			continue // zero-norm vector under cosine: distance undefined; skip rather than rank it oddly
		}
		hits = append(hits, graph.VectorHit{ID: r.ID, Distance: r.Distance})
	}
	return hits, nil
}
