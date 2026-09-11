package storage

import (
	"os"
	"path/filepath"
	"testing"

	"graphdb/internal/graph"
)

// newestSegPath returns the path of the single WAL segment used when OpenDurable is called with an unbounded segment size
// (0), which keeps every frame in one file for deterministic truncation.
func newestSegPath(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, "wal", "wal-00000001.seg")
}

// TestChaosTornWALAppendRecovery simulates a hard crash mid-write of a WAL frame (power loss / SIGKILL during the append). It
// truncates the segment to an offset inside the second commit's frame and asserts recovery yields exactly the last consistent
// prefix — every fully-written commit intact, the torn one dropped.
func TestChaosTornWALAppendRecovery(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0) // unbounded single segment
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var batchA []Mutation
	for id := uint64(1); id <= 5; id++ {
		batchA = append(batchA, Mutation{Op: opCreateNode, ID: id, Labels: []string{"A"}, Props: graph.Properties{"id": int64(id)}})
	}
	if err := ds.Commit(batchA); err != nil {
		t.Fatalf("Commit A: %v", err)
	}

	segPath := newestSegPath(t, dir)
	stA, err := os.Stat(segPath)
	if err != nil {
		t.Fatalf("stat after batch A: %v", err)
	}
	sizeAfterA := stA.Size()

	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 99, Labels: []string{"B"}, Props: graph.Properties{"id": int64(99)}}}); err != nil {
		t.Fatalf("Commit B: %v", err)
	}
	stB, err := os.Stat(segPath)
	if err != nil {
		t.Fatalf("stat after batch B: %v", err)
	}
	sizeAfterB := stB.Size()
	if sizeAfterB <= sizeAfterA {
		t.Fatalf("WAL segment did not grow after the second commit (%d -> %d)", sizeAfterA, sizeAfterB)
	}

	// Crash mid-append of batch B: cut the file to an offset inside its frame.
	ds.Close() //nolint:errcheck
	cut := sizeAfterA + (sizeAfterB-sizeAfterA)/2
	if err := os.Truncate(segPath, cut); err != nil {
		t.Fatalf("truncate WAL segment: %v", err)
	}

	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen after torn WAL append: %v", err)
	}
	defer ds2.Close() //nolint:errcheck
	got := ds2.Graph()
	if n := got.NodeCount(); n != 5 {
		t.Fatalf("recovered NodeCount=%d, want 5 (batch A intact, torn batch B dropped)", n)
	}
	for id := uint64(1); id <= 5; id++ {
		if nd := got.Node(id); nd == nil || nd.Props["id"] != int64(id) {
			t.Fatalf("node %d missing or corrupted after torn-WAL recovery", id)
		}
	}
	if got.Node(99) != nil {
		t.Fatal("torn batch B node 99 must not be recovered")
	}
}

// TestChaosCheckpointRenameWindowRecovery simulates a crash in the gap between Checkpoint's atomic snapshot rename and its WAL
// Reset: the new whole-graph snapshot is on disk, but the log still holds every frame already folded into it. Recovery must load
// the snapshot AND replay those frames without double-applying or losing state — i.e., it must reproduce the exact pre-crash
// graph. This guards the invariant that mutation ops are safe to re-apply on top of their own final state (creates overwrite,
// sets are idempotent).
func TestChaosCheckpointRenameWindowRecovery(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var ms []Mutation
	for id := uint64(1); id <= 8; id++ {
		ms = append(ms, Mutation{Op: opCreateNode, ID: id, Labels: []string{"N"}, Props: graph.Properties{"id": int64(id), "v": int64(id * 3)}})
	}
	ms = append(ms,
		Mutation{Op: opSetProp, Entity: entityNode, ID: 2, Key: "v", Value: int64(99)}, // overwrite an earlier value
		Mutation{Op: opCreateRel, ID: 500, Type: "E", Start: 1, End: 8, Props: graph.Properties{"w": int64(7)}},
	)
	if err := ds.Commit(ms); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	wantNodes, wantRels := ds.NodeCount(), ds.RelCount()
	if wantNodes != 8 || wantRels != 1 {
		t.Fatalf("pre-crash state unexpected: nodes=%d rels=%d, want 8/1", wantNodes, wantRels)
	}

	// Reproduce the crash window by hand: snapshot is on disk, WAL still holds the already-folded frames.
	snapPath := filepath.Join(dir, "snapshot.bin")
	if err := os.WriteFile(snapPath, MarshalBytes(ds.Graph()), 0o644); err != nil { //nolint:gosec
		t.Fatalf("write snapshot: %v", err)
	}
	ds.Close() //nolint:errcheck

	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen in checkpoint-rename window: %v", err)
	}
	defer ds2.Close() //nolint:errcheck
	got := ds2.Graph()
	if got.NodeCount() != wantNodes || got.RelCount() != wantRels {
		t.Fatalf("recovered counts nodes=%d rels=%d, want %d/%d (snapshot + replayed frames must equal pre-crash state)",
			got.NodeCount(), got.RelCount(), wantNodes, wantRels)
	}
	for id := uint64(1); id <= 8; id++ {
		if nd := got.Node(id); nd == nil || nd.Props["id"] != int64(id) {
			t.Fatalf("node %d missing or corrupted after snapshot+WAL-window recovery", id)
		}
	}
	if v, ok := got.Node(2).Props["v"]; !ok || v.(int64) != 99 {
		t.Fatalf("node 2 prop v = %v (present=%v), want int64(99)", v, ok)
	}
	if r := got.Rel(500); r == nil || r.Props["w"] != int64(7) {
		t.Fatal("relationship 500 missing or corrupted after snapshot+WAL-window recovery")
	}
}

// TestChaosCorruptSnapshotFailsClosed verifies that a truncated (torn) whole-graph snapshot file does not silently yield a partial
// graph: the store must refuse to open rather than expose garbage. This is the fail-closed guarantee at the storage rename
// boundary — a torn replace cannot masquerade as valid data because snapshots are checksummed end-to-end.
func TestChaosCorruptSnapshotFailsClosed(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for id := uint64(1); id <= 5; id++ {
		if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: id, Labels: []string{"A"}, Props: graph.Properties{}}}); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	}
	// Fold state into a real snapshot file so there is something to corrupt.
	if err := ds.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	ds.Close() //nolint:errcheck

	snapPath := filepath.Join(dir, "snapshot.bin")
	buf, err := os.ReadFile(snapPath)
	if err != nil || len(buf) < 32 {
		t.Fatalf("read snapshot for corruption (len=%d): %v", len(buf), err)
	}
	if err := os.WriteFile(snapPath, buf[:len(buf)/2], 0o644); err != nil { //nolint:gosec
		t.Fatalf("truncation write: %v", err)
	}

	if _, err := OpenDurable(dir, 0); err == nil {
		t.Fatal("expected open to fail on a torn snapshot file (fail-closed), got success")
	}
}
