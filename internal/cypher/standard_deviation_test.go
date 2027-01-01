package cypher

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 2026.12 corrects the spelling of stdev_samp() and stdev_pop().
func TestStandardDeviationNames(t *testing.T) {
	const values = "CYPHER 25 UNWIND [1, 2, 4] AS x "
	g := graph.New()
	got := run(t, g, values+"RETURN stdDev_samp(x) = stDev(x), stdDev_pop(x) = stDevP(x), stddev_samp(null), STDDEV_POP(DISTINCT 1)")
	if text := fmt.Sprint(got.Rows); text != "[[true true <nil> 0]]" {
		t.Errorf("got %s", text)
	}
	if err := runErr(t, g, "RETURN stdDev_samp(1)"); err == nil {
		t.Error("stdDev_samp() works in Cypher 5")
	}
	functions := map[string]FunctionInfo{}
	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		functions[function.Name] = function
	}
	for old, name := range map[string]string{"stdev_samp": "stdDev_samp", "stdev_pop": "stdDev_pop"} {
		want := []string{"01N01 39  with replacement. " + old + " is deprecated. It is replaced by " + name + "."}
		if got := deprecationsIn(t, values+"RETURN "+old+"(x)", "25"); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", old, got, want)
		}
		if got := deprecationsIn(t, values+"RETURN "+name+"(x)", "25"); len(got) != 0 {
			t.Errorf("%s: got %q", name, got)
		}
		if f := functions[old]; !f.IsDeprecated || f.DeprecatedBy != name {
			t.Errorf("%s: %+v", old, f)
		}
		if f := functions[name]; f.IsDeprecated || !f.Aggregating || f.Signature != name+"(input :: FLOAT) :: FLOAT" || f.Description != functions[old].Description {
			t.Errorf("%s: %+v", name, f)
		}
	}
}
