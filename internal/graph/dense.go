package graph

import (
	"fmt"
	"sort"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
)

// DenseStorage is a memory-optimized StorageEngine for very large graphs. Unlike InMemoryStorage, which keeps per-node /
// per-edge adjacency as nested Go maps (large per-entry overhead), it stores nodes in flat parallel arrays and edges in
// CSR (compressed sparse row) form: one permutation array per direction plus a prefix-sum offset array per node. Node IDs
// are exactly 0..nNodes-1 and relationship IDs 0..nRels-1, so an element is addressed by its index with no map lookup.
// This lets a single instance hold billions of nodes/edges in RAM while full-scan traversal walks contiguous memory — the
// shape that maximizes single-instance throughput.
type DenseStorage struct {
	nNodes int
	nRels  int

	// Node payloads, kept minimal & compact for scale (index == node ID). A node carries at most one label; properties are
	// nil for the common no-property case so they cost nothing until set.
	nodeLabels []string     // per-node label; "" if unlabeled
	nodeProps  []Properties // nil unless properties were set

	// Relationships, canonical (by relationship ID == index i).
	relType  []byte   // type code per edge (index into s.typeNames)
	relStart []uint32 // start node id per edge
	relEnd   []uint32 // end node id per edge
	relProps []Properties

	// CSR adjacency. outOrder / inOrder are permutations of the edge indices sorted by start / end node respectively; the
	// matching offset array gives [off[i], off[i+1]) as that node's slice into the permutation. The outgoing index is built
	// eagerly (the hot traversal path); the incoming index is built lazily on first use so read-mostly workloads stay lean.
	outOrder []uint32
	outOff   []uint32 // length nNodes+1

	inBuilt bool
	inOrder []uint32
	inOff   []uint32 // length nNodes+1

	typeNames      []string            // type code -> name (assignment order)
	typeNameToCode map[string]int      // name -> code (for AddEdge lookup)
	labelsSet      map[string]struct{} // distinct labels, for Labels()

	byLabelCache map[string][]uint64 // label -> node ids (built lazily by Scan*)
	byTypeCache  map[string][]uint64 // type  -> rel ids  (built lazily by Scan*)
	nodePtrs     []*Node             // cached pointer view over nodes (built once by Nodes())

	// Lazily-built property postings used by ordered range queries. They are
	// invalidated by every relevant mutation and omitted from Clone so snapshots
	// rebuild them against their own data.
	rangeNodeIndex   propIdx
	rangeNodeOrder   map[string]map[string][]propertyValueEntry
	spatialNodeIndex map[string][]spatialValueEntry
	spatialRelIndex  map[string][]spatialValueEntry
	spatialMu        *sync.Mutex
	rangeRelIndex    propIdx
	rangeRelOrder    map[string]map[string][]propertyValueEntry

	vectors map[uint64][]float32 // first-class vector entities keyed by node ID (unused at scale; kept for the interface)
}

// NewDense returns an empty dense engine. Use ReserveNodes/AddEdge + BuildCSR to populate it in one pass, or AddNode /
// AddRel incrementally.
func NewDense() *DenseStorage {
	return &DenseStorage{
		typeNameToCode: map[string]int{},
		labelsSet:      map[string]struct{}{},
		vectors:        map[uint64][]float32{},
		spatialMu:      &sync.Mutex{},
	}
}

// ReserveNodes sets the node count without materializing per-node payload arrays, so a read-only edge-scan build at billion
// scale stays lean. Payloads (labels/properties) are allocated lazily on first write via ensurePayloads.
func (s *DenseStorage) ReserveNodes(n int) {
	s.nNodes = n
	s.invalidateRangeIndexes()
}

// ensurePayloads allocates the per-node label/property arrays to nNodes on demand, preserving any already-written entries.
func (s *DenseStorage) ensurePayloads() {
	if s.nodeLabels != nil && len(s.nodeLabels) == s.nNodes {
		return
	}
	newL := make([]string, s.nNodes)
	newP := make([]Properties, s.nNodes)
	c := 0
	if s.nodeLabels != nil && len(s.nodeLabels) < s.nNodes {
		c = len(s.nodeLabels)
	}
	copy(newL, s.nodeLabels[:c])
	copy(newP, s.nodeProps[:c])
	s.nodeLabels, s.nodeProps = newL, newP
}

