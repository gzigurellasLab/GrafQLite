package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Neo4j 5.26.31 rejects each of these queries. Some of them wrote data.
func TestMisplacedClausesAreRejected(t *testing.T) {
	for _, query := range []string{
		`CREATE (a:N) WHERE a.x = 1 RETURN a`,
		`MATCH (n) SET n.x = 1 WHERE n.y = 2`,
		`MATCH (n) DELETE n WHERE n.x = 1`,
		`MATCH (n) REMOVE n.x WHERE n.y = 1`,
		`MERGE (n:N) WHERE n.x = 1 RETURN n`,
		`UNWIND [1, 2] AS x WHERE x > 1 RETURN x`,
		`MATCH (n) RETURN n WHERE n.x = 1`,
		`CALL { RETURN 1 AS x } WHERE x = 1 RETURN x`,
		`FOREACH (x IN [1] | CREATE (:N)) WHERE 1 = 1`,
		`WHERE 1 = 1 RETURN 1`,
		`CALL db.labels() YIELD label WHERE label = 'a'`,
		`RETURN all(x IN [1])`,
		`RETURN any(x IN [1])`,
		`RETURN none(x IN [1])`,
		`RETURN single(x IN [1])`,
		`FOREACH (x IN [1] | RETURN x)`,
		`FOREACH (x IN [1] | MATCH (n) DELETE n)`,
		`FOREACH (x IN [1] | WITH x CREATE (:N))`,
		`FOREACH (x IN [1] | UNWIND [1] AS y CREATE (:N))`,
		`FOREACH (x IN [1] | CALL db.labels())`,
		`FOREACH (x IN [1] | )`,
	} {
		g := graph.New()
		parsed, err := Parse(query)
		if err == nil {
			_, err = Exec(g, parsed)
		}
		var syntax *SyntaxError
		if !errors.As(err, &syntax) {
			t.Errorf("%s: %v, want a syntax error", query, err)
		}
		if g.NodeCount() != 0 {
			t.Errorf("%s wrote data", query)
		}
	}
	for _, query := range []string{
		`CALL db.labels() YIELD label WHERE label = 'a' RETURN label`,
		`MATCH (n) WITH n LIMIT 1 WHERE n.x = 1 RETURN n`,
		`FOREACH (x IN [1] | FOREACH (y IN [1] | MERGE (:N)) SET x.a = 1 REMOVE x.a)`,
	} {
		if _, err := Parse(query); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}
