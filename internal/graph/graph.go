// Package graph defines the property-graph model used by the Cypher executor: nodes, relationships, labels, and
// properties. The concrete storage is abstracted behind StorageEngine (see engine.go); *Graph is a thin facade that
// keeps the historical method names stable while delegating every operation to the active engine. Today the default
// engine is InMemoryStorage; a disk backend can be injected later without changing any executor code.
package graph

import (
	"fmt"
	"slices"
	"sort"
)

// Value is a supported property value. Allowed concrete types: nil, bool, int64, float64, string (and lists of those).
type Value = any

// Properties is an ordered-agnostic key/value map attached to a graph element. Keys are non-empty strings.
type Properties = map[string]Value

// Node is a labeled, property-carrying vertex in the graph.
type Node struct {
	ID      uint64
	Labels  []string
	Props   Properties
	Deleted bool // set when removed; access after deletion is an error
}

// Relationship is a typed, directed edge between two nodes. Both endpoints are referenced by node ID.
type Relationship struct {
	ID           uint64
	Type         string
	Start        uint64
	End          uint64
	Props        Properties
	Deleted      bool  // set when removed; access after deletion is an error
	VirtualStart *Node `json:"-"`
	VirtualEnd   *Node `json:"-"`
}

// Direction selects traversal orientation.
type Direction int

const (
	// Outgoing follows Start -> End.
	Outgoing Direction = iota
	// Incoming follows End -> Start.
	Incoming
	// Either matches regardless of orientation.
	Either
)

func (d Direction) String() string {
	switch d {
	case Outgoing:
		return "->"
	case Incoming:
		return "<-"
	default:
		return "--"
	}
}

// Graph is the executor-facing property graph facade. It holds no element data itself; every operation delegates to
// the active StorageEngine (g.Engine()). Not safe for concurrent mutation — callers guard access via the DB layer.
type Graph struct {
	e              StorageEngine
	catalog        *IndexCatalog
	propertyDeltas map[PropertyDeltaKey]any
}

// PropertyDeltaKey identifies a numeric property update that can be rebased
// onto a newer snapshot at commit time.
type PropertyDeltaKey struct {
	Entity string
	ID     uint64
	Key    string
}

// New returns an empty in-memory graph (the default backend).
func New() *Graph { return &Graph{e: newInMemory()} }

// NewWithEngine wraps the supplied storage engine as a Graph. This is the injection point used by the database manager
// to select which backend backs the graph (in-memory today, disk later); the executor only ever sees this facade.
func NewWithEngine(e StorageEngine) *Graph { return &Graph{e: e} }

// SetIndexCatalog attaches the schema catalog shared by MVCC snapshots.
func (g *Graph) SetIndexCatalog(catalog *IndexCatalog) { g.catalog = catalog }
func (g *Graph) IndexCatalog() *IndexCatalog           { return g.catalog }

// Engine exposes the underlying storage engine for advanced callers (diffing, building a second view over the same
// data). Most executor code should use the Graph facade methods instead.
func (g *Graph) Engine() StorageEngine { return g.e }

// Begin starts an atomic write transaction over this graph's engine and returns it as a Graph Txn handle. Writes made
// through the returned Txn are invisible to other readers until Commit; Rollback discards them.
func (g *Graph) Begin() *Txn { return &Txn{e: g.e.Begin()} }

// --- Legacy read API (delegated) -----------------------------------------

// NodeCount returns the number of nodes in the graph.
func (g *Graph) NodeCount() int { return g.e.NodeCount() }

// RelCount returns the number of relationships in the graph.
func (g *Graph) RelCount() int { return g.e.RelCount() }

// NextNodeID returns the next node ID that AddNode will assign.
func (g *Graph) NextNodeID() uint64 { return g.e.NextNodeID() }

// NextRelID returns the next relationship ID that AddRel will assign.
func (g *Graph) NextRelID() uint64 { return g.e.NextRelID() }

