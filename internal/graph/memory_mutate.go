package graph

import "fmt"

// --- Writes --------------------------------------------------------------

// AddNode inserts a node, assigning it a fresh ID. Labels are copied; callers may keep mutating their own copy.
func (s *InMemoryStorage) AddNode(labels []string, props Properties) (uint64, error) {
	if err := validateLabels(labels); err != nil {
		return 0, err
	}
	if err := validateProps(props); err != nil {
		return 0, err
	}
	id := s.nextNodeID
	s.nextNodeID++
	s.nodes[id] = &Node{ID: id, Labels: append([]string(nil), labels...), Props: cloneProps(props)}
	for _, l := range labels {
		if s.byLabel[l] == nil {
			s.byLabel[l] = make(map[uint64]struct{})
		}
		s.byLabel[l][id] = struct{}{}
	}
	s.invalidatePropIndex()
	return id, nil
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
	s.nodes[id] = &Node{ID: id, Labels: append([]string(nil), labels...), Props: cloneProps(props)}
	for _, l := range labels {
		if s.byLabel[l] == nil {
			s.byLabel[l] = make(map[uint64]struct{})
		}
		s.byLabel[l][id] = struct{}{}
	}
	if id >= s.nextNodeID {
		s.nextNodeID = id + 1
	}
	s.invalidatePropIndex()
	return nil
}

// AddRel inserts a relationship of the given type between start and end, assigning a fresh ID. Endpoints need not
// exist yet (dangling edges are permitted to keep storage simple); traversal surfaces them only when both exist.
func (s *InMemoryStorage) AddRel(typ string, start, end uint64, props Properties) (uint64, error) {
	if err := validField("relationship type", typ); err != nil {
		return 0, err
	}
	if err := validateProps(props); err != nil {
		return 0, err
	}
	s.ensureRelationshipTypeOrder(typ)
	id := s.nextRelID
	s.nextRelID++
	s.rels[id] = &Relationship{ID: id, Type: typ, Start: start, End: end, Props: cloneProps(props)}
	s.addRelationshipEndpointIndex(id, start, end)
	if s.byType[typ] == nil {
		s.byType[typ] = make(map[uint64]struct{})
	}
	s.byType[typ][id] = struct{}{}
	if s.out[start] == nil {
		s.out[start] = make(map[uint64]uint64)
	}
	s.out[start][id] = end
	if s.in[end] == nil {
		s.in[end] = make(map[uint64]uint64)
	}
	s.in[end][id] = start
	s.invalidateRelPropIndex()
	return id, nil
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
	s.ensureRelationshipTypeOrder(typ)
	s.rels[id] = &Relationship{ID: id, Type: typ, Start: start, End: end, Props: cloneProps(props)}
	s.addRelationshipEndpointIndex(id, start, end)
	if s.byType[typ] == nil {
		s.byType[typ] = make(map[uint64]struct{})
	}
	s.byType[typ][id] = struct{}{}
	if s.out[start] == nil {
		s.out[start] = make(map[uint64]uint64)
	}
	s.out[start][id] = end
	if s.in[end] == nil {
		s.in[end] = make(map[uint64]uint64)
	}
	s.in[end][id] = start
	if id >= s.nextRelID {
		s.nextRelID = id + 1
	}
	s.invalidateRelPropIndex()
	return nil
}

func (s *InMemoryStorage) ensureRelationshipTypeOrder(typ string) {
	if _, exists := s.typeOrder[typ]; exists {
		return
	}
	s.typeOrder[typ] = s.nextTypeID
	s.nextTypeID++
}

// --- Node property / label mutators --------------------------------------

func (s *InMemoryStorage) SetNodeProp(id uint64, key string, val any) error {
	n := s.nodes[id]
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
	n.Props[key] = val
	s.invalidatePropIndex()
	return nil
}

func (s *InMemoryStorage) RemoveNodeProp(id uint64, key string) {
	if n := s.nodes[id]; n != nil && n.Props != nil {
		delete(n.Props, key)
		s.invalidatePropIndex()
	}
}

func (s *InMemoryStorage) ReplaceNodeProps(id uint64, props Properties) error {
	n := s.nodes[id]
	if n == nil {
		return fmt.Errorf("graph: cannot replace props on missing node")
	}
	if err := validateProps(props); err != nil {
		return err
	}
	if props == nil {
		n.Props = Properties{}
	} else {
		n.Props = cloneProps(props)
	}
	s.invalidatePropIndex()
	return nil
}

