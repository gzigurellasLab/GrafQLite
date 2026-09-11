package vectordb

import (
	"math"
	"math/rand/v2"
	"testing"
)

// genVectors returns n vectors of the given dimension arranged on a smooth, connected ring-manifold (mimicking real
// embeddings that lie on a low-dimensional structure), drawn from a fixed seed so results are reproducible. Points sit at
// evenly spaced angles around a circle embedded in the ambient space plus small gaussian noise: nearest neighbors are their
// angularly-adjacent points (unambiguous ground truth) while the manifold stays topologically connected end-to-end, which is
// exactly the regime HNSW is designed for.
func genVectors(n, dim int, rng *rand.Rand) (map[uint64][]float32, []uint64) {
	vecs := make(map[uint64][]float32, n)
	ids := make([]uint64, 0, n)
	for i := uint64(1); i <= uint64(n); i++ {
		angle := float64(i) / float64(n) * 2 * math.Pi // evenly spaced around the ring
		c, s := math.Cos(angle), math.Sin(angle)
		v := make([]float32, dim)
		for d := range v {
			switch {
			case d == 0:
				v[d] = float32(c) // primary ring axis
			case d == 1:
				v[d] = float32(s) // secondary ring axis
			default:
				// fill remaining dims with a smooth, index-dependent signal so distinct points differ but stay close to
				// their angular neighbors (keeps the manifold connected and distances informative).
				v[d] = float32(0.5*math.Sin(float64(d)*angle) + 0.5*math.Cos(2*float64(d)*angle))
			}
			v[d] += rng.Float32()*0.02 - 0.01 // small noise
		}
		vecs[i] = v
		ids = append(ids, i)
	}
	return vecs, ids
}

// exactTopK brute-forces the k closest IDs to query under metric, used as ground truth for recall.
func exactTopK(vecs map[uint64][]float32, query []float32, k int, metric Metric) []uint64 {
	all := make([]idDist, 0, len(vecs))
	for id, v := range vecs {
		all = append(all, idDist{id: id, d: Distance(metric, query, v)})
	}
	sortByIDDistance(all) // reuse the package sorter (ascending distance)
	out := make([]uint64, 0, k)
	for i := 0; i < len(all) && i < k; i++ {
		out = append(out, all[i].id)
	}
	return out
}

// recallAtK returns the fraction of exactTopK's top-k IDs that also appear in got.
func recallAtK(exact, got []uint64, k int) float64 {
	if len(got) == 0 {
		return 0
	}
	set := make(map[uint64]struct{}, len(got))
	for _, id := range got {
		set[id] = struct{}{}
	}
	hits := 0
	n := k
	if n > len(exact) {
		n = len(exact)
	}
	for i := 0; i < n; i++ {
		if _, ok := set[exact[i]]; ok {
			hits++
		}
	}
	return float64(hits) / float64(n)
}

func TestSegmentStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/vec.seg"

	const dim = 16
	rng := rand.New(rand.NewPCG(7, 1))
	vecs, _ := genVectors(500, dim, rng)

	s1 := New(path, dim)
	for id, v := range vecs {
		if err := s1.Put(id, v); err != nil {
			t.Fatalf("Put %d: %v", id, err)
		}
	}
	if err := s1.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	s2 := New(path, dim)
	if err := s2.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if s2.Count() != 500 {
		t.Fatalf("count = %d, want 500", s2.Count())
	}
	for id, v := range vecs {
		got, ok := s2.Get(id)
		if !ok {
			t.Fatalf("missing vector for node %d after reload", id)
		}
		if len(got) != dim || got[0] != v[0] || got[dim-1] != v[dim-1] {
			t.Fatalf("vector mismatch for node %d after reload", id)
		}
	}

	// Removing and re-saving must shrink the file.
	s2.Remove(5)
	if s2.Has(5) {
		t.Fatal("node 5 still present after Remove")
	}
	if err := s2.Save(); err != nil {
		t.Fatalf("Save after remove: %v", err)
	}
	s3 := New(path, dim)
	if err := s3.Open(); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if s3.Count() != 499 || s3.Has(5) {
		t.Fatalf("remove not persisted: count=%d has5=%v", s3.Count(), s3.Has(5))
	}
}

