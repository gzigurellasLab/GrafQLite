package vectordb

import "math"

// builder makes the graph of an index from many vectors. Its nodes have the
// numbers from 1, so that slices take the place of the maps of an index, and
// it calculates the norm of each vector once.
type builder struct {
	config    Config
	vectors   [][]float32
	norms     []float64
	neighbors [][][]uint64 // of each layer that the node is on
	entry     uint64
	maxLevel  int

	seen   []uint32 // the last search that visited the node
	search layerSearch
	number uint32 // of the current search
	target uint64 // the node that the search is for
}

func newBuilder(config Config, ids []uint64, vectors map[uint64][]float32) *builder {
	n := len(ids) + 1
	b := &builder{config: config, vectors: make([][]float32, n), norms: make([]float64, n),
		neighbors: make([][][]uint64, n), maxLevel: -1, seen: make([]uint32, n)}
	for i, id := range ids {
		vector := vectors[id]
		var sum float64
		for _, x := range vector {
			sum += float64(x) * float64(x)
		}
		b.vectors[i+1], b.norms[i+1] = vector, math.Sqrt(sum)
	}
	b.search = layerSearch{
		neighbors: func(id uint64, layer int) []uint64 {
			if layers := b.neighbors[id]; layer < len(layers) {
				return layers[layer]
			}
			return nil
		},
		distance: func(id uint64) float64 { return b.distance(b.target, id) },
		visit: func(id uint64) bool {
			if b.seen[id] == b.number {
				return false
			}
			b.seen[id] = b.number
			return true
		},
		forget: func() {
			b.number++
			if b.number == 0 { // after 2^32 searches
				clear(b.seen)
				b.number = 1
			}
		},
	}
	return b
}

// distance gives the same as Distance.
func (b *builder) distance(x, y uint64) float64 {
	v, w := b.vectors[x], b.vectors[y]
	if b.config.Metric == L2 || b.config.Metric == InnerProduct || len(v) == 0 || len(v) != len(w) {
		return Distance(b.config.Metric, v, w)
	}
	if b.norms[x] == 0 || b.norms[y] == 0 {
		return math.Inf(1)
	}
	var dot float64
	for i, coordinate := range v {
		dot += float64(coordinate) * float64(w[i])
	}
	return 1 - min(1, max(-1, dot/(b.norms[x]*b.norms[y])))
}

func (b *builder) maxNeighbors(layer int) int {
	if layer == 0 {
		return b.config.M * 2
	}
	return b.config.M
}

// insert links a node on as many layers as levels says with the nearest nodes
// there, and them with it.
func (b *builder) insert(id uint64, levels int) {
	b.target = id
	layers := make([][]uint64, levels)
	for l := range layers {
		found := b.search.run(b.entry, b.maxLevel, l, min(b.config.EfConstruction, len(b.vectors)-1))
		onLayer := found[:0]
		for _, candidate := range found {
			if len(b.neighbors[candidate.id]) > l {
				onLayer = append(onLayer, candidate)
			}
		}
		layers[l] = nearest(onLayer, b.maxNeighbors(l))
	}
	b.neighbors[id] = layers
	for l := range layers {
		for _, neighbor := range layers[l] {
			b.link(neighbor, id, l)
		}
	}
	if levels-1 > b.maxLevel {
		b.entry, b.maxLevel = id, levels-1
	}
}

// link adds a neighbor to a node, and drops its farthest one if it has too many.
func (b *builder) link(node, neighbor uint64, l int) {
	list := append(b.neighbors[node][l], neighbor)
	if len(list) > b.maxNeighbors(l) {
		scored := make([]idDist, len(list))
		for i, id := range list {
			scored[i] = idDist{id, b.distance(node, id)}
		}
		list = nearest(scored, b.maxNeighbors(l))
	}
	b.neighbors[node][l] = list
}
