package graph

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

func TestSearchVectorUsesRequestedMetric(t *testing.T) {
	s := NewInMemory()
	for id, vector := range map[uint64][]float32{
		0: {1, 0},
		1: {0, 1},
		2: {2, 0},
	} {
		if err := s.SetVector(id, vector); err != nil {
			t.Fatalf("SetVector(%d): %v", id, err)
		}
	}

	cosine, err := s.SearchVector([]float32{1, 0}, VectorQuery{K: 3, Metric: vectordb.Cosine})
	if err != nil {
		t.Fatalf("cosine search: %v", err)
	}
	if len(cosine) != 3 || cosine[0].ID != 0 || cosine[1].ID != 2 {
		t.Fatalf("cosine ranking = %#v, want IDs 0, 2, 1", cosine)
	}

	l2, err := s.SearchVector([]float32{1, 0}, VectorQuery{K: 3, Metric: vectordb.L2})
	if err != nil {
		t.Fatalf("L2 search: %v", err)
	}
	if len(l2) != 3 || l2[0].ID != 0 || l2[1].ID != 2 || l2[2].ID != 1 {
		t.Fatalf("L2 ranking = %#v, want IDs 0, 2, 1", l2)
	}
	if math.Abs(l2[2].Distance-2) > 1e-9 {
		t.Fatalf("L2 distance for orthogonal vector = %v, want 2", l2[2].Distance)
	}

	inner, err := s.SearchVector([]float32{1, 0}, VectorQuery{K: 3, Metric: vectordb.InnerProduct})
	if err != nil {
		t.Fatalf("inner-product search: %v", err)
	}
	if len(inner) != 3 || inner[0].ID != 2 || inner[1].ID != 0 || inner[2].ID != 1 {
		t.Fatalf("inner-product ranking = %#v, want IDs 2, 0, 1", inner)
	}
}
