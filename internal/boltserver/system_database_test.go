package boltserver

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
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
				"SHOW FUNCTIONS YIELD name WHERE name = 'abs'":                                                        {{"abs"}},
				"CYPHER 25 SHOW PROCEDURES YIELD name WHERE name = 'db.info'":                                         {{"db.info"}},
				"SHOW DATABASE system YIELD databaseID RETURN size(databaseID)":                                       {{int64(64)}},
				"EXPLAIN CALL db.info() YIELD name":                                                                   nil,
				"CALL db.labels() YIELD label WHERE label = 'a' RETURN label":                                         nil,
				"CALL db.info() YIELD name WHERE name = 'system' RETURN name":                                         {{"system"}},
				"SHOW TRANSACTIONS YIELD username WHERE username = 'x'":                                               nil,
				"CYPHER 25 SHOW TRANSACTIONS YIELD username AS u WHERE u = 'x' SHOW CURRENT USER YIELD user RETURN u": nil,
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

// The system database has no graph. The messages are those of Neo4j 2026.11.
func TestSubqueriesOnTheSystemDatabase(t *testing.T) {
	for kind, server := range showDatabaseServers(t) {
		if _, err := server.executeQuery(&connState{principal: "neo4j", roles: []string{"admin"}, database: "neo4j"}, "CREATE (:A)-[:R]->(:A)", nil); err != nil {
			t.Fatal(err)
		}
		session := &connState{principal: "neo4j", roles: []string{"admin"}, database: "system"}
		for query, want := range map[string]string{
			"SHOW DATABASES YIELD name RETURN COUNT { (:A) } AS c":                 "You cannot include a COUNT expression on a system database",
			"SHOW DATABASES YIELD name RETURN COLLECT { MATCH (a) RETURN a } AS c": "You cannot include a COLLECT expression on a system database",
			"SHOW DATABASES YIELD name WHERE EXISTS { (:A) } RETURN name":          "You cannot include an EXISTS expression on a system database",
			"SHOW DATABASES YIELD name RETURN [(n:A)-->() | n.v] AS l":             "You cannot include a COLLECT expression on a system database",
			"SHOW DATABASES YIELD name ORDER BY COUNT { (:A) } RETURN name":        "You cannot include a COUNT expression on a system database",
			"SHOW USERS YIELD user RETURN COUNT { (:A) } AS c":                     "You cannot include a COUNT expression on a system database",
			"SHOW TRANSACTIONS YIELD username WHERE (:A)-->() RETURN username":     "You cannot include an EXISTS expression on a system database",
			"CALL db.info() YIELD name RETURN size([(n:A)-->() | n.v]) AS l":       "You cannot include a COUNT expression on a system database",
			"SHOW DATABASES YIELD name MATCH (n) RETURN n":                         "The following clauses are not allowed on a system database: MATCH.",
			"SHOW USERS YIELD user CREATE (n) RETURN n":                            "The following clauses are not allowed on a system database: CREATE.",
		} {
			_, err := server.executeQuery(session, query, cypher.Params{})
			if err == nil || strings.TrimPrefix(err.Error(), "cypher: ") != want {
				t.Errorf("%s: %s:\n got %v\nwant %s", kind, query, err, want)
			} else if status := gqlstatus.Of(err); status == nil || status.Cause == nil || status.Cause.Code != "42N17" {
				t.Errorf("%s: %s: %v", kind, query, status)
			}
		}
	}
}

// A query that needs a graph is refused before the privileges matter.
func TestQueriesNeedingAGraphOnSystemAsOrdinaryUser(t *testing.T) {
	server, _ := roleServer(t)
	ann := serveUsers(t, server)("ann")
	for query, want := range map[string]string{
		"SHOW CURRENT USER YIELD user RETURN COUNT { (:A) } AS c": "You cannot include a COUNT expression on a system database (line 1, column 37",
		"SHOW CURRENT USER YIELD user MATCH (n) RETURN n":         "The following clauses are not allowed on a system database: MATCH.",
		"CALL dbms.components() YIELD name MATCH (n) RETURN n":    "The following unsupported clauses were used: MATCH.",
	} {
		if err := runForErrorOrNil(t, ann, "system", query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %s", query, err, want)
		}
	}
}
