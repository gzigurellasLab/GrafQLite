package boltserver

import (
	"strings"
	"testing"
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
	for _, command := range []string{"CREATE DATABASE b WAIT", "DEALLOCATE DATABASES FROM SERVER 'x'"} {
		if got := run("system", "BEGIN "+command); !strings.Contains(got, "cannot run in an explicit transaction") {
			t.Errorf("%s: %s", command, got)
		}
	}
	if got := run("system", "ann> BEGIN CREATE DATABASE b"); !strings.Contains(got, "Security.Forbidden") {
		t.Errorf("a reader: %s", got)
	}
}
