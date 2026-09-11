package graph

import (
	"reflect"
	"testing"
)

// buildDenseCloneFixture creates a small labeled, prop-bearing dense graph with two edges and one vector, exercising every
// mutable field that Clone must deep-copy.
func buildDenseCloneFixture(t *testing.T) (*DenseStorage, int) {
	t.Helper()
	d := NewDense()
	const n = 4
	d.ReserveNodes(n)
	for i := 0; i < n; i++ {
		d.SetLabel(uint64(i), "Base")
		d.SetNodeProp(uint64(i), "owner", int64(i))
	}
	d.AddEdge("KNOWS", 0, 1)
	d.AddEdge("KNOWS", 1, 2)
	d.BuildCSR()
	if err := d.SetVector(0, []float32{1, 2, 3}); err != nil {
		t.Fatalf("SetVector: %v", err)
	}
	return d, n
}

func containsLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

// TestDenseCloneIsolatesLabels verifies F-003/F-001: mutating a label on a clone (which touches both the distinct-label set and
// the per-node label array) must not leak into the original committed graph, in either direction.
func TestDenseCloneIsolatesLabels(t *testing.T) {
	orig, _ := buildDenseCloneFixture(t)
	cloned := orig.Clone().(*DenseStorage)

	if !containsLabel(orig.Labels(), "Base") {
		t.Fatalf("fixture should start with label Base: %v", orig.Labels())
	}

	cloned.SetLabel(3, "NEWLABEL") // mutates cloned.labelsSet and cloned.nodeLabels[3]
	if !containsLabel(cloned.Labels(), "NEWLABEL") {
		t.Fatalf("clone missing NEWLABEL: %v", cloned.Labels())
	}
	if containsLabel(orig.Labels(), "NEWLABEL") {
		t.Fatalf("F-003 leak: clone SetLabel mutated the original's labelsSet: %v", orig.Labels())
	}
	if got, want := orig.nodeLabels[3], "Base"; got != want {
		t.Fatalf("F-001/F-003 leak: clone SetLabel changed original nodeLabels[3]=%q, want %q", got, want)
	}

	// Bidirectional: a later mutation on the original must not alter the already-cloned engine.
	clonedNode0Before := cloned.nodeLabels[0]
	orig.SetLabel(0, "ORIGNEW")
	if orig.nodeLabels[0] != "ORIGNEW" {
		t.Fatalf("original not updated: nodeLabels[0]=%q", orig.nodeLabels[0])
	}
	if got, want := cloned.nodeLabels[0], clonedNode0Before; got != want {
		t.Fatalf("F-001 leak: original SetLabel changed clone nodeLabels[0]=%q, want %q", got, want)
	}
	if containsLabel(cloned.Labels(), "ORIGNEW") {
		t.Fatalf("F-003 leak: original SetLabel mutated the clone's labelsSet: %v", cloned.Labels())
	}
}

// TestDenseCloneIsolatesProps verifies F-001: mutating a node's properties on a clone must not corrupt the corresponding property
// map in the original — each element of the nodeProps slice is an independently-cloned map.
func TestDenseCloneIsolatesProps(t *testing.T) {
	orig, _ := buildDenseCloneFixture(t)
	cloned := orig.Clone().(*DenseStorage)

	if err := cloned.SetNodeProp(1, "owner", int64(999)); err != nil {
		t.Fatalf("clone SetNodeProp: %v", err)
	}
	if got, want := cloned.nodeProps[1]["owner"], int64(999); !reflect.DeepEqual(got, want) {
		t.Fatalf("clone owner=%v, want 999", got)
	}
	if got, want := orig.nodeProps[1]["owner"], int64(1); !reflect.DeepEqual(got, want) {
		t.Fatalf("F-001 leak: clone SetNodeProp corrupted original nodeProps[1][owner]=%v, want 1", got)
	}
	// Non-aliasing check: a brand-new key added on the clone must not appear in the original's map (proves independent maps).
	if err := cloned.SetNodeProp(1, "extra", int64(7)); err != nil {
		t.Fatalf("clone SetNodeProp extra: %v", err)
	}
	if _, present := orig.nodeProps[1]["extra"]; present {
		t.Fatal("F-001 leak: original and clone share the same property map for node 1")
	}

	// Removing a prop on one side must not affect the other.
	cloned.RemoveNodeProp(2, "owner")
	if _, present := orig.nodeProps[2]["owner"]; !present {
		t.Fatal("F-001 leak: clone RemoveNodeProp removed the original's property")
	}
}

