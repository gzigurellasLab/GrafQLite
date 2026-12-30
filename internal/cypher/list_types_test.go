package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The accepted types were observed on Neo4j 5.26.31.
func TestListOperationsCheckTypesBeforeTheQueryRuns(t *testing.T) {
	const (
		lists    = "ListInt ListStr ListAny ListEmpty ListNull"
		temporal = "Date Time LocalTime LocalDateTime DateTime"
	)
	for _, test := range []struct{ expressions, accepted string }{
		{"@[0] ; @[0..1] ; [x IN @ | x] ; any(x IN @ WHERE true) ; reduce(sum = 0, x IN @ | sum)", lists + " Null Any"},
		{"@['a']", "Map Node Rel Duration " + temporal + " Null"},
		{"[1, 2][@] ; [1, 2][@..] ; [1, 2][..@] ; n.x[@]", "Integer Null Any"},
		{"{a: 1}[@] ; n[@]", "String Null Any"},
		{"@:Label", "Node Rel Null"},
		{"reduce(a = 1, x IN [1] | @) ; reduce(a = 1.5, x IN [1] | @)", "Integer Float Null Any"},
		{"reduce(a = 'a', x IN [1] | @)", "String Null Any"},
		{"reduce(a = date(), x IN [1] | @)", "Date Null Any"},
		{"reduce(a = [], x IN [1] | @)", "Boolean " + lists + " Null Any"},
		{"reduce(a = {a: 1}, x IN [1] | @)", "Map Null"},
		{"reduce(a = n, x IN [1] | @)", "Map Node Null"},
		{"reduce(a = p, x IN [1] | @)", "Path Null"},
		{"reduce(a = null, x IN [1] | @)", "Integer Float String Boolean Map Node Rel Path Point Duration " + temporal + " " + lists + " Null Any"},
	} {
		for expression := range strings.SplitSeq(test.expressions, " ; ") {
			assertAcceptedTypes(t, expression, strings.Fields(test.accepted))
		}
	}
}

func TestTypeOfListElementsIsKnown(t *testing.T) {
	for query, valid := range map[string]bool{
		`RETURN [1][0][0]`:                                false,
		`RETURN 'abc'[n.x]`:                               false,
		`RETURN keys(n)[0][0]`:                            false,
		`RETURN n.x[0].y`:                                 true,
		`RETURN null[1.5]`:                                true,
		`RETURN n.a['b']`:                                 false,
		`RETURN n['a']['b']`:                              true,
		`RETURN n[0..1]`:                                  false,
		`RETURN [x IN keys(n) | x - 1]`:                   false,
		`RETURN [x IN keys(n) | x + 1]`:                   true,
		`RETURN reduce(a = 1, x IN ['a'] | a + x)`:        false,
		`RETURN reduce(a = 1, x IN [1] | a + x) - 1`:      true,
		`RETURN toUpper(reduce(a = 1, x IN [1] | a + x))`: false,
		`RETURN reduce(a = '', x IN ['a'] | a - x)`:       false,
		`RETURN reduce(a = [], x IN [1] | a + x)[0]`:      true,
		`RETURN reduce(a = n, x IN [r] | x)`:              false,
		`RETURN single(x IN 'abc' WHERE true)`:            false,
		`RETURN 1 AS one LIMIT null`:                      false,
		`RETURN 1 AS one SKIP null`:                       false,
		`RETURN split('a', [(n)-->() | 1])`:               false,
		`RETURN split('a', [(n)-->() | 'a'])`:             true,
		`RETURN labels([(n)-->(m) | m][0])`:               true,
	} {
		query = "MATCH p = (n:Nope)-[r:NOPE]->() " + query
		_, err := Exec(graph.New(), mustParse(t, query))
		var syntax *SyntaxError
		if valid && err != nil || !valid && !errors.As(err, &syntax) {
			t.Errorf("%s: %v", query, err)
		}
	}
}

func TestNumberOfRowsIsCheckedAtRunTime(t *testing.T) {
	for _, clause := range []string{"LIMIT", "SKIP"} {
		for _, value := range []any{nil, 1.5, int64(-1)} {
			_, err := ExecParams(graph.New(), mustParse(t, "UNWIND [1, 2] AS x RETURN x "+clause+" $rows"), Params{"rows": value})
			var argument *ArgumentError
			var typ *TypeError
			if value == nil && !errors.As(err, &typ) || value != nil && !errors.As(err, &argument) {
				t.Errorf("%s %v: %v", clause, value, err)
			}
		}
	}
}
