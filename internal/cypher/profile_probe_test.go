package cypher

import (
	"sync/atomic"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestInteriorAnchorOptimizationReducesMeasuredWork(t *testing.T) {
	g := graph.New()
	for _, query := range []string{
		`CREATE (:ProbeRoot {interiorAnchor: true}), (:ProbePerson {age: 40}), (:ProbePerson {age: 20}), (:ProbePerson {age: 30}), (:ProbePerson {age: 25})`,
		`MATCH (a:ProbePerson) CREATE (a)-[:ProbeM]->(:ProbeCompanion)`,
		`MATCH (a:ProbePerson), (root:ProbeRoot) WHERE a.age IN [20, 30, 40] CREATE (root)-[:ProbeS]->(a)`,
		`MATCH (a:ProbePerson)-[:ProbeM]->(b:ProbeCompanion) WHERE a.age IN [20, 30, 40] CREATE (b)-[:ProbeR]->(:ProbeTarget), (b)-[:ProbeR]->(:ProbeTarget)`,
		`MATCH (target:ProbeTarget) CREATE (target)-[:ProbeSinkEdge]->(:ProbeSink)`,
		`MATCH (n:ProbeSink) CREATE (n)-[:ProbeTailEdge]->(:ProbeTail)`,
		`UNWIND range(1, 100) AS i CREATE (:ProbeRoot)`,
		`UNWIND range(1, 100) AS i CREATE (:ProbeTarget)`,
	} {
		if _, err := Exec(g, mustParseT(t, query)); err != nil {
			t.Fatal(err)
		}
	}
	for range 5 {
		if _, err := Exec(g, mustParseT(t, `MATCH (b:ProbeCompanion)-[:ProbeR]->(target:ProbeTarget) WITH DISTINCT b, target CREATE (b)-[:ProbeR]->(target)`)); err != nil {
			t.Fatal(err)
		}
	}
	rows := make([]row, 0, 4)
	for _, a := range g.Nodes() {
		person := false
		for _, label := range a.Labels {
			person = person || label == "ProbePerson"
		}
		if !person || a.Props["age"].(int64) < 20 {
			continue
		}
		for _, relM := range g.Rels() {
			if relM.Type != "ProbeM" || relM.Start != a.ID {
				continue
			}
			b := g.Node(relM.End)
			for _, relR := range g.Rels() {
				if relR.Type != "ProbeR" || relR.Start != b.ID {
					continue
				}
				c := g.Node(relR.End)
				for _, relSink := range g.Rels() {
					if relSink.Type == "ProbeSinkEdge" && relSink.Start == c.ID {
						rows = append(rows, row{"a": a, "b": b, "c": c, "d": g.Node(relSink.End)})
					}
				}
			}
		}
	}
	query := `MATCH (:ProbeRoot)-[:ProbeS]->(a)-[:ProbeM]->(b)-[:ProbeR]->(c)-[:ProbeSinkEdge]->(d)-[:ProbeTailEdge]->(:ProbeTail) RETURN a.age`
	pattern := mustParseT(t, query).Clauses[0].(MatchClause).Patterns[0]
	var genericDBHits atomic.Int64
	genericCtx := NewEvalCtx(g, nil)
	genericCtx.dbHits = &genericDBHits
	genericCtx.matchPatternHits = &MatchPatternHits{}
	genericCtx.matchingInteriorFixedPattern = true // bypass both interior-anchor optimizations
	genericFrames, err := matchPattern(g, genericCtx, rows, pattern)
	if err != nil {
		t.Fatal(err)
	}
	var optimizedDBHits atomic.Int64
	optimizedCtx := NewEvalCtx(g, nil)
	optimizedCtx.dbHits = &optimizedDBHits
	optimizedCtx.matchPatternHits = &MatchPatternHits{}
	optimizedFrames, err := matchPattern(g, optimizedCtx, rows, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if len(optimizedFrames) != len(genericFrames) || optimizedDBHits.Load() >= genericDBHits.Load() {
		t.Fatalf("optimized matcher rows/hits = %d/%d, generic matcher = %d/%d; want equal rows and fewer optimized hits", len(optimizedFrames), optimizedDBHits.Load(), len(genericFrames), genericDBHits.Load())
	}
	t.Logf("boundRows=%d frames=%d optimizedDBHits=%d genericDBHits=%d", len(rows), len(genericFrames), optimizedDBHits.Load(), genericDBHits.Load())
}
