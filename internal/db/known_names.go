package db

import (
	"slices"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// knownNames has the names that writes gave to this database since it was
// opened. As in Neo4j, a name stays known when nothing uses it anymore.
type knownNames struct {
	mu               sync.RWMutex
	names            storage.MutationNames
	readPropertyKeys bool // of the data that was there at the start
}

func (k *knownNames) add(mutations []storage.Mutation) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.names.Add(mutations)
}

// HasLabel reports whether the data, the schema or a write of this database
// has the label.
func (d *DB) HasLabel(name string) bool {
	d.known.mu.RLock()
	known := d.known.names.Labels[name]
	d.known.mu.RUnlock()
	return known || d.ds.Graph().NodeCountByLabel(name) != 0 || d.schemaHas(func(part schemaPart) bool {
		return slices.Contains(part.labels, name)
	})
}

// HasRelationshipType is like HasLabel for a relationship type.
func (d *DB) HasRelationshipType(name string) bool {
	d.known.mu.RLock()
	known := d.known.names.RelationshipTypes[name]
	d.known.mu.RUnlock()
	return known || slices.Contains(d.ds.Graph().Types(), name) || d.schemaHas(func(part schemaPart) bool {
		return slices.Contains(part.types, name)
	})
}

// HasPropertyKey is like HasLabel for a property key. The first name that is
// not known from a write makes it read the keys of all data.
func (d *DB) HasPropertyKey(name string) bool {
	d.known.mu.RLock()
	known, complete := d.known.names.PropertyKeys[name], d.known.readPropertyKeys
	d.known.mu.RUnlock()
	if known || d.schemaHas(func(part schemaPart) bool { return slices.Contains(part.properties, name) }) {
		return true
	}
	if complete {
		return false
	}
	d.known.mu.Lock()
	defer d.known.mu.Unlock()
	return d.allPropertyKeysLocked()[name]
}

// UsageOfIndexes returns what is known of each kind of index, such as RANGE.
func (d *DB) UsageOfIndexes() map[string]graph.KindUsage { return d.catalog.UsageOfKinds() }

// PropertyKeyCount returns how many property keys the data has or had.
func (d *DB) PropertyKeyCount() int {
	d.known.mu.Lock()
	defer d.known.mu.Unlock()
	return len(d.allPropertyKeysLocked())
}

func (d *DB) allPropertyKeysLocked() map[string]bool {
	if !d.known.readPropertyKeys {
		d.known.names.AddPropertyKeys(d.ds.Graph())
		d.known.readPropertyKeys = true
	}
	return d.known.names.PropertyKeys
}

// schemaPart are the names that an index, a constraint or the token catalog has.
type schemaPart struct{ labels, types, properties []string }

func (d *DB) schemaHas(matches func(schemaPart) bool) bool {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	tokens := d.tokens.names()
	if matches(schemaPart{tokens.Labels, tokens.RelationshipTypes, tokens.Properties}) {
		return true
	}
	for _, constraint := range d.constraints {
		names := schemaPart{properties: append([]string{constraint.Property}, constraint.Properties...)}
		if constraint.EntityType == "RELATIONSHIP" {
			names.types = []string{constraint.Label}
		} else {
			names.labels = []string{constraint.Label}
		}
		if matches(names) {
			return true
		}
	}
	return slices.ContainsFunc(d.indexes, func(index propertyIndex) bool {
		return matches(schemaPart{[]string{index.Label}, []string{index.RelationshipType}, append([]string{index.Property}, index.Properties...)})
	}) || slices.ContainsFunc(d.fulltext, func(index graph.FulltextIndex) bool {
		return matches(schemaPart{index.Labels, index.RelationshipTypes, index.Properties})
	}) || slices.ContainsFunc(d.vector, func(index graph.VectorIndex) bool {
		names := schemaPart{index.Labels, index.RelationshipTypes, append([]string{index.Property}, index.FilterProperties...)}
		if index.EntityType == "RELATIONSHIP" {
			names.types = append([]string{index.Label}, names.types...)
		} else {
			names.labels = append([]string{index.Label}, names.labels...)
		}
		return matches(names)
	})
}

// IndexCatalog returns the indexes of the database.
func (d *DB) IndexCatalog() *graph.IndexCatalog { return d.catalog }
