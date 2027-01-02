package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

func TestRestoreOptions(t *testing.T) {
	folder := t.TempDir()
	first, second := writeBackups(t, folder, "first", 2), writeBackups(t, folder, "second", 0)
	information, err := storage.ReadBackupInformation(first[2])
	if err != nil {
		t.Fatal(err)
	}
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.Query().Has("list-type") {
			http.ServeFile(w, r, filepath.Join(folder, filepath.Base(r.URL.Path)))
			return
		}
		fmt.Fprint(w, "<ListBucketResult>") //nolint:errcheck
		for _, file := range append(first, second...) {
			fmt.Fprintf(w, "<Contents><Key>%s</Key><LastModified>2027-01-31T10:20:30.000Z</LastModified></Contents>", filepath.Base(file)) //nolint:errcheck
		}
		fmt.Fprint(w, "</ListBucketResult>") //nolint:errcheck
	}))
	defer cloud.Close()
	t.Setenv("AWS_ENDPOINT_URL", cloud.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")

	nodes := func(path string) string {
		t.Helper()
		d, err := db.OpenSingleFile(path)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close() //nolint:errcheck
		result, err := d.Query(`MATCH (n) RETURN count(n)`)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(result.Rows[0][0])
	}
	last := fmt.Sprint(information.HighestTransaction)
	for _, test := range []struct{ arguments, want string }{
		{first[1] + " $to", "2"},
		{"--from-path=" + first[2] + " $to", "3"},
		{"$to --from-path " + folder + " --source-database first", "3"},
		{"--from-path " + first[2] + " --restore-until=" + last + " $to", "2"},
		{"--from-path " + first[2] + " --restore-until=2100-01-01T10:15:30 $to", "3"},
		{"--from-path s3://backups/" + filepath.Base(first[2]) + " $to", "3"},
		{"--from-path s3://backups/ --source-database=second $to", "1"},

		{"--from-path " + folder + " $to", "several databases"},
		{"--from-path " + folder + " --source-database third $to", "third"},
		{"--from-path s3://backups/ $to", "--source-database"},
		{"--from-path " + first[2] + " --restore-until=2001-01-01T10:15:30 $to", "no full backup"},
		{"--from-path " + first[2] + " --restore-until=yesterday $to", "yesterday"},
		{"--from-path " + first[2] + "," + second[0] + " $to", "--to-path-data"},
		{first[2], "needs"},
	} {
		to := filepath.Join(t.TempDir(), "restored.gqlite")
		output, err := gqlCommand(append([]string{"restore"}, strings.Fields(strings.ReplaceAll(test.arguments, "$to", to))...)...).CombinedOutput()
		if len(test.want) > 1 {
			if _, exists := os.Stat(to); err == nil || !strings.Contains(string(output), test.want) || exists == nil {
				t.Errorf("%s: %s", test.arguments, output)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %s", test.arguments, output)
		} else if got := nodes(to); got != test.want {
			t.Errorf("%s: %s nodes, want %s", test.arguments, got, test.want)
		}
		if left, _ := filepath.Glob(filepath.Join(filepath.Dir(to), ".*")); len(left) != 0 {
			t.Errorf("%s: temporary files %q", test.arguments, left)
		}
	}

	// Several databases at once, also in place of others.
	to := t.TempDir()
	run := func(arguments ...string) (string, error) {
		output, err := gqlCommand(append([]string{"restore", "--to-path-data", to}, arguments...)...).CombinedOutput()
		return string(output), err
	}
	if output, err := run("--from-path", first[0]+","+second[0]); err != nil {
		t.Fatal(output)
	}
	if output, err := run("--from-path", first[2]); err == nil || !strings.Contains(output, "--overwrite-destination") {
		t.Errorf("without --overwrite-destination: %s", output)
	}
	if got := nodes(filepath.Join(to, "first.gqlite")); got != "1" {
		t.Errorf("first has %s nodes, want 1", got)
	}
	d, err := db.OpenSingleFile(filepath.Join(to, "first.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if output, err := run("--from-path", first[2], "--overwrite-destination"); err == nil || !strings.Contains(output, "another program") {
		t.Errorf("while a program uses it: %s", output)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	for _, damage := range []bool{false, true} {
		if damage {
			if err := os.WriteFile(filepath.Join(to, "first.gqlite"), []byte("damaged"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if output, err := run("--from-path", first[2], "--overwrite-destination=true"); err != nil {
			t.Fatal(output)
		}
		if got := nodes(filepath.Join(to, "first.gqlite")); got != "3" {
			t.Errorf("first has %s nodes, want 3", got)
		}
	}
	if got := nodes(filepath.Join(to, "second.gqlite")); got != "1" {
		t.Errorf("second has %s nodes, want 1", got)
	}
}
