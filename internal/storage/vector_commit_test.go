package storage

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestVectorAtomicCommitWithRecovery verifies that vector entities are journaled and committed atomically with the graph
// through the shared transaction manager: a single batch mixing node creation and vector writes, committed via
// DurableStore.Commit, must survive a full reopen (checkpoint load + WAL replay) intact. This is the "share transaction
// manager for atomic commits" guarantee — vectors are first-class entities in the same write path as nodes/relationships.
func TestVectorAtomicCommitWithRecovery(t *testing.T) {
	const idA, idB = uint64(100), uint64(200)
	vecA := []float32{0.1, 0.2, 0.3, 0.4}
	vecB := []float32{-0.5, -0.6, 0.7, 0.8}

	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("OpenDurable: %v", err)
	}

	// One atomic batch creates both nodes and attaches their embeddings together — they commit or roll back as a unit.
	batch := []Mutation{
		{Op: opCreateNode, ID: idA, Labels: []string{"Doc"}},
		{Op: opSetVector, ID: idA, VecData: vecA},
		{Op: opCreateNode, ID: idB, Labels: []string{"Doc"}},
		{Op: opSetVector, ID: idB, VecData: vecB},
	}
	if err := ds.Commit(batch); err != nil {
		t.Fatalf("Commit node+vector batch: %v", err)
	}

	// Sanity-check the committed state is immediately visible.
	live := ds.Graph()
	if live.NodeCount() != 2 {
		t.Fatalf("NodeCount after commit = %d, want 2", live.NodeCount())
	}
	if _, ok := live.GetVector(idA); !ok {
		t.Fatal("vector A not present immediately after commit")
	}

	// Force a checkpoint so recovery exercises the v2 file format (not only WAL replay), then close.
	if err := ds.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if err := ds.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen from disk. Nodes and vectors must be reconstructed (checkpoint image or WAL replay).
	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer ds2.Close()

	got := ds2.Graph()
	if got.NodeCount() != 2 {
		t.Fatalf("NodeCount after recovery = %d, want 2", got.NodeCount())
	}
	va, okA := got.GetVector(idA)
	if !okA || len(va) != 4 || va[0] != vecA[0] || va[3] != vecA[3] {
		t.Fatalf("vector A not recovered: present=%v val=%v", okA, va)
	}
	vb, okB := got.GetVector(idB)
	if !okB || len(vb) != 4 || vb[2] != vecB[2] {
		t.Fatalf("vector B not recovered: present=%v val=%v", okB, vb)
	}

	// ANN search over the recovered vectors must work too (index rebuilt lazily from durable state).
	hits, err := got.SearchVector(vecA, graph.VectorQuery{K: 1})
	if err != nil {
		t.Fatalf("SearchVector after recovery: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != idA {
		t.Fatalf("expected nearest recovered vector to be node A (%d), got %+v", idA, hits)
	}
}
