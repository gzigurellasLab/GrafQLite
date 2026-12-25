package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

func TestScalarVectorQuantizerMatchesLuceneReferenceCorpus(t *testing.T) {
	vectors := [][]float32{{1, 0}, {0, 1}, {0.2, 0.8}, {0.5, 0.5}, {0.3, 0.7}}
	query := []float32{1, 0}
	cosine := newScalarVectorQuantizer(vectors, vectordb.Cosine)
	wantCosine := []float64{1, 0.5, 0.62265045, 0.8532290, 0.6959193}
	for i, vector := range vectors {
		got, ok := cosine.score(query, vector)
		if !ok || math.Abs(got-wantCosine[i]) > 1e-6 {
			t.Fatalf("cosine[%d] = %v, %v; want %.8f", i, got, ok, wantCosine[i])
		}
	}
	euclidean := newScalarVectorQuantizer(vectors, vectordb.L2)
	wantL2 := []float64{1, 1.0 / 3, 0.43666243, 0.6666529, 0.50448847}
	for i, vector := range vectors {
		got, ok := euclidean.score(query, vector)
		if !ok || math.Abs(got-wantL2[i]) > 1e-6 {
			t.Fatalf("l2[%d] = %v, %v; want %.8f", i, got, ok, wantL2[i])
		}
	}
	innerProduct := newScalarVectorQuantizer(vectors, vectordb.InnerProduct)
	if innerProduct == nil {
		t.Fatal("inner-product scalar quantizer is nil")
	}
	order := []int{0, 3, 4, 2, 1}
	var previous float64 = math.Inf(1)
	scores := make([]float64, len(vectors))
	for i, vector := range vectors {
		got, ok := innerProduct.score(query, vector)
		if !ok || math.IsNaN(got) || math.IsInf(got, 0) {
			t.Fatalf("inner-product[%d] = %v, %v", i, got, ok)
		}
		scores[i] = got
	}
	for _, index := range order {
		if scores[index] > previous {
			t.Fatalf("inner-product scores are not descending at %d: previous=%v current=%v", index, previous, scores[index])
		}
		previous = scores[index]
	}
	if scores[0] <= 1 {
		t.Fatalf("positive inner-product score=%v, want greater than 1", scores[0])
	}
}

func TestOptimizedScalarVectorQuantizerReferenceCorpus(t *testing.T) {
	vectors := [][]float32{{1, 0}, {0, 1}, {0.2, 0.8}, {0.5, 0.5}, {0.3, 0.7}}
	for _, test := range []struct {
		metric vectordb.Metric
		want   []float64
	}{
		{vectordb.Cosine, []float64{1, 0.5, 0.6212678, 0.8535534, 0.6969596}},
		{vectordb.L2, []float64{1, 1.0 / 3, 0.4385965, 0.6666667, 0.5050505}},
	} {
		metric := test.metric
		q := newOptimizedScalarVectorQuantizer(vectors, metric)
		if q == nil {
			t.Fatalf("optimized quantizer for %v is nil", metric)
		}
		values := make([]float64, len(vectors))
		for i, vector := range vectors {
			value, ok := q.score([]float32{1, 0}, vector)
			if !ok {
				t.Fatalf("optimized score %v[%d] unavailable", metric, i)
			}
			values[i] = value
			if math.Abs(value-test.want[i]) > 1e-5 {
				t.Fatalf("optimized %v[%d] = %.8f, want %.8f", metric, i, value, test.want[i])
			}
		}
	}
}

func TestRuntimeVectorScoreQuantizerUsesCurrentLuceneProfile(t *testing.T) {
	vectors := [][]float32{{1, 0}, {0, 1}, {0.2, 0.8}, {0.5, 0.5}, {0.3, 0.7}}
	for _, test := range []struct {
		metric vectordb.Metric
		want   []float64
	}{
		{vectordb.Cosine, []float64{1, 0.5, 0.6212678, 0.8535534, 0.6969596}},
		{vectordb.L2, []float64{1, 1.0 / 3, 0.4385965, 0.6666667, 0.5050505}},
	} {
		quantizer := newVectorScoreQuantizer(vectors, test.metric)
		if _, ok := quantizer.(*optimizedScalarVectorQuantizer); !ok {
			t.Fatalf("runtime quantizer for %v has type %T, want optimized profile", test.metric, quantizer)
		}
		for i, vector := range vectors {
			got, ok := quantizer.score([]float32{1, 0}, vector)
			if !ok || math.Abs(got-test.want[i]) > 1e-5 {
				t.Fatalf("runtime score %v[%d] = %.8f, %v; want %.8f", test.metric, i, got, ok, test.want[i])
			}
		}
	}

	legacy := newVectorScoreQuantizer(vectors, vectordb.InnerProduct)
	if _, ok := legacy.(*scalarVectorQuantizer); !ok {
		t.Fatalf("inner-product runtime quantizer has type %T, want extension fallback", legacy)
	}
	if newVectorScoreQuantizer(nil, vectordb.Cosine) != nil {
		t.Fatal("empty vector corpus unexpectedly produced a runtime quantizer")
	}
}

