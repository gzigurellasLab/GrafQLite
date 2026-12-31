package boltserver

import (
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestSystemNamesTheClausesItRefuses(t *testing.T) {
	driver := administrator(t)
	const only = "Not a recognised system command or procedure. This Cypher command can only be executed in a user database: "
	unsupported := func(names string) string {
		return "The following unsupported clauses were used: " + names + ". \nThe system database supports a restricted set of Cypher clauses. " +
			"The supported clause structure for procedure calls is: CALL, YIELD, RETURN. YIELD and RETURN clauses are optional. " +
			"The order of the clauses is fixed and each can only occur once."
	}
	for query, want := range map[string]string{
		"CYPHER 25 RETURN  1 ;":                   only + "RETURN  1 ;",
		"EXPLAIN CREATE INDEX FOR (n:A) ON (n.a)": only + "CREATE INDEX FOR (n:A) ON (n.a)",
		"MATCH (n) DETACH DELETE n":               unsupported("DELETE, MATCH"),
		"CALL { RETURN 1 AS x } RETURN x":         unsupported("CALL"),
		"CALL db.createLabel('a')":                unsupported("CALL db.createLabel"),
		"CALL db.info() YIELD name RETURN name UNION CALL db.info() YIELD name RETURN name": unsupported("UNION"),
		"CYPHER 25 CALL db.info() YIELD name RETURN name NEXT RETURN name":                  unsupported("NEXT"),
		"SHOW RANGE INDEXES":                                                 "The following commands are not allowed on a system database: SHOW INDEXES.",
		"EXPLAIN SHOW CONSTRAINTS":                                           "The following commands are not allowed on a system database: SHOW CONSTRAINTS.",
		"CYPHER 25 SHOW INDEXES YIELD name MATCH (n) RETURN n":               "The following clauses are not allowed on a system database: MATCH, SHOW INDEXES.",
		"CYPHER 25 SHOW FUNCTIONS YIELD name FILTER true LET x = 1 RETURN x": "The following clauses are not allowed on a system database: FILTER, LET.",
	} {
		if err := runForError(t, driver, "system", query); err.Code != "Neo.ClientError.Statement.SemanticError" || err.Msg != want {
			t.Errorf("%s:\n got %s %q\nwant %q", query, err.Code, err.Msg, want)
		}
	}
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
	defer session.Close()
	for _, query := range []string{
		"CALL db.info() YIELD name CALL db.info() YIELD id RETURN name",
		"CYPHER 25 CALL db.info() YIELD name SHOW FUNCTIONS YIELD name AS f WHERE f = 'abs' RETURN name",
		"CYPHER 25 SHOW FUNCTIONS YIELD name AS f WHERE f = 'abs' CALL db.info() YIELD name RETURN name",
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Single()
		}
		if err == nil {
			if summary, _ := result.Consume(); summary.StatementType() != neo4j.StatementTypeSchemaWrite {
				t.Errorf("%s: got type %v", query, summary.StatementType())
			}
		}
		if err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}