func (s *InMemoryStorage) AddNodeLabel(id uint64, label string) {
	n := s.nodes[id]
	if n == nil || label == "" || len(label) > maxFieldLen {
		return // labels longer than the on-disk uint16 limit cannot be persisted without corruption, so reject them here
	}
	for _, l := range n.Labels {
		if l == label {
			return
		}
	}
	n.Labels = append(n.Labels, label)
	if s.byLabel[label] == nil {
		s.byLabel[label] = make(map[uint64]struct{})
	}
	s.byLabel[label][id] = struct{}{}
	s.invalidatePropIndex()
}

func (s *InMemoryStorage) RemoveNodeLabel(id uint64, label string) {
	n := s.nodes[id]
	if n == nil || label == "" {
		return
	}
	out := make([]string, 0, len(n.Labels))
	for _, l := range n.Labels {
		if l != label {
			out = append(out, l)
		}
	}
	n.Labels = out
	if set := s.byLabel[label]; set != nil {
		delete(set, id)
		if len(set) == 0 {
			delete(s.byLabel, label)
		}
	}
	s.invalidatePropIndex()
}

// --- Relationship property mutators --------------------------------------

func (s *InMemoryStorage) SetRelProp(id uint64, key string, val any) error {
	r := s.rels[id]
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
	r.Props[key] = val
	s.invalidateRelPropIndex()
	return nil
}

func (s *InMemoryStorage) RemoveRelProp(id uint64, key string) {
	if r := s.rels[id]; r != nil && r.Props != nil {
		delete(r.Props, key)
		s.invalidateRelPropIndex()
	}
}

func (s *InMemoryStorage) ReplaceRelProps(id uint64, props Properties) error {
	r := s.rels[id]
	if r == nil {
		return fmt.Errorf("graph: cannot replace props on missing rel")
	}
	if err := validateProps(props); err != nil {
		return err
	}
	if props == nil {
		r.Props = Properties{}
	} else {
		r.Props = cloneProps(props)
	}
	s.invalidateRelPropIndex()
	return nil
}

// --- Deletes -------------------------------------------------------------

func (s *InMemoryStorage) DeleteRel(id uint64) {
	r := s.rels[id]
	if r == nil {
		return
	}
	r.Deleted = true // held references now surface a deleted-entity error on access
	s.removeRelationshipEndpointIndex(id, r.Start, r.End)
	delete(s.out[r.Start], id)
	if len(s.out[r.Start]) == 0 {
		delete(s.out, r.Start)
	}
	delete(s.in[r.End], id)
	if len(s.in[r.End]) == 0 {
		delete(s.in, r.End)
	}
	delete(s.byType[r.Type], id)
	if set := s.byType[r.Type]; set != nil && len(set) == 0 {
		delete(s.byType, r.Type)
	}
	delete(s.rels, id)
	s.invalidatePropIndex()
	s.invalidateRelPropIndex()
}

func (s *InMemoryStorage) DeleteNode(id uint64, detach bool) error {
	n := s.nodes[id]
	if n == nil {
		return fmt.Errorf("graph: cannot delete missing node %d", id)
	}
	if !detach {
		if len(s.out[id]) > 0 || len(s.in[id]) > 0 {
			return fmt.Errorf("graph: node %d still has relationships; pass detach=true to remove them", id)
		}
	} else {
		for relID := range s.out[id] {
			s.DeleteRel(relID)
		}
		for relID := range s.in[id] {
			s.DeleteRel(relID)
		}
		delete(s.out, id)
		delete(s.in, id)
	}
	for _, l := range n.Labels {
		if set := s.byLabel[l]; set != nil {
			delete(set, id)
			if len(set) == 0 {
				delete(s.byLabel, l)
			}
		}
	}
	n.Deleted = true // held references now surface a deleted-entity error on access
	delete(s.nodes, id)
	if _, ok := s.vectors[id]; ok { // cascade: dropping a node also drops its vector entity
		delete(s.vectors, id)
		s.ann.invalidate()
	}
	s.invalidatePropIndex()
	return nil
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

// invalidatePropIndex marks the cached secondary index stale so it is rebuilt on next use.
func (s *InMemoryStorage) invalidatePropIndex() {
	s.textIndexMu.Lock()
	s.propIndex = nil
	s.propValues = nil
	s.propOrder = nil
	s.textNodes = nil
	s.spatialNodeIndex = nil
	s.relPropIndex = nil
	s.relPropValues = nil
	s.relPropOrder = nil
	s.textRels = nil
	s.textIndexMu.Unlock()
}

func (s *InMemoryStorage) invalidateRelPropIndex() {
	s.textIndexMu.Lock()
	s.relPropIndex = nil
	s.relPropValues = nil
	s.relPropOrder = nil
	s.textRels = nil
	s.spatialRelIndex = nil
	s.textIndexMu.Unlock()
}
