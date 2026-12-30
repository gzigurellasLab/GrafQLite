package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results were observed on Neo4j 5.26.31 and, for Cypher 25, on 2026.11.
func TestQueriesNeedAValidEnd(t *testing.T) {
	for query, valid := range map[string]bool{
		`MATCH (n) WITH n`:                                            false,
		`MATCH (n) WHERE n.x = 1`:                                     false,
		`OPTIONAL MATCH (n)`:                                          false,
		`MATCH (n) USING SCAN n:N`:                                    false,
		`UNWIND [1] AS x`:                                             false,
		`MATCH (n) ORDER BY n.x`:                                      false,
		`MATCH (n) LIMIT 1`:                                           false,
		`LOAD CSV FROM 'file:///x.csv' AS line`:                       false,
		`EXPLAIN MATCH (n)`:                                           false,
		`MATCH (n) FINISH`:                                            true,
		`MATCH (n) SET n.x = 1`:                                       true,
		`MATCH (n) CALL (n) { SET n.x = 1 }`:                          true,
		`MATCH (n) CALL (n) { RETURN 1 AS x }`:                        false,
		`MATCH (n) CALL (n) { MATCH (n) }`:                            false,
		`CALL { UNWIND [1] AS x } RETURN 1`:                           false,
		`CALL { RETURN 1 AS x UNION MATCH (n) WITH 1 AS x } RETURN 1`: false,
		`CALL db.labels() YIELD label`:                                true,
		`CALL db.labels()`:                                            true,
		`MATCH (n) CALL db.labels()`:                                  false,
		`MATCH (n) CALL db.labels() YIELD label`:                      false,
		`MATCH (n) CALL db.awaitIndexes()`:                            true,
		`CALL { CALL db.labels() YIELD label } RETURN 1`:              true,
		`MATCH (n) UNION MATCH (n)`:                                   false,
		`RETURN 1 AS a CREATE (:N)`:                                   false,
		`RETURN 1 AS a UNWIND [1] AS x`:                               false,
		`RETURN 1 AS a WITH a`:                                        false,
		`RETURN EXISTS { MATCH (n) } AS a`:                            true,
		`RETURN COUNT { MATCH (n) WITH n } AS a`:                      true,
		`RETURN EXISTS { MATCH (n) RETURN n MATCH (m) } AS a`:         false,
		`CYPHER 25 UNWIND [1] AS x LET y = 1`:                         false,
		`CYPHER 25 UNWIND [1] AS x FILTER x = 1`:                      false,
		`CYPHER 25 RETURN 1 AS a NEXT RETURN a`:                       true,
		`CYPHER 25 RETURN 1 AS a NEXT MATCH (n)`:                      false,
		`CYPHER 25 CREATE (:N) NEXT RETURN 1 AS a`:                    true,
		`CYPHER 25 WHEN true THEN MATCH (n) ELSE MATCH (n)`:           false,
		`CYPHER 25 WHEN true THEN CREATE (:N)`:                        true,
	} {
		assertAcceptance(t, query, valid)
	}
}

func TestReadingAfterWritingNeedsWithInCypher5(t *testing.T) {
	for query, valid := range map[string]bool{
		`CREATE (:N) MATCH (n) RETURN 1`:                        false,
		`CREATE (:N) OPTIONAL MATCH (n) RETURN 1`:               false,
		`CREATE (:N) UNWIND [1] AS x RETURN 1`:                  false,
		`CREATE (:N) CALL { RETURN 1 AS x } RETURN 1`:           false,
		`CREATE (:N) CALL db.labels() YIELD label RETURN 1`:     false,
		`MERGE (:N) MATCH (n) RETURN 1`:                         false,
		`MATCH (n) SET n.x = 1 MATCH (m) RETURN 1`:              false,
		`MATCH (n) DELETE n MATCH (m) RETURN 1`:                 false,
		`MATCH (n) REMOVE n.x MATCH (m) RETURN 1`:               false,
		`FOREACH (x IN [1] | CREATE (:N)) MATCH (n) RETURN 1`:   false,
		`CALL { CREATE (:N) MATCH (n) RETURN 1 AS x } RETURN x`: false,
		`CREATE (:N) WITH 1 AS x MATCH (n) RETURN 1`:            true,
		`CREATE (:N) LIMIT 1 RETURN 1`:                          true,
		`CREATE (:N) CREATE (:M)`:                               true,
		`CALL { CREATE (:N) } MATCH (n) RETURN 1`:               true,
	} {
		assertAcceptance(t, query, valid)
		assertAcceptance(t, "CYPHER 25 "+query, true)
		_, err := ExecParams(graph.New(), mustParse(t, query), Params{CypherVersionParam: "25"})
		if err != nil {
			t.Errorf("%s in a database with Cypher 25: %v", query, err)
		}
	}
}

func assertAcceptance(t *testing.T, query string, valid bool) {
	t.Helper()
	g := graph.New()
	parsed, err := Parse(query)
	if err == nil {
		_, err = Exec(g, parsed)
	}
	var syntax *SyntaxError
	if valid && err != nil || !valid && !errors.As(err, &syntax) {
		t.Errorf("valid = %v, %s: %v", valid, query, err)
	}
}
