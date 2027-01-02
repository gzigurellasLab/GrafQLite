package graph

import (
	"cmp"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/tidwall/btree"
)

// --- Writes --------------------------------------------------------------

// reservedIDs has the next free IDs for all versions of a graph.
type reservedIDs struct{ node, rel atomic.Uint64 }

// reserveID returns an ID that no version of the graph has used, and that is
// at least the next one of this version.
func reserveID(next *atomic.Uint64, least uint64) uint64 {
	for {
		id := next.Load()
		reserved := max(id, least)
		if next.CompareAndSwap(id, reserved+1) {
			return reserved
		}
	}
}

// AddNode inserts a node, assigning it a fresh ID. Labels are copied; callers may keep mutating their own copy.
func (s *InMemoryStorage) AddNode(labels []string, props Properties) (uint64, error) {
	if err := cmp.Or(validateLabels(labels), validateProps(props)); err != nil {
		return 0, err
	}
	id := reserveID(&s.reserved.node, s.nextNodeID)
	return id, s.AdoptNode(id, labels, props)
}

// AdoptNode inserts a node with an explicit ID, rebuilding label indexes and raising the next-ID counter if id is
// at or beyond it. Used by storage loaders to reconstruct a graph exactly.
func (s *InMemoryStorage) AdoptNode(id uint64, labels []string, props Properties) error {
	if err := validateLabels(labels); err != nil {
		return err
	}
	if err := validateProps(props); err != nil {
		return err
	}
	s.published = false
	s.nodeIndex.touch(id)
	if replaced, exists := s.nodes.tree.Get(id); exists {
		s.unlistNode(replaced)
	}
	node := &Node{ID: id, Labels: slices.Clone(labels), Props: cloneProps(props), Source: s.source}
	s.nodes.put(id, node)
	for _, label := range labels {
		s.byLabel.writable(label, newIDs).Insert(id)
	}
	s.nodeIndex.addAll(labels, node.Props, id)
	s.nextNodeID = max(s.nextNodeID, id+1)
	return nil
}

// unlistNode takes a node out of the label sets and the property index.
func (s *InMemoryStorage) unlistNode(node *Node) {
	for _, label := range node.Labels {
		s.byLabel.writable(label, newIDs).Delete(node.ID)
		s.byLabel.dropEmpty(label)
	}
	s.nodeIndex.removeAll(node.Labels, node.Props, node.ID)
}

// AddRel inserts a relationship of the given type between start and end, assigning a fresh ID. Endpoints need not
// exist yet (dangling edges are permitted to keep storage simple); traversal surfaces them only when both exist.
func (s *InMemoryStorage) AddRel(typ string, start, end uint64, props Properties) (uint64, error) {
	id := reserveID(&s.reserved.rel, s.nextRelID)
	return id, s.AdoptRel(id, typ, start, end, props)
}

// AdoptRel inserts a relationship with an explicit ID, rebuilding adjacency and type indexes and raising the next-ID
// counter as needed. Used by storage loaders.
func (s *InMemoryStorage) AdoptRel(id uint64, typ string, start, end uint64, props Properties) error {
	if err := validField("relationship type", typ); err != nil {
		return err
	}
	if err := validateProps(props); err != nil {
		return err
	}
	s.published = false
	s.relIndex.touch(id)
	if replaced, exists := s.rels.tree.Get(id); exists {
		s.unlistRel(replaced)
	}
	s.ensureRelationshipTypeOrder(typ)
	relationship := &Relationship{ID: id, Type: typ, Start: start, End: end, Props: cloneProps(props), Source: s.source}
	s.rels.put(id, relationship)
	s.out.Set(incidence{node: start, other: end, rel: id})
	s.in.Set(incidence{node: end, other: start, rel: id})
	s.byType.writable(typ, newIDs).Insert(id)
	s.relIndex.addAll([]string{typ}, relationship.Props, id)
	s.nextRelID = max(s.nextRelID, id+1)
	return nil
}

// unlistRel takes a relationship out of the trees that lead to it.
func (s *InMemoryStorage) unlistRel(relationship *Relationship) {
	id, start, end := relationship.ID, relationship.Start, relationship.End
	s.out.Delete(incidence{node: start, other: end, rel: id})
	s.in.Delete(incidence{node: end, other: start, rel: id})
	s.byType.writable(relationship.Type, newIDs).Delete(id)
	s.byType.dropEmpty(relationship.Type)
	s.relIndex.removeAll([]string{relationship.Type}, relationship.Props, id)
}

