package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// A repeated part that is repeated 0 times has no conditions for the node where
// it is.
func TestZeroRepetitionsAtTheStartOfAPattern(t *testing.T) {
	g := graph.New()
	run(t, g, "CREATE (:A {n: 1})-[:R]->(:B {n: 2})-[:R]->(:C {n: 3})")
	all := [][]any{{int64(0), int64(1)}, {int64(0), int64(2)}, {int64(0), int64(3)}, {int64(1), int64(2)}}
	for query, want := range map[string][][]any{
		"MATCH ((a:A)-->(b)){0,2} (c) RETURN size(a) AS s, c.n AS n ORDER BY s, n":             all,
		"MATCH ((a {n: 1})-->(b)){0,2} (c) RETURN size(a) AS s, c.n AS n ORDER BY s, n":        all,
		"MATCH ((a WHERE a.n = 1)-->(b)){0,2} (c) RETURN size(a) AS s, c.n AS n ORDER BY s, n": all,
		"MATCH p = ((:A)-->())* (c) RETURN length(p) AS s, c.n AS n ORDER BY s, n":             all,
		"MATCH ((a:A)-->(b))* (c:B) RETURN size(a) AS s, c.n AS n ORDER BY s, n":               {all[1], all[3]},
		"MATCH ((a:A)-->(b))+ (c) RETURN size(a) AS s, c.n AS n":                               {all[3]},
		"MATCH ((a:A)-->(b))* ((c:B)-->(d))+ RETURN size(a) AS s, size(c) AS n ORDER BY s":     {{int64(0), int64(1)}, {int64(1), int64(1)}},
		"MATCH (c:C) MATCH ((a:A)-->(b))* (c) RETURN size(a) AS s, c.n AS n":                   {all[2]},
		"MATCH ANY SHORTEST ((a:A)-->(b))* (c) RETURN size(a) AS s, c.n AS n ORDER BY s, n":    all,
	} {
		if got := run(t, g, query).Rows; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
}
