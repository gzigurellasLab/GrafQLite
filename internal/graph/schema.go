package graph

import "sync"

// FulltextIndex describes the labels or relationship types and string
// properties covered by a full-text index. EntityType is NODE (the historical
// zero value) or RELATIONSHIP.
type FulltextIndex struct {
	Name                 string   `json:"name"`
	Labels               []string `json:"labels,omitempty"`
	RelationshipTypes    []string `json:"relationshipTypes,omitempty"`
	Properties           []string `json:"properties"`
	EntityType           string   `json:"entityType,omitempty"`
	Analyzer             string   `json:"analyzer,omitempty"`
	EventuallyConsistent bool     `json:"eventuallyConsistent,omitempty"`
	IfNotExists          bool     `json:"-"`
}

// VectorIndex describes a node label or relationship type/property and optional
// dimensionality of a vector index. EntityType is NODE (the zero value) or
// RELATIONSHIP.
type VectorIndex struct {
	Name                string   `json:"name"`
	Label               string   `json:"label"`
	RelationshipTypes   []string `json:"relationshipTypes,omitempty"`
	EntityType          string   `json:"entityType,omitempty"`
	Property            string   `json:"property"`
	Dimensions          int      `json:"dimensions,omitempty"`
	Similarity          string   `json:"similarity,omitempty"`
	QuantizationEnabled *bool    `json:"quantizationEnabled,omitempty"`
	QuantizationType    string   `json:"quantizationType,omitempty"`
	HNSWM               int      `json:"hnswM,omitempty"`
	HNSWEFConstruction  int      `json:"hnswEfConstruction,omitempty"`
	IfNotExists         bool     `json:"-"`
}

// IndexCatalog is shared by graph snapshots. Its definitions are changed only
// by the database facade while query paths take read locks.
type IndexCatalog struct {
	mu       sync.RWMutex
	fulltext map[string]FulltextIndex
	vector   map[string]VectorIndex
}

func NewIndexCatalog() *IndexCatalog {
	return &IndexCatalog{fulltext: map[string]FulltextIndex{}, vector: map[string]VectorIndex{}}
}

func (c *IndexCatalog) PutFulltext(index FulltextIndex) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fulltext == nil {
		c.fulltext = map[string]FulltextIndex{}
	}
	index.Labels = append([]string(nil), index.Labels...)
	index.RelationshipTypes = append([]string(nil), index.RelationshipTypes...)
	index.Properties = append([]string(nil), index.Properties...)
	c.fulltext[index.Name] = index
}

func (c *IndexCatalog) DeleteFulltext(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.fulltext[name]; !ok {
		return false
	}
	delete(c.fulltext, name)
	return true
}

func (c *IndexCatalog) Fulltext(name string) (FulltextIndex, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	index, ok := c.fulltext[name]
	if ok {
		index.Labels = append([]string(nil), index.Labels...)
		index.RelationshipTypes = append([]string(nil), index.RelationshipTypes...)
		index.Properties = append([]string(nil), index.Properties...)
	}
	return index, ok
}

func (c *IndexCatalog) PutVector(index VectorIndex) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vector == nil {
		c.vector = map[string]VectorIndex{}
	}
	c.vector[index.Name] = index
}
func (c *IndexCatalog) DeleteVector(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.vector[name]; !ok {
		return false
	}
	delete(c.vector, name)
	return true
}
func (c *IndexCatalog) Vector(name string) (VectorIndex, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	index, ok := c.vector[name]
	return index, ok
}

// FindVector returns the first node vector index matching a label and property.
// It is used by the Cypher vector-seek planner to carry persisted HNSW tuning
// into the in-memory ANN topology.
func (c *IndexCatalog) FindVector(label, property string) (VectorIndex, bool) {
	if c == nil {
		return VectorIndex{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, index := range c.vector {
		if index.EntityType == "RELATIONSHIP" || index.Property != property {
			continue
		}
		if index.Label == label {
			return index, true
		}
	}
	return VectorIndex{}, false
}
