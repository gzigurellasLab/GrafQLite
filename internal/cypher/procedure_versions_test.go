package cypher

import (
	"strings"
	"testing"
)

// The results were observed on Neo4j 5.26.31 and 2026.11.
func TestProceduresOfEachCypherVersion(t *testing.T) {
	for _, call := range []string{
		`dbms.upgrade()`, `dbms.upgradeStatus()`, `db.index.vector.createNodeIndex('a', 'b', 'c', 1, 'cosine')`,
	} {
		_, err := Exec(fixture(t), mustParse(t, "CYPHER 25 EXPLAIN CALL "+call))
		if err == nil || !strings.HasSuffix(err.Error(), " not found") {
			t.Errorf("CYPHER 25 CALL %s: %v, want a procedure that is not found", call, err)
		}
		if _, err := Exec(fixture(t), mustParse(t, "EXPLAIN CALL "+call)); err != nil {
			t.Errorf("CALL %s: %v", call, err)
		}
	}
	for query, valid := range map[string]bool{
		`CALL db.schema.visualization(true) YIELD nodes RETURN nodes`:            false,
		`CYPHER 25 CALL db.schema.visualization(true) YIELD nodes RETURN nodes`:  true,
		`CYPHER 25 CALL db.schema.visualization(false) YIELD nodes RETURN nodes`: true,
		`CYPHER 25 CALL db.schema.visualization() YIELD nodes RETURN nodes`:      true,
		`CYPHER 25 CALL db.schema.visualization`:                                 true,
		`CYPHER 25 CALL db.schema.visualization(1) YIELD nodes RETURN nodes`:     false,
	} {
		assertAcceptance(t, query, valid)
	}
}