func (s *InMemoryStorage) ensureRelationshipTypeOrder(typ string) {
	if _, exists := s.typeOrder[typ]; exists {
		return
	}
	s.typeOrder[typ] = len(s.typeOrder)
}

// --- Node property / label mutators --------------------------------------

func (s *InMemoryStorage) SetNodeProp(id uint64, key string, val any) error {
	n := s.writableNode(id)
	if n == nil || key == "" {
		return fmt.Errorf("graph: cannot set prop on missing node or empty key")
	}
	if len(key) > maxFieldLen {
		return fmt.Errorf("graph: property key too long (%d bytes); maximum is %d to stay within the on-disk format", len(key), maxFieldLen)
	}
	if err := ValidateValue(val); err != nil {
		return err
	}
	val = normalizeStoredPropertyValue(val)
	if n.Props == nil {
		n.Props = Properties{}
	}
	s.nodeIndex.remove(n.Labels, key, n.Props[key], id)
	n.Props[key] = val
	s.nodeIndex.add(n.Labels, key, val, id)
	return nil
}

func (s *InMemoryStorage) RemoveNodeProp(id uint64, key string) {
	if n := s.writableNode(id); n != nil {
		s.nodeIndex.remove(n.Labels, key, n.Props[key], id)
		delete(n.Props, key)
	}
}

func (s *InMemoryStorage) ReplaceNodeProps(id uint64, props Properties) error {
	n := s.writableNode(id)
	if n == nil {
		return fmt.Errorf("graph: cannot replace props on missing node")
	}
	if err := validateProps(props); err != nil {
		return err
	}
	s.nodeIndex.removeAll(n.Labels, n.Props, id)
	if n.Props = cloneProps(props); props == nil {
		n.Props = Properties{}
	}
	s.nodeIndex.addAll(n.Labels, n.Props, id)
	return nil
}

func (s *InMemoryStorage) AddNodeLabel(id uint64, label string) {
	if label == "" || len(label) > maxFieldLen {
		return // labels longer than the on-disk uint16 limit cannot be persisted without corruption, so reject them here
	}
	n := s.writableNode(id)
	if n == nil || slices.Contains(n.Labels, label) {
		return
	}
	n.Labels = append(n.Labels, label)
	s.byLabel.writable(label, newIDs).Insert(id)
	s.nodeIndex.addAll([]string{label}, n.Props, id)
}

func (s *InMemoryStorage) RemoveNodeLabel(id uint64, label string) {
	n := s.writableNode(id)
	if n == nil || !slices.Contains(n.Labels, label) {
		return
	}
	n.Labels = slices.DeleteFunc(n.Labels, func(l string) bool { return l == label })
	s.byLabel.writable(label, newIDs).Delete(id)
	s.byLabel.dropEmpty(label)
	s.nodeIndex.removeAll([]string{label}, n.Props, id)
}

// --- Relationship property mutators --------------------------------------

func (s *InMemoryStorage) SetRelProp(id uint64, key string, val any) error {
	r := s.writableRel(id)
	if r == nil || key == "" {
		return fmt.Errorf("graph: cannot set prop on missing rel or empty key")
	}
	if len(key) > maxFieldLen {
		return fmt.Errorf("graph: property key too long (%d bytes); maximum is %d to stay within the on-disk format", len(key), maxFieldLen)
	}
	if err := ValidateValue(val); err != nil {
		return err
	}
	val = normalizeStoredPropertyValue(val)
	if r.Props == nil {
		r.Props = Properties{}
	}
	s.relIndex.remove([]string{r.Type}, key, r.Props[key], id)
	r.Props[key] = val
	s.relIndex.add([]string{r.Type}, key, val, id)
	return nil
}

func (s *InMemoryStorage) RemoveRelProp(id uint64, key string) {
	if r := s.writableRel(id); r != nil {
		s.relIndex.remove([]string{r.Type}, key, r.Props[key], id)
		delete(r.Props, key)
	}
}

func (s *InMemoryStorage) ReplaceRelProps(id uint64, props Properties) error {
	r := s.writableRel(id)
	if r == nil {
		return fmt.Errorf("graph: cannot replace props on missing rel")
	}
	if err := validateProps(props); err != nil {
		return err
	}
	s.relIndex.removeAll([]string{r.Type}, r.Props, id)
	if r.Props = cloneProps(props); props == nil {
		r.Props = Properties{}
	}
	s.relIndex.addAll([]string{r.Type}, r.Props, id)
	return nil
}

