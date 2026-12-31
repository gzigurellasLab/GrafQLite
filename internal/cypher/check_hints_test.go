package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 5.26 and 2026.11 accept these hints.
func TestHintsThatAPredicateFulfils(t *testing.T) {
	g := graph.New()
	if _, err := Exec(g, mustParse(t, "CREATE (:A {x: 1, y: 2})-[:T {x: 1}]->(:B {x: 1})-[:U]->(:C)")); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"MATCH (n:A) USING INDEX n:A(x) WHERE n.x IS NOT NULL RETURN 1",
		"MATCH (n:A) USING INDEX n:A(x) WHERE n.x = n.x RETURN 1",
		"MATCH (n:A) USING INDEX n:A(x) WHERE n.x < n.y RETURN 1",
		"MATCH (n:A) USING INDEX n:A(x) WHERE n.x IN [n.y, 1] RETURN 1",
		"MATCH (n:A) USING INDEX n:A(x) WHERE n.x = 1 OR n.y = 0 RETURN 1",
		"MATCH (n:A) USING INDEX n:A(x) WHERE NOT n.x = 2 RETURN 1",
		"MATCH (n:A) USING INDEX n:A(x) WHERE n.x IS :: INTEGER NOT NULL RETURN 1",
		"MATCH (n) USING INDEX n:A(x) WHERE n:A AND n.x = 1 RETURN 1",
		"MATCH (n) USING SCAN n:A WHERE n:A OR n:X RETURN 1",
		"MATCH (n:A|X) USING SCAN n:A RETURN 1",
		"MATCH (n WHERE n:A) USING SCAN n:A RETURN 1",
		"MATCH ()-[r]->() USING SCAN r:T WHERE r:T RETURN 1",
		"MATCH ()-[r]->() USING INDEX r:T(x) WHERE r:T AND r.x = 1 RETURN 1",
		"OPTIONAL MATCH ()-[r:T]->() USING SCAN r:T RETURN 1",
		"MATCH (a)-[r:T]->(b)-->(c) USING SCAN r:T RETURN 1",
		"MATCH p = ()-[r:T]->() USING SCAN r:T RETURN 1",
		"MATCH ()-[r:T]->(), (q:C) USING SCAN r:T RETURN 1",
	} {
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if len(result.Rows) != 1 {
			t.Errorf("%s: got %d rows, want 1", query, len(result.Rows))
		}
	}
}

// The errors are those of Neo4j 2026.11.
func TestHintErrors(t *testing.T) {
	const (
		where      = "either in the pattern or in supported predicates in `WHERE` (either directly or as part of a top-level `AND` or `OR`), but "
		predicates = " Supported predicates are: equality comparison, inequality (range) comparison, `STARTS WITH`, `IN` condition or checking property existence. " +
			"The comparison cannot be performed between two property values. Note that "
		literal = " Predicates must include the label literal `A`. That is, the function `labels()` is not compatible with indexes. Note that label `A` must be specified on a non-optional node."
		cannot  = " cannot be fulfilled. The query does not contain a compatible predicate for "
	)
	for _, test := range []struct{ query, message, status string }{
		{
			"MATCH (n:A) ^USING INDEX n:A(x) RETURN n",
			"Cannot use index hint `USING INDEX n:A(x)` in this context: Must use the property `x`, that the hint is referring to, on the node `n` " + where + "none was found." +
				predicates + "the property `x` must be specified on a non-optional node.",
			"42N77 The hint USING INDEX n:A(x)" + cannot + "NODE on `n`.",
		},
		{
			"MATCH (n:A {z: 1}) ^USING RANGE INDEX SEEK n:A(x, y) WHERE n.x = 1 AND n.y IS NULL RETURN n",
			"Cannot use index hint `USING RANGE INDEX SEEK n:A(x,y)` in this context: Must use the properties `x`, `y`, that the hint is referring to, on the node `n` " + where + "only `z`, `x` were found." +
				predicates + "the properties `x`, `y` must be specified on a non-optional node.",
			"42N77 The hint USING RANGE INDEX SEEK n:A(x,y)" + cannot + "NODE on `n`.",
		},
		{
			"MATCH ()-[`r s`:T]->() ^USING INDEX `r s`:T(x) RETURN 1",
			"Cannot use index hint `USING INDEX `r s`:T(x)` in this context: Must use the property `x`, that the hint is referring to, on the relationship `r s` " + where + "none was found." +
				predicates + "the property `x` must be specified on a non-optional relationship.",
			"42N77 The hint USING INDEX `r s`:T(x)" + cannot + "RELATIONSHIP on `r s`.",
		},
		{
			"MATCH (n:!A) ^USING SCAN n:A RETURN n",
			"Cannot use label scan hint `USING SCAN n:A` in this context: Must use label `A`, that the hint is referring to, on the node `n` " + where + "no label was found." + literal,
			"42N77 The hint USING SCAN n:A" + cannot + "NODE on `n`.",
		},
		{
			"MATCH (n:B&C&B) ^USING INDEX n:A(x) WHERE n:D RETURN n",
			"Cannot use index hint `USING INDEX n:A(x)` in this context: Must use label `A`, that the hint is referring to, on the node `n` " + where + "only the labels `B`, `C`, `D` were found." + literal,
			"42N77 The hint USING INDEX n:A(x)" + cannot + "NODE on `n`.",
		},
		{
			"MATCH ()-[r:U]->() ^USING SCAN r:T WHERE type(r) = 'T' RETURN r",
			"Cannot use relationship type scan hint `USING SCAN r:T` in this context: Must use relationship type `T`, that the hint is referring to, on the relationship `r` " + where +
				"only the relationship type `U` was found. Predicates must include the relationship type literal `T`. That is, the function `type()` is not compatible with indexes. " +
				"Note that relationship type `T` must be specified on a non-optional relationship.",
			"42N77 The hint USING SCAN r:T" + cannot + "RELATIONSHIP on `r`.",
		},
		{"MATCH (n:A) USING INDEX ^m:A(x) RETURN n", "Variable `m` not defined", "42N62 Variable `m` not defined."},
		{"MATCH (n:A)-->(m) USING JOIN ON n, ^k RETURN n", "Variable `k` not defined", "42N62 Variable `k` not defined."},
	} {
		offset := strings.Index(test.query, "^")
		query := strings.Replace(test.query, "^", "", 1)
		parsed, err := Parse(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if err = AnalyzeQuery(parsed); err == nil || err.Error() != "cypher: "+test.message {
			t.Errorf("%s:\n got %v,\nwant %s", query, err, test.message)
			continue
		}
		if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
			t.Errorf("%s: got the offset %v, want %d", query, place["offset"], offset)
		}
		code, description, _ := strings.Cut(test.status, " ")
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != code || !strings.HasSuffix(status.Cause.Description(), description) {
			t.Errorf("%s: got the status %+v, want %s", query, status, test.status)
		} else if code == "42N77" && status.Code != "42N76" {
			t.Errorf("%s: got the status %s, want 42N76", query, status.Code)
		}
	}
}
