package vectordb

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"testing"
)

// topology returns a digest of the graph of an index.
func topology(ix *Index) string {
	hash := fnv.New64a()
	ids := make([]uint64, 0, len(ix.levels))
	for id := range ix.levels {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		fmt.Fprintln(hash, id, ix.levels[id], ix.neighbors[id])
	}
	return fmt.Sprintf("%d %d %x", ix.entry, ix.maxLevel, hash.Sum64())
}

// TestRebuildGraph fixes the graphs that a bulk build gives. A change of the
// build that is only about speed keeps them.
func TestRebuildGraph(t *testing.T) {
	for _, test := range []struct {
		n, dim int
		config Config
		want   string
	}{
		{1, 4, Config{}, "4 0 4a81b1f0c400468a"},
		{40, 3, Config{M: 4, EfConstruction: 100}, "88 2 9a978dae3dff345d"},
		{1500, 16, Config{}, "2776 2 830af9622e58ec09"},
		{1500, 16, Config{Metric: L2}, "2776 2 f22e3acd764c0112"},
		{1500, 16, Config{Metric: InnerProduct}, "2776 2 ad4deb2323f94977"},
		{1200, 8, Config{M: 5, EfConstruction: 20}, "3178 5 b72b04e6f825f5a9"},
	} {
		vectors, _ := genVectors(test.n, test.dim, rand.New(rand.NewPCG(1, uint64(test.n))))
		store := New("", test.dim)
		for id, vector := range vectors {
			if err := store.Put(id*3, vector); err != nil {
				t.Fatal(err)
			}
		}
		index := NewIndex(test.config, store)
		index.Rebuild()
		if got := topology(index); got != test.want {
			t.Errorf("%d vectors, %+v: %q", test.n, test.config, got)
		}
	}
}
