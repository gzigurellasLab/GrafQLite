package graph

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/tidwall/btree"
)

// A loaded graph answers as one that got its elements one after another, and
// takes writes.
func TestLoader(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	random := rand.New(rand.NewPCG(1, 2))
	loader, want := NewLoader(), New()
	properties := func() Properties {
		return []Properties{{}, {"k": int64(random.IntN(5))}, {"k": "text", "v": 1.5}, {"k": nil}}[random.IntN(4)]
	}
	for id := range uint64(300) {
		labels, props := [][]string{{}, {"A"}, {"A", "B"}}[random.IntN(3)], properties()
		must(loader.AddNode(id*2, slices.Clone(labels), cloneProps(props)))
		must(want.AdoptNode(id*2, labels, props))
	}
	for id := range uint64(900) {
		typ, start, end, props := []string{"R", "S"}[random.IntN(2)], uint64(random.IntN(20))*2, uint64(random.IntN(300))*2, properties()
		must(loader.AddRel(id, typ, start, end, cloneProps(props)))
		must(want.AdoptRel(id, typ, start, end, props))
	}
	got := loader.Graph()
	for _, node := range want.Nodes() {
		node.Source = got.e.(*InMemoryStorage).source
	}
	for _, relationship := range want.Rels() {
		relationship.Source = got.e.(*InMemoryStorage).source
	}
	want.e.(*InMemoryStorage).source = got.e.(*InMemoryStorage).source
	compare := func() {
		t.Helper()
		got.Publish()
		want.Publish()
		if got.String() != want.String() || !reflect.DeepEqual(got.Nodes(), want.Nodes()) || !reflect.DeepEqual(got.Rels(), want.Rels()) {
			t.Fatalf("the elements differ: %s, %s", got, want)
		}
		a, b := got.e.(*InMemoryStorage), want.e.(*InMemoryStorage)
		if !slices.Equal(a.out.Items(), b.out.Items()) || !slices.Equal(a.in.Items(), b.in.Items()) {
			t.Error("the relationships of the nodes differ")
		}
		for _, trees := range [][2]sharedTrees[string, *btree.Set[uint64]]{{a.byLabel, b.byLabel}, {a.byType, b.byType}} {
			for name, tree := range trees[1].trees {
				if !slices.Equal(tree.Keys(), trees[0].trees[name].Keys()) {
					t.Errorf("the elements with %s differ", name)
				}
			}
		}
		for _, indexes := range [][2]*propertyIndex{{&a.nodeIndex, &b.nodeIndex}, {&a.relIndex, &b.relIndex}} {
			for key, tree := range indexes[1].trees {
				if !reflect.DeepEqual(tree.Items(), indexes[0].trees[key].Items()) {
					t.Errorf("the index of %v differs", key)
				}
			}
		}
	}
	compare()
	before := Clone(got)
	for _, g := range []*Graph{got, want} {
		must(g.SetNodeProp(4, "k", int64(77)))
		must(g.AdoptNode(1001, []string{"B"}, Properties{"k": int64(3)}))
		g.DeleteRel(7)
	}
	compare()
	if node := before.Node(4); node.Props["k"] == int64(77) {
		t.Error("a write changed the version before it")
	}

	if loader := NewLoader(); loader.AddNode(1, nil, nil) != nil || loader.AddNode(1, nil, nil) == nil || loader.AddRel(1, "R", 1, 1, nil) != nil || loader.AddRel(1, "R", 1, 1, nil) == nil {
		t.Error("an ID can be used twice")
	}
}
