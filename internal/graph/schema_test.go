package graph

import "testing"

func TestIndexCatalogRoundTripAndIsolation(t *testing.T) {
	catalog := NewIndexCatalog()
	catalog.PutFulltext(FulltextIndex{
		Name: "docs", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "english",
	})
	index, ok := catalog.Fulltext("docs")
	if !ok || index.Analyzer != "english" || len(index.Labels) != 1 {
		t.Fatalf("fulltext lookup = %#v, %v", index, ok)
	}
	index.Labels[0] = "Mutated"
	if stored, _ := catalog.Fulltext("docs"); stored.Labels[0] != "Doc" {
		t.Fatal("fulltext lookup leaked mutable label storage")
	}
	if !catalog.DeleteFulltext("docs") || catalog.DeleteFulltext("docs") {
		t.Fatal("fulltext delete idempotence mismatch")
	}

	quantized := true
	catalog.PutVector(VectorIndex{
		Name: "embeddings", Label: "Doc", Property: "embedding", Dimensions: 3,
		Similarity: "cosine", QuantizationEnabled: &quantized, HNSWM: 16,
	})
	vector, ok := catalog.Vector("embeddings")
	if !ok || vector.Dimensions != 3 || vector.QuantizationEnabled == nil || !*vector.QuantizationEnabled {
		t.Fatalf("vector lookup = %#v, %v", vector, ok)
	}
	if found, ok := catalog.FindVector("Doc", "embedding"); !ok || found.HNSWM != 16 {
		t.Fatalf("vector schema lookup = %#v, %v", found, ok)
	}
	if _, ok := catalog.FindVector("Other", "embedding"); ok {
		t.Fatal("vector schema lookup matched an unrelated label")
	}
	if !catalog.DeleteVector("embeddings") || catalog.DeleteVector("embeddings") {
		t.Fatal("vector delete idempotence mismatch")
	}
}
