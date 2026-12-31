package boltserver

import (
	"fmt"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// The answers are those of Neo4j 5.26.
func TestByteArrays(t *testing.T) {
	address, _ := startServer(t)
	driver := newDriver(t, address)
	defer driver.Close()
	bytes := []byte{'a', 'b', 255}
	session := driver.NewSession(neo4j.SessionConfig{})
	defer session.Close()
	run := func(query string) string {
		result, err := session.Run(query, map[string]any{"v": bytes, "none": []byte{}})
		if err != nil {
			return err.Error()
		}
		text := ""
		for result.Next() {
			text += fmt.Sprintf("%v", result.Record().Values)
		}
		if err := result.Err(); err != nil {
			return err.Error()
		}
		return text
	}
	for _, index := range []string{"", "CREATE INDEX FOR (n:B) ON (n.b)"} {
		run(index)
		for _, test := range [][2]string{
			{"CREATE (n:B {b: $v}) RETURN n.b", "[[97 98 255]]"}, // []byte{…}
			{"RETURN $v, [$v], {a: $v}, $none, size($none)", "[[97 98 255] [[97 98 255]] map[a:[97 98 255]] [] 0]"},
			{"MATCH (n:B) RETURN valueType(n.b), n.b = $v, size(n.b), n.b IS :: LIST<INTEGER NOT NULL>", "[LIST<INTEGER NOT NULL> NOT NULL true 3 true]"},
			{"RETURN $v[0], $v[-1], $v[0..1], head($v), tail($v)", "[97 -1 [97] 97 [98 -1]]"},
			{"UNWIND $v AS x RETURN x", "[97][98][-1]"},
			{"RETURN $v = [97, 98, -1], $v = [97.0, 98.0, -1.0], $v < [98], $v IN [[97, 98, -1]], 97 IN $v", "[true true true true true]"},
			{"RETURN $v + [1], 1 + $v, [x IN $v | x], reduce(a = 0, x IN $v | a + x)", "[[97 98 -1 1] [1 97 98 -1] [97 98 -1] 194]"},
			{"MATCH (n:B {b: $v}) RETURN count(n)", "[1]"},
			{"MATCH (n:B {b: [97, 98, -1]}) RETURN count(n)", "[1]"},
			{"MATCH (n:B) WHERE n.b IN [$v] RETURN count(n)", "[1]"},
			{"MATCH (n:B) SET n.c = n.b, n.d = n.b + [1] RETURN n.c, n.d", "[[97 98 255] [97 98 -1 1]]"},
			{"UNWIND [$v, [97, 98, -1], $v] AS x RETURN DISTINCT x", "[[97 98 255]]"},
			{"UNWIND [$v, [97, 98], [99]] AS x RETURN x ORDER BY x", "[[97 98]][[97 98 255]][[99]]"},
			{"MATCH (n:B) RETURN min(n.b), collect(n.b), count(DISTINCT n.b)", "[[97 98 255] [[97 98 255]] 1]"},
			{"MERGE (n:B {b: $v}) ON MATCH SET n.m = true RETURN n.m", "[true]"},
			{"MATCH (n:B) DELETE n", ""},
		} {
			if got := run(test[0]); got != test[1] {
				t.Errorf("%s:\n%s\n%s", test[0], got, test[1])
			}
		}
	}
}
