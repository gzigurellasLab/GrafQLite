package boltserver

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// showDatabaseServers returns a server of one file and a server of a catalog.
func showDatabaseServers(t *testing.T) map[string]*Server {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "graph.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return map[string]*Server{
		"file":    NewServerWithAuth(database, "test", "neo4j", "password"),
		"catalog": NewServerWithManagerAndAuth(manager, "test", "neo4j", "password"),
	}
}

// The results have the shape of Neo4j 5.26.31 and 2026.11.
func TestShowDatabasesListsSystem(t *testing.T) {
	for kind, server := range showDatabaseServers(t) {
		admin := &connState{principal: "neo4j", roles: []string{"admin"}, database: "neo4j", serverAddress: "127.0.0.1:7687"}
		for query, want := range map[string][][]any{
			"SHOW DATABASES YIELD name, type, default, home":                {{"neo4j", "standard", true, true}, {"system", "system", false, false}},
			"SHOW DATABASE system YIELD name, address, role":                {{"system", "127.0.0.1:7687", "primary"}},
			"SHOW DATABASE `neo4j` YIELD name, address":                     {{"neo4j", "127.0.0.1:7687"}},
			"SHOW DATABASE $d YIELD name":                                   {{"neo4j"}},
			"SHOW DATABASE nope YIELD name":                                 nil,
			"SHOW DEFAULT DATABASE YIELD name":                              {{"neo4j"}},
			"SHOW HOME DATABASE YIELD name":                                 {{"neo4j"}},
			"SHOW DATABASES WHERE name = 'system'":                          {{"system", "system", []any{}, "read-write", "127.0.0.1:7687", "primary", true, "online", "online", "", false, false, []any{}}},
			"SHOW HOME DATABASE":                                            {{"neo4j", "standard", []any{}, "read-write", "127.0.0.1:7687", "primary", true, "online", "online", "", []any{}}},
			"SHOW DATABASES YIELD currentPrimariesCount AS n RETURN sum(n)": {{int64(2)}},
			"SHOW DATABASES YIELD databaseID, serverID, creationTime, lastStartTime WHERE databaseID IS NOT NULL AND serverID IS NOT NULL AND creationTime <= lastStartTime RETURN count(*)": {{int64(2)}},
			"CYPHER 25 SHOW DATABASES YIELD name, graphShards, defaultLanguage": {{"neo4j", []any{"neo4j"}, "CYPHER 5"}, {"system", nil, "CYPHER 5"}},
		} {
			result, handled, err := server.executeAdminQueryWithParams(admin, query, cypher.Params{"d": "neo4j"})
			if err != nil || !handled {
				t.Errorf("%s: %s: handled %v, %v", kind, query, handled, err)
				continue
			}
			if len(result.Rows) != len(want) || len(want) > 0 && !reflect.DeepEqual(result.Rows, want) {
				t.Errorf("%s: %s\n got %#v\nwant %#v", kind, query, result.Rows, want)
			}
		}
		for query, code := range map[string]string{
			"SHOW DATABASE $missing":                "Neo.ClientError.Statement.ParameterMissing",
			"SHOW DATABASE $number":                 "Neo.ClientError.Statement.TypeError",
			"SHOW DEFAULT DATABASE YIELD default":   "Neo.ClientError.Statement.SyntaxError",
			"SHOW DATABASES WHERE databaseID = 'x'": "Neo.ClientError.Statement.SyntaxError",
			"SHOW DATABASES YIELD graphShards":      "Neo.ClientError.Statement.SyntaxError",
			"SHOW DATABASE neo4j system":            "Neo.ClientError.Statement.SyntaxError",
		} {
			_, _, err := server.executeAdminQueryWithParams(admin, query, cypher.Params{"number": int64(1)})
			if got := boltErrorCode(err); err == nil || got != code {
				t.Errorf("%s: %s: %v (%s), want %s", kind, query, err, got, code)
			}
		}
	}
}

func TestSystemDatabaseIsVisibleToEveryUser(t *testing.T) {
	server := showDatabaseServers(t)["catalog"]
	nobody := &connState{principal: "nobody", database: "system"}
	result, _, err := server.executeAdminQueryWithParams(nobody, "SHOW DATABASES YIELD name", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(result.Rows, func(row []any) bool { return row[0] == "system" }) {
		t.Errorf("databases of a user without privileges = %v, want system", result.Rows)
	}
}
