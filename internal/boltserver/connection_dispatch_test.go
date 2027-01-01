package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestBoltProfileMetadataConvertsNestedOperatorTimesToMilliseconds(t *testing.T) {
	profile := map[string]any{
		"operatorType":    "ProduceResults",
		"time":            int64(1999),
		"rows":            int64(3),
		"dbHits":          int64(0),
		"pageCacheHits":   int64(0),
		"pageCacheMisses": int64(0),
		"args":            map[string]any{"Details": "n"},
		"children": []any{
			map[string]any{
				"operatorType":    "NodeByLabelScan",
				"time":            int64(999),
				"rows":            int64(3),
				"dbHits":          int64(3),
				"pageCacheHits":   int64(0),
				"pageCacheMisses": int64(0),
				"args":            map[string]any{"estimatedRows": float64(3)},
			},
		},
	}

	got := boltProfileMetadata(profile)
	cypher.NumberOperators(got)
	if got["time"] != int64(1) || got["rows"] != int64(3) || got["dbHits"] != int64(0) {
		t.Fatalf("root profile metadata = %#v", got)
	}
	rootArgs := got["args"].(map[string]any)
	if rootArgs["Id"] != int64(0) || rootArgs["Rows"] != int64(3) || rootArgs["DbHits"] != int64(0) || rootArgs["PageCacheHits"] != int64(0) || rootArgs["PageCacheMisses"] != int64(0) {
		t.Fatalf("root PROFILE arguments = %#v", rootArgs)
	}
	children := got["children"].([]any)
	child := children[0].(map[string]any)
	if child["time"] != int64(0) || child["rows"] != int64(3) || child["dbHits"] != int64(3) {
		t.Fatalf("child profile metadata = %#v", child)
	}
	childArgs := child["args"].(map[string]any)
	if childArgs["Id"] != int64(1) || childArgs["Rows"] != int64(3) || childArgs["DbHits"] != int64(3) || childArgs["PageCacheHits"] != int64(0) || childArgs["PageCacheMisses"] != int64(0) {
		t.Fatalf("child PROFILE arguments = %#v", childArgs)
	}
	if profile["time"] != int64(1999) || profile["children"].([]any)[0].(map[string]any)["time"] != int64(999) {
		t.Fatalf("wire conversion mutated internal profile measurements: %#v", profile)
	}
	if _, mutated := profile["args"].(map[string]any)["Rows"]; mutated {
		t.Fatalf("wire metadata mutation leaked back into internal arguments: %#v", profile["args"])
	}
}

func TestBoltProfilePlanIDsNumberBoundHashJoinInputFirst(t *testing.T) {
	profile := map[string]any{
		"operatorType": "NodeRightOuterHashJoin",
		"args":         map[string]any{"Details": "n"},
		"children": []any{
			map[string]any{"operatorType": "OptionalBranch", "args": map[string]any{}},
			map[string]any{"operatorType": "BoundInput", "args": map[string]any{}},
		},
	}

	got := boltProfileMetadata(profile)
	cypher.NumberOperators(got)
	children := got["children"].([]any)
	branchArgs := children[0].(map[string]any)["args"].(map[string]any)
	inputArgs := children[1].(map[string]any)["args"].(map[string]any)
	if got["args"].(map[string]any)["Id"] != int64(0) || inputArgs["Id"] != int64(1) || branchArgs["Id"] != int64(2) {
		t.Fatalf("outer hash-join plan IDs = root %#v, branch %#v, input %#v; want 0, 2, 1", got["args"], branchArgs, inputArgs)
	}
}

func TestBoltProfilePlanIDsTraverseNestedBoundBranchBeforeOptionalBranch(t *testing.T) {
	profile := map[string]any{
		"operatorType": "ProduceResults",
		"args":         map[string]any{},
		"children": []any{map[string]any{
			"operatorType": "NodeRightOuterHashJoin",
			"args":         map[string]any{},
			"children": []any{
				map[string]any{
					"operatorType": "CacheProperties",
					"args":         map[string]any{},
					"children": []any{map[string]any{
						"operatorType": "Filter",
						"args":         map[string]any{},
						"children":     []any{map[string]any{"operatorType": "DirectedRelationshipTypeScan", "args": map[string]any{}}},
					}},
				},
				map[string]any{
					"operatorType": "CartesianProduct",
					"args":         map[string]any{},
					"children": []any{
						map[string]any{"operatorType": "NodeByLabelScan", "args": map[string]any{"Details": "e"}},
						map[string]any{"operatorType": "NodeByLabelScan", "args": map[string]any{"Details": "s"}},
					},
				},
			},
		}},
	}

	cypher.NumberOperators(profile)
	join := profile["children"].([]any)[0].(map[string]any)
	children := join["children"].([]any)
	optional := children[0].(map[string]any)
	input := children[1].(map[string]any)
	inputChildren := input["children"].([]any)
	optionalFilter := optional["children"].([]any)[0].(map[string]any)
	optionalScan := optionalFilter["children"].([]any)[0].(map[string]any)
	if profile["args"].(map[string]any)["Id"] != int64(0) ||
		join["args"].(map[string]any)["Id"] != int64(1) ||
		input["args"].(map[string]any)["Id"] != int64(2) ||
		inputChildren[0].(map[string]any)["args"].(map[string]any)["Id"] != int64(4) ||
		inputChildren[1].(map[string]any)["args"].(map[string]any)["Id"] != int64(3) ||
		optional["args"].(map[string]any)["Id"] != int64(5) ||
		optionalFilter["args"].(map[string]any)["Id"] != int64(6) ||
		optionalScan["args"].(map[string]any)["Id"] != int64(7) {
		t.Fatalf("nested hash-join plan IDs do not follow Neo4j's bound-side depth-first order: %#v", profile)
	}
}

// The numbers are those of Neo4j 2026.11: the right side of an operator with
// two inputs comes first.
func TestOperatorsHaveNumbers(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	for query, want := range map[string]string{
		"MATCH (a:Person), (b:City) RETURN a, b":                                "ProduceResults 0, CartesianProduct 1, NodeByLabelScan 3, NodeByLabelScan 2",
		"UNWIND [1, 2] AS x CALL (x) { MATCH (n:Person) RETURN n } RETURN x, n": "ProduceResults 0, Apply 1, Unwind 4, NodeByLabelScan 2, Argument 3",
		"CREATE (:Person)": "ProduceResults 0, EmptyResult 1, Create 2",
	} {
		for _, kind := range []string{"plan", "profile"} {
			prefix := "EXPLAIN "
			if kind == "profile" {
				prefix = "PROFILE "
			}
			client.run(msgSuccess, prefix+query)
			answer := client.expect(msgSuccess, msgPullAll, map[string]any{"n": int64(-1)})
			plan, _ := answer.meta[kind].(map[string]any)
			if got := strings.Join(numberedOperators(plan), ", "); got != want {
				t.Errorf("%s%s\ngot  %s\nwant %s", prefix, query, got, want)
			}
		}
	}
}

func numberedOperators(plan map[string]any) []string {
	arguments, _ := plan["args"].(map[string]any)
	numbered := []string{fmt.Sprint(plan["operatorType"], " ", arguments["Id"])}
	children, _ := plan["children"].([]any)
	for _, child := range children {
		numbered = append(numbered, numberedOperators(child.(map[string]any))...)
	}
	return numbered
}
