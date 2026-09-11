package graph

import (
	"reflect"
	"testing"
)

func TestNodeIndexPointLookup(t *testing.T) {
	g := New()
	if _, err := g.AddNode([]string{"Person"}, Properties{"name": "Alice", "age": int64(30)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Person"}, Properties{"name": "Bob", "age": int64(41)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Org"}, Properties{"name": "Alice"}); err != nil { // same name, different label
		t.Fatal(err)
	}

	got := g.NodeIDsByLabelProp("Person", "name", "Alice")
	if len(got) != 1 || got[0] != 0 {
		t.Fatalf("Person/name=Alice = %v, want [0]", got)
	}
	got = g.NodeIDsByLabelProp("Org", "name", "Alice")
	if len(got) != 1 || got[0] != 2 {
		t.Fatalf("Org/name=Alice = %v, want [2]", got)
	}
	if got := g.NodeIDsByLabelProp("Person", "age", int64(41)); len(got) != 1 || got[0] != 1 {
		t.Fatalf("Person/age=41 = %v, want [1]", got)
	}
	if got := g.NodeIDsByLabelProp("Person", "name", "Nobody"); len(got) != 0 {
		t.Fatalf("Person/name=Nobody = %v, want empty", got)
	}
	if got := g.NodeIDsByLabelProp("Ghost", "name", "Alice"); len(got) != 0 {
		t.Fatalf("unknown label should yield no candidates, got %v", got)
	}
}

func TestNodeIndexMultiLabel(t *testing.T) {
	g := New()
	if _, err := g.AddNode([]string{"A", "B"}, Properties{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"A", "B"} {
		if got := g.NodeIDsByLabelProp(label, "k", "v"); len(got) != 1 || got[0] != 0 {
			t.Fatalf("label %s/k=v = %v, want [0]", label, got)
		}
	}
}

func TestNodeIndexInvalidatesOnMutation(t *testing.T) {
	g := New()
	nid, _ := g.AddNode([]string{"P"}, Properties{"k": "old"})
	// Force the index to build.
	if got := g.NodeIDsByLabelProp("P", "k", "old"); len(got) != 1 || got[0] != nid {
		t.Fatalf("initial lookup = %v, want [%d]", got, nid)
	}

	// Change the value: old key must be empty, new key populated.
	if err := g.SetNodeProp(nid, "k", "new"); err != nil {
		t.Fatal(err)
	}
	if got := g.NodeIDsByLabelProp("P", "k", "old"); len(got) != 0 {
		t.Fatalf("after SetNodeProp, old key still yields %v", got)
	}
	if got := g.NodeIDsByLabelProp("P", "k", "new"); len(got) != 1 || got[0] != nid {
		t.Fatalf("after SetNodeProp, new key = %v, want [%d]", got, nid)
	}

	// Remove the prop entirely.
	g.RemoveNodeProp(nid, "k")
	if got := g.NodeIDsByLabelProp("P", "k", "new"); len(got) != 0 {
		t.Fatalf("after RemoveNodeProp, key still yields %v", got)
	}

	// Add a second node then delete the first; deletion must drop it from the index.
	nid2, _ := g.AddNode([]string{"P"}, Properties{"k": "x"})
	if err := g.DeleteNode(nid, true); err != nil {
		t.Fatal(err)
	}
	got := g.NodeIDsByLabelProp("P", "k", "x")
	want := []uint64{nid2}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after DeleteNode, P/k=x = %v, want %v", got, want)
	}
}

func TestNodeIndexLabelAddRemove(t *testing.T) {
	g := New()
	nid, _ := g.AddNode([]string{"A"}, Properties{"k": "v"})
	if got := g.NodeIDsByLabelProp("B", "k", "v"); len(got) != 0 {
		t.Fatalf("node not yet labeled B, lookup = %v", got)
	}
	g.AddNodeLabel(nid, "B")
	if got := g.NodeIDsByLabelProp("B", "k", "v"); len(got) != 1 || got[0] != nid {
		t.Fatalf("after AddNodeLabel B, lookup = %v, want [%d]", got, nid)
	}
	g.RemoveNodeLabel(nid, "A")
	if got := g.NodeIDsByLabelProp("A", "k", "v"); len(got) != 0 {
		t.Fatalf("after RemoveNodeLabel A, lookup = %v, want empty", got)
	}
}

func TestIndexStatsAccessors(t *testing.T) {
	g := New()
	if _, err := g.AddNode([]string{"Person"}, Properties{"name": "Alice", "age": int64(30)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Person"}, Properties{"name": "Bob", "age": int64(41)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddNode([]string{"Org"}, Properties{"name": "Alice"}); err != nil {
		t.Fatal(err)
	}

	if n := g.NodeCountByLabel("Person"); n != 2 {
		t.Fatalf("NodeCountByLabel(Person) = %d, want 2", n)
	}
	if n := g.NodeCountByLabel("Org"); n != 1 {
		t.Fatalf("NodeCountByLabel(Org) = %d, want 1", n)
	}
	if c := g.PropPointCount("Person", "name", "Alice"); c != 1 {
		t.Fatalf("PropPointCount(Person,name,Alice) = %d, want 1", c)
	}
	if c := g.PropPointCount("Person", "age", int64(30)); c != 1 {
		t.Fatalf("PropPointCount(Person,age,30) = %d, want 1", c)
	}
	if c := g.PropPointCount("Person", "name", "Nobody"); c != 0 {
		t.Fatalf("PropPointCount for absent value = %d, want 0", c)
	}
}
