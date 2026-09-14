package db

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenSingleFilePersistsCypherAndSchemaMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "embedded.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (n:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE INDEX person_name FOR (n:Person) ON (n.name)`); err != nil {
		t.Fatal(err)
	}
	if err := d.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".meta"); !os.IsNotExist(err) {
		t.Fatalf("single-file open created a sidecar metadata path: %v", err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if !reopened.ReadOnly() {
		t.Fatal("read-only metadata was not persisted in single file")
	}
	res, err := reopened.Query(`MATCH (n:Person) RETURN n.name`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "Alice" {
		t.Fatalf("single-file graph after reopen = %+v", res.Rows)
	}
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAutomaticallySelectsGqliteBackend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "automatic.gqlite")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Automatic)`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		t.Fatal("Open(.gqlite) created a directory instead of a file")
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.Stats().Nodes != 1 {
		t.Fatalf("automatic .gqlite reopen stats = %+v", reopened.Stats())
	}
}

func TestOpenSingleFilePersistsFulltextAndVectorCatalogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalogs.gqlite")
	d, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE FULLTEXT INDEX docs FOR (n:Doc) ON EACH [n.title, n.body]`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE VECTOR INDEX embeddings FOR (n:Doc) ON (n.embedding) OPTIONS {indexConfig: {'vector.dimensions': 2, 'vector.similarity_function': 'cosine'}}`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	result, err := reopened.Query(`SHOW INDEXES`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, row := range result.Rows {
		if len(row) > 1 {
			if name, ok := row[1].(string); ok {
				seen[name] = true
			}
		}
	}
	if !seen["docs"] || !seen["embeddings"] {
		t.Fatalf("reopened catalog names = %#v, rows=%#v", seen, result.Rows)
	}
}

func TestRestoreSingleFileRoundTrip(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.gqlite")
	d, err := OpenSingleFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Restored {ok: true})`); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.gqlite")
	if err := d.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "destination.gqlite")
	if err := RestoreSingleFile(backup, destination); err != nil {
		t.Fatal(err)
	}
	restored, err := OpenSingleFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	res, err := restored.Query(`MATCH (n:Restored) RETURN n.ok`)
	if err != nil || res.RowCount() != 1 || res.Rows[0][0] != true {
		t.Fatalf("restored single-file result=%+v err=%v", res.Rows, err)
	}
}