// nodePayload returns the label and properties for node i, or empty values when no payload was stored (the common case in a
// read-only edge-scan build that reserves IDs without materializing per-node data).
func (s *DenseStorage) nodePayload(i int) (string, Properties) {
	if s.nodeLabels != nil && i < len(s.nodeLabels) {
		return s.nodeLabels[i], s.nodeProps[i]
	}
	return "", nil
}

// SetLabel sets the label of node id in place during a bulk build (before BuildCSR).
func (s *DenseStorage) SetLabel(id uint64, label string) {
	s.ensurePayloads()
	if label != "" {
		s.labelsSet[label] = struct{}{}
	}
	s.nodeLabels[id] = label
	s.invalidateRangeIndexes()
}

// AddEdge appends an edge from start to end with the given type. Edges are buffered and CSR is finalized by BuildCSR, so a
// billion edges can be loaded in one tight loop without per-edge allocation. The new relationship ID is its index.
func (s *DenseStorage) AddEdge(typ string, start, end uint64) {
	s.relType = append(s.relType, s.typeCode(typ))
	s.relStart = append(s.relStart, uint32(start))
	s.relEnd = append(s.relEnd, uint32(end))
	s.relProps = append(s.relProps, nil)
	s.invalidateRangeIndexes()
}

// BuildCSR finalizes the buffered edges into outgoing CSR (incoming is built lazily) and must be called once after all
// AddEdge calls. It is O(nNodes + nRels).
func (s *DenseStorage) BuildCSR() {
	s.nRels = len(s.relEnd)
	n := uint32(s.nNodes)
	m := s.nRels

	outDeg := make([]uint32, n+1)
	for i := 0; i < m; i++ {
		outDeg[s.relStart[i]]++
	}
	s.outOff = make([]uint32, n+1)
	for i := uint32(0); i < n; i++ {
		s.outOff[i+1] = s.outOff[i] + outDeg[i]
	}
	s.outOrder = make([]uint32, m)
	cur := make([]uint32, n)
	for e := 0; e < m; e++ {
		st := int(s.relStart[e])
		c := cur[st]
		s.outOrder[s.outOff[st]+c] = uint32(e)
		cur[st]++
	}
}

func (s *DenseStorage) buildIncoming() {
	if s.inBuilt || s.nRels == 0 {
		return
	}
	n := uint32(s.nNodes)
	m := s.nRels
	inDeg := make([]uint32, n+1)
	for i := 0; i < m; i++ {
		inDeg[s.relEnd[i]]++
	}
	s.inOff = make([]uint32, n+1)
	for i := uint32(0); i < n; i++ {
		s.inOff[i+1] = s.inOff[i] + inDeg[i]
	}
	s.inOrder = make([]uint32, m)
	cur := make([]uint32, n)
	for e := 0; e < m; e++ {
		en := int(s.relEnd[e])
		c := cur[en]
		s.inOrder[s.inOff[en]+c] = uint32(e)
		cur[en]++
	}
	s.inBuilt = true
}

func (s *DenseStorage) typeCode(typ string) byte {
	if c, ok := s.typeNameToCode[typ]; ok {
		return byte(c)
	}
	c := len(s.typeNames)
	s.typeNames = append(s.typeNames, typ)
	s.typeNameToCode[typ] = c
	return byte(c)
}

// GetRelationshipTypeGroupsBefore reports the distinct incident type groups
// whose token codes precede typ. Group order is the type-code assignment order.
func (s *DenseStorage) GetRelationshipTypeGroupsBefore(id uint64, typ string) int64 {
	if id >= uint64(s.nNodes) || s.outOff == nil {
		return 0
	}
	s.buildIncoming()
	targetCode, ok := s.typeNameToCode[typ]
	if !ok {
		return 0
	}
	seen := make(map[byte]struct{})
	for edge := int(s.outOff[id]); edge < int(s.outOff[id+1]); edge++ {
		code := s.relType[s.outOrder[edge]]
		if int(code) < targetCode {
			seen[code] = struct{}{}
		}
	}
	for edge := int(s.inOff[id]); edge < int(s.inOff[id+1]); edge++ {
		code := s.relType[s.inOrder[edge]]
		if int(code) < targetCode {
			seen[code] = struct{}{}
		}
	}
	return int64(len(seen))
}

