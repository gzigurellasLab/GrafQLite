package graph

import (
	"sort"
	"sync"
)

// InMemoryStorage is the default, fully in-memory implementation of StorageEngine. It holds every node and
// relationship plus the label/type/adjacency/secondary indexes as maps keyed by ID. Its behaviour is identical
// to the pre-refactor Graph (which now delegates here), so the openCypher TCK stays green. A disk backend can be
// swapped in later behind the same interface without touching the Cypher executor or this type's callers.
type InMemoryStorage struct {
	nodes       map[uint64]*Node
	rels        map[uint64]*Relationship
	byEndpoints map[relationshipEndpoints]map[uint64]struct{}
	vectors     map[uint64][]float32 // first-class vector entities keyed by node ID (embeddings)
	ann         *annCache            // lazily-built HNSW index over vectors; invalidated on any vector mutation
	byLabel     map[string]map[uint64]struct{}
	byType      map[string]map[uint64]struct{}
	typeOrder   map[string]int
	nextTypeID  int
	out         map[uint64]map[uint64]uint64 // start -> relID -> end
	in          map[uint64]map[uint64]uint64 // end   -> relID -> start
	nextNodeID  uint64
	nextRelID   uint64

	propIndex        propIdx                              // derived label->key->valueKey->nodeIDs; nil until built
	propValues       map[string]map[string]map[string]any // decoded distinct values for ordered range candidate selection
	propOrder        map[string]map[string][]propertyValueEntry
	textIndexMu      *sync.Mutex
	textNodes        map[string]memoryTextPostings
	spatialNodeIndex map[string][]spatialValueEntry
	spatialRelIndex  map[string][]spatialValueEntry
	spatialMu        *sync.Mutex
	relPropIndex     propIdx // derived type->key->valueKey->relationshipIDs; nil until built
	relPropValues    map[string]map[string]map[string]any
	relPropOrder     map[string]map[string][]propertyValueEntry
	textRels         map[string]memoryTextPostings
}

