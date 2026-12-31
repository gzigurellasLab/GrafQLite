package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestErrorsOfAggregatesAreExplained(t *testing.T) {
	const typed, argument = "type", "argument"
	wrong := func(value, expected, actual string) string {
		return "22N01 Expected the value " + value + " to be of type " + expected + ", but was of type " + actual + " NOT NULL."
	}
	of := func(list, call string) string { return "COLLECT { UNWIND " + list + " AS x RETURN " + call + " }" }
	outside := func(value string) (message, cause string) {
		return "Invalid input '" + value + "' is not a valid argument, must be a number in the range 0.0 to 1.0",
			"22N03 Expected 'percentage' to be of type FLOAT and in the range 0 to 1 but found " + value + "."
	}
	two, twoCause := outside("2.0")
	null, nullCause := outside("null")
	testExplainedErrors(t, []explainedError{
		{of("[1, duration('P1D')]", "sum(x)"), typed, "SUM() cannot mix number and duration", "22N38", wrong("P1D", "INTEGER or FLOAT", "DURATION")},
		{of("[duration('P1D'), 1]", "avg(x)"), typed, "AVG() cannot mix number and duration", "22N38", wrong("1", "DURATION", "INTEGER")},
		{of("[1, 'a']", "sum(x)"), typed, "SUM() can only handle numerical values, duration, or null, but received: String", "22N38", wrong(`"a"`, "INTEGER, FLOAT or DURATION", "STRING")},
		{of("[[1], 1]", "avg(x)"), typed, "AVG() can only handle numerical values, duration, or null, but received: List", "22N38", wrong("[1]", "INTEGER, FLOAT or DURATION", "LIST<INTEGER NOT NULL>")},
		{of("[1, 'a']", "stDev(x)"), typed, "STDEV() can only handle numerical values or null, but received: String", "22N38", wrong(`"a"`, "INTEGER or FLOAT", "STRING")},
		{of("[1, 'a']", "percentileCont(x, 0.5)"), typed, "PERCENTILE_CONT() can only handle numerical values or null, but received: String", "22N38", wrong(`"a"`, "INTEGER or FLOAT", "STRING")},
		{of("[1, 2]", "percentileDisc(x, 1 + 1)"), argument, two, "22003", twoCause},
		{of("[1, 2] AS y WITH y, null", "percentileCont(y, x)"), argument, null, "22003", nullCause},
		{of("[1, 2] AS y UNWIND ['a', 1]", "percentileCont(y, x)"), typed, "Can't coerce `String(\"a\")` to Number", "22G03", `22N37 Cannot coerce String("a") to Number.`},
	})
}

func TestWrongPercentileLiteralSaysWhereItIs(t *testing.T) {
	const query = "MATCH (n) RETURN percentileCont(n.age, -1)"
	err := AnalyzeQuery(mustParse(t, query))
	if want := "cypher: Invalid input '-1' is not a valid argument, must be a number in the range 0.0 to 1.0"; err == nil || err.Error() != want {
		t.Fatalf("error %v, want %q", err, want)
	}
	if place, _ := ErrorPlace(err, query); !strings.Contains(place, "(line 1, column 40 (offset: 39))") {
		t.Errorf("place %q", place)
	}
	const cause = "Expected 'percentile range' to be FLOAT in the range 0.0 to 1.0 but found -1."
	if status := gqlstatus.Of(err); status == nil || status.Code != "42001" || status.Cause == nil || !strings.Contains(status.Cause.Description(), cause) {
		t.Errorf("status %v, want the cause %q", status, cause)
	}
}