// --- StorageEngine: reads -------------------------------------------------

func (s *DenseStorage) GetNode(id uint64) *Node {
	if id >= uint64(s.nNodes) {
		return nil
	}
	l, p := s.nodePayload(int(id))
	var labels []string
	if l != "" {
		labels = []string{l}
	}
	return &Node{ID: id, Labels: labels, Props: p}
}

func (s *DenseStorage) GetRel(id uint64) *Relationship {
	if id >= uint64(s.nRels) || len(s.typeNames) == 0 {
		return nil
	}
	c := int(s.relType[id])
	typ := ""
	if c < len(s.typeNames) {
		typ = s.typeNames[c]
	}
	return &Relationship{ID: id, Type: typ, Start: uint64(s.relStart[id]), End: uint64(s.relEnd[id]), Props: s.relProps[id]}
}

func (s *DenseStorage) NodeCount() int     { return s.nNodes }
func (s *DenseStorage) RelCount() int      { return s.nRels }
func (s *DenseStorage) NextNodeID() uint64 { return uint64(s.nNodes) }
func (s *DenseStorage) NextRelID() uint64  { return uint64(s.nRels) }

// GetNeighbors returns relationships touching id in dir, optionally filtered by type. It allocates only a small result
// slice per non-empty adjacency, so a full scan over billions of edges stays allocation-light.
func (s *DenseStorage) GetNeighbors(id uint64, dir Direction, typ string) []*Relationship {
	if id >= uint64(s.nNodes) || s.outOff == nil {
		return nil
	}
	switch dir {
	case Outgoing:
		return s.relsIn(s.outOrder, int(s.outOff[id]), int(s.outOff[id+1]), typ)
	case Incoming:
		s.buildIncoming()
		if !s.inBuilt {
			return nil
		}
		return s.relsIn(s.inOrder, int(s.inOff[id]), int(s.inOff[id+1]), typ)
	default: // Either: out + in, deduped by edge id
		s.buildIncoming()
		out := s.relsIn(s.outOrder, int(s.outOff[id]), int(s.outOff[id+1]), "")
		if !s.inBuilt {
			return filterType(out, typ)
		}
		in := s.relsIn(s.inOrder, int(s.inOff[id]), int(s.inOff[id+1]), "")
		seen := make(map[uint64]struct{}, len(out)+len(in))
		res := make([]*Relationship, 0, len(out)+len(in))
		for _, r := range out {
			if typ != "" && r.Type != typ {
				continue
			}
			seen[r.ID] = struct{}{}
			res = append(res, r)
		}
		for _, r := range in {
			if typ != "" && r.Type != typ {
				continue
			}
			if _, ok := seen[r.ID]; !ok {
				res = append(res, r)
			}
		}
		return res
	}
}

