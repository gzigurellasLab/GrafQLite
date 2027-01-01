package cypher

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected warnings are those of Neo4j 2026.11 with the same data.
func TestLoadCSVWithoutIndex(t *testing.T) {
	g := graph.New()
	run(t, g, "UNWIND range(1, 10001) AS i CREATE (:Large {name: 'a' + i}), (:Other {code: 'a' + i})")
	run(t, g, "MATCH (n:Large) WITH n LIMIT 10000 SET n:Limit")
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes([]graph.PropertyIndex{{Name: "i", Label: "Large", EntityType: "NODE", Properties: []string{"name"}, Type: "RANGE"}})
	g.SetIndexCatalog(catalog)
	const load = "LOAD CSV FROM 'file:///x.csv' AS l "
	for query, want := range map[string][]string{
		load + "MATCH (n:Large {name: l[0]}) RETURN n":                                            nil,
		load + "MATCH (n:Large {age: l[0]}) RETURN n":                                             {"Large"},
		load + "MATCH (n:Limit {age: l[0]}) RETURN n":                                             nil,
		load + "MATCH (n:Large) RETURN n":                                                         {"Large"},
		load + "MERGE (n:Other {code: l[0]}) RETURN n":                                            {"Other"},
		load + "OPTIONAL MATCH (n:Other {code: l[0]}) RETURN n":                                   {"Other"},
		load + "MATCH (n:Large {name: l[0]}) MATCH (m:Other {code: l[0]}) RETURN n, m":            {"Other"},
		load + "MATCH (n) WHERE n:Other RETURN n":                                                 {"Other"},
		load + "MATCH (n:Large|Other {code: l[0]}) RETURN n":                                      nil,
		load + "MATCH (n:!Other {code: l[0]}) RETURN n":                                           nil,
		load + "CREATE (n:Other) RETURN n":                                                        nil,
		load + "CALL (l) { MATCH (n:Other {code: l[0]}) RETURN n } RETURN n":                      {"Other"},
		load + "CALL (l) { MATCH (n:Other {code: l[0]}) SET n.a = 1 } IN TRANSACTIONS":            {"Other"},
		load + "MERGE (n:Large {name: l[0]}) MERGE (m:Other {code: n.name}) RETURN n":             {"Other"},
		load + "MERGE (n:Other {code: l[0]}) MERGE (m:Large {age: l[0]}) RETURN n":                {"Other"},
		load + "MERGE (n:Large {age: l[0]}) MERGE (m:Other {code: l[0]}) RETURN n":                {"Large"},
		load + "MATCH (n:Other {code: l[0]}), (m:Other {code: l[1]}) RETURN n, m":                 {"Other"},
		load + "MATCH (n:Large {name: l[0]}) MERGE (n)-[:R]->(:Other {code: l[1]})":               nil,
		load + "MATCH (n:Large {name: l[0]}) WITH n MATCH (n:Other) RETURN n":                     nil,
		load + "FOREACH (x IN l | MERGE (:Other {code: x}))":                                      {"Other"},
		load + "RETURN l NEXT MATCH (n:Other {code: l[0]}) RETURN n":                              {"Other"},
		load + "RETURN l UNION MATCH (n:Other) RETURN n AS l":                                     {"Other"},
		"MATCH (n:Other) " + load + "RETURN n":                                                    nil,
		"MATCH (n:Other) WITH n LIMIT 1 " + load + "MATCH (m:Large {name: l[0]}) RETURN n":        nil,
		"UNWIND ['a'] AS l MATCH (n:Other {code: l}) RETURN n":                                    nil,
		"EXPLAIN " + load + "MATCH (n:Other {code: l[0]}) RETURN n":                               {"Other"},
		"LOAD CSV WITH HEADERS FROM 'file:///x.csv' AS l MATCH (n:Other {code: l.code}) RETURN n": {"Other"},
	} {
		var got []string
		for _, warning := range LoadCSVWarnings(mustParse(t, query), g, nil) {
			status := warning.(map[string]any)
			text := fmt.Sprint(status["gql_status"], " ", status["status_description"])
			label := strings.TrimPrefix(text, "03N93 info: no applicable index. 'LOAD CSV' in combination with 'MATCH' or 'MERGE' on a label "+
				"that does not have an index may result in long execution times. Consider adding an index for label `")
			got = append(got, strings.TrimSuffix(label, "`."))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", query, got, want)
		}
	}
}