// --- Deletes -------------------------------------------------------------

func (s *InMemoryStorage) DeleteRel(id uint64) {
	r := s.writableRel(id)
	if r == nil {
		return
	}
	r.Deleted = true // held references now surface a deleted-entity error on access
	s.unlistRel(r)
	r.Props = nil
	s.rels.remove(id)
	for _, node := range []uint64{r.Start, r.End} {
		if s.leaving[node] && !s.hasRelationships(node) {
			s.nodes.remove(node)
			delete(s.leaving, node)
		}
	}
}

func (s *InMemoryStorage) hasRelationships(node uint64) bool {
	return hasIncident(s.out, node) || hasIncident(s.in, node)
}

func (s *InMemoryStorage) DeleteNode(id uint64, detach bool) error {
	n := s.writableNode(id)
	if n == nil {
		return fmt.Errorf("graph: cannot delete missing node %d", id)
	}
	if !detach && s.hasRelationships(id) {
		if s.lateDeletes {
			s.unlistDeleted(n)
			s.leaving[id] = true
			return nil
		}
		return fmt.Errorf("graph: node %d still has relationships; pass detach=true to remove them", id)
	}
	var attached []uint64
	for _, tree := range []*btree.BTreeG[incidence]{s.out, s.in} {
		incident(tree, id, func(_, rel uint64) { attached = append(attached, rel) })
	}
	for _, rel := range attached {
		s.DeleteRel(rel)
	}
	s.unlistDeleted(n)
	s.nodes.remove(id)
	return nil
}

// unlistDeleted empties a deleted node, so that searches do not find it and
// variables that hold it can tell.
func (s *InMemoryStorage) unlistDeleted(n *Node) {
	s.unlistNode(n)
	n.Deleted, n.Labels, n.Props = true, nil, nil
	s.DeleteVector(n.ID) // cascade: dropping a node also drops its vector entity
}

// AllowLateDeletes lets this version and its copies delete a node that still
// has relationships. NodeWithRelationships finds those that kept them.
func (s *InMemoryStorage) AllowLateDeletes() {
	s.lateDeletes = true
	if s.leaving == nil {
		s.leaving = map[uint64]bool{}
	}
}

// NodeWithRelationships returns a deleted node that still has relationships.
func (s *InMemoryStorage) NodeWithRelationships() (id uint64, found bool) {
	for node := range s.leaving {
		if !found || node < id {
			id, found = node, true
		}
	}
	return id, found
}

// --- Property helpers ----------------------------------------------------

// maxFieldLen is the largest length (in bytes) a node label, relationship type, or property key may have in order to be
// representable by every persistence backend. The on-disk snapshot format encodes these lengths as uint16, so anything longer
// would silently truncate and corrupt the file; rejecting such values up front keeps all backends (snapshot + WAL) consistent
// and gives callers an immediate, clear error instead of a corrupted database.
const maxFieldLen = 0xffff // math.MaxUint16

// validField reports whether s is a non-empty label/type/key whose byte length fits the on-disk uint16 length prefix.
func validField(kind string, s string) error {
	if s == "" {
		return fmt.Errorf("graph: %s must be non-empty", kind)
	}
	if len(s) > maxFieldLen {
		return fmt.Errorf("graph: %s too long (%d bytes); maximum is %d to stay within the on-disk format", kind, len(s), maxFieldLen)
	}
	return nil
}

// validateLabels rejects any node label that cannot be stored in the on-disk format.
func validateLabels(labels []string) error {
	for _, l := range labels {
		if err := validField("label", l); err != nil {
			return err
		}
	}
	return nil
}

func validateProps(p Properties) error {
	if p == nil {
		return nil
	}
	for k, v := range p {
		if k == "" {
			return fmt.Errorf("property key must be non-empty")
		}
		if len(k) > maxFieldLen {
			return fmt.Errorf("graph: property key too long (%d bytes); maximum is %d to stay within the on-disk format", len(k), maxFieldLen)
		}
		if err := ValidateValue(v); err != nil {
			return err
		}
	}
	return nil
}

func cloneProps(p Properties) Properties {
	if p == nil {
		return nil
	}
	cp := make(Properties, len(p))
	for k, v := range p {
		cp[k] = normalizeStoredPropertyValue(v)
	}
	return cp
}
