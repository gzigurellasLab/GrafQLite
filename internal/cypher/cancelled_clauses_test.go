package cypher

import (
	"errors"
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// cancelledLater cancels a query after some checks.
type cancelledLater struct{ checks int }

func (c *cancelledLater) IsCancelled() bool {
	c.checks--
	return c.checks < 0
}

// A query must ask at least once for 2,000 rows, whatever its clauses do with
// them.
func TestEachClauseCanStopTheQuery(t *testing.T) {
	const size = 100000
	list := make([]any, size)
	for i := range list {
		list[i] = int64(i)
	}
	checksOf := func(clauses string) int {
		g := graph.New()
		run(t, g, "CREATE (:One)")
		cancellation := &cancelledLater{checks: math.MaxInt}
		if _, err := ExecParams(g, mustParse(t, "CYPHER 25 UNWIND $list AS x "+clauses), Params{"list": list, "__gql.cancel": cancellation}); err != nil {
			t.Errorf("%s: %v", clauses, err)
		}
		return math.MaxInt - cancellation.checks
	}
	unwind := checksOf("FINISH")
	for _, clauses := range []string{
		"CREATE (:A)",
		"MERGE (:A)",
		"MATCH (a:One) SET a.x = x",
		"MATCH (a:One) DELETE a",
		"WITH x WHERE x < 0 RETURN x",
		"FILTER x < 0 RETURN x",
		"LET y = x RETURN y",
		"RETURN x + 1",
		"RETURN x ORDER BY -x",
		"RETURN DISTINCT x % 7",
		"RETURN x % 7, count(*)",
		"WITH x % 7 AS y, collect(x) AS c RETURN y",
	} {
		if checks := checksOf(clauses) - unwind; checks < size/2000 {
			t.Errorf("%s: %d checks", clauses, checks)
		}
	}
}

func TestStoppedQueryHasNoRows(t *testing.T) {
	_, err := ExecParams(graph.New(), mustParse(t, "UNWIND range(1, 100000) AS x RETURN x + 1"), Params{"__gql.cancel": &cancelledLater{checks: 50}})
	if !errors.Is(err, ErrQueryTerminated) {
		t.Errorf("got %v", err)
	}
}
