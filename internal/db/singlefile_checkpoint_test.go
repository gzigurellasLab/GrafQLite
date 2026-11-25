package db

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSingleFileCheckpointProcedurePersistsAndReopensWithoutCatalog(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "checkpoint.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (:CheckpointProbe {value: 42})`); err != nil {
		t.Fatal(err)
	}
	result, err := database.Query(`CALL db.checkpoint() YIELD success, message RETURN success, message`)
	if err != nil {
		t.Fatalf("CALL db.checkpoint(): %v", err)
	}
	want := [][]any{{true, "Checkpoint completed."}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("checkpoint result = %#v, want %#v", result.Rows, want)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) || entries[0].IsDir() {
		t.Fatalf("single-file directory entries = %#v; checkpoint must not create sidecars or a catalog", entries)
	}

	reopened, err := OpenSingleFile(path)
	if err != nil {
		t.Fatalf("reopen checkpointed file: %v", err)
	}
	defer reopened.Close()
	rows, err := reopened.Query(`MATCH (n:CheckpointProbe) RETURN n.value`)
	if err != nil || !reflect.DeepEqual(rows.Rows, [][]any{{int64(42)}}) {
		t.Fatalf("persisted rows = %#v, err=%v", rows.Rows, err)
	}
}
