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

type spatialTestPoint struct {
	x, y, z float64
	srid    int64
	hasZ    bool
}

func (p spatialTestPoint) SpatialCoordinates() (x, y, z float64, srid int64, hasZ bool) {
	return p.x, p.y, p.z, p.srid, p.hasZ
}

func (p spatialTestPoint) TemporalString() string { return "point-test" }

func TestSpatialPointCandidatesAndMutationInvalidation(t *testing.T) {
	for name, engine := range map[string]StorageEngine{"memory": NewEngine(), "dense": NewDense()} {
		t.Run(name, func(t *testing.T) {
			g := NewWithEngine(engine)
			id, err := g.AddNode([]string{"Place"}, Properties{"location": spatialTestPoint{x: 1, y: 2, srid: 7203}})
			if err != nil {
				t.Fatal(err)
			}
			ids, supported := g.NodeIDsByLabelPropSpatialBox("Place", "location", 7203, false, 0, 2, 1, 3, 0, 0)
			if !supported || !reflect.DeepEqual(ids, []uint64{id}) {
				t.Fatalf("initial point candidates = %v, supported=%v", ids, supported)
			}
			if err := g.SetNodeProp(id, "location", spatialTestPoint{x: 10, y: 2, srid: 7203}); err != nil {
				t.Fatal(err)
			}
			ids, supported = g.NodeIDsByLabelPropSpatialBox("Place", "location", 7203, false, 0, 2, 1, 3, 0, 0)
			if !supported || len(ids) != 0 {
				t.Fatalf("stale point candidates after update = %v, supported=%v", ids, supported)
			}
			ids, supported = g.NodeIDsByLabelPropSpatialBox("Place", "location", 7203, false, 9, 11, 1, 3, 0, 0)
			if !supported || !reflect.DeepEqual(ids, []uint64{id}) {
				t.Fatalf("updated point candidates = %v, supported=%v", ids, supported)
			}
			clone := NewWithEngine(g.Engine().Clone())
			ids, supported = clone.NodeIDsByLabelPropSpatialBox("Place", "location", 7203, false, 9, 11, 1, 3, 0, 0)
			if !supported || !reflect.DeepEqual(ids, []uint64{id}) {
				t.Fatalf("cloned-engine point candidates = %v, supported=%v", ids, supported)
			}
		})
	}
}

