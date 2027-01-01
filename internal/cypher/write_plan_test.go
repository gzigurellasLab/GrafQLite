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

// The plan names each write and says what it writes, as in Neo4j.
func TestDetailsOfWrites(t *testing.T) {
	catalog := graph.New()
	for _, test := range []struct{ query, operator, details string }{
		{"CREATE (a:A:B {i: 1}), (c)<-[r:R {k: $q}]-(a)", "Create", "(a:A:B {i: 1}), (c), (c)<-[r:R {k: $q}]-(a)"},
		{"MATCH (a:A), (b:B) CREATE (a)-[:T]->(b)", "Create", "(a)-[anon_0:T]->(b)"},
		{"MATCH (a:A) CREATE (a)-[:T {x: a.i}]->(:C)-[q:Q]->(d)", "Create", "(anon_1:C), (d), (a)-[anon_0:T {x: a.i}]->(anon_1), (anon_1)-[q:Q]->(d)"},
		{"CREATE (n:$($q))", "Create", "(n:$($q))"},
		{"MERGE (n:A {i: 1}) ON CREATE SET n.x = 1 ON MATCH SET n.x = 2, n:B", "Merge", "CREATE (n:A {i: 1}), ON MATCH SET n.x = 2, n:B, ON CREATE SET n.x = 1"},
		{"MATCH (a:A) MERGE (a)-[r:R]->(b:B)", "Merge", "CREATE (b:B), (a)-[r:R]->(b)"},
		{"MATCH (n:A) SET n.x = 1", "SetProperty", "n.x = 1"},
		{"MATCH (n:A) SET n.x = 1, n.y = 2", "SetProperties", "n.x = 1, n.y = 2"},
		{"MATCH (n:A) SET n[$q] = 2", "SetDynamicProperty", "n[$q] = 2"},
		{"MATCH (n:A) SET n:L:M, n:$($q)", "SetLabels", "n:L:M, n:$($q)"},
		{"MATCH (n:A) SET n = {x: 1}", "SetNodePropertiesFromMap", "n = {x: 1}"},
		{"MATCH (n:A)-[r]->() SET r += $m", "SetRelationshipPropertiesFromMap", "r += $m"},
		{"MATCH (n:A) REMOVE n.x", "SetProperty", "n.x = NULL"},
		{"MATCH (n:A) REMOVE n[$q]", "SetDynamicProperty", "n[$q] = NULL"},
		{"MATCH (n:A) REMOVE n:L:M", "RemoveLabels", "n:L:M"},
		{"MATCH (n:A)-[r]->() DELETE r, n", "Delete", "r, n"},
		{"MATCH (n:A) DETACH DELETE n", "DetachDelete", "n"},
		{"MATCH (n:A) FOREACH (x IN [1, 2] | SET n.m = x CREATE (:B {x: x}) DELETE n)", "Foreach", "x IN [1, 2], SET n.m = x, CREATE (anon_0:B {x: x}), DELETE n"},
		{"UNWIND [1, 2] AS i CALL (i) { CREATE (:A {i: i}) }", "SubqueryForeach", ""},
		{"UNWIND [1, 2] AS i CALL (i) { CREATE (:A {i: i}) } IN TRANSACTIONS", "TransactionForeach", "IN TRANSACTIONS OF 1000 ROWS ON ERROR FAIL"},
		{"UNWIND [1, 2] AS i CREATE (:A)", "Unwind", "[1, 2] AS i"},
		{"CALL db.labels() YIELD label RETURN label", "ProcedureCall", "db.labels() :: (label :: STRING)"},
	} {
		result, err := ExecParams(catalog, mustParse(t, "CYPHER 25 EXPLAIN "+test.query), Params{"q": "k", "m": map[string]any{"z": int64(1)}})
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
			continue
		}
		found := findPlanOperatorByType(result.Plan, test.operator)
		if found == nil {
			t.Errorf("%s: no %s in %s", test.query, test.operator, planText(result.Plan))
			continue
		}
		if details, _ := found["args"].(map[string]any)["Details"].(string); details != test.details {
			t.Errorf("%s: %q, want %q", test.query, details, test.details)
		}
	}
}

// A write keeps the variables of its input.
func TestVariablesAfterWrites(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, "EXPLAIN MATCH (a:A) SET a.x = 1 CREATE (b:B)"))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(findPlanOperatorByType(result.Plan, "Create")["identifiers"]); got != "[a b]" {
		t.Errorf("variables %s after CREATE", got)
	}
}
