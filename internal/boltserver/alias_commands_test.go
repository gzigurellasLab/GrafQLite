package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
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
