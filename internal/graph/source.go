package graph

import (
	"sync"
	"sync/atomic"
)

// Two databases can give the same ID to different elements. So an element also
// has the number of its source: all versions of one graph, or a name from
// SourceNamed. Elements that belong to no graph have the source 0.
var lastSource atomic.Uint32

var namedSources = struct {
	sync.Mutex
	numbers map[string]uint32
}{numbers: map[string]uint32{}}

// SourceNamed returns the number for elements of a database on another server.
func SourceNamed(name string) uint32 {
	namedSources.Lock()
	defer namedSources.Unlock()
	number, known := namedSources.numbers[name]
	if !known {
		number = lastSource.Add(1)
		namedSources.numbers[name] = number
	}
	return number
}

// Same tells whether both are the same node, perhaps in different versions.
func (n *Node) Same(other *Node) bool { return n.ID == other.ID && n.Source == other.Source }

// Same tells whether both are the same relationship, perhaps in different versions.
func (r *Relationship) Same(other *Relationship) bool {
	return r.ID == other.ID && r.Source == other.Source
}

// Owns tells whether an element can be of this graph. It is false for an
// element that a query got from another database.
func (g *Graph) Owns(element any) bool {
	own, ok := g.e.(interface{ elementSource() uint32 })
	if !ok {
		return true
	}
	source := uint32(0)
	switch element := element.(type) {
	case *Node:
		if element != nil {
			source = element.Source
		}
	case *Relationship:
		if element != nil {
			source = element.Source
		}
	}
	return source == 0 || source == own.elementSource()
}

func (s *InMemoryStorage) elementSource() uint32 { return s.source }
