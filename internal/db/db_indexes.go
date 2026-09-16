package db

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"reflect"
	"strings"
)

func (d *DB) createConstraint(c uniqueConstraint) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	for _, existing := range d.constraints {
		if existing.Name == c.Name {
			if existing.Label == c.Label && existing.Property == c.Property && reflect.DeepEqual(existing.Properties, c.Properties) && existing.Kind == c.Kind && existing.EntityType == c.EntityType && existing.ValueType == c.ValueType {
				if c.IfNotExists {
					return nil
				}
				return fmt.Errorf("constraint `%s` already exists", c.Name)
			}
			return fmt.Errorf("constraint `%s` already exists", c.Name)
		}
	}
	if err := validateConstraints(d.ds.Graph(), []uniqueConstraint{c}); err != nil {
		return err
	}
	next := append(append([]uniqueConstraint(nil), d.constraints...), c)
	if err := persistConstraintsTo(d.schemaStore, next); err != nil {
		return err
	}
	d.constraints = next
	return nil
}

func (d *DB) dropConstraint(name string, ifExists bool) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]uniqueConstraint, 0, len(d.constraints))
	found := false
	for _, c := range d.constraints {
		if c.Name == name {
			found = true
			continue
		}
		next = append(next, c)
	}
	if !found {
		if ifExists {
			return nil
		}
		return fmt.Errorf("constraint `%s` does not exist", name)
	}
	if err := persistConstraintsTo(d.schemaStore, next); err != nil {
		return err
	}
	d.constraints = next
	return nil
}

func (d *DB) showConstraints() *cypher.Result {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	cols := []string{"id", "name", "type", "entityType", "labelsOrTypes", "properties", "ownedIndex", "propertyType", "indexType", "options"}
	res := &cypher.Result{Columns: cols}
	for i, c := range d.constraints {
		typ := c.Kind
		if typ == "" {
			typ = "PROPERTY_UNIQUENESS"
		}
		if typ == "NODE_UNIQUENESS" {
			typ = "UNIQUENESS"
		}
		propertyType := any(nil)
		if c.ValueType != "" {
			propertyType = c.ValueType
		}
		properties := c.Properties
		if len(properties) == 0 {
			properties = []string{c.Property}
		}
		entityType := c.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		row := []any{int64(i), c.Name, typ, entityType, []any{c.Label}, properties, nil, propertyType, "RANGE", map[string]any{}}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func (d *DB) createIndex(idx propertyIndex) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if idx.EntityType == "" {
		idx.EntityType = "NODE"
	}
	for _, existing := range d.indexes {
		if existing.Name == idx.Name {
			existingEntityType := existing.EntityType
			if existingEntityType == "" {
				existingEntityType = "NODE"
			}
			existingType := existing.Type
			if existingType == "" {
				existingType = "RANGE"
			}
			if existing.Label == idx.Label && existing.RelationshipType == idx.RelationshipType && existing.Property == idx.Property && existingType == idx.Type && existingEntityType == idx.EntityType && idx.IfNotExists {
				return nil
			}
			return fmt.Errorf("index `%s` already exists", idx.Name)
		}
	}
	next := append(append([]propertyIndex(nil), d.indexes...), idx)
	if err := persistIndexesTo(d.schemaStore, next); err != nil {
		return err
	}
	d.indexes = next
	return nil
}

func (d *DB) dropIndex(name string, ifExists bool) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]propertyIndex, 0, len(d.indexes))
	found := false
	for _, idx := range d.indexes {
		if idx.Name == name {
			found = true
			continue
		}
		next = append(next, idx)
	}
	if !found {
		if ifExists {
			return nil
		}
		return fmt.Errorf("index `%s` does not exist", name)
	}
	if err := persistIndexesTo(d.schemaStore, next); err != nil {
		return err
	}
	d.indexes = next
	return nil
}

// dropAnyIndex implements Neo4j's generic DROP INDEX spelling.  The
// type-specific forms remain available, but Neo4j accepts the generic form
// for range, text, full-text, and vector indexes alike.
func (d *DB) dropAnyIndex(name string, ifExists bool) error {
	d.constraintsMu.RLock()
	fulltext := false
	vector := false
	for _, idx := range d.fulltext {
		if idx.Name == name {
			fulltext = true
			break
		}
	}
	if !fulltext {
		for _, idx := range d.vector {
			if idx.Name == name {
				vector = true
				break
			}
		}
	}
	d.constraintsMu.RUnlock()
	if fulltext {
		return d.dropFulltextIndex(name, ifExists)
	}
	if vector {
		return d.dropVectorIndex(name, ifExists)
	}
	return d.dropIndex(name, ifExists)
}

