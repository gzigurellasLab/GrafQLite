package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestDatabaseCommands(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManager(manager, "test")
	params := cypher.Params{"name": "films", "copies": int64(1), "mode": "FULL", "options": map[string]any{"txLogEnrichment": "DIFF"}}
	for _, step := range []struct{ command, database, options, language string }{
		{"CREATE DATABASE $name IF NOT EXISTS DEFAULT LANGUAGE CYPHER 25 TOPOLOGY $copies PRIMARY OPTIONS $options", "films", "DIFF", "CYPHER 25"},
		{"ALTER DATABASE $name SET OPTION txLogEnrichment $mode SET DEFAULT LANGUAGE CYPHER 5 // both", "films", "FULL", "CYPHER 5"},
		{"ALTER DATABASE films REMOVE OPTION txLogEnrichment", "films", "", "CYPHER 5"},
		{"CREATE OR REPLACE DATABASE films", "films", "", "CYPHER 5"},
		{"DROP DATABASE $name", "films", "-", ""},
		{"CREATE COMPOSITE DATABASE $name SET DEFAULT LANGUAGE CYPHER 5", "films", "", "CYPHER 5"},
		{"DROP COMPOSITE DATABASE films RESTRICT DUMP DATA", "films", "-", ""},
	} {
		if _, handled, err := server.executeAdminQueryWithParams(nil, step.command, params); err != nil || !handled {
			t.Errorf("%s: %v, %v", step.command, handled, err)
			continue
		}
		result, _, err := server.executeAdminQueryWithParams(nil, "SHOW DATABASE "+step.database+" YIELD options, defaultLanguage", cypher.Params{cypher.CypherVersionParam: "25"})
		if err != nil {
			t.Fatal(err)
		}
		if step.options == "-" {
			if len(result.Rows) != 0 {
				t.Errorf("%s: still has %v", step.command, result.Rows)
			}
			continue
		}
		if len(result.Rows) != 1 {
			t.Errorf("%s: %v", step.command, result.Rows)
			continue
		}
		options, _ := result.Rows[0][0].(map[string]any)
		mode, _ := options["txLogEnrichment"].(string)
		if mode != step.options || result.Rows[0][1] != step.language {
			t.Errorf("%s: %v", step.command, result.Rows[0])
		}
	}
	for command, want := range map[string]string{
		"CREATE DATABASE $missing":                                     "Expected parameter(s): missing",
		"DROP DATABASE films NOW":                                      "Invalid input 'NOW': expected",
		"ALTER DATABASE neo4j SET ACCESS READ ONLY SET OPTION wrong 1": "wrong",
	} {
		if _, _, err := server.executeAdminQueryWithParams(nil, command, params); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", command, err)
		}
	}
	if database, err := manager.Get("neo4j"); err != nil || database.ReadOnly() {
		t.Errorf("a command with a wrong option changed the access: %v", err)
	}
}

func TestDatabaseCommandPrivileges(t *testing.T) {
	for command, want := range map[string]string{
		"CREATE DATABASE $name":                      "CREATE DATABASE *",
		"CREATE OR REPLACE DATABASE a":               "CREATE DATABASE *, DROP DATABASE *",
		"CREATE OR REPLACE COMPOSITE DATABASE $name": "CREATE COMPOSITE DATABASE films, DROP COMPOSITE DATABASE films",
		"DROP DATABASE $name CASCADE ALIASES":        "DROP DATABASE films, DROP ALIAS ",
		"STOP DATABASE $name":                        "STOP films",
		"ALTER DATABASE $name SET ACCESS READ ONLY SET TOPOLOGY 1 PRIMARY SET OPTION a 1 SET DEFAULT LANGUAGE CYPHER 5": "SET DATABASE ACCESS films, ALTER DATABASE films, SET DATABASE DEFAULT LANGUAGE films",
		"ALTER DATABASE $missing REMOVE OPTION a": "ALTER DATABASE *",
	} {
		parsed, err := cypher.ParseDatabaseCommand(command)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, requirement := range databaseCommandRequirements(parsed, cypher.Params{"name": "films"}, nil) {
			got = append(got, requirement.Action+" "+requirement.Element)
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%s: %s; want %s", command, strings.Join(got, ", "), want)
		}
	}
}

