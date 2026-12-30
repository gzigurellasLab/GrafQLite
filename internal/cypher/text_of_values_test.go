package cypher

import "testing"

// The results were observed on Neo4j 5.26.31 and 2026.11.
func TestTextOfValues(t *testing.T) {
	g := fixture(t)
	for query, want := range map[string]any{
		`RETURN toString(point({x: 1, y: 2}))`:                                    "point({x: 1.0, y: 2.0, crs: 'cartesian'})",
		`RETURN toString(point({x: 1.5, y: 2, z: 3}))`:                            "point({x: 1.5, y: 2.0, z: 3.0, crs: 'cartesian-3d'})",
		`RETURN toString(point({longitude: 1, latitude: 2}))`:                     "point({x: 1.0, y: 2.0, crs: 'wgs-84'})",
		`RETURN toStringOrNull(point({longitude: 1, latitude: 2, height: 1e10}))`: "point({x: 1.0, y: 2.0, z: 1.0E10, crs: 'wgs-84-3d'})",
		`RETURN 'a' + point({x: 1, y: 2})`:                                        "apoint({x: 1.0, y: 2.0, crs: 'cartesian'})",
		`RETURN duration('P1D') + 'a'`:                                            "P1Da",
		`RETURN 'a' + duration('P1D')`:                                            "aP1D",
		`CYPHER 25 RETURN toString([1])`:                                          "[1]",
		`CYPHER 25 RETURN toString([[1], ['a']])`:                                 "[[1], [a]]",
		`CYPHER 25 UNWIND [1, ['a', 'b']] AS f WITH f SKIP 1 RETURN toString(f)`:  "[a, b]",
		`CYPHER 25 RETURN toString([1, 'a', null, 1.5, true, {a: 1}])`:            "[1, a, null, 1.5, true, {a: 1}]",
	} {
		if got := col(run(t, g, query), 0)[0]; got != want {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
	assertAcceptance(t, `RETURN toString([1])`, false)
}
