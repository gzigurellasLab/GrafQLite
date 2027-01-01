package cypher

import (
	"fmt"
	"strings"
	"testing"
)

func TestRedundantOptional(t *testing.T) {
	procedure := func(name string) string {
		return "redundant optional procedure. The use of `OPTIONAL` is redundant as `CALL " + name + "()` is a void procedure."
	}
	const subquery = "redundant optional subquery. The use of `OPTIONAL` is redundant as `CALL` is a unit subquery."
	for query, want := range map[string]string{
		"OPTIONAL CALL db.createLabel('A')":                                     "0 03N61 info: " + procedure("db.createLabel"),
		"MATCH (n) OPTIONAL CALL db.awaitIndexes() RETURN n":                    "10 03N61 info: " + procedure("db.awaitIndexes"),
		"CYPHER 5 OPTIONAL CALL db.awaitIndexes":                                "9 03N61 info: " + procedure("db.awaitIndexes"),
		"MATCH (n) OPTIONAL CALL (n) { CREATE (:A) } RETURN n":                  "10 03N62 info: " + subquery,
		"MATCH (n) OPTIONAL CALL { CREATE (:A) } RETURN n":                      "10 03N62 info: " + subquery,
		"OPTIONAL CALL () { MATCH (n) CALL (n) { RETURN 1 AS x } SET n.x = x }": "0 03N62 info: " + subquery,
		"OPTIONAL CALL () { CREATE (:A) UNION CREATE (:B) }":                    "0 03N62 info: " + subquery,
		"CALL db.createLabel('A')":                                              "",
		"OPTIONAL CALL db.labels()":                                             "",
		"CALL () { CREATE (:A) }":                                               "",
		"OPTIONAL CALL () { RETURN 1 AS x } RETURN x":                           "",
		"OPTIONAL CALL () { RETURN 1 AS x UNION RETURN 2 AS x } RETURN x":       "",
		"OPTIONAL CALL () { WHEN true THEN RETURN 1 AS x } RETURN x":            "",
	} {
		if strings.Contains(query, "WHEN") {
			query = "CYPHER 25 " + query
		}
		var got string
		for _, warning := range DeprecationWarnings(mustParse(t, query), "25") {
			status := warning.(map[string]any)
			if code := status["gql_status"].(string); strings.HasPrefix(code, "03") {
				record := status["diagnostic_record"].(map[string]any)
				got += fmt.Sprint(record["_position"].(map[string]any)["offset"], " ", code, " ", status["status_description"])
			}
		}
		if got != want {
			t.Errorf("%s:\n got %q\nwant %q", query, got, want)
		}
	}
}
