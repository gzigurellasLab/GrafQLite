package graph

import (
	"cmp"
	"maps"
	"slices"
	"sync"

	"github.com/tidwall/btree"
)

// InMemoryStorage is the default, fully in-memory implementation of StorageEngine.
//
// The versions of a graph share what did not change: a clone copies only the
// parts of the trees that it writes. An element in a tree never changes. The
// first access to it through a storage that is not published makes a copy for
// this storage, so that a caller that holds an element sees later writes to it.
type InMemoryStorage struct {
	nodes elements[Node]
	rels  elements[Relationship]

	out     *btree.BTreeG[incidence]
	in      *btree.BTreeG[incidence]
	byLabel sharedTrees[string, *btree.Set[uint64]]
	byType  sharedTrees[string, *btree.Set[uint64]]

	typeOrder map[string]int
	// leaving has the deleted nodes that still have relationships. Without
	// lateDeletes, such a node cannot be deleted.
	leaving     map[uint64]bool
	lateDeletes bool
	nextNodeID  uint64
	nextRelID   uint64
	reserved    *reservedIDs // shared by all versions

	vectors        *btree.Map[uint64, []float32] // embeddings by node ID
	changedVectors *btree.Set[uint64]
	recentVectors  *btree.Set[uint64] // since the last Checkpoint
	mark           *int               // identifies the last Checkpoint
	ann            *annCache          // the HNSW indexes of these vectors

	// published marks a version that concurrent readers use.
	published bool
	// origin identifies the published version that the changed elements of all
	// storages with the same origin refer to.
	origin *int
	source uint32 // of the elements
	stats  *statistics

	nodeIndex propertyIndex
	relIndex  propertyIndex
}

// incidence is a relationship at one of its ends. A tree orders the
// relationships of a node by the other end, and then by ID.
type incidence struct{ node, other, rel uint64 }

func compareIncidences(a, b incidence) int {
	return cmp.Or(cmp.Compare(a.node, b.node), cmp.Compare(a.other, b.other), cmp.Compare(a.rel, b.rel))
}

func incidenceLess(a, b incidence) bool { return compareIncidences(a, b) < 0 }

func newIncidences() *btree.BTreeG[incidence] {
	return btree.NewBTreeGOptions(incidenceLess, btree.Options{NoLocks: true})
}

func newInMemory() *InMemoryStorage {
	return &InMemoryStorage{
		nodes:          newElements[Node](),
		rels:           newElements[Relationship](),
		out:            newIncidences(),
		in:             newIncidences(),
		typeOrder:      map[string]int{},
		reserved:       &reservedIDs{},
		vectors:        &btree.Map[uint64, []float32]{},
		changedVectors: &btree.Set[uint64]{},
		ann:            newAnnCache(),
		origin:         new(int),
		source:         lastSource.Add(1),
		stats:          &statistics{},
		nodeIndex:      propertyIndex{searching: &sync.Mutex{}},
		relIndex:       propertyIndex{searching: &sync.Mutex{}},
	}
}

// incident calls visit for the relationships at one end of a node, ordered by
// their other end.
func incident(tree *btree.BTreeG[incidence], node uint64, visit func(other, rel uint64)) {
	tree.Ascend(incidence{node: node}, func(at incidence) bool {
		if at.node == node {
			visit(at.other, at.rel)
		}
		return at.node == node
	})
}

func hasIncident(tree *btree.BTreeG[incidence], node uint64) (found bool) {
	tree.Ascend(incidence{node: node}, func(at incidence) bool {
		found = at.node == node
		return false
	})
	return found
}

// GetRelationshipTypeGroupsBefore reports how many distinct incident type
// groups precede typ in token-creation order. Incoming and outgoing edges of
// the same type occupy one Neo4j relationship group.
func (s *InMemoryStorage) GetRelationshipTypeGroupsBefore(id uint64, typ string) int64 {
	targetOrder, ok := s.typeOrder[typ]
	if !ok {
		return 0
	}
	seen := make(map[string]struct{})
	for _, tree := range []*btree.BTreeG[incidence]{s.out, s.in} {
		incident(tree, id, func(_, relID uint64) {
			if relationship := s.GetRel(relID); s.typeOrder[relationship.Type] < targetOrder {
				seen[relationship.Type] = struct{}{}
			}
		})
	}
	return int64(len(seen))
}

// NewInMemory returns a fresh in-memory storage engine. It is the default backend and doubles as a base type that custom
// engines can embed or replace when injecting via db.OpenWith / storage.OpenDurableWith.
func NewInMemory() *InMemoryStorage { return newInMemory() }

// NewEngine returns a fresh default (in-memory) storage engine, for callers that want to build a graph directly with an
// explicit engine via NewWithEngine.
func NewEngine() StorageEngine { return newInMemory() }

// --- Reads ---------------------------------------------------------------

func (s *InMemoryStorage) GetNode(id uint64) *Node { return s.nodes.get(id, s.published) }

// GetRel returns the relationship with the given ID, or nil.
func (s *InMemoryStorage) GetRel(id uint64) *Relationship { return s.rels.get(id, s.published) }

func (s *InMemoryStorage) NodeCount() int     { return s.nodes.tree.Len() - len(s.leaving) }
func (s *InMemoryStorage) RelCount() int      { return s.rels.tree.Len() }
func (s *InMemoryStorage) NextNodeID() uint64 { return s.nextNodeID }
func (s *InMemoryStorage) NextRelID() uint64  { return s.nextRelID }

