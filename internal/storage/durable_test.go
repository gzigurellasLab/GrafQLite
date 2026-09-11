package storage

import (
	"testing"

	"graphdb/internal/graph"
)

// TestDurableRecoverAfterCrash verifies that committed mutations survive a hard close and are
// replayed on reopen — the core guarantee that replaces in-memory-only state.
func TestDurableRecoverAfterCrash(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0) // unbounded single segment
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ms := []Mutation{
		{Op: opCreateNode, ID: 10, Labels: []string{"A"}, Props: graph.Properties{"name": "n10"}},
		{Op: opCreateNode, ID: 11, Labels: []string{"B"}, Props: graph.Properties{}},
		{Op: opSetProp, Entity: entityNode, ID: 10, Key: "x", Value: int64(7)},
	}
	if err := ds.Commit(ms); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if n := ds.NodeCount(); n != 2 {
		t.Fatalf("in-memory NodeCount=%d, want 2", n)
	}

	// Simulate a crash: close without checkpointing.
	if err := ds.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer ds2.Close() //nolint:errcheck
	got := ds2.Graph()
	if got.NodeCount() != 2 || got.RelCount() != 0 {
		t.Fatalf("recovered counts nodes=%d rels=%d, want 2/0", got.NodeCount(), got.RelCount())
	}
	n10 := got.Node(10)
	if n10 == nil || len(n10.Labels) != 1 || n10.Labels[0] != "A" {
		t.Fatalf("node 10 labels = %v, want [A]", nodeLabels(got, 10))
	}
	if v, ok := n10.Props["x"]; !ok || v.(int64) != 7 {
		t.Fatalf("recovered prop x = %v (present=%v), want int64(7)", v, ok)
	}
	if ds2.LSN() != 1 {
		t.Fatalf("LSN after recovery = %d, want 1", ds2.LSN())
	}
}

// TestDurableCheckpointCompacts verifies checkpointing folds state into the snapshot and preserves it
// across a crash, with new commits still surviving afterwards.
func TestDurableCheckpointCompacts(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for i := range 3 { // three small batches
		id := uint64(1 + i*2)
		if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: id, Labels: []string{"P"}}}); err != nil {
			t.Fatalf("Commit %d: %v", id, err)
		}
	}
	if err := ds.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	ds.Close() //nolint:errcheck

	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer ds2.Close() //nolint:errcheck
	if got := ds2.NodeCount(); got != 3 {
		t.Fatalf("post-checkpoint recovered NodeCount=%d, want 3", got)
	}

	// A commit made after the checkpoint must also survive a crash.
	if err := ds2.Commit([]Mutation{{Op: opCreateNode, ID: 100, Labels: []string{"Q"}}}); err != nil {
		t.Fatalf("Commit post-checkpoint: %v", err)
	}
	ds2.Close() //nolint:errcheck

	ds3, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen2: %v", err)
	}
	defer ds3.Close() //nolint:errcheck
	if got := ds3.NodeCount(); got != 4 {
		t.Fatalf("post-checkpoint+commit NodeCount=%d, want 4 (snapshot 3 + new 1)", got)
	}
	if ds3.Graph().Node(100) == nil {
		t.Fatal("node 100 committed after the checkpoint did not survive recovery")
	}
}

// TestDurableMixedOps verifies create/label/prop/delete operations replay in order on recovery.
func TestDurableMixedOps(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ms := []Mutation{
		{Op: opCreateNode, ID: 1, Labels: []string{"A"}, Props: graph.Properties{"k": "v"}},
		{Op: opCreateNode, ID: 2, Labels: []string{"B"}, Props: graph.Properties{}},
		{Op: opAddLabel, Entity: entityNode, ID: 1, Key: "X"},
		{Op: opRemoveProp, Entity: entityNode, ID: 1, Key: "k"}, // drops the prop set above
		{Op: opCreateRel, ID: 50, Type: "KNOWS", Start: 1, End: 2, Props: graph.Properties{"w": int64(3)}},
	}
	if err := ds.Commit(ms); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	ds.Close() //nolint:errcheck

	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer ds2.Close() //nolint:errcheck
	got := ds2.Graph()
	if got.NodeCount() != 2 || got.RelCount() != 1 {
		t.Fatalf("recovered counts nodes=%d rels=%d, want 2/1", got.NodeCount(), got.RelCount())
	}
	n1 := got.Node(1)
	if len(n1.Labels) != 2 { // A + X
		t.Fatalf("node 1 labels = %v, want [A X]", n1.Labels)
	}
	if _, present := n1.Props["k"]; present {
		t.Fatal("prop k should have been removed by the replayed RemoveProp")
	}
}

func nodeLabels(g *graph.Graph, id uint64) []string {
	n := g.Node(id)
	if n == nil {
		return nil
	}
	return n.Labels
}
