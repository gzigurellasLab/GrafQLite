package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestYieldOneColumnUnderTwoNames(t *testing.T) {
	g := graph.New()
	for _, query := range []string{
		"CALL dbms.components() YIELD name AS a, name AS b RETURN a = b AS same",
		"UNWIND [1] AS x CALL dbms.components() YIELD name AS a, edition, name AS b WHERE a = b RETURN a = b AS same",
		"OPTIONAL CALL dbms.components() YIELD name AS a, name AS b RETURN a = b AS same",
	} {
		result, err := Exec(g, mustParse(t, query))
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if len(result.Rows) != 1 || result.Rows[0][0] != true {
			t.Errorf("%s: got %v", query, result.Rows)
		}
	}
}
