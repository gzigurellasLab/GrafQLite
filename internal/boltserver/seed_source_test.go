package boltserver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestSeedsFromOtherPlaces(t *testing.T) {
	server, send := clientServer(t)
	archive := filepath.Join(t.TempDir(), "seed.gqlb")
	films, err := server.manager.Get("films")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := films.Query(`CREATE (:Film {title: 'Heat'})`); err != nil {
		t.Fatal(err)
	}
	if err := films.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path+" "+r.Header.Get("Authorization"))
		if !strings.HasSuffix(r.URL.Path, "/films.backup") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(content)
	}))
	defer storage.Close()
	t.Setenv("AWS_ENDPOINT_URL", storage.URL)
	create := func(version, options string) {
		t.Helper()
		asked = nil
		if err := send("CYPHER " + version + " CREATE DATABASE new OPTIONS {" + options + "} WAIT"); err != nil {
			t.Errorf("%s: %v", options, err)
			return
		}
		created, err := server.manager.Get("new")
		if err != nil {
			t.Fatal(err)
		}
		if got := catalogText(created.Query(`MATCH (f:Film {title: 'Heat'}) RETURN count(f)`)); got != "1" {
			t.Errorf("%s: %s films", options, got)
		}
		if err := send("DROP DATABASE new WAIT"); err != nil {
			t.Fatal(err)
		}
	}
	fail := func(options, want string) {
		t.Helper()
		err := send("CYPHER 25 CREATE DATABASE new OPTIONS {" + options + "} WAIT")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\n got %v\nwant %s", options, err, want)
		}
		if server.manager.Exists("new") {
			t.Fatalf("%s: the database exists", options)
		}
	}

	create("5", `existingData: 'use', seedURI: 's3://bands/films.backup', seedConfig: 'region=eu-west-1', seedCredentials: 'KEY;secret'`)
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "/bands/films.backup ") || !strings.Contains(asked[0], "Credential=KEY/") || !strings.Contains(asked[0], "/eu-west-1/s3/") {
		t.Errorf("asked %q", asked)
	}
	fail(`seedURI: 's3://bands/nothing.backup'`, "404")

	setProviders := func(names string) {
		t.Helper()
		if err := cypher.SetAtStartup("dbms.databases.seed_from_uri_providers=" + names); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := cypher.SettingAtStartup("dbms.databases.seed_from_uri_providers")
	defer setProviders(before)
	setProviders("")
	fail(`seedURI: '`+archive+`'`, "does not have FileSeedProvider")
	setProviders("URLConnectionSeedProvider,ServerSeedProvider")
	create("25", `seedURI: '`+storage.URL+`/films.backup'`)
	fail(`seedURI: '`+storage.URL+`/nothing.backup'`, "404")
	fail(`seedURI: '`+archive+`'`, "does not have FileSeedProvider")
	fail(`seedURI: 's3://bands/films.backup'`, "does not have CloudSeedProvider")

	// The seeds directory of a server.
	result, _, err := server.executeAdminQuery("SHOW SERVERS YIELD serverId")
	id := catalogText(result, err)
	seeds := filepath.Join(server.manager.Root(), "seeds")
	if err := os.Mkdir(seeds, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{"new-2026-01-02T00-00-00.backup": 1, "new-2026-01-01T00-00-00.backup": 2, "new.backup": 3, "new-films-2027.backup": 0, "old.gqlb": 0} {
		data := content
		if age == 2 || age == 3 || name == "new-films-2027.backup" {
			data = []byte("not the newest archive")
		}
		path := filepath.Join(seeds, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now.Add(-age*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	create("25", `seedURI: 'server://`+id+`/old.gqlb'`)
	create("25", `seedURI: 'server://`+id+`/'`)
	create("25", `seedURI: 'server://`+id+`', seedSourceDatabase: 'old'`)
	fail(`seedURI: 'server://`+id+`', seedSourceDatabase: 'nothing'`, "no archive of database nothing")
	fail(`seedURI: 'server://`+id+`/../auth.json'`, "does not end with")
	if err := os.Symlink(archive, filepath.Join(seeds, "link.backup")); err != nil {
		t.Fatal(err)
	}
	fail(`seedURI: 'server://`+id+`/link.backup'`, "escapes")
	fail(`seedURI: 'server://nobody/old.gqlb'`, "does not exist")

	if left, _ := filepath.Glob(filepath.Join(server.manager.Root(), ".seed-*")); len(left) != 0 {
		t.Errorf("files left: %v", left)
	}
}
