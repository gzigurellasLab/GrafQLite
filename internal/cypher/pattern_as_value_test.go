package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The errors are those of Neo4j 2026.11.
func TestExistsSizeAndReduceErrors(t *testing.T) {
	const (
		asValue = "A pattern expression should only be used in order to test the existence of a pattern. " +
			"It should therefore only be used in contexts that evaluate to a boolean, e.g. inside the function exists() or in a WHERE-clause. " +
			"No other uses are allowed, instead they should be replaced by a pattern comprehension."
		asValueStatus = "42I34 A pattern expression can only be used to test the existence of a pattern. Use a pattern comprehension instead."
		inSize        = "A pattern expression should only be used in order to test the existence of a pattern. " +
			"It can no longer be used inside the function size(), an alternative is to replace size() with COUNT {}."
		notPattern       = "Argument to exists(...) is not a pattern"
		notPatternStatus = "22N27 Invalid input 'argument' for exists. Expected to be pattern."
		property         = "The property existence syntax `... exists(variable.property)` is no longer supported. Please use `variable.property IS NOT NULL` instead."
		noBody           = "reduce(...) requires '| expression' (an accumulation expression)"
		noBodyStatus     = "42N41 The reduce function requires a '| expression' after the accumulator."
	)
	for _, test := range []struct{ query, message, status string }{
		{"MATCH (n) RETURN exists(^n)", notPattern, notPatternStatus},
		{"MATCH (n) RETURN exists( (^n) )", notPattern, notPatternStatus},
		{"MATCH (n) RETURN 1, ^exists(n.a) AND exists(n.b)", property, "42I52 " + property},
		{"MATCH (n) RETURN ^exists((n['a']))", property, "42I52 " + property},
		{"RETURN 1 + ^reduce(a = 0, x IN [1])", noBody, noBodyStatus},
		{"MATCH (n) WHERE size(^(n)-->()) > 1 RETURN n", inSize, "42I52 " + inSize},
		{"MATCH (n) WITH ^(n)-->() AS x RETURN x", asValue, asValueStatus},
		{"MATCH (n) SET n.x = 1, n.y = ^(n)-->()", asValue, asValueStatus},
	} {
		offset := strings.Index(test.query, "^")
		query := strings.Replace(test.query, "^", "", 1)
		parsed, err := Parse(query)
		if err == nil {
			err = AnalyzeQuery(parsed)
		}
		if err == nil || err.Error() != "cypher: "+test.message {
			t.Errorf("%s: got %v, want %s", query, err, test.message)
			continue
		}
		if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
			t.Errorf("%s: got the offset %v, want %d", query, place["offset"], offset)
		}
		code, description, _ := strings.Cut(test.status, " ")
		if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != code || !strings.HasSuffix(status.Cause.Description(), description) {
			t.Errorf("%s: got the status %+v, want %s", query, status, test.status)
		}
	}
}
