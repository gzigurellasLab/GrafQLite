package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results were observed on Neo4j 5.26.31.
func TestTypeOfVariableIsKnownBeforeTheQueryRuns(t *testing.T) {
	for query, valid := range map[string]bool{
		`UNWIND 1 AS x RETURN x - 1 AS a`:                                            true,
		`UNWIND 'a' AS x RETURN x - 1 AS a`:                                          false,
		`UNWIND n.x AS x RETURN labels(x) AS a`:                                      false,
		`UNWIND null AS x RETURN labels(x) AS a`:                                     true,
		`FOREACH (x IN keys(n) | SET n.a = x + 1)`:                                   true,
		`FOREACH (x IN keys(n) | SET n.a = x - 1)`:                                   false,
		`FOREACH (x IN nodes(p) | SET x.a = 1)`:                                      true,
		`CALL (n) { RETURN 1 AS v } RETURN labels(v) AS a`:                           false,
		`CALL (n) { RETURN n AS v } RETURN labels(v) AS a`:                           true,
		`CALL (n) { RETURN 1 AS v UNION ALL RETURN 'a' AS v } RETURN labels(v) AS a`: false,
		`CALL (n) { RETURN 1 AS v UNION ALL RETURN n AS v } RETURN labels(v) AS a`:   true,
		`OPTIONAL CALL (n) { RETURN 1 AS v } RETURN labels(v) AS a`:                  false,
		`CALL (n) { RETURN n AS v } MATCH (v)-->(o) RETURN o`:                        true,
		`CALL (n) { RETURN collect(n) AS v } MATCH (v)-->(o) RETURN o`:               false,
		`CALL (n) { MATCH (n)-[s]->() RETURN s AS v } MATCH ()-[v]->(o) RETURN o`:    true,
		`CALL db.labels() YIELD label RETURN toUpper(label) AS a`:                    true,
		`CALL db.labels() YIELD label AS l RETURN l - 1 AS a`:                        false,
		`MATCH (n)-[t*1..2]->(m) RETURN t.a AS a`:                                    false,
		`MATCH (n)-[t*1..2]->(m) RETURN type(t) AS a`:                                false,
		`MATCH (n)-[t*1..2]->(m) RETURN t[0].a AS a`:                                 true,
		`MATCH (n)-[t*1..2]->(m) RETURN [x IN t | type(x)] AS a`:                     true,
		`MATCH (n)-[t:R WHERE t.a = 1]->{1,2}(m) RETURN size(t) AS a`:                true,
		`MATCH (n)-[t*1..2]->(m) WHERE t.a = 1 RETURN 1 AS a`:                        false,
		`MATCH ((u)-[t]->(m) WHERE t.a = 1 AND u.b = 2)+ RETURN size(u) AS a`:        true,
		`MATCH ((u)-[t]->(m))+ RETURN u.b AS a`:                                      false,
		`MATCH ((u)-[t]->(m))+ RETURN t - 1 AS a`:                                    false,
		`MATCH ((u)-[t]->(m))+ RETURN [x IN u | labels(x)] AS a`:                     true,
		`MATCH ((u)-[t]->(m))+ RETURN [x IN u | x - 1] AS a`:                         false,
		`UNWIND nodes(p) AS x MATCH (x)-->(y) RETURN y AS a`:                         true,
		`UNWIND [1] AS x MATCH (x)-->(y) RETURN y AS a`:                              false,
		`UNWIND relationships(p) AS x MATCH (x)-->(y) RETURN y AS a`:                 false,
		`UNWIND [1] AS x CREATE (x)-[:R]->()`:                                        false,
		`UNWIND [1] AS x MERGE (x)-[:R]->()`:                                         false,
		`WITH n.x AS x MATCH (x) RETURN x AS a`:                                      false,
		`WITH coalesce(n, 1) AS x MATCH (x) RETURN x AS a`:                           true,
		`WITH r AS x MATCH ()-[x*]->() RETURN x AS a`:                                false,
		`WITH [r] AS x MATCH ()-[x*]->() RETURN x AS a`:                              true,
		`WITH [1] AS x MATCH ()-[x*]->() RETURN x AS a`:                              false,
		`DELETE [n]`:                       true, // an extension of GrafQLite
		`DELETE [1]`:                       false,
		`DELETE head([n])`:                 true,
		`DELETE null`:                      true,
		`DELETE coalesce(n, null)`:         true,
		`WITH collect(n) AS x DELETE x`:    true,
		`WITH collect(n) AS x DELETE x[0]`: true,
		`WITH {a: n} AS x DELETE x`:        false,
		`WITH {a: n} AS x DELETE x.a`:      true,
		`WITH 1 AS x DELETE x`:             false,
		`WITH n.x AS x DELETE x`:           false,
		`MATCH ()-[t*]->() DELETE t`:       true,
		`WITH p AS x DELETE x`:             true,
	} {
		query = "MATCH p = (n:Nope)-[r:NOPE]->() " + query
		_, err := Exec(graph.New(), mustParse(t, query))
		var syntax *SyntaxError
		if valid && err != nil || !valid && !errors.As(err, &syntax) {
			t.Errorf("valid = %v, %s: %v", valid, query, err)
		}
	}
}
