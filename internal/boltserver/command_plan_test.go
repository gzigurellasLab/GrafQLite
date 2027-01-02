package boltserver

import (
	"slices"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestPlansOfAdministrationCommands(t *testing.T) {
	driver := administrator(t)
	userColumns := []string{"user", "roles", "passwordChangeRequired", "suspended", "home"}
	for _, test := range []struct {
		query   string
		columns []string
		profile bool
	}{
		{query: "EXPLAIN CREATE USER ada SET PASSWORD 'password1'"},
		{query: "CYPHER 25 EXPLAIN CREATE USER neo4j SET PASSWORD 'password1'"}, // exists
		{query: "EXPLAIN CREATE USER ada SET PASSWORD $missing"},
		{query: "EXPLAIN ALTER USER neo4j SET PASSWORD 'password1'"},
		{query: "EXPLAIN RENAME USER neo4j TO ada"},
		{query: "EXPLAIN DROP USER ada"},
		{query: "EXPLAIN DROP DATABASE neo4j"},
		{query: "EXPLAIN ALTER CURRENT USER SET PASSWORD FROM 'x' TO 'password1'"},
		{query: "EXPLAIN SHOW USERS", columns: userColumns},
		{query: "EXPLAIN SHOW USER YIELD user", columns: []string{"user"}},
		{query: "EXPLAIN SHOW CURRENT USER", columns: userColumns},
		{query: "PROFILE SHOW USERS", columns: userColumns, profile: true},
	} {
		for _, database := range []string{"neo4j", "system"} {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
			result, err := session.Run(test.query, nil)
			if err != nil {
				t.Fatalf("%s: %v", test.query, err)
			}
			columns, _ := result.Keys()
			records, err := result.Collect()
			if err != nil {
				t.Fatalf("%s: %v", test.query, err)
			}
			summary, _ := result.Consume()
			var operator string
			if test.profile && summary.Profile() != nil {
				operator = summary.Profile().Operator()
			} else if !test.profile && summary.Plan() != nil {
				operator = summary.Plan().Operator()
			}
			if operator != "AdministrationCommand@system" || !slices.Equal(columns, test.columns) || (len(records) != 0) != test.profile ||
				summary.StatementType() != neo4j.StatementTypeSchemaWrite {
				t.Errorf("%s on %s: got operator %q, columns %v, %d rows, type %v", test.query, database, operator, columns, len(records), summary.StatementType())
			}
			session.Close()
		}
	}
	if users := runQuery(t, driver, "SHOW USERS YIELD user", nil); len(users) != 1 || users[0].Values[0] != "neo4j" {
		t.Errorf("EXPLAIN changed the users: %v", users)
	}
	if err := runForError(t, driver, "neo4j", "EXPLAIN CREATE USER ada"); err.Code != "Neo.ClientError.Statement.SyntaxError" {
		t.Errorf("EXPLAIN of a wrong command: got %v", err)
	}
}

// The plan of a SHOW command is that of the query that has it as a clause.
func TestPlansOfShowCommands(t *testing.T) {
	driver := administrator(t)
	for query, want := range map[string][]string{
		"EXPLAIN SHOW INDEXES YIELD name":                          {"name"},
		"EXPLAIN SHOW FUNCTIONS":                                   {"name", "category", "description"},
		"PROFILE SHOW PROCEDURES YIELD name, mode ORDER BY name":   {"name", "mode"},
		"PROFILE SHOW SETTINGS WHERE name = 'server.bolt.enabled'": {"name", "value", "isDynamic", "defaultValue", "description"},
		"EXPLAIN TERMINATE TRANSACTIONS 'neo4j-transaction-9999'":  {"transactionId", "username", "message"},
	} {
		session := driver.NewSession(neo4j.SessionConfig{})
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		columns, _ := result.Keys()
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		var operator string
		if summary.Profile() != nil {
			operator = summary.Profile().Operator()
		} else if summary.Plan() != nil {
			operator = summary.Plan().Operator()
		}
		if operator != "ProduceResults@neo4j" || !slices.Equal(columns, want) || summary.StatementType() != neo4j.StatementTypeReadOnly {
			t.Errorf("%s: got operator %q, columns %v, type %v; want ProduceResults@neo4j, %v, read", query, operator, columns, summary.StatementType(), want)
		}
		session.Close()
	}
}
