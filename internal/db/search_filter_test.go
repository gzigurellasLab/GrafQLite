package db

import (
	"reflect"
	"testing"
)

func TestSearchFilterSeesOuterVariables(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CYPHER 25 CREATE VECTOR INDEX near FOR (m:M) ON m.e WITH [m.y, m.r] OPTIONS {indexConfig: {`vector.dimensions`: 2, `vector.similarity_function`: 'euclidean'}}")
	mustQuery(t, d, `UNWIND range(0, 9) AS i CREATE (:M {n: i, e: [i, 1.0], y: i, r: i * 0.5})`)
	for query, want := range map[string][][]any{
		`MATCH (s:M {n: 5}) MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR s.e WHERE m.y < 7 AND m.r >= s.r LIMIT 4) RETURN m.n`:          {{int64(5)}, {int64(6)}},
		`MATCH (s:M {n: 5}) MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR s.e WHERE m.r >= s.r + 1 LIMIT 2) RETURN m.n`:                  {{int64(7)}, {int64(8)}},
		`UNWIND [1, 6] AS lo MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1.0, 1] WHERE lo <= m.y < lo + 5 LIMIT 2) RETURN lo, m.n`:    {{int64(1), int64(1)}, {int64(1), int64(2)}, {int64(6), int64(6)}, {int64(6), int64(7)}},
		`WITH null AS lo MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR [1.0, 1] WHERE m.y >= lo LIMIT 3) RETURN count(m)`:                {{int64(0)}},
		`MATCH (s:M {n: 5}) CALL (s) { MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR s.e WHERE m.r > s.r LIMIT 2) RETURN m } RETURN m.n`: {{int64(6)}, {int64(7)}},
		`MATCH (s:M {n: 5}) RETURN COLLECT { MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR s.e WHERE m.r > s.r LIMIT 2) RETURN m.n }`:    {{[]any{int64(6), int64(7)}}},
		`MATCH (s:M {n: 5}) OPTIONAL MATCH (m:M) SEARCH m IN (VECTOR INDEX near FOR s.e WHERE m.r > s.r + 100 LIMIT 2) RETURN s.n, m.n`:   {{int64(5), nil}},
	} {
		if got := rowsOf(t, d, "CYPHER 25 "+query); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", query, got, want)
		}
	}
}
