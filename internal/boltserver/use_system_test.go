package boltserver

import (
	"fmt"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// USE system runs a query on the system database, also inside a transaction on
// another one.
func TestUseSystem(t *testing.T) {
	driver := administrator(t)
	const notRequired = "The `USE` clause is not required for "
	tests := []struct{ query, want string }{
		{"USE system CALL db.info() YIELD name", "[[system]]"},
		{"USE system SHOW FUNCTIONS YIELD name WHERE name = 'abs'", "[[abs]]"},
		{"USE system RETURN 1", "Not a recognised system command or procedure. This Cypher command can only be executed in a user database: USE system RETURN 1"},
		{"USE system SHOW DATABASES YIELD name", notRequired + "Administration Commands. Retry your query omitting the `USE` clause and it will be routed automatically."},
		{"CYPHER 25 USE system SHOW DATABASES YIELD name", "[[neo4j] [system]]"},
		{"CYPHER 25 USE system SHOW DATABASES YIELD name AS n ORDER BY n DESC RETURN n", "[[system] [neo4j]]"},
		{"CYPHER 25 USE system SHOW CURRENT USER YIELD user", "[[neo4j]]"},
		{"CYPHER 25 USE system CALL db.info() YIELD name SHOW CURRENT USER YIELD user RETURN name, user", "[[system neo4j]]"},
		{"CYPHER 25 USE neo4j SHOW DATABASES YIELD name", notRequired + "administration commands. Retry your query without the `USE` clause, and it will be routed automatically."},
		{"CYPHER 25 USE system SHOW USERS", notRequired + "administration commands. Retry your query without the `USE` clause, and it will be routed automatically."},
	}
	for _, explicit := range []bool{false, true} {
		for _, test := range tests {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
			run := func(query string) (neo4j.Result, error) { return session.Run(query, nil) }
			if explicit {
				transaction, err := session.BeginTransaction()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := transaction.Run("CREATE (:Before)", nil); err != nil {
					t.Fatal(err)
				}
				run = func(query string) (neo4j.Result, error) { return transaction.Run(query, nil) }
			}
			if got := textOfRun(run, test.query); got != test.want {
				t.Errorf("%s (explicit transaction: %t):\n got %s\nwant %s", test.query, explicit, got, test.want)
			}
			if got := textOfRun(run, "CALL db.info() YIELD name"); test.want[0] == '[' && got != "[[neo4j]]" {
				t.Errorf("after %s the database is %s", test.query, got)
			}
			_ = session.Close()
		}
	}
}

func textOfRun(run func(string) (neo4j.Result, error), query string) string {
	result, err := run(query)
	var records []*neo4j.Record
	if err == nil {
		records, err = result.Collect()
	}
	if failure, ok := err.(*neo4j.Neo4jError); ok {
		return failure.Msg
	} else if err != nil {
		return err.Error()
	}
	rows := [][]any{}
	for _, record := range records {
		rows = append(rows, record.Values)
	}
	return fmt.Sprint(rows)
}

func TestErrorsOfUnknownGraphs(t *testing.T) {
	driver := administrator(t)
	const several = "Multiple graphs in the same query not allowed here. This feature is only available on composite databases.\nAttempted to access graph "
	const notFound, syntax, semantic = "Neo.ClientError.Database.DatabaseNotFound", "Neo.ClientError.Statement.SyntaxError", "Neo.ClientError.Statement.SemanticError"
	for _, test := range []struct{ database, query, code, message string }{
		{"neo4j", "USE nope RETURN 1", notFound, "Graph not found: nope"},
		{"neo4j", "USE `a b` RETURN 1", notFound, "Graph not found: a b"},
		{"neo4j", "USE nope SHOW INDEXES", notFound, "Graph not found: nope"},
		{"nope", "RETURN 1", notFound, "Graph not found: nope"},
		{"neo4j", "CALL () { USE nope RETURN 1 AS x } RETURN x", notFound, "Database nope not found"},
		{"neo4j", "CALL () { USE system RETURN 1 AS x } RETURN x", semantic, several + "system"},
		{"neo4j", "USE neo4j RETURN 1 AS x UNION USE nope RETURN 1 AS x", syntax, several + "nope"},
	} {
		_, err := collectRows(driver, test.database, test.query)
		failure, ok := err.(*neo4j.Neo4jError)
		if !ok || failure.Code != test.code || failure.Msg != test.message {
			t.Errorf("%s on %s: %v, want %s: %s", test.query, test.database, err, test.code, test.message)
		}
	}
}
