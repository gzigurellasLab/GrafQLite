package graph

import "testing"

// Two versions of a graph that change at the same time never use the same ID
// for different elements, so that an ID in a result stays true after a commit.
func TestVersionsReserveTheirIDs(t *testing.T) {
	committed := New()
	first, _ := committed.AddNode([]string{"N"}, nil)
	a, b := Clone(committed), Clone(committed)
	used := map[uint64]bool{first: true}
	for _, version := range []*Graph{a, b, a, b, Clone(a)} {
		id, err := version.AddNode(nil, nil)
		if err != nil || used[id] {
			t.Fatalf("node ID %d again, error %v", id, err)
		}
		used[id] = true
	}
	relationships := map[uint64]bool{}
	for _, version := range []*Graph{a, b, a, b} {
		id, err := version.AddRel("R", first, first, nil)
		if err != nil || relationships[id] {
			t.Fatalf("relationship ID %d again, error %v", id, err)
		}
		relationships[id] = true
	}
	// An element with a given ID moves the next one.
	if err := a.AdoptNode(100, nil, nil); err != nil {
		t.Fatal(err)
	}
	if id, _ := a.AddNode(nil, nil); id != 101 {
		t.Fatalf("ID after 100 = %d", id)
	}
}
