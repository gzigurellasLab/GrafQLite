package db

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestErrorsOfSearch(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CYPHER 25 CREATE VECTOR INDEX near FOR (m:M) ON m.e WITH [m.y] OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'euclidean'}}")
	mustQuery(t, d, "CREATE FULLTEXT INDEX words FOR (m:M) ON EACH [m.t]")
	mustQuery(t, d, "CREATE (:M {e: [1, 1], y: 1, t: 'x'})")
	const vector = "SEARCH m IN (VECTOR INDEX near FOR [1, 1] LIMIT 3) RETURN m"
	filter := func(condition string) string {
		return "MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1, 1] WHERE " + condition + " LIMIT 3) RETURN m"
	}
	for _, test := range []struct{ query, message, at, cause string }{
		{filter("m.y + 1 > 1 AND m.y = 2"), "The vector search filter predicate 'm.y + 1 > 1' must consist of one or more property predicates joined by AND", "> 1 AND", "42I73"},
		{filter("m.y = 1 AND m.y = 'a'"), `The vector search filter predicate 'm.y = 1 AND m.y = "a"' must consist`, "AND", "42I73"},
		{filter("m.y = m.t"), "Non-predicate expressions in the search clause may not depend on the search clause binding variable.", ".t LIMIT", "42I75"},
		{filter("m.y = q"), "Variable `q` not defined", "q LIMIT", "42N62"},
		{filter("m.t = 'x'"), "The property `t` is not an additional property for vector search with filters on the vector index `near`.", "", ""},
		{"MATCH ANY (m:M)-->*(n) " + vector, "a MATCH statement can only have a single node or relationship pattern and no selectors.", "ANY", "42I72"},
		{"MATCH ANY SHORTEST (m:M)-->*(n) " + vector, "a MATCH statement can only have a single node or relationship pattern and no selectors.", "ANY", "42I72"},
		{"MATCH ALL SHORTEST (m:M)-->*(n) " + vector, "a MATCH statement can only have a single node or relationship pattern and no selectors.", "ALL", "42I72"},
		{"MATCH SHORTEST 2 (m:M)-->*(n) " + vector, "a MATCH statement can only have a single node or relationship pattern and no selectors.", "SHORTEST", "42I72"},
		{"MATCH TRAIL (m:M)-->*(n) " + vector, "a MATCH statement can only have a single node or relationship pattern and no selectors.", "TRAIL", "42I72"},
		{"MATCH (n) " + vector, "Variable `m` not defined", "m IN", "42N62"},
		{"WITH 1 AS m MATCH (n) " + vector, "The variable `m` in SEARCH must reference a variable from the same MATCH statement.", "m IN", "42I69"},
		{"MATCH m = (n) " + vector, "Type mismatch: expected Node or Relationship but was Path", "m IN", "22N27"},
		{"MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR 'a' LIMIT 3) RETURN m", "Type mismatch: expected Vector, List<Float>, List<Integer> or List<Number> but was String", "'a'", "22NB1"},
		{"MATCH (m:M) SEARCH m IN (FULLTEXT INDEX words FOR 1 LIMIT 3) RETURN m", "Type mismatch: expected String but was Integer", "1 LIMIT", "22NB1"},
		{"MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1, 1] LIMIT -1) RETURN m", "Invalid input. '-1' is not a valid value. Must be a non-negative integer smaller than or equal to 2147483647.", "-1", "42N31"},
		{"MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1, 1] LIMIT $less) RETURN m", "Invalid input. '-1' is not a valid value. Must be a non-negative integer.", "", "22N03"},
		{"MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1, 1] LIMIT $many) RETURN m", "Expected an integer between -2147483648 and 2147483647, but got: 2147483648", "", "22N03"},
		{"MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1, 1] LIMIT 3) SCORE AS m RETURN m", "Variable `m` already declared", "m RETURN", "42N59"},
	} {
		query := "CYPHER 25 " + test.query
		_, err := d.QueryParams(query, map[string]any{"less": int64(-1), "many": int64(1 << 31)})
		if err == nil || !strings.Contains(err.Error(), test.message) {
			t.Errorf("%s: error %v, want %q", test.query, err, test.message)
			continue
		}
		_, position := cypher.ErrorPlace(err, query)
		at := ""
		if position != nil {
			at = query[position["offset"].(int64):]
		}
		if !strings.HasPrefix(at, test.at) || test.at == "" && at != "" {
			t.Errorf("%s: error at %q, want it at %q", test.query, at, test.at)
		}
		if status := gqlstatus.Of(err); test.cause != "" && (status == nil || status.Cause == nil || status.Cause.Code != test.cause) {
			t.Errorf("%s: status %v, want the cause %s", test.query, status, test.cause)
		}
	}
}

func TestSearchFiltersOnBooleanProperties(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CYPHER 25 CREATE VECTOR INDEX near FOR (m:M) ON m.e WITH [m.y] OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'euclidean'}}")
	mustQuery(t, d, "UNWIND [true, false, 1, null] AS y CREATE (:M {e: [1, 1], y: y})")
	for filter, want := range map[string]int64{"m.y": 1, "m.y = size([m IN [1] | m])": 1} {
		rows := rowsOf(t, d, "CYPHER 25 MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1, 1] WHERE "+filter+" LIMIT 9) RETURN count(m)")
		if rows[0][0] != want {
			t.Errorf("WHERE %s finds %v, want %d", filter, rows, want)
		}
	}
}
