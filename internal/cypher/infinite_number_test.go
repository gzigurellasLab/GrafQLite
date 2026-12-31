package cypher

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 5.26 and 2026.11.
func TestFloatRemainderOfZeroIsNaN(t *testing.T) {
	for _, expression := range []string{"1.5 % 0", "1.5 % 0.0", "7 % 0.0", "0.0 % 0", "7 % -0.0", "(1.0 / 0) % 0"} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got, ok := result.Rows[0][0].(float64); !ok || !math.IsNaN(got) {
			t.Errorf("%s is %v, want NaN", expression, result.Rows[0][0])
		}
	}
	if _, err := Exec(graph.New(), mustParse(t, "RETURN 7 % 0 AS x")); err == nil {
		t.Error("7 % 0 is not an error")
	}
}

func TestTooLongDurationIsAnArgumentError(t *testing.T) {
	for expression, value := range map[string]string{
		"duration('P1D') * 1e300":        "1.0E300",
		"duration('P1M') / 0.0":          "Infinity",
		"duration('P1MT1S') * (1.0 / 0)": "Infinity",
	} {
		_, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		var argument *ArgumentError
		if want := "will cause overflow. Value was " + value; !errors.As(err, &argument) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", expression, err, want)
		}
	}
}

func TestDeviationOfOneInfiniteNumberIsZero(t *testing.T) {
	for _, function := range []string{"stDev", "stDevP"} {
		result, err := Exec(graph.New(), mustParse(t, "UNWIND [1.0 / 0] AS v RETURN "+function+"(v) AS x"))
		if err != nil || result.Rows[0][0] != 0.0 {
			t.Errorf("%s: %v, %v", function, result, err)
		}
	}
}
