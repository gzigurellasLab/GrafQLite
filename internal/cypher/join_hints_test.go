package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The keys of the hints that Neo4j cannot fulfil either.
func TestJoinHintsThatNoPlanFulfils(t *testing.T) {
	g := graph.New()
	for query, want := range map[string]string{
		"MATCH (a:A) WITH a, 1 AS h OPTIONAL MATCH (a)-[r]->(b:B) USING JOIN ON a OPTIONAL MATCH (a)--(c)": "a",
		"MATCH (a:A) WITH a, 1 AS h OPTIONAL MATCH (a)-[r]->(b:B) USING JOIN ON a":                         "a",
		"MATCH (a:A) WITH a, 1 AS h OPTIONAL MATCH (a)-[r]->(b:B) USING JOIN ON b":                         "b",
		"MATCH (a:A) WITH a OPTIONAL MATCH (a)-[r]->(b:B) USING JOIN ON a":                                 "",
		"MATCH (a:A) OPTIONAL MATCH (a)-[r]->(b:B) USING JOIN ON a":                                        "",
		"MATCH (a:A) OPTIONAL MATCH (a)-[r]->(b:B) USING JOIN ON b":                                        "",
		"MATCH (a:A) OPTIONAL MATCH (a)-->(b)-->(c) USING JOIN ON b":                                       "",
		"MATCH (a:A) OPTIONAL MATCH (a)-->(b)-->(c) USING JOIN ON c":                                       "c",
		"MATCH (a:A) WITH a, 1 AS h OPTIONAL MATCH (a)-->(b)-->(c) USING JOIN ON b":                        "",
		"MATCH (a:A) OPTIONAL MATCH (a)-->(z) OPTIONAL MATCH (z)-->(b) USING JOIN ON z":                    "",
		"MATCH (a:A) OPTIONAL MATCH (a)-->(z) MATCH (a)-->(b) USING JOIN ON a":                             "a",
		"MATCH (a:A)-->(c), (b:B)-->(d) OPTIONAL MATCH (a)-->(x)-->(b) USING JOIN ON a, b":                 "",
		"MATCH (a:A) WITH a, 1 AS h MATCH (a)-->(b) USING JOIN ON a":                                       "a",
		"MATCH (a:A) WITH a, 1 AS h MATCH (a)-->(b) USING JOIN ON b":                                       "b",
		"MATCH (a:A) WITH a, 1 AS h MATCH (x)-->(b) USING JOIN ON b":                                       "",
		"MATCH (a:A) WITH a, 1 AS h MATCH (a)-->(b)-->(d) USING JOIN ON b":                                 "",
		"MATCH (a:A) WITH a, 1 AS h MATCH (a)-->(b)-->(d) USING JOIN ON d":                                 "d",
		"MATCH (a:A) WITH a, 1 AS h MATCH (a)-->(b), (a)-->(c) USING JOIN ON a":                            "a",
		"MATCH (a:A) WITH a, 1 AS h MATCH (a)-->(b), (a)-->(c), (b)-->(c) USING JOIN ON b":                 "",
		"MATCH (a:A) WITH a, 1 AS h MATCH (a)-->(b) MATCH (b)-->(d) USING JOIN ON b":                       "",
		"MATCH (a:A) WITH a WHERE a.x = 1 MATCH (a)-->(d) USING JOIN ON d":                                 "",
		"MATCH (a:A) WITH DISTINCT a MATCH (a)-->(d) USING JOIN ON d":                                      "d",
		"MATCH (a:A) WITH a LIMIT 5 MATCH (a)-->(d) USING JOIN ON d":                                       "d",
		"MATCH (a:A) WITH a AS b MATCH (b)-->(d) USING JOIN ON b":                                          "b",
		"MATCH (a:A)-->(x) WITH a MATCH (a)-->(b) USING JOIN ON a":                                         "",
		"MATCH (a:A)-->(x) WITH a MATCH (a)-->(b) USING JOIN ON b":                                         "b",
		"MATCH (a:A) UNWIND [1, 2] AS x MATCH (a)-->(d) USING JOIN ON d":                                   "d",
		"UNWIND [1, 2] AS x MATCH (a)-->(d) USING JOIN ON d":                                               "",
		"WITH 1 AS h MATCH (a:A) OPTIONAL MATCH (a)-->(b) USING JOIN ON a":                                 "",
		"WITH 1 AS h MATCH (a:A) OPTIONAL MATCH (a)-->(b) USING JOIN ON b":                                 "",
		"MATCH p = (a:A)-->(b)-->(c) USING JOIN ON b":                                                      "",
		"MATCH (a:A)-->()-->(c) USING JOIN ON c":                                                           "c",
		"CYPHER 25 MATCH (a:A) LET y = 1 MATCH (a)-->(b) USING JOIN ON b":                                  "b",
		"CYPHER 25 MATCH (a:A) FILTER true MATCH (a)-->(b) USING JOIN ON b":                                "",
		"MATCH (a:A)-[r]->(b:B) USING JOIN ON a":                                                           "",
		"MATCH (a:A)-[r]->(b:B) USING JOIN ON b":                                                           "",
		"MATCH (a:A)-->(a) USING JOIN ON a":                                                                "a",
		"MATCH (a:A)-->(b)-->(c) USING JOIN ON a":                                                          "a",
		"MATCH (a:A)-->(b)-->(c) USING JOIN ON a USING JOIN ON c":                                          "a|c",
		"MATCH (a:A) MATCH (a)-->(b) USING JOIN ON a":                                                      "",
		"MATCH (a:A) MATCH (b:B) MATCH (a)-->(b) USING JOIN ON a, b":                                       "a, b",
		"MATCH (a:A)-->(b) USING JOIN ON b MATCH (b)-->(c)-->(d)":                                          "",
		"MATCH (a:A)-->(b), (c)-->(d) USING JOIN ON a":                                                     "",
		"MATCH (a:A)-->(b), (b)-->(d) USING JOIN ON a":                                                     "a",
		"MATCH (a:A)-->(b)-->(c)-->(d) USING JOIN ON b USING JOIN ON c":                                    "",
		"MATCH (a:A)-->(b)-->(c)-->(d) USING JOIN ON b, c":                                                 "b, c",
		"MATCH (a:A)-->(b)-->(a) USING JOIN ON a, b":                                                       "",
		"MATCH (a:A)-->(b)-->(c)-->(a) USING JOIN ON a":                                                    "",
		"MATCH (a:A)-->(b), (a)-->(b) USING JOIN ON a":                                                     "",
		"MATCH (a:A) CALL (a) { MATCH (a)-->(b) USING JOIN ON a RETURN b }":                                "a",
		"MATCH (a:A) CALL { WITH a MATCH (a)-->(b) USING JOIN ON a RETURN b }":                             "a",
		"MATCH (a:A) CALL (a) { MATCH (a)-->(b)-->(c) USING JOIN ON b RETURN b }":                          "",
		"MATCH (a:A) CALL { MATCH (b)-->(c) USING JOIN ON b RETURN b }":                                    "",
		"RETURN 1 AS n UNION MATCH (a)-->(b)-->(c) USING JOIN ON c RETURN 2 AS n //":                       "c",
	} {
		result, err := Exec(g, mustParse(t, "EXPLAIN "+query+" RETURN *"))
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		var keys []string
		for _, status := range result.Statuses {
			status := status.(map[string]any)
			if status["gql_status"] == "01N30" {
				_, key, _ := strings.Cut(status["description"].(string), "is: ")
				if key == "" {
					_, key, _ = strings.Cut(status["description"].(string), "are: ")
				}
				keys = append(keys, strings.TrimSuffix(key, ")"))
			}
		}
		if got := strings.Join(keys, "|"); got != want {
			t.Errorf("%s: %q, not %q", query, got, want)
		}
	}
}

func TestJoinHintThatNoPlanFulfils(t *testing.T) {
	g := graph.New()
	const query = "MATCH (a)-->(b)-->(c)-->(d) USING JOIN ON b, c RETURN a"
	status := run(t, g, query).Statuses[0].(map[string]any)
	if got, want := status["status_description"], "warn: join hint unfulfillable. Unable to create a plan with 'JOIN ON `b`, `c`'. Try to change the join key(s) or restructure your query."; got != want {
		t.Errorf("%s\nnot\n%s", got, want)
	}
	if got := status["neo4j_code"]; got != "Neo.ClientNotification.Statement.JoinHintUnfulfillableWarning" {
		t.Error(got)
	}
	startWith(t, "dbms.cypher.hints_error=true")
	err := runErr(t, g, query)
	if got := gqlstatus.Of(err); got == nil || got.Code != "42N76" || !strings.Contains(err.Error(), "USING JOIN ON b, c") {
		t.Error(err)
	}
}
