package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCypherRuntimeOptionWithoutExplicitVersion(t *testing.T) {
	for _, queryText := range []string{
		`PROFILE CYPHER runtime=slotted RETURN 1 AS value`,
		`PROFILE CYPHER 25 runtime=slotted RETURN 1 AS value`,
		`PROFILE CYPHER runtime=pipelined RETURN 1 AS value`,
		`PROFILE CYPHER 25 runtime=PIPELINED RETURN 1 AS value`,
	} {
		t.Run(queryText, func(t *testing.T) {
			query, err := Parse(queryText)
			if err != nil {
				t.Fatalf("Parse(%q): %v", queryText, err)
			}
			wantRuntime := "slotted"
			if strings.Contains(strings.ToLower(queryText), "runtime=pipelined") {
				wantRuntime = "pipelined"
			}
			if !query.Profile || !strings.EqualFold(query.Options["runtime"], wantRuntime) {
				t.Fatalf("parsed profile/options = %v/%#v", query.Profile, query.Options)
			}
			result, err := Exec(graph.New(), query)
			if err != nil {
				t.Fatalf("Exec(%q): %v", queryText, err)
			}
			if !reflect.DeepEqual(result.Rows, [][]any{{int64(1)}}) {
				t.Fatalf("rows = %#v, want [[1]]", result.Rows)
			}
			args, _ := result.Profile["args"].(map[string]any)
			wantRuntimeMetadata := strings.ToUpper(query.Options["runtime"])
			if args["runtime"] != wantRuntimeMetadata || args["runtime-impl"] != wantRuntimeMetadata {
				t.Fatalf("profile runtime metadata = %#v/%#v, want %s", args["runtime"], args["runtime-impl"], wantRuntimeMetadata)
			}
		})
	}
}
