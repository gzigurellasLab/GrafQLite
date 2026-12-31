package graph

import (
	"maps"
	"strings"
	"sync"
)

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
}

// VectorIndex describes a node label or relationship type/property and optional
// dimensionality of a vector index. EntityType is NODE (the zero value) or
// RELATIONSHIP.
type VectorIndex struct {
	Name              string   `json:"name"`
	Label             string   `json:"label"`
	Labels            []string `json:"labels,omitempty"`
	RelationshipTypes []string `json:"relationshipTypes,omitempty"`
	EntityType        string   `json:"entityType,omitempty"`
	Property          string   `json:"property"`
	// FilterProperties are stored alongside the vector value so SEARCH WHERE
	// can apply predicates without fetching the entity's full property record.
	FilterProperties             []string `json:"filterProperties,omitempty"`
	Dimensions                   int      `json:"dimensions,omitempty"`
	Similarity                   string   `json:"similarity,omitempty"`
	QuantizationEnabled          *bool    `json:"quantizationEnabled,omitempty"`
	QuantizationType             string   `json:"quantizationType,omitempty"`
	DefaultSearchExpansionFactor float64  `json:"defaultSearchExpansionFactor,omitempty"`
	HNSWM                        int      `json:"hnswM,omitempty"`
	HNSWEFConstruction           int      `json:"hnswEfConstruction,omitempty"`
}

// PropertyIndex describes a persisted range, point, or text schema index.
// The matcher uses eligible node indexes to narrow equality candidates; text
// indexes remain available through their dedicated procedures.
type PropertyIndex struct {
	Name             string
	Label            string
	RelationshipType string
	Property         string
	Properties       []string
	Type             string
	EntityType       string
	IndexConfig      map[string]any
	// Unique is set for the index of a uniqueness or key constraint.
	Unique bool
}

// IndexCatalog is shared by graph snapshots. Its definitions are changed only
// by the database facade while query paths take read locks.
type IndexCatalog struct {
	mu       sync.RWMutex
	property []PropertyIndex
	fulltext map[string]FulltextIndex
	vector   map[string]VectorIndex
}

func (c *IndexCatalog) SetPropertyIndexes(indexes []PropertyIndex) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.property = make([]PropertyIndex, len(indexes))
	for i, index := range indexes {
		c.property[i] = index
		c.property[i].Properties = append([]string(nil), index.Properties...)
		if index.IndexConfig != nil {
			c.property[i].IndexConfig = make(map[string]any, len(index.IndexConfig))
			for key, value := range index.IndexConfig {
				if coordinates, ok := value.([]float64); ok {
					c.property[i].IndexConfig[key] = append([]float64(nil), coordinates...)
				} else {
					c.property[i].IndexConfig[key] = value
				}
			}
		}
	}
}

// PropertyIndexNamed returns the range, point or text index with this name.
func (c *IndexCatalog) PropertyIndexNamed(name string) (PropertyIndex, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, index := range c.property {
		if index.Name == name {
			return index, true
		}
	}
	return PropertyIndex{}, false
}

// PropertyIndexesOf returns the range, point and text indexes of a label, or of
// a relationship type if entityType is RELATIONSHIP.
func (c *IndexCatalog) PropertyIndexesOf(entityType, token string) []PropertyIndex {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var found []PropertyIndex
	for _, index := range c.property {
		relationship := index.EntityType == "RELATIONSHIP"
		if relationship == (entityType == "RELATIONSHIP") && (relationship && index.RelationshipType == token || !relationship && index.Label == token) {
			found = append(found, index)
		}
	}
	return found
}

