package boltserver

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestRecreateDatabaseFromASeed(t *testing.T) {
	server, send := clientServer(t)
	query := func(database, query string) string {
		t.Helper()
		opened, err := server.manager.Get(database)
		if err != nil {
			t.Fatal(err)
		}
		return catalogText(opened.Query(query))
	}
	command := func(text string) {
		t.Helper()
		if err := send(text); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
	}
	admin := func(query string) (*cypher.Result, error) {
		result, _, err := server.executeAdminQuery(query)
		return result, err
	}
	call := func(name, options string) error {
		return send(`CALL dbms.` + name + `('target', {` + options + `})`)
	}
	archive := filepath.Join(t.TempDir(), "films.gqlb")
	query("films", `CREATE INDEX titles FOR (f:Film) ON (f.title)`)
	query("films", `CREATE (:Film {title: 'Heat'})`)
	films, err := server.manager.Get("films")
	if err != nil {
		t.Fatal(err)
	}
	if err := films.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	command("CREATE DATABASE target WAIT")
	command("CREATE ALIAS cinema FOR DATABASE target")
	query("target", `CREATE (:Old)`)
	id := catalogText(admin("SHOW SERVERS YIELD serverId"))

	// The same data again, which only starts the database.
	command("STOP DATABASE target WAIT")
	if err := call("recreateDatabase", `seedingServers: []`); err != nil {
		t.Fatal(err)
	}
	if got := query("target", `MATCH (n:Old) RETURN count(n)`); got != "1" {
		t.Errorf("%s old nodes", got)
	}
	if err := call("recreateDatabase", `seedingServers: ['`+id+`'], primaries: 1`); err != nil {
		t.Fatal(err)
	}
	// A server that has the data wins over the archive.
	if err := call("recreateDatabase", `seedingServers: [], seedURI: '`+archive+`'`); err != nil {
		t.Fatal(err)
	}
	if got := query("target", `MATCH (n:Old) RETURN count(n)`); got != "1" {
		t.Errorf("%s old nodes", got)
	}

	for options, want := range map[string]string{
		``:                 "'seedingServers' and/or 'seedURI'",
		`clearData: false`: "'seedingServers' and/or 'seedURI'",
		`clearData: 1`:     "'clearData' must be true or false",
		`clearData: true, seedURI: '` + archive + `'`:                "'clearData'",
		`clearData: true, seedingServers: []`:                        "'clearData'",
		`seedURI: '` + archive + `', seedingServers: ['` + id + `']`: "must be empty",
		`seedURI: '/no/such/file.gqlb'`:                              "no such file",
		`seedURI: 'gopher://a/b'`:                                    "no provider",
		`seedURI: '` + archive + `', storeFormat: 'block'`:           "'storeFormat' needs 'clearData'",
		`clearData: true, storeFormat: 'nope'`:                       "'storeFormat'",
		`clearData: true, secondaries: 0`:                            "'secondaries' needs 'primaries'",
		`clearData: true, primaries: 2`:                              "needs 2 servers",
		`clearData: true, primaries: 1, secondaries: 1`:              "needs 1 servers that can have a secondary",
		`clearData: true, primaries: 0`:                              "at least 1",
		`clearData: true, primaries: 'a'`:                            "'primaries' must be a whole number",
		`seedingServers: ['nobody']`:                                 "'nobody' does not exist",
		`seedingServers: 'nobody'`:                                   "'seedingServers' must be a list",
		`clearData: true, nope: 1`:                                   "'nope' is unknown",
	} {
		if err := call("recreateDatabase", options); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("{%s}:\n got %v\nwant %s", options, err, want)
		}
		if got := query("target", `MATCH (n:Old) RETURN count(n)`); got != "1" {
			t.Fatalf("{%s}: %s old nodes", options, got)
		}
	}

	command("STOP DATABASE target WAIT")
	if err := call("cluster.recreateDatabase", `seedURI: 'file://`+archive+`'`); err != nil {
		t.Fatal(err)
	}
	if got := query("target", `MATCH (n) RETURN n.title`); got != "Heat" {
		t.Errorf("films %s", got)
	}
	if got := query("target", `SHOW INDEXES YIELD name WHERE name = 'titles'`); got != "titles" {
		t.Errorf("indexes %s", got)
	}
	if err := send(`CALL dbms.recreateDatabase('cinema', {clearData: true, primaries: 1, secondaries: 0, storeFormat: 'block'})`); err != nil {
		t.Fatal(err)
	}
	if got := query("target", `MATCH (n) RETURN count(n)`); got != "0" {
		t.Errorf("%s nodes", got)
	}
}
