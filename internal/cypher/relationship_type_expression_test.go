package cypher

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26.
func TestRelationshipTypeExpressions(t *testing.T) {
	for query, want := range map[string]string{
		"MATCH ()-[r:!R]->() RETURN count(r)":                                  "[[1]]",
		"MATCH ()-[:!R]->() RETURN count(*)":                                   "[[1]]",
		"MATCH ()-[r IS !R]->() RETURN count(r)":                               "[[1]]",
		"MATCH ()-[r:R&S]->() RETURN count(r)":                                 "[[0]]",
		"MATCH ()-[r:(R|S)&!S]->() RETURN count(r)":                            "[[1]]",
		"MATCH ()-[r:%]->() RETURN count(r)":                                   "[[2]]",
		"MATCH ()-[r:!%]->() RETURN count(r)":                                  "[[0]]",
		"MATCH ()-[r:!R|S]->() RETURN count(r)":                                "[[1]]",
		"MATCH ()-[r:$any(['R'])]->() RETURN count(r)":                         "[[1]]",
		"MATCH ()-[r:$any(['R', 'S'])]->() RETURN count(r)":                    "[[2]]",
		"MATCH ()-[r:$any([])]->() RETURN count(r)":                            "[[0]]",
		"MATCH ()-[r:$all(['R'])]->() RETURN count(r)":                         "[[1]]",
		"MATCH ()-[r:$all(['R', 'S'])]->() RETURN count(r)":                    "[[0]]",
		"MATCH ()-[r:$all([])]->() RETURN count(r)":                            "[[2]]",
		"MATCH ()-[r:$(['R', 'R'])]->() RETURN count(r)":                       "[[1]]",
		"MATCH ()-[r:$('R')|S]->() RETURN count(r)":                            "[[2]]",
		"MATCH ()-[r:$('R')|$('S')]->() RETURN count(r)":                       "[[2]]",
		"MATCH ()-[r:!$('R')]->() RETURN count(r)":                             "[[1]]",
		"WITH ['R'] AS t MATCH ()-[r:!$any(t)]->() RETURN count(r)":            "[[1]]",
		"MATCH ()-[r:!R]->+() RETURN count(r)":                                 "[[1]]",
		"MATCH (a:A)-[r:!S]->+(b) RETURN count(*)":                             "[[1]]",
		"MATCH (a)-[r:!S]-(b) RETURN count(*)":                                 "[[2]]",
		"MATCH (a)<-[r:!S]-(b) RETURN count(*)":                                "[[1]]",
		"MATCH (a)-[:!S]->(b)-[:!R]->(c) RETURN count(*)":                      "[[1]]",
		"MATCH (a) WHERE (a)-[:!S]->() RETURN count(*)":                        "[[1]]",
		"MATCH (a) WHERE EXISTS { (a)-[:!S]->() } RETURN count(*)":             "[[1]]",
		"MATCH (a) RETURN size([(a)-[:!S]->(b) | b]) AS c ORDER BY a.k":        "[[1] [0] [0]]",
		"MATCH p=SHORTEST 1 (a:A)-[:!T]->+(b:B) RETURN length(p) ORDER BY b.k": "[[1] [2]]",
		"OPTIONAL MATCH ()-[r:!R&!S]->() RETURN r":                             "[[<nil>]]",
		"MATCH ()-[r:$any(['R'])*1..2]->() RETURN count(r)":                    "[[1]]",
		"MATCH ()-[r:!R {w: 2}]->() RETURN count(r)":                           "[[1]]",
		"MATCH ()-[r:!R WHERE r.w = 1]->() RETURN count(r)":                    "[[0]]",
		"MATCH ()-[r:!R]->() DELETE r":                                         "[]",
		"CREATE ()-[r:$all(['R'])]->() RETURN type(r)":                         "[[R]]",
		"MERGE ()-[r:$all(['R'])]->() RETURN type(r)":                          "[[R]]",
		"MATCH ()-[:R|:S]->() RETURN count(*)":                                 "[[2]]",

		"MATCH ()-[r:R|:S]->() RETURN count(r)":         "error",
		"MATCH ()-[:R|:S {w: 1}]->() RETURN count(*)":   "error",
		"MATCH ()-[r:R:S]->() RETURN count(r)":          "error",
		"MATCH ()-[r IS R|:S]->() RETURN count(r)":      "error",
		"MATCH ()-[r:!R*1..2]->() RETURN count(r)":      "error",
		"MATCH ()-[r:R&S*]->() RETURN count(r)":         "error",
		"MATCH ()-[r:%*]->() RETURN count(r)":           "error",
		"MATCH ()-[r:!$(missing)]->() RETURN count(r)":  "error",
		"MERGE ()-[r:!R]->() RETURN count(r)":           "error",
		"CREATE ()-[r:!R]->() RETURN count(r)":          "error",
		"CREATE ()-[r:R|S]->() RETURN count(r)":         "error",
		"CREATE ()-[r:R&S]->() RETURN count(r)":         "error",
		"CREATE ()-[r:$any(['R'])]->() RETURN count(r)": "error",
		"INSERT ()-[r:!R]->() RETURN count(r)":          "error",
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, "CREATE (:A {k:1})-[:R {w:1}]->(:B {k:2})-[:S {w:2}]->(:A:B {k:3})")); err != nil {
			t.Fatal(err)
		}
		parsed, err := Parse(query)
		var result *Result
		if err == nil {
			result, err = Exec(g, parsed)
		}
		got := "error"
		if err == nil {
			got = fmt.Sprint(result.Rows)
		}
		if got != want {
			t.Errorf("%s = %s (%v), want %s", query, got, err, want)
		}
	}
}
