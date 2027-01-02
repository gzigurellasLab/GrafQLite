package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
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

func TestCopyFromAndIntoBackups(t *testing.T) {
	folder := t.TempDir()
	gql := func(arguments ...string) (string, error) {
		command := gqlCommand(arguments...)
		command.Dir = folder
		output, err := command.CombinedOutput()
		return string(output), err
	}
	if output, err := gql("query", "people.gqlite", "CREATE (:A {x: 1})-[:R]->(:B)"); err != nil {
		t.Fatal(output)
	}
	intoBackup := []string{"--target-format=backup", "--target-location=archives", "--copy-schema"}
	for _, test := range []struct {
		arguments []string
		want      string
	}{
		{append([]string{"copy", "people.gqlite", "people.gqlite", "--compress"}, intoBackup...), ".backup (2 nodes, 1 relationships, 1 properties)\n"},
		{append([]string{"copy", "people.gqlite", "others", "--ignore-nodes-with-labels=B"}, intoBackup...), ".backup (1 nodes, 0 relationships, 1 properties)\n"},
		{[]string{"copy", "people", "again.gqlite", "--source-format=backup", "--source-location=archives", "--copy-schema"}, "again.gqlite (2 nodes, 1 relationships, 1 properties)\n"},
		{append([]string{"copy", "others", "third", "--source-format=backup", "--source-location=archives", "--temp-path=."}, intoBackup...), ".backup (1 nodes, 0 relationships, 1 properties)\n"},
	} {
		if output, err := gql(test.arguments...); err != nil || !strings.HasPrefix(output, "copy OK: ") || !strings.HasSuffix(output, test.want) {
			t.Fatalf("%q: got %s%v, want %s", test.arguments, output, err, test.want)
		}
	}
	archives, _, err := storage.BackupsIn(filepath.Join(folder, "archives"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, archive := range archives {
		names = append(names, archive.Database)
		if archive.Compressed != (archive.Database == "people") {
			t.Errorf("%s: compressed is %t", archive.Path, archive.Compressed)
		}
	}
	slices.Sort(names)
	if got := strings.Join(names, " "); got != "others people third" {
		t.Errorf("there are archives of %s", got)
	}
	for _, directory := range []string{".", "archives"} {
		left, _ := filepath.Glob(filepath.Join(folder, directory, ".*-*"))
		if len(left) != 0 {
			t.Errorf("temporary files are left: %q", left)
		}
	}
	for want, arguments := range map[string][]string{
		"--source-format=backup needs --source-location":        {"--source-format=backup"},
		"--source-location is only with --source-format=backup": {"--source-location=archives"},
		"--target-format=backup needs --target-location":        {"--target-format=backup"},
		"--target-format: the format is database or backup":     {"--target-format=tape"},
		"nobody": {"--source-format=backup", "--source-location=archives"},
	} {
		if output, err := gql(append([]string{"copy", "nobody", "x.gqlite"}, arguments...)...); err == nil || !strings.Contains(output, want) {
			t.Errorf("%q: got %s, want %s", arguments, output, want)
		}
	}
}
