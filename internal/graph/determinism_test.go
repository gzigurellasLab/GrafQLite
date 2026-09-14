package graph

import "testing"

func TestInMemoryScansAndNeighborsAreDeterministic(t *testing.T) {
	g := New()
	first, err := g.AddNode([]string{"Stable"}, Properties{"ordinal": int64(0)})
	if err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 4; i++ {
		if _, err := g.AddNode([]string{"Stable"}, Properties{"ordinal": i}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		if _, err := g.AddRel("EDGE", first, uint64(i+1), Properties{"ordinal": int64(i)}); err != nil {
			t.Fatal(err)
		}
	}

	assertIDs := func(name string, got []uint64) {
		t.Helper()
		for i, id := range got {
			if id != uint64(i) {
				t.Fatalf("%s IDs=%v, want ascending IDs", name, got)
			}
		}
	}
	assertIDs("label scan", g.NodesByLabel("Stable"))
	assertIDs("type scan", g.RelIDsByType("EDGE"))
	for i, node := range g.Nodes() {
		if node.ID != uint64(i) {
			t.Fatalf("Nodes()[%d].ID=%d, want %d", i, node.ID, i)
		}
	}
	for i, rel := range g.Rels() {
		if rel.ID != uint64(i) {
			t.Fatalf("Rels()[%d].ID=%d, want %d", i, rel.ID, i)
		}
	}
	neighbors := g.Neighbors(first, Outgoing, "EDGE")
	for i, rel := range neighbors {
		if rel.ID != uint64(i) {
			t.Fatalf("Neighbors()[%d].ID=%d, want %d", i, rel.ID, i)
		}
	}
}
