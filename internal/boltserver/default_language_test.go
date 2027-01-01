package boltserver

import (
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestDefaultLanguageOfDatabases(t *testing.T) {
	server := compositeServer(t)
	for _, command := range []string{"ALTER DATABASE new SET DEFAULT LANGUAGE CYPHER 25", "ALTER DATABASE system SET DEFAULT LANGUAGE CYPHER 25", "ALTER DATABASE films SET DEFAULT LANGUAGE CYPHER 25"} {
		if got := server("system", command); got != "" {
			t.Fatalf("%s: %s", command, got)
		}
	}
	const unknown = "Neo4jError: Neo.ClientError.Statement.SyntaxError (Unknown function 'coll.max' "
	for _, test := range []struct{ database, query, want string }{
		{"new", "RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN MATCH (m:Movie) RETURN m.year AS year NEXT RETURN coll.max([year, 1])", "2021"},
		{"new", "BEGIN CYPHER 5 RETURN coll.max([1, 2])", unknown},
		{"old", "BEGIN RETURN coll.max([1, 2])", unknown},
		{"old", "BEGIN CYPHER 25 RETURN coll.max([1, 2])", "2"},
		{"new", "SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		{"new", "BEGIN SHOW INDEXES YIELD name RETURN coll.max([1, 2]) LIMIT 1", "2"},
		{"new", "SHOW DATABASE system YIELD defaultLanguage", "CYPHER 25"},
		{"old", "SHOW DATABASES YIELD name, defaultLanguage WHERE defaultLanguage = 'CYPHER 5' RETURN name", "neo4j, old"},
		{"system", "SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		{"system", "BEGIN SHOW CURRENT USER YIELD user RETURN coll.max([1, 2])", "2"},
		// The language is that of the session's database, not of the graph.
		{"system", "USE old RETURN coll.max([1, 2])", "2"},
		{"old", "USE new RETURN coll.max([1, 2])", unknown},
		{"films", "USE films.old RETURN coll.max([1, 2])", "2"},
		{"films", "BEGIN USE films.old RETURN coll.max([1, 2])", "2"},
		{"films", "CALL { USE films.old RETURN coll.max([1, 2]) AS m } RETURN m", "2"},
		{"new", "RETURN coll.max([1, 2]) + x", "Neo4jError: Neo.ClientError.Statement.SyntaxError (Variable `x` not defined (line 1, column 27 (offset: 26))\n\"RETURN coll.max([1, 2]) + x\"\n                           ^)"},
	} {
		got := server(test.database, test.query)
		if test.want == unknown && len(got) > len(unknown) {
			got = got[:len(unknown)]
		}
		if got != test.want {
			t.Errorf("%s on %s:\n got %s\nwant %s", test.query, test.database, got, test.want)
		}
	}
}

func TestPositionsWithDefaultLanguage(t *testing.T) {
	const statement = "EXPLAIN MATCH (a:New),\n(b) RETURN id(a)"
	query := cypher.InLanguage(statement, "25")
	for _, offset := range []int{17, 32} {
		position := cypher.NotificationPosition(query, offset+len(query)-len(statement))
		statuses := []any{map[string]any{"diagnostic_record": map[string]any{"_position": position}}, map[string]any{}}
		placeInStatement(statuses, statement, query)
		got := statuses[0].(map[string]any)["diagnostic_record"].(map[string]any)["_position"]
		if want := cypher.NotificationPosition(statement, offset); !reflect.DeepEqual(got, want) {
			t.Errorf("offset %d: got %v; want %v", offset, got, want)
		}
	}
}

func TestDefaultLanguageOfServer(t *testing.T) {
	setDefaultLanguage(t)
	single, err := db.Open(filepath.Join(t.TempDir(), "one.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer single.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go NewServer(single, "test").Serve(listener)
	session := newDriver(t, "bolt://"+listener.Addr().String()).NewSession(neo4j.SessionConfig{})
	defer session.Close()
	for query, want := range map[string]string{
		"RETURN coll.max([1, 2])":                    "2",
		"CYPHER 5 RETURN coll.max([1, 2])":           "Unknown function",
		"SHOW DATABASES YIELD name, defaultLanguage": "neo4j CYPHER 25, system CYPHER 25",
		"SHOW SETTINGS 'db.query.default_language' YIELD value, defaultValue, isExplicitlySet": "CYPHER_25 CYPHER_5 true",
	} {
		if got := rowsText(session.Run(query, nil)); !strings.Contains(got, want) {
			t.Errorf("%s: %s; want %s", query, got, want)
		}
	}
}

func TestNewDatabasesGetDefaultLanguage(t *testing.T) {
	root := t.TempDir()
	run := func(commands ...string) string {
		t.Helper()
		manager, err := db.OpenManager(root)
		if err != nil {
			t.Fatal(err)
		}
		defer manager.Close()
		server := NewServerWithManager(manager, "test")
		for _, command := range commands {
			if _, _, err := server.executeAdminQuery(command); err != nil {
				t.Fatalf("%s: %v", command, err)
			}
		}
		result, _, err := server.executeAdminQuery("SHOW DATABASES YIELD name, defaultLanguage")
		return catalogText(result, err)
	}
	old := run("CREATE DATABASE old")
	t.Run("option", func(t *testing.T) {
		setDefaultLanguage(t)
		if got := run(); got != old {
			t.Errorf("existing databases: %s; want %s", got, old)
		}
		if got, want := run("CREATE DATABASE new", "CREATE DATABASE five DEFAULT LANGUAGE CYPHER 5", "CREATE COMPOSITE DATABASE all"),
			"all CYPHER 25, five CYPHER 5, neo4j CYPHER 5, new CYPHER 25, old CYPHER 5, system CYPHER 5"; got != want {
			t.Errorf("new databases: %s; want %s", got, want)
		}
		root = t.TempDir()
		if got, want := run(), "neo4j CYPHER 25, system CYPHER 25"; got != want {
			t.Errorf("a new directory: %s; want %s", got, want)
		}
	})
}

func setDefaultLanguage(t *testing.T) {
	t.Helper()
	if err := cypher.SetDefaultLanguage("25"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cypher.SetDefaultLanguage("") })
}
