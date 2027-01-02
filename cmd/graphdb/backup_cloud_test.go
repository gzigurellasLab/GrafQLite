package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cloudstorage/cloudtest"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Archives in cloud storage continue each other as those in a directory do.
func TestBackupToCloudStorage(t *testing.T) {
	storage := &cloudtest.Storage{}
	cloud := httptest.NewServer(storage)
	defer cloud.Close()
	t.Setenv("AWS_ENDPOINT_URL", cloud.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	server := startAlone(t)
	server.run("bolt", "neo4j", `UNWIND range(1, 5000) AS i CREATE (:Film {title: randomUUID()})`)

	workplace := t.TempDir()
	backUp := func(want string, arguments ...string) {
		t.Helper()
		before := len(storage.Objects())
		output, err := gqlCommand(append([]string{"backup", "--from", "localhost:" + server.ports[0], "--user", "neo4j", "--password", "secret-of-all",
			"--to-path", "s3://backups/my films/", "--temp-path", workplace}, arguments...)...).CombinedOutput()
		if want == "" {
			if err != nil || !strings.HasPrefix(string(output), "backup OK: s3://backups/my films/neo4j-20") || len(storage.Objects()) != before+1 {
				t.Fatalf("%q: %v, %s", arguments, err, output)
			}
		} else if err == nil || !strings.Contains(string(output), want) || len(storage.Objects()) != before {
			t.Fatalf("%q: %v, %s", arguments, err, output)
		}
		if left, _ := os.ReadDir(workplace); len(left) != 0 {
			t.Errorf("%d files stay in the temporary directory", len(left))
		}
	}
	backUp("no backup", "--type", "DIFF")
	backUp("")
	server.run("bolt", "neo4j", `CREATE (:Film)`)
	backUp("", "--type", "DIFF")
	server.run("bolt", "neo4j", `CREATE (:Film)`)
	backUp("")
	sizes := map[string]int{}
	smallest := 1 << 30
	for path, data := range storage.Objects() {
		sizes[path], smallest = len(data), min(smallest, len(data))
	}
	if len(sizes) != 3 || smallest > 20_000 {
		t.Errorf("the archives are not differential: %v", sizes)
	}

	run := func(arguments ...string) string {
		t.Helper()
		output, err := gqlCommand(arguments...).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v, %s", arguments, err, output)
		}
		return string(output)
	}
	if got := run("inspect-backup", "s3://backups/my films/"); strings.Count(got, "| s3://backups/my%20films/neo4j-20") != 3 {
		t.Errorf("all:\n%s", got)
	}
	if got := run("inspect-backup", "--latest-backup", "--format=JSON", "s3://backups/my films"); strings.Count(got, `"file": "s3://backups/`) != 1 {
		t.Errorf("the last one:\n%s", got)
	}
	var last string
	for path := range storage.Objects() {
		last = max(last, path)
	}
	if got := run("inspect-backup", "--latest-chain", "s3:/"+last); strings.Count(got, "s3://") != 3 {
		t.Errorf("the chain of %s:\n%s", last, got)
	}
	if got := run("aggregate-backup", "--from-path", "s3:/"+last, "--temp-path", workplace); !strings.Contains(got, "from 3 archives") || len(storage.Objects()) != 1 {
		t.Errorf("one archive in place of three:\n%s", got)
	}
	if left, _ := os.ReadDir(workplace); len(left) != 0 {
		t.Errorf("%d files stay in the temporary directory", len(left))
	}

	restored := filepath.Join(t.TempDir(), "restored.gqlite")
	if output, err := gqlCommand("restore", "--from-path", "s3://backups/my%20films/", "--source-database", "neo4j", restored).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	d, err := db.OpenSingleFile(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck
	if result, err := d.Query(`MATCH (f:Film) RETURN count(f)`); err != nil || result.Rows[0][0] != int64(5002) {
		t.Errorf("%v, %v", result, err)
	}
	storage.Refuse = func(r *http.Request) bool { return r.Method == http.MethodPut }
	backUp("AccessDenied")
	backUp("no bucket", "--to-path", "s3://")
	backUp("unknown protocol", "--to-path", "ftp://backups/films/")
}