// Node returns the node with the given ID, or nil.
func (g *Graph) Node(id uint64) *Node { return g.e.GetNode(id) }

// Rel returns the relationship with the given ID, or nil.
func (g *Graph) Rel(id uint64) *Relationship { return g.e.GetRel(id) }

// AllNodeIDs returns the IDs of every node currently in the graph, sorted for deterministic output.
func (g *Graph) AllNodeIDs() []uint64 { return g.e.AllNodeIDs() }

// ForEachNodeID invokes fn for every node ID without materializing an ID slice, avoiding a large temporary allocation at
// billion scale. Backends with contiguous IDs (the dense engine) iterate directly; others fall back to AllNodeIDs. Iteration
// stops early if fn returns false.
func (g *Graph) ForEachNodeID(fn func(id uint64) bool) {
	if d, ok := g.e.(*DenseStorage); ok {
		for id := uint64(0); id < uint64(d.nNodes); id++ {
			if !fn(id) {
				return
			}
		}
		return
	}
	for _, id := range g.AllNodeIDs() {
		if !fn(id) {
			return
		}
	}
}

// DenseEngine returns the underlying dense engine, or nil if this graph uses a different backend. It exists so callers can take
// allocation-free fast paths over the CSR layout at large scale.
func (g *Graph) DenseEngine() *DenseStorage {
	if d, ok := g.e.(*DenseStorage); ok {
		return d
	}
	return nil
}

// AllRelIDs returns the IDs of every relationship currently in the graph, sorted for deterministic output.
func (g *Graph) AllRelIDs() []uint64 { return g.e.AllRelIDs() }

// Nodes returns all nodes in unspecified order.
func (g *Graph) Nodes() []*Node { return g.e.Nodes() }

// Rels returns all relationships in unspecified order.
func (g *Graph) Rels() []*Relationship { return g.e.Rels() }

// --- Vector entity access (delegated) -------------------------------------

// SetVector stores v as the vector entity for node id, fixing this graph's vector dimensionality. See ErrDimMismatch for
// what happens when dimensions are mixed.
func (g *Graph) SetVector(id uint64, v []float32) error { return g.e.SetVector(id, v) }

// GetVector returns the vector entity for node id and whether it is present.
func (g *Graph) GetVector(id uint64) ([]float32, bool) { return g.e.GetVector(id) }

// DeleteVector removes the vector entity for node id (no-op when absent).
func (g *Graph) DeleteVector(id uint64) { g.e.DeleteVector(id) }

// AllVectors returns a copy of every stored vector keyed by node ID.
func (g *Graph) AllVectors() map[uint64][]float32 { return g.e.AllVectors() }

// SearchVector runs an approximate nearest-neighbour search over the graph's stored vectors, returning up to k hits
// nearest-first under query q.
func (g *Graph) SearchVector(q []float32, opts VectorQuery) ([]VectorHit, error) {
	return g.e.SearchVector(q, opts)
}

// NodesByLabel returns the IDs of all nodes carrying label.
func (g *Graph) NodesByLabel(label string) []uint64 { return g.e.ScanNodesByLabel(label) }

// NodeIDsFrom returns up to count IDs of nodes in order, beginning with from,
// of a label or, if it is "", of all nodes.
func (g *Graph) NodeIDsFrom(label string, from uint64, count int) []uint64 {
	if s, ok := g.e.(interface {
		NodeIDsFrom(string, uint64, int) []uint64
	}); ok {
		return s.NodeIDsFrom(label, from, count)
	}
	if label == "" {
		return idsFrom(g.AllNodeIDs(), from, count)
	}
	return idsFrom(g.NodesByLabel(label), from, count)
}

