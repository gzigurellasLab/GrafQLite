package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors were observed on Neo4j 2026.11.
func TestAggregatesInWrongPlaces(t *testing.T) {
	const wrong = "Invalid use of aggregating function "
	const nested = "Can't use aggregate functions inside of aggregate functions."
	for _, tc := range []struct{ query, message, place, status string }{
		{"MATCH (n) WHERE count(n) > 1 RETURN n", wrong + "count(...) in this context", "(offset: 16)", "'count(n)' is not"},
		{"MATCH (n) WHERE percentilecont(n.a, 0.5) > 1 RETURN n", wrong + "percentileCont(...) in this context", "(offset: 16)", "'percentileCont(n.a, 0.5)' is not"},
		{"MATCH (n) SET n.a = count(n)", wrong + "count(...) in this context", "(offset: 20)", "'count(n)' is not"},
		{"MATCH (n) SET n += {a: count(n)}", wrong + "count(...) in this context", "(offset: 23)", "'count(n)' is not"},
		{"MATCH (n) SET n[count(*)] = 1", wrong + "count(...) in this context", "(offset: 16)", "'count(*)' is not"},
		{"MATCH (n) SET n:$(collect('A'))", wrong + "collect(...) in this context", "(offset: 18)", "is not allowed in this context"},
		{"MATCH (n) DELETE count(n)", wrong + "count(...) in this context", "(offset: 17)", "'count(n)' is not"},
		{"CREATE (n {a: count(1)})", wrong + "count(...) in this context", "(offset: 14)", "'count(1)' is not"},
		{"MATCH (n {a: count(1)}) RETURN n", wrong + "count(...) in this context", "(offset: 13)", "'count(1)' is not"},
		{"UNWIND collect(1) AS x RETURN x", wrong + "collect(...) in this context", "(offset: 7)", "'collect(1)' is not"},
		{"FOREACH (x IN collect(1) | CREATE ())", wrong + "collect(...) in this context", "(offset: 14)", "'collect(1)' is not"},
		{"LOAD CSV FROM count(1) AS l RETURN l", wrong + "count(...) in this context", "(offset: 14)", "'count(1)' is not"},
		{"RETURN 1 LIMIT count(1)", wrong + "count(...) in this context", "(offset: 15)", "'count(1)' is not"},
		{"RETURN [x IN [1] | count(x)]", wrong + "count(...) in this context", "(offset: 19)", "'count(x)' is not"},
		{"RETURN all(x IN [1] WHERE count(x) > 0)", wrong + "count(...) in this context", "(offset: 26)", "'count(x)' is not"},
		{"RETURN reduce(a = 0, x IN [1] | a + count(x))", wrong + "count(...) in this context", "(offset: 36)", "'count(x)' is not"},
		{"MATCH (n) RETURN [(n)-->(m) | count(m)]", wrong + "count(...) in this context", "(offset: 30)", "'count(m)' is not"},
		{"RETURN EXISTS { MATCH (n) WHERE count(n) > 1 RETURN n }", wrong + "count(...) in this context", "(offset: 32)", "'count(n)' is not"},
		{"RETURN sum(1 + max(2))", nested, "(offset: 15)", "'max(2)' is not"},
		{"RETURN count(DISTINCT count(*))", nested, "(offset: 22)", "'count(*)' is not"},
		{"RETURN count(rand())", "Can't use non-deterministic (random) functions inside of aggregate functions.", "", "Cannot use non-deterministic function inside an aggregate function."},
		{"CALL db.awaitIndexes(count(1))", "Procedure call cannot take an aggregating function as argument, please add a 'WITH' to your statement.\n", "(offset: 21)", "'count(1)' is not"},
		{"MATCH (n) RETURN n ORDER BY count(n)", "Cannot use aggregation in ORDER BY if there are no aggregate expressions in the preceding RETURN", "(offset: 10)", "The aggregating function must be included in the RETURN clause for use in 'ORDER BY ...'."},
		{"MATCH (n) WITH n ORDER BY count(*) RETURN n", "Cannot use aggregation in ORDER BY if there are no aggregate expressions in the preceding WITH", "(offset: 10)", "included in the WITH clause"},
		{"CYPHER 25 MATCH (n) RETURN n.a ORDER BY n.b + count(*)", "Illegal aggregation expression(s) in order by: n.b + count(*). If an aggregation", "(offset: 44)", "'n.b + count(*)' is not"},
	} {
		query, err := Parse(tc.query)
		if err == nil {
			err = AnalyzeQuery(query)
		}
		if err == nil || !strings.HasPrefix(err.Error(), "cypher: "+tc.message) {
			t.Errorf("%s: %v, want %s", tc.query, err, tc.message)
			continue
		}
		if place, _ := ErrorPlace(err, tc.query); (tc.place == "") != (place == "") || !strings.Contains(place, tc.place) {
			t.Errorf("%s: place %q, want %s", tc.query, place, tc.place)
		}
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || !strings.Contains(status.Cause.Description(), tc.status) {
			t.Errorf("%s: status %+v, want %s", tc.query, status, tc.status)
		}
	}
}

func TestAggregatesInAllPartsOfAnExpression(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]any{
		"UNWIND [1, 2] AS n RETURN reduce(a = count(*), x IN collect(n) | a + x) AS r": int64(5),
		"UNWIND [1, 2] AS n RETURN count(*) IS :: INTEGER AS r":                        true,
		"UNWIND [1, 2] AS n RETURN all(x IN collect(n) WHERE x > 0) AS r":              true,
	} {
		if got := run(t, g, query).Rows; len(got) != 1 || got[0][0] != want {
			t.Errorf("%s: %v, want %v", query, got, want)
		}
	}
}
