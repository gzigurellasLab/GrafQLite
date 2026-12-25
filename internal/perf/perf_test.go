// Package perf contains reproducible, bounded performance probes. These are
// intentionally small enough for CI and large enough to expose accidental
// linear-work regressions in common embedded workloads.
package perf

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

const benchmarkNodes = 2000
const benchmarkDBNodes = 500

var (
	benchmarkGraphSink  any
	benchmarkResultSink *db.Stats
	benchmarkReadSink   atomic.Uint64
)

func makeBenchmarkGraph(b testing.TB) *graph.Graph {
	b.Helper()
	g := graph.New()
	for i := 0; i < benchmarkNodes; i++ {
		id, err := g.AddNode([]string{"Bench", fmt.Sprintf("Group%d", i%16)}, graph.Properties{
			"id": int64(i), "value": int64(i % 101),
		})
		if err != nil || id != uint64(i) {
			b.Fatalf("AddNode %d: id=%d err=%v", i, id, err)
		}
		if err := g.SetVector(uint64(i), []float32{float32(i % 7), float32((i * 3) % 11), 1, 0}); err != nil {
			b.Fatalf("SetVector %d: %v", i, err)
		}
	}
	for i := 0; i < benchmarkNodes-1; i++ {
		if _, err := g.AddRel("NEXT", uint64(i), uint64(i+1), nil); err != nil {
			b.Fatalf("AddRel %d: %v", i, err)
		}
		if i+10 < benchmarkNodes {
			if _, err := g.AddRel("SKIP", uint64(i), uint64(i+10), nil); err != nil {
				b.Fatalf("AddRel skip %d: %v", i, err)
			}
		}
	}
	return g
}

func BenchmarkLookupIndexed(b *testing.B) {
	g := makeBenchmarkGraph(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkGraphSink = g.Node(uint64((i * 997) % benchmarkNodes))
	}
}

func BenchmarkTraversal(b *testing.B) {
	g := makeBenchmarkGraph(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkGraphSink = g.Neighbors(uint64((i*997)%benchmarkNodes), graph.Outgoing, "NEXT")
	}
}

func BenchmarkPatternMultiHop(b *testing.B) {
	g := makeBenchmarkGraph(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		current := uint64((i * 997) % (benchmarkNodes - 12))
		count := 0
		for hop := 0; hop < 4; hop++ {
			for _, rel := range g.Neighbors(current, graph.Outgoing, "NEXT") {
				current = rel.End
				count++
				break
			}
		}
		benchmarkGraphSink = count
	}
}

func BenchmarkAggregation(b *testing.B) {
	g := makeBenchmarkGraph(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var total int64
		for _, id := range g.AllNodeIDs() {
			total += g.Node(id).Props["value"].(int64)
		}
		benchmarkGraphSink = total
	}
}

func BenchmarkImportRestore(b *testing.B) {
	g := makeBenchmarkGraph(b)
	payload := storage.MarshalBytes(g)
	b.SetBytes(int64(len(payload)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copyPayload := append([]byte(nil), payload...)
		loaded, err := storage.Unmarshal(copyPayload)
		if err != nil {
			b.Fatal(err)
		}
		benchmarkGraphSink = loaded
	}
}

func BenchmarkConcurrentReads(b *testing.B) {
	g := makeBenchmarkGraph(b)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			id := uint64((i * 997) % benchmarkNodes)
			if node := g.Node(id); node != nil {
				benchmarkReadSink.Store(node.ID)
			}
			i++
		}
	})
}

func BenchmarkVectorSearch(b *testing.B) {
	g := makeBenchmarkGraph(b)
	query := []float32{1, 2, 1, 0}
	// Build the lazy ANN index outside the timed region. Search latency and
	// first-build/import latency are separate operational contracts.
	if _, err := g.SearchVector(query, graph.VectorQuery{K: 10, Ef: 32, Metric: vectordb.Cosine}); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hits, err := g.SearchVector(query, graph.VectorQuery{K: 10, Ef: 32, Metric: vectordb.Cosine})
		if err != nil {
			b.Fatal(err)
		}
		benchmarkGraphSink = hits
	}
}

func makeBenchmarkDB(b testing.TB) *db.DB {
	b.Helper()
	d, err := db.Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < benchmarkDBNodes; i++ {
		if _, err := d.Query(fmt.Sprintf("CREATE (:Bench {id: %d, value: %d})", i, i%101)); err != nil {
			d.Close()
			b.Fatal(err)
		}
	}
	if _, err := d.Query("CREATE INDEX bench_id FOR (n:Bench) ON (n.id)"); err != nil {
		d.Close()
		b.Fatal(err)
	}
	return d
}

func BenchmarkCypherIndexedLookup(b *testing.B) {
	d := makeBenchmarkDB(b)
	defer d.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := d.Query(fmt.Sprintf("MATCH (n:Bench {id: %d}) RETURN n.id", (i*997)%benchmarkDBNodes))
		if err != nil {
			b.Fatal(err)
		}
		benchmarkResultSink = &db.Stats{Nodes: len(res.Rows)}
	}
}

func BenchmarkCypherAggregation(b *testing.B) {
	d := makeBenchmarkDB(b)
	defer d.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := d.Query("MATCH (n:Bench) RETURN sum(n.value) AS total")
		if err != nil {
			b.Fatal(err)
		}
		benchmarkResultSink = &db.Stats{Nodes: len(res.Rows)}
	}
}

func BenchmarkCypherDeterministicScan(b *testing.B) {
	d := makeBenchmarkDB(b)
	defer d.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := d.Query("MATCH (n:Bench) RETURN n.id, n.value")
		if err != nil {
			b.Fatal(err)
		}
		if len(res.Rows) != benchmarkDBNodes {
			b.Fatalf("deterministic scan returned %d rows, want %d", len(res.Rows), benchmarkDBNodes)
		}
		benchmarkResultSink = &db.Stats{Nodes: len(res.Rows)}
	}
}

func TestBenchmarkFixtureIsDeterministic(t *testing.T) {
	g := makeBenchmarkGraph(t)
	if g.NodeCount() != benchmarkNodes || g.RelCount() != (benchmarkNodes-1)+(benchmarkNodes-10) {
		t.Fatalf("fixture counts nodes=%d rels=%d", g.NodeCount(), g.RelCount())
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if g.Node(997) == nil || len(g.Neighbors(997, graph.Outgoing, "NEXT")) != 1 {
				t.Error("fixture lookup changed during concurrent reads")
			}
		}()
	}
	wg.Wait()
}
