package db

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/fulltext"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// indexEntry describes an index of any kind.
type indexEntry struct {
	name, kind, entityType string
	// tokens are the labels or the relationship types.
	tokens, properties, filterProperties []string
	provider                             string
	config                               map[string]any
	// owner is the constraint that the index belongs to.
	owner *uniqueConstraint
}

// indexEntries lists all indexes. The caller holds constraintsMu.
func (d *DB) indexEntries() []indexEntry {
	var entries []indexEntry
	add := func(entry indexEntry) {
		if entry.entityType == "" {
			entry.entityType = "NODE"
		}
		entries = append(entries, entry)
	}
	for _, index := range d.indexes {
		kind := index.Type
		if kind == "" {
			kind = "RANGE"
		}
		token := index.Label
		if index.EntityType == "RELATIONSHIP" {
			token = index.RelationshipType
		}
		properties := index.Properties
		if len(properties) == 0 {
			properties = []string{index.Property}
		}
		provider := map[string]string{"RANGE": "range-1.0", "TEXT": "text-2.0", "POINT": "point-1.0"}[kind]
		add(indexEntry{
			name: index.Name, kind: kind, entityType: index.EntityType, tokens: []string{token}, properties: properties,
			provider: provider, config: cloneIndexConfig(index.IndexConfig),
		})
	}
	for _, index := range d.fulltext {
		analyzer := index.Analyzer
		if analyzer == "" {
			analyzer = defaultFulltextAnalyzer
		}
		tokens := index.Labels
		if index.EntityType == "RELATIONSHIP" {
			tokens = index.RelationshipTypes
		}
		add(indexEntry{
			name: index.Name, kind: "FULLTEXT", entityType: index.EntityType, tokens: tokens, properties: index.Properties,
			provider: "fulltext-1.0",
			config:   map[string]any{"fulltext.analyzer": analyzer, "fulltext.eventually_consistent": index.EventuallyConsistent},
		})
	}
	for _, index := range d.vector {
		tokens := index.Labels
		if len(tokens) == 0 && index.Label != "" {
			tokens = []string{index.Label}
		}
		if index.EntityType == "RELATIONSHIP" {
			tokens = index.RelationshipTypes
		}
		add(indexEntry{
			name: index.Name, kind: "VECTOR", entityType: index.EntityType, tokens: tokens, properties: []string{index.Property},
			filterProperties: index.FilterProperties, provider: "vector-2.0", config: showVectorIndexConfig(index),
		})
	}
	for _, index := range d.lookupIndexes {
		add(indexEntry{name: index.Name, kind: "LOOKUP", entityType: strings.ToUpper(index.EntityType), provider: "token-lookup-1.0"})
	}
	// Uniqueness and key constraints own a range index, which cannot be
	// dropped alone.
	for i, constraint := range d.constraints {
		options := constraintShowOptions(constraint)
		if options == nil {
			continue
		}
		config, _ := options["indexConfig"].(map[string]any)
		provider, _ := options["indexProvider"].(string)
		add(indexEntry{
			name: constraint.Name, kind: "RANGE", entityType: constraint.EntityType, tokens: []string{constraint.Label},
			properties: constraintProperties(constraint), provider: provider, config: config, owner: &d.constraints[i],
		})
	}
	return entries
}

// sameSchema reports whether two indexes are of the same kind and on the same
// properties of the same elements. Their settings do not matter.
func (e indexEntry) sameSchema(other indexEntry) bool {
	return e.kind == other.kind && e.entityType == other.entityType && slices.Equal(e.tokens, other.tokens) &&
		slices.Equal(e.properties, other.properties) && slices.Equal(e.filterProperties, other.filterProperties)
}

