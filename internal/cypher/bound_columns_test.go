package cypher

import (
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The columns were observed on Neo4j 2026.11.
func TestReturnStarWithoutRowsHasAllColumns(t *testing.T) {
	for query, want := range map[string]string{
		"MATCH (n:Zz) CALL db.labels() YIELD label RETURN *":                         "label n",
		"MATCH (n:Zz) CALL db.labels() YIELD label AS l RETURN *":                    "l n",
		"MATCH (n:Zz) CALL { WITH n RETURN 1 AS b } RETURN *":                        "b n",
		"MATCH (n:Zz) CALL (n) { RETURN 1 AS b } RETURN *":                           "b n",
		"MATCH (n:Zz) CALL { MATCH (y:Zz) RETURN * } RETURN *":                       "n y",
		"MATCH (n:Zz) CALL { MATCH (y:Zz) RETURN *, 1 AS x } WITH * RETURN *":        "n x y",
		"MATCH (n:Zz) CALL { WITH n CREATE (m) } RETURN *":                           "n",
		"MATCH (n:Zz) MERGE p = (m)-[r:R]->(z) RETURN *":                             "m n p r z",
		"CALL { UNWIND [] AS q RETURN q UNION UNWIND [] AS q RETURN q } RETURN *":    "q",
		"CALL db.labels() YIELD label RETURN * UNION RETURN 1 AS label":              "label",
		"MATCH (n:Zz) UNWIND [1] AS x WITH x CALL db.labels() YIELD label RETURN *":  "label x",
		"CYPHER 25 MATCH (n:Zz) CALL db.labels() YIELD label RETURN * NEXT RETURN *": "label n",
		"EXPLAIN MATCH (n:Zz) CALL db.labels() YIELD label MERGE (m) RETURN *":       "label m n",
		"EXPLAIN MATCH (n:Zz) CALL { MATCH (y:Zz) RETURN * } RETURN *":               "n y",
		"EXPLAIN LOAD CSV FROM 'file:///x.csv' AS line RETURN *":                     "line",
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		slices.Sort(result.Columns)
		if got := strings.Join(result.Columns, " "); got != want {
			t.Errorf("%s: columns %q, want %q", query, got, want)
		}
	}
}
