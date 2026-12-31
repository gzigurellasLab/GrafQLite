package grafqlite_test

import (
	"slices"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func TestResultHasPlan(t *testing.T) {
	database := open(t)
	if _, err := database.Query("UNWIND range(1, 2000) AS i CREATE (:A {x: i})"); err != nil {
		t.Fatal(err)
	}
	const query = "MATCH (n:A) WHERE n.x % 2 = 0 RETURN n.x AS x"
	plan := func(prefix string) (*grafqlite.Plan, int, time.Duration) {
		t.Helper()
		start := time.Now()
		result, err := database.Query(prefix + query)
		if err != nil {
			t.Fatal(err)
		}
		return result.Plan, len(result.Rows), time.Since(start)
	}
	if got, rows, _ := plan(""); got != nil || rows != 1000 {
		t.Errorf("without a prefix: %+v, %d rows", got, rows)
	}
	operators := func(plan *grafqlite.Plan) (out []*grafqlite.Plan) {
		for ; plan != nil; plan = plan.Children[0] {
			if out = append(out, plan); len(plan.Children) == 0 {
				break
			}
		}
		return out
	}
	explained, rows, _ := plan("EXPLAIN ")
	if explained == nil || rows != 0 {
		t.Fatalf("EXPLAIN: %+v, %d rows", explained, rows)
	}
	all := operators(explained)
	last := all[len(all)-1]
	if all[0].Operator != "ProduceResults" || all[0].Details != "x" || all[0].Arguments["version"] != "CYPHER 5" ||
		last.Operator != "NodeByLabelScan" || last.Details != "n:A" || last.EstimatedRows != 2000 || !slices.Equal(last.Identifiers, []string{"n"}) ||
		last.Profiled || last.Rows != 0 {
		t.Errorf("EXPLAIN: %+v … %+v", all[0], last)
	}
	profiled, rows, elapsed := plan("PROFILE ")
	if profiled == nil || rows != 1000 {
		t.Fatalf("PROFILE: %+v, %d rows", profiled, rows)
	}
	all = operators(profiled)
	last = all[len(all)-1]
	if !last.Profiled || last.Rows != 2000 || last.DBHits < 2000 || all[0].Rows != 1000 {
		t.Errorf("PROFILE: %+v … %+v", all[0], last)
	}
	var sum time.Duration
	for _, operator := range all {
		sum += operator.Time
	}
	if sum <= 0 || sum > elapsed {
		t.Errorf("the operators took %v of %v", sum, elapsed)
	}
}
