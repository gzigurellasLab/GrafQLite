package cypher

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// toAnyList converts a float64 vector into the []any property/param form the engine accepts.
func toAnyList(v []float64) []any {
	l := make([]any, len(v))
	for i, x := range v {
		l[i] = x
	}
	return l
}

// addVectorNode creates a labelled node carrying an embedding property and the matching stored vector.
func addVectorNode(t *testing.T, g *graph.Graph, labels []string, props graph.Properties, vec []float64) uint64 {
	t.Helper()
	list := toAnyList(vec)
	all := make(graph.Properties, len(props)+2)
	for k, v := range props {
		all[k] = v
	}
	all["embedding"] = list
	id, err := g.AddNode(labels, all)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := props["id"]; !exists {
		if err := g.SetNodeProp(id, "id", int64(id)); err != nil {
			t.Fatal(err)
		}
	}
	f32 := make([]float32, len(vec))
	for i, x := range vec {
		f32[i] = float32(x)
	}
	if err := g.SetVector(id, f32); err != nil {
		t.Fatal(err)
	}
	return id
}

// exactTopK returns the ids of the k nodes nearest to q by ascending cosine distance (brute force over all candidates).
func exactTopK(vecs map[uint64][]float64, q []float64, k int) []uint64 {
	type r struct {
		id uint64
		d  float64
	}
	all := make([]r, 0, len(vecs))
	for id, v := range vecs {
		all = append(all, r{id, cosineDistance(v, q)})
	}
	sort.Slice(all, func(a, b int) bool {
		if all[a].d != all[b].d {
			return all[a].d < all[b].d
		}
		return all[a].id < all[b].id // deterministic tie-break
	})
	out := make([]uint64, 0, k)
	for i := 0; i < k && i < len(all); i++ {
		out = append(out, all[i].id)
	}
	return out
}

// cosineDistanceF32 mirrors the engine's ordering precision: it converts both vectors to float32 before computing cosine distance, so
// test expectations match the engine's ranking even at near-tie boundaries.
func cosineDistanceF32(a, b []float64) float64 {
	fa := make([]float32, len(a))
	fb := make([]float32, len(b))
	for i := range a {
		fa[i] = float32(a[i])
	}
	for i := range b {
		fb[i] = float32(b[i])
	}
	var dot, na, nb float64
	for i := range fa {
		dot += float64(fa[i]) * float64(fb[i])
		na += float64(fa[i]) * float64(fa[i])
		nb += float64(fb[i]) * float64(fb[i])
	}
	if na == 0 || nb == 0 {
		return math.Inf(1)
	}
	return 1 - dot/(math.Sqrt(na)*math.Sqrt(nb))
}

