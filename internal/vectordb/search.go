package vectordb

import "slices"

type idDist struct {
	id uint64
	d  float64
}

// layerSearch is the core of the search in an HNSW graph, for an index and for
// a graph that is being built.
type layerSearch struct {
	neighbors func(id uint64, layer int) []uint64
	distance  func(id uint64) float64 // to what is searched for
	visit     func(id uint64) bool    // reports whether the node is new, and remembers it
	forget    func()                  // forgets the nodes of the layer before

	candidates, results distanceHeap // kept for the next layer
}

// run descends from the entry on the topmost layer to a layer and returns up
// to ef nodes, the nearest first. It keeps ef candidates on each layer above
// too, and not only the nearest: a walk to the nearest alone can end in a local
// minimum.
func (s *layerSearch) run(entry uint64, maxLevel, level, ef int) []idDist {
	if entry == 0 || ef <= 0 {
		return nil
	}
	for l := maxLevel; l > level; l-- {
		entry = s.layer(l, entry, ef)[0].id
	}
	return s.layer(level, entry, ef)
}

// layer expands the nearest node that is not expanded yet, until none is
// nearer than the ef nearest nodes found so far.
func (s *layerSearch) layer(l int, start uint64, ef int) []idDist {
	s.forget()
	s.visit(start)
	d := s.distance(start)
	s.candidates = append(s.candidates[:0], idDist{start, d})
	s.results = append(s.results[:0], idDist{start, -d}) // the farthest on top
	for len(s.candidates) > 0 {
		nearest := s.candidates.pop()
		if len(s.results) == ef && nearest.d >= -s.results[0].d {
			break
		}
		for _, id := range s.neighbors(nearest.id, l) {
			if !s.visit(id) {
				continue
			}
			d := s.distance(id)
			if len(s.results) == ef {
				if d > -s.results[0].d {
					continue
				}
				s.results.pop()
			}
			s.candidates.push(idDist{id, d})
			s.results.push(idDist{id, -d})
		}
	}
	out := make([]idDist, len(s.results))
	for i := range out {
		farthest := s.results.pop()
		out[i] = idDist{farthest.id, -farthest.d}
	}
	slices.Reverse(out)
	return out
}

// distanceHeap is a binary heap with the smallest distance on top.
type distanceHeap []idDist

func (h *distanceHeap) push(item idDist) {
	*h = append(*h, item)
	q := *h
	i := len(q) - 1
	for i > 0 {
		parent := (i - 1) / 2
		if q[parent].d <= item.d {
			break
		}
		q[i] = q[parent]
		i = parent
	}
	q[i] = item
}

func (h *distanceHeap) pop() idDist {
	q := *h
	top, last := q[0], q[len(q)-1]
	q = q[:len(q)-1]
	*h = q
	if len(q) == 0 {
		return top
	}
	i := 0
	for {
		child := 2*i + 1
		if child >= len(q) {
			break
		}
		if right := child + 1; right < len(q) && q[right].d < q[child].d {
			child = right
		}
		if q[child].d >= last.d {
			break
		}
		q[i] = q[child]
		i = child
	}
	q[i] = last
	return top
}