// TestDenseCloneIsolatesVectors verifies F-002: SetVector stores a private copy, GetVector and AllVectors return copies (never
// internal state), and Clone deep-copies every vector so neither engine can corrupt the other through the slices.
func TestDenseCloneIsolatesVectors(t *testing.T) {
	orig, _ := buildDenseCloneFixture(t)

	// 1) SetVector must not retain the caller's slice: mutating it afterwards leaves stored state intact.
	src := []float32{9, 8, 7}
	if err := orig.SetVector(2, src); err != nil {
		t.Fatalf("SetVector: %v", err)
	}
	src[0] = -1 // caller mutates its slice after the call
	stored, _ := orig.GetVector(2)
	if len(stored) != 3 || stored[0] != 9 {
		t.Fatalf("F-002 leak: SetVector retained caller's slice; stored=%v (expected first elem 9)", stored)
	}

	// 2) GetVector returns a copy: mutating the result must not change stored state.
	got, _ := orig.GetVector(2)
	got[1] = -1
	storedAgain, _ := orig.GetVector(2)
	if storedAgain[1] != 8 {
		t.Fatalf("F-002 leak: GetVector returned internal slice; second read elem1=%v, want 8", storedAgain[1])
	}

	// 3) AllVectors returns a deep copy (map and slices).
	all := orig.AllVectors()
	if all == nil || len(all) != 2 { // nodes 0 and 2 have vectors
		t.Fatalf("AllVectors len=%v, want 2", all)
	}
	if v, ok := all[0]; !ok || len(v) != 3 {
		t.Fatalf("AllVectors missing node 0 vector: %v", all)
	}
	v0 := all[0]
	v0[0] = -1 // mutate the copy's slice
	if real, _ := orig.GetVector(0); real[0] != 1 {
		t.Fatalf("F-002 leak: AllVectors exposed internal slice; stored node0 elem0=%v, want 1", real[0])
	}

	// 4) Clone deep-copies vectors: mutating a cloned vector must not affect the original and vice versa.
	cloned := orig.Clone().(*DenseStorage)
	if err := cloned.SetVector(2, []float32{5, 5, 5}); err != nil {
		t.Fatalf("clone SetVector: %v", err)
	}
	if ov, _ := orig.GetVector(2); len(ov) == 0 || ov[0] != 9 {
		t.Fatalf("F-002 leak: clone SetVector corrupted original vector node2=%v (expected first elem 9)", ov)
	}
	c2, _ := cloned.GetVector(2)
	if c2[0] != 5 || c2[1] != 5 {
		t.Fatalf("clone vector not updated: %v", c2)
	}
}

// TestDenseCloneIsolatesStructure verifies F-001 for the edge/CSR arrays and the type registry: adding an edge to a clone must not
// reallocate or corrupt the original's relationship arrays or its set of known types.
func TestDenseCloneIsolatesStructure(t *testing.T) {
	orig, _ := buildDenseCloneFixture(t) // two KNOWS edges
	cloned := orig.Clone().(*DenseStorage)

	if _, err := cloned.AddRel("FRIENDS", 2, 3, Properties{}); err != nil {
		t.Fatalf("clone AddRel: %v", err)
	}
	if cloned.RelCount() != 3 {
		t.Fatalf("clone edge count=%d after AddRel, want 3", cloned.RelCount())
	}
	// Original must be unaffected by the clone's structural append (edge count and type registry).
	if orig.RelCount() != 2 {
		t.Fatalf("F-001 leak: original edge count changed to %d after clone AddRel, want 2", orig.RelCount())
	}
	for _, tn := range orig.typeNames {
		if tn == "FRIENDS" {
			t.Fatal("F-001 leak: clone AddRel added a type to the original's type registry")
		}
	}
}
