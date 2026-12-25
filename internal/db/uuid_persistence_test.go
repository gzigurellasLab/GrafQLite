package db

import (
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestUUIDPropertyPersistsAsTypedValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "uuid.db")
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:UUIDRecord {id: uuid('550e8400-e29b-41d4-a716-446655440000')})`); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	result, err := database.Query(`CYPHER 25 MATCH (record:UUIDRecord) RETURN record.id, valueType(record.id)`)
	if err != nil {
		t.Fatal(err)
	}
	if result.RowCount() != 1 {
		t.Fatalf("reopened UUID rows = %#v", result.Rows)
	}
	value, ok := result.Rows[0][0].(cypher.UUIDValue)
	if !ok || value.String() != "550e8400-e29b-41d4-a716-446655440000" || result.Rows[0][1] != "UUID NOT NULL" {
		t.Fatalf("reopened UUID = %#v (%T), type %#v", result.Rows[0][0], result.Rows[0][0], result.Rows[0][1])
	}
}
