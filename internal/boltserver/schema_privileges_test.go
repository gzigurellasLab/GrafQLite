package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A reader must not change the schema, however the command is written.
func TestSchemaCommandsNeedAPrivilegeInEverySpelling(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	admin := &connState{principal: "neo4j", roles: []string{"admin"}, database: "neo4j"}
	reader := &connState{principal: "lowpriv", database: "neo4j"}
	run := func(cs *connState, query string) (*cypher.Result, error) {
		params := cypher.Params{}
		if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
			return nil, err
		}
		return server.executeQuery(cs, query, params)
	}
	must := func(query string) *cypher.Result {
		t.Helper()
		result, err := run(admin, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return result
	}
	must("CREATE USER lowpriv SET PASSWORD 'password12' CHANGE NOT REQUIRED")
	must("GRANT ROLE reader TO lowpriv")
	must("CREATE INDEX kept FOR (n:Kept) ON (n.a)")
	schema := func() string {
		var names []string
		for _, row := range must("SHOW INDEXES YIELD name, type WHERE type <> 'LOOKUP' RETURN name ORDER BY name").Rows {
			names = append(names, row[0].(string))
		}
		return strings.Join(names, " ")
	}
	for _, command := range []string{
		"CREATE INDEX i FOR (n:T) ON (n.a)",
		"CREATE TEXT INDEX i FOR (n:T) ON (n.a)",
		"CREATE FULLTEXT INDEX i FOR (n:T) ON EACH [n.a]",
		"CREATE VECTOR INDEX i FOR (n:T) ON (n.a) OPTIONS {indexConfig: {`vector.dimensions`: 2}}",
		"CREATE CONSTRAINT i FOR (n:T) REQUIRE n.a IS UNIQUE",
		"DROP INDEX kept",
		"DROP CONSTRAINT kept IF EXISTS",
		"CALL db.index.vector.createNodeIndex('i', 'T', 'a', 2, 'cosine')",
		"CALL `db`.`index`.`vector`.`createNodeIndex`('i', 'T', 'a', 2, 'cosine')",
	} {
		for _, prefix := range []string{"", "CYPHER 5 ", "CYPHER runtime=slotted ", "CYPHER 5 PROFILE ", "CYPHER 5 EXPLAIN ", "/* c */ ", "CYPHER /* c */ 5 "} {
			_, err := run(reader, prefix+command)
			if got := schema(); got != "kept" {
				t.Fatalf("a reader changed the schema to %q with %s%s", got, prefix, command)
			}
			if prefix == "" && err != nil && strings.HasPrefix(command, "CALL `") {
				continue // quoted procedure names are not supported
			}
			if prefix == "" && (err == nil || boltErrorCode(err) != "Neo.ClientError.Security.Forbidden") {
				t.Errorf("%s: %v, want Forbidden", command, err)
			}
		}
	}
	for _, prefix := range []string{"CYPHER 25 ", "CYPHER 25 PROFILE ", "PROFILE CYPHER 25 "} {
		if _, err := run(reader, prefix+"ALTER CURRENT GRAPH TYPE SET { (:T => {a :: STRING}) }"); err == nil || boltErrorCode(err) != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("%sALTER CURRENT GRAPH TYPE: %v, want Forbidden", prefix, err)
		}
	}
	must("GRANT INDEX MANAGEMENT ON DATABASE * TO reader")
	if _, err := run(reader, "CREATE INDEX i FOR (n:T) ON (n.a)"); err != nil || schema() != "i kept" {
		t.Fatalf("a reader with INDEX MANAGEMENT cannot create an index: %v", err)
	}
	if _, err := run(reader, "CYPHER runtime=slotted CREATE CONSTRAINT c FOR (n:T) REQUIRE n.c IS UNIQUE"); err == nil {
		t.Fatal("INDEX MANAGEMENT allowed a constraint")
	}
}