// RelIDsFrom is NodeIDsFrom for the relationships of a type.
func (g *Graph) RelIDsFrom(typ string, from uint64, count int) []uint64 {
	if s, ok := g.e.(interface {
		RelIDsFrom(string, uint64, int) []uint64
	}); ok {
		return s.RelIDsFrom(typ, from, count)
	}
	if typ == "" {
		return idsFrom(g.AllRelIDs(), from, count)
	}
	return idsFrom(g.RelIDsByType(typ), from, count)
}

func idsFrom(ids []uint64, from uint64, count int) []uint64 {
	at, _ := slices.BinarySearch(ids, from)
	return ids[at:min(len(ids), at+count)]
}

// RelIDsByType returns the IDs of all relationships of type typ.
func (g *Graph) RelIDsByType(typ string) []uint64 { return g.e.ScanRelsByType(typ) }

// Labels returns the distinct labels present in the graph, sorted.
func (g *Graph) Labels() []string { return g.e.Labels() }

// Types returns the distinct relationship types present, sorted.
func (g *Graph) Types() []string { return g.e.Types() }

// Neighbors returns relationships touching node id in the given direction, optionally filtered by relationship type
// (empty matches any). For Either both orientations are returned and r.Start/End reflect the stored orientation.
func (g *Graph) Neighbors(id uint64, dir Direction, typ string) []*Relationship {
	return g.e.GetNeighbors(id, dir, typ)
}

// RelationshipsBetweenNodes returns relationships matching a bound endpoint
// pair when the storage engine has a direct endpoint index. The boolean is
// false when callers should use the ordinary adjacency cursor instead.
func (g *Graph) RelationshipsBetweenNodes(start, end uint64, dir Direction, typ string) ([]*Relationship, bool) {
	if indexed, ok := g.e.(interface {
		GetRelationshipsBetween(uint64, uint64, Direction, string) []*Relationship
	}); ok {
		return indexed.GetRelationshipsBetween(start, end, dir, typ), true
	}
	return nil, false
}

// RelationshipTypeGroupsBefore returns the number of distinct relationship
// type groups on node id that precede typ in relationship-type token order.
// It is used by PROFILE accounting for SLOTTED typed adjacency expansion.
func (g *Graph) RelationshipTypeGroupsBefore(id uint64, typ string) int64 {
	if indexed, ok := g.e.(interface {
		GetRelationshipTypeGroupsBefore(uint64, string) int64
	}); ok {
		return indexed.GetRelationshipTypeGroupsBefore(id, typ)
	}
	return 0
}

// --- Legacy write API (delegated) ----------------------------------------

// AddNode inserts a node with labels and props, assigning it a fresh ID. The labels/props are copied; callers may keep
// mutating their own copies safely. Returns the assigned ID.
func (g *Graph) AddNode(labels []string, props Properties) (uint64, error) {
	return g.e.AddNode(labels, props)
}

// AdoptNode inserts a node with an explicit ID, rebuilding indexes and raising the next-ID counter if id is at or
// beyond it. Used by storage loaders to reconstruct a graph exactly.
func (g *Graph) AdoptNode(id uint64, labels []string, props Properties) error {
	return g.e.AdoptNode(id, labels, props)
}

// AddRel inserts a relationship of the given type between start and end, assigning a fresh ID. Endpoints need not exist
// yet (dangling edges are permitted to keep storage simple), but traversal only surfaces them when both endpoints exist.
func (g *Graph) AddRel(typ string, start, end uint64, props Properties) (uint64, error) {
	return g.e.AddRel(typ, start, end, props)
}

// AdoptRel inserts a relationship with an explicit ID, rebuilding adjacency and type indexes and raising the next-ID
// counter as needed. Used by storage loaders.
func (g *Graph) AdoptRel(id uint64, typ string, start, end uint64, props Properties) error {
	return g.e.AdoptRel(id, typ, start, end, props)
}

// SetNodeProp sets (or adds) a property on a node after validating the value.
func (g *Graph) SetNodeProp(id uint64, key string, val any) error {
	return g.e.SetNodeProp(id, key, val)
}

