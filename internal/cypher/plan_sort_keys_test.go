package cypher

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func profiledOperatorSummary(operator map[string]any) string {
	children, _ := operator["children"].([]any)
	parts := []string{fmt.Sprintf("%s %v/%v", operator["operatorType"], operator["rows"], operator["dbHits"])}
	for _, child := range children {
		parts = append(parts, profiledOperatorSummary(child.(map[string]any)))
	}
	return strings.Join(parts, " > ")
}

func sortKeyTestGraph(t *testing.T) *graph.Graph {
	t.Helper()
	g := graph.New()
	for index := int64(1); index <= 20; index++ {
		if _, err := g.AddNode([]string{"Sorted"}, graph.Properties{"v": index % 7, "o": index, "k": index % 3}); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// The expected counters were measured on Neo4j 5.26 Community.
func TestSlottedSortPipelineCounters(t *testing.T) {
	g := sortKeyTestGraph(t)
	const scan = "NodeByLabelScan 20/21"
	for query, want := range map[string]string{
		`MATCH (n:Sorted) RETURN n.o AS o ORDER BY n.v LIMIT 5`:                              "ProduceResults 5/0 > Projection 5/5 > Top 5/0 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) RETURN n.o AS o, n.v AS v ORDER BY n.v, n.k SKIP 2 LIMIT 5`:        "ProduceResults 5/0 > Projection 5/5 > Skip 5/0 > Top 7/0 > Projection 20/20 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) RETURN n.v AS v ORDER BY n.v, n.o LIMIT 5`:                         "ProduceResults 5/0 > Top 5/0 > Projection 20/20 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) RETURN n.o ORDER BY n.v`:                                           "ProduceResults 20/0 > Projection 20/20 > Sort 20/0 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) RETURN n.o, n.k, n.v ORDER BY n.o, n.k LIMIT 5`:                    "ProduceResults 5/0 > Projection 5/5 > Top 5/0 > Projection 20/0 > CacheProperties 20/40 > " + scan,
		`MATCH (n:Sorted) WITH n ORDER BY n.v LIMIT 5 RETURN n.v ORDER BY n.v`:               "ProduceResults 5/0 > Projection 5/0 > Top 5/0 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) WITH n ORDER BY n.v LIMIT 5 RETURN n.o ORDER BY n.o`:               "ProduceResults 5/0 > Sort 5/0 > Projection 5/5 > Top 5/0 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) WITH n ORDER BY n.v SKIP 2 RETURN n.k`:                             "ProduceResults 18/0 > Projection 18/18 > Skip 18/0 > Sort 20/0 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) WHERE n.v > 1 WITH n ORDER BY n.v, n.k LIMIT 5 RETURN n.o`:         "ProduceResults 5/0 > Projection 5/5 > Top 5/0 > Projection 15/15 > Filter 15/20 > " + scan,
		`MATCH (n:Sorted) WITH n, n.v AS v ORDER BY v, n.k RETURN n.o, v ORDER BY v`:         "ProduceResults 20/0 > Projection 20/20 > Sort 20/0 > Projection 20/20 > Projection 20/20 > " + scan,
		`UNWIND [{a: 1, b: 3}, {a: 2, b: 1}] AS m RETURN m.a AS a ORDER BY m.b`:              "ProduceResults 2/0 > Projection 2/0 > Sort 2/0 > Projection 2/0 > Unwind 2/0",
		`MATCH (n:Sorted) RETURN n.v AS v, count(*) AS c ORDER BY v LIMIT 3`:                 "ProduceResults 3/0 > Top 3/0 > EagerAggregation 7/20 > " + scan,
		`MATCH (n:Sorted) WITH n ORDER BY n.v DESC, id(n) LIMIT 5 RETURN n.v ORDER BY n.v`:   "ProduceResults 5/0 > Sort 5/0 > Projection 5/0 > Top 5/0 > Projection 20/20 > " + scan,
		`MATCH (n:Sorted) WITH n ORDER BY n.v, id(n) LIMIT 100 RETURN n.v AS x ORDER BY n.v`: "ProduceResults 20/0 > Projection 20/0 > Top 20/0 > Projection 20/20 > " + scan,
	} {
		result, err := Exec(g, mustParseT(t, "PROFILE "+query))
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if got := profiledOperatorSummary(result.Profile); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
}

func TestExpressionPropertyReads(t *testing.T) {
	returned := func(source string) Expr {
		clauses := mustParseT(t, source).Clauses
		return clauses[len(clauses)-1].(ReturnClause).Projection.Items[0].Expr
	}
	reads, ok := expressionPropertyReads(returned(`MATCH (n) RETURN n.a + n.b + n.a`))
	if want := []propertyRead{{"n", "a"}, {"n", "b"}}; !ok || !slices.Equal(reads, want) {
		t.Fatalf("reads = %v, %v; want %v", reads, ok, want)
	}
	if _, ok := expressionPropertyReads(returned(`MATCH (n) RETURN toString(n.a)`)); ok {
		t.Fatal("a function call must keep the generic projection plan")
	}
}
