package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// info describes databases that are offline, and says which ones are in use.
func TestInfo(t *testing.T) {
	server := startAlone(t)
	server.run("bolt", "system", `CREATE DATABASE films WAIT`)
	server.run("bolt", "films", `CREATE ()`)
	server.run("bolt", "films", `CREATE ()`)
	info := func(arguments ...string) string {
		t.Helper()
		output, err := gqlCommand(append([]string{"info"}, arguments...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v, %s", arguments, err, output)
		}
		return string(output)
	}
	if got := info("--from-path", server.root, "films"); got != "Database name:                films\nDatabase in use:              true\n" {
		t.Errorf("a database in use:\n%s", got)
	}
	server.stop()

	want := `Database name:                films
Database in use:              false
Store format version:         single-file-3
Store format introduced in:   0.1.0
Last committed transaction id:2
Store needs recovery:         false
`
	file := filepath.Join(server.root, ".databases", "films.gqlite")
	for _, arguments := range [][]string{{"--from-path", server.root, "f*"}, {"--from-path=" + filepath.Dir(file), "FILMS"}, {file}} {
		if got := info(arguments...); got != want {
			t.Errorf("%q:\n%s", arguments, got)
		}
	}
	if got := info(server.root); !strings.Contains(got, want+"\nDatabase name:                neo4j\n") {
		t.Errorf("all:\n%s", got)
	}

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// A crash cut off the last transaction.
	if err := os.WriteFile(file, data[:len(data)-3], 0o600); err != nil {
		t.Fatal(err)
	}
	var databases []map[string]any
	if err := json.Unmarshal([]byte("["+info("--format=json", file)+"]"), &databases); err != nil {
		t.Fatal(err)
	}
	if got := databases[0]; len(got) != 7 || got["recoveryRequired"] != "true" || got["lastCommittedTransaction"] != "1" || got["storeFormatSuperseded"] != nil || got["inUse"] != "false" {
		t.Errorf("%v", got)
	}
	if after, _ := os.ReadFile(file); len(after) != len(data)-3 {
		t.Error("the command changed the file")
	}
	for _, arguments := range [][]string{{"--from-path", server.root, "other"}, {filepath.Join(server.root, "other.gqlite")}, {"--format=xml", file}, {filepath.Join(server.root, "topology.json")}} {
		if output, err := gqlCommand(append([]string{"info"}, arguments...)...).CombinedOutput(); err == nil {
			t.Errorf("%q: %s", arguments, output)
		}
	}
}
