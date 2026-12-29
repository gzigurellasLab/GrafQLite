package tck

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestStrictRunnerTurnsSkippedScenarioIntoFailure(t *testing.T) {
	scenario := &Scenario{
		Name:  "sorted result setup",
		Steps: []Step{{Text: "result sorted by value"}},
	}

	strict := NewRunner()
	strict.Strict = true
	strict.RunScenario("strict", scenario)
	if strict.Skipped != 0 || strict.Failed != 1 || strict.Total != 1 {
		t.Fatalf("strict result = passed=%d failed=%d skipped=%d total=%d", strict.Passed, strict.Failed, strict.Skipped, strict.Total)
	}
	if len(strict.Failures) != 1 || !strict.Failures[0].Failed {
		t.Fatalf("strict failure record = %#v", strict.Failures)
	}

	nonstrict := NewRunner()
	nonstrict.RunScenario("non-strict", scenario)
	if nonstrict.Skipped != 1 || nonstrict.Failed != 0 || nonstrict.Total != 0 {
		t.Fatalf("non-strict result = passed=%d failed=%d skipped=%d total=%d", nonstrict.Passed, nonstrict.Failed, nonstrict.Skipped, nonstrict.Total)
	}
}

func TestTCKComparableRowsPreserveTypedValuesAndRenderEntities(t *testing.T) {
	node := &graph.Node{ID: 7, Labels: []string{"Person"}, Props: graph.Properties{
		"at":     testTemporal("10:35:00"),
		"values": []any{testTemporal("11:40:00")},
	}}
	rel := &graph.Relationship{ID: 9, Type: "KNOWS", Start: 7, End: 8, Props: graph.Properties{"at": testTemporal("11:40:00")}}
	path := cypher.PathValue{node, rel, &graph.Node{ID: 8, Labels: []string{"Person"}, Props: graph.Properties{}}}
	result := &cypher.Result{
		Rows:    [][]any{{"10:35:00", nil, nil, nil}},
		RawRows: [][]any{{testTemporal("10:35:00"), node, rel, path}},
	}

	rows := tckComparableRows(result)
	if len(rows) != 1 || len(rows[0]) != 4 {
		t.Fatalf("comparable rows = %#v", rows)
	}
	if _, ok := rows[0][0].(testTemporal); !ok {
		t.Fatalf("typed scalar was lost: %T", rows[0][0])
	}
	nodeMap, ok := rows[0][1].(map[string]any)
	if !ok || nodeMap["id"] != int64(7) || nodeMap["labels"].([]string)[0] != "Person" {
		t.Fatalf("node comparable value = %#v", rows[0][1])
	}
	if _, ok := nodeMap["properties"].(map[string]any)["at"].(testTemporal); !ok {
		t.Fatalf("node temporal property lost its type: %#v", nodeMap)
	}
	if _, ok := nodeMap["properties"].(map[string]any)["values"].([]any)[0].(testTemporal); !ok {
		t.Fatalf("nested temporal property lost its type: %#v", nodeMap)
	}
	relMap, ok := rows[0][2].(map[string]any)
	if !ok || relMap["type"] != "KNOWS" || relMap["start"] != int64(7) || relMap["end"] != int64(8) {
		t.Fatalf("relationship comparable value = %#v", rows[0][2])
	}
	pathValue, ok := rows[0][3].([]any)
	if !ok || len(pathValue) != 3 {
		t.Fatalf("path comparable value = %#v", rows[0][3])
	}
}

func TestTCKComparableRowsFallsBackToRenderedAndNilResults(t *testing.T) {
	if got := tckComparableRows(nil); got != nil {
		t.Fatalf("nil result rows = %#v", got)
	}
	result := &cypher.Result{Rows: [][]any{{"rendered"}}}
	if got := tckComparableRows(result); got[0][0] != "rendered" {
		t.Fatalf("fallback rows = %#v", got)
	}
}
