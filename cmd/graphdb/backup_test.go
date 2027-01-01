package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// TestBackUpARunningServer makes archives while the server has the databases.
func TestBackUpARunningServer(t *testing.T) {
	server := newTestProcesses(t, 1)[0]
	server.args = []string{"serve-root", server.root, "--port", server.ports[0], "--user", "neo4j", "--password", "secret-of-all", "--reader-user", "ann", "--reader-password", "secret-of-ann"}
	server.start()
	uri, ctx := "bolt://localhost:"+server.ports[0], context.Background()
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.BasicAuth("neo4j", "secret-of-all", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close(ctx) //nolint:errcheck
	for start := time.Now(); driver.VerifyConnectivity(ctx) != nil; time.Sleep(50 * time.Millisecond) {
		if time.Since(start) > 20*time.Second {
			t.Fatal("the server does not answer")
		}
	}
	run := func(database, query string) {
		t.Helper()
		if _, err := neo4j.ExecuteQuery(ctx, driver, query, nil, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase(database)); err != nil {
			t.Fatal(err)
		}
	}
	run("system", `CREATE DATABASE films`)
	run("system", `CREATE DATABASE others`)
	// It needs several messages.
	run("films", `UNWIND range(1, 3000) AS i CREATE (:Film {title: reduce(t = '', x IN range(1, 30) | t + randomUUID())})`)

	backup := func(user, password string, arguments ...string) (string, error) {
		output, err := gqlCommand(append([]string{"backup", "--from", uri, "--user", user, "--password", password}, arguments...)...).CombinedOutput()
		return string(output), err
	}
	directory := filepath.Join(t.TempDir(), "backups")
	if output, err := backup("neo4j", "secret-of-all", "--to-path", directory, "films"); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	archives, _ := filepath.Glob(filepath.Join(directory, "*"))
	if len(archives) != 1 || !strings.HasPrefix(filepath.Base(archives[0]), "films-20") || filepath.Ext(archives[0]) != ".backup" {
		t.Fatalf("archives %q", archives)
	}
	restored := filepath.Join(t.TempDir(), "restored.gqlite")
	if err := db.RestoreArchive(archives[0], restored); err != nil {
		t.Fatal(err)
	}
	films, err := db.OpenSingleFile(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer films.Close() //nolint:errcheck
	if result, err := films.Query(`MATCH (f:Film) RETURN count(f)`); err != nil || result.Rows[0][0] != int64(3000) {
		t.Errorf("%v, %v", result, err)
	}

	all := filepath.Join(t.TempDir(), "all")
	if output, err := backup("neo4j", "secret-of-all", "--to-path", all, "*"); err != nil || strings.Count(output, "backup OK") != 3 {
		t.Errorf("all databases: %v, %s", err, output)
	}
	for _, c := range []struct{ user, password, database, want string }{
		{"neo4j", "secret-of-all", "nobody", "nobody"},
		{"neo4j", "wrong", "films", "nauthorized"},
		{"ann", "secret-of-ann", "films", "Forbidden"},
	} {
		if output, err := backup(c.user, c.password, "--to-path", all, c.database); err == nil || !strings.Contains(output, c.want) {
			t.Errorf("%s of %s: %v, %s", c.database, c.user, err, output)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(all, "*")); len(left) != 3 {
		t.Errorf("files %q", left)
	}
}

func gqlCommand(arguments ...string) *exec.Cmd {
	command := exec.Command(os.Args[0], arguments...)
	command.Env = append(os.Environ(), "GQL_TEST_COMMAND=1")
	return command
}