// FindPropertyIndexByHint resolves an index family/token/property tuple used
// by a Cypher USING INDEX hint. Property order matters for composite indexes.
func (c *IndexCatalog) FindPropertyIndexByHint(entityType, token string, properties []string, indexType string) (PropertyIndex, bool) {
	if c == nil || len(properties) == 0 {
		return PropertyIndex{}, false
	}
	wantEntity := strings.ToUpper(entityType)
	wantType := strings.ToUpper(indexType)
	if wantType == "" {
		wantType = "RANGE"
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var best PropertyIndex
	for _, index := range c.property {
		actualEntity := strings.ToUpper(index.EntityType)
		if actualEntity == "" {
			actualEntity = "NODE"
		}
		actualType := strings.ToUpper(index.Type)
		if actualType == "" {
			actualType = "RANGE"
		}
		actualToken := index.Label
		if actualEntity == "RELATIONSHIP" {
			actualToken = index.RelationshipType
		}
		actualProperties := index.Properties
		if len(actualProperties) == 0 && index.Property != "" {
			actualProperties = []string{index.Property}
		}
		if actualEntity != wantEntity || actualType != wantType || actualToken != token || len(actualProperties) != len(properties) {
			continue
		}
		matches := true
		for position := range properties {
			if actualProperties[position] != properties[position] {
				matches = false
				break
			}
		}
		if matches && (best.Name == "" || index.Name < best.Name) {
			best = index
		}
	}
	return best, best.Name != ""
}

// FindNodePropertyIndex returns a node range/point index only when the supplied
// equality predicates cover every indexed property. Composite indexes are not
// usable for a seek from only a leading-property prefix.
func (c *IndexCatalog) FindNodePropertyIndex(label string, values map[string]any) (PropertyIndex, []string, bool) {
	return c.findPropertyIndex("NODE", label, values)
}

func (c *IndexCatalog) FindRelationshipPropertyIndex(typ string, values map[string]any) (PropertyIndex, []string, bool) {
	return c.findPropertyIndex("RELATIONSHIP", typ, values)
}

// FindNodeCompositeRangeIndex selects a RANGE index whose leading properties
// have equality predicates and whose next property has an ordered predicate.
// The returned property slice is the equality prefix, in index order.
func (c *IndexCatalog) FindNodeCompositeRangeIndex(label string, equalities map[string]any, rangeProperty string) (PropertyIndex, []string, bool) {
	return c.findCompositeRangeIndex("NODE", label, equalities, rangeProperty)
}

func (c *IndexCatalog) FindRelationshipCompositeRangeIndex(typ string, equalities map[string]any, rangeProperty string) (PropertyIndex, []string, bool) {
	return c.findCompositeRangeIndex("RELATIONSHIP", typ, equalities, rangeProperty)
}

func (c *IndexCatalog) findCompositeRangeIndex(entityType, token string, equalities map[string]any, rangeProperty string) (PropertyIndex, []string, bool) {
	if c == nil || len(equalities) == 0 || rangeProperty == "" {
		return PropertyIndex{}, nil, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var best PropertyIndex
	var bestPrefix []string
	for _, index := range c.property {
		indexEntityType := index.EntityType
		if indexEntityType == "" {
			indexEntityType = "NODE"
		}
		indexType := index.Type
		if indexType == "" {
			indexType = "RANGE"
		}
		indexToken := index.Label
		if indexEntityType == "RELATIONSHIP" {
			indexToken = index.RelationshipType
		}
		if indexEntityType != entityType || indexToken != token || indexType != "RANGE" {
			continue
		}
		properties := index.Properties
		if len(properties) == 0 && index.Property != "" {
			properties = []string{index.Property}
		}
		if len(properties) < 2 {
			continue
		}
		prefixLength := 0
		for prefixLength < len(properties)-1 {
			if _, ok := equalities[properties[prefixLength]]; !ok {
				break
			}
			prefixLength++
		}
		if prefixLength == 0 || properties[prefixLength] != rangeProperty {
			continue
		}
		if prefixLength > len(bestPrefix) || (prefixLength == len(bestPrefix) && (best.Name == "" || index.Name < best.Name)) {
			best = index
			bestPrefix = append([]string(nil), properties[:prefixLength]...)
		}
	}
	return best, bestPrefix, best.Name != ""
}

func (c *IndexCatalog) FindNodePropertyRangeIndex(label, property string) (PropertyIndex, bool) {
	return c.findPropertyRangeIndex("NODE", label, property)
}

func (c *IndexCatalog) FindNodePointIndex(label, property string) (PropertyIndex, bool) {
	if c == nil {
		return PropertyIndex{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var best PropertyIndex
	for _, index := range c.property {
		entityType := index.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		indexType := index.Type
		if indexType == "" {
			indexType = "RANGE"
		}
		properties := index.Properties
		if len(properties) == 0 && index.Property != "" {
			properties = []string{index.Property}
		}
		if entityType != "NODE" || indexType != "POINT" || index.Label != label || len(properties) != 1 || properties[0] != property {
			continue
		}
		if best.Name == "" || index.Name < best.Name {
			best = index
		}
	}
	return best, best.Name != ""
}

func (c *IndexCatalog) FindRelationshipPointIndex(typ, property string) (PropertyIndex, bool) {
	if c == nil {
		return PropertyIndex{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var best PropertyIndex
	for _, index := range c.property {
		entityType := index.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		indexType := index.Type
		if indexType == "" {
			indexType = "RANGE"
		}
		properties := index.Properties
		if len(properties) == 0 && index.Property != "" {
			properties = []string{index.Property}
		}
		if entityType != "RELATIONSHIP" || indexType != "POINT" || index.RelationshipType != typ || len(properties) != 1 || properties[0] != property {
			continue
		}
		if best.Name == "" || index.Name < best.Name {
			best = index
		}
	}
	return best, best.Name != ""
}

func (c *IndexCatalog) FindRelationshipPropertyRangeIndex(typ, property string) (PropertyIndex, bool) {
	return c.findPropertyRangeIndex("RELATIONSHIP", typ, property)
}

func (c *IndexCatalog) findPropertyRangeIndex(entityType, token, property string) (PropertyIndex, bool) {
	if c == nil {
		return PropertyIndex{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var best PropertyIndex
	for _, index := range c.property {
		indexEntityType := index.EntityType
		if indexEntityType == "" {
			indexEntityType = "NODE"
		}
		indexType := index.Type
		if indexType == "" {
			indexType = "RANGE"
		}
		indexToken := index.Label
		if indexEntityType == "RELATIONSHIP" {
			indexToken = index.RelationshipType
		}
		properties := index.Properties
		if len(properties) == 0 && index.Property != "" {
			properties = []string{index.Property}
		}
		if indexEntityType != entityType || indexToken != token || indexType != "RANGE" || len(properties) == 0 || properties[0] != property {
			continue
		}
		if best.Name == "" || index.Name < best.Name {
			best = index
		}
	}
	return best, best.Name != ""
}

func (c *IndexCatalog) findPropertyIndex(entityType, token string, values map[string]any) (PropertyIndex, []string, bool) {
	if c == nil {
		return PropertyIndex{}, nil, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var best PropertyIndex
	var bestProperties []string
	for _, index := range c.property {
		indexEntityType := index.EntityType
		if indexEntityType == "" {
			indexEntityType = "NODE"
		}
		indexType := index.Type
		if indexType == "" {
			indexType = "RANGE"
		}
		tokenMatches := index.Label == token
		if indexEntityType == "RELATIONSHIP" {
			tokenMatches = index.RelationshipType == token
		}
		if indexEntityType != entityType || !tokenMatches || (indexType != "RANGE" && indexType != "POINT") {
			continue
		}
		properties := index.Properties
		if len(properties) == 0 && index.Property != "" {
			properties = []string{index.Property}
		}
		prefix := 0
		for _, property := range properties {
			if _, ok := values[property]; !ok {
				break
			}
			prefix++
		}
		if prefix == 0 || prefix != len(properties) {
			continue
		}
		if prefix > len(bestProperties) || (prefix == len(bestProperties) && (best.Name == "" || index.Name < best.Name)) {
			best = index
			bestProperties = append([]string(nil), properties[:prefix]...)
		}
	}
	return best, bestProperties, len(bestProperties) > 0
}

func NewIndexCatalog() *IndexCatalog {
	return &IndexCatalog{fulltext: map[string]FulltextIndex{}, vector: map[string]VectorIndex{}}
}

// CopyFrom replaces the whole catalog at once.
func (c *IndexCatalog) CopyFrom(source *IndexCatalog) {
	source.mu.RLock()
	property := append([]PropertyIndex(nil), source.property...)
	fulltext, vector := maps.Clone(source.fulltext), maps.Clone(source.vector)
	source.mu.RUnlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.property, c.fulltext, c.vector = property, fulltext, vector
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
	index.RelationshipTypes = append([]string(nil), index.RelationshipTypes...)
	index.Labels = append([]string(nil), index.Labels...)
	index.FilterProperties = append([]string(nil), index.FilterProperties...)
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
	index.RelationshipTypes = append([]string(nil), index.RelationshipTypes...)
	index.Labels = append([]string(nil), index.Labels...)
	index.FilterProperties = append([]string(nil), index.FilterProperties...)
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
		if index.Label == label || containsString(index.Labels, label) {
			return index, true
		}
	}
	return VectorIndex{}, false
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
