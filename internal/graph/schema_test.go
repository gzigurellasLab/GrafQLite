package graph

import "testing"

func TestIndexCatalogRoundTripAndIsolation(t *testing.T) {
	catalog := NewIndexCatalog()
	catalog.SetPropertyIndexes([]PropertyIndex{{
		Name: "person_name_age", Label: "Person", Properties: []string{"name", "age"}, Type: "RANGE",
	}})
	propertyIndex, properties, ok := catalog.FindNodePropertyIndex("Person", map[string]any{"name": "Ada", "age": int64(37)})
	if !ok || propertyIndex.Name != "person_name_age" || len(properties) != 2 {
		t.Fatalf("composite index prefix = %#v / %v / %v", propertyIndex, properties, ok)
	}
	propertyIndex, properties, ok = catalog.FindNodePropertyIndex("Person", map[string]any{"name": "Ada"})
	if ok || propertyIndex.Name != "" || len(properties) != 0 {
		t.Fatalf("partial composite equality unexpectedly selected an index: %#v / %v / %v", propertyIndex, properties, ok)
	}
	if _, _, ok := catalog.FindNodePropertyIndex("Person", map[string]any{"age": int64(37)}); ok {
		t.Fatal("composite index was used without its leading property")
	}
	catalog.SetPropertyIndexes([]PropertyIndex{{
		Name: "knows_email_age", RelationshipType: "KNOWS", Properties: []string{"email", "age"}, Type: "RANGE", EntityType: "RELATIONSHIP",
	}})
	propertyIndex, properties, ok = catalog.FindRelationshipPropertyIndex("KNOWS", map[string]any{"email": "ada@example.com", "age": int64(37)})
	if !ok || propertyIndex.Name != "knows_email_age" || len(properties) != 2 {
		t.Fatalf("relationship composite index prefix = %#v / %v / %v", propertyIndex, properties, ok)
	}
	if _, _, ok := catalog.FindRelationshipPropertyIndex("KNOWS", map[string]any{"email": "ada@example.com"}); ok {
		t.Fatal("relationship composite index was used without its trailing property")
	}
	if _, _, ok := catalog.FindRelationshipPropertyIndex("LIKES", map[string]any{"email": "ada@example.com"}); ok {
		t.Fatal("relationship index matched an unrelated type")
	}
	catalog.PutFulltext(FulltextIndex{
		Name: "docs", Labels: []string{"Doc"}, Properties: []string{"title"}, Analyzer: "english",
	})
	fulltextIndex, fulltextOK := catalog.Fulltext("docs")
	if !fulltextOK || fulltextIndex.Analyzer != "english" || len(fulltextIndex.Labels) != 1 {
		t.Fatalf("fulltext lookup = %#v, %v", fulltextIndex, fulltextOK)
	}
	fulltextIndex.Labels[0] = "Mutated"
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

func TestCompositeRangeIndexSelectionRequiresEqualityPrefix(t *testing.T) {
	catalog := NewIndexCatalog()
	catalog.SetPropertyIndexes([]PropertyIndex{
		{Name: "person_tenant_score_name", Label: "Person", Properties: []string{"tenant", "score", "name"}, Type: "RANGE"},
		{Name: "relationship_tenant_score", RelationshipType: "KNOWS", Properties: []string{"tenant", "score"}, Type: "RANGE", EntityType: "RELATIONSHIP"},
	})
	index, prefix, ok := catalog.FindNodeCompositeRangeIndex("Person", map[string]any{"tenant": "acme"}, "score")
	if !ok || index.Name != "person_tenant_score_name" || len(prefix) != 1 || prefix[0] != "tenant" {
		t.Fatalf("node composite range index = %#v prefix=%v ok=%v", index, prefix, ok)
	}
	index, prefix, ok = catalog.FindNodeCompositeRangeIndex("Person", map[string]any{"tenant": "acme", "score": int64(4)}, "name")
	if !ok || index.Name != "person_tenant_score_name" || len(prefix) != 2 || prefix[1] != "score" {
		t.Fatalf("longest node equality prefix = %#v prefix=%v ok=%v", index, prefix, ok)
	}
	if _, _, ok := catalog.FindNodeCompositeRangeIndex("Person", map[string]any{"score": int64(4)}, "tenant"); ok {
		t.Fatal("node composite range index matched without its leading equality")
	}
	index, prefix, ok = catalog.FindRelationshipCompositeRangeIndex("KNOWS", map[string]any{"tenant": "acme"}, "score")
	if !ok || index.Name != "relationship_tenant_score" || len(prefix) != 1 {
		t.Fatalf("relationship composite range index = %#v prefix=%v ok=%v", index, prefix, ok)
	}
}

func TestPropertyIndexLookupHandlesNilAndLegacySinglePropertyIndexes(t *testing.T) {
	var nilCatalog *IndexCatalog
	if _, _, ok := nilCatalog.FindNodePropertyIndex("Person", map[string]any{"name": "Ada"}); ok {
		t.Fatal("nil index catalog returned a node property index")
	}
	catalog := NewIndexCatalog()
	catalog.SetPropertyIndexes([]PropertyIndex{{Name: "legacy_person_name", Label: "Person", Property: "name"}})
	index, properties, ok := catalog.FindNodePropertyIndex("Person", map[string]any{"name": "Ada"})
	if !ok || index.Name != "legacy_person_name" || len(properties) != 1 || properties[0] != "name" {
		t.Fatalf("legacy single-property index lookup = %#v / %v / %v", index, properties, ok)
	}
}

func TestPropertyIndexLookupByPlannerHint(t *testing.T) {
	var nilCatalog *IndexCatalog
	if _, ok := nilCatalog.FindPropertyIndexByHint("NODE", "Person", []string{"name"}, "RANGE"); ok {
		t.Fatal("nil catalog returned a planner-hint index")
	}
	catalog := NewIndexCatalog()
	catalog.SetPropertyIndexes([]PropertyIndex{
		{Name: "person_name_range", Label: "Person", Property: "name"},
		{Name: "knows_tenant_name", RelationshipType: "KNOWS", Properties: []string{"tenant", "name"}, EntityType: "RELATIONSHIP", Type: "RANGE"},
		{Name: "person_name_text", Label: "Person", Property: "name", Type: "TEXT"},
	})
	for _, test := range []struct {
		name       string
		entityType string
		token      string
		properties []string
		indexType  string
		want       string
	}{
		{name: "legacy defaults", entityType: "NODE", token: "Person", properties: []string{"name"}, want: "person_name_range"},
		{name: "explicit range is case insensitive", entityType: "node", token: "Person", properties: []string{"name"}, indexType: "range", want: "person_name_range"},
		{name: "typed text", entityType: "NODE", token: "Person", properties: []string{"name"}, indexType: "TEXT", want: "person_name_text"},
		{name: "relationship composite", entityType: "RELATIONSHIP", token: "KNOWS", properties: []string{"tenant", "name"}, indexType: "RANGE", want: "knows_tenant_name"},
		{name: "entity type mismatch", entityType: "RELATIONSHIP", token: "Person", properties: []string{"name"}, indexType: "RANGE"},
		{name: "token mismatch", entityType: "NODE", token: "Other", properties: []string{"name"}, indexType: "RANGE"},
		{name: "index family mismatch", entityType: "NODE", token: "Person", properties: []string{"name"}, indexType: "POINT"},
		{name: "composite property order mismatch", entityType: "RELATIONSHIP", token: "KNOWS", properties: []string{"name", "tenant"}, indexType: "RANGE"},
		{name: "empty properties", entityType: "NODE", token: "Person", indexType: "RANGE"},
	} {
		t.Run(test.name, func(t *testing.T) {
			index, ok := catalog.FindPropertyIndexByHint(test.entityType, test.token, test.properties, test.indexType)
			if (test.want == "") != !ok || ok && index.Name != test.want {
				t.Fatalf("hint lookup = %#v, %v; want index %q", index, ok, test.want)
			}
		})
	}
}
