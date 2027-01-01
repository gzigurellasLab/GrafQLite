package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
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
