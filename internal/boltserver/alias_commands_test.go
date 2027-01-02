package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func aliasServer(t *testing.T) (*Server, func(query string, params cypher.Params) error) {
	t.Helper()
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	for _, name := range []string{"movies", "other"} {
		if err := manager.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	server := NewServerWithManager(manager, "test")
	return server, func(query string, params cypher.Params) error {
		_, handled, err := server.executeAdminQueryWithParams(nil, query, params)
		if err == nil && !handled {
			err = fmt.Errorf("not an alias command")
		}
		return err
	}
}

func aliasRow(server *Server, name string) map[string]any {
	aliases := server.manager.ShowAliases()
	for _, row := range aliases.Rows {
		if row[0] == name {
			values := map[string]any{}
			for i, column := range aliases.Columns {
				values[column] = row[i]
			}
			return values
		}
	}
	return nil
}

func TestCreateAliasIfNotExists(t *testing.T) {
	server, run := aliasServer(t)
	for _, query := range []string{
		"CREATE ALIAS films IF NOT EXISTS FOR DATABASE movies",
		"CREATE ALIAS films IF NOT EXISTS FOR DATABASE other",
		"CREATE ALIAS films IF NOT EXISTS FOR DATABASE other AT 'bolt+s://localhost:1' USER u PASSWORD 'password'",
	} {
		if err := run(query, nil); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	if got := aliasRow(server, "films")["database"]; got != "movies" {
		t.Errorf("films is an alias of %v", got)
	}
	if err := run("CREATE OR REPLACE ALIAS films IF NOT EXISTS FOR DATABASE other", nil); err == nil {
		t.Error("OR REPLACE and IF NOT EXISTS were accepted together")
	}
}

func TestAliasCommandsReadParameters(t *testing.T) {
	server, run := aliasServer(t)
	params := cypher.Params{"alias": "films", "target": "movies", "other": "other", "url": "bolt+s://localhost:1", "user": "ann", "password": "password", "year": int64(1999)}
	steps := []struct{ query, alias, column, want string }{
		{"CREATE ALIAS $alias FOR DATABASE $target PROPERTIES {year: $year}", "films", "properties", "map[year:1999]"},
		{"ALTER ALIAS $alias SET DATABASE TARGET $other", "films", "database", "other"},
		{"CREATE OR REPLACE ALIAS $alias FOR DATABASE $target AT $url USER $user PASSWORD $password", "films", "user", "ann"},
		{"ALTER ALIAS $alias SET DATABASE PROPERTIES {year: $year + 1}", "films", "properties", "map[year:2000]"},
	}
	for _, step := range steps {
		if err := run(step.query, params); err != nil {
			t.Fatalf("%s: %v", step.query, err)
		}
		if got := fmt.Sprint(aliasRow(server, step.alias)[step.column]); got != step.want {
			t.Errorf("%s: %s is %s, want %s", step.query, step.column, got, step.want)
		}
	}
	if err := run("DROP ALIAS $alias FOR DATABASE", params); err != nil || aliasRow(server, "films") != nil {
		t.Errorf("the alias is not dropped: %v", err)
	}
	if code := boltErrorCode(run("DROP ALIAS $missing FOR DATABASE", params)); code != "Neo.ClientError.Statement.ParameterMissing" {
		t.Errorf("code %s", code)
	}
	if code := boltErrorCode(run("DROP ALIAS $year FOR DATABASE", params)); code != "Neo.ClientError.Statement.TypeError" {
		t.Errorf("code %s", code)
	}
}

func TestRemoteAliasOptions(t *testing.T) {
	server, run := aliasServer(t)
	create := `CREATE ALIAS scripts FOR DATABASE scripts AT "neo4j+s://location:7687" USER alice PASSWORD "pass'word"
		DRIVER { connection_timeout: duration({seconds: 5}), logging_level: 'info' } DEFAULT LANGUAGE CYPHER 25 PROPERTIES {a: '}'}`
	if err := run(create, nil); err != nil {
		t.Fatal(err)
	}
	row := aliasRow(server, "scripts")
	if row["defaultLanguage"] != "CYPHER 25" || fmt.Sprint(row["properties"]) != "map[a:}]" {
		t.Errorf("%v", row)
	}
	for _, query := range []string{
		"CREATE ALIAS x FOR DATABASE movies DEFAULT LANGUAGE CYPHER 25",
		"CREATE ALIAS x FOR DATABASE movies DRIVER {}",
		"CREATE ALIAS x FOR DATABASE movies AT 'bolt+s://localhost:1' USER a",
		"CREATE ALIAS x FOR DATABASE movies AT 'bolt+s://localhost:1' USER a PASSWORD 'password' DEFAULT LANGUAGE CYPHER 7",
		"ALTER ALIAS scripts SET DATABASE",
		"DROP ALIAS scripts FOR DATABASE movies",
	} {
		if run(query, nil) == nil {
			t.Errorf("%s was accepted", query)
		}
	}
}

func TestAliasThatCannotForwardTokens(t *testing.T) {
	server, _ := aliasServer(t)
	run := outcomes(server, nil)
	const create = "CREATE OR REPLACE ALIAS oidc FOR DATABASE x AT 'neo4j+s://host:7687' "
	const note = "01N74 OIDC credential forwarding is not enabled. Use setting 'dbms.security.allow_oidc_credential_forwarding_enabled' to enable OIDC credential forwarding."
	for _, test := range [][2]string{
		{create + "OIDC CREDENTIAL FORWARDING", note},
		{create + "USER ann PASSWORD 'password'", ""},
		{"ALTER ALIAS oidc SET DATABASE TARGET y", ""},
	} {
		if got := run(test[0]); got != test[1] {
			t.Errorf("%s:\n got %s\nwant %s", test[0], got, test[1])
		}
	}
	if err := cypher.SetAtStartup(cypher.TokenForwardingSetting + "=true"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cypher.SetAtStartup(cypher.TokenForwardingSetting + "=false") }()
	if got := run(create + "OIDC CREDENTIAL FORWARDING"); got != "" {
		t.Errorf("allowed: %s", got)
	}
}

func TestShowAliases(t *testing.T) {
	server, run := aliasServer(t)
	for _, query := range []string{
		"CREATE COMPOSITE DATABASE garden",
		"CREATE ALIAS `garden.red flowers` FOR DATABASE movies",
		"CREATE ALIAS `a-b` FOR DATABASE other PROPERTIES {x: 1}",
		"CREATE ALIAS stored FOR DATABASE x AT 'neo4j+s://host:7687' USER ann PASSWORD 'password' DEFAULT LANGUAGE CYPHER 25",
		"CREATE ALIAS oidc FOR DATABASE x AT 'neo4j+s://host:7687' OIDC CREDENTIAL FORWARDING",
	} {
		if err := run(query, nil); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	all := "[[a-b <nil> other local <nil> <nil> <nil>]" +
		" [garden.red flowers garden movies local <nil> <nil> <nil>]" +
		" [oidc <nil> x remote neo4j+s://host:7687 OIDC CREDENTIAL FORWARDING <nil>]" +
		" [stored <nil> x remote neo4j+s://host:7687 STORED NATIVE CREDENTIALS ann]]"
	for query, want := range map[string]string{
		"SHOW ALIASES FOR DATABASE":                                       all,
		"SHOW ALIAS FOR DATABASES;":                                       all,
		"SHOW ALIASES":                                                    all,
		"SHOW ALIAS `A-b` FOR DATABASE":                                   "[[a-b <nil> other local <nil> <nil> <nil>]]",
		"SHOW ALIAS $name FOR DATABASE YIELD name, composite":             "[[garden.red flowers garden]]",
		"SHOW ALIASES FOR DATABASE WHERE composite = 'garden'":            "[[garden.red flowers garden movies local <nil> <nil> <nil>]]",
		"SHOW ALIAS `a-b` FOR DATABASE YIELD name, properties":            "[[a-b map[x:1]]]",
		"SHOW ALIAS stored FOR DATABASE\nYIELD *\nRETURN defaultLanguage": "[[CYPHER 25]]",
		"SHOW ALIAS missing FOR DATABASE":                                 "[]",
	} {
		result, _, err := server.executeAdminQueryWithParams(nil, query, cypher.Params{"name": "garden.red flowers"})
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: %s\nwant %s", query, got, want)
		}
	}
	for _, query := range []string{"SHOW ALIASES FOR DATABASE WHERE properties.x = 1", "SHOW ALIAS a FOR DATABASE b"} {
		if run(query, nil) == nil {
			t.Errorf("%s was accepted", query)
		}
	}
}

func TestErrorsOfAliasCommands(t *testing.T) {
	const aliasFound, notFound, invalid = "Neo.ClientError.Database.ExistingAliasFound", "Neo.ClientError.Database.DatabaseNotFound", "Neo.ClientError.General.InvalidArguments"
	server, run := aliasServer(t)
	params := cypher.Params{"name": "nope"}
	for _, command := range []string{"CREATE COMPOSITE DATABASE garden", "CREATE ALIAS films FOR DATABASE movies", "CREATE ALIAS garden.flowers FOR DATABASE movies",
		"STOP DATABASE other", "CREATE ALIAS stopped FOR DATABASE other", "CREATE ALIAS garden.stopped FOR DATABASE other", "CREATE OR REPLACE ALIAS stopped FOR DATABASE other"} {
		if err := run(command, nil); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	const remote = " FOR DATABASE x AT 'bolt://localhost:1' USER a PASSWORD 'b' DRIVER {ssl_enforced: false}"
	for _, test := range []struct{ command, code, message, cause string }{
		{"CREATE ALIAS films FOR DATABASE movies", aliasFound, "Failed to create the specified database alias 'films': Database name or alias already exists.", "42N11"},
		{"CREATE ALIAS films" + remote, aliasFound, "Failed to create the specified database alias 'films': Database name or alias already exists.", "42N11"},
		{"CREATE ALIAS garden.flowers FOR DATABASE movies", aliasFound, "Failed to create the specified database alias 'garden.flowers': Database name or alias already exists.", "42N11"},
		{"CREATE ALIAS movies FOR DATABASE neo4j", aliasFound, "Failed to create the specified database alias 'movies': Database name or alias already exists.", "42N11"},
		{"CREATE OR REPLACE ALIAS movies FOR DATABASE neo4j", aliasFound, "Failed to create the specified database alias 'movies': Database name or alias already exists.", "42N11"},
		{"CREATE ALIAS other FOR DATABASE neo4j", aliasFound, "Failed to create the specified database alias 'other': Database name or alias already exists.", "42N11"},
		{"CREATE ALIAS other" + remote, aliasFound, "Failed to create the specified database alias 'other': Database name or alias already exists.", "42N11"},
		{"CREATE ALIAS system FOR DATABASE neo4j", aliasFound, "Failed to create the specified database alias 'system': Database name or alias already exists.", "42N11"},
		{"CREATE ALIAS yard FOR DATABASE garden", invalid, "Failed to create the specified database alias 'yard': Database 'garden' is composite.", ""},
		{"CREATE ALIAS yard FOR DATABASE Nope", notFound, "Failed to create the specified database alias 'yard': Database 'nope' does not exist.", "42N00"},
		{"CREATE ALIAS yard FOR DATABASE $name", notFound, "Failed to create the specified database alias 'yard': Database 'nope' does not exist.", "42N51"},
		{"CREATE ALIAS yard FOR DATABASE films", notFound, "Failed to create the specified database alias 'yard': Database 'films' does not exist.", "42N00"},
		{"DROP ALIAS nope FOR DATABASE", notFound, "Failed to delete the specified database alias 'nope': Database alias does not exist.", "42N00"},
		{"DROP ALIAS movies FOR DATABASE", notFound, "Failed to delete the specified database alias 'movies': Database alias does not exist.", "42N00"},
		{"ALTER ALIAS $name SET DATABASE TARGET movies", notFound, "Failed to alter the specified database alias 'nope': Database alias does not exist.", "42N51"},
		{"ALTER ALIAS films SET DATABASE TARGET nope", notFound, "Failed to alter the specified database alias 'films': Database 'nope' does not exist.", "42N00"},
		{"ALTER ALIAS films SET DATABASE TARGET garden", invalid, "Failed to alter the specified database alias 'films': Database 'garden' is composite.", ""},
	} {
		err := run(test.command, params)
		if err == nil || !strings.Contains(err.Error(), test.message) {
			t.Errorf("%s:\n got %v\nwant %s", test.command, err, test.message)
			continue
		}
		if code := boltErrorCode(err); code != test.code {
			t.Errorf("%s: code %s; want %s", test.command, code, test.code)
		}
		if status := gqlstatus.Of(err); test.cause != "" && (status == nil || status.Cause == nil || status.Cause.Code != test.cause) {
			t.Errorf("%s: status %+v; want the cause %s", test.command, status, test.cause)
		}
	}
	for _, command := range []string{"CREATE ALIAS films IF NOT EXISTS FOR DATABASE nope", "DROP ALIAS nope IF EXISTS FOR DATABASE", "ALTER ALIAS nope IF EXISTS SET DATABASE TARGET movies", "ALTER ALIAS stopped SET DATABASE TARGET movies", "ALTER ALIAS garden.stopped SET DATABASE TARGET other"} {
		if err := run(command, nil); err != nil {
			t.Errorf("%s: %v", command, err)
		}
	}
	if row := aliasRow(server, "films"); row["database"] != "movies" {
		t.Errorf("films: %v", row)
	}
}
