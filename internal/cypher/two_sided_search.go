package cypher

import "slices"

// oneSide is one of two searches for the shortest way between two nodes. Each
// goes from its own node towards the other.
type oneSide struct {
	distances map[uint64]int // from its node
	border    []uint64       // the nodes at the distance depth
	depth     int
	// neighbors returns the nodes one step further.
	neighbors func(node uint64) ([]uint64, error)
}

func newSide(node uint64, neighbors func(uint64) ([]uint64, error)) *oneSide {
	return &oneSide{distances: map[uint64]int{node: 0}, border: []uint64{node}, neighbors: neighbors}
}

// extend finds the nodes at the next distance.
func (s *oneSide) extend() error {
	border := s.border
	s.border = nil
	s.depth++
	for _, node := range border {
		found, err := s.neighbors(node)
		if err != nil {
			return err
		}
		for _, next := range found {
			if _, known := s.distances[next]; !known {
				s.distances[next] = s.depth
				s.border = append(s.border, next)
			}
		}
	}
	return nil
}

// shortestWay returns the length of the shortest way between the nodes of two
// searches, or -1 if there is none with at most the given length; -1 is no
// limit. The second search then has the distances of all nodes on such ways.
func shortestWay(forwards, back *oneSide, most int) (int, error) {
	for {
		nearer, other := forwards, back
		if len(back.border) < len(forwards.border) {
			nearer, other = back, forwards
		}
		if slices.ContainsFunc(nearer.border, func(node uint64) bool { _, known := other.distances[node]; return known }) {
			break
		}
		if len(nearer.border) == 0 || most >= 0 && forwards.depth+back.depth >= most {
			return -1, nil
		}
		if err := nearer.extend(); err != nil {
			return -1, err
		}
	}
	length := forwards.depth + back.depth
	for back.depth < length {
		back.border = slices.DeleteFunc(back.border, func(node uint64) bool {
			distance, known := forwards.distances[node]
			return !known || distance != length-back.depth
		})
		if err := back.extend(); err != nil {
			return -1, err
		}
	}
	return length, nil
}
