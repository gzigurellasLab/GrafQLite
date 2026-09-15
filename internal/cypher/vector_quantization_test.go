package cypher

import (
	"math"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/vectordb"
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
	if newScalarVectorQuantizer(nil, vectordb.Cosine) != nil || newScalarVectorQuantizer([][]float32{{1, 0}}, vectordb.InnerProduct) != nil {
		t.Fatal("unsupported quantizer inputs unexpectedly produced a quantizer")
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
	if got, ok := result.Rows[1][1].(float64); !ok || math.Abs(got-0.8532290) > 1e-6 {
		t.Fatalf("quantized score = %#v, want 0.8532290", result.Rows[1][1])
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
