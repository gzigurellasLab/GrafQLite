package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// administrator connects as the only user of a new server.
func administrator(t *testing.T) neo4j.Driver {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return serveUsers(t, NewServerWithAuth(database, "test", "neo4j", "password"))("neo4j")
}

func TestShowUserIsShowUsers(t *testing.T) {
	driver := administrator(t)
	for _, query := range []string{
		"SHOW USER", "SHOW USER YIELD user", "SHOW USER WHERE user = 'neo4j'", "CYPHER 25 SHOW USER WITH AUTH", "SHOW USER YIELD * RETURN user",
	} {
		records := runQuery(t, driver, query, nil)
		if len(records) != 1 || records[0].Values[0] != "neo4j" {
			t.Errorf("%s: got %v, want the user neo4j", query, records)
		}
	}
}
