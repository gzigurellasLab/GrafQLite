package boltserver

import (
	"reflect"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestShowDatabasesAndCurrentUserCombine(t *testing.T) {
	driver := administrator(t)
	for query, want := range map[string][]any{
		"SHOW DATABASES YIELD name WHERE name = 'gql' TERMINATE TRANSACTIONS 'gql-transaction-999' YIELD message RETURN name, message": {"gql", "Transaction not found."},
		"SHOW DATABASES YIELD name AS a WHERE a = 'gql' SHOW DATABASES YIELD name RETURN a, name ORDER BY name LIMIT 1":                {"gql", "gql"},
		"SHOW DATABASE gql YIELD name SHOW FUNCTIONS YIELD name AS f WHERE f = 'abs' RETURN name, f":                                   {"gql", "abs"},
		"SHOW FUNCTIONS YIELD name AS f WHERE f = 'abs' SHOW DATABASE $name YIELD name RETURN f, name":                                 {"abs", "gql"},
		"SHOW DEFAULT DATABASE YIELD name AS a SHOW HOME DATABASE YIELD name RETURN a, name":                                           {"gql", "gql"},
		"SHOW CURRENT USER YIELD user SHOW FUNCTIONS YIELD name LIMIT 1 RETURN user":                                                   {"neo4j"},
		"SHOW FUNCTIONS YIELD name LIMIT 1 SHOW CURRENT USER YIELD user, tags RETURN user, tags":                                       {"neo4j", []any{}},
	} {
		for _, database := range []string{"gql", "system"} {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: database})
			result, err := session.Run("CYPHER 25 "+query, map[string]any{"name": "gql"})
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
	const unwind = "UNWIND ['gql'] AS d SHOW DATABASES YIELD name WHERE name = d RETURN name"
	if records := runQuery(t, driver, unwind, nil); len(records) != 1 {
		t.Errorf("%s: got %v", unwind, records)
	}
	if err := runForError(t, driver, "system", unwind); err.Code != "Neo.ClientError.Statement.SemanticError" {
		t.Errorf("%s on system: got %v", unwind, err)
	}
}
