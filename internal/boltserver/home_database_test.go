package boltserver

import (
	"net"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Drivers reuse connections, so a request that names no database must run on
// the user's home database, whatever the connection was used for before.
func TestBoltRequestWithoutDatabaseUsesHomeDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for _, name := range []string{"home", "other"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{manager.DefaultName(), "home", "other"} {
		database, err := manager.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.QueryParams("CREATE (:Marker {database: $name})", map[string]any{"name": name}); err != nil {
			t.Fatal(err)
		}
	}
	server := NewServerWithManagerUsers(manager, "graphdb 1.0", map[string]User{
		"default": {Password: "pw", Roles: []string{"admin"}},
		"homed":   {Password: "pw", Roles: []string{"admin"}, HomeDatabase: "home"},
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go server.Serve(listener)

	for _, test := range []struct{ user, want string }{
		{"default", manager.DefaultName()},
		{"homed", "home"},
	} {
		for _, previous := range []string{"other", "system"} {
			t.Run(test.user+" after "+previous, func(t *testing.T) {
				driver, err := neo4j.NewDriver("bolt://"+listener.Addr().String(), neo4j.BasicAuth(test.user, "pw", ""),
					func(config *neo4j.Config) { config.MaxConnectionPoolSize = 1 })
				if err != nil {
					t.Fatal(err)
				}
				defer driver.Close()
				usePrevious := func() {
					t.Helper()
					session := driver.NewSession(neo4j.SessionConfig{DatabaseName: previous})
					defer session.Close()
					result, err := session.Run("SHOW DATABASES", nil)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := result.Consume(); err != nil {
						t.Fatal(err)
					}
				}
				check := func(kind string, run func(string, map[string]any) (neo4j.Result, error)) {
					t.Helper()
					result, err := run("MATCH (m:Marker) RETURN m.database", nil)
					if err != nil {
						t.Fatalf("%s: %v", kind, err)
					}
					record, err := result.Single()
					if err != nil {
						t.Fatalf("%s: %v", kind, err)
					}
					if got := record.Values[0]; got != test.want {
						t.Errorf("%s ran on %v; want %s", kind, got, test.want)
					}
				}

				usePrevious()
				autocommit := driver.NewSession(neo4j.SessionConfig{})
				check("autocommit", func(query string, params map[string]any) (neo4j.Result, error) {
					return autocommit.Run(query, params)
				})
				autocommit.Close() // returns the only connection to the pool

				usePrevious()
				session := driver.NewSession(neo4j.SessionConfig{})
				defer session.Close()
				transaction, err := session.BeginTransaction()
				if err != nil {
					t.Fatal(err)
				}
				defer transaction.Close()
				check("first transaction statement", transaction.Run)
				check("second transaction statement", transaction.Run)
			})
		}
	}
}

// Statements inside a transaction name no database and must stay on the one
// chosen when it began.
func TestBoltTransactionKeepsItsDatabase(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Create("other"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go NewServerWithManager(manager, "graphdb 1.0").Serve(listener)
	driver := newDriver(t, "bolt://"+listener.Addr().String())
	defer driver.Close()

	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "other"})
	defer session.Close()
	if _, err := session.WriteTransaction(func(tx neo4j.Transaction) (any, error) {
		for range 2 {
			if _, err := tx.Run("CREATE (:Kept)", nil); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	database, err := manager.Get("other")
	if err != nil {
		t.Fatal(err)
	}
	if got := database.Stats().Nodes; got != 2 {
		t.Fatalf("transaction stored %d nodes on its database; want 2", got)
	}
}