// clientServer has the databases neo4j and films, the alias movies and the
// composite database all. The function sends a command as a driver does.
func clientServer(t *testing.T) (*Server, func(command string) error) {
	t.Helper()
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	server := NewServerWithManager(manager, "test")
	requester := &connState{connectionID: "bolt-1"}
	send := func(command string) error {
		_, handled, err := server.executeAdminQueryWithParams(requester, command, cypher.Params{"name": "nope"})
		if !handled {
			t.Fatalf("%s: not a command", command)
		}
		return err
	}
	for _, command := range []string{"CREATE DATABASE films", "CREATE ALIAS movies FOR DATABASE films", "CREATE COMPOSITE DATABASE all", "CREATE ALIAS all.films FOR DATABASE films"} {
		if err := send(command); err != nil {
			t.Fatal(err)
		}
	}
	return server, send
}

func TestErrorsOfDatabaseCommands(t *testing.T) {
	const found, notFound, invalid = "Neo.ClientError.Database.ExistingDatabaseFound", "Neo.ClientError.Database.DatabaseNotFound", "Neo.ClientError.General.InvalidArguments"
	server, send := clientServer(t)
	if err := send("CREATE DATABASE garden.flowers"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ command, code, message, cause string }{
		{"CREATE DATABASE films", found, "Failed to create the specified database 'films': Database already exists.", "42N11"},
		{"CREATE DATABASE Films", found, "Failed to create the specified database 'films': Database already exists.", "42N11"},
		{"CREATE DATABASE movies", found, "Failed to create the specified database 'movies': Database name or alias already exists.", "42N11"},
		{"CREATE OR REPLACE DATABASE movies", found, "Failed to create the specified database 'movies': Database name or alias already exists.", "42N11"},
		{"CREATE DATABASE system", found, "Failed to create the specified database 'system': Database already exists.", "42N11"},
		{"CREATE DATABASE all", found, "Failed to create the specified database 'all': Database already exists.", "42N11"},
		{"CREATE COMPOSITE DATABASE all", found, "Failed to create the specified composite database 'all': Database already exists.", "42N11"},
		{"CREATE COMPOSITE DATABASE films", found, "Failed to create the specified composite database 'films': Database already exists.", "42N11"},
		{"CREATE DATABASE `all.more`", found, "Cannot create database 'all.more' because another database 'all' exists with an ambiguous name.", "42N87"},
		{"CREATE COMPOSITE DATABASE garden", found, "Cannot create database 'garden' because another database 'garden.flowers' exists with an ambiguous name.", "42N87"},
		{"DROP DATABASE nope", notFound, "Failed to delete the specified database 'nope': Database does not exist.", "42N00"},
		{"DROP DATABASE movies", notFound, "Failed to delete the specified database 'movies': Database does not exist.", "42N00"},
		{"DROP COMPOSITE DATABASE films", notFound, "Failed to delete the specified composite database 'films': Database does not exist.", "42N00"},
		{"DROP DATABASE system", invalid, "Failed to delete the specified database 'system': The system database cannot be deleted.", ""},
		{"DROP DATABASE films", aliasFound, "Failed to delete the specified database 'films': Database has one or more aliases. Drop the aliases 'all.films', 'movies' before dropping the database.", "42N82"},
		{"DROP DATABASE all", aliasFound, "Failed to delete the specified composite database 'all': Database has one or more aliases. Drop the aliases 'all.films' before dropping the database.", "42N82"},
		{"DROP COMPOSITE DATABASE all", aliasFound, "Failed to delete the specified composite database 'all': Database has one or more aliases. Drop the aliases 'all.films' before dropping the database.", "42N82"},
		{"START DATABASE nope", notFound, "Failed to start the specified database 'nope': Database does not exist.", "42N00"},
		{"STOP DATABASE nope", notFound, "Failed to stop the specified database 'nope': Database does not exist.", "42N00"},
		{"STOP DATABASE system", invalid, "Failed to stop the specified database 'system': The system database cannot be stopped.", ""},
		{"ALTER DATABASE nope SET ACCESS READ ONLY", notFound, "Failed to alter the specified database 'nope': Database does not exist.", "42N00"},
		{"ALTER DATABASE nope SET TOPOLOGY 1 PRIMARY", notFound, "Failed to alter the specified database 'nope': Database does not exist.", "42N00"},
		{"ALTER DATABASE nope SET DEFAULT LANGUAGE CYPHER 5", notFound, "Failed to alter the specified database 'nope': Database does not exist.", "42N00"},
		{"ALTER DATABASE $name REMOVE OPTION a", notFound, "Failed to alter the specified database 'nope': Database does not exist.", "42N51"},
		{"ALTER DATABASE all SET ACCESS READ ONLY", "", "composite", ""},
		{"CREATE DATABASE new OPTIONS {seedURI: '/no/such/file'}", "", "no such file", ""},
	} {
		for _, wait := range []string{"", " NOWAIT", " WAIT"} {
			err := send(test.command + wait)
			if err == nil || !strings.Contains(err.Error(), test.message) {
				t.Errorf("%s%s:\n got %v\nwant %s", test.command, wait, err, test.message)
				continue
			}
			if code := boltErrorCode(err); test.code != "" && code != test.code {
				t.Errorf("%s%s: code %s; want %s", test.command, wait, code, test.code)
			}
			if status := gqlstatus.Of(err); test.cause != "" && (status == nil || status.Code != "42001" || status.Cause == nil || status.Cause.Code != test.cause) {
				t.Errorf("%s%s: status %+v; want the cause %s", test.command, wait, status, test.cause)
			}
		}
	}
	// A failed command leaves nothing behind once the client knows its error.
	result, _, err := server.executeAdminQuery("SHOW DATABASES YIELD name, currentStatus")
	if got := catalogText(result, err); got != "all online, films online, garden.flowers online, neo4j online, system online" {
		t.Errorf("databases: %s", got)
	}
	for _, command := range []string{
		"CREATE DATABASE films IF NOT EXISTS", "CREATE DATABASE movies IF NOT EXISTS", "CREATE COMPOSITE DATABASE all IF NOT EXISTS",
		"DROP DATABASE nope IF EXISTS", "ALTER DATABASE nope IF EXISTS SET ACCESS READ ONLY",
		"CREATE OR REPLACE COMPOSITE DATABASE all", "DROP DATABASE all", "DROP DATABASE films CASCADE ALIASES", "CREATE DATABASE movies", "DROP DATABASE movies",
	} {
		if err := send(command); err != nil {
			t.Errorf("%s: %v", command, err)
		}
	}
}

