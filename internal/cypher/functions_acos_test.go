package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestNeo4jAcosMatchesJavaFdlibmResults(t *testing.T) {
	tests := []struct {
		input float64
		want  float64
	}{
		{input: -1, want: math.Pi},
		{input: -0.75, want: 2.4188584057763776},
		{input: -0.5, want: 2.0943951023931957},
		{input: -0.25, want: 1.8234765819369754},
		{input: math.Copysign(0, -1), want: math.Pi / 2},
		{input: math.Ldexp(1, -58), want: math.Pi / 2},
		{input: 0.25, want: 1.318116071652818},
		{input: 0.5, want: 1.0471975511965979},
		{input: 0.75, want: 0.7227342478134157},
		{input: 1, want: 0},
	}
	for _, test := range tests {
		if got := neo4jAcos(test.input); got != test.want {
			t.Errorf("neo4jAcos(%0.17g) = %.17g (%016x), want %.17g (%016x)", test.input, got, math.Float64bits(got), test.want, math.Float64bits(test.want))
		}
	}
	for _, input := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -1.01, 1.01} {
		if got := neo4jAcos(input); !math.IsNaN(got) {
			t.Errorf("neo4jAcos(%v) = %v, want NaN", input, got)
		}
	}

	query, err := Parse(`RETURN acos(0.5)`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Exec(graph.New(), query)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != 1.0471975511965979 {
		t.Fatalf("Cypher acos(0.5) = %#v, err=%v; want Neo4j-compatible 1.0471975511965979", result, err)
	}
}
