package db

import (
	"fmt"
	"testing"
)

func TestQueryGroupsWithUse(t *testing.T) {
	manager := openManager(t, t.TempDir())
	if err := manager.Create("other"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.QueryParams("neo4j", "CYPHER 25 USE other { CREATE (:Other {id: 7}) }", nil); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"USE neo4j { RETURN 1 AS a } UNION { USE neo4j RETURN 2 AS a }":                "[[1] [2]]",
		"USE neo4j { RETURN 1 AS a UNION RETURN 3 AS a } NEXT RETURN a":                "[[1] [3]]",
		"CALL () { USE neo4j { RETURN 1 AS a } } RETURN a":                             "[[1]]",
		"USE other { MATCH (n:Other) RETURN n.id AS id } NEXT { RETURN id + 1 AS id }": "[[8]]",
	} {
		for _, prefix := range []string{"CYPHER 25 ", "CYPHER 25 PROFILE ", "CYPHER 25 EXPLAIN "} {
			result, err := manager.QueryParams("neo4j", prefix+query, nil)
			if err != nil {
				t.Errorf("%s%s: %v", prefix, query, err)
			} else if got := fmt.Sprint(result.Rows); prefix != "CYPHER 25 EXPLAIN " && got != want {
				t.Errorf("%s%s: %s, want %s", prefix, query, got, want)
			}
		}
	}
}