func (d *DB) showIndexes() *cypher.Result {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	cols := []string{"id", "name", "state", "populationPercent", "type", "entityType", "labelsOrTypes", "properties", "indexProvider", "owningConstraint", "options", "failureMessage"}
	res := &cypher.Result{Columns: cols}
	for i, idx := range d.indexes {
		entityType := idx.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		labelsOrTypes := []any{idx.Label}
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = []any{idx.RelationshipType}
		}
		indexType := idx.Type
		if indexType == "" {
			indexType = "RANGE"
		}
		provider := "range-1.0"
		if indexType == "TEXT" {
			provider = "text-2.0"
		}
		row := []any{int64(i), idx.Name, "ONLINE", float64(100), indexType, entityType, labelsOrTypes, []any{idx.Property}, provider, nil, map[string]any{}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	for i, idx := range d.fulltext {
		config := map[string]any{}
		if idx.Analyzer != "" {
			config["fulltext.analyzer"] = idx.Analyzer
		}
		config["fulltext.eventually_consistent"] = idx.EventuallyConsistent
		entityType := idx.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		labelsOrTypes := append([]string(nil), idx.Labels...)
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = append([]string(nil), idx.RelationshipTypes...)
		}
		row := []any{int64(len(d.indexes) + i), idx.Name, "ONLINE", float64(100), "FULLTEXT", entityType, labelsOrTypes, append([]string(nil), idx.Properties...), "fulltext-1.0", nil, map[string]any{"indexConfig": config}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	for i, idx := range d.vector {
		config := map[string]any{}
		if idx.Dimensions > 0 {
			config["vector.dimensions"] = int64(idx.Dimensions)
		}
		if idx.Similarity != "" && idx.Similarity != "cosine" {
			config["vector.similarity_function"] = idx.Similarity
		}
		if idx.QuantizationEnabled != nil {
			config["vector.quantization.enabled"] = *idx.QuantizationEnabled
		}
		if idx.QuantizationType != "" {
			config["vector.quantization.type"] = strings.ToUpper(idx.QuantizationType)
		}
		if idx.HNSWM > 0 {
			config["vector.hnsw.m"] = int64(idx.HNSWM)
		}
		if idx.HNSWEFConstruction > 0 {
			config["vector.hnsw.ef_construction"] = int64(idx.HNSWEFConstruction)
		}
		entityType := idx.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		labelsOrTypes := []string{idx.Label}
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = append([]string(nil), idx.RelationshipTypes...)
		}
		row := []any{int64(len(d.indexes) + len(d.fulltext) + i), idx.Name, "ONLINE", float64(100), "VECTOR", entityType, labelsOrTypes, []string{idx.Property}, "vector-1.0", nil, map[string]any{"indexConfig": config}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	// Neo4j maintains token lookup indexes for every database. Their names and
	// IDs are generated by Neo4j, so gql exposes deterministic names while
	// preserving the stable administrative shape and provider metadata.
	for i, entityType := range []string{"NODE", "RELATIONSHIP"} {
		row := []any{int64(len(d.indexes) + len(d.fulltext) + len(d.vector) + i),
			"gql_lookup_" + strings.ToLower(entityType), "ONLINE", float64(100),
			"LOOKUP", entityType, nil, nil, "token-lookup-1.0", nil, map[string]any{}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	// Neo4j exposes the range indexes owned by uniqueness and node-key
	// constraints in SHOW INDEXES as well. Keep these catalog rows derived from
	// the persisted constraint catalog; they are not independently droppable.
	for i, constraint := range d.constraints {
		if constraint.Kind != "PROPERTY_UNIQUENESS" && constraint.Kind != "NODE_UNIQUENESS" && constraint.Kind != "RELATIONSHIP_UNIQUENESS" && constraint.Kind != "NODE_KEY" {
			continue
		}
		entityType := constraint.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		properties := constraint.Properties
		if len(properties) == 0 {
			properties = []string{constraint.Property}
		}
		labelsOrTypes := []any{constraint.Label}
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = []any{constraint.Label}
		}
		propertyValues := make([]any, len(properties))
		for j, property := range properties {
			propertyValues[j] = property
		}
		row := []any{int64(len(d.indexes) + len(d.fulltext) + len(d.vector) + 2 + i), constraint.Name, "ONLINE", float64(100), "RANGE", entityType, labelsOrTypes, propertyValues, "range-1.0", constraint.Name, map[string]any{}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func (d *DB) showIndexesByType(indexType string) *cypher.Result {
	all := d.showIndexes()
	filtered := &cypher.Result{Columns: append([]string(nil), all.Columns...)}
	for i, row := range all.Rows {
		if len(row) > 4 && row[4] == indexType {
			filtered.Rows = append(filtered.Rows, row)
			if i < len(all.RawRows) {
				filtered.RawRows = append(filtered.RawRows, all.RawRows[i])
			}
		}
	}
	return filtered
}