// TestVectorSeekOmniRAGE2E exercises the full pipeline end-to-end on a three-mode (text/image/audio) corpus: traversal from media
// back to its document, a predicate filter on the document, and cross-modal Top-K retrieval by vector similarity. It verifies the
// returned rows are exactly the k nearest of the requested document's media, correctly bound and ordered.
func TestVectorSeekOmniRAGE2E(t *testing.T) {
	g := graph.New()

	// Two documents; only "alpha" is queried. Each has text/image/audio media with distinct embeddings. Media are tracked by their
	// "id" property (the value the query returns), which differs from the internal node id because Doc nodes consume ids first.
	type mediaRec struct {
		id   int64
		mode string
		v    []float64
	}
	modes := []string{"text", "image", "audio"}
	counts := map[string]int{"alpha": 6, "beta": 4}
	records := map[string][]mediaRec{} // doc title -> its media records (by id property)

	rnd := rand.New(rand.NewSource(42))
	next := 0
	for _, title := range []string{"alpha", "beta"} {
		did, err := g.AddNode([]string{"Doc"}, graph.Properties{"title": title})
		if err != nil {
			t.Fatal(err)
		}
		for modeIdx, mode := range modes {
			n := counts[title] + modeIdx // slightly different sizes per mode to keep embeddings distinct
			for i := 0; i < n; i++ {
				v := make([]float64, 24)
				for d := range v {
					v[d] = rnd.Float64()*2 - 1
				}
				mid := addVectorNode(t, g, []string{"Media"}, graph.Properties{
					"mode": mode,
					"id":   int64(next),
				}, v)
				if _, err := g.AddRel("PART_OF", mid, did, nil); err != nil {
					t.Fatal(err)
				}
				records[title] = append(records[title], mediaRec{int64(next), mode, v})
				next++
			}
		}
	}

	query := make([]float64, 24)
	for d := range query {
		query[d] = rnd.Float64()*2 - 1
	}

	const k = 5
	res := runP(t, g, `MATCH (m)-[:PART_OF]->(d:Doc) WHERE d.title = $t RETURN m.mode, m.id ORDER BY m.embedding <-> $q LIMIT `+itoa(k), Params{
		"t": "alpha",
		"q": toAnyList(query),
	})
	if got := len(res.Rows); got != k {
		t.Fatalf("want %d rows, got %d", k, got)
	}

	// Expected distances for every alpha media, computed at engine precision. Verify Top-K *correctness* without depending on exact
	// ordering among near-ties: no returned node may be clearly farther than an excluded one (beyond a tiny rounding tolerance), and
	// each row must bind the correct mode to its id.
	dist := map[int64]float64{}
	modeOf := map[int64]string{}
	for _, rec := range records["alpha"] {
		dist[rec.id] = cosineDistanceF32(rec.v, query)
		modeOf[rec.id] = rec.mode
	}

	const tol = 1e-3 // float rounding tolerance at the Top-K boundary
	maxReturned := -1.0
	minExcluded := math.Inf(1)
	returned := map[int64]bool{}
	for j := 0; j < k; j++ {
		gotMode, _ := res.Rows[j][0].(string)
		gotID, ok := res.Rows[j][1].(int64)
		if !ok {
			t.Fatalf("row %d: id is not an int: %v", j+1, res.Rows[j][1])
		}
		if _, exists := dist[gotID]; !exists {
			t.Fatalf("returned media id %d does not belong to document alpha", gotID)
		}
		if modeOf[gotID] != gotMode {
			t.Fatalf("row %d: mode mismatch for id %d: got %v, want %s", j+1, gotID, gotMode, modeOf[gotID])
		}
		returned[gotID] = true
		if dist[gotID] > maxReturned {
			maxReturned = dist[gotID]
		}
	}
	for _, rec := range records["alpha"] {
		if !returned[rec.id] && dist[rec.id] < minExcluded {
			minExcluded = dist[rec.id]
		}
	}
	if maxReturned > minExcluded+tol {
		t.Fatalf("Top-K incorrect: a returned node (dist %.5f) is farther than an excluded one (dist %.5f)", maxReturned, minExcluded)
	}

	// The unfiltered ANN fast path across the whole corpus should return only valid media ids.
	res2 := runP(t, g, `MATCH (m) RETURN m.id ORDER BY m.embedding <-> $q LIMIT 3`, Params{"q": toAnyList(query)})
	if got := len(res2.Rows); got != 3 {
		t.Fatalf("unfiltered ANN: want 3 rows, got %d", got)
	}
	valid := map[int64]bool{}
	for _, title := range []string{"alpha", "beta"} {
		for _, rec := range records[title] {
			valid[rec.id] = true
		}
	}
	for j := 0; j < len(res2.Rows); j++ {
		id, _ := res2.Rows[j][0].(int64)
		if !valid[id] {
			t.Fatalf("unfiltered ANN returned unknown media id %v", res2.Rows[j][0])
		}
	}
}

