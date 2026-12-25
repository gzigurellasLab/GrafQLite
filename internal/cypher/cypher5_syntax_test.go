package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

func TestCreateAndMergeStoreLabelConjunctions(t *testing.T) {
	for _, query := range []string{
		`CREATE (n:A&B) RETURN labels(n)`,
		`CREATE (n:(A&$('B'))) RETURN labels(n)`,
		`CYPHER 25 CREATE (n:$all(['A', 'B'])) RETURN labels(n)`,
		`MERGE (n:A&B {k: 1}) RETURN labels(n)`,
		`CYPHER 25 MERGE (n:$all(['A', 'B'])) RETURN labels(n)`,
	} {
		g := graph.New()
		result, err := Exec(g, mustParse(t, query))
		if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{[]any{"A", "B"}}}) {
			t.Errorf("%s = %#v, %v", query, result, err)
			continue
		}
		stored, err := Exec(g, mustParse(t, `MATCH (n:A:B) RETURN count(n)`))
		if err != nil || !reflect.DeepEqual(stored.Rows, [][]any{{int64(1)}}) {
			t.Errorf("%s stored %#v, %v", query, stored, err)
		}
	}
	for _, query := range []string{
		`CREATE (:A|B)`,
		`CREATE (:!A)`,
		`CREATE (:%)`,
		`MERGE (:A&!B)`,
		`CYPHER 25 CREATE (:$any(['A']))`,
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, query)); err == nil || !strings.Contains(err.Error(), "label expressions") {
			t.Errorf("%s error = %v", query, err)
		}
		if g.NodeCount() != 0 {
			t.Errorf("%s created %d nodes", query, g.NodeCount())
		}
	}
}

func TestSubqueryEndingInFinishKeepsOuterRows(t *testing.T) {
	want := [][]any{{int64(1)}, {int64(2)}}
	for _, call := range []string{
		`CALL (x) { CREATE (:Written {x: x}) FINISH }`,
		`CALL (x) { UNWIND [] AS missing FINISH }`,
		`CALL (x) { UNWIND [1, 2, 3] AS many FINISH }`,
		`OPTIONAL CALL (x) { MATCH (:Missing) FINISH }`,
		`CALL (x) { CREATE (:Written) FINISH } IN TRANSACTIONS OF 1 ROW`,
		`CALL (x) { CREATE (:Written) FINISH } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW`,
	} {
		result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 UNWIND [1, 2] AS x `+call+` RETURN x ORDER BY x`))
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Errorf("%s = %#v, %v; want %#v", call, result, err, want)
		}
	}
}