func TestSpatialRelationshipCandidatesAndMutationInvalidation(t *testing.T) {
	for name, engine := range map[string]StorageEngine{"memory": NewEngine(), "dense": NewDense()} {
		t.Run(name, func(t *testing.T) {
			g := NewWithEngine(engine)
			a, err := g.AddNode(nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			b, err := g.AddNode(nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			rid, err := g.AddRel("ROUTE", a, b, Properties{"location": spatialTestPoint{x: 1, y: 2, srid: 7203}})
			if err != nil {
				t.Fatal(err)
			}
			ids, supported := g.RelIDsByTypePropSpatialBox("ROUTE", "location", 7203, false, 0, 2, 1, 3, 0, 0)
			if !supported || !reflect.DeepEqual(ids, []uint64{rid}) {
				t.Fatalf("initial relationship point candidates = %v, supported=%v", ids, supported)
			}
			if err := g.SetRelProp(rid, "location", spatialTestPoint{x: 10, y: 2, srid: 7203}); err != nil {
				t.Fatal(err)
			}
			ids, supported = g.RelIDsByTypePropSpatialBox("ROUTE", "location", 7203, false, 0, 2, 1, 3, 0, 0)
			if !supported || len(ids) != 0 {
				t.Fatalf("stale relationship point candidates = %v, supported=%v", ids, supported)
			}
			ids, supported = g.RelIDsByTypePropSpatialBox("ROUTE", "location", 7203, false, 9, 11, 1, 3, 0, 0)
			if !supported || !reflect.DeepEqual(ids, []uint64{rid}) {
				t.Fatalf("updated relationship point candidates = %v, supported=%v", ids, supported)
			}
		})
	}
}

func TestNodePropertyRangeIndexSemanticsAndInvalidation(t *testing.T) {
	g := New()
	values := []int64{1, 2, 3, 4, 5, 9007199254740992, 9007199254740993}
	for _, value := range values {
		if _, err := g.AddNode([]string{"N"}, Properties{"value": value}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		operator string
		bound    int64
		want     []uint64
	}{
		{"<", 3, []uint64{0, 1}},
		{"<=", 3, []uint64{0, 1, 2}},
		{">", 3, []uint64{3, 4, 5, 6}},
		{">=", 3, []uint64{2, 3, 4, 5, 6}},
		{">", 9007199254740992, []uint64{6}},
		{"<", 9007199254740993, []uint64{0, 1, 2, 3, 4, 5}},
	} {
		if got := g.NodeIDsByLabelPropRange("N", "value", tc.operator, tc.bound); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("node range %s %d = %v, want %v", tc.operator, tc.bound, got, tc.want)
		}
	}
	if got := g.NodeIDsByLabelPropRange("N", "value", ">=", "3"); len(got) != 0 {
		t.Fatalf("numeric range matched a string bound: %v", got)
	}

	if err := g.SetNodeProp(2, "value", int64(9007199254740994)); err != nil {
		t.Fatal(err)
	}
	if got := g.NodeIDsByLabelPropRange("N", "value", ">", int64(5)); !reflect.DeepEqual(got, []uint64{5, 6, 2}) {
		t.Fatalf("node range stale after property update: %v", got)
	}
	g.RemoveNodeProp(2, "value")
	if got := g.NodeIDsByLabelPropRange("N", "value", ">", int64(5)); !reflect.DeepEqual(got, []uint64{5, 6}) {
		t.Fatalf("node range stale after property removal: %v", got)
	}
}

func TestRelationshipPropertyRangeIndexSemanticsAndInvalidation(t *testing.T) {
	g := New()
	a, _ := g.AddNode([]string{"N"}, nil)
	b, _ := g.AddNode([]string{"N"}, nil)
	for value := int64(1); value <= 5; value++ {
		if _, err := g.AddRel("R", a, b, Properties{"value": value}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		operator string
		want     []uint64
	}{
		{"<", []uint64{0, 1}},
		{"<=", []uint64{0, 1, 2}},
		{">", []uint64{3, 4}},
		{">=", []uint64{2, 3, 4}},
	} {
		if got := g.RelIDsByTypePropRange("R", "value", tc.operator, int64(3)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("relationship range %s 3 = %v, want %v", tc.operator, got, tc.want)
		}
	}
	if err := g.SetRelProp(2, "value", int64(10)); err != nil {
		t.Fatal(err)
	}
	if got := g.RelIDsByTypePropRange("R", "value", ">", int64(5)); !reflect.DeepEqual(got, []uint64{2}) {
		t.Fatalf("relationship range stale after property update: %v", got)
	}
	g.RemoveRelProp(2, "value")
	if got := g.RelIDsByTypePropRange("R", "value", ">", int64(5)); len(got) != 0 {
		t.Fatalf("relationship range stale after property removal: %v", got)
	}
}

func TestDenseRangePropertyPostingsTrackMutations(t *testing.T) {
	g := NewWithEngine(NewDense())
	for value := int64(0); value < 5; value++ {
		if _, err := g.AddNode([]string{"N"}, Properties{"value": value}); err != nil {
			t.Fatal(err)
		}
	}
	if got := g.NodeIDsByLabelPropRange("N", "value", ">", int64(2)); !reflect.DeepEqual(got, []uint64{3, 4}) {
		t.Fatalf("dense initial node range = %v", got)
	}
	if err := g.SetNodeProp(1, "value", int64(9)); err != nil {
		t.Fatal(err)
	}
	if got := g.NodeIDsByLabelPropRange("N", "value", ">", int64(2)); !reflect.DeepEqual(got, []uint64{3, 4, 1}) {
		t.Fatalf("dense node range stale or unordered after update: %v", got)
	}
	g.RemoveNodeProp(3, "value")
	if got := g.NodeIDsByLabelPropRange("N", "value", ">", int64(2)); !reflect.DeepEqual(got, []uint64{4, 1}) {
		t.Fatalf("dense node range stale after removal: %v", got)
	}

	for value := int64(0); value < 4; value++ {
		if _, err := g.AddRel("R", 0, 4, Properties{"weight": value}); err != nil {
			t.Fatal(err)
		}
	}
	if got := g.RelIDsByTypePropRange("R", "weight", ">=", int64(2)); !reflect.DeepEqual(got, []uint64{2, 3}) {
		t.Fatalf("dense initial relationship range = %v", got)
	}
	if err := g.SetRelProp(0, "weight", int64(5)); err != nil {
		t.Fatal(err)
	}
	if got := g.RelIDsByTypePropRange("R", "weight", ">=", int64(2)); !reflect.DeepEqual(got, []uint64{2, 3, 0}) {
		t.Fatalf("dense relationship range stale or unordered after update: %v", got)
	}
	g.RemoveRelProp(2, "weight")
	if got := g.RelIDsByTypePropRange("R", "weight", ">=", int64(2)); !reflect.DeepEqual(got, []uint64{3, 0}) {
		t.Fatalf("dense relationship range stale after removal: %v", got)
	}
}

func TestNodeIDsByLabelPropsIntersectsPostingsWithoutMutatingThem(t *testing.T) {
	g := New()
	for _, props := range []Properties{
		{"tenant": "acme", "email": "ada@example.com"},
		{"tenant": "acme", "email": "grace@example.com"},
		{"tenant": "other", "email": "ada@example.com"},
	} {
		if _, err := g.AddNode([]string{"User"}, props); err != nil {
			t.Fatal(err)
		}
	}
	want := []uint64{0}
	for attempt := 0; attempt < 2; attempt++ {
		got := g.NodeIDsByLabelProps("User", map[string]any{"tenant": "acme", "email": "ada@example.com"})
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("composite point lookup = %v, want %v", got, want)
		}
	}
	if got := g.NodeIDsByLabelProp("User", "tenant", "acme"); !reflect.DeepEqual(got, []uint64{0, 1}) {
		t.Fatalf("composite lookup mutated tenant posting list: %v", got)
	}
}

func TestRelationshipPropertyPostingsTrackMutations(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func() *Graph
	}{
		{"in-memory", func() *Graph { return New() }},
		{"dense", func() *Graph { return NewWithEngine(NewDense()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := tc.new()
			a, _ := g.AddNode([]string{"N"}, nil)
			b, _ := g.AddNode([]string{"N"}, nil)
			c, _ := g.AddNode([]string{"N"}, nil)
			first, err := g.AddRel("KNOWS", a, b, Properties{"tenant": "acme", "email": "ada@example.com"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.AddRel("KNOWS", a, c, Properties{"tenant": "other", "email": "ada@example.com"}); err != nil {
				t.Fatal(err)
			}
			if got := g.RelIDsByTypeProps("KNOWS", map[string]any{"tenant": "acme", "email": "ada@example.com"}); !reflect.DeepEqual(got, []uint64{first}) {
				t.Fatalf("composite relationship lookup = %v, want [%d]", got, first)
			}
			if err := g.SetRelProp(first, "tenant", "updated"); err != nil {
				t.Fatal(err)
			}
			if got := g.RelIDsByTypeProp("KNOWS", "tenant", "acme"); len(got) != 0 {
				t.Fatalf("relationship posting stale after SetRelProp: %v", got)
			}
			if err := g.ReplaceRelProps(first, Properties{"tenant": "new", "email": "ada@example.com"}); err != nil {
				t.Fatal(err)
			}
			if got := g.RelIDsByTypeProps("KNOWS", map[string]any{"tenant": "new", "email": "ada@example.com"}); !reflect.DeepEqual(got, []uint64{first}) {
				t.Fatalf("relationship posting stale after ReplaceRelProps: %v", got)
			}
			g.RemoveRelProp(first, "tenant")
			if got := g.RelIDsByTypeProp("KNOWS", "tenant", "new"); len(got) != 0 {
				t.Fatalf("relationship posting stale after RemoveRelProp: %v", got)
			}
		})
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
