package diskstorage

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

func TestSearchVectorUsesRequestedMetricAcrossCachedTopologies(t *testing.T) {
	e, err := NewDiskStorage(t.TempDir(), 32)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	for id, vector := range map[uint64][]float32{
		1: {1, 0},
		2: {0, 1},
		3: {2, 0},
	} {
		if err := e.SetVector(id, vector); err != nil {
			t.Fatal(err)
		}
	}
	query := []float32{1, 0}

	cosine, err := e.SearchVector(query, graph.VectorQuery{K: 3, Metric: vectordb.Cosine})
	if err != nil {
		t.Fatal(err)
	}
	l2, err := e.SearchVector(query, graph.VectorQuery{K: 3, Metric: vectordb.L2})
	if err != nil {
		t.Fatal(err)
	}
	inner, err := e.SearchVector(query, graph.VectorQuery{K: 3, Metric: vectordb.InnerProduct})
	if err != nil {
		t.Fatal(err)
	}

	if got := ids(cosine); len(got) != 3 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("cosine ranking = %v", got)
	}
	if got := ids(l2); len(got) != 3 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("l2 ranking = %v", got)
	}
	if got := ids(inner); len(got) != 3 || got[0] != 3 || got[1] != 1 {
		t.Fatalf("inner-product ranking = %v", got)
	}
}

func TestSearchVectorCachesRequestedHNSWConfiguration(t *testing.T) {
	e, err := NewDiskStorage(t.TempDir(), 32)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	for id, vector := range map[uint64][]float32{
		1: {1, 0},
		2: {0, 1},
		3: {2, 0},
	} {
		if err := e.SetVector(id, vector); err != nil {
			t.Fatal(err)
		}
	}
	query := []float32{1, 0}

	if _, err := e.SearchVector(query, graph.VectorQuery{K: 2, Metric: vectordb.Cosine}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SearchVector(query, graph.VectorQuery{K: 2, Metric: vectordb.Cosine, M: 8, EfConstruction: 32}); err != nil {
		t.Fatal(err)
	}

	if got := len(e.ann.indexes); got != 2 {
		t.Fatalf("cached HNSW configurations = %d, want 2", got)
	}
	if _, ok := e.ann.indexes[annKey{metric: vectordb.Cosine, m: 8, efConstruction: 32}]; !ok {
		t.Fatal("custom HNSW configuration was not retained in the cache key")
	}
}

func ids(hits []graph.VectorHit) []uint64 {
	result := make([]uint64, len(hits))
	for i, hit := range hits {
		result[i] = hit.ID
	}
	return result
}