// RemoveNodeProp removes a property from a node (no-op if absent).
func (g *Graph) RemoveNodeProp(id uint64, key string) { g.e.RemoveNodeProp(id, key) }

// ReplaceNodeProps replaces all properties of a node atomically.
func (g *Graph) ReplaceNodeProps(id uint64, props Properties) error {
	return g.e.ReplaceNodeProps(id, props)
}

// AddNodeLabel adds a label to a node if not already present, updating the label index.
func (g *Graph) AddNodeLabel(id uint64, label string) { g.e.AddNodeLabel(id, label) }

// RemoveNodeLabel removes a label from a node, updating the label index.
func (g *Graph) RemoveNodeLabel(id uint64, label string) { g.e.RemoveNodeLabel(id, label) }

// SetRelProp sets (or adds) a property on a relationship after validating the value.
func (g *Graph) SetRelProp(id uint64, key string, val any) error { return g.e.SetRelProp(id, key, val) }

// RemoveRelProp removes a property from a relationship (no-op if absent).
func (g *Graph) RemoveRelProp(id uint64, key string) { g.e.RemoveRelProp(id, key) }

// ReplaceRelProps replaces all properties of a relationship atomically.
func (g *Graph) ReplaceRelProps(id uint64, props Properties) error {
	return g.e.ReplaceRelProps(id, props)
}

// DeleteRel removes a relationship and updates adjacency/type indexes.
func (g *Graph) DeleteRel(id uint64) { g.e.DeleteRel(id) }

// DeleteNode removes a node. If detach is false it returns an error when the node still has relationships; if true,
// those relationships are removed first.
func (g *Graph) DeleteNode(id uint64, detach bool) error { return g.e.DeleteNode(id, detach) }

// AllowLateDeletes lets DeleteNode delete a node that still has relationships,
// for a transaction that deletes them later. Whoever commits the graph has to
// ask NodeWithRelationships. Only the engine in memory can do it.
func (g *Graph) AllowLateDeletes() {
	if s, ok := g.e.(*InMemoryStorage); ok {
		s.AllowLateDeletes()
	}
}

// NodeWithRelationships returns a deleted node that still has relationships.
func (g *Graph) NodeWithRelationships() (id uint64, found bool) {
	if s, ok := g.e.(*InMemoryStorage); ok {
		return s.NodeWithRelationships()
	}
	return 0, false
}

// --- Legacy secondary-index / planning API (delegated) --------------------

// NodeIDsByLabelProp returns the IDs of nodes carrying label with Props[key] == value using the secondary index.
func (g *Graph) NodeIDsByLabelProp(label, key string, value any) []uint64 {
	return g.e.NodeIDsByLabelProp(label, key, value)
}

// IDsWithProperties returns candidates for the elements with a label or a type
// that have the same values as an element for all named properties. Only the
// engine that knows the changed elements has them.
func (g *Graph) IDsWithProperties(relationships bool, token string, names []string, properties Properties) []uint64 {
	s := g.e.(*InMemoryStorage)
	if relationships {
		s.buildRelIndex()
		return s.relIndex.withProperties(token, names, properties)
	}
	s.buildNodeIndex()
	return s.nodeIndex.withProperties(token, names, properties)
}

// NodeIDsByLabelPropRange selects candidate node IDs through the secondary
// property index for an orderable comparison. Callers must verify the complete
// Cypher predicate against the matched entity.
func (g *Graph) NodeIDsByLabelPropRange(label, key, operator string, value any) []uint64 {
	return g.e.NodeIDsByLabelPropRange(label, key, operator, value)
}

