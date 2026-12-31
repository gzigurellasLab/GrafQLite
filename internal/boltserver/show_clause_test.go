package boltserver

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// serveUsers starts a server, and returns a function that connects a user with
// the password "password".
func serveUsers(t *testing.T, server *Server) func(user string) neo4j.Driver {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go server.Serve(listener)
	return func(user string) neo4j.Driver {
		driver, err := neo4j.NewDriver("bolt://"+listener.Addr().String(), neo4j.BasicAuth(user, "password", ""))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = driver.Close() })
		return driver
	}
}

func TestShowClauseNeedsThePrivilegeOfTheCommand(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CREATE INDEX place FOR (n:Place) ON (n.name)"); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	connect := serveUsers(t, NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "password", Roles: []string{"admin"}},
		"guest": {Password: "password", Roles: []string{"guests"}},
	}))
	admin, guest := connect("admin"), connect("guest")
	runQuery(t, admin, "CREATE ROLE guests", nil)
	runQuery(t, admin, "GRANT ACCESS ON DATABASE neo4j TO guests", nil)

	const query = "CYPHER 25 UNWIND [1] AS x SHOW RANGE INDEXES YIELD name RETURN name"
	if got := runForError(t, guest, "neo4j", query); got.Code != "Neo.ClientError.Security.Forbidden" {
		t.Errorf("without the privilege: %v", got)
	}
	runQuery(t, admin, "GRANT SHOW INDEX ON DATABASE neo4j TO guests", nil)
	if got := runQuery(t, guest, query, nil); len(got) != 1 || got[0].Values[0] != "place" {
		t.Errorf("with the privilege: %v", got)
	}
}

func TestShowClauseSeesItsTransaction(t *testing.T) {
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
	defer transaction.Close()
	names := func(query string) string {
		result, err := transaction.Run(query, nil)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return fmt.Sprint(len(records))
	}
	names("CREATE INDEX pending FOR (n:P) ON (n.k)")
	if got := names("CYPHER 25 UNWIND [1] AS x SHOW RANGE INDEXES YIELD name RETURN name"); got != "1" {
		t.Errorf("indexes in the transaction: %s, want 1", got)
	}
	if got := names("CYPHER 25 UNWIND [1] AS x SHOW TRANSACTIONS YIELD currentQuery RETURN currentQuery"); got != "1" {
		t.Errorf("transactions: %s, want 1", got)
	}
}

func TestShowClauseAfterUse(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	driver := serveUsers(t, NewServerWithManager(manager, "neo4j"))("neo4j")
	run := func(query string) string {
		var names []string
		for _, record := range runQuery(t, driver, query, nil) {
			names = append(names, fmt.Sprint(record.Values[0]))
		}
		return strings.Join(names, " ")
	}
	run("CREATE DATABASE other WAIT")
	run("USE other CREATE INDEX elsewhere FOR (n:P) ON (n.k)")
	if got := run("CYPHER 25 USE other UNWIND [1] AS x SHOW RANGE INDEXES YIELD name RETURN name"); got != "elsewhere" {
		t.Errorf("indexes of the other database: %q", got)
	}
	if got := run("CYPHER 25 UNWIND [1] AS x SHOW RANGE INDEXES YIELD name RETURN name"); got != "" {
		t.Errorf("indexes of this database: %q", got)
	}
}

func TestCombinedShowCommandsNeedAllPrivileges(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	connect := serveUsers(t, NewServerWithUsers(d, "neo4j", map[string]User{
		"admin": {Password: "password", Roles: []string{"admin"}},
		"guest": {Password: "password", Roles: []string{"guests"}},
	}))
	admin, guest := connect("admin"), connect("guest")
	runQuery(t, admin, "CREATE ROLE guests", nil)
	runQuery(t, admin, "GRANT ACCESS ON DATABASE neo4j TO guests", nil)
	for _, query := range []string{
		"SHOW FUNCTIONS YIELD name AS f SHOW INDEXES YIELD name RETURN f, name",
		"SHOW FUNCTIONS YIELD name RETURN name UNION SHOW INDEXES YIELD name RETURN name",
		"SHOW FUNCTIONS YIELD name CREATE (:Copy {name: name})",
		"SHOW FUNCTIONS EXECUTABLE YIELD name CREATE (:Copy {name: name})",
	} {
		if got := runForError(t, guest, "neo4j", query); got.Code != "Neo.ClientError.Security.Forbidden" {
			t.Errorf("%s: %v", query, got)
		}
		runQuery(t, admin, query, nil)
	}
	const settings = "SHOW SETTINGS 'server.bolt.enabled', 'db.checkpoint' YIELD name UNWIND [1] AS x RETURN name"
	if got := runQuery(t, admin, settings, nil); len(got) != 2 {
		t.Errorf("%s: %d rows, want 2", settings, len(got))
	}
	if got := runQuery(t, admin, "SHOW FUNCTIONS EXECUTABLE BY `guest` YIELD name RETURN name LIMIT 1", nil); len(got) != 1 {
		t.Errorf("functions of a quoted user: %d rows, want 1", len(got))
	}
	if got := runQuery(t, admin, "SHOW PROCEDURES EXECUTABLE BY `guest` YIELD name RETURN name LIMIT 1", nil); len(got) != 1 {
		t.Errorf("procedures of a quoted user: %d rows, want 1", len(got))
	}
}
