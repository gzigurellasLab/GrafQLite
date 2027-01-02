package graph

import (
	"maps"
	"slices"
	"sync"

	"github.com/tidwall/btree"
)

// sharing guards the trees that several versions share while one of them makes
// its own copy, which marks the tree. Reading a tree needs no lock.
var sharing sync.Mutex

// elements holds the nodes or the relationships of a version.
type elements[T any] struct {
	tree *btree.Map[uint64, *T]
	// handedOut has the elements that callers got from this storage, which are
	// not in another version. Those in writable also have their own maps.
	handedOut map[uint64]*T
	writable  map[uint64]bool
	// changed has the elements that differ from the published version that this
	// one comes from: also those that are gone.
	changed *btree.Set[uint64]
	// recent has the elements written since the last Checkpoint, if there is one.
	recent *btree.Set[uint64]
	writes uint64 // in this version and in those before it
}

func newElements[T any]() elements[T] {
	return elements[T]{tree: &btree.Map[uint64, *T]{}, changed: &btree.Set[uint64]{}}
}

// share returns the same elements for another version. The caller holds sharing.
func (e *elements[T]) share() elements[T] {
	for id := range e.writable {
		unchanged := *e.handedOut[id] // the next write gives the element new maps
		e.tree.Set(id, &unchanged)
	}
	if e.writable != nil {
		e.writable = nil
	}
	return elements[T]{tree: e.tree.Copy(), changed: e.changed.Copy(), recent: copyIDs(e.recent), writes: e.writes}
}

func copyIDs(ids *btree.Set[uint64]) *btree.Set[uint64] {
	if ids == nil {
		return nil
	}
	return ids.Copy()
}

func (e *elements[T]) publish() {
	e.handedOut, e.writable, e.recent, e.changed = nil, nil, nil, &btree.Set[uint64]{}
}

func (e *elements[T]) get(id uint64, published bool) *T {
	if element := e.handedOut[id]; element != nil {
		return element
	}
	element, _ := e.tree.Get(id)
	if element == nil || published {
		return element
	}
	return e.handOut(id, element)
}

func (e *elements[T]) handOut(id uint64, shared *T) *T {
	own := *shared
	if e.handedOut == nil {
		e.handedOut = map[uint64]*T{}
	}
	e.handedOut[id] = &own
	return &own
}

func (e *elements[T]) all(published bool) []*T {
	all := make([]*T, 0, e.tree.Len())
	e.tree.Scan(func(id uint64, _ *T) bool {
		all = append(all, e.get(id, published))
		return true
	})
	return all
}

// put stores an element that only this version has.
func (e *elements[T]) put(id uint64, element *T) {
	if e.handedOut == nil {
		e.handedOut = map[uint64]*T{}
	}
	if e.writable == nil {
		e.writable = map[uint64]bool{}
	}
	e.handedOut[id], e.writable[id] = element, true
	e.tree.Set(id, element)
	e.changed.Insert(id)
	if e.recent != nil {
		e.recent.Insert(id)
	}
	e.writes++
}

func (e *elements[T]) remove(id uint64) {
	delete(e.handedOut, id)
	delete(e.writable, id)
	e.tree.Delete(id)
	e.changed.Insert(id)
	if e.recent != nil {
		e.recent.Insert(id)
	}
	e.writes++
}

// writableNode returns the node of this version with its own labels and
// properties, or nil.
func (s *InMemoryStorage) writableNode(id uint64) *Node {
	s.published = false
	s.nodeIndex.touch(id)
	node := s.nodes.get(id, false)
	if node != nil && !s.nodes.writable[id] {
		node.Labels, node.Props = slices.Clone(node.Labels), maps.Clone(node.Props)
		s.nodes.put(id, node)
	}
	return node
}

func (s *InMemoryStorage) writableRel(id uint64) *Relationship {
	s.published = false
	s.relIndex.touch(id)
	relationship := s.rels.get(id, false)
	if relationship != nil && !s.rels.writable[id] {
		relationship.Props = maps.Clone(relationship.Props)
		s.rels.put(id, relationship)
	}
	return relationship
}

// sharedTrees is a map of trees that versions share until they write to them.
type sharedTrees[K comparable, T interface {
	Copy() T
	Len() int
}] struct {
	trees map[K]T
	own   map[K]bool // the trees that no other version has
}