// schema writes what the index covers as error messages show it, which is
// without quotes.
func (e indexEntry) schema(separator string) string {
	tokens, properties := strings.Join(e.tokens, separator), " {"+strings.Join(slices.Concat(e.properties, e.filterProperties), ", ")+"}"
	relationship := e.entityType == "RELATIONSHIP"
	if e.kind == "LOOKUP" {
		tokens, properties = "<any-labels>", ""
		if relationship {
			tokens = "<any-types>"
		}
	}
	if relationship {
		return "()-[:" + tokens + properties + "]-()"
	}
	return "(:" + tokens + properties + ")"
}

// statement writes the command that creates the index.
func (e indexEntry) statement() string {
	command := cypher.SchemaCommand{
		Kind: e.kind, Name: e.name, Named: true, Relationship: e.entityType == "RELATIONSHIP",
		Tokens: e.tokens, Properties: e.properties, FilterProperties: e.filterProperties,
	}
	return command.Statement("")
}

// indexConflict looks for what prevents the creation of an index. With IF NOT
// EXISTS an index with the same schema or name is no error, and the result is
// the command that creates that index. The caller holds constraintsMu.
func (d *DB) indexConflict(wanted indexEntry, ifNotExists bool, separator string) (existing string, err error) {
	entries := d.indexEntries()
	named := slices.IndexFunc(entries, func(entry indexEntry) bool { return entry.name == wanted.name })
	similar := slices.IndexFunc(entries, wanted.sameSchema)
	if ifNotExists && similar >= 0 {
		return entries[similar].statement(), nil
	}
	if ifNotExists && named >= 0 {
		return entries[named].statement(), nil
	}
	if slices.ContainsFunc(d.allConstraints(), func(c uniqueConstraint) bool { return c.Name == wanted.name }) {
		return "", commandErrorf(constraintNameTaken, "There already exists a constraint called '%s'.", wanted.name).with(gqlstatus.New("22N67", wanted.name))
	}
	if named >= 0 {
		entry := entries[named]
		if entry.sameSchema(wanted) {
			return "", commandErrorf(equivalentSchema, "An equivalent index already exists, 'Index( id=%d, name='%s', type='%s', schema=%s, indexProvider='%s' )'.",
				named, entry.name, entry.kind, entry.schema(separator), entry.provider).with(gqlstatus.New("22N70", entry.name))
		}
		return "", commandErrorf(indexNameTaken, "There already exists an index called '%s'.", wanted.name).with(gqlstatus.New("22N71", wanted.name))
	}
	if similar < 0 {
		return "", nil
	}
	schema := wanted.schema("|")
	if owner := entries[similar].owner; owner != nil {
		return "", commandErrorf(constraintExists, "There is a uniqueness constraint on %s, so an index is already created that matches this.", wanted.schema(separator)).
			with(gqlstatus.New("22N74", owner.Name).Because("22N70", schema))
	}
	return "", commandErrorf(indexExists, "There already exists an index %s.", wanted.schema(separator)).with(gqlstatus.New("22N70", schema))
}

const (
	equivalentSchema    = "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
	indexExists         = "Neo.ClientError.Schema.IndexAlreadyExists"
	indexNameTaken      = "Neo.ClientError.Schema.IndexWithNameAlreadyExists"
	constraintExists    = "Neo.ClientError.Schema.ConstraintAlreadyExists"
	constraintNameTaken = "Neo.ClientError.Schema.ConstraintWithNameAlreadyExists"
	indexDropFailed     = "Neo.DatabaseError.Schema.IndexDropFailed"
)

func (d *DB) setPropertyIndexes(indexes []propertyIndex) error {
	if err := persistIndexesTo(d.schemaStore, indexes); err != nil {
		return err
	}
	d.indexes = indexes
	d.catalog.SetPropertyIndexes(propertyIndexesForCatalog(indexes, d.constraints))
	return nil
}

func (d *DB) setLookupIndexes(indexes []propertyIndex) error {
	if err := persistSchemaListTo(d.schemaStore, lookupIndexesCatalogName, indexes); err != nil {
		return err
	}
	d.lookupIndexes = indexes
	return nil
}

