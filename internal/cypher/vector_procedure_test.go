package cypher

import (
	"math"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/vectordb"
)

func TestVectorSimilarityScoreMatchesNeo4jContract(t *testing.T) {
	if got := vectorSimilarityScore(vectordb.Cosine, 0); got != 1 {
		t.Fatalf("cosine identical score=%v, want 1", got)
	}
	if got := vectorSimilarityScore(vectordb.Cosine, 1); got != 0.5 {
		t.Fatalf("cosine orthogonal score=%v, want 0.5", got)
	}
	if got := vectorSimilarityScore(vectordb.L2, 4); math.Abs(got-0.2) > 1e-12 {
		t.Fatalf("euclidean score=%v, want 0.2", got)
	}
	if got := vectorSimilarityScore(vectordb.InnerProduct, 0); got != 1 {
		t.Fatalf("inner-product identical score=%v, want 1", got)
	}
	if got := vectorSimilarityScore(vectordb.InnerProduct, 1); math.Abs(got-0.5) > 1e-12 {
		t.Fatalf("inner-product score=%v, want 0.5", got)
	}
	if got := vectorSimilarityScore(vectordb.Cosine, -1); got != 1 {
		t.Fatalf("cosine upper clamp=%v, want 1", got)
	}
	if got := vectorSimilarityScore(vectordb.Cosine, 3); got != 0 {
		t.Fatalf("cosine lower clamp=%v, want 0", got)
	}
	if got := vectorSimilarityScore(vectordb.Metric(99), 1); got != 0 {
		t.Fatalf("unknown metric score=%v, want 0", got)
	}
}

func TestVectorQueryNodesProcedure(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutVector(graph.VectorIndex{Name: "docs", Label: "Doc", Property: "embedding", Dimensions: 2})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "near", embedding: [1.0, 0.0]}), (:Doc {title: "far", embedding: [0.0, 1.0]})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.vector.queryNodes("docs", 1, [1.0, 0.0]) YIELD node, score RETURN node.title AS title, score`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "near" || res.Rows[0][1] != float64(1) {
		t.Fatalf("unexpected vector results: %+v", res.Rows)
	}
}

func TestVectorQueryNodesRespectsIndexScope(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutVector(graph.VectorIndex{Name: "docs", Label: "Doc", Property: "embedding", Dimensions: 2})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {title: "near", embedding: [1.0, 0.0]}), (:Doc {title: "far", embedding: [0.0, 1.0]}), (:Other {title: "outside", embedding: [1.0, 0.0]})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.vector.queryNodes("docs", 2, [1.0, 0.0]) YIELD node, score RETURN node.title AS title, score`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 2 || res.Rows[0][0] != "near" || res.Rows[1][0] != "far" {
		t.Fatalf("vector index leaked out-of-scope node or lost an in-scope hit: %+v", res.Rows)
	}
}

func TestVectorQueryRelationshipsProcedure(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutVector(graph.VectorIndex{Name: "rels", RelationshipTypes: []string{"SIMILAR"}, EntityType: "RELATIONSHIP", Property: "embedding", Dimensions: 2})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (a:Doc), (b:Doc), (c:Doc), (a)-[:SIMILAR {embedding: [1.0, 0.0], name: "near"}]->(b), (a)-[:SIMILAR {embedding: [0.0, 1.0], name: "far"}]->(c)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.vector.queryRelationships("rels", 1, [1.0, 0.0]) YIELD relationship, score RETURN relationship.name AS name, score`)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "near" || res.Rows[0][1] != float64(1) {
		t.Fatalf("unexpected relationship vector results: %+v", res.Rows)
	}
}

func TestVectorPropertySetterProcedures(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	create, err := Parse(`CREATE (a:Doc {title: "node"}), (b:Doc), (a)-[:SIMILAR {name: "rel"}]->(b)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	setNode, err := Parse(`MATCH (n:Doc {title: "node"}) CALL db.create.setNodeVectorProperty(n, "embedding", [1.0, 0.0]) RETURN n.embedding AS embedding`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, setNode, nil)
	if err != nil || result.RowCount() != 1 {
		if result == nil {
			t.Fatalf("node vector setter failed: rows=<nil> err=%v", err)
		}
		t.Fatalf("node vector setter failed: rows=%+v err=%v", result.Rows, err)
	}
	setRel, err := Parse(`MATCH ()-[r:SIMILAR]->() CALL db.create.setRelationshipVectorProperty(r, "embedding", [0.0, 1.0]) RETURN r.embedding AS embedding`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = ExecParams(g, setRel, nil)
	if err != nil || result.RowCount() != 1 {
		if result == nil {
			t.Fatalf("relationship vector setter failed: rows=<nil> err=%v", err)
		}
		t.Fatalf("relationship vector setter failed: rows=%+v err=%v", result.Rows, err)
	}
}
