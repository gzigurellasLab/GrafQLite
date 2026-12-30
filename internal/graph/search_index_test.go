package graph

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func testPoint(x, y float64) storedPoint { return storedPoint{x: x, y: y, srid: 7203} }

// A write changes the text and point indexes, and does not make the next search
// build them again.
func TestSearchesAfterAWriteReuseTheirIndexes(t *testing.T) {
	const size = 5000
	storage := NewInMemory()
	for i := range size {
		properties := Properties{"name": fmt.Sprint("n", i), "at": testPoint(float64(i), 0)}
		if err := storage.AdoptNode(uint64(i), []string{"A"}, properties); err != nil {
			t.Fatal(err)
		}
		if err := storage.AdoptRel(uint64(i), "N", uint64(i), 0, properties); err != nil {
			t.Fatal(err)
		}
	}
	storage.Publish()
	searches := map[string]func(*InMemoryStorage) []uint64{
		"texts of nodes":         func(s *InMemoryStorage) []uint64 { return s.NodeIDsByLabelPropText("A", "name", "CONTAINS", "zz") },
		"texts of relationships": func(s *InMemoryStorage) []uint64 { return s.RelIDsByTypePropText("N", "name", "CONTAINS", "zz") },
		"points of nodes": func(s *InMemoryStorage) []uint64 {
			return s.NodeIDsByLabelPropSpatialBox("A", "at", 7203, false, -5, -1, -1, 1, 0, 0)
		},
		"points of relationships": func(s *InMemoryStorage) []uint64 {
			return s.RelIDsByTypePropSpatialBox("N", "at", 7203, false, -5, -1, -1, 1, 0, 0)
		},
	}
	for name, search := range searches {
		if got := search(storage); len(got) != 0 {
			t.Fatalf("%s: %v before the write", name, got)
		}
	}
	allocations := testing.AllocsPerRun(1, func() {
		next := storage.Clone().(*InMemoryStorage)
		for _, id := range []uint64{7, 8} {
			for key, value := range map[string]any{"name": "zz", "at": testPoint(-2, 0)} {
				if err := next.SetNodeProp(id, key, value); err != nil {
					t.Fatal(err)
				}
				if err := next.SetRelProp(id, key, value); err != nil {
					t.Fatal(err)
				}
			}
		}
		next.Publish()
		for name, search := range searches {
			if got := search(next); !slices.Equal(got, []uint64{7, 8}) {
				t.Fatalf("%s: %v after the write", name, got)
			}
			if got := search(storage); len(got) != 0 {
				t.Fatalf("%s: %v in the version before the write", name, got)
			}
		}
	})
	if allocations > size {
		t.Errorf("a write and the next searches make %v allocations", allocations)
	}
}

// After random writes the indexes of each version find the same elements as
// those of a graph that never had others.
func TestSearchIndexesFollowWrites(t *testing.T) {
	random := rand.New(rand.NewPCG(4, 2))
	text := func() string {
		letters := []rune("abcè𝄞")
		var b strings.Builder
		for range random.IntN(5) {
			b.WriteRune(letters[random.IntN(len(letters))])
		}
		return b.String()
	}
	value := func() any {
		switch random.IntN(5) {
		case 0:
			return int64(random.IntN(3))
		case 1, 2:
			return testPoint(float64(random.IntN(6)), float64(random.IntN(6)))
		}
		return text()
	}
	pick := func(items ...string) string { return items[random.IntN(len(items))] }
	compare := func(s *InMemoryStorage) {
		t.Helper()
		fresh := NewInMemory()
		for _, id := range s.AllNodeIDs() {
			node := s.GetNode(id)
			if err := fresh.AdoptNode(node.ID, node.Labels, node.Props); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range s.AllRelIDs() {
			relationship := s.GetRel(id)
			if err := fresh.AdoptRel(relationship.ID, relationship.Type, relationship.Start, relationship.End, relationship.Props); err != nil {
				t.Fatal(err)
			}
		}
		for range 6 {
			token, key, operator, needle := pick("A", "B"), pick("p", "q"), pick("STARTS WITH", "ENDS WITH", "CONTAINS"), text()
			box := [4]float64{float64(random.IntN(6)), float64(random.IntN(7)), float64(random.IntN(6)), float64(random.IntN(7))}
			search := func(s *InMemoryStorage) string {
				return fmt.Sprint(
					s.NodeIDsByLabelPropText(token, key, operator, needle), s.RelIDsByTypePropText(token, key, operator, needle),
					s.NodeIDsByLabelPropSpatialBox(token, key, 7203, false, box[0], box[1], box[2], box[3], 0, 0),
					s.RelIDsByTypePropSpatialBox(token, key, 7203, false, box[0], box[1], box[2], box[3], 0, 0))
			}
			if got, want := search(s), search(fresh); got != want {
				t.Fatalf("%s.%s %s %q in %v: %s, want %s", token, key, operator, needle, box, got, want)
			}
		}
	}
	versions := []*InMemoryStorage{NewInMemory()}
	for step := range 400 {
		from := versions[max(0, len(versions)-1-random.IntN(3))]
		next := from.Clone().(*InMemoryStorage)
		for range 1 + random.IntN(8) {
			nodes, rels := next.AllNodeIDs(), next.AllRelIDs()
			if len(nodes) < 3 || random.IntN(4) == 0 {
				node, err := next.AddNode([]string{pick("A", "B")}, Properties{"p": value(), "q": value()})
				if err == nil {
					_, err = next.AddRel(pick("A", "B"), node, node, Properties{"p": value(), "q": value()})
				}
				if err != nil {
					t.Fatal(err)
				}
				continue
			}
			node := nodes[random.IntN(len(nodes))]
			var err error
			switch random.IntN(9) {
			case 0, 1:
				err = next.SetNodeProp(node, pick("p", "q"), value())
			case 2:
				next.RemoveNodeProp(node, pick("p", "q"))
			case 3:
				next.AddNodeLabel(node, pick("A", "B"))
			case 4:
				next.RemoveNodeLabel(node, pick("A", "B"))
			case 5:
				err = next.ReplaceNodeProps(node, Properties{"p": value()})
			case 6:
				err = next.DeleteNode(node, true)
			default:
				if len(rels) != 0 {
					rel := rels[random.IntN(len(rels))]
					if random.IntN(2) == 0 {
						err = next.SetRelProp(rel, pick("p", "q"), value())
					} else {
						next.DeleteRel(rel)
					}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if random.IntN(6) == 0 {
				compare(next)
			}
		}
		next.Publish()
		versions = append(versions, next)
		compare(versions[max(0, step-random.IntN(4))])
		compare(next)
	}
}
