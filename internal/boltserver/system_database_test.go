package boltserver

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The results have the shape of Neo4j 5.26.31.
func TestProceduresRunOnTheSystemDatabase(t *testing.T) {
	for kind, server := range showDatabaseServers(t) {
		for _, session := range []*connState{
			{principal: "neo4j", roles: []string{"admin"}, database: "system"},
			{principal: "nobody", database: "system"},
		} {
			for query, want := range map[string][][]any{
				"CALL db.info() YIELD name":                                      {{"system"}},
				"CALL db.info() YIELD name RETURN name AS n, 1 + 1 AS b LIMIT 1": {{"system", int64(2)}},
				"CALL db.ping()":   {{true}},
				"CALL db.labels()": nil,
				"SHOW FUNCTIONS YIELD name WHERE name = 'abs'":                  {{"abs"}},
				"CYPHER 25 SHOW PROCEDURES YIELD name WHERE name = 'db.info'":   {{"db.info"}},
				"SHOW DATABASE system YIELD databaseID RETURN size(databaseID)": {{int64(64)}},
				"EXPLAIN CALL db.info() YIELD name":                             nil,
			} {
				result, err := server.executeQuery(session, query, nil)
				if err != nil {
					t.Errorf("%s: %s: %s: %v", kind, session.principal, query, err)
				} else if len(result.Rows) != len(want) || len(want) > 0 && !reflect.DeepEqual(result.Rows, want) {
					t.Errorf("%s: %s: %s\n got %#v\nwant %#v", kind, session.principal, query, result.Rows, want)
				}
			}
			for query, code := range map[string]string{
				"RETURN 1":                          "Neo.ClientError.Statement.SemanticError",
				"MATCH (n) RETURN n":                "Neo.ClientError.Statement.SemanticError",
				"SHOW INDEXES":                      "Neo.ClientError.Statement.SemanticError",
				"CREATE INDEX i FOR (n:A) ON (n.a)": "Neo.ClientError.Statement.SemanticError",
				"CALL db.createLabel('A')":          "Neo.ClientError.Statement.SemanticError",
				"UNWIND [1] AS x CALL db.info() YIELD name RETURN x, name": "Neo.ClientError.Statement.SemanticError",
				"CALL db.ping() UNION CALL db.ping()":                      "Neo.ClientError.Statement.SemanticError",
				"nonsense":                                                 "Neo.ClientError.Statement.SyntaxError",
				"CALL nope()":                                              "Neo.ClientError.Procedure.ProcedureNotFound",
			} {
				_, err := server.executeQuery(session, query, cypher.Params{})
				if got := boltErrorCode(err); err == nil || got != code {
					t.Errorf("%s: %s: %v (%s), want %s", kind, query, err, got, code)
				}
			}
		}
	}
}
