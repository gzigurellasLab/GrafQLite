package cypher

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// coll.max() and coll.min() have the order of ORDER BY, as in Neo4j.
func TestExtremesOfMixedLists(t *testing.T) {
	for expression, want := range map[string]string{
		"coll.max([true, 'a'])":                              "true",
		"coll.min([true, 'a', 1])":                           "a",
		"coll.max([true, 'a', 1])":                           "1",
		"coll.min([[1], 'a'])":                               "[1]",
		"coll.max([date('2020-01-01'), 'a', time('10:00')])": "a",
		"coll.min([date('2020-01-01'), 'a', time('10:00')])": "2020-01-01",
	} {
		result, err := Exec(graph.New(), mustParse(t, "CYPHER 25 RETURN toString("+expression+") AS x"))
		if err != nil {
			t.Errorf("%s: %v", expression, err)
		} else if got := result.Rows[0][0]; got != want {
			t.Errorf("%s is %v, want %s", expression, got, want)
		}
	}
}