// A command can depend on one that has not run yet.
func TestDatabaseCommandsAfterPendingOnes(t *testing.T) {
	server, send := clientServer(t)
	release := make(chan struct{})
	if _, err := server.enqueueDatabaseLifecycle("", "", "", "", func() (*cypher.Result, bool, error) {
		<-release
		return &cypher.Result{}, true, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ command, err string }{
		{"CREATE DATABASE new", ""},
		{"CREATE DATABASE new", "Database already exists."},
		{"STOP DATABASE new", ""},
		{"DROP DATABASE new", ""},
		{"DROP DATABASE new", "Database does not exist."},
		{"CREATE DATABASE new", ""},
		{"CREATE DATABASE bad OPTIONS {seedURI: '/no/such/file'}", ""},
	} {
		if err := send(step.command); (err == nil) != (step.err == "") || err != nil && !strings.Contains(err.Error(), step.err) {
			t.Errorf("%s: %v; want %q", step.command, err, step.err)
		}
	}
	close(release)
	server.awaitPendingDatabases("new", "bad")
	result, _, err := server.executeAdminQuery("SHOW DATABASES YIELD name, currentStatus WHERE name IN ['new', 'bad']")
	if got := catalogText(result, err); got != "bad failed, new online" { // nobody else would tell the user
		t.Errorf("databases: %s", got)
	}
}

func catalogText(result *cypher.Result, err error) string {
	if err != nil {
		return err.Error()
	}
	var rows []string
	for _, row := range result.Rows {
		rows = append(rows, strings.TrimSpace(fmt.Sprintln(row...)))
	}
	return strings.Join(rows, ", ")
}
