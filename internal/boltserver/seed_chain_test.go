package boltserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// A differential archive needs others, which the server finds beside it.
func TestSeedsFromChains(t *testing.T) {
	server, send := clientServer(t)
	films, err := server.manager.Get("films")
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	var parent *storage.BackupInformation
	var names []string
	var positions []uint64
	var times []time.Time
	backUp := func(name string, full bool) {
		t.Helper()
		if _, err := films.Query(`CREATE (:Film)`); err != nil {
			t.Fatal(err)
		}
		if full {
			parent = nil
		}
		archive, err := films.OnlineBackup(true, parent)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		information, err := storage.ReadBackupInformation(path)
		if err != nil {
			t.Fatal(err)
		}
		parent = &information
		names, positions, times = append(names, name), append(positions, information.HighestTransaction), append(times, information.Time)
		time.Sleep(2 * time.Millisecond)
	}
	backUp("films-2026-12-31T10-00-00.backup", true)
	backUp("films-2027-01-01T10-00-00.backup", true)
	backUp("films-2027-01-02T10-00-00.backup", false)
	backUp("films-2027-01-03T10-00-00.backup", false)
	if err := os.WriteFile(filepath.Join(folder, "other-2027-01-02T10-00-00.backup"), []byte("of another database"), 0o600); err != nil {
		t.Fatal(err)
	}

	var asked []string
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.Query().Has("list-type") {
			asked = append(asked, filepath.Base(r.URL.Path))
			http.ServeFile(w, r, filepath.Join(folder, filepath.Base(r.URL.Path)))
			return
		}
		if prefix := r.URL.Query().Get("prefix"); prefix != "daily/" {
			t.Errorf("prefix %q", prefix)
		}
		entries, err := os.ReadDir(folder)
		if err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, "<ListBucketResult>") //nolint:errcheck
		for i, entry := range entries {
			fmt.Fprintf(w, "<Contents><Key>daily/%s</Key><LastModified>2027-01-31T10:20:%02d.000Z</LastModified></Contents>", entry.Name(), i) //nolint:errcheck
		}
		fmt.Fprint(w, "</ListBucketResult>") //nolint:errcheck
	}))
	defer cloud.Close()
	t.Setenv("AWS_ENDPOINT_URL", cloud.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	seeds := filepath.Join(server.manager.Root(), "seeds")
	if err := os.Mkdir(seeds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(seeds, "daily"), os.DirFS(folder)); err != nil {
		t.Fatal(err)
	}
	result, _, err := server.executeAdminQuery("SHOW SERVERS YIELD serverId")
	id := catalogText(result, err)

	films.Query(`CREATE (:Film)`) //nolint:errcheck
	for _, place := range []string{"s3://backups/daily/", "server://" + id + "/daily/", folder + "/"} {
		for _, test := range []struct {
			options, want string
		}{
			{`seedURI: $3`, "4"},
			{`seedURI: $2`, "3"},
			{`seedURI: $1`, "2"},
			{`seedURI: $folder, seedSourceDatabase: 'films'`, "4"},
			{fmt.Sprintf(`seedURI: $3, seedRestoreUntil: %d`, positions[3]), "3"},
			{fmt.Sprintf(`seedURI: $3, seedRestoreUntil: %d`, positions[2]), "2"},
			{fmt.Sprintf(`seedURI: $3, seedRestoreUntil: datetime('%s')`, times[2].UTC().Format(time.RFC3339Nano)), "3"},
			{fmt.Sprintf(`seedURI: $3, seedRestoreUntil: %d`, positions[3]+5), "4"},
			{fmt.Sprintf(`seedURI: $3, seedRestoreUntil: %d`, positions[0]), "no full backup"},
		} {
			if place == folder+"/" && strings.Contains(test.options, "$folder") {
				continue
			}
			options := strings.ReplaceAll(test.options, "$folder", "'"+place+"'")
			for i, name := range names {
				options = strings.ReplaceAll(options, fmt.Sprintf("$%d", i), "'"+place+name+"'")
			}
			asked = nil
			err := send("CYPHER 25 CREATE DATABASE new OPTIONS {" + options + "} WAIT")
			if len(test.want) > 1 {
				if err == nil || !strings.Contains(err.Error(), test.want) || server.manager.Exists("new") {
					t.Errorf("%s: %v", options, err)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: %v", options, err)
				continue
			}
			created, err := server.manager.Get("new")
			if err != nil {
				t.Fatal(err)
			}
			if got := catalogText(created.Query(`MATCH (f:Film) RETURN count(f)`)); got != test.want {
				t.Errorf("%s: %s films, want %s", options, got, test.want)
			}
			if slices.Contains(asked, names[0]) && !strings.Contains(options, "seedRestoreUntil") {
				t.Errorf("%s: read %q", options, asked)
			}
			if err := send("DROP DATABASE new WAIT"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if left, _ := filepath.Glob(filepath.Join(server.manager.Root(), ".seed-*")); len(left) != 0 {
		t.Errorf("temporary files: %q", left)
	}
	if err := os.Remove(filepath.Join(seeds, "daily", names[2])); err != nil {
		t.Fatal(err)
	}
	if err := send("CREATE DATABASE new OPTIONS {seedURI: 'server://" + id + "/daily/" + names[3] + "'} WAIT"); err == nil || !strings.Contains(err.Error(), "not complete") {
		t.Errorf("without a part of the chain: %v", err)
	}
}