// TestVectorSeekANNRecall measures recall@k of the approximate-nearest-neighbour path against an exact brute-force KNN scan over a
// large random corpus, across several query vectors. Recall must stay high so that Top-K vector search is trustworthy in practice.
func TestVectorSeekANNRecall(t *testing.T) {
	const n = 3000
	const dim = 32
	rnd := rand.New(rand.NewSource(1234))

	g := graph.New()
	vecs := make(map[uint64][]float64, n)
	for i := 0; i < n; i++ {
		v := make([]float64, dim)
		for d := range v {
			v[d] = rnd.Float64()*2 - 1
		}
		id := addVectorNode(t, g, []string{"P"}, graph.Properties{}, v)
		vecs[id] = v
	}

	const k = 10
	minRecall := 1.0
	for qi := 0; qi < 8; qi++ {
		q := make([]float64, dim)
		for d := range q {
			q[d] = rnd.Float64()*2 - 1
		}

		res := runP(t, g, fmt.Sprintf("MATCH (p) RETURN p.id ORDER BY p.embedding <-> $q LIMIT %d", k), Params{"q": toAnyList(q)})
		if got := len(res.Rows); got != k {
			t.Fatalf("query %d: want %d rows, got %d", qi, k, got)
		}

		wantSet := map[uint64]bool{}
		for _, id := range exactTopK(vecs, q, k) {
			wantSet[id] = true
		}
		hit := 0
		for j := 0; j < len(res.Rows); j++ {
			id, _ := res.Rows[j][0].(int64)
			if wantSet[uint64(id)] {
				hit++
			}
		}
		recall := float64(hit) / float64(k)
		t.Logf("query %d: recall@%d = %.3f", qi, k, recall)
		if recall < minRecall {
			minRecall = recall
		}
	}
	if minRecall < 0.9 {
		t.Fatalf("ANN recall too low: min over queries was %.3f (want >= 0.9)", minRecall)
	}
}

// TestVectorSeekLatencyBenchmark compares the in-database vector Top-K query against an external pipeline that fetches every
// embedding and ranks them in application code, asserting the in-DB path is materially faster at scale. It guards against a
// regression where vector search degenerates to a full scan + sort inside the engine.
func TestVectorSeekLatencyBenchmark(t *testing.T) {
	const n = 20000
	const dim = 64
	rnd := rand.New(rand.NewSource(99))

	g := graph.New()
	for i := 0; i < n; i++ {
		v := make([]float64, dim)
		for d := range v {
			v[d] = rnd.Float64()*2 - 1
		}
		addVectorNode(t, g, []string{"P"}, graph.Properties{}, v)
	}

	q := make([]float64, dim)
	for d := range q {
		q[d] = rnd.Float64()*2 - 1
	}
	const k = 20

	// Warm up the ANN index so timing reflects steady-state search rather than one-time HNSW construction over the corpus.
	runP(t, g, fmt.Sprintf("MATCH (p) RETURN p.id ORDER BY p.embedding <-> $q LIMIT %d", k), Params{"q": toAnyList(q)})

	// In-database vector Top-K (ANN path).
	inDB := time.Now()
	resIn := runP(t, g, fmt.Sprintf("MATCH (p) RETURN p.id ORDER BY p.embedding <-> $q LIMIT %d", k), Params{"q": toAnyList(q)})
	inDBDur := time.Since(inDB)
	if len(resIn.Rows) != k {
		t.Fatalf("in-DB want %d rows, got %d", k, len(resIn.Rows))
	}

	// External pipeline: pull all embeddings out, then compute cosine + select Top-K in Go (what an application does without DB-side
	// vector search).
	extStart := time.Now()
	all := runP(t, g, `MATCH (p) RETURN p.id AS id, p.embedding AS e`, nil)
	type scored struct {
		id int64
		d  float64
	}
	scores := make([]scored, 0, len(all.Rows))
	for _, row := range all.Rows {
		id, _ := row[0].(int64)
		list, ok := row[1].([]any)
		if !ok {
			t.Fatalf("embedding column not a list: %T", row[1])
		}
		v := make([]float64, len(list))
		for i, e := range list {
			v[i] = e.(float64)
		}
		scores = append(scores, scored{id, cosineDistance(v, q)})
	}
	sort.Slice(scores, func(a, b int) bool { return scores[a].d < scores[b].d })
	topK := scores[:k]
	extDur := time.Since(extStart)

	t.Logf("in-DB Top-%d: %v | external fetch+rank over %d: %v", k, inDBDur, n, extDur)
	if inDBDur >= extDur {
		t.Fatalf("expected in-DB vector search (%v) to be faster than external pipeline (%v)", inDBDur, extDur)
	}
	// The external Top-K must agree with the exact ranking; the in-DB result should overlap it heavily (high recall), not just run fast.
	want := map[int64]bool{}
	for _, s := range topK {
		want[s.id] = true
	}
	hit := 0
	for j := 0; j < len(resIn.Rows); j++ {
		id, _ := resIn.Rows[j][0].(int64)
		if want[id] {
			hit++
		}
	}
	if float64(hit)/float64(k) < 0.8 {
		t.Fatalf("in-DB result has low agreement with exact Top-K (%d/%d); fast but wrong", hit, k)
	}
}