func newInMemory() *InMemoryStorage {
	return &InMemoryStorage{
		nodes:       map[uint64]*Node{},
		rels:        map[uint64]*Relationship{},
		byEndpoints: map[relationshipEndpoints]map[uint64]struct{}{},
		vectors:     map[uint64][]float32{},
		byLabel:     map[string]map[uint64]struct{}{},
		byType:      map[string]map[uint64]struct{}{},
		typeOrder:   map[string]int{},
		out:         map[uint64]map[uint64]uint64{},
		in:          map[uint64]map[uint64]uint64{},
		ann:         newAnnCache(),
		textIndexMu: &sync.Mutex{},
		spatialMu:   &sync.Mutex{},
	}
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
	for relID := range s.out[id] {
		if relationship := s.rels[relID]; relationship != nil {
			if order, exists := s.typeOrder[relationship.Type]; exists && order < targetOrder {
				seen[relationship.Type] = struct{}{}
			}
		}
	}
	for relID := range s.in[id] {
		if relationship := s.rels[relID]; relationship != nil {
			if order, exists := s.typeOrder[relationship.Type]; exists && order < targetOrder {
				seen[relationship.Type] = struct{}{}
			}
		}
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

func (s *InMemoryStorage) GetNode(id uint64) *Node { return s.nodes[id] }

// GetRel returns the relationship with the given ID, or nil.
func (s *InMemoryStorage) GetRel(id uint64) *Relationship { return s.rels[id] }

func (s *InMemoryStorage) NodeCount() int     { return len(s.nodes) }
func (s *InMemoryStorage) RelCount() int      { return len(s.rels) }
func (s *InMemoryStorage) NextNodeID() uint64 { return s.nextNodeID }
func (s *InMemoryStorage) NextRelID() uint64  { return s.nextRelID }

// ScanNodesByLabel returns the IDs of all nodes carrying label.
func (s *InMemoryStorage) ScanNodesByLabel(label string) []uint64 {
	ids := make([]uint64, 0, len(s.byLabel[label]))
	for id := range s.byLabel[label] {
		ids = append(ids, id)
	}
	if len(ids) > 1 {
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	}
	return ids
}

// ScanRelsByType returns the IDs of all relationships of type typ.
func (s *InMemoryStorage) ScanRelsByType(typ string) []uint64 {
	ids := make([]uint64, 0, len(s.byType[typ]))
	for id := range s.byType[typ] {
		ids = append(ids, id)
	}
	if len(ids) > 1 {
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	}
	return ids
}

// AllNodeIDs returns the IDs of every node currently in the storage, sorted for deterministic output.
func (s *InMemoryStorage) AllNodeIDs() []uint64 {
	ids := make([]uint64, 0, len(s.nodes))
	for id := range s.nodes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// AllRelIDs returns the IDs of every relationship currently in the storage, sorted for deterministic output.
func (s *InMemoryStorage) AllRelIDs() []uint64 {
	ids := make([]uint64, 0, len(s.rels))
	for id := range s.rels {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// Nodes returns all nodes in unspecified order.
func (s *InMemoryStorage) Nodes() []*Node {
	out := make([]*Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		out = append(out, n)
	}
	if len(out) > 1 {
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	}
	return out
}

// Rels returns all relationships in unspecified order.
func (s *InMemoryStorage) Rels() []*Relationship {
	out := make([]*Relationship, 0, len(s.rels))
	for _, r := range s.rels {
		out = append(out, r)
	}
	if len(out) > 1 {
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	}
	return out
}

// Labels returns the distinct labels present in the storage, sorted.
func (s *InMemoryStorage) Labels() []string {
	ls := make([]string, 0, len(s.byLabel))
	for l := range s.byLabel {
		ls = append(ls, l)
	}
	sort.Strings(ls)
	return ls
}

// Types returns the distinct relationship types present, sorted.
func (s *InMemoryStorage) Types() []string {
	ts := make([]string, 0, len(s.byType))
	for t := range s.byType {
		ts = append(ts, t)
	}
	sort.Strings(ts)
	return ts
}

// GetNeighbors returns relationships touching id in the given direction, optionally filtered by relationship type
// (empty matches any). For Either both orientations are returned and r.Start/End reflect the stored orientation.
func (s *InMemoryStorage) GetNeighbors(id uint64, dir Direction, typ string) []*Relationship {
	var out []*Relationship
	collect := func(edgeMap map[uint64]uint64) {
		for relID := range edgeMap {
			if typ != "" && s.rels[relID].Type != typ {
				continue
			}
			out = append(out, s.rels[relID])
		}
	}
	switch dir {
	case Outgoing:
		collect(s.out[id])
	case Incoming:
		collect(s.in[id])
	default: // Either: dedupe by relID
		seen := make(map[uint64]struct{})
		for relID := range s.out[id] {
			if typ == "" || s.rels[relID].Type == typ {
				seen[relID] = struct{}{}
				out = append(out, s.rels[relID])
			}
		}
		for relID := range s.in[id] {
			if _, ok := seen[relID]; ok {
				continue
			}
			if typ == "" || s.rels[relID].Type == typ {
				out = append(out, s.rels[relID])
			}
		}
	}
	if len(out) > 1 {
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	}
	return out
}

type relationshipEndpoints struct {
	start uint64
	end   uint64
}

// GetRelationshipsBetween returns only the relationships connecting the two
// supplied endpoints in the requested pattern direction. The endpoint index
// avoids scanning unrelated relationships on a bound-endpoint expansion.
func (s *InMemoryStorage) GetRelationshipsBetween(start, end uint64, dir Direction, typ string) []*Relationship {
	ids := make(map[uint64]struct{})
	collect := func(pair relationshipEndpoints) {
		for id := range s.byEndpoints[pair] {
			if relationship := s.rels[id]; relationship != nil && (typ == "" || relationship.Type == typ) {
				ids[id] = struct{}{}
			}
		}
	}
	switch dir {
	case Outgoing:
		collect(relationshipEndpoints{start: start, end: end})
	case Incoming:
		collect(relationshipEndpoints{start: end, end: start})
	default:
		collect(relationshipEndpoints{start: start, end: end})
		if start != end {
			collect(relationshipEndpoints{start: end, end: start})
		}
	}
	ordered := make([]uint64, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	relationships := make([]*Relationship, 0, len(ordered))
	for _, id := range ordered {
		relationships = append(relationships, s.rels[id])
	}
	return relationships
}

func (s *InMemoryStorage) addRelationshipEndpointIndex(id, start, end uint64) {
	pair := relationshipEndpoints{start: start, end: end}
	if s.byEndpoints[pair] == nil {
		s.byEndpoints[pair] = make(map[uint64]struct{})
	}
	s.byEndpoints[pair][id] = struct{}{}
}

func (s *InMemoryStorage) removeRelationshipEndpointIndex(id, start, end uint64) {
	pair := relationshipEndpoints{start: start, end: end}
	delete(s.byEndpoints[pair], id)
	if len(s.byEndpoints[pair]) == 0 {
		delete(s.byEndpoints, pair)
	}
}
