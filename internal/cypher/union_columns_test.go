package cypher

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The errors were observed on Neo4j 2026.11.
func TestUnionsThatDoNotFitTogether(t *testing.T) {
	const columns, mixed = "All sub queries in an UNION must have the same return column names", "Invalid combination of UNION and UNION ALL"
	for _, tc := range []struct {
		query, message string
		offset         int
	}{
		{"RETURN 1 AS a UNION RETURN 2 AS b", columns, 14},
		{"RETURN 1 AS a UNION RETURN 2 AS b UNION RETURN 3 AS c", columns, 34},
		{"RETURN 1 AS a UNION RETURN 2 AS b UNION RETURN 3 AS a", columns, 14},
		{"RETURN 1 AS a, 2 AS b UNION RETURN 1 AS b, 2 AS c", columns, 22},
		{"MATCH (n) UNION RETURN 1", columns, 10},
		{"FINISH UNION RETURN 1 AS a", columns, 7},
		{"RETURN 1 AS a UNION CREATE (n)", columns, 14},
		{"RETURN x AS a UNION RETURN 2 AS b", columns, 14},
		{"RETURN 1 AS a MATCH (n) UNION RETURN 2 AS b", columns, 24},
		{"MATCH (n) RETURN * UNION MATCH (m) RETURN *", columns, 19},
		{"MATCH (n) RETURN *, 1 AS a UNION MATCH (n) RETURN n", columns, 27},
		{"MATCH (n) RETURN n.a UNION MATCH (n) RETURN  n . a", columns, 21},
		{"CALL db.labels() YIELD label UNION RETURN 1 AS label", columns, 29},
		{"MATCH (n) CALL (n) { RETURN 1 AS b UNION RETURN 1 AS c } RETURN b", columns, 35},
		{"MATCH (n) CALL { WITH n RETURN 1 AS b UNION WITH n CREATE (m) } RETURN b", columns, 38},
		{"RETURN EXISTS { RETURN 1 AS a UNION RETURN 2 AS b }", columns, 30},
		{"RETURN EXISTS { MATCH (n) UNION RETURN 1 AS a } AS e", columns, 26},
		{"RETURN COUNT { MATCH (n) RETURN 1 AS a UNION MATCH (n) }", columns, 39},
		{"RETURN COUNT { UNWIND [1] AS a UNION MATCH (n) } AS e", "Query cannot conclude with UNWIND (must be a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call with no YIELD).", 15},
		{"RETURN COUNT { UNWIND [1] AS a UNION RETURN 1 AS a } AS e", columns, 31},
		{"RETURN COUNT { CALL { RETURN 1 AS a UNION RETURN 2 AS b } RETURN 1 AS c } AS d", columns, 36},
		{"CALL db.labels() UNION CALL db.labels()", "Procedure call inside a query does not support naming results implicitly (name explicitly using `YIELD` instead)", 0},
		{"RETURN 1 AS a UNION RETURN 2 AS a UNION ALL RETURN 3 AS a", mixed, 34},
		{"RETURN 1 AS a UNION RETURN 2 AS b UNION ALL RETURN 3 AS a", mixed, 34},
		{"RETURN 1 AS a UNION RETURN 2 AS a UNION ALL RETURN 3 AS a UNION RETURN 4 AS a", mixed, 58},
		{"CALL { RETURN 1 AS a UNION RETURN 2 AS a UNION ALL RETURN 3 AS a } RETURN 1", mixed, 41},
		{"RETURN COUNT { RETURN 1 AS a UNION RETURN 2 AS a UNION ALL RETURN 3 AS a }", mixed, 49},
	} {
		g := graph.New()
		_, err := Exec(g, mustParse(t, tc.query))
		if err == nil || err.Error() != "cypher: "+tc.message {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		code := map[string]string{columns: "42N39", mixed: "42I40"}[tc.message]
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || code != "" && status.Cause.Code != code {
			t.Errorf("%s: status %+v, want %s", tc.query, status, code)
		}
		if place, _ := ErrorPlace(err, tc.query); !strings.Contains(place, fmt.Sprintf("(offset: %d)", tc.offset)) {
			t.Errorf("%s: place %q, want %d", tc.query, place, tc.offset)
		}
		if nodes := len(g.Nodes()); nodes != 0 {
			t.Errorf("%s: created %d nodes", tc.query, nodes)
		}
	}
}

func TestUnionWithoutReturnInExists(t *testing.T) {
	for query, want := range map[string]bool{
		"RETURN EXISTS { MATCH (n:Zz) UNION MATCH (m:Zz) } AS e":                    false,
		"UNWIND [1] AS x RETURN EXISTS { MATCH (n:Zz) UNION UNWIND [x] AS m } AS e": true,
		"RETURN EXISTS { UNWIND [1] AS n WITH n UNION MATCH (m:Zz) } AS e":          true,
	} {
		result, err := Exec(graph.New(), mustParse(t, query))
		if err != nil || result.Rows[0][0] != want {
			t.Errorf("%s: %v %v, want %v", query, result, err, want)
		}
	}
}

func TestConditionalBranchColumns(t *testing.T) {
	const names, count, kind = "42N39: All conditional queries must have the same return column names. Use `AS` to ensure columns have the same name.",
		"42N3B: All conditional queries must return the same number of columns.",
		"42N3A: All conditional queries need to either return rows or update the graph."
	for _, test := range []struct {
		query, message string
		offset         int
	}{
		{"CYPHER 25 WHEN true THEN RETURN 1 AS x ELSE RETURN 2 AS y", names, 39},
		{"CYPHER 25 WHEN true THEN RETURN 1 AS x WHEN true THEN RETURN 1 AS z ELSE RETURN 2 AS y", names, 39},
		{"CYPHER 25 WHEN true THEN WITH 1 AS x, 2 AS y RETURN * ELSE RETURN 1 AS x", count, 54},
		{"CYPHER 25 WHEN true THEN RETURN 1 AS x ELSE MATCH (n) SET n.k = 1", kind, 44},
		{"CYPHER 25 WHEN true THEN { RETURN 1 AS x } ELSE { UNWIND [1] AS y CREATE (n) }", kind, 48},
	} {
		err := AnalyzeQuery(mustParse(t, test.query))
		var placed *placedError
		if !errors.As(err, &placed) || placed.message != test.message || placed.offset != test.offset || placed.code != test.message[:5] {
			t.Errorf("%s:\n got %#v\nwant %s at %d", test.query, err, test.message, test.offset)
		}
	}
}