func TestOptimizedScalarVectorQuantizerRejectsInvalidInputs(t *testing.T) {
	vectors := [][]float32{{1, 0}, {0, 1}}
	if newOptimizedScalarVectorQuantizer(nil, vectordb.Cosine) != nil || newOptimizedScalarVectorQuantizer(vectors, vectordb.InnerProduct) != nil {
		t.Fatal("unsupported optimized quantizer inputs unexpectedly succeeded")
	}
	q := newOptimizedScalarVectorQuantizer(vectors, vectordb.Cosine)
	if q == nil {
		t.Fatal("optimized quantizer unexpectedly nil")
	}
	for _, vector := range [][]float32{{1}, {0, 0}, {float32(math.Inf(1)), 0}} {
		if _, ok := q.quantize(vector); ok {
			t.Fatalf("invalid optimized vector %#v unexpectedly quantized", vector)
		}
	}
	if _, ok := q.score([]float32{1, 0}, []float32{1}); ok {
		t.Fatal("dimension mismatch unexpectedly scored")
	}
	if lower, upper := q.optimizeInterval([]float32{1}, 2, 1, 128, 1); lower != 2 || upper != 1 {
		t.Fatalf("invalid interval changed: %v, %v", lower, upper)
	}
	if newOptimizedScalarVectorQuantizer([][]float32{{0, 0}}, vectordb.Cosine) != nil {
		t.Fatal("zero-only cosine corpus unexpectedly produced quantizer")
	}
}

func TestQuantizedVectorIndexDefaultsAndExplicitModes(t *testing.T) {
	if !quantizedVectorIndex(graph.VectorIndex{}) {
		t.Fatal("zero-value vector index should use Neo4j's default scalar quantization")
	}
	falseValue := false
	if quantizedVectorIndex(graph.VectorIndex{QuantizationEnabled: &falseValue}) {
		t.Fatal("explicitly disabled quantization was enabled")
	}
	if quantizedVectorIndex(graph.VectorIndex{QuantizationType: "none"}) {
		t.Fatal("none quantization type was enabled")
	}
	if quantizedVectorIndex(graph.VectorIndex{QuantizationType: "binary"}) {
		t.Fatal("binary quantization was incorrectly treated as scalar")
	}
	if newScalarVectorQuantizer(nil, vectordb.Cosine) != nil {
		t.Fatal("empty quantizer inputs unexpectedly produced a quantizer")
	}
}

func TestBinaryVectorIndexModeIsNotScalarQuantization(t *testing.T) {
	enabled := true
	if !binaryVectorIndex(graph.VectorIndex{QuantizationType: "binary", QuantizationEnabled: &enabled}) {
		t.Fatal("enabled binary index was not recognized")
	}
	if quantizedVectorIndex(graph.VectorIndex{QuantizationType: "binary", QuantizationEnabled: &enabled}) {
		t.Fatal("binary index was incorrectly treated as scalar quantization")
	}
	disabled := false
	if binaryVectorIndex(graph.VectorIndex{QuantizationType: "binary", QuantizationEnabled: &disabled}) {
		t.Fatal("disabled binary index was recognized as active")
	}
}

