package cypher

import (
	"reflect"
	"testing"
)

// The results were observed on Neo4j 5.26.31 and 2026.11.
func TestMapPlusMap(t *testing.T) {
	g := fixture(t)
	type m = map[string]any
	for query, want := range map[string]any{
		`RETURN {a: 1} + {b: 2}`:                                  m{"a": int64(1), "b": int64(2)},
		`RETURN {a: 1, c: null} + {a: 2, b: null}`:                m{"a": int64(2), "b": nil, "c": nil},
		`RETURN {a: {x: 1}} + {a: {y: 1}}`:                        m{"a": m{"y": int64(1)}},
		`RETURN {a: 1} + null`:                                    nil,
		`RETURN ({a: 1} + {b: 2}).b`:                              int64(2),
		`RETURN {a: 1} + {b: 1} + [1]`:                            []any{m{"a": int64(1), "b": int64(1)}, int64(1)},
		`RETURN reduce(m = {}, k IN ['a', 'b'] | m + {z: k})`:     m{"z": "b"},
		`UNWIND [1, {a: 1}] AS a WITH a SKIP 1 RETURN a + {b: 1}`: m{"a": int64(1), "b": int64(1)},
		`WITH {name: 'Ada', x: 1} AS n RETURN n{.name} + {b: 1}`:  m{"name": "Ada", "b": int64(1)},
	} {
		if got := col(run(t, g, "CYPHER 25 "+query), 0)[0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
		if query != `RETURN {a: 1} + null` {
			if _, err := Exec(g, mustParse(t, query)); err == nil {
				t.Errorf("Cypher 5 accepts %s", query)
			}
		}
	}
	for query, valid := range map[string]bool{
		`CYPHER 25 RETURN {a: 1} || {b: 1}`:     false,
		`CYPHER 25 RETURN {a: 1} - {b: 1}`:      false,
		`CYPHER 25 RETURN {a: 1} + 1`:           false,
		`CYPHER 25 RETURN {a: 1} + 'a'`:         false,
		`CYPHER 25 MATCH (n) RETURN n + {b: 1}`: false,
		`CYPHER 25 MATCH (n) RETURN {b: 1} + n`: false,
		`CYPHER 25 RETURN +date('2020-01-01')`:  false,
		`CYPHER 25 RETURN +duration('P1D')`:     false,
		`RETURN +date('2020-01-01')`:            true,
		`RETURN +duration('P1D')`:               true,
		`CYPHER 25 RETURN -duration('P1D')`:     false,
	} {
		assertAcceptance(t, query, valid)
	}
	unchanged := col(run(t, g, `CYPHER 25 WITH {a: 1} AS a WITH a, a + {a: 2} AS b RETURN a.a`), 0)[0]
	if unchanged != int64(1) {
		t.Errorf("the left map changed to %v", unchanged)
	}
}
