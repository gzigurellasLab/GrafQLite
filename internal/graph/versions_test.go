package graph

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"sync"
	"testing"
	"time"
)

// people returns a published graph of n nodes in a chain.
func people(t testing.TB, n int) *Graph {
	t.Helper()
	g := New()
	for i := range n {
		id, err := g.AddNode([]string{"Person"}, Properties{"id": int64(i), "tags": []any{"a"}})
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if _, err := g.AddRel("KNOWS", id-1, id, Properties{"since": int64(i)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	g.Publish()
	return g
}

func TestVersionsShareUnchangedElements(t *testing.T) {
	before := people(t, 3)
	after := Clone(before)
	if err := after.SetNodeProp(1, "id", int64(9)); err != nil {
		t.Fatal(err)
	}
	after.Publish()

	if before.Node(0) != after.Node(0) || before.Rel(0) != after.Rel(0) {
		t.Error("unchanged elements are copied")
	}
	if before.Node(1).Props["id"] != int64(1) || after.Node(1).Props["id"] != int64(9) {
		t.Errorf("id = %v before and %v after", before.Node(1).Props["id"], after.Node(1).Props["id"])
	}
	nodes, rels, vectors, known := ChangedElements(before, Clone(before))
	if !known || len(nodes)+len(rels)+len(vectors) != 0 {
		t.Errorf("changes of a clone = %v %v %v %v", nodes, rels, vectors, known)
	}
	if _, _, _, known := ChangedElements(before, after); known {
		t.Error("the changes between two published versions are known")
	}
}

func TestChangedElements(t *testing.T) {
	before := people(t, 5)
	after := Clone(before)
	for _, err := range []error{
		after.SetNodeProp(1, "id", int64(9)),
		after.DeleteNode(4, true),
		after.SetVector(2, []float32{1}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	nodes, rels, vectors, known := ChangedElements(before, Clone(after))
	if !known || !slices.Equal(nodes, []uint64{1, 4}) || !slices.Equal(rels, []uint64{3}) || !slices.Equal(vectors, []uint64{2}) {
		t.Errorf("changes = %v %v %v %v", nodes, rels, vectors, known)
	}
}

func TestHeldElementsSeeLaterWritesOfTheirVersion(t *testing.T) {
	g := Clone(people(t, 3))
	read, written := g.Node(0), g.Node(1)
	if err := g.SetNodeProp(1, "id", int64(7)); err != nil {
		t.Fatal(err)
	}
	savepoint := Clone(g)
	for id := range uint64(2) {
		if err := g.SetNodeProp(id, "id", int64(8)); err != nil {
			t.Fatal(err)
		}
		g.AddNodeLabel(id, "New")
	}
	for _, node := range []*Node{read, written} {
		if node.Props["id"] != int64(8) || !slices.Contains(node.Labels, "New") {
			t.Errorf("held node = %v %v", node.Labels, node.Props)
		}
	}
	if got := savepoint.Node(1); got.Props["id"] != int64(7) || len(got.Labels) != 1 {
		t.Errorf("node of the savepoint = %v %v", got.Labels, got.Props)
	}
	if err := g.DeleteNode(0, true); err != nil {
		t.Fatal(err)
	}
	if !read.Deleted || savepoint.Node(0).Deleted {
		t.Error("the deletion is not visible, or it is in the savepoint")
	}
}

// TestVersionsMatchADeepCopy writes at random to versions that share elements,
// and compares each of them with a graph that is built from nothing.
func TestVersionsMatchADeepCopy(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	values := []any{int64(1), 1.0, int64(2), "a", "ab", "b", true, []any{int64(1)}, nil}
	labels := []string{"A", "B", "C"}
	type version struct{ shared, copied *Graph }
	versions := []version{{New(), New()}}
	for step := range 3000 {
		at := random.Intn(len(versions))
		v := versions[at]
		switch n := random.Intn(40); {
		case n == 0:
			v.shared.Publish()
		case n < 3:
			next := version{Clone(v.shared), rebuilt(t, v.copied)}
			if len(versions) < 8 {
				versions = append(versions, next)
			} else {
				versions[random.Intn(len(versions))] = next
			}
		default:
			node, rel := uint64(random.Intn(12)), uint64(random.Intn(12))
			other, label := uint64(random.Intn(12)), labels[random.Intn(3)]
			value, detach := values[random.Intn(len(values))], random.Intn(2) == 0
			for _, g := range []*Graph{v.shared, v.copied} {
				switch n % 12 {
				case 0, 1:
					if g.NodeCount() < 12 {
						_ = g.AdoptNode(node, []string{label}, Properties{"v": value})
					}
				case 2, 3:
					if g.Node(node) != nil && g.Node(other) != nil && g.Rel(rel) == nil {
						_ = g.AdoptRel(rel, label, node, other, Properties{"v": value})
					}
				case 4, 5:
					_ = g.SetNodeProp(node, "v", value)
				case 6:
					_ = g.SetRelProp(rel, "v", value)
				case 7:
					g.AddNodeLabel(node, label)
				case 8:
					g.RemoveNodeLabel(node, label)
				case 9:
					g.DeleteRel(rel)
				case 10:
					_ = g.DeleteNode(node, detach)
				case 11:
					_ = g.ReplaceNodeProps(node, Properties{"v": value})
				}
			}
		}
		for i, v := range versions {
			if i != at && step%50 != 0 {
				continue
			}
			got, want := contentOf(v.shared, values), contentOf(rebuilt(t, v.copied), values)
			for line := range min(len(got), len(want)) {
				if got[line] != want[line] {
					t.Fatalf("step %d, version %d:\ngot  %v\nwant %v", step, i, got[line], want[line])
				}
			}
			if len(got) != len(want) {
				t.Fatalf("step %d, version %d: %d lines, want %d", step, i, len(got), len(want))
			}
		}
	}
}

// rebuilt returns a graph with the elements of g that shares nothing with it.
func rebuilt(t *testing.T, g *Graph) *Graph {
	t.Helper()
	next := New()
	for _, node := range g.Nodes() {
		if err := next.AdoptNode(node.ID, node.Labels, node.Props); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range g.Rels() {
		if err := next.AdoptRel(rel.ID, rel.Type, rel.Start, rel.End, rel.Props); err != nil {
			t.Fatal(err)
		}
	}
	return next
}

func contentOf(g *Graph, values []any) []string {
	var content []string
	add := func(name string, value any) { content = append(content, fmt.Sprintf("%s: %v", name, value)) }
	for _, node := range g.Nodes() {
		sorted := slices.Sorted(slices.Values(node.Labels))
		add("node", []any{node.ID, sorted, node.Props})
		for _, direction := range []Direction{Outgoing, Incoming, Either} {
			for _, rel := range g.Neighbors(node.ID, direction, "") {
				add("neighbour", rel.ID)
			}
			between, _ := g.RelationshipsBetweenNodes(node.ID, 3, direction, "")
			for _, rel := range between {
				add("between", rel.ID)
			}
		}
	}
	for _, rel := range g.Rels() {
		add("rel", []any{rel.ID, rel.Type, rel.Start, rel.End, rel.Props})
	}
	add("labels", g.Labels())
	add("types", g.Types())
	for _, token := range []string{"A", "B", "C"} {
		add("label", g.NodesByLabel(token))
		add("type", g.RelIDsByType(token))
		for _, value := range values {
			add("node =", g.NodeIDsByLabelProp(token, "v", value))
			add("rel =", g.RelIDsByTypeProp(token, "v", value))
			for _, operator := range []string{"<", "<=", ">", ">=", "STARTS WITH", "ENDS WITH", "CONTAINS"} {
				add("node "+operator, g.NodeIDsByLabelPropRange(token, "v", operator, value))
				add("rel "+operator, g.RelIDsByTypePropRange(token, "v", operator, value))
			}
		}
	}
	return content
}

func TestVersionsAreIndependentAcrossGoroutines(t *testing.T) {
	published := people(t, 100)
	var workers sync.WaitGroup
	for worker := range 8 {
		workers.Go(func() {
			for i := range 50 {
				g := Clone(published)
				id := uint64((worker*50 + i) % 100)
				_ = g.SetNodeProp(id, "id", int64(-1))
				_ = g.DeleteNode((id+1)%100, true)
				if published.Node(id).Props["id"] != int64(id) || published.NodeCount() != 100 ||
					len(published.NodeIDsByLabelProp("Person", "id", int64(id))) != 1 {
					t.Error("a write is visible in the published version")
				}
			}
		})
	}
	workers.Wait()
}

func TestWritesDoNotDependOnTheSizeOfTheGraph(t *testing.T) {
	fastest := func(g *Graph) time.Duration {
		best := time.Hour
		for range 20 {
			start := time.Now()
			next := Clone(g)
			if _, err := next.AddNode([]string{"Person"}, Properties{"id": int64(-1)}); err != nil {
				t.Fatal(err)
			}
			next.Publish()
			best = min(best, time.Since(start))
		}
		return best
	}
	small, large := fastest(people(t, 1_000)), fastest(people(t, 100_000))
	if large > 20*small+time.Millisecond {
		t.Errorf("a write takes %v with 1,000 nodes and %v with 100,000", small, large)
	}
}

func TestEqualityLookupFindsEqualValuesOfEachEncoding(t *testing.T) {
	g := New()
	stored := []any{int64(1), 1.0, []any{int64(1), int64(2)}, []any{1.0, 2.0}, true, 0.0, []any{0.0}}
	for _, value := range stored {
		if _, err := g.AddNode([]string{"A"}, Properties{"v": value}); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		bound any
		want  []uint64
	}{
		{int64(1), []uint64{0, 1}},
		{1.0, []uint64{0, 1}},
		{[]any{1.0, 2.0}, []uint64{2, 3}},
		{[]any{nil, int64(2)}, []uint64{2, 3}}, // null can be equal
		{true, []uint64{4}},
		{int64(0), []uint64{5}},
		{[]any{math.Copysign(0, -1)}, []uint64{6}},
		{int64(2), nil},
		{[]any{int64(2), int64(3)}, nil},
		{math.NaN(), nil},
	} {
		if got := g.NodeIDsByLabelProp("A", "v", test.bound); !slices.Equal(got, test.want) {
			t.Errorf("%v: nodes %v, want %v", test.bound, got, test.want)
		}
	}
}

func TestCheckpointGivesOnlyLaterChanges(t *testing.T) {
	published := people(t, 5)
	work := Clone(published)
	_ = work.SetNodeProp(1, "x", int64(1))
	start := work.Checkpoint()
	copied := Clone(work)
	_ = copied.SetNodeProp(1, "y", int64(1)) // again
	_ = copied.SetNodeProp(2, "x", int64(1))
	_ = copied.SetVector(3, []float32{1})
	added, _ := copied.AddRel("R", 1, 2, nil)
	ReplaceInto(work, copied)
	nodes, rels, vectors, known := ChangedElements(start, work)
	if !known || !slices.Equal(nodes, []uint64{1, 2}) || !slices.Equal(rels, []uint64{added}) || !slices.Equal(vectors, []uint64{3}) {
		t.Errorf("since the checkpoint: %v, %v, %v, %v", nodes, rels, vectors, known)
	}
	_ = work.SetNodeProp(4, "x", int64(1))
	if nodes, _, _, _ := ChangedElements(published, work); !slices.Equal(nodes, []uint64{1, 2, 4}) {
		t.Errorf("since the published version: %v", nodes)
	}
}
