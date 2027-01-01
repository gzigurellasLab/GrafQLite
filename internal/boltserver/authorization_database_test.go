package boltserver

import (
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestAuthorizationDatabaseUsesSingleFileAndRejectsForeignUse(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "primary.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	connection := &connState{database: "neo4j"}

	query, err := cypher.Parse("RETURN 1")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := server.authorizationDatabase(connection, query, nil)
	if !ok || got != database {
		t.Fatalf("default single-file authorization database = %p, %t; want %p, true", got, ok, database)
	}

	query, err = cypher.Parse("USE another RETURN 1")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := server.authorizationDatabase(connection, query, nil); ok || got != nil {
		t.Fatalf("foreign USE selection resolved against standalone file: %p, %t", got, ok)
	}
}

func TestAuthorizationDatabaseResolvesLocalAliasesAndFailsClosedForRemoteOrMissing(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Create("analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateAlias("reports", "analytics"); err != nil {
		t.Fatal(err)
	}
	if err := manager.CreateRemoteAlias("remote_reports", "neo4j", "bolt+s://127.0.0.1:1", "neo4j", "password"); err != nil {
		t.Fatal(err)
	}

	server := NewServerWithManager(manager, "test")
	connection := &connState{database: "neo4j"}
	target, err := manager.Get("analytics")
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name       string
		query      string
		wantTarget *db.DB
	}{
		{name: "database", query: "USE analytics RETURN 1", wantTarget: target},
		{name: "local alias", query: "USE reports RETURN 1", wantTarget: target},
	} {
		t.Run(test.name, func(t *testing.T) {
			query, err := cypher.Parse(test.query)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := server.authorizationDatabase(connection, query, nil)
			if !ok || got != test.wantTarget {
				t.Fatalf("authorization database = %p, %t; want %p, true", got, ok, test.wantTarget)
			}
		})
	}

	for _, test := range []struct {
		name  string
		query string
	}{
		{name: "remote alias", query: "USE remote_reports RETURN 1"},
		{name: "missing database", query: "USE missing RETURN 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			query, err := cypher.Parse(test.query)
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := server.authorizationDatabase(connection, query, nil); ok || got != nil {
				t.Fatalf("unresolvable authorization database = %p, %t; want nil, false", got, ok)
			}
		})
	}

	if got, ok := server.authorizationDatabase(&connState{database: "missing"}, nil, nil); ok || got != nil {
		t.Fatalf("missing selected session database = %p, %t; want nil, false", got, ok)
	}
}
