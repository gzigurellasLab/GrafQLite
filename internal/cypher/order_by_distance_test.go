package cypher

import (
	"fmt"
	"math"
	"sort"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// cosineDistance is 1 - cos(a,b), the ascending distance used by vectordb.Cosine; smaller means more similar. It mirrors the
// order of `<->` so that the test can calculate the expected rows.
func cosineDistance(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return math.Inf(1)
	}
	return 1 - dot/(math.Sqrt(na)*math.Sqrt(nb))
}

// detVec returns a deterministic, well-spread vector for index i.
func detVec(i int) []float64 {
	v := make([]float64, 8)
	for d := range v {
		v[d] = math.Sin(float64(i*7+d)*1.3 + 0.5)
	}
	return v
}

// buildVectorFixture creates n labelled nodes each carrying a distinct embedding (as an []any property) plus the matching stored
// vector, as writes through Cypher do.
func buildVectorFixture(t *testing.T, n int) (*graph.Graph, [][]float64) {
	t.Helper()
	g := graph.New()
	vecs := make([][]float64, n)
	for i := 0; i < n; i++ {
		v := detVec(i)
		vecs[i] = v
		list := make([]any, len(v))
		for j, x := range v {
			list[j] = x
		}
		id, err := g.AddNode([]string{"Doc"}, graph.Properties{
			"id":        int64(i),
			"score":     int64(i % 5),
			"title":     fmt.Sprintf("doc-%d", i),
			"embedding": list,
		})
		if err != nil {
			t.Fatal(err)
		}
		f32 := make([]float32, len(v))
		for j, x := range v {
			f32[j] = float32(x)
		}
		if err := g.SetVector(id, f32); err != nil {
			t.Fatal(err)
		}
	}
	return g, vecs
}

func queryParam(v []float64) Params {
	l := make([]any, len(v))
	for i, x := range v {
		l[i] = x
	}
	return Params{"q": l}
}

// TestOrderByDistanceTopK verifies that ORDER BY with LIMIT returns exactly the k nearest nodes by ascending
// cosine distance to the query, matching an independent brute-force ranking.
func TestOrderByDistanceTopK(t *testing.T) {
	const n = 64
	g, vecs := buildVectorFixture(t, n)

	query := detVec(1024) // distinct from every node vector
	res := runP(t, g, `MATCH (d:Doc) RETURN d.id ORDER BY d.embedding <-> $q LIMIT 8`, queryParam(query))
	if got := len(res.Rows); got != 8 {
		t.Fatalf("want 8 rows, got %d", got)
	}

	type ranked struct {
		idx  int
		dist float64
	}
	all := make([]ranked, n)
	for i := range vecs {
		all[i] = ranked{i, cosineDistance(vecs[i], query)}
	}
	sort.Slice(all, func(a, b int) bool { return all[a].dist < all[b].dist })

	want := make([]int64, 8)
	for j := 0; j < 8; j++ {
		want[j] = int64(all[j].idx)
	}
	got := col(res, 0)
	for j := range want {
		if got[j].(int64) != want[j] {
			t.Fatalf("rank %d: got id %v, want %d (dist %.5f)", j+1, got[j], want[j], all[j].dist)
		}
	}
}

// TestOrderByDistanceWithWhere verifies that a WHERE filter is applied before LIMIT: the result has the k nearest nodes that satisfy it.
func TestOrderByDistanceWithWhere(t *testing.T) {
	const n = 64
	g, vecs := buildVectorFixture(t, n)

	query := detVec(2048)
	// Only nodes whose score is even (score == i%5 in {0,2,4}) may appear.
	res := runP(t, g, `MATCH (d:Doc) WHERE d.score % 2 = 0 RETURN d.id ORDER BY d.embedding <-> $q LIMIT 6`, queryParam(query))
	if got := len(res.Rows); got != 6 {
		t.Fatalf("want 6 rows, got %d", got)
	}

	type ranked struct {
		idx  int
		dist float64
	}
	var all []ranked
	for i := range vecs {
		if i%5%2 == 0 { // score = i%5 is even
			all = append(all, ranked{i, cosineDistance(vecs[i], query)})
		}
	}
	sort.Slice(all, func(a, b int) bool { return all[a].dist < all[b].dist })

	want := make([]int64, 6)
	for j := 0; j < 6 && j < len(all); j++ {
		want[j] = int64(all[j].idx)
	}
	got := col(res, 0)
	for j := range want {
		if got[j].(int64) != want[j] {
			t.Fatalf("rank %d: got id %v, want %d (dist %.5f)", j+1, got[j], want[j], all[j].dist)
		}
	}
}