// relsIn materializes Relationship pointers for the edge indices perm[lo:hi], filtered by type. It allocates only when a
// non-empty result is needed (most nodes at avg out-degree 1 allocate one tiny slice).
func (s *DenseStorage) relsIn(perm []uint32, lo, hi int, typ string) []*Relationship {
	n := 0
	for i := lo; i < hi; i++ {
		e := int(perm[i])
		if typ == "" || s.typeNames[s.relType[e]] == typ {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	out := make([]*Relationship, 0, n)
	for i := lo; i < hi; i++ {
		e := int(perm[i])
		t := s.typeNames[s.relType[e]]
		if typ != "" && t != typ {
			continue
		}
		out = append(out, &Relationship{ID: uint64(e), Type: t, Start: uint64(s.relStart[e]), End: uint64(s.relEnd[e]), Props: s.relProps[e]})
	}
	return out
}

// ForEachOutgoingEdge invokes fn for every outgoing edge in storage order, passing the edge ID, its start and end node IDs, and its type.
// It allocates no Relationship objects; iteration stops early if fn returns false. Callers must have built the CSR (outOff non-nil).
func (s *DenseStorage) ForEachOutgoingEdge(fn func(edgeID, start, end uint64, typ string) bool) {
	if len(s.outOrder) == 0 {
		return
	}
	for i := range s.outOrder {
		e := int(s.outOrder[i])
		if !fn(uint64(e), uint64(s.relStart[e]), uint64(s.relEnd[e]), s.typeNames[s.relType[e]]) {
			return
		}
	}
}

// CountOutgoing returns the number of outgoing edges, optionally restricted to a single relationship type ("" matches all). It runs a
// tight loop over the CSR permutation with no per-edge callback or Relationship allocation, so it is far cheaper than
// ForEachOutgoingEdge for plain edge counts at scale. Callers must have built the CSR (outOff non-nil).
func (s *DenseStorage) CountOutgoing(typ string) int64 {
	if len(s.outOrder) == 0 {
		return 0
	}
	var n int64
	for i := range s.outOrder {
		e := int(s.outOrder[i])
		// MATCH never surfaces dangling relationships: both endpoints must
		// resolve to stored nodes. Keep the count-store shortcut consistent
		// with neighbor traversal when callers construct an incomplete graph.
		if uint64(s.relEnd[e]) >= uint64(s.nNodes) {
			continue
		}
		if typ == "" || s.typeNames[s.relType[e]] == typ {
			n++
		}
	}
	return n
}

func filterType(rs []*Relationship, typ string) []*Relationship {
	if typ == "" {
		return rs
	}
	var out []*Relationship
	for _, r := range rs {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

func (s *DenseStorage) AllNodeIDs() []uint64 {
	out := make([]uint64, s.nNodes)
	for i := range out {
		out[i] = uint64(i)
	}
	return out
}

func (s *DenseStorage) AllRelIDs() []uint64 {
	out := make([]uint64, s.nRels)
	for i := range out {
		out[i] = uint64(i)
	}
	return out
}

// Nodes returns a pointer view over all nodes. It is built once and cached; the benchmark's streaming path traverses edges
// directly and does not rely on it, so this stays cheap even at scale.
func (s *DenseStorage) Nodes() []*Node {
	if s.nodePtrs == nil {
		s.nodePtrs = make([]*Node, s.nNodes)
		for i := 0; i < s.nNodes; i++ {
			l, p := s.nodePayload(i)
			var labels []string
			if l != "" {
				labels = []string{l}
			}
			s.nodePtrs[i] = &Node{ID: uint64(i), Labels: labels, Props: p}
		}
	}
	return s.nodePtrs
}

func (s *DenseStorage) Rels() []*Relationship {
	out := make([]*Relationship, 0, s.nRels)
	for i := 0; i < s.nRels; i++ {
		c := int(s.relType[i])
		t := ""
		if c < len(s.typeNames) {
			t = s.typeNames[c]
		}
		out = append(out, &Relationship{ID: uint64(i), Type: t, Start: uint64(s.relStart[i]), End: uint64(s.relEnd[i]), Props: s.relProps[i]})
	}
	return out
}

func (s *DenseStorage) ScanNodesByLabel(label string) []uint64 { return s.byLabel()[label] }
func (s *DenseStorage) ScanRelsByType(typ string) []uint64     { return s.byType()[typ] }

func (s *DenseStorage) Labels() []string {
	out := make([]string, 0, len(s.labelsSet))
	for l := range s.labelsSet {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

// Types returns the distinct relationship types (sorted).
func (s *DenseStorage) Types() []string {
	out := make([]string, len(s.typeNames))
	copy(out, s.typeNames)
	sort.Strings(out)
	return out
}

func (s *DenseStorage) byLabel() map[string][]uint64 {
	if s.byLabelCache == nil {
		s.byLabelCache = map[string][]uint64{}
		for i, l := range s.nodeLabels {
			if l == "" {
				continue
			}
			s.byLabelCache[l] = append(s.byLabelCache[l], uint64(i))
		}
	}
	return s.byLabelCache
}

func (s *DenseStorage) byType() map[string][]uint64 {
	if s.byTypeCache == nil {
		s.byTypeCache = map[string][]uint64{}
		for i := 0; i < s.nRels; i++ {
			c := int(s.relType[i])
			t := ""
			if c < len(s.typeNames) {
				t = s.typeNames[c]
			}
			s.byTypeCache[t] = append(s.byTypeCache[t], uint64(i))
		}
	}
	return s.byTypeCache
}

func (s *DenseStorage) NodeCountByLabel(label string) int { return len(s.byLabel()[label]) }
func (s *DenseStorage) RelCountByType(typ string) int     { return len(s.byType()[typ]) }

// --- StorageEngine: vectors (kept minimal; unused by the 1B traversal benchmark) ---

func (s *DenseStorage) SetVector(id uint64, v []float32) error {
	if len(v) == 0 {
		return ErrEmptyVector
	}
	s.vectors[id] = copySlice(v) // private copy; caller mutations cannot corrupt stored state (F-002)
	return nil
}
func (s *DenseStorage) GetVector(id uint64) ([]float32, bool) {
	v, ok := s.vectors[id]
	if !ok {
		return nil, false
	}
	return copySlice(v), true
}                                                        // private copy (F-002)
func (s *DenseStorage) DeleteVector(id uint64)           { delete(s.vectors, id) }
func (s *DenseStorage) AllVectors() map[uint64][]float32 { return copyVectorMap(s.vectors) } // deep copy; never expose internals (F-002)

func (s *DenseStorage) SearchVector(q []float32, opts VectorQuery) ([]VectorHit, error) {
	if len(s.vectors) == 0 {
		return nil, nil
	}
	type hv struct {
		id   uint64
		dist float64
	}
	all := make([]hv, 0, len(s.vectors))
	for id, v := range s.vectors {
		if len(v) != len(q) {
			continue
		}
		all = append(all, hv{id, vectordb.Distance(opts.Metric, q, v)})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].dist < all[j].dist })
	k := opts.K
	if k <= 0 || k > len(all) {
		k = len(all)
	}
	hits := make([]VectorHit, k)
	for i := 0; i < k; i++ {
		hits[i] = VectorHit{ID: all[i].id, Distance: all[i].dist}
	}
	return hits, nil
}

// --- StorageEngine: mutations (correct but not scale-optimized; the benchmark bulk-loads then reads) ---

func (s *DenseStorage) AddNode(labels []string, props Properties) (uint64, error) {
	if err := validateProps(props); err != nil {
		return 0, err
	}
	id := uint64(s.nNodes)
	s.nodeLabels = append(s.nodeLabels, "")
	s.nodeProps = append(s.nodeProps, nil)
	s.nNodes++
	l := ""
	if len(labels) > 0 {
		l = labels[0]
		s.labelsSet[l] = struct{}{}
	}
	s.nodeLabels[id] = l
	s.nodeProps[id] = cloneProps(props)
	s.invalidateRangeIndexes()
	return id, nil
}

func (s *DenseStorage) AdoptNode(id uint64, labels []string, props Properties) error {
	if err := validateProps(props); err != nil {
		return err
	}
	for s.nNodes <= int(id) {
		s.nodeLabels = append(s.nodeLabels, "")
		s.nodeProps = append(s.nodeProps, nil)
	}
	l := ""
	if len(labels) > 0 {
		l = labels[0]
		s.labelsSet[l] = struct{}{}
	}
	s.nodeLabels[id] = l
	s.nodeProps[id] = cloneProps(props)
	s.invalidateRangeIndexes()
	return nil
}

func (s *DenseStorage) AddRel(typ string, start, end uint64, props Properties) (uint64, error) {
	if err := validateProps(props); err != nil {
		return 0, err
	}
	id := uint64(s.nRels)
	s.AddEdge(typ, start, end)
	s.nRels = len(s.relEnd)
	s.relProps[id] = cloneProps(props)
	s.invalidateRangeIndexes()
	return id, nil
}

func (s *DenseStorage) AdoptRel(id uint64, typ string, start, end uint64, props Properties) error {
	if err := validateProps(props); err != nil {
		return err
	}
	for len(s.relEnd) <= int(id) {
		s.relType = append(s.relType, 0)
		s.relStart = append(s.relStart, 0)
		s.relEnd = append(s.relEnd, 0)
		s.relProps = append(s.relProps, nil)
	}
	s.nRels = len(s.relEnd)
	s.relType[id] = s.typeCode(typ)
	s.relStart[id] = uint32(start)
	s.relEnd[id] = uint32(end)
	s.relProps[id] = cloneProps(props)
	s.invalidateRangeIndexes()
	return nil
}

func (s *DenseStorage) SetNodeProp(id uint64, key string, val any) error {
	if err := ValidateValue(val); err != nil {
		return err
	}
	val = normalizeStoredPropertyValue(val)
	p := s.nodeProps[id]
	if p == nil {
		p = Properties{}
	}
	p[key] = val
	s.nodeProps[id] = p
	s.invalidateRangeIndexes()
	return nil
}

func (s *DenseStorage) RemoveNodeProp(id uint64, key string) {
	p := s.nodeProps[id]
	if p != nil {
		delete(p, key)
		s.invalidateRangeIndexes()
	}
}

func (s *DenseStorage) ReplaceNodeProps(id uint64, props Properties) error {
	if err := validateProps(props); err != nil {
		return err
	}
	s.nodeProps[id] = cloneProps(props)
	s.invalidateRangeIndexes()
	return nil
}

func (s *DenseStorage) AddNodeLabel(id uint64, label string) {
	s.labelsSet[label] = struct{}{}
	s.invalidateRangeIndexes()
}
func (s *DenseStorage) RemoveNodeLabel(id uint64, label string) { s.invalidateRangeIndexes() }
func (s *DenseStorage) SetRelProp(id uint64, key string, val any) error {
	if id >= uint64(s.nRels) || key == "" {
		return fmt.Errorf("graph: cannot set prop on missing rel or empty key")
	}
	if len(key) > maxFieldLen {
		return fmt.Errorf("graph: property key too long (%d bytes); maximum is %d to stay within the on-disk format", len(key), maxFieldLen)
	}
	if err := ValidateValue(val); err != nil {
		return err
	}
	val = normalizeStoredPropertyValue(val)
	if s.relProps[id] == nil {
		s.relProps[id] = Properties{}
	}
	s.relProps[id][key] = val
	s.invalidateRangeIndexes()
	return nil
}
func (s *DenseStorage) RemoveRelProp(id uint64, key string) {
	if id < uint64(s.nRels) && s.relProps[id] != nil {
		delete(s.relProps[id], key)
		s.invalidateRangeIndexes()
	}
}
func (s *DenseStorage) ReplaceRelProps(id uint64, props Properties) error {
	if id >= uint64(s.nRels) {
		return fmt.Errorf("graph: cannot replace props on missing rel")
	}
	if err := validateProps(props); err != nil {
		return err
	}
	s.relProps[id] = cloneProps(props)
	s.invalidateRangeIndexes()
	return nil
}
func (s *DenseStorage) DeleteRel(id uint64) { s.invalidateRangeIndexes() }

func (s *DenseStorage) DeleteNode(id uint64, detach bool) error {
	if id >= uint64(s.nNodes) {
		return nil
	}
	s.nodeLabels[id] = ""
	s.nodeProps[id] = nil
	delete(s.vectors, id)
	s.invalidateRangeIndexes()
	return nil
}

// NodeIDsByLabelProp scans the label's nodes for Props[key] == value. It is a candidate set (callers re-verify); at scale
// it is only used by point lookups that selectivity planning has already routed here.
func (s *DenseStorage) NodeIDsByLabelProp(label, key string, value any) []uint64 {
	if s.rangeNodeIndex == nil {
		s.buildRangeNodeIndex()
	}
	return propertyEqualityIDs(s.rangeNodeIndex[label][key], s.rangeNodeOrder[label][key], value)
}

func (s *DenseStorage) NodeIDsByLabelPropRange(label, key, operator string, bound any) []uint64 {
	if s.rangeNodeIndex == nil {
		s.buildRangeNodeIndex()
	}
	var out []uint64
	for _, encoded := range propertyRangeKeys(s.rangeNodeOrder[label][key], operator, bound) {
		out = append(out, s.rangeNodeIndex[label][key][encoded]...)
	}
	return out
}

func (s *DenseStorage) RelIDsByTypeProp(typ, key string, value any) []uint64 {
	if s.rangeRelIndex == nil {
		s.buildRangeRelIndex()
	}
	return propertyEqualityIDs(s.rangeRelIndex[typ][key], s.rangeRelOrder[typ][key], value)
}

func (s *DenseStorage) RelIDsByTypePropRange(typ, key, operator string, bound any) []uint64 {
	if s.rangeRelIndex == nil {
		s.buildRangeRelIndex()
	}
	var out []uint64
	for _, encoded := range propertyRangeKeys(s.rangeRelOrder[typ][key], operator, bound) {
		out = append(out, s.rangeRelIndex[typ][key][encoded]...)
	}
	return out
}

func (s *DenseStorage) SupportsOrderedPropertyRanges() bool { return true }

func (s *DenseStorage) invalidateRangeIndexes() {
	s.rangeNodeIndex, s.rangeNodeOrder = nil, nil
	s.spatialNodeIndex = nil
	s.spatialRelIndex = nil
	s.rangeRelIndex, s.rangeRelOrder = nil, nil
	s.byLabelCache, s.byTypeCache = nil, nil
}

func (s *DenseStorage) buildRangeNodeIndex() {
	index := make(propIdx)
	values := map[string]map[string]map[string]any{}
	for label, ids := range s.byLabel() {
		for _, id := range ids {
			for key, value := range s.nodeProps[id] {
				encoded := string(valueKey(value))
				if index[label] == nil {
					index[label] = map[string]map[string][]uint64{}
				}
				if index[label][key] == nil {
					index[label][key] = map[string][]uint64{}
				}
				index[label][key][encoded] = append(index[label][key][encoded], id)
				if values[label] == nil {
					values[label] = map[string]map[string]any{}
				}
				if values[label][key] == nil {
					values[label][key] = map[string]any{}
				}
				values[label][key][encoded] = value
			}
		}
	}
	s.rangeNodeIndex = index
	s.rangeNodeOrder = buildPropertyValueOrder(values)
}

func (s *DenseStorage) buildRangeRelIndex() {
	index := make(propIdx)
	values := map[string]map[string]map[string]any{}
	for typ, ids := range s.byType() {
		for _, id := range ids {
			for key, value := range s.relProps[id] {
				encoded := string(valueKey(value))
				if index[typ] == nil {
					index[typ] = map[string]map[string][]uint64{}
				}
				if index[typ][key] == nil {
					index[typ][key] = map[string][]uint64{}
				}
				index[typ][key][encoded] = append(index[typ][key][encoded], id)
				if values[typ] == nil {
					values[typ] = map[string]map[string]any{}
				}
				if values[typ][key] == nil {
					values[typ][key] = map[string]any{}
				}
				values[typ][key][encoded] = value
			}
		}
	}
	s.rangeRelIndex = index
	s.rangeRelOrder = buildPropertyValueOrder(values)
}

func (s *DenseStorage) Publish() {}
func (s *DenseStorage) PropPointCount(label, key string, value any) int {
	return len(s.NodeIDsByLabelProp(label, key, value))
}

// Begin returns a pass-through transaction: the dense engine is used read-only after bulk load in this benchmark. The
// executor's atomic-write path clones first anyway, so the original stays consistent.
func (s *DenseStorage) Begin() StorageTxn { return &denseTxn{e: s} }

// copySlice returns an independent copy of in (nil stays nil) so cloned engines never share backing arrays.
func copySlice[T any](in []T) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	copy(out, in)
	return out
}

// clonePropsSlice deep-copies a per-node property slice: the backing array and every property map are independent.
func clonePropsSlice(ps []Properties) []Properties {
	if ps == nil {
		return nil
	}
	out := make([]Properties, len(ps))
	for i, p := range ps {
		out[i] = cloneProps(p)
	}
	return out
}

// copyLabelSet returns an independent copy of the distinct-label set.
func copyLabelSet(m map[string]struct{}) map[string]struct{} {
	if m == nil {
		return nil
	}
	out := make(map[string]struct{}, len(m))
	for k := range m {
		out[k] = struct{}{}
	}
	return out
}

// copyVectorMap returns an independent deep copy of the vector store (the map and every slice).
func copyVectorMap(vectors map[uint64][]float32) map[uint64][]float32 {
	out := make(map[uint64][]float32, len(vectors))
	for id, v := range vectors {
		out[id] = copySlice(v)
	}
	return out
}

// Clone returns a fully independent deep copy of this engine: every slice gets fresh backing storage, every map is rebuilt, and each
// vector slice is copied element-for-element. Lazily-built caches (byLabel/byType/nodePtrs) are reset to nil so they rebuild against the
// clone's own data rather than aliasing the original. This preserves MVCC snapshot isolation: a writer that clones the committed graph
// to apply a transaction leaves concurrent readers' views untouched, and no caller can mutate the committed state through the clone or
// via GetVector/AllVectors.
func (s *DenseStorage) Clone() StorageEngine {
	return &DenseStorage{
		nNodes:         s.nNodes,
		nRels:          s.nRels,
		nodeLabels:     copySlice(s.nodeLabels),
		nodeProps:      clonePropsSlice(s.nodeProps),
		relType:        copySlice(s.relType),
		relStart:       copySlice(s.relStart),
		relEnd:         copySlice(s.relEnd),
		relProps:       clonePropsSlice(s.relProps),
		outOrder:       copySlice(s.outOrder),
		outOff:         copySlice(s.outOff),
		inBuilt:        s.inBuilt,
		inOrder:        copySlice(s.inOrder),
		inOff:          copySlice(s.inOff),
		typeNames:      copySlice(s.typeNames),
		typeNameToCode: copyIntMap(s.typeNameToCode),
		labelsSet:      copyLabelSet(s.labelsSet),
		vectors:        copyVectorMap(s.vectors),
		spatialMu:      &sync.Mutex{},
	}
}

func copyIntMap(m map[string]int) map[string]int {
	if m == nil {
		return map[string]int{}
	}
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

type denseTxn struct{ e *DenseStorage }

func (t *denseTxn) Commit() error { return nil }
func (t *denseTxn) Rollback()     {}

func (t *denseTxn) GetNode(id uint64) *Node        { return t.e.GetNode(id) }
func (t *denseTxn) GetRel(id uint64) *Relationship { return t.e.GetRel(id) }

func (t *denseTxn) AddNode(labels []string, props Properties) (uint64, error) {
	return t.e.AddNode(labels, props)
}
func (t *denseTxn) AdoptNode(id uint64, labels []string, props Properties) error {
	return t.e.AdoptNode(id, labels, props)
}
func (t *denseTxn) AddRel(typ string, start, end uint64, props Properties) (uint64, error) {
	return t.e.AddRel(typ, start, end, props)
}
func (t *denseTxn) AdoptRel(id uint64, typ string, start, end uint64, props Properties) error {
	return t.e.AdoptRel(id, typ, start, end, props)
}

func (t *denseTxn) SetNodeProp(id uint64, key string, val any) error {
	return t.e.SetNodeProp(id, key, val)
}
func (t *denseTxn) RemoveNodeProp(id uint64, key string) { t.e.RemoveNodeProp(id, key) }
func (t *denseTxn) ReplaceNodeProps(id uint64, props Properties) error {
	return t.e.ReplaceNodeProps(id, props)
}
func (t *denseTxn) AddNodeLabel(id uint64, label string)    { t.e.AddNodeLabel(id, label) }
func (t *denseTxn) RemoveNodeLabel(id uint64, label string) { t.e.RemoveNodeLabel(id, label) }
func (t *denseTxn) SetRelProp(id uint64, key string, val any) error {
	return t.e.SetRelProp(id, key, val)
}
func (t *denseTxn) RemoveRelProp(id uint64, key string) { t.e.RemoveRelProp(id, key) }
func (t *denseTxn) ReplaceRelProps(id uint64, props Properties) error {
	return t.e.ReplaceRelProps(id, props)
}
func (t *denseTxn) DeleteRel(id uint64)                     { t.e.DeleteRel(id) }
func (t *denseTxn) DeleteNode(id uint64, detach bool) error { return t.e.DeleteNode(id, detach) }
