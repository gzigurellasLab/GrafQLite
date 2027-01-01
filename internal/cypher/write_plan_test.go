package cypher

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// planText writes the operators of a plan from the root to the leaves, and for
// a profile their rows. It writes only the first input of each.
func planText(plan map[string]any) string {
	var steps []string
	for plan != nil {
		step := fmt.Sprint(plan["operatorType"])
		if rows, measured := plan["rows"]; measured {
			step += fmt.Sprint(" ", rows)
		}
		steps = append(steps, step)
		children, _ := plan["children"].([]any)
		if len(children) == 0 {
			break
		}
		plan, _ = children[0].(map[string]any)
	}
	return strings.Join(steps, " < ")
}

// The plan of a query that returns nothing ends as in Neo4j, and a profile has
// the measurements of its operators.
func TestPlansOfQueriesWithoutRows(t *testing.T) {
	g := graph.New()
	for _, test := range []struct{ query, want string }{
		{"CREATE (:N)", "ProduceResults 0 < EmptyResult 0 < Create 1"},
		{"UNWIND [1, 2] AS i CREATE (:N {i: i})", "ProduceResults 0 < EmptyResult 0 < Create 2 < Unwind 2"},
		{"MATCH (n:N) SET n.x = 1", "ProduceResults 0 < EmptyResult 0 < SetProperty 3 < NodeByLabelScan 3"},
		{"MATCH (n:N) FINISH", "ProduceResults 0 < EmptyResult 0 < NodeByLabelScan 3"},
		{"MATCH (n:N) SET n.x = 1 FINISH", "ProduceResults 0 < EmptyResult 0 < SetProperty 3 < NodeByLabelScan 3"},
		{"UNWIND [1, 2] AS i CALL (i) { CREATE (:N) } IN TRANSACTIONS", "ProduceResults 0 < EmptyResult 0 < TransactionForeach 2 < Unwind 2"},
		{"MATCH (n:N) RETURN n", "ProduceResults 5 < NodeByLabelScan 5"},
		{"RETURN 1 AS x NEXT CREATE (:N)", "ProduceResults 0 < EmptyResult 0 < Create 1"},
	} {
		profile, err := Exec(g, mustParse(t, "CYPHER 25 PROFILE "+test.query))
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
			continue
		}
		if got := planText(profile.Profile); !strings.HasPrefix(got, test.want) {
			t.Errorf("PROFILE %s: %s, want %s", test.query, got, test.want)
		}
		explained, err := Exec(g, mustParse(t, "CYPHER 25 EXPLAIN "+test.query))
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
			continue
		}
		var operators []string
		for _, step := range strings.Split(test.want, " < ") {
			operators = append(operators, strings.Fields(step)[0])
		}
		if got := planText(explained.Plan); !strings.HasPrefix(got, strings.Join(operators, " < ")) {
			t.Errorf("EXPLAIN %s: %s, want %s", test.query, got, operators)
		}
		for _, plan := range []map[string]any{profile.Profile, explained.Plan} {
			args := plan["args"].(map[string]any)
			if args["planner"] != "COST" || args["Details"] == nil || args["EstimatedRows"] == nil {
				t.Errorf("%s: arguments %v of the first operator", test.query, args)
			}
		}
	}
}
