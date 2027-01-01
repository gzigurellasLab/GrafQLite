package db

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestUseAfterNext(t *testing.T) {
	manager := openManager(t, t.TempDir())
	if err := manager.Create("other"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("neo4j", "CREATE (:N {n: 1})", nil); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string][][]any{
		// The parts of a UNION can use several databases, each its own.
		"MATCH (n:N) RETURN count(n) AS c UNION ALL USE other OPTIONAL MATCH (n:N) RETURN count(n) AS c": {{int64(1)}, {int64(0)}},
		"RETURN 1 AS x NEXT USE neo4j MATCH (n:N) RETURN x + n.n AS r":                                   {{int64(2)}},
		"RETURN 1 AS x NEXT USE neo4j { RETURN x + 1 AS r UNION RETURN 3 AS r }":                         {{int64(2)}, {int64(3)}},
		"RETURN 1 AS x NEXT USE neo4j RETURN x + 1 AS y NEXT USE neo4j RETURN y + 1 AS r":                {{int64(3)}},
		"UNWIND [1, 2] AS x RETURN x NEXT USE neo4j RETURN count(x) AS r":                                {{int64(2)}},
		"UNWIND [1, 2] AS x RETURN x NEXT USE neo4j RETURN x + 1 AS r UNION USE neo4j RETURN x + 5 AS r": {{int64(2)}, {int64(3)}, {int64(6)}, {int64(7)}},
		"USE other RETURN 1 AS x NEXT USE other OPTIONAL MATCH (n:N) RETURN count(n) AS r":               {{int64(0)}},
		"RETURN 1 AS x UNION USE neo4j MATCH (n:N) RETURN n.n + 1 AS x":                                  {{int64(1)}, {int64(2)}},
	} {
		got, err := manager.QueryParams("neo4j", "CYPHER 25 "+query, nil)
		if err != nil || !reflect.DeepEqual(got.Rows, want) {
			t.Errorf("%s = %v, %v, want %v", query, got, err, want)
		}
	}
	for query, want := range map[string]string{
		"CREATE (:N) NEXT USE nope RETURN 1 AS r":              "Database nope not found",
		"UNWIND [] AS x RETURN x NEXT USE other RETURN 1 AS r": "Database other not found",
		"MATCH (n) USE neo4j RETURN 1 AS r":                    "USE clause must be either the first clause in a (sub-)query",
	} {
		if _, err := manager.QueryParams("neo4j", "CYPHER 25 "+query, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", query, err, want)
		}
	}
	if got, err := manager.QueryParams("neo4j", "MATCH (n:N) RETURN count(n)", nil); err != nil || got.Rows[0][0] != int64(1) {
		t.Errorf("a query with a wrong USE changed the graph: %v, %v", got, err)
	}
	query := "CYPHER 25 MATCH (n) USE neo4j RETURN 1 AS r"
	_, err := manager.QueryParams("neo4j", query, nil)
	if _, position := cypher.ErrorPlace(err, query); position == nil || position["offset"] != int64(strings.Index(query, "USE")) {
		t.Errorf("the error is at %v", position)
	}
}
