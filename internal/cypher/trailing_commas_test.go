package cypher

import "testing"

func TestTrailingCommasAreRejected(t *testing.T) {
	for query, valid := range map[string]bool{
		`RETURN [1,] AS a`:                                 false,
		`RETURN [,] AS a`:                                  false,
		`RETURN {a: 1,} AS a`:                              false,
		`WITH {a: 1} AS m RETURN m {.a,} AS a`:             false,
		`CREATE (:N {a: 1,})`:                              false,
		`MATCH (n) SET n += {a: 1,}`:                       false,
		`WITH 1 AS a CALL (a,) { RETURN 1 AS b } RETURN b`: false,
		`CALL db.awaitIndexes(1,)`:                         false,
		`RETURN abs(1,) AS a`:                              false,
		`RETURN [] AS a`:                                   true,
		`RETURN {} AS a`:                                   true,
		`RETURN [1, 2] AS a`:                               true,
		`WITH {a: 1} AS m RETURN m {.a, b: 2} AS a`:        true,
		`WITH 1 AS a, 2 AS c CALL (a, c) { RETURN 1 AS b } RETURN b`: true,
		`CALL db.awaitIndexes(1)`:                                    true,
	} {
		assertAcceptance(t, query, valid)
	}
}
