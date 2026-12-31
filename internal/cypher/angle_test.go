package cypher

import (
	"math"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results are those of Neo4j 2026.11.
func TestAngles(t *testing.T) {
	for expression, want := range map[string]float64{
		"radians(-3)":   -0.05235987755982989,
		"radians(180)":  math.Pi,
		"degrees(33.3)": 1907.9494577856412,
		"degrees(3)":    171.88733853924697,
	} {
		result, err := Exec(graph.New(), mustParse(t, "RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %v, want %v", expression, got, want)
		}
	}
	result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN coth(0) AS x"))
	if err != nil || !math.IsNaN(result.Rows[0][0].(float64)) {
		t.Errorf("coth(0) is %v (%v), want NaN", result, err)
	}
}