func (d *DB) addFulltextIndex(index graph.FulltextIndex) error {
	if index.Analyzer != "" && !fulltext.IsAnalyzer(index.Analyzer) {
		return fmt.Errorf("unsupported full-text analyzer %q", index.Analyzer)
	}
	next := append(slices.Clone(d.fulltext), index)
	if err := persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err != nil {
		return err
	}
	d.fulltext = next
	d.catalog.PutFulltext(index)
	return nil
}

func (d *DB) addVectorIndex(index graph.VectorIndex) error {
	next := append(slices.Clone(d.vector), index)
	if err := persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err != nil {
		return err
	}
	d.vector = next
	d.catalog.PutVector(index)
	return nil
}

// dropIndex drops an index and reports whether there was one. Without a kind, the
// index can have any.
func (d *DB) dropIndex(kind, name string, ifExists bool) (bool, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	entries := d.indexEntries()
	found := slices.IndexFunc(entries, func(entry indexEntry) bool { return entry.name == name && (kind == "" || entry.kind == kind) })
	if found < 0 {
		if ifExists {
			return false, nil
		}
		return false, commandErrorf(indexDropFailed, "Unable to drop index called `%s`. There is no such index.", name).
			with(gqlstatus.New("50N10", name).Because("22N69", name))
	}
	if entries[found].owner != nil {
		return false, commandErrorf(indexDropFailed, "Unable to drop index: Index belongs to constraint: `%s`", name).
			with(gqlstatus.New("50N10", name).Because("22NBC", name))
	}
	var err error
	hasName := func(index propertyIndex) bool { return index.Name == name }
	switch entries[found].kind {
	case "LOOKUP":
		err = d.setLookupIndexes(slices.DeleteFunc(slices.Clone(d.lookupIndexes), hasName))
	case "FULLTEXT":
		next := slices.DeleteFunc(slices.Clone(d.fulltext), func(index graph.FulltextIndex) bool { return index.Name == name })
		if err = persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err == nil {
			d.fulltext = next
			d.catalog.DeleteFulltext(name)
		}
	case "VECTOR":
		next := slices.DeleteFunc(slices.Clone(d.vector), func(index graph.VectorIndex) bool { return index.Name == name })
		if err = persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err == nil {
			d.vector = next
			d.catalog.DeleteVector(name)
		}
	default:
		err = d.setPropertyIndexes(slices.DeleteFunc(slices.Clone(d.indexes), hasName))
	}
	return err == nil, err
}

func (d *DB) showIndexes() *cypher.Result {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	columns := []string{"id", "name", "state", "populationPercent", "type", "entityType", "labelsOrTypes", "properties", "indexProvider", "owningConstraint", "lastRead", "readCount", "trackedSince", "options", "failureMessage", "createStatement"}
	var rows [][]any
	for i, index := range d.indexEntries() {
		config := index.config
		if config == nil {
			config = map[string]any{}
		}
		properties := slices.Concat(index.properties, index.filterProperties)
		var labelsOrTypes, propertyNames, owner any
		if index.kind != "LOOKUP" {
			labelsOrTypes, propertyNames = anyStrings(index.tokens), anyStrings(properties)
		}
		statement := showIndexCreateStatement(index.name, index.kind, index.entityType, index.tokens, properties, config)
		if index.owner != nil {
			owner, statement = index.owner.Name, showConstraintCreateStatement(*index.owner)
		}
		options := map[string]any{"indexConfig": config, "indexProvider": index.provider}
		usage, tracked := d.catalog.Usage(index.name)
		if index.kind == "LOOKUP" {
			usage, tracked = d.catalog.LookupUsage(index.entityType)
		}
		var reads any
		if tracked {
			reads = int64(usage.Reads)
		}
		rows = append(rows, []any{
			int64(i), index.name, "ONLINE", float64(100), index.kind, index.entityType, labelsOrTypes, propertyNames, index.provider,
			owner, timeOrNull(usage.LastRead), reads, timeOrNull(usage.Since), options, "", statement,
		})
	}
	return schemaTable(columns, rows)
}