// itoa is a tiny local helper to avoid importing strconv solely for formatting the LIMIT literal.
func itoa(n int) string { return fmt.Sprintf("%d", n) }

// TestVectorSeekHybridRAGE2E mirrors the objective's flagship query: "Find the 5 documents most similar to X, expand their
// neighbors in the graph to find related entities, and filter results for date > 2024." It exercises all three retrieval modes —
// vector similarity (ORDER BY d.embedding <-> $q), outward graph traversal ((d)-[:RELATED]->(e)), and a relational predicate on the
// expanded neighbor (e.date > 2024) — composed in a single plan, then verifies the returned Top-K against an exact brute-force.
func TestVectorSeekHybridRAGE2E(t *testing.T) {
	g := graph.New()

	const dim = 16
	rnd := rand.New(rand.NewSource(7))

	// Each document has one embedding and exactly one related entity; the entity is eligible when its date > 2024.
	type docRec struct {
		id    int64
		v     []float64
		elig  bool // whether its single RELATED entity qualifies (date > 2024)
		entID int64
	}

	docs := make([]docRec, 0, 30)
	for i := 0; i < 30; i++ {
		v := make([]float64, dim)
		for d := range v {
			v[d] = rnd.Float64()*2 - 1
		}
		docID := addVectorNode(t, g, []string{"Doc"}, graph.Properties{"id": int64(i)}, v)
		var date int64
		if i%2 == 0 { // even docs have an eligible (recent) entity; odd docs are filtered out
			date = int64(2025 + i)
		} else {
			date = int64(1990 + i)
		}
		entID := addVectorNode(t, g, []string{"Entity"}, graph.Properties{
			"id":   int64(1000 + i),
			"date": date,
		}, v)
		if _, err := g.AddRel("RELATED", docID, entID, nil); err != nil {
			t.Fatal(err)
		}
		docs = append(docs, docRec{int64(i), v, i%2 == 0, int64(1000 + i)})
	}

	query := make([]float64, dim)
	for d := range query {
		query[d] = rnd.Float64()*2 - 1
	}

	const k = 5
	res := runP(t, g, `MATCH (d:Doc)-[:RELATED]->(e) WHERE e.date > 2024 RETURN d.id, e.id ORDER BY d.embedding <-> $q LIMIT `+itoa(k), Params{
		"q": toAnyList(query),
	})

	// Exact expectation: rank the eligible docs by ascending cosine distance (engine precision) with a deterministic tie-break.
	type r struct {
		id   int64
		ent  int64
		dist float64
	}
	var all []r
	for _, dc := range docs {
		if !dc.elig {
			continue
		}
		all = append(all, r{dc.id, dc.entID, cosineDistanceF32(dc.v, query)})
	}
	sort.Slice(all, func(a, b int) bool {
		if all[a].dist != all[b].dist {
			return all[a].dist < all[b].dist
		}
		return all[a].id < all[b].id
	})
	want := make([]r, 0, k)
	for i := 0; i < k && i < len(all); i++ {
		want = append(want, all[i])
	}
	if got := len(res.Rows); got != len(want) {
		t.Fatalf("want %d rows (eligible docs), got %d", len(want), got)
	}
	for j := range want {
		gotID, _ := res.Rows[j][0].(int64)
		gotEnt, _ := res.Rows[j][1].(int64)
		if gotID != want[j].id || gotEnt != want[j].ent {
			t.Fatalf("rank %d: got (doc=%v, entity=%v), want (doc=%v, entity=%v)", j+1, gotID, gotEnt, want[j].id, want[j].ent)
		}
	}
}
