package boltserver

import (
	"errors"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// A session with the access mode READ cannot write. The clauses of a query
// count, not what they find.
func TestReadSessionsDoNotWrite(t *testing.T) {
	driver := administrator(t)
	run := func(database, query string, transaction bool) error {
		session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
		defer session.Close()
		if !transaction {
			result, err := session.Run(query, nil)
			if err == nil {
				_, err = result.Consume()
			}
			return err
		}
		tx, err := session.BeginTransaction()
		if err != nil {
			return err
		}
		defer tx.Close()
		result, err := tx.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	for _, test := range []struct{ database, query, want string }{
		{"neo4j", "CREATE (n:A)", "AccessMode"},
		{"neo4j", "MATCH (n:Nope) SET n.x = 1", "AccessMode"},
		{"neo4j", "CYPHER 25 MERGE (n:A {a: 1})", "AccessMode"},
		{"neo4j", "PROFILE CREATE (n)", "AccessMode"},
		{"neo4j", "CREATE (n {a: $missing})", "AccessMode"},
		{"neo4j", "CREATE INDEX a IF NOT EXISTS FOR (n:A) ON (n.a)", "AccessMode"},
		{"neo4j", "DROP CONSTRAINT nope", "AccessMode"},
		{"neo4j", "CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:A => {a :: INTEGER}) }", "AccessMode"},
		{"neo4j", "CALL db.createLabel('A')", "AccessMode"},
		{"system", "CREATE USER ann SET PASSWORD 'password'", "AccessMode"},
		{"system", "DROP USER nope", "AccessMode"},
		{"system", "DENY ACCESS ON DATABASE neo4j TO reader", "AccessMode"},
		{"neo4j", "CREATE (n) RETURN x", "SyntaxError"},
		{"neo4j", "CREAT (n)", "SyntaxError"},
		{"neo4j", "MATCH (n) RETURN count(n)", ""},
		{"neo4j", "EXPLAIN CREATE (n)", ""},
		{"neo4j", "CALL db.labels()", ""},
		{"neo4j", "CALL tx.setMetaData({a: 1})", ""},
		{"neo4j", "SHOW INDEXES", ""},
		{"system", "SHOW USERS YIELD user", ""},
		{"system", "SHOW DATABASES", ""},
		{"system", "SHOW ROLES", ""},
		{"system", "SHOW PRIVILEGES AS COMMANDS", ""},
	} {
		for _, transaction := range []bool{false, true} {
			err := run(test.database, test.query, transaction)
			if test.want == "" {
				if err != nil {
					t.Errorf("%s (transaction: %v): %v", test.query, transaction, err)
				}
				continue
			}
			var failure *neo4j.Neo4jError
			if !errors.As(err, &failure) || failure.Code != "Neo.ClientError.Statement."+test.want {
				t.Errorf("%s (transaction: %v): %v, want %s", test.query, transaction, err, test.want)
				continue
			}
			message := "Writing in read access mode not allowed. Attempted write to " + test.database
			if test.want == "AccessMode" && failure.Msg != message || strings.HasSuffix(test.query, "RETURN x") && !strings.Contains(failure.Msg, "(line 1, column 19 (offset: 18))") {
				t.Errorf("%s: %s", test.query, failure.Msg)
			}
		}
	}
}
