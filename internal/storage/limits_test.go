package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/wal"
)

func TestOversizedMutationIsRejectedBeforeWAL(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurableWithOptions(dir, 0, nil, Limits{MaxMutationPayloadBytes: 128, MaxSnapshotBytes: 1 << 20}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ds.Close() //nolint:errcheck

	err = ds.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"payload": strings.Repeat("x", 512)}}})
	if err == nil || !strings.Contains(err.Error(), "transaction payload") {
		t.Fatalf("Commit error = %v, want deterministic transaction-size error", err)
	}
	if ds.NodeCount() != 0 || ds.LSN() != 0 {
		t.Fatalf("oversized transaction changed state: nodes=%d lsn=%d", ds.NodeCount(), ds.LSN())
	}
	frames, err := wal.Recover(filepath.Join(dir, "wal"))
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 0 {
		t.Fatalf("oversized transaction left %d WAL frames", len(frames))
	}
}

func TestOversizedSnapshotIsRejectedBeforeReplace(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurableWithOptions(dir, 0, nil, Limits{MaxMutationPayloadBytes: 1 << 20, MaxSnapshotBytes: 100}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ds.Close() //nolint:errcheck
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"payload": "snapshot-too-large"}}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Checkpoint(); err == nil || !strings.Contains(err.Error(), "snapshot is") {
		t.Fatalf("Checkpoint error = %v, want deterministic snapshot-size error", err)
	}
	if ds.NodeCount() != 1 {
		t.Fatalf("failed checkpoint changed live state: nodes=%d", ds.NodeCount())
	}
	if _, err := os.Stat(filepath.Join(dir, "snapshot.bin")); !os.IsNotExist(err) {
		t.Fatalf("failed checkpoint unexpectedly replaced snapshot, stat error=%v", err)
	}
}
