package cypher

import (
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A text index does not have the values in order, so the rows need a sort.
func TestTextIndexesDoNotOrderRows(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND ['nb', 'nc', 'na'] AS name CREATE (:A {name: name})-[:N {name: name}]->()")
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		{Name: "nodes", EntityType: "NODE", Label: "A", Type: "TEXT", Property: "name"},
		{Name: "relationships", EntityType: "RELATIONSHIP", RelationshipType: "N", Type: "TEXT", Property: "name"},
	})
	g.SetIndexCatalog(catalog)
	for _, operator := range []string{"STARTS WITH", "CONTAINS"} {
		for query, want := range map[string][]any{
			"MATCH (a:A) WHERE a.name " + operator + " 'n' RETURN a.name ORDER BY a.name":                     {"na", "nb", "nc"},
			"MATCH (a:A) WHERE a.name " + operator + " 'n' RETURN a.name ORDER BY a.name DESC":                {"nc", "nb", "na"},
			"MATCH (a:A) WHERE a.name " + operator + " 'n' RETURN a.name ORDER BY a.name LIMIT 1":             {"na"},
			"MATCH ()-[r:N]->() WHERE r.name " + operator + " 'n' RETURN r.name ORDER BY r.name":              {"na", "nb", "nc"},
			"MATCH ()-[r:N]->() WHERE r.name " + operator + " 'n' RETURN r.name ORDER BY r.name DESC LIMIT 2": {"nc", "nb"},
		} {
			var got []any
			for _, row := range run(t, g, query).Rows {
				got = append(got, row...)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s returns %v, want %v", query, got, want)
			}
		}
	}
}
