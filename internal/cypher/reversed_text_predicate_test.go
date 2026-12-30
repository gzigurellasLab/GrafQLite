package cypher

import (
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A text on the left side of STARTS WITH is no bound for the property on the
// right side, so an index cannot find the elements.
func TestTextsThatStartWithAnIndexedProperty(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:A {name: 'a'})-[:N {name: 'a'}]->(:A {name: 'ab'})-[:N {name: 'ab'}]->(:A {name: 'b'})")
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "nodes", EntityType: "NODE", Label: "A", Type: "RANGE", Property: "name"},
		{Name: "relationships", EntityType: "RELATIONSHIP", RelationshipType: "N", Type: "RANGE", Property: "name"},
	})
	g.SetIndexCatalog(catalog)
	for query, want := range map[string][]string{
		"MATCH (a:A) WHERE 'abc' STARTS WITH a.name RETURN a.name":                      {"a", "ab"},
		"MATCH (a:A) WHERE 'abc' CONTAINS a.name RETURN a.name":                         {"a", "ab", "b"},
		"MATCH (a:A) WHERE 'ab' ENDS WITH a.name RETURN a.name":                         {"ab", "b"},
		"MATCH (a:A) WHERE a.name > 'a' AND 'abc' STARTS WITH a.name RETURN a.name":     {"ab"},
		"MATCH (a:A) WHERE 'abc' STARTS WITH a.name AND a.name > 'a' RETURN a.name":     {"ab"},
		"MATCH ()-[r:N]->() WHERE 'abc' STARTS WITH r.name RETURN r.name":               {"a", "ab"},
		"MATCH ()-[r:N]->() WHERE r.name < 'z' AND 'ab' ENDS WITH r.name RETURN r.name": {"ab"},
	} {
		if got := sortedRows(run(t, g, query)); !slices.Equal(got, want) {
			t.Errorf("%s returns %v, want %v", query, got, want)
		}
	}
}
