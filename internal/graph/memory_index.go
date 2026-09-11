package graph

import "fmt"

// propIdx is a derived secondary index over nodes for equality point lookups: label -> key -> valueKey -> sorted node
// IDs. It is rebuilt lazily after any mutation and never persisted (the snapshot stores only canonical data, so an
// index always matches its storage).
type propIdx map[string]map[string]map[string][]uint64

func (s *InMemoryStorage) buildPropIndex() {
	idx := make(propIdx)
	add := func(label, key string, vk []byte, id uint64) {
		l1 := idx[label]
		if l1 == nil {
			l1 = map[string]map[string][]uint64{}
			idx[label] = l1
		}
		l2 := l1[key]
		if l2 == nil {
			l2 = map[string][]uint64{}
			l1[key] = l2
		}
		l2[string(vk)] = append(l2[string(vk)], id)
	}
	for _, id := range s.AllNodeIDs() { // sorted, so each bucket is in ascending ID order
		n := s.GetNode(id)
		vkCache := make(map[string][]byte, len(n.Props))
		for k, v := range n.Props {
			vk, ok := vkCache[k]
			if !ok {
				vk = valueKey(v)
				vkCache[k] = vk
			}
			for _, label := range n.Labels { // index under every label the node carries
				add(label, k, vk, id)
			}
		}
	}
	s.propIndex = idx
}

// NodeIDsByLabelProp returns the IDs of nodes that carry label and have Props[key] == value, using the secondary index
// for an O(1)-ish point lookup instead of a full label scan. Callers must still verify any remaining constraints; the
// result is a candidate set only. Returns nil when no node matches.
func (s *InMemoryStorage) NodeIDsByLabelProp(label, key string, value any) []uint64 {
	if s.propIndex == nil {
		s.buildPropIndex()
	}
	l1 := s.propIndex[label]
	if l1 == nil {
		return nil
	}
	l2 := l1[key]
	if l2 == nil {
		return nil
	}
	return l2[string(valueKey(value))]
}

// BuildIndex forces construction of the secondary index now (a no-op when it is already built). Publishing a committed
// version always calls this so that concurrent readers only ever read the index, never build it on shared state.
func (s *InMemoryStorage) BuildIndex() {
	if s.propIndex == nil {
		s.buildPropIndex()
	}
}

// NodeCountByLabel reports how many nodes currently carry label. It is an O(1) stat from the primary label index,
// exposed so query planning can estimate the selectivity of a label-only pattern start.
func (s *InMemoryStorage) NodeCountByLabel(label string) int { return len(s.byLabel[label]) }

// PropPointCount reports how many nodes carry label and have Props[key] == value, using the secondary index for an
// O(1)-ish estimate. Exposed so query planning can rank candidate starting points by selectivity without a full scan.
func (s *InMemoryStorage) PropPointCount(label, key string, value any) int {
	return len(s.NodeIDsByLabelProp(label, key, value))
}

// valueKey returns a collision-free canonical byte encoding of a property value suitable as a map key.
func valueKey(v any) []byte { return AppendValue(nil, v) }

// Clone returns an independent deep copy of the current state (a new engine instance). IDs, counters, and indexes are
// preserved so the two engines behave identically thereafter but share no underlying maps or elements.
func (s *InMemoryStorage) Clone() StorageEngine {
	ng := newInMemory()
	for _, id := range s.AllNodeIDs() {
		n := s.GetNode(id)
		if err := ng.AdoptNode(n.ID, n.Labels, n.Props); err != nil {
			panic(fmt.Sprintf("graph: clone node %d failed on already-validated state: %v", n.ID, err))
		}
	}
	for _, id := range s.AllRelIDs() {
		r := s.GetRel(id)
		if err := ng.AdoptRel(r.ID, r.Type, r.Start, r.End, r.Props); err != nil {
			panic(fmt.Sprintf("graph: clone rel %d failed on already-validated state: %v", r.ID, err))
		}
	}
	for id, v := range s.vectors { // deep-copy vectors so rollback snapshots capture them independently
		if err := ng.SetVector(id, v); err != nil {
			panic(fmt.Sprintf("graph: clone vector for node %d failed on already-validated state: %v", id, err))
		}
	}
	if s.nextNodeID > ng.nextNodeID {
		ng.nextNodeID = s.nextNodeID
	}
	if s.nextRelID > ng.nextRelID {
		ng.nextRelID = s.nextRelID
	}
	return ng
}
