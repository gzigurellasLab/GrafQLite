package graph

import "testing"

func TestStatisticIsReadAgainAfterManyWrites(t *testing.T) {
	g := New()
	add := func(g *Graph, count int) {
		for range count {
			if _, err := g.AddNode([]string{"A"}, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	reads := 0
	count := func(g *Graph) int {
		return Statistic(g, g.NodeCountByLabel("A"), func() int {
			reads++
			return len(g.NodesByLabel("A"))
		}, "nodes", "A")
	}
	expect := func(name string, g *Graph, value, total int) {
		t.Helper()
		if got := count(g); got != value || reads != total {
			t.Fatalf("%s: got %d after %d reads, want %d after %d", name, got, reads, value, total)
		}
	}
	add(g, 10)
	expect("small", g, 10, 1)
	add(g, 1)
	expect("small after a write", g, 11, 2)
	add(g, 1989)
	expect("large", g, 2000, 3)
	add(g, 100)
	expect("large after few writes", g, 2000, 3)
	g.Publish()
	next := Clone(g)
	add(next, 50)
	expect("next version", next, 2000, 3)
	add(next, 100)
	expect("next version after many writes", next, 2250, 4)
	expect("version before", g, 2250, 4)
}

func TestRelCountByType(t *testing.T) {
	for name, g := range map[string]*Graph{"memory": New(), "dense": NewWithEngine(NewDense())} {
		a, err := g.AddNode([]string{"A"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if _, err := g.AddRel("R", a, a, nil); err != nil {
				t.Fatal(err)
			}
		}
		if got, none := g.RelCountByType("R"), g.RelCountByType("S"); got != 3 || none != 0 {
			t.Errorf("%s: got %d and %d, want 3 and 0", name, got, none)
		}
	}
}