// TestOrderByDistanceLabelFilter verifies that a labelled MATCH restricts the rows to that label.
func TestOrderByDistanceLabelFilter(t *testing.T) {
	const n = 48
	g, vecs := buildVectorFixture(t, n)
	// Add decoy nodes under a different label with vectors; they must never appear for a :Doc search.
	for i := 0; i < n; i++ {
		v := detVec(5000 + i)
		id, err := g.AddNode([]string{"Other"}, graph.Properties{"id": int64(1000 + i)})
		if err != nil {
			t.Fatal(err)
		}
		f32 := make([]float32, len(v))
		for j, x := range v {
			f32[j] = float32(x)
		}
		if err := g.SetVector(id, f32); err != nil {
			t.Fatal(err)
		}
	}

	query := detVec(7) // identical to doc node 7's vector -> node 7 must be the nearest :Doc
	res := runP(t, g, `MATCH (d:Doc) RETURN d.id ORDER BY d.embedding <-> $q LIMIT 3`, queryParam(query))
	if got := len(res.Rows); got != 3 {
		t.Fatalf("want 3 rows, got %d", got)
	}
	if got := col(res, 0)[0].(int64); got != 7 {
		t.Fatalf("nearest :Doc should be id 7, got %v (decoy leaked?)", got)
	}

	type ranked struct {
		idx  int
		dist float64
	}
	all := make([]ranked, n)
	for i := range vecs {
		all[i] = ranked{i, cosineDistance(vecs[i], query)}
	}
	sort.Slice(all, func(a, b int) bool { return all[a].dist < all[b].dist })
	got := col(res, 0)
	for j := 0; j < 3; j++ {
		if got[j].(int64) != int64(all[j].idx) {
			t.Fatalf("rank %d: got id %v, want %d", j+1, got[j], all[j].idx)
		}
	}
}

// TestOrderByDistancePipelineComposition verifies that match, filter, projection, order and limit work together: a
// WHERE filter, several projected columns including the computed distance, all ordered by vector similarity with a LIMIT.
func TestOrderByDistancePipelineComposition(t *testing.T) {
	const n = 64
	g, vecs := buildVectorFixture(t, n)

	query := detVec(3072)
	res := runP(t, g, `MATCH (d:Doc) WHERE d.score > 1 RETURN d.title, d.embedding <-> $q AS score ORDER BY d.embedding <-> $q LIMIT 4`, queryParam(query))
	if got := len(res.Rows); got != 4 {
		t.Fatalf("want 4 rows, got %d", got)
	}
	if len(res.Columns) != 2 || res.Columns[1] != "score" {
		t.Fatalf("unexpected columns: %v", res.Columns)
	}

	type ranked struct {
		idx  int
		dist float64
	}
	var all []ranked
	for i := range vecs {
		if i%5 > 1 { // score = i%5 in {2,3,4}
			all = append(all, ranked{i, cosineDistance(vecs[i], query)})
		}
	}
	sort.Slice(all, func(a, b int) bool { return all[a].dist < all[b].dist })
	if len(all) > 4 && math.Abs(all[3].dist-all[4].dist) < 1e-5 {
		t.Skipf("near-tie at Top-K boundary (%.6f vs %.6f); ordering is precision-dependent", all[3].dist, all[4].dist)
	}

	for j := 0; j < 4; j++ {
		title := res.Rows[j][0].(string)
		if title != fmt.Sprintf("doc-%d", all[j].idx) {
			t.Fatalf("rank %d: title %q, want doc-%d (dist %.5f)", j+1, title, all[j].idx, all[j].dist)
		}
		dist, ok := res.Rows[j][1].(float64)
		if !ok || math.Abs(dist-all[j].dist) > 1e-3 {
			t.Fatalf("rank %d: distance %v not close to %.5f", j+1, res.Rows[j][1], all[j].dist)
		}
	}
}

