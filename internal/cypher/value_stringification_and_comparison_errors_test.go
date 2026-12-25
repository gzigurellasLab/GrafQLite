package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestCoverageNeo4jStringify exercises the value-stringification helper across every
// supported type so each branch is taken.
func TestCoverageNeo4jStringify(t *testing.T) {
	g := graph.New()
	n, _ := g.AddNode([]string{"A"}, nil)
	r, _ := g.AddRel("T", n, n, nil)
	_ = neo4jStringify("s")
	_ = neo4jStringify(int64(5))
	_ = neo4jStringify(true)
	_ = neo4jStringify([]any{int64(1), "x"})
	_ = neo4jStringify(map[string]any{"b": int64(2), "a": int64(1)})
	_ = neo4jStringify(n)
	_ = neo4jStringify(r)
	_ = neo4jStringify(nil)
}

// TestCoverageDurationComponent exercises every duration accessor (totals and the
// "...of..." residuals) so each branch is taken.
func TestCoverageDurationComponent(t *testing.T) {
	d := DurationValue{Months: 25, Days: 9, Seconds: 7300, Nanos: 1_500_000}
	keys := []string{
		"years", "quarters", "months", "weeks", "days", "hours", "minutes", "seconds",
		"milliseconds", "microseconds", "nanoseconds",
		"quartersofyear", "monthsofquarter", "monthsofyear", "daysofweek",
		"minutesofhour", "secondsofminute", "millisecondsofsecond", "microsecondsofsecond",
		"nanosecondsofsecond", "bogus",
	}
	for _, k := range keys {
		if _, ok := durationComponent(d, k); !ok && k != "bogus" {
			t.Fatalf("durationComponent(%q) should be known", k)
		}
	}
	if _, ok := durationComponent(d, "bogus"); ok {
		t.Fatal("unknown accessor should not resolve")
	}
}

// TestCoverageFunctionErrors exercises argument-type and arity error branches across a
// broad set of functions. Each query must evaluate without panicking; most are expected
// to raise an error or yield null, which is fine for branch coverage.
func TestCoverageFunctionErrors(t *testing.T) {
	g := fixture(t)
	qs := []string{
		`RETURN head(5)`, `RETURN tail(5)`, `RETURN last(5)`, `RETURN range("a", 1, 2)`,
		`RETURN keys(5)`, `RETURN values(5)`, `RETURN single(true)`,
		`RETURN coalesce()`, `RETURN nullif(1, true)`, `RETURN sign("x")`,
		`RETURN abs("x")`, `RETURN ceil("x")`, `RETURN floor("x")`, `RETURN round("x", 2)`,
		`RETURN sqrt(-5)`, `RETURN log2(0)`, `RETURN e()`, `RETURN pi()`,
		`RETURN radians("x")`, `RETURN degrees("x")`, `RETURN rand(1, 2)`,
		`RETURN trim(5)`, `RETURN toInteger("a")`, `RETURN toFloat("a")`, `RETURN toString([1])`,
		`RETURN reverse(5)`, `RETURN join(5, ",")`, `RETURN split(5, ",")`,
		`RETURN left(5, 2)`, `RETURN right(5, 2)`, `RETURN upper(5)`, `RETURN lower(5)`,
		`RETURN replace(1, "a", "b")`, `RETURN substring(1, 0, 2)`, `RETURN ltrim(5)`, `RETURN rtrim(5)`,
		`RETURN trim([1])`, `RETURN reverse(3.5)`, `RETURN split("abc")`,
		`RETURN id(true)`, `RETURN labels(5)`, `RETURN type(true)`, `RETURN startNode(5)`,
		`RETURN endNode(5)`, `RETURN properties(5)`, `RETURN size(5)`,
		`RETURN point({})`, `RETURN point("x")`, `RETURN timestamp()`, `RETURN db.labels()`,
		`RETURN coalesce(null, null)`, `RETURN head([1,2])`, `RETURN last([1,2])`,
		`RETURN range(0, 5)`, `RETURN keys({a:1})`, `RETURN values({a:1, b:2})`,
	}
	for _, q := range qs {
		qp, err := Parse(q)
		if err != nil {
			continue // parse-level rejection still exercises the lexer/parser.
		}
		_, _ = Exec(g, qp) // result is irrelevant; we only need the branch executed.
	}
}

// TestCoverageComparisonErrors exercises type-mismatch comparison branches in eval.
func TestCoverageComparisonErrors(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`RETURN [1] > 2`, `RETURN {} < "a"`, `RETURN true = 5`, `RETURN null >= [1]`,
		`MATCH (n) RETURN n > 5`, `RETURN {a:1} <= {b:2}`,
	} {
		qp, err := Parse(q)
		if err != nil {
			continue
		}
		_, _ = Exec(g, qp)
	}
}
