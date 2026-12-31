package boltserver

import (
	"reflect"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestShowDatabasesAndCurrentUserCombine(t *testing.T) {
	driver := administrator(t)
	for query, want := range map[string][]any{
		"SHOW DATABASES YIELD name WHERE name = 'neo4j' TERMINATE TRANSACTIONS 'neo4j-transaction-999' YIELD message RETURN name, message": {"neo4j", "Transaction not found."},
		"SHOW DATABASES YIELD name AS a WHERE a = 'neo4j' SHOW DATABASES YIELD name RETURN a, name ORDER BY name LIMIT 1":                  {"neo4j", "neo4j"},
		"SHOW DATABASE neo4j YIELD name SHOW FUNCTIONS YIELD name AS f WHERE f = 'abs' RETURN name, f":                                     {"neo4j", "abs"},
		"SHOW FUNCTIONS YIELD name AS f WHERE f = 'abs' SHOW DATABASE $name YIELD name RETURN f, name":                                     {"abs", "neo4j"},
		"SHOW DEFAULT DATABASE YIELD name AS a SHOW HOME DATABASE YIELD name RETURN a, name":                                               {"neo4j", "neo4j"},
		"SHOW CURRENT USER YIELD user SHOW FUNCTIONS YIELD name LIMIT 1 RETURN user":                                                       {"neo4j"},
		"SHOW FUNCTIONS YIELD name LIMIT 1 SHOW CURRENT USER YIELD user, tags RETURN user, tags":                                           {"neo4j", []any{}},
	} {
		for _, database := range []string{"neo4j", "system"} {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
			result, err := session.Run("CYPHER 25 "+query, map[string]any{"name": "neo4j"})
			if err != nil {
				t.Errorf("%s on %s: %v", query, database, err)
				continue
			}
			records, err := result.Collect()
			if err != nil || len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
				t.Errorf("%s on %s: got %v, %v; want %v", query, database, records, err, want)
			}
			session.Close()
		}
	}
	// Only a user database takes the clauses of a query on data.
	const unwind = "UNWIND ['neo4j'] AS d SHOW DATABASES YIELD name WHERE name = d RETURN name"
	if records := runQuery(t, driver, unwind, nil); len(records) != 1 {
		t.Errorf("%s: got %v", unwind, records)
	}
	if err := runForError(t, driver, "system", unwind); err.Code != "Neo.ClientError.Statement.SemanticError" {
		t.Errorf("%s on system: got %v", unwind, err)
	}
}