// TestOrderByDistanceTraversal verifies a longer pattern: a vector-anchored node reached as the first element of a
// relationship pattern, where the connected endpoint is bound per candidate and Top-K orders by the anchor's similarity.
func TestOrderByDistanceTraversal(t *testing.T) {
	const n = 48
	g := graph.New()
	docID := make([]uint64, n)
	for i := 0; i < n; i++ {
		id, err := g.AddNode([]string{"Doc"}, graph.Properties{"id": int64(i)})
		if err != nil {
			t.Fatal(err)
		}
		docID[i] = id
	}
	vecs := make([][]float64, n)
	for i := 0; i < n; i++ {
		v := detVec(i)
		vecs[i] = v
		list := make([]any, len(v))
		for j, x := range v {
			list[j] = x
		}
		cid, err := g.AddNode([]string{"Chunk"}, graph.Properties{
			"title":     fmt.Sprintf("chunk-%d", i),
			"embedding": list,
		})
		if err != nil {
			t.Fatal(err)
		}
		f32 := make([]float32, len(v))
		for j, x := range v {
			f32[j] = float32(x)
		}
		if err := g.SetVector(cid, f32); err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddRel("HAS", cid, docID[i], nil); err != nil {
			t.Fatal(err)
		}
	}

	query := detVec(4096)
	res := runP(t, g, `MATCH (c:Chunk)-[:HAS]->(d:Doc) RETURN c.title, d.id AS did ORDER BY c.embedding <-> $q LIMIT 5`, queryParam(query))
	if got := len(res.Rows); got != 5 {
		t.Fatalf("want 5 rows, got %d", got)
	}

	type ranked struct {
		idx  int
		dist float64
	}
	all := make([]ranked, n)
	for i := range vecs {
		all[i] = ranked{i, cosineDistance(vecs[i], query)}
	}
	sort.Slice(all, func(a, b int) bool { return all[a].dist < all[b].dist })
	if math.Abs(all[4].dist-all[5].dist) < 1e-5 {
		t.Skipf("near-tie at Top-K boundary; ordering is precision-dependent")
	}

	for j := 0; j < 5; j++ {
		title, _ := res.Rows[j][0].(string)
		did, _ := res.Rows[j][1].(int64)
		if title != fmt.Sprintf("chunk-%d", all[j].idx) || did != int64(all[j].idx) {
			t.Fatalf("rank %d: got (%v,%v), want (chunk-%d, doc-%d)", j+1, res.Rows[j][0], res.Rows[j][1], all[j].idx, all[j].idx)
		}
	}
}

// TestOrderByDistanceSelectiveFilter verifies cost-based stage ordering under a highly selective predicate (matching exactly one node):
// the exact scan path must return that single surviving node correctly even though its embedding ranks last by similarity — a case
// where post-filtering an ANN window would drop it entirely.
func TestOrderByDistanceSelectiveFilter(t *testing.T) {
	const n = 64
	g, vecs := buildVectorFixture(t, n)

	query := detVec(5120)
	worst := 0 // node least similar to the query (largest cosine distance)
	for i := range vecs {
		if cosineDistance(vecs[i], query) > cosineDistance(vecs[worst], query) {
			worst = i
		}
	}

	q := make([]any, len(query))
	for i, x := range query {
		q[i] = x
	}
	res := runP(t, g, `MATCH (d:Doc) WHERE d.id = $want RETURN d.id ORDER BY d.embedding <-> $q LIMIT 10`, Params{
		"q":    q,
		"want": int64(worst),
	})
	if got := len(res.Rows); got != 1 {
		t.Fatalf("want exactly 1 row (the filtered node), got %d", got)
	}
	if id, _ := res.Rows[0][0].(int64); id != int64(worst) {
		t.Fatalf("filtered result should be the least-similar node id %d, got %v", worst, res.Rows[0][0])
	}
}

func TestOrderByDistanceKeepsTheNearestRows(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND range(1, 200) AS i CREATE (:Near {id: i, k: 1, v: [1.0, i / 10000.0], embedding: [1.0, i / 10000.0]})")
	run(t, g, "UNWIND range(1, 3) AS i CREATE (:Far {id: 1000 + i, k: 2, v: [0.1 * i, 1.0], embedding: [0.1 * i, 1.0]})-[:R]->(:X)")
	for _, property := range []string{"v", "embedding"} {
		for _, test := range []struct{ query, want string }{
			{"MATCH (n:Far) RETURN n.id ORDER BY %s LIMIT 2", "[[1003] [1002]]"},
			{"MATCH (n {k: 2}) RETURN n.id ORDER BY %s LIMIT 2", "[[1003] [1002]]"},
			{"MATCH (n)-[:R]->(x) RETURN n.id ORDER BY %s LIMIT 2", "[[1003] [1002]]"},
			{"MATCH (n:Near) RETURN n.id ORDER BY %s SKIP 150 LIMIT 2", "[[151] [152]]"},
			{"MATCH (n) RETURN n.id ORDER BY %s DESC SKIP 3 LIMIT 2", "[[1001] [1002]]"}, // null is first
			{"MATCH (n:X) RETURN n.id ORDER BY %s LIMIT 1", "[[<nil>]]"},
			{"MATCH (m:X) WITH count(m) AS c MATCH (n:Near) RETURN c, n.id ORDER BY %s LIMIT 1", "[[3 1]]"},
		} {
			query := fmt.Sprintf(test.query, "n."+property+" <-> [1.0, 0.0]")
			if got := fmt.Sprint(run(t, g, query).Rows); got != test.want {
				t.Errorf("%s:\n got %s\nwant %s", query, got, test.want)
			}
		}
	}
}
