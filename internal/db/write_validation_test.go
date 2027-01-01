package db

import (
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TestWriteValidationMatchesTheWholeGraph compares the check of the written
// elements with that of the whole graph, for random writes.
func TestWriteValidationMatchesTheWholeGraph(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	values := []any{
		int64(1), 1.0, int64(2), "a", "b", true, math.NaN(), 0.0, math.Copysign(0, -1),
		[]any{int64(1)}, []any{1.0}, []any{"a", int64(2)}, nil, nil,
	}
	constraints := []uniqueConstraint{
		{Name: "u", Kind: "UNIQUE", EntityType: "NODE", Label: "A", Property: "x"},
		{Name: "k", Kind: "NODE_KEY", EntityType: "NODE", Label: "B", Properties: []string{"x", "y"}},
		{Name: "r", Kind: "RELATIONSHIP_UNIQUENESS", EntityType: "RELATIONSHIP", Label: "T", Properties: []string{"x", "y"}},
	}
	graphType := graphTypeCatalog{
		Nodes: []graphTypeElement{{Name: "C", ImpliedLabels: []string{"A"}, Properties: []graphTypeProperty{{Name: "y", Unique: true}}}},
		Relationships: []graphTypeElement{{
			Name: "S", SourceLabels: []string{"A"}, TargetLabels: []string{"B"},
			Properties: []graphTypeProperty{{Name: "x", Required: true}},
		}},
	}
	value := func() any { return values[random.Intn(len(values))] }
	properties := func() graph.Properties {
		created := graph.Properties{}
		for _, name := range []string{"x", "y"} {
			if v := value(); v != nil {
				created[name] = v
			}
		}
		return created
	}
	before := graph.New()
	before.Publish()
	rejected, accepted := map[string]int{}, 0
	for range 6000 {
		after := graph.Clone(before)
		for range 1 + random.Intn(3) {
			node, other := uint64(random.Intn(20)), uint64(random.Intn(20))
			label := string(rune('A' + random.Intn(3)))
			switch random.Intn(8) {
			case 0, 1:
				if after.NodeCount() < 15 {
					_, _ = after.AddNode([]string{label}, properties())
				}
			case 2, 3:
				if after.Node(node) != nil && after.Node(other) != nil && after.RelCount() < 15 {
					_, _ = after.AddRel(string(rune('S'+random.Intn(2))), node, other, properties())
				}
			case 4:
				_ = after.ReplaceNodeProps(node, properties())
			case 5:
				after.AddNodeLabel(node, label)
			case 6:
				after.RemoveNodeLabel(node, label)
			case 7:
				if random.Intn(3) == 0 && after.NodeCount() > 0 {
					_ = after.DeleteNode(after.AllNodeIDs()[0], true)
				}
			}
		}
		got := validateWrite(before, after, constraints, graphType)
		want := validateConstraints(everythingIn(after), constraints)
		if want == nil {
			want = validateGraphType(everythingIn(after), graphType)
		}
		if (got == nil) != (want == nil) {
			t.Fatalf("written elements: %v\nwhole graph: %v", got, want)
		}
		if got == nil {
			after.Publish()
			before, accepted = after, accepted+1
		} else {
			rejected[got.Error()]++
		}
	}
	if accepted < 500 || len(rejected) < 20 {
		t.Errorf("%d writes accepted, %d different errors", accepted, len(rejected))
	}
}

func TestDuplicatesOfReloadedValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "values.db")
	values := []string{
		"date('2024-01-02')", "datetime('2024-01-02T03:04:05Z')", "localtime('10:00')", "duration('P1D')",
		"point({x: 1, y: 2})", "[1, 2]", "[date('2024-01-02')]", "true", "'text'", "12345678901", "1.5",
		"uuid('123e4567-e89b-12d3-a456-426614174000')",
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustQuery(t, d, "CREATE CONSTRAINT FOR (n:V) REQUIRE n.v IS UNIQUE")
	for _, value := range values {
		mustQuery(t, d, "CYPHER 25 CREATE (:V {v: "+value+"})")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, value := range values {
		if _, err := d.Query("CYPHER 25 CREATE (:V {v: " + value + "})"); err == nil {
			t.Errorf("a second %s is accepted", value)
		}
	}
}

func TestConstrainedWritesDoNotDependOnTheSizeOfTheGraph(t *testing.T) {
	fastest := func(nodes int) time.Duration {
		d := openTestDB(t)
		mustQuery(t, d, "CREATE CONSTRAINT FOR (a:A) REQUIRE a.id IS UNIQUE")
		mustQuery(t, d, fmt.Sprintf("UNWIND range(1, %d) AS i CREATE (:A {id: i, name: 'n' + i})", nodes))
		best := time.Hour
		for i := range 10 {
			start := time.Now()
			mustQuery(t, d, fmt.Sprintf("CREATE (:A {id: %d})", nodes+i+1))
			best = min(best, time.Since(start))
		}
		return best
	}
	small, large := fastest(1_000), fastest(50_000)
	t.Log(small, large)
	// Reading all nodes takes hundreds of milliseconds, and a busy machine some.
	if large > 10*small+50*time.Millisecond {
		t.Errorf("a write takes %v with 1,000 nodes and %v with 50,000", small, large)
	}
}
