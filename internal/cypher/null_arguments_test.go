package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A null argument gives null, whatever the other argument is.
func TestNullArgumentsGiveNull(t *testing.T) {
	for _, expression := range []string{
		"duration.between(null, 7)", "duration.between('abc', null)", "duration_between(null, true)",
		"uuid(null, 7)", "uuid(7, null)", "uuid(null, null)",
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN "+expression+" AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != nil {
			t.Errorf("%s is %v, want null", expression, got)
		}
	}
}
