package graph

import (
	"reflect"
	"testing"
)

func TestAddNodeAssignsSequentialIDs(t *testing.T) {
	g := New()
	id1, err := g.AddNode([]string{"A"}, Properties{"x": int64(1)})
	if err != nil {
		t.Fatal(err)
	}
	id2, err := g.AddNode(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id1 != 0 || id2 != 1 {
		t.Fatalf("expected ids 0,1 got %d,%d", id1, id2)
	}
	if g.NextNodeID() != 2 {
		t.Fatalf("expected nextNodeID 2, got %d", g.NextNodeID())
	}
}

func TestAddNodeClonesInput(t *testing.T) {
	g := New()
	labels := []string{"A"}
	props := Properties{"k": int64(1)}
	if _, err := g.AddNode(labels, props); err != nil {
		t.Fatal(err)
	}
	labels[0] = "MUT"
	props["k"] = int64(99)
	n := g.Node(0)
	if n.Labels[0] != "A" {
		t.Fatalf("labels not cloned: %v", n.Labels)
	}
	if n.Props["k"] != int64(1) {
		t.Fatalf("props not cloned: %v", n.Props)
	}
}

func TestAddNodeRejectsBadProps(t *testing.T) {
	g := New()
	if _, err := g.AddNode(nil, Properties{"k": "ok", "bad": []int{1}}); err == nil {
		t.Fatal("expected error for unsupported property type")
	}
	if _, err := g.AddNode(nil, Properties{"": int64(1)}); err == nil {
		t.Fatal("expected error for empty property key")
	}
}

func TestAddRelAndIndexes(t *testing.T) {
	g := New()
	a, _ := g.AddNode([]string{"P"}, nil)
	b, _ := g.AddNode([]string{"P"}, nil)
	rid, err := g.AddRel("KNOWS", a, b, Properties{"since": int64(2020)})
	if err != nil {
		t.Fatal(err)
	}
	if rid != 0 || g.NextRelID() != 1 {
		t.Fatalf("bad rel id: %d next %d", rid, g.NextRelID())
	}
	if len(g.RelIDsByType("KNOWS")) != 1 || len(g.RelIDsByType("OTHER")) != 0 {
		t.Fatal("type index wrong")
	}
	if g.Rel(rid).Start != a || g.Rel(rid).End != b {
		t.Fatal("endpoints wrong")
	}
}

func TestLabelsAndTypesSorted(t *testing.T) {
	g := New()
	_, _ = g.AddNode([]string{"B", "A"}, nil)
	_, _ = g.AddNode([]string{"C"}, nil)
	_, _ = g.AddRel("Z", 0, 1, nil)
	_, _ = g.AddRel("M", 0, 1, nil)
	wantL := []string{"A", "B", "C"}
	if !reflect.DeepEqual(g.Labels(), wantL) {
		t.Fatalf("labels: got %v want %v", g.Labels(), wantL)
	}
	wantT := []string{"M", "Z"}
	if !reflect.DeepEqual(g.Types(), wantT) {
		t.Fatalf("types: got %v want %v", g.Types(), wantT)
	}
}

func TestNodesByLabel(t *testing.T) {
	g := New()
	a, _ := g.AddNode([]string{"P"}, nil)
	b, _ := g.AddNode([]string{"P", "Q"}, nil)
	_, _ = g.AddNode([]string{"Q"}, nil)
	got := g.NodesByLabel("P")
	if len(got) != 2 {
		t.Fatalf("expected 2 P nodes, got %v", got)
	}
	if !contains(got, a) || !contains(got, b) {
		t.Fatalf("missing expected ids: %v", got)
	}
}

func TestNeighbors(t *testing.T) {
	g := New()
	a, _ := g.AddNode(nil, nil)
	b, _ := g.AddNode(nil, nil)
	c, _ := g.AddNode(nil, nil)
	r1, _ := g.AddRel("KNOWS", a, b, nil)
	_, _ = g.AddRel("LIKES", b, c, nil)
	r3, _ := g.AddRel("KNOWS", c, a, nil)

	// Outgoing from a
	out := g.Neighbors(a, Outgoing, "")
	if len(out) != 1 || out[0].ID != r1 {
		t.Fatalf("outgoing: %v", out)
	}
	// Incoming to a: rel r3 (c->a)
	in := g.Neighbors(a, Incoming, "")
	if len(in) != 1 || in[0].ID != r3 {
		t.Fatalf("incoming: %v", in)
	}
	// Either from a: r1 (out) and r3 (in)
	either := g.Neighbors(a, Either, "")
	if len(either) != 2 {
		t.Fatalf("either: %v", either)
	}
	// Type filter
	knows := g.Neighbors(b, Outgoing, "KNOWS")
	if len(knows) != 0 {
		t.Fatalf("b has no outgoing KNOWS: %v", knows)
	}
	likes := g.Neighbors(b, Outgoing, "LIKES")
	if len(likes) != 1 {
		t.Fatalf("b should have 1 outgoing LIKES: %v", likes)
	}
}

func TestAdoptRaisesCounters(t *testing.T) {
	g := New()
	if err := g.AdoptNode(7, []string{"X"}, nil); err != nil {
		t.Fatal(err)
	}
	if g.NextNodeID() != 8 {
		t.Fatalf("adopt should raise nextNodeID to 8, got %d", g.NextNodeID())
	}
	if err := g.AdoptRel(9, "T", 7, 7, nil); err != nil {
		t.Fatal(err)
	}
	if g.NextRelID() != 10 {
		t.Fatalf("adopt rel should raise nextRelID to 10, got %d", g.NextRelID())
	}
	if len(g.NodesByLabel("X")) != 1 {
		t.Fatal("adopt should rebuild label index")
	}
	// Bad props rejected
	if err := g.AdoptNode(99, nil, Properties{"b": 3}); err == nil {
		t.Fatal("expected reject of int (not int64) property")
	}
}

func TestValidateValueMap(t *testing.T) {
	if err := ValidateValueMap(map[string]any{"a": int64(1), "b": true}); err != nil {
		t.Fatalf("valid map rejected: %v", err)
	}
	if err := ValidateValueMap(map[string]any{"a": "x", "b": []byte{1}}); err == nil {
		t.Fatal("expected reject of []byte")
	}
	if err := ValidateValueMap(map[string]any{"": int64(1)}); err == nil {
		t.Fatal("expected reject of empty key")
	}
}

func TestStringSummary(t *testing.T) {
	g := New()
	_, _ = g.AddNode(nil, nil)
	if got := g.String(); got != "Graph{nodes=1 rels=0 nextNode=1 nextRel=0}" {
		t.Fatalf("unexpected summary: %s", got)
	}
}

func contains(ids []uint64, want uint64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
