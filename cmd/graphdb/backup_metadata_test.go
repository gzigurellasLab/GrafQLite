package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// The users and roles of a database come with its archive, and another server
// can take them.
func TestBackupOfUsersAndRoles(t *testing.T) {
	from, to := startAlone(t), startAlone(t)
	for _, command := range []string{
		`CREATE DATABASE films WAIT`,
		`CREATE ROLE critic`, `GRANT ACCESS ON DATABASE films TO critic`, `GRANT MATCH {*} ON GRAPH films TO critic`,
		`DENY READ {secret} ON GRAPH * NODES Film TO critic`, `GRANT ROLE MANAGEMENT ON DBMS TO critic`,
		`CREATE ROLE other`, `GRANT ACCESS ON DATABASE neo4j TO other`,
		`CREATE USER jane SET PASSWORD 'password-of-jane' CHANGE NOT REQUIRED`, `GRANT ROLE critic TO jane`,
		`CREATE USER bob SET PASSWORD 'password-of-bob'`, `GRANT ROLE other TO bob`,
		`CREATE USER max SET PASSWORD 'password-of-max'`, `GRANT ROLE critic TO max`,
	} {
		from.run("bolt", "system", command)
	}
	from.run("bolt", "films", `CREATE (:Film {title: 'Heat', secret: 1})`)
	folder := t.TempDir()
	backUp := func(arguments ...string) (archive, commands string) {
		t.Helper()
		output, err := gqlCommand(append([]string{"backup", "--from", "localhost:" + from.ports[0], "--user", "neo4j", "--password", "secret-of-all",
			"--to-path", folder, "films"}, arguments...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %s", arguments, output)
		}
		_, archive, _ = strings.Cut(strings.TrimSpace(string(output)), "backup OK: ")
		commands, err = storage.ReadCommands(archive)
		if err != nil {
			t.Fatal(err)
		}
		return archive, commands
	}
	empty := (&serverAccess{home: "neo4j", privileges: [][]any{{"GRANT ACCESS ON HOME DATABASE TO `PUBLIC`"}, {"GRANT ACCESS ON DATABASE * TO `reader`"}}}).commands("neo4j", true, true, nil)
	if empty != "" {
		t.Errorf("without users and roles of its own, a server has\n%s", empty)
	}
	_, commands := backUp()
	for text, want := range map[string]bool{
		"CREATE ROLE critic IF NOT EXISTS;": true, "CREATE USER jane IF NOT EXISTS": true, "GRANT ROLE critic TO jane;": true, "TO max;": true,
		"GRANT ACCESS ON DATABASE $database TO `critic`;": true, "ON DBMS": false, "other": false, "bob": false, "films": false, "reader": false, "PUBLIC": false,
	} {
		if strings.Contains(commands, text) != want {
			t.Errorf("%q: %t in\n%s", text, !want, commands)
		}
	}
	for option, want := range map[string][2]bool{"none": {false, false}, "roles": {false, true}, "users": {true, false}} {
		if _, commands := backUp("--include-metadata=" + option); strings.Contains(commands, "CREATE USER") != want[0] || strings.Contains(commands, "CREATE ROLE") != want[1] {
			t.Errorf("%s:\n%s", option, commands)
		}
	}
	if _, commands := backUp("--include-metadata=users=jane"); !strings.Contains(commands, "jane") || strings.Contains(commands, "max") {
		t.Errorf("users=jane:\n%s", commands)
	}
	archive, _ := backUp("--include-metadata", "all")

	restored := filepath.Join(t.TempDir(), "movies.gqlite")
	output, err := gqlCommand("restore", archive, restored).CombinedOutput()
	file := strings.TrimSuffix(restored, ".gqlite") + ".restore_metadata.cypher"
	if err != nil || !strings.Contains(string(output), file) {
		t.Fatalf("%v: %s", err, output)
	}
	script, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	to.run("bolt", "system", `CREATE DATABASE movies OPTIONS {seedURI: '`+archive+`'} WAIT`)
	driver := connect(t, to, "neo4j", "secret-of-all")
	for range 2 { // nothing is there twice
		for command := range strings.SplitSeq(strings.TrimSpace(string(script)), ";\n") {
			if _, err := neo4j.ExecuteQuery(context.Background(), driver, strings.TrimSuffix(command, ";"), map[string]any{"database": "movies"},
				neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase("system")); err != nil {
				t.Errorf("%s: %v", command, err)
			}
		}
	}
	result, err := neo4j.ExecuteQuery(context.Background(), connect(t, to, "jane", "password-of-jane"), `MATCH (f:Film) RETURN f.title + coalesce(f.secret, ' hidden')`, nil,
		neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase("movies"))
	if err != nil || len(result.Records) != 1 || result.Records[0].Values[0] != "Heat hidden" {
		t.Errorf("jane reads %v, %v", result, err)
	}
	for _, wrong := range []string{"some", "roles=critic", "users="} {
		if output, err := gqlCommand("backup", "--from", "localhost:1", "--to-path", folder, "--include-metadata="+wrong).CombinedOutput(); err == nil || !strings.Contains(string(output), "include-metadata") {
			t.Errorf("%s: %s", wrong, output)
		}
	}
}
