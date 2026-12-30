package cypher

import (
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The labels and types are those that Neo4j 5.26 and 2026.11 report.
func TestDynamicPropertyWarnings(t *testing.T) {
	index := func(kind, label, relationshipType string, properties ...string) graph.PropertyIndex {
		entity := "NODE"
		if label == "" {
			entity = "RELATIONSHIP"
		}
		return graph.PropertyIndex{Type: kind, EntityType: entity, Label: label, RelationshipType: relationshipType, Property: properties[0], Properties: properties}
	}
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{
		index("RANGE", "A", "", "a"), index("RANGE", "B", "", "a"), index("TEXT", "T", "", "a"), index("POINT", "P", "", "a"),
		index("RANGE", "C", "", "a", "b"), index("RANGE", "", "R", "a"),
	})
	const label, labels, relationshipType = "indexed label is: ", "indexed labels are: ", "indexed relationship type is: "
	for query, want := range map[string][]string{
		"MATCH (n:A) WHERE n[$k] = 1 RETURN n":                                            {label + "(:A)"},
		"MATCH (n:A) WHERE n['a'] = 1 RETURN n":                                           nil,
		"MATCH (n:A) WHERE n['a' + ''] = 1 RETURN n":                                      {label + "(:A)"},
		"MATCH (n:X) WHERE n[$k] = 1 RETURN n":                                            nil,
		"MATCH (n) WHERE n[$k] = 1 RETURN n":                                              nil,
		"MATCH (n:!A) WHERE n[$k] = 1 RETURN n":                                           nil,
		"MATCH (n:A:X) WHERE n[$k] = 1 RETURN n":                                          {label + "(:A)"},
		"MATCH (n:B&A) WHERE n[$k] = 1 RETURN n":                                          {labels + "(:B, :A)"},
		"MATCH (n:A|B) WHERE n[$k] = 1 RETURN n":                                          {label + "(:A)", label + "(:B)"},
		"MATCH (n:A), (m:B) WHERE n[$k] = 1 AND m[$k] = 1 RETURN n":                       {label + "(:A)", label + "(:B)"},
		"MATCH (n:A), (m:A) WHERE n[$k] = 1 AND m[$k] = 1 RETURN n":                       {label + "(:A)"},
		"MATCH (n:A)-->(m:B) WHERE n[$k] = 1 AND m[$k] = 1 RETURN n":                      {labels + "(:A, :B)"},
		"MATCH (n:B)-[r:R]->(m:A) WHERE n[$k] = 1 AND r[$k] = 1 RETURN n":                 {label + "(:B)", relationshipType + "(:R)"},
		"MATCH ()-[r:R|S]->() WHERE r[$k] = 1 RETURN r":                                   {relationshipType + "(:R)"},
		"MATCH ()-[r:R WHERE r[$k] = 1]->() RETURN r":                                     {relationshipType + "(:R)"},
		"MATCH (n) WHERE n:A AND n[$k] = 1 RETURN n":                                      {label + "(:A)"},
		"MATCH (n:A WHERE n[$k] = 1) RETURN n":                                            {label + "(:A)"},
		"MATCH (n:T) WHERE n[$k] = 1 RETURN n":                                            {label + "(:T)"},
		"MATCH (n:P) WHERE n[$k] = 1 RETURN n":                                            {label + "(:P)"},
		"MATCH (n:A) WHERE 1 < n[$k] < 5 RETURN n":                                        {label + "(:A)"},
		"MATCH (n:A) WHERE n[$k] <> 1 RETURN n":                                           nil,
		"MATCH (n:A) WHERE n[$k] IN [1] RETURN n":                                         {label + "(:A)"},
		"MATCH (n:A) WHERE 1 IN n[$k] RETURN n":                                           nil,
		"MATCH (n:A) WHERE n[$k] STARTS WITH n.b RETURN n":                                {label + "(:A)"},
		"MATCH (n:A) WHERE 'a' STARTS WITH n[$k] RETURN n":                                nil,
		"MATCH (n:A) WHERE n[$k] =~ 'a' RETURN n":                                         {label + "(:A)"},
		"MATCH (n:A) WHERE n[$k] IS NOT NULL RETURN n":                                    {label + "(:A)"},
		"MATCH (n:A) WHERE n[$k] IS NULL RETURN n":                                        nil,
		"MATCH (n:A) WHERE n[$k] = 1 OR n.a = 2 RETURN n":                                 {label + "(:A)"},
		"MATCH (n:A) WHERE NOT n[$k] = 1 RETURN n":                                        nil,
		"MATCH (n:A) WHERE NOT NOT n[$k] = 1 RETURN n":                                    {label + "(:A)"},
		"MATCH (n:A) WHERE any(x IN [1] WHERE n[$k] = x) RETURN n":                        {label + "(:A)"},
		"MATCH (n:A) WHERE coalesce(n[$k] = 1, false) RETURN n":                           nil,
		"MATCH (n:A) WHERE toString(n[$k]) = 'a' RETURN n":                                nil,
		"MATCH (n:A) WHERE n[$k] = n.b RETURN n":                                          nil,
		"MATCH (n:A), (m:X) WHERE n[$k] = id(m) RETURN n":                                 nil,
		"MATCH (n:A) WHERE n[$k] = toString(n.b) RETURN n":                                {label + "(:A)"},
		"MATCH (n:A {a: 1}) WHERE n[$k] = 1 RETURN n":                                     nil,
		"MATCH (n:A {b: 1}) WHERE n[$k] = 1 RETURN n":                                     {label + "(:A)"},
		"MATCH (n:A) WHERE n.a > 5 AND n[$k] = 1 RETURN n":                                nil,
		"MATCH (n:A) WHERE n.a <> 5 AND n[$k] = 1 RETURN n":                               nil,
		"MATCH (n:A {a: 1})-->(m:B) WHERE m[$k] = 1 RETURN n":                             nil,
		"MATCH (n:C {a: 1}) WHERE n[$k] = 1 RETURN n":                                     {label + "(:C)"},
		"MATCH (n:C {a: 1, b: 2}) WHERE n[$k] = 1 RETURN n":                               nil,
		"MATCH (n:T {a: 1}) WHERE n[$k] = 1 RETURN n":                                     {label + "(:T)"},
		"MATCH (n:T {a: 'x'}) WHERE n[$k] = 1 RETURN n":                                   nil,
		"MATCH (n:A) RETURN n[$k] = 1":                                                    nil,
		"MATCH (m) WHERE EXISTS { MATCH (n:A) WHERE n[$k] = 1 } RETURN m":                 {label + "(:A)"},
		"MATCH (n:A) WHERE COUNT { MATCH (n) WHERE n[$k] = 1 } > 0 RETURN n":              nil,
		"MATCH (n) RETURN [(n)-->(m:B) WHERE m[$k] = 1 | m] AS l":                         {label + "(:B)"},
		"CALL () { MATCH (n:A) WHERE n[$k] = 1 RETURN n } RETURN n":                       {label + "(:A)"},
		"MATCH (n:A) WHERE n[$k] = 1 RETURN n UNION MATCH (n:A) WHERE n[$k] = 2 RETURN n": {label + "(:A)"},
		"MATCH (n:A) WHERE n[$k] = 1 SET n.z = 1":                                         {label + "(:A)"},
		"MATCH (x:B {a: 1}) MATCH (n:A) WHERE n[$k] = 1 RETURN n":                         {label + "(:A)"},
	} {
		var got []string
		for _, warning := range DynamicPropertyWarnings(mustParse(t, query), catalog) {
			description := warning.(map[string]any)["description"].(string)
			_, found, _ := strings.Cut(strings.TrimSuffix(description, ")"), "for this query (")
			got = append(got, found)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
	status := DynamicPropertyWarnings(mustParse(t, "MATCH (n:A&B) WHERE n[$k] = 1 RETURN n"), catalog)[0].(map[string]any)["status_description"]
	if want := "info: dynamic property. An index already exists on the relationship type or the label(s) `A` and `B`. " +
		"It is not possible to use indexes for dynamic properties. Consider using static properties."; status != want {
		t.Errorf("got  %s\nwant %s", status, want)
	}
}
