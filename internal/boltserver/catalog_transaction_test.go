package boltserver

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestDatabaseCommandsInTransactions(t *testing.T) {
	run := compositeServer(t)
	const databases = "SHOW DATABASES YIELD name RETURN reduce(s = '', n IN collect(name) | s + n + ' ') AS names"
	failed := func(code, text string) string { return "Neo4jError: Neo.ClientError." + code + " (" + text + ")" }
	for _, test := range []struct{ query, want string }{
		{"BEGIN CREATE DATABASE garden; " + databases, "; films garden neo4j new old system "},
		{databases, "films garden neo4j new old system "},
		{"BEGIN CREATE DATABASE garden", failed("Database.ExistingDatabaseFound", "Failed to create the specified database 'garden': Database already exists.")},
		{"BEGIN CREATE DATABASE a; CREATE DATABASE a", "; " + failed("Database.ExistingDatabaseFound", "Failed to create the specified database 'a': Database already exists.")},
		{"BEGIN CREATE DATABASE a; DROP DATABASE nope", "; " + failed("Database.DatabaseNotFound", "Failed to delete the specified database 'nope': Database does not exist.")},
		{databases, "films garden neo4j new old system "}, // nothing of these
		{"BEGIN DROP DATABASE garden; CREATE DATABASE garden DEFAULT LANGUAGE CYPHER 25; SHOW DATABASE garden YIELD defaultLanguage", "; ; CYPHER 25"},
		{"SHOW DATABASE garden YIELD defaultLanguage", "CYPHER 25"},
		{"BEGIN CREATE DATABASE yard; CREATE ALIAS lawn FOR DATABASE yard; CREATE USER gardener SET PASSWORD 'password'", "; ; "},
		{"SHOW USERS YIELD user WHERE user = 'gardener' RETURN user", "gardener"},
		{"SHOW ALIAS lawn FOR DATABASE YIELD database", "yard"},
		{"BEGIN CREATE ALIAS lawn FOR DATABASE garden", failed("Database.ExistingAliasFound", "Failed to create the specified database alias 'lawn': Database name or alias already exists.")},
		{"BEGIN DROP ALIAS lawn FOR DATABASE; DROP DATABASE yard; DROP USER gardener; " + databases, "; ; ; films garden neo4j new old system "},
		{databases, "films garden neo4j new old system "},
		{"BEGIN STOP DATABASE garden; SHOW DATABASE garden YIELD requestedStatus", "; offline"},
		{"SHOW DATABASE garden YIELD requestedStatus, currentStatus", "offline offline"},
		{"BEGIN ALTER DATABASE old SET ACCESS READ ONLY SET DEFAULT LANGUAGE CYPHER 25; SHOW DATABASE old YIELD access, defaultLanguage", "; read-only CYPHER 25"},
		{"SHOW DATABASE old YIELD access, defaultLanguage", "read-only CYPHER 25"},
		{"BEGIN DROP DATABASE nope IF EXISTS; CREATE DATABASE new IF NOT EXISTS", "; "},
	} {
		if got := run("system", test.query); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
	if got := run("system", "ann> BEGIN CREATE DATABASE b"); !strings.Contains(got, "Security.Forbidden") {
		t.Errorf("a reader: %s", got)
	}
}

// WAIT commits what the transaction has done, and the next command begins
// another one.
func TestWaitInTransactions(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	session := systemSession(t, NewServerWithManagerAndAuth(manager, "test", "neo4j", "password"))
	ctx := context.Background()
	tx, err := session.BeginTransaction(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run := func(query string) ([]string, error) {
		t.Helper()
		result, err := tx.Run(ctx, query, nil)
		if err != nil {
			return nil, err
		}
		records, err := result.Collect(ctx)
		var texts []string
		for _, record := range records {
			texts = append(texts, fmt.Sprint(record.Values...))
		}
		return texts, err
	}
	for _, query := range []string{`CREATE DATABASE a`, `CREATE USER ada SET PASSWORD 'password'`, `CREATE DATABASE b WAIT`} {
		if _, err := run(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	if names := manager.Names(); !slices.Equal(names, []string{"a", "b", "neo4j"}) {
		t.Errorf("after WAIT: %q", names)
	}
	if _, err := run(`CREATE DATABASE c`); err != nil {
		t.Fatal(err)
	}
	if rows, err := run(`SHOW USERS YIELD user RETURN user`); err != nil || !slices.Contains(rows, "ada") {
		t.Errorf("users: %q, %v", rows, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if names := manager.Names(); !slices.Equal(names, []string{"a", "b", "neo4j"}) {
		t.Errorf("after the end: %q", names)
	}

	// A command that fails commits nothing.
	if tx, err = session.BeginTransaction(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := run(`CREATE DATABASE d`); err != nil {
		t.Fatal(err)
	}
	if _, err := run(`CREATE DATABASE d WAIT 5 SECONDS`); err == nil {
		t.Error("the second database with the same name")
	}
	_ = tx.Close(ctx)
	if names := manager.Names(); slices.Contains(names, "d") {
		t.Errorf("after an error: %q", names)
	}
}

func TestServerCommandsInTransactions(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	session := systemSession(t, NewServerWithManagerAndAuth(manager, "test", "neo4j", "password"))
	ctx := context.Background()
	const names = `SHOW SERVERS YIELD name, state RETURN name + ' ' + state AS one ORDER BY one`
	for _, test := range []struct {
		queries []string
		want    string // of the last query, or its error
		after   string
	}{
		{[]string{`CREATE SERVER 'two' OPTIONS {address: 'localhost:9'}`}, `[]`, `[local Enabled two Free]`},
		{[]string{`ENABLE SERVER 'two'`, `RENAME SERVER 'two' TO 'second'`}, `[]`, `[local Enabled second Enabled]`},
		{[]string{`RENAME SERVER 'second' TO 'third'`, `RENAME SERVER 'nope' TO 'x'`}, `Server 'nope' does not exist`, `[local Enabled second Enabled]`},
		{[]string{`ALTER SERVER 'second' SET OPTIONS {nope: 1}`}, `nope`, `[local Enabled second Enabled]`},
		{[]string{`DRYRUN DEALLOCATE DATABASES FROM SERVER 'nope'`}, `Server 'nope' does not exist`, `[local Enabled second Enabled]`},
		{[]string{`DRYRUN DEALLOCATE DATABASES FROM SERVER 'second'`}, `[]`, `[local Enabled second Enabled]`},
		{[]string{`DEALLOCATE DATABASES FROM SERVER 'second'`, `DROP SERVER 'second'`}, `[]`, `[local Enabled second Dropped]`},
	} {
		_, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
			for i, query := range test.queries {
				result, err := tx.Run(ctx, query, nil)
				if err != nil {
					return nil, err
				}
				records, err := result.Collect(ctx)
				if err != nil {
					return nil, err
				}
				if got := fmt.Sprint(records); i == len(test.queries)-1 && got != test.want {
					t.Errorf("%s: got %s, want %s", query, got, test.want)
				}
			}
			return nil, nil
		})
		if err != nil && !strings.Contains(err.Error(), test.want) || err == nil && test.want != "[]" {
			t.Errorf("%s: got %v, want %s", test.queries, err, test.want)
		}
		result, err := session.Run(ctx, names, nil)
		if err != nil {
			t.Fatal(err)
		}
		records, err := result.Collect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var rows []string
		for _, record := range records {
			rows = append(rows, fmt.Sprint(record.Values[0]))
		}
		if got := fmt.Sprint(rows); got != test.after {
			t.Errorf("%s: afterwards %s, want %s", test.queries, got, test.after)
		}
	}
}

func systemSession(t *testing.T, server *Server) neo4j.SessionWithContext {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() { _ = server.Serve(listener) }()
	driver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatal(err)
	}
	session := driver.NewSession(context.Background(), neo4j.SessionConfig{DatabaseName: "system"})
	t.Cleanup(func() {
		_ = session.Close(context.Background())
		_ = driver.Close(context.Background())
	})
	return session
}