// share returns the same trees for another version. The caller holds sharing.
func (t *sharedTrees[K, T]) share() sharedTrees[K, T] {
	if t.own != nil {
		t.own = nil
	}
	return sharedTrees[K, T]{trees: maps.Clone(t.trees)}
}

// writable returns the tree of the key for a write.
func (t *sharedTrees[K, T]) writable(key K, create func() T) T {
	if t.own[key] {
		return t.trees[key]
	}
	tree, exists := t.trees[key]
	if exists {
		sharing.Lock()
		tree = tree.Copy()
		sharing.Unlock()
	} else {
		tree = create()
	}
	if t.trees == nil {
		t.trees = map[K]T{}
	}
	if t.own == nil {
		t.own = map[K]bool{}
	}
	t.trees[key], t.own[key] = tree, true
	return tree
}

func (t *sharedTrees[K, T]) dropEmpty(key K) {
	if tree, exists := t.trees[key]; exists && tree.Len() == 0 {
		delete(t.trees, key)
		delete(t.own, key)
	}
}

func newIDs() *btree.Set[uint64] { return &btree.Set[uint64]{} }

func sortedIDs(ids *btree.Set[uint64]) []uint64 {
	if ids == nil {
		return []uint64{}
	}
	return ids.Keys()
}

// Clone returns the same graph for another version. It takes the same time for
// each size of the graph.
func (s *InMemoryStorage) Clone() StorageEngine {
	sharing.Lock()
	defer sharing.Unlock()
	return &InMemoryStorage{
		nodes:          s.nodes.share(),
		rels:           s.rels.share(),
		out:            s.out.Copy(),
		in:             s.in.Copy(),
		byLabel:        s.byLabel.share(),
		byType:         s.byType.share(),
		lateDeletes:    s.lateDeletes,
		leaving:        maps.Clone(s.leaving),
		typeOrder:      maps.Clone(s.typeOrder),
		nextNodeID:     s.nextNodeID,
		nextRelID:      s.nextRelID,
		reserved:       s.reserved,
		vectors:        s.vectors.Copy(),
		changedVectors: s.changedVectors.Copy(),
		recentVectors:  copyIDs(s.recentVectors),
		mark:           s.mark,
		ann:            s.ann,
		origin:         s.origin,
		source:         s.source,
		stats:          s.stats,
		nodeIndex:      s.nodeIndex.share(),
		relIndex:       s.relIndex.share(),
	}
}

// Publish prepares the version for concurrent readers: it builds the property
// indexes, if they are missing, and hands out the shared elements from now on.
func (s *InMemoryStorage) Publish() {
	if s.published {
		return
	}
	var building sync.WaitGroup
	building.Go(s.buildNodeIndex)
	building.Go(s.buildRelIndex)
	building.Wait()
	s.nodes.publish()
	s.rels.publish()
	s.byLabel.own, s.byType.own = nil, nil
	s.nodeIndex.publish()
	s.relIndex.publish()
	s.changedVectors, s.recentVectors, s.mark = &btree.Set[uint64]{}, nil, nil
	s.origin, s.published = new(int), true
}

// Checkpoint returns a copy of the graph. ChangedElements between the copy and
// the graph gives only what is written from now on.
func (g *Graph) Checkpoint() *Graph {
	if s, ok := g.e.(*InMemoryStorage); ok {
		s.mark = new(int)
		s.nodes.recent, s.rels.recent, s.recentVectors = newIDs(), newIDs(), newIDs()
	}
	return Clone(g)
}

// ChangedElements returns the IDs of the nodes, relationships and vectors that
// can differ between two versions, in order. It reports false if the versions
// have no published version in common or belong to another engine.
func ChangedElements(before, after *Graph) (nodes, rels, vectors []uint64, known bool) {
	a, _ := before.e.(*InMemoryStorage)
	b, _ := after.e.(*InMemoryStorage)
	if a == nil || b == nil || a.origin != b.origin {
		return nil, nil, nil, false
	}
	union := func(a, b *btree.Set[uint64]) []uint64 {
		all := slices.Concat(a.Keys(), b.Keys())
		slices.Sort(all)
		return slices.Compact(all)
	}
	if a.mark != nil && a.mark == b.mark {
		return union(a.nodes.recent, b.nodes.recent), union(a.rels.recent, b.rels.recent), union(a.recentVectors, b.recentVectors), true
	}
	return union(a.nodes.changed, b.nodes.changed), union(a.rels.changed, b.rels.changed), union(a.changedVectors, b.changedVectors), true
}