func TestVectorQueryUsesDefaultScalarQuantization(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	catalog.PutVector(graph.VectorIndex{Name: "docs", Label: "Doc", Property: "embedding", Dimensions: 2})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {embedding: [1.0, 0.0]}), (:Doc {embedding: [0.0, 1.0]}), (:Doc {embedding: [0.2, 0.8]}), (:Doc {embedding: [0.5, 0.5]}), (:Doc {embedding: [0.3, 0.7]})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.vector.queryNodes("docs", 5, [1.0, 0.0]) YIELD node, score RETURN node.embedding AS vector, score`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 5 {
		t.Fatalf("rows = %d, want 5", result.RowCount())
	}
	if got, ok := result.Rows[1][1].(float64); !ok || math.Abs(got-0.8535534) > 1e-6 {
		t.Fatalf("quantized score = %#v, want 0.8535534", result.Rows[1][1])
	}
}

func TestBinaryVectorQueryUsesExactOriginalVectorRanking(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	enabled := true
	catalog.PutVector(graph.VectorIndex{Name: "binary_docs", Label: "Doc", Property: "embedding", Dimensions: 2, QuantizationEnabled: &enabled, QuantizationType: "binary", DefaultSearchExpansionFactor: 3})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc {embedding: [0.1, 1.0]}), (:Doc {embedding: [0.2, 1.0]}), (:Doc {embedding: [1.0, 0.1]}), (:Doc {embedding: [1.0, 0.2]})`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.vector.queryNodes("binary_docs", 1, [1.0, 0.0]) YIELD node, score RETURN node.embedding AS vector, score`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 {
		t.Fatalf("rows = %d, want 1", result.RowCount())
	}
	vector, ok := toFloat32Vec(result.Rows[0][0])
	if !ok || vector[0] != 1 || vector[1] != 0.1 {
		t.Fatalf("binary rerank picked vector %#v; want [1, 0.1]", result.Rows[0][0])
	}
	want := vectorSimilarityScore(vectordb.Cosine, vectordb.Distance(vectordb.Cosine, []float32{1, 0}, []float32{1, 0.1}))
	if got, ok := result.Rows[0][1].(float64); !ok || math.Abs(got-want) > 1e-6 {
		t.Fatalf("binary result score = %#v, want exact score %v", result.Rows[0][1], want)
	}
}

func TestBinaryRelationshipVectorQueryUsesExactOriginalVectorRanking(t *testing.T) {
	ResetProcedures()
	g := graph.New()
	catalog := graph.NewIndexCatalog()
	enabled := true
	catalog.PutVector(graph.VectorIndex{Name: "binary_rels", EntityType: "RELATIONSHIP", RelationshipTypes: []string{"SIMILAR"}, Property: "embedding", Dimensions: 2, QuantizationEnabled: &enabled, QuantizationType: "binary", DefaultSearchExpansionFactor: 3})
	g.SetIndexCatalog(catalog)
	create, err := Parse(`CREATE (:Doc)-[:SIMILAR {embedding: [0.1, 1.0]}]->(:Doc), (:Doc)-[:SIMILAR {embedding: [0.2, 1.0]}]->(:Doc), (:Doc)-[:SIMILAR {embedding: [1.0, 0.1]}]->(:Doc), (:Doc)-[:SIMILAR {embedding: [1.0, 0.2]}]->(:Doc)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, create, nil); err != nil {
		t.Fatal(err)
	}
	query, err := Parse(`CALL db.index.vector.queryRelationships("binary_rels", 1, [1.0, 0.0]) YIELD relationship, score RETURN relationship.embedding AS vector, score`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := ExecParams(g, query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 {
		t.Fatalf("rows = %d, want 1", result.RowCount())
	}
	vector, ok := toFloat32Vec(result.Rows[0][0])
	if !ok || vector[0] != 1 || vector[1] != 0.1 {
		t.Fatalf("binary rerank picked vector %#v; want [1, 0.1]", result.Rows[0][0])
	}
	want := vectorSimilarityScore(vectordb.Cosine, vectordb.Distance(vectordb.Cosine, []float32{1, 0}, []float32{1, 0.1}))
	if got, ok := result.Rows[0][1].(float64); !ok || math.Abs(got-want) > 1e-6 {
		t.Fatalf("binary relationship score = %#v, want exact score %v", result.Rows[0][1], want)
	}
}

func TestBinaryVectorRankingIsExactAtEveryExpansionFactor(t *testing.T) {
	for _, entity := range []struct {
		name       string
		entityType string
		pattern    string
		query      string
	}{
		{
			name: "nodes", pattern: `CREATE (:Doc {embedding: [0.1, 1.0]}), (:Doc {embedding: [0.2, 1.0]}), (:Doc {embedding: [1.0, 0.1]}), (:Doc {embedding: [1.0, 0.2]})`,
			query: `CALL db.index.vector.queryNodes("binary", 1, [1.0, 0.0]) YIELD node, score RETURN node.embedding AS vector, score`,
		},
		{
			name: "relationships", entityType: "RELATIONSHIP", pattern: `CREATE (:Doc)-[:SIMILAR {embedding: [0.1, 1.0]}]->(:Doc), (:Doc)-[:SIMILAR {embedding: [0.2, 1.0]}]->(:Doc), (:Doc)-[:SIMILAR {embedding: [1.0, 0.1]}]->(:Doc), (:Doc)-[:SIMILAR {embedding: [1.0, 0.2]}]->(:Doc)`,
			query: `CALL db.index.vector.queryRelationships("binary", 1, [1.0, 0.0]) YIELD relationship, score RETURN relationship.embedding AS vector, score`,
		},
	} {
		t.Run(entity.name, func(t *testing.T) {
			for _, factor := range []float64{1, 1.5, 2, 3, 10} {
				ResetProcedures()
				g := graph.New()
				catalog := graph.NewIndexCatalog()
				enabled := true
				catalog.PutVector(graph.VectorIndex{Name: "binary", Label: "Doc", EntityType: entity.entityType, RelationshipTypes: []string{"SIMILAR"}, Property: "embedding", Dimensions: 2, QuantizationEnabled: &enabled, QuantizationType: "binary", DefaultSearchExpansionFactor: factor})
				g.SetIndexCatalog(catalog)
				create, err := Parse(entity.pattern)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ExecParams(g, create, nil); err != nil {
					t.Fatal(err)
				}
				query, err := Parse(entity.query)
				if err != nil {
					t.Fatal(err)
				}
				result, err := ExecParams(g, query, nil)
				if err != nil {
					t.Fatal(err)
				}
				if result.RowCount() != 1 {
					t.Fatalf("expansion %v returned %d rows, want 1", factor, result.RowCount())
				}
				vector, ok := toFloat32Vec(result.Rows[0][0])
				if !ok {
					t.Fatalf("expansion %v returned invalid vector %#v", factor, result.Rows[0][0])
				}
				wantVector := []float32{1, 0.1}
				if vector[0] != wantVector[0] || vector[1] != wantVector[1] {
					t.Fatalf("expansion %v selected %v, want %v", factor, vector, wantVector)
				}
				wantScore := vectorSimilarityScore(vectordb.Cosine, vectordb.Distance(vectordb.Cosine, []float32{1, 0}, wantVector))
				if got, ok := result.Rows[0][1].(float64); !ok || math.Abs(got-wantScore) > 1e-6 {
					t.Fatalf("expansion %v score = %#v, want score %v", factor, result.Rows[0][1], wantScore)
				}
			}
		})
	}
}

func TestScalarVectorQuantizerRejectsInvalidAndClipsTails(t *testing.T) {
	if newScalarVectorQuantizer([][]float32{{0, 0}}, vectordb.Cosine) != nil {
		t.Fatal("zero cosine vector unexpectedly produced a quantizer")
	}
	cosine := newScalarVectorQuantizer([][]float32{{1, 1}}, vectordb.Cosine)
	if cosine == nil {
		t.Fatal("cosine constant vector did not produce a quantizer")
	}
	if _, ok := cosine.score([]float32{0, 0}, []float32{1, 1}); ok {
		t.Fatal("zero query unexpectedly produced a cosine score")
	}
	constant := newScalarVectorQuantizer([][]float32{{1, 1}}, vectordb.L2)
	if constant == nil {
		t.Fatal("constant vector did not produce a widened quantizer")
	}
	if _, ok := constant.score([]float32{1, 1}, []float32{1}); ok {
		t.Fatal("dimension mismatch unexpectedly produced a score")
	}
	clipped := newScalarVectorQuantizer([][]float32{{0, 1}, {1, 0}}, vectordb.L2)
	if clipped == nil {
		t.Fatal("clipping quantizer was not created")
	}
	if _, _, ok := clipped.quantize([]float32{-100, 100}); !ok {
		t.Fatal("tail clipping rejected a finite vector")
	}
	if _, ok := clipped.score([]float32{1, 0}, []float32{1, 0, 0}); ok {
		t.Fatal("incompatible candidate dimension unexpectedly scored")
	}
	if _, ok := cosine.score([]float32{float32(math.Inf(1)), 0}, []float32{1, 1}); ok {
		t.Fatal("infinite query unexpectedly scored")
	}
}
