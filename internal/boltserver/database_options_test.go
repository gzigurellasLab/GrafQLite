package boltserver

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestOptionsOfNewDatabases(t *testing.T) {
	server, send := clientServer(t)
	archive := filepath.Join(t.TempDir(), "seed.gqlb")
	films, err := server.manager.Get("films")
	if err != nil {
		t.Fatal(err)
	}
	if err := films.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	const failed = "Failed to create the specified database 'new': "
	for _, test := range []struct{ options, message5, message25 string }{
		{"{}", "", ""},
		{"{storeFormat: 'block'}", "", ""},
		{"{STOREFORMAT: 'Aligned'}", "", ""},
		{"{storeFormat: 'nope'}", "'storeFormat' must be 'aligned'", "'storeFormat' must be 'aligned'"},
		{"{storeFormat: 5}", "'storeFormat' must be a text", "'storeFormat' must be a text"},
		{"{storeFormat: 'block', storeformat: 'block'}", "given twice", "given twice"},
		{"{existingData: 'use', seedURI: $seed}", "", ""},
		{"{seedURI: $seed, seedConfig: 'region=eu-west-1'}", "", ""},
		{"{seedURI: $seed, seedCredentials: 'a;b'}", "", "'seedCredentials' is not part of Cypher 25"},
		{"{existingData: 'use'}", "'existingData' needs 'seedURI'", ""},
		{"{existingData: 'drop', seedURI: $seed}", "'existingData' must be 'use'", "'existingData' must be 'use'"},
		{"{seedConfig: 'region=eu-west-1'}", "'seedConfig' needs 'seedURI'", "'seedConfig' needs 'seedURI'"},
		{"{seedURI: 'gopher://bucket/a.backup'}", "no provider reads", "no provider reads"},
		{"{seedURI: 'http://127.0.0.1/a.backup'}", "does not have URLConnectionSeedProvider", "does not have URLConnectionSeedProvider"},
		{"{seedURI: 's3://bucket'}", "no object", "no object"},
		{"{seedURI: 's3://bucket/a.backup', seedCredentials: 'a'}", "a key and a secret", "not part of Cypher 25"},
		{"{seedURI: 'file://elsewhere/a.backup'}", "must name a local file", "must name a local file"},
		{"{seedURI: 'server:///a.backup'}", "names no server", "names no server"},
		{"{seedURI: $seed, seedSourceDatabase: 'films'}", "needs Cypher 25", "needs a folder"},
		{"{seedURI: $seed, seedRestoreUntil: 0}", "must be a datetime", "must be a datetime"},
		{"{seedURI: $seed, seedRestoreUntil: '2027-01-01'}", "must be a datetime", "must be a datetime"},
		{"{seedRestoreUntil: 5}", "'seedRestoreUntil' needs 'seedURI'", "'seedRestoreUntil' needs 'seedURI'"},
		{"{existingDataSeedServer: 'a'}", "needs a cluster", "needs a cluster"},
		{"{txLogEnrichment: 'nope'}", "txLogEnrichment must be FULL", "txLogEnrichment must be FULL"},
		{"{nope: 1}", "'nope' is unknown", "'nope' is unknown"},
	} {
		for version, want := range map[string]string{"5": test.message5, "25": test.message25} {
			options := strings.ReplaceAll(test.options, "$seed", fmt.Sprintf("%q", archive))
			err := send("CYPHER " + version + " CREATE DATABASE new OPTIONS " + options + " WAIT")
			if want == "" {
				if err != nil {
					t.Errorf("CYPHER %s %s: %v", version, test.options, err)
					continue
				}
				result, _, err := server.executeAdminQuery("SHOW DATABASE new YIELD options")
				if got := catalogText(result, err); got != "map[]" {
					t.Errorf("CYPHER %s %s: stored options %s", version, test.options, got)
				}
				if err := send("DROP DATABASE new WAIT"); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), failed) || !strings.Contains(err.Error(), want) {
				t.Errorf("CYPHER %s %s:\n got %v\nwant %s", version, test.options, err, want)
				continue
			}
			if code := boltErrorCode(err); code != "Neo.ClientError.Statement.ArgumentError" {
				t.Errorf("CYPHER %s %s: code %s", version, test.options, code)
			}
			if server.manager.Exists("new") {
				t.Fatalf("CYPHER %s %s: the database exists", version, test.options)
			}
		}
	}
}
