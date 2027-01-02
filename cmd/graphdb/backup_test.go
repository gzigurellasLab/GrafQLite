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
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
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

// backedUp is a running server whose databases a test backs up.
type backedUp struct {
	t            *testing.T
	from, folder string
}

func (b *backedUp) run(arguments ...string) (string, error) {
	arguments = append([]string{"backup", "--from", b.from, "--user", "neo4j", "--password", "secret-of-all", "--to-path", b.folder}, arguments...)
	output, err := gqlCommand(arguments...).CombinedOutput()
	return string(output), err
}

// want makes a backup and checks which transactions it has.
func (b *backedUp) want(full bool, lowest, highest uint64, arguments ...string) string {
	b.t.Helper()
	before, _ := filepath.Glob(filepath.Join(b.folder, "*.backup"))
	output, err := b.run(arguments...)
	after, _ := filepath.Glob(filepath.Join(b.folder, "*.backup"))
	if err != nil || len(after) != len(before)+1 {
		b.t.Fatalf("%q: %v, %s, %d files after %d", arguments, err, output, len(after), len(before))
	}
	newest := after[len(after)-1]
	information, err := storage.ReadBackupInformation(newest)
	if err != nil {
		b.t.Fatal(err)
	}
	if status, err := os.Stat(newest); err != nil || status.Mode().Perm() != 0o600 {
		b.t.Errorf("others can read the archive: %v, %v", status.Mode(), err)
	}
	if information.Full != full || information.LowestTransaction != lowest || information.HighestTransaction != highest {
		b.t.Errorf("%q: %+v", arguments, information)
	}
	return newest
}

func (b *backedUp) wantNodes(archive string, want int64) {
	b.t.Helper()
	restored := filepath.Join(b.t.TempDir(), "restored.gqlite")
	if output, err := gqlCommand("restore", archive, restored).CombinedOutput(); err != nil {
		b.t.Fatalf("%v: %s", err, output)
	}
	d, err := db.OpenSingleFile(restored)
	if err != nil {
		b.t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck
	if result, err := d.Query(`MATCH (n) RETURN count(n)`); err != nil || result.Rows[0][0] != want {
		b.t.Errorf("%s: %v, %v; want %d", archive, result, err, want)
	}
}

func TestDifferentialBackups(t *testing.T) {
	server := newTestProcesses(t, 1, "dbms.cluster.minimum_initial_system_primaries_count=1")[0]
	server.start()
	b := &backedUp{t: t, from: "localhost:" + server.ports[0], folder: filepath.Join(t.TempDir(), "backups")}
	write := func() {
		t.Helper()
		server.run("bolt", "neo4j", `CREATE ()`)
	}
	server.waitFor("neo4j", `RETURN 1`, int64(1))
	write()
	if output, err := b.run("--type=DIFF"); err == nil || !strings.Contains(output, "no backup") {
		t.Errorf("the first one is a differential one: %v, %s", err, output)
	}
	first := b.want(true, 1, 1)
	write()
	write()
	second := b.want(false, 2, 3)
	b.want(false, 0, 0)
	write()
	b.want(false, 4, 4, "--type=diff")
	if output, err := b.run("--skip-empty-diffs"); err != nil || !strings.Contains(output, "no changes") {
		t.Errorf("%v, %s", err, output)
	}
	b.want(true, 1, 4, "--type=full", "--compress=false")
	write()
	b.want(false, 5, 5)
	write()
	newest := b.want(false, 6, 6, "--prefer-diff-as-parent")
	b.wantNodes(newest, 6)
	b.wantNodes(second, 3)
	b.wantNodes(first, 1)

	// Another server process continues the same backups.
	ends(t, server.stop(), 30*time.Second)
	server.start()
	server.waitFor("neo4j", `RETURN 1`, int64(1))
	write()
	b.wantNodes(b.want(false, 7, 7), 7)

	// Without a full one, there is no chain.
	archives, _ := filepath.Glob(filepath.Join(b.folder, "*.backup"))
	for _, file := range archives {
		if information, err := storage.ReadBackupInformation(file); err != nil || !information.Full {
			continue
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := b.run("--type=DIFF"); err == nil || !strings.Contains(output, "no full backup") {
		t.Errorf("without a full one: %v, %s", err, output)
	}
	b.want(false, 0, 0, "--type=DIFF", "--skip-backup-chain-validation")
	b.want(true, 1, 7)
}

// A backup can continue the one of another server of the cluster, and it does
// without a server that is down.
func TestDifferentialBackupsOfACluster(t *testing.T) {
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3")
	var addresses []string
	for _, server := range servers {
		server.start()
		addresses = append(addresses, "localhost:"+server.ports[0])
	}
	servers[0].waitFor("system", `SHOW DATABASE neo4j YIELD currentPrimariesCount RETURN DISTINCT currentPrimariesCount`, int64(3))
	b := &backedUp{t: t, folder: filepath.Join(t.TempDir(), "backups")}
	var archive string
	for i, address := range addresses {
		servers[0].run("neo4j", "neo4j", `CREATE ()`)
		// The other copies can be late for a moment.
		servers[i].waitFor("neo4j", `MATCH (n) RETURN count(n)`, int64(i+1))
		b.from = address
		number := uint64(i + 1)
		archive = b.want(i == 0, number, number)
	}
	b.wantNodes(archive, 3)
	servers[0].kill()
	b.from = strings.Join(addresses, ",")
	before, _ := filepath.Glob(filepath.Join(b.folder, "*"))
	output, err := b.run()
	after, _ := filepath.Glob(filepath.Join(b.folder, "*"))
	if err == nil || !strings.Contains(output, addresses[0]) || len(after) != len(before)+1 {
		t.Errorf("one server is down: %v, %s, %d files after %d", err, output, len(after), len(before))
	}
}

func gqlCommand(arguments ...string) *exec.Cmd {
	command := exec.Command(os.Args[0], arguments...)
	command.Env = append(os.Environ(), "GQL_TEST_COMMAND=1")
	return command
}
