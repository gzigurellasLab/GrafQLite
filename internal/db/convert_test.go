package db

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConvertPreservesGraphSchemaAndAccessAcrossFormats(t *testing.T) {
	root := t.TempDir()
	sourcePath := filepath.Join(root, "source.db")
	nativePath := filepath.Join(root, "converted.gqlite")
	roundTripPath := filepath.Join(root, "roundtrip.db")

	source, err := Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.SaveMetadata(EditorMetadataName, []byte(`{"notes":1}`)); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"DROP INDEX " + source.lookupIndexes[0].Name,
		`CREATE (a:Person {name: "Alice"}), (b:Person {name: "Bob"}), (a)-[:KNOWS]->(b)`,
		`CREATE INDEX person_name FOR (n:Person) ON (n.name)`,
		`CREATE FULLTEXT INDEX person_search FOR (n:Person) ON EACH [n.name]`,
		"CREATE VECTOR INDEX person_embedding FOR (n:Person) ON (n.embedding) OPTIONS {indexConfig: {`vector.dimensions`: 2}}",
		`CALL db.createLabel('UnusedLabel')`,
		`CALL db.createProperty('unusedProperty')`,
		`CALL db.createRelationshipType('UNUSED_TYPE')`,
	} {
		if _, err := source.Query(query); err != nil {
			t.Fatalf("source query %q: %v", query, err)
		}
	}
	vectorTxn := source.BeginWorking()
	if err := vectorTxn.Work.SetVector(0, []float32{1, 0}); err != nil {
		t.Fatal(err)
	}
	if err := source.CommitWorking(vectorTxn); err != nil {
		t.Fatal(err)
	}
	if err := source.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}

	if err := Convert(sourcePath, nativePath); err != nil {
		t.Fatalf("directory to native conversion: %v", err)
	}
	nativeInfo, err := os.Stat(nativePath)
	if err != nil {
		t.Fatal(err)
	}
	if nativeInfo.IsDir() {
		t.Fatal("native conversion created a directory")
	}

	native, err := Open(nativePath)
	if err != nil {
		t.Fatal(err)
	}
	assertConvertedDatabase(t, native)
	if !native.ReadOnly() {
		t.Fatal("native conversion did not preserve read-only mode")
	}
	if err := native.Close(); err != nil {
		t.Fatal(err)
	}

	if err := Convert(nativePath, roundTripPath); err != nil {
		t.Fatalf("native to directory conversion: %v", err)
	}
	roundTripInfo, err := os.Stat(roundTripPath)
	if err != nil {
		t.Fatal(err)
	}
	if !roundTripInfo.IsDir() {
		t.Fatal("directory conversion created a regular file")
	}

	roundTrip, err := Open(roundTripPath)
	if err != nil {
		t.Fatal(err)
	}
	assertConvertedDatabase(t, roundTrip)
	if !roundTrip.ReadOnly() {
		t.Fatal("round-trip conversion did not preserve read-only mode")
	}
	if err := roundTrip.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".gqlite-convert-") {
			t.Fatalf("conversion staging path leaked: %s", entry.Name())
		}
	}
}

func TestConvertRefusesExistingDestination(t *testing.T) {
	root := t.TempDir()
	sourcePath := filepath.Join(root, "source.db")
	destinationPath := filepath.Join(root, "destination.gqlite")

	source, err := Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Query(`CREATE (:Person {name: "Alice"})`); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destinationPath, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Convert(sourcePath, destinationPath); err == nil {
		t.Fatal("conversion unexpectedly overwrote an existing destination")
	}
	data, err := os.ReadFile(destinationPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep me" {
		t.Fatalf("existing destination changed to %q", data)
	}
}

func assertConvertedDatabase(t *testing.T, converted *DB) {
	t.Helper()
	if err := converted.CheckIntegrity(); err != nil {
		t.Fatalf("converted integrity: %v", err)
	}
	stats := converted.Stats()
	if stats.Nodes != 2 || stats.Relationships != 1 {
		t.Fatalf("converted stats = %+v", stats)
	}
	if len(converted.indexes) != 1 || len(converted.fulltext) != 1 || len(converted.vector) != 1 {
		t.Fatalf("converted schema indexes = range:%d fulltext:%d vector:%d", len(converted.indexes), len(converted.fulltext), len(converted.vector))
	}
	if len(converted.lookupIndexes) != 1 || converted.lookupIndexes[0].EntityType != "RELATIONSHIP" {
		t.Errorf("a dropped token lookup index is back: %+v", converted.lookupIndexes)
	}
	if notes, found, err := converted.LoadMetadata(EditorMetadataName); err != nil || !found || string(notes) != `{"notes":1}` {
		t.Errorf("metadata of the editor: %s, %v, %v", notes, found, err)
	}
	labels, types, properties := converted.SchemaTokens()
	if !containsString(labels, "UnusedLabel") || !containsString(types, "UNUSED_TYPE") || !containsString(properties, "unusedProperty") {
		t.Fatalf("converted database lost explicit schema tokens: labels=%v types=%v properties=%v", labels, types, properties)
	}
	vectors := converted.ds.Graph().AllVectors()
	if len(vectors) != 1 || len(vectors[0]) != 2 || vectors[0][0] != 1 || vectors[0][1] != 0 {
		t.Fatalf("converted vectors = %#v", vectors)
	}
	result, err := converted.Query(`MATCH (n)-[r]->(m) RETURN n.name, type(r), m.name`)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 || result.Rows[0][0] != "Alice" || result.Rows[0][1] != "KNOWS" || result.Rows[0][2] != "Bob" {
		t.Fatalf("converted graph rows = %#v", result.Rows)
	}
}

func TestOverwriteRefusesTheFilesOfACluster(t *testing.T) {
	folder := t.TempDir()
	from := filepath.Join(folder, "from.gqlite")
	d, err := OpenSingleFile(from)
	must(t, err)
	must(t, d.Close())
	path := filepath.Join(folder, "copy.gqlite")
	d, err = OpenSingleFile(path)
	must(t, err)
	refuse := func() error { return ErrNotLeader }
	_, err = d.Replicate(func([]byte) (any, error) { return nil, refuse() }, refuse)
	must(t, err)
	must(t, d.Close())
	if err := Overwrite(path, from); err == nil || !strings.Contains(err.Error(), "cluster") {
		t.Errorf("got %v", err)
	}
}