// ScanNodesByLabel returns the IDs of all nodes carrying label, in order.
func (s *InMemoryStorage) ScanNodesByLabel(label string) []uint64 {
	return sortedIDs(s.byLabel.trees[label])
}

// ScanRelsByType returns the IDs of all relationships of type typ, in order.
func (s *InMemoryStorage) ScanRelsByType(typ string) []uint64 { return sortedIDs(s.byType.trees[typ]) }

// NodeIDsFrom returns up to count IDs of nodes in order, beginning with from,
// of a label or, if it is "", of all nodes.
func (s *InMemoryStorage) NodeIDsFrom(label string, from uint64, count int) []uint64 {
	if label == "" {
		return keysFrom(s.nodes.tree, s.leaving, from, count)
	}
	return membersFrom(s.byLabel.trees[label], from, count)
}

// RelIDsFrom is NodeIDsFrom for the relationships of a type.
func (s *InMemoryStorage) RelIDsFrom(typ string, from uint64, count int) []uint64 {
	if typ == "" {
		return keysFrom(s.rels.tree, nil, from, count)
	}
	return membersFrom(s.byType.trees[typ], from, count)
}

func keysFrom[T any](tree *btree.Map[uint64, *T], except map[uint64]bool, from uint64, count int) []uint64 {
	var ids []uint64
	tree.Ascend(from, func(id uint64, _ *T) bool {
		if len(ids) < count && !except[id] {
			ids = append(ids, id)
		}
		return len(ids) < count
	})
	return ids
}

func membersFrom(tree *btree.Set[uint64], from uint64, count int) []uint64 {
	var ids []uint64
	if tree != nil {
		tree.Ascend(from, func(id uint64) bool {
			if len(ids) < count {
				ids = append(ids, id)
			}
			return len(ids) < count
		})
	}
	return ids
}

// AllNodeIDs returns the IDs of all nodes, in order.
func (s *InMemoryStorage) AllNodeIDs() []uint64 {
	return keysFrom(s.nodes.tree, s.leaving, 0, s.NodeCount())
}

// AllRelIDs returns the IDs of all relationships, in order.
func (s *InMemoryStorage) AllRelIDs() []uint64 { return s.rels.tree.Keys() }

// Nodes returns all nodes in the order of their IDs.
func (s *InMemoryStorage) Nodes() []*Node {
	nodes := s.nodes.all(s.published)
	if len(s.leaving) > 0 {
		nodes = slices.DeleteFunc(nodes, func(node *Node) bool { return node.Deleted })
	}
	return nodes
}

// Rels returns all relationships in the order of their IDs.
func (s *InMemoryStorage) Rels() []*Relationship { return s.rels.all(s.published) }

// Labels returns the distinct labels present in the storage, sorted.
func (s *InMemoryStorage) Labels() []string { return slices.Sorted(maps.Keys(s.byLabel.trees)) }

// Types returns the distinct relationship types present, sorted.
func (s *InMemoryStorage) Types() []string { return slices.Sorted(maps.Keys(s.byType.trees)) }

// GetNeighbors returns relationships touching id in the given direction, optionally filtered by relationship type
// (empty matches any). For Either both orientations are returned and r.Start/End reflect the stored orientation.
func (s *InMemoryStorage) GetNeighbors(id uint64, dir Direction, typ string) []*Relationship {
	var found []*Relationship
	collect := func(relID uint64) {
		if relationship := s.GetRel(relID); typ == "" || relationship.Type == typ {
			found = append(found, relationship)
		}
	}
	if dir != Incoming {
		incident(s.out, id, func(_, relID uint64) { collect(relID) })
	}
	if dir != Outgoing {
		incident(s.in, id, func(other, relID uint64) {
			if dir == Incoming || other != id { // a loop is also outgoing
				collect(relID)
			}
		})
	}
	sortByID(found)
	return found
}

// Degree counts relationships without collecting them.
func (s *InMemoryStorage) Degree(id uint64, dir Direction, types []string) (count int) {
	add := func(relID uint64) {
		if len(types) == 0 || slices.Contains(types, s.GetRel(relID).Type) {
			count++
		}
	}
	if dir != Incoming {
		incident(s.out, id, func(_, relID uint64) { add(relID) })
	}
	if dir != Outgoing {
		incident(s.in, id, func(other, relID uint64) {
			if dir == Incoming || other != id { // a loop is also outgoing
				add(relID)
			}
		})
	}
	return count
}

func sortByID(relationships []*Relationship) {
	slices.SortFunc(relationships, func(a, b *Relationship) int { return cmp.Compare(a.ID, b.ID) })
}

// GetRelationshipsBetween returns only the relationships connecting the two
// supplied endpoints in the requested pattern direction, without reading the
// other relationships of the nodes.
func (s *InMemoryStorage) GetRelationshipsBetween(start, end uint64, dir Direction, typ string) []*Relationship {
	found := make([]*Relationship, 0)
	collect := func(start, end uint64) {
		s.out.Ascend(incidence{node: start, other: end}, func(at incidence) bool {
			if at.node != start || at.other != end {
				return false
			}
			if relationship := s.GetRel(at.rel); typ == "" || relationship.Type == typ {
				found = append(found, relationship)
			}
			return true
		})
	}
	if dir != Incoming {
		collect(start, end)
	}
	if dir == Incoming || dir == Either && start != end {
		collect(end, start)
	}
	sortByID(found)
	return found
}