func TestHNSWRecall(t *testing.T) {
	const dim = 32
	const n = 2000
	rng := rand.New(rand.NewPCG(42, 9))
	vecs, ids := genVectors(n, dim, rng)

	store := New(t.TempDir()+"/vec.seg", dim)
	for id, v := range vecs {
		if err := store.Put(id, v); err != nil {
			t.Fatalf("Put %d: %v", id, err)
		}
	}

	cfg := Config{M: 16, EfConstruction: 48, Metric: Cosine}
	ix := NewIndex(cfg, store)
	ix.Rebuild() // bulk build from the segment store + connectivity repair (the canonical Omni-RAG load path)
	if ix.Count() != n {
		t.Fatalf("index count = %d, want %d", ix.Count(), n)
	}

	const k = 10
	const ef = 128 // generous candidate window: ANN recall is a tunable, acceptable-quality metric rather than exactness
	const queries = 60
	var totalRecall float64
	selfHits := 0
	for q := 0; q < queries; q++ {
		queryID := ids[(q*37)%n] // spread across the set deterministically
		query := vecs[queryID]

		exact := exactTopK(vecs, query, k, Cosine)
		got := ix.Search(query, k, ef)
		if len(got) == 0 {
			t.Fatalf("query %d: empty result", q)
		}
		gotIDs := make([]uint64, len(got))
		for i, r := range got {
			gotIDs[i] = r.ID
		}
		totalRecall += recallAtK(exact, gotIDs, k)
		for _, id := range gotIDs {
			if id == queryID {
				selfHits++
				break
			}
		}
	}
	recall := totalRecall / queries
	t.Logf("aggregate recall@%d = %.3f (self-hit %d/%d)", k, recall, selfHits, queries)
	if recall < 0.95 {
		t.Fatalf("recall@%d = %.3f, want >= 0.95", k, recall)
	}

	// Distances must be non-decreasing in the returned ranking.
	got := ix.Search(vecs[ids[0]], k, ef)
	for i := 1; i < len(got); i++ {
		if got[i].Distance < got[i-1].Distance {
			t.Fatalf("results not sorted by distance at %d: %.6f after %.6f", i, got[i].Distance, got[i-1].Distance)
		}
	}
}

func TestHNSWPersistence(t *testing.T) {
	const dim = 24
	const n = 800
	rng := rand.New(rand.NewPCG(3, 5))
	vecs, ids := genVectors(n, dim, rng)

	buildStorePath := t.TempDir() + "/v.seg"
	hnswPath := t.TempDir() + "/index.hnsw"

	s1 := New(buildStorePath, dim)
	for id, v := range vecs {
		if err := s1.Put(id, v); err != nil {
			t.Fatalf("Put %d: %v", id, err)
		}
	}
	if err := s1.Save(); err != nil {
		t.Fatalf("Save store: %v", err)
	}
	cfg := Config{M: 12, EfConstruction: 40, Metric: L2}
	ix1 := NewIndex(cfg, s1)
	ix1.Rebuild() // canonical load path (bulk build + connectivity repair)
	if err := ix1.SaveFile(hnswPath); err != nil {
		t.Fatalf("SaveFile: %v", err)
	}
	q := vecs[ids[n/2]]
	before := ix1.Search(q, 5, 32)

	// Reload into a fresh store + index and confirm identical top-k.
	s2 := New(buildStorePath, dim)
	if err := s2.Open(); err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	ix2 := NewIndex(cfg, s2)
	if err := ix2.LoadFile(hnswPath); err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if ix2.Count() != n {
		t.Fatalf("reloaded count = %d, want %d", ix2.Count(), n)
	}
	after := ix2.Search(q, 5, 32)
	if len(before) != len(after) {
		t.Fatalf("result length changed after reload: %d vs %d", len(before), len(after))
	}
	for i := range before {
		if before[i].ID != after[i].ID || math.Abs(before[i].Distance-after[i].Distance) > 1e-9 {
			t.Fatalf("reload mismatch at rank %d: (%d,%.6f) vs (%d,%.6f)", i, before[i].ID, before[i].Distance, after[i].ID, after[i].Distance)
		}
	}

	// Lazy removal must be honored by search and survive a rebuild.
	if !ix2.Remove(ids[0]) {
		t.Fatal("Remove of a live node reported false")
	}
	for _, r := range ix2.Search(vecs[ids[0]], 5, 32) {
		if r.ID == ids[0] {
			t.Fatalf("tombstoned node %d still returned by search", ids[0])
		}
	}
	ix2.Rebuild()
	for _, r := range ix2.Search(vecs[ids[0]], 5, 32) {
		if r.ID == ids[0] {
			t.Fatalf("node %d returned after rebuild despite prior removal", ids[0])
		}
	}
}
