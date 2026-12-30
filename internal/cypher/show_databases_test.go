package cypher

import (
	"errors"
	"testing"
)

// The commands were accepted or rejected alike by Neo4j 5.26.31 and 2026.11.
func TestParseShowDatabases(t *testing.T) {
	const columns = "`name`, `type`, `aliases`, `access`, `address`, `role`, `writer`, `requestedStatus`, `currentStatus`, `statusMessage`, `default`, `home`, `constituents`"
	for command, want := range map[string]ShowDatabasesCommand{
		"SHOW DATABASES":                                {},
		"show  database;":                               {},
		"SHOW DATABASE neo4j":                           {Name: "neo4j"},
		"SHOW DATABASES neo4j":                          {Name: "neo4j"},
		"SHOW DATABASE `neo4j` YIELD name":              {Name: "neo4j", Yield: "name"},
		"SHOW DATABASE a.b":                             {Name: "a.b"},
		"SHOW DATABASE `a.b`":                           {Name: "a.b"},
		"SHOW DATABASE yield":                           {Name: "yield"},
		"SHOW DATABASES YIELD":                          {Name: "YIELD"},
		"SHOW DATABASE yield YIELD name":                {Name: "yield", Yield: "name"},
		"SHOW DATABASE $d":                              {Parameter: "d"},
		"SHOW DATABASE $d YIELD name RETURN name":       {Parameter: "d", Yield: "name RETURN name"},
		"SHOW DATABASES WHERE name = 'neo4j'":           {Yield: columns + " WHERE (name = 'neo4j'\n)"},
		"SHOW DEFAULT DATABASE":                         {Scope: "DEFAULT"},
		"SHOW /* home */ HOME DATABASE YIELD name AS n": {Scope: "HOME", Yield: "name AS n"},
	} {
		got, ok, err := ParseShowDatabases(command)
		if err != nil || !ok || got != want {
			t.Errorf("%s = %+v, %v, %v; want %+v", command, got, ok, err, want)
		}
	}
	for _, command := range []string{
		"SHOW DATABASE neo4j system", "SHOW DATABASE 'neo4j'", "SHOW DEFAULT DATABASES", "SHOW HOME DATABASES", "SHOW DEFAULT DATABASE neo4j",
	} {
		var syntax *SyntaxError
		if _, ok, err := ParseShowDatabases(command); !ok || !errors.As(err, &syntax) {
			t.Errorf("%s: %v, %v; want a SyntaxError", command, ok, err)
		}
	}
	for _, command := range []string{"SHOW ALIASES FOR DATABASE", "SHOW ALL DATABASES", "RETURN 1", "SHOW HOME", "SHOW"} {
		if _, ok, err := ParseShowDatabases(command); ok || err != nil {
			t.Errorf("%s: %v, %v; want another command", command, ok, err)
		}
	}
}
