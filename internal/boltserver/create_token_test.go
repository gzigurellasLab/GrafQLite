package boltserver

import (
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestCreateTokenInTransaction(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{})
	defer session.Close()
	transaction, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"CREATE (:A)", "UNWIND ['p', 'q'] AS k CALL db.createProperty(k)", "CALL db.createProperty('r') RETURN 1 AS a"} {
		result, err := transaction.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	if err := transaction.Rollback(); err != nil {
		t.Fatal(err)
	}
	// Neo4j keeps the names of a transaction that rolls back.
	if keys := runQuery(t, driver, "CALL db.propertyKeys()", nil); len(keys) != 3 {
		t.Errorf("property keys %v", keys)
	}
}