// NodeIDsInRange returns the nodes with a label whose property is in a range,
// in the order of the values. Callers must still verify the condition.
func (g *Graph) NodeIDsInRange(label, key string, wanted PropertyRange) []uint64 {
	if s, ok := g.e.(interface {
		NodeIDsInRange(string, string, PropertyRange) []uint64
	}); ok {
		return s.NodeIDsInRange(label, key, wanted)
	}
	return wanted.find(func(operator string, bound any) []uint64 {
		return g.e.NodeIDsByLabelPropRange(label, key, operator, bound)
	})
}

// RelIDsInRange is NodeIDsInRange for the relationships of a type.
func (g *Graph) RelIDsInRange(typ, key string, wanted PropertyRange) []uint64 {
	if s, ok := g.e.(interface {
		RelIDsInRange(string, string, PropertyRange) []uint64
	}); ok {
		return s.RelIDsInRange(typ, key, wanted)
	}
	return wanted.find(func(operator string, bound any) []uint64 {
		return g.e.RelIDsByTypePropRange(typ, key, operator, bound)
	})
}

// DerivedNodeIndex returns an index that the caller makes from the nodes. The
// graph keeps it, also for its later versions, and calls update to bring it up
// to date: with the IDs of the nodes that changed since, which can be gone, or
// with nil and the IDs of all nodes. An index must not change once the graph
// has it, so update returns another one.
func (g *Graph) DerivedNodeIndex(name string, update func(index any, changed []uint64) (any, error)) (any, error) {
	if s, ok := g.e.(interface {
		DerivedNodeIndex(string, func(any, []uint64) (any, error)) (any, error)
	}); ok {
		return s.DerivedNodeIndex(name, update)
	}
	return update(nil, g.AllNodeIDs())
}

// DerivedRelIndex is DerivedNodeIndex for relationships.
func (g *Graph) DerivedRelIndex(name string, update func(index any, changed []uint64) (any, error)) (any, error) {
	if s, ok := g.e.(interface {
		DerivedRelIndex(string, func(any, []uint64) (any, error)) (any, error)
	}); ok {
		return s.DerivedRelIndex(name, update)
	}
	return update(nil, g.AllRelIDs())
}

// find applies the range with an engine that knows only single conditions.
func (r PropertyRange) find(seek func(operator string, bound any) []uint64) []uint64 {
	ids := seek(r.Operator, r.Bound)
	if r.SecondOperator != "" {
		allowed := map[uint64]bool{}
		for _, id := range seek(r.SecondOperator, r.SecondBound) {
			allowed[id] = true
		}
		ids = slices.DeleteFunc(slices.Clone(ids), func(id uint64) bool { return !allowed[id] })
	}
	if r.Descending {
		ids = slices.Clone(ids)
		slices.Reverse(ids)
	}
	if r.Count != 0 && len(ids) > r.Count {
		ids = ids[:r.Count]
	}
	return ids
}

// NodeIDsByLabelPropText returns candidates from a text-specific posting
// index when the storage engine provides one, otherwise from its generic
// property postings. The matcher always rechecks the Cypher predicate.
func (g *Graph) NodeIDsByLabelPropText(label, key, operator, value string) []uint64 {
	if index, ok := g.e.(interface {
		NodeIDsByLabelPropText(string, string, string, string) []uint64
	}); ok {
		return index.NodeIDsByLabelPropText(label, key, operator, value)
	}
	return g.e.NodeIDsByLabelPropRange(label, key, operator, value)
}

// NodeIDsByLabelPropTextWithWork exposes measured posting work when the
// storage engine has a text-specific candidate index. The boolean is false
// for engines using the generic property-posting fallback.
func (g *Graph) NodeIDsByLabelPropTextWithWork(label, key, operator, value string) ([]uint64, int64, bool) {
	if index, ok := g.e.(interface {
		NodeIDsByLabelPropTextWithWork(string, string, string, string) ([]uint64, int64)
	}); ok {
		ids, work := index.NodeIDsByLabelPropTextWithWork(label, key, operator, value)
		return ids, work, true
	}
	return g.NodeIDsByLabelPropText(label, key, operator, value), 0, false
}

