package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopyCommand(t *testing.T) {
	folder := t.TempDir()
	gql := func(arguments ...string) (string, error) {
		command := gqlCommand(arguments...)
		command.Dir = folder
		output, err := command.CombinedOutput()
		return strings.ReplaceAll(string(output), folder, "FOLDER"), err
	}
	for _, query := range []string{"CREATE (:A {x: 1, y: 2})-[:R {z: 3}]->(:B:C {x: 1}), (:C)", "CREATE INDEX a FOR (n:A) ON (n.x)"} {
		if output, err := gql("query", "a.gqlite", query); err != nil {
			t.Fatal(output)
		}
	}
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{[]string{"a.gqlite", "b.gqlite"}, "copy OK: b.gqlite (3 nodes, 1 relationships, 4 properties)\nThe commands for the indexes and constraints are in b-schema.cypher\n"},
		{[]string{"--copy-schema", "a.gqlite", "c.gqlite", "--ignore-nodes-with-labels=C", "--skip-node-properties=A.y"}, "copy OK: c.gqlite (1 nodes, 0 relationships, 1 properties)\n"},
		{[]string{"a.gqlite", "a.gqlite", "--copy-schema", "--compact-node-store=true", "--force", "--temp-path=."}, "copy OK: a.gqlite (3 nodes, 1 relationships, 4 properties)\n"},
		{[]string{"a", "d", "--from-path-data=.", "--to-path-data", ".", "--copy-schema", "--copy-only-nodes-with-labels", "A", "--copy-only-nodes-with-labels", "B"}, "copy OK: d.gqlite (2 nodes, 1 relationships, 4 properties)\n"},
		{[]string{"a.gqlite", "e.gqlb"}, "copy OK: e.gqlb (3 nodes, 1 relationships, 4 properties)\nThe commands for the indexes and constraints are in e-schema.cypher\n"},
	} {
		if output, err := gql(append([]string{"copy"}, test.arguments...)...); err != nil || output != test.want {
			t.Errorf("%q: got\n%s%v, want\n%s", test.arguments, output, err, test.want)
		}
	}
	if script, err := os.ReadFile(filepath.Join(folder, "b-schema.cypher")); err != nil || !strings.Contains(string(script), "INDEX `a`") {
		t.Errorf("got %s, %v", script, err)
	}
	for _, arguments := range [][]string{{"a.gqlite"}, {"a.gqlite", "b.gqlite"}, {"a.gqlite", "x.gqlite", "--skip-labels=`A"}, {"a.gqlite", "x.gqlite", "--unknown"}, {"a.gqlite", "x.gqlite", "--to-format=sharded"}} {
		if output, err := gql(append([]string{"copy"}, arguments...)...); err == nil {
			t.Errorf("%q: got %s", arguments, output)
		}
	}
}