// NodeIDsByLabelPropSpatialBox returns indexed point candidates and reports
// whether the selected engine implements a spatial candidate index.
func (g *Graph) NodeIDsByLabelPropSpatialBox(label, key string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) ([]uint64, bool) {
	indexer, ok := g.e.(interface {
		NodeIDsByLabelPropSpatialBox(string, string, int64, bool, float64, float64, float64, float64, float64, float64) []uint64
	})
	if !ok {
		return nil, false
	}
	return indexer.NodeIDsByLabelPropSpatialBox(label, key, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ), true
}

func (g *Graph) RelIDsByTypePropSpatialBox(typ, key string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) ([]uint64, bool) {
	indexer, ok := g.e.(interface {
		RelIDsByTypePropSpatialBox(string, string, int64, bool, float64, float64, float64, float64, float64, float64) []uint64
	})
	if !ok {
		return nil, false
	}
	return indexer.RelIDsByTypePropSpatialBox(typ, key, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ), true
}

// NodeIDsByLabelProps intersects the property point-index postings for an
// equality prefix of a schema index. The result is a candidate set; callers
// still verify full Cypher value equality against the graph entities.
func (g *Graph) NodeIDsByLabelProps(label string, values map[string]any) []uint64 {
	if len(values) == 0 {
		return g.NodesByLabel(label)
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var candidates []uint64
	var postings [][]uint64
	candidateIndex := -1
	for _, key := range keys {
		posting := g.NodeIDsByLabelProp(label, key, values[key])
		postings = append(postings, posting)
		if candidates == nil || len(posting) < len(candidates) {
			candidates = posting
			candidateIndex = len(postings) - 1
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	sets := make([]map[uint64]struct{}, 0, len(postings)-1)
	for i, posting := range postings {
		if i == candidateIndex {
			continue
		}
		set := make(map[uint64]struct{}, len(posting))
		for _, id := range posting {
			set[id] = struct{}{}
		}
		sets = append(sets, set)
	}
	selected := make([]uint64, 0, len(candidates))
	for _, id := range candidates {
		matches := true
		for _, set := range sets {
			if _, present := set[id]; !present {
				matches = false
				break
			}
		}
		if matches {
			selected = append(selected, id)
		}
	}
	return selected
}

func (g *Graph) RelIDsByTypeProp(typ, key string, value any) []uint64 {
	return g.e.RelIDsByTypeProp(typ, key, value)
}

func (g *Graph) RelIDsByTypePropRange(typ, key, operator string, value any) []uint64 {
	return g.e.RelIDsByTypePropRange(typ, key, operator, value)
}

// RelIDsByTypePropText is the relationship-property counterpart to
// NodeIDsByLabelPropText.
func (g *Graph) RelIDsByTypePropText(typ, key, operator, value string) []uint64 {
	if index, ok := g.e.(interface {
		RelIDsByTypePropText(string, string, string, string) []uint64
	}); ok {
		return index.RelIDsByTypePropText(typ, key, operator, value)
	}
	return g.e.RelIDsByTypePropRange(typ, key, operator, value)
}

func (g *Graph) RelIDsByTypePropTextWithWork(typ, key, operator, value string) ([]uint64, int64, bool) {
	if index, ok := g.e.(interface {
		RelIDsByTypePropTextWithWork(string, string, string, string) ([]uint64, int64)
	}); ok {
		ids, work := index.RelIDsByTypePropTextWithWork(typ, key, operator, value)
		return ids, work, true
	}
	return g.RelIDsByTypePropText(typ, key, operator, value), 0, false
}

func (g *Graph) RelIDsByTypeProps(typ string, values map[string]any) []uint64 {
	if len(values) == 0 {
		return g.RelIDsByType(typ)
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	postings := make([][]uint64, 0, len(keys))
	candidateIndex := 0
	for i, key := range keys {
		posting := g.RelIDsByTypeProp(typ, key, values[key])
		postings = append(postings, posting)
		if i == 0 || len(posting) < len(postings[candidateIndex]) {
			candidateIndex = i
		}
	}
	candidates := postings[candidateIndex]
	if len(candidates) == 0 {
		return nil
	}
	sets := make([]map[uint64]struct{}, 0, len(postings)-1)
	for i, posting := range postings {
		if i == candidateIndex {
			continue
		}
		set := make(map[uint64]struct{}, len(posting))
		for _, id := range posting {
			set[id] = struct{}{}
		}
		sets = append(sets, set)
	}
	result := make([]uint64, 0, len(candidates))
	for _, id := range candidates {
		matches := true
		for _, set := range sets {
			if _, ok := set[id]; !ok {
				matches = false
				break
			}
		}
		if matches {
			result = append(result, id)
		}
	}
	return result
}

// Publish prepares the graph for concurrent readers. Elements that callers got before do not see later writes.
func (g *Graph) Publish() { g.e.Publish() }

// NodeCountByLabel reports how many nodes currently carry label (O(1) from the primary index).
func (g *Graph) NodeCountByLabel(label string) int { return g.e.NodeCountByLabel(label) }

// RelCountByType reports how many relationships have the type (O(1) from the primary index).
func (g *Graph) RelCountByType(typ string) int { return g.e.RelCountByType(typ) }

// PropPointCount reports how many nodes carry label with Props[key] == value, via the secondary index.
func (g *Graph) PropPointCount(label, key string, value any) int {
	return g.e.PropPointCount(label, key, value)
}

// --- Package-level helpers -----------------------------------------------

// Clone returns a graph with the same content that is independent of g. Elements that callers got from g before do not
// see later writes to g.
func Clone(g *Graph) *Graph {
	out := &Graph{e: g.e.Clone(), catalog: g.catalog}
	if len(g.propertyDeltas) > 0 {
		out.propertyDeltas = make(map[PropertyDeltaKey]any, len(g.propertyDeltas))
		for k, v := range g.propertyDeltas {
			out.propertyDeltas[k] = v
		}
	}
	return out
}

// ReplaceInto clears dst and copies all of src into it, replacing dst's engine with a clone of src's.
func ReplaceInto(dst, src *Graph) { *dst = *Clone(src) }

// RecordPropertyDelta marks a numeric read-modify-write update for MVCC
// rebasing. It is executor metadata and is not part of the graph's values.
func (g *Graph) RecordPropertyDelta(entity string, id uint64, key string, delta any) {
	if g.propertyDeltas == nil {
		g.propertyDeltas = make(map[PropertyDeltaKey]any)
	}
	k := PropertyDeltaKey{Entity: entity, ID: id, Key: key}
	if previous, ok := g.propertyDeltas[k]; ok {
		switch a := previous.(type) {
		case int64:
			if b, ok := delta.(int64); ok {
				delta = a + b
			}
		case float64:
			if b, ok := delta.(float64); ok {
				delta = a + b
			}
		}
	}
	g.propertyDeltas[k] = delta
}

// ClearPropertyDelta removes a stale rebasing hint after an absolute
// assignment, property removal, or another update that is not additive.
func (g *Graph) ClearPropertyDelta(entity string, id uint64, key string) {
	delete(g.propertyDeltas, PropertyDeltaKey{Entity: entity, ID: id, Key: key})
}

// PropertyDeltas returns the rebasing hints recorded while evaluating a query.
func (g *Graph) PropertyDeltas() map[PropertyDeltaKey]any { return g.propertyDeltas }

// String renders the graph as a compact, deterministic summary for debugging and tests.
func (g *Graph) String() string {
	return fmt.Sprintf("Graph{nodes=%d rels=%d nextNode=%d nextRel=%d}",
		g.NodeCount(), g.RelCount(), g.NextNodeID(), g.NextRelID())
}
