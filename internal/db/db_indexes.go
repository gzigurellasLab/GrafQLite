package db

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func constraintCreationDisplayName(constraint uniqueConstraint) string {
	kind := normalizedConstraintKind(constraint.Kind)
	if kind == "NODE_PROPERTY_EXISTENCE" {
		return fmt.Sprintf("Constraint( type='NODE PROPERTY EXISTENCE', schema=(:%s {%s}), graphTypeDependence='INDEPENDENT' )",
			constraintSchemaIdentifier(constraint.Label), constraintSchemaIdentifier(constraint.Property))
	}
	if kind == "RELATIONSHIP_PROPERTY_EXISTENCE" {
		return fmt.Sprintf("Constraint( type='RELATIONSHIP PROPERTY EXISTENCE', schema=()-[:%s {%s}]-(), graphTypeDependence='INDEPENDENT' )",
			constraintSchemaIdentifier(constraint.Label), constraintSchemaIdentifier(constraint.Property))
	}
	return constraint.Name
}

func constraintSchemaIdentifier(identifier string) string {
	if regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}\p{M}\p{Pc}]*$`).MatchString(identifier) {
		return identifier
	}
	return "`" + strings.ReplaceAll(identifier, "`", "``") + "`"
}

func generatedConstraintName(constraint uniqueConstraint) string {
	properties := constraintProperties(constraint)
	kind := ""
	switch normalizedConstraintKind(constraint.Kind) {
	case "NODE_UNIQUENESS":
		kind = "NODE_PROPERTY_UNIQUENESS"
	case "NODE_KEY":
		kind = "NODE_KEY"
	case "NODE_PROPERTY_EXISTENCE":
		kind = "NODE_PROPERTY_EXISTENCE"
	case "NODE_PROPERTY_TYPE":
		kind = "NODE_PROPERTY_TYPE"
	case "RELATIONSHIP_UNIQUENESS":
		kind = "RELATIONSHIP_PROPERTY_UNIQUENESS"
	case "RELATIONSHIP_KEY":
		kind = "RELATIONSHIP_KEY"
	case "RELATIONSHIP_PROPERTY_EXISTENCE":
		kind = "RELATIONSHIP_PROPERTY_EXISTENCE"
	case "RELATIONSHIP_PROPERTY_TYPE":
		kind = "RELATIONSHIP_PROPERTY_TYPE"
	}
	if kind != "" {
		if name, ok := neo4jGraphTypeConstraintName(graphTypeConstraintRow{
			kind: kind, entityType: normalizedConstraintEntity(constraint.EntityType),
			element: constraint.Label, properties: properties, propertyType: constraint.ValueType,
		}); ok {
			return name
		}
	}
	identity := strings.Join([]string{
		normalizedConstraintKind(constraint.Kind),
		normalizedConstraintEntity(constraint.EntityType),
		constraint.Label,
		strings.Join(properties, "\x00"),
		constraint.ValueType,
		fmt.Sprint(constraint.Required),
	}, "\x00")
	digest := sha256.Sum256([]byte(identity))
	return "constraint_" + hex.EncodeToString(digest[:8])
}

func schemaAlreadyExistsNotification(command, existing string) map[string]any {
	descriptionStatement := strings.TrimPrefix(existing, "CREATE ")
	descriptionStatement = strings.Replace(descriptionStatement, " IF NOT EXISTS", "", 1)
	if optionsAt := strings.Index(descriptionStatement, " OPTIONS "); optionsAt >= 0 {
		descriptionStatement = descriptionStatement[:optionsAt]
	}
	title := "`" + command + "` has no effect."
	description := "`" + descriptionStatement + "` already exists."
	statusDescription := "note: successful completion - index or constraint already exists. The command '" + command +
		"' has no effect. The index or constraint specified by '" + descriptionStatement + "' already exists."
	return map[string]any{
		"gql_status":         "00NA0",
		"neo4j_code":         "Neo.ClientNotification.Schema.IndexOrConstraintAlreadyExists",
		"title":              title,
		"description":        description,
		"status_description": statusDescription,
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "SCHEMA", "_severity": "INFORMATION",
		},
	}
}

// providerNotification says that the option indexProvider has no use.
func providerNotification() map[string]any {
	const description = "The `indexProvider` option is deprecated and will be removed in a future version. " +
		"Neo4j does not use the given option but instead selects the most performant index provider available."
	return map[string]any{
		"gql_status":         "01N00",
		"neo4j_code":         "Neo.ClientNotification.Statement.FeatureDeprecationWarning",
		"title":              "This feature is deprecated and will be removed in future versions.",
		"description":        description,
		"status_description": "warn: feature deprecated. " + description,
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "DEPRECATION", "_severity": "WARNING",
		},
	}
}

// dimensionsNotification advises to give a vector index its dimensions.
func dimensionsNotification() map[string]any {
	const description = "When creating a vector index, `vector.dimensions` should be specified. Omitting it is allowed, " +
		"but specifying dimensions ensures that only vectors of that size are indexed and makes dimension mismatches fail clearly at query time. " +
		"For example, set `OPTIONS { indexConfig: { `vector.dimensions`: 1536 } }` when creating the index."
	return map[string]any{
		"gql_status":         "00NA2",
		"neo4j_code":         "Neo.ClientNotification.Schema.VectorIndexDimensionsNotSpecified",
		"title":              "Vector index dimensions not specified.",
		"description":        description,
		"status_description": "note: successful completion - vector index dimensions not specified. " + description,
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "SCHEMA", "_severity": "INFORMATION",
		},
	}
}

func schemaDoesNotExistNotification(kind, name string) map[string]any {
	command := "DROP " + kind + " " + quoteCypherSchemaName(name) + " IF EXISTS"
	return map[string]any{
		"gql_status":  "00NA1",
		"neo4j_code":  "Neo.ClientNotification.Schema.IndexOrConstraintDoesNotExist",
		"title":       "`" + command + "` has no effect.",
		"description": "`" + name + "` does not exist.",
		"status_description": "note: successful completion - index or constraint does not exist. The command '" + command +
			"' has no effect. The specified index or constraint `" + name + "` does not exist.",
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "SCHEMA", "_severity": "INFORMATION",
		},
	}
}

func constraintShowOptions(constraint uniqueConstraint) map[string]any {
	kind := normalizedConstraintKind(constraint.Kind)
	switch kind {
	case "NODE_UNIQUENESS", "NODE_KEY", "RELATIONSHIP_UNIQUENESS", "RELATIONSHIP_KEY":
	default:
		return nil
	}
	provider := "range-1.0"
	if configured, ok := constraint.Options["indexProvider"].(string); ok && configured != "" {
		provider = configured
	}
	config := map[string]any{}
	if existing, ok := constraint.Options["indexConfig"].(map[string]any); ok {
		config = cloneGraphTypeOptions(existing)
		if config == nil {
			config = map[string]any{}
		}
	}
	return map[string]any{"indexConfig": config, "indexProvider": provider}
}

func normalizedConstraintKind(kind string) string {
	switch kind {
	case "", "NODE_UNIQUENESS", "PROPERTY_UNIQUENESS":
		return "NODE_UNIQUENESS"
	default:
		return kind
	}
}

func normalizedConstraintEntity(entity string) string {
	if entity == "" {
		return "NODE"
	}
	return entity
}

func constraintProperties(c uniqueConstraint) []string {
	if len(c.Properties) != 0 {
		return c.Properties
	}
	if c.Property == "" {
		return nil
	}
	return []string{c.Property}
}

// showConstraints returns the table of SHOW CONSTRAINTS for a version of Cypher.
func (d *DB) showConstraints(version string) *cypher.Result {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	columns := []string{
		"id", "name", "type", "entityType", "labelsOrTypes", "properties", "enforcedLabel", "classification",
		"ownedIndex", "propertyType", "options", "createStatement",
	}
	var rows [][]any
	for i, c := range d.constraints {
		kind, entity := normalizedConstraintKind(c.Kind), normalizedConstraintEntity(c.EntityType)
		if strings.HasSuffix(kind, "_UNIQUENESS") {
			kind = shownUniqueness(entity, version)
		}
		var index, options any
		if used := constraintShowOptions(c); used != nil {
			index, options = c.Name, used
		}
		rows = append(rows, []any{
			int64(i), c.Name, kind, entity, []any{c.Label}, anyStrings(constraintProperties(c)), nil, "undesignated",
			index, nullIfEmpty(c.ValueType), options, showConstraintCreateStatement(c),
		})
	}
	for i, c := range graphTypeConstraintRows(d.graphType) {
		kind := c.kind
		if strings.HasSuffix(kind, "UNIQUENESS") {
			kind = shownUniqueness(c.entityType, version)
		}
		var properties, options any
		if c.properties != nil {
			properties = anyStrings(c.properties)
		}
		if c.options != nil {
			options = cloneGraphTypeOptions(c.options)
		}
		rows = append(rows, []any{
			int64(len(d.constraints) + i), c.name, kind, c.entityType, []any{c.element}, properties,
			nullIfEmpty(c.enforcedLabel), c.classification, nil, nullIfEmpty(c.propertyType), options, nullIfEmpty(c.createStatement),
		})
	}
	table := schemaTable(columns, rows)
	if version == "25" {
		return withoutProviderInOptions(table)
	}
	for i, row := range table.Rows {
		table.Rows[i] = slices.Delete(row, 6, 8)
	}
	table.Columns = slices.Delete(columns, 6, 8)
	return table
}

func shownUniqueness(entity, version string) string {
	switch {
	case version == "25":
		return entity + "_PROPERTY_UNIQUENESS"
	case entity == "RELATIONSHIP":
		return "RELATIONSHIP_UNIQUENESS"
	}
	return "UNIQUENESS"
}

// withoutProviderInOptions leaves the provider out of the options of indexes or
// constraints, as Cypher 25 does.
func withoutProviderInOptions(table *cypher.Result) *cypher.Result {
	column := slices.Index(table.Columns, "options")
	for _, row := range table.Rows {
		if options, ok := row[column].(map[string]any); ok {
			options = maps.Clone(options)
			delete(options, "indexProvider")
			row[column] = options
		}
	}
	return table
}

func nullIfEmpty(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func anyStrings(texts []string) []any {
	values := make([]any, len(texts))
	for i, text := range texts {
		values[i] = text
	}
	return values
}

// schemaTable orders the rows by the name in their second column.
func schemaTable(columns []string, rows [][]any) *cypher.Result {
	slices.SortStableFunc(rows, func(a, b []any) int { return strings.Compare(a[1].(string), b[1].(string)) })
	return &cypher.Result{Columns: columns, Rows: rows, RawRows: rows}
}

// schemaObjectNameExists must be called with constraintsMu held. Neo4j index
// names are unique across range, point, text, full-text, vector indexes, and
// constraints, rather than independently within each catalog.
func (d *DB) schemaObjectNameExists(name string) bool {
	return d.schemaIndexNameExists(name) || d.constraintNameExists(name)
}

func (d *DB) constraintNameExists(name string) bool {
	return slices.ContainsFunc(d.constraints, func(constraint uniqueConstraint) bool { return constraint.Name == name }) ||
		hasNamedGraphTypeConstraint(d.graphType.Constraints, name)
}

// schemaIndexNameExists must be called with constraintsMu held. Index names
// share the same namespace as standalone and graph-type constraints.
func (d *DB) schemaIndexNameExists(name string) bool {
	return slices.ContainsFunc(d.indexEntries(), func(entry indexEntry) bool { return entry.name == name && entry.owner == nil })
}

// propertyIndexesForCatalog returns the indexes that queries can use, with those
// that belong to constraints.
func propertyIndexesForCatalog(indexes []propertyIndex, constraints []uniqueConstraint) []graph.PropertyIndex {
	var result []graph.PropertyIndex
	for _, index := range indexes {
		if strings.EqualFold(index.Type, "LOOKUP") {
			continue
		}
		result = append(result, graph.PropertyIndex{
			Name: index.Name, Label: index.Label, RelationshipType: index.RelationshipType,
			Property: index.Property, Properties: append([]string(nil), index.Properties...),
			Type: index.Type, EntityType: index.EntityType, IndexConfig: cloneIndexConfig(index.IndexConfig),
		})
	}
	for _, constraint := range constraints {
		if constraintShowOptions(constraint) == nil {
			continue // the constraint has no index
		}
		index := graph.PropertyIndex{
			Name: constraint.Name, EntityType: "NODE", Label: constraint.Label,
			Properties: constraintProperties(constraint), Type: "RANGE", Unique: true,
		}
		if constraint.onRelationships() {
			index.EntityType, index.Label, index.RelationshipType = "RELATIONSHIP", "", constraint.Label
		}
		result = append(result, index)
	}
	return result
}

func cloneIndexConfig(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	result := make(map[string]any, len(source))
	for key, value := range source {
		switch typed := value.(type) {
		case []float64:
			result[key] = append([]float64(nil), typed...)
		case []any:
			result[key] = append([]any(nil), typed...)
		default:
			result[key] = value
		}
	}
	return result
}

func normalizeIndexConfig(source map[string]any) map[string]any {
	result := cloneIndexConfig(source)
	for key, value := range result {
		coordinates, ok := value.([]any)
		if !ok {
			continue
		}
		normalized := make([]float64, len(coordinates))
		valid := true
		for i, coordinate := range coordinates {
			switch number := coordinate.(type) {
			case float64:
				normalized[i] = number
			case int64:
				normalized[i] = float64(number)
			case int:
				normalized[i] = float64(number)
			default:
				valid = false
			}
		}
		if valid {
			result[key] = normalized
		}
	}
	return result
}

const (
	defaultFulltextAnalyzer         = "standard-no-stop-words"
	defaultVectorHNSWM              = 16
	defaultVectorHNSWEFConstruction = 100
)

func showVectorIndexConfig(idx graph.VectorIndex) map[string]any {
	config := map[string]any{
		"vector.similarity_function":  "COSINE",
		"vector.hnsw.m":               int64(defaultVectorHNSWM),
		"vector.hnsw.ef_construction": int64(defaultVectorHNSWEFConstruction),
	}
	if idx.Similarity != "" {
		config["vector.similarity_function"] = strings.ToUpper(idx.Similarity)
	}
	if idx.HNSWM > 0 {
		config["vector.hnsw.m"] = int64(idx.HNSWM)
	}
	if idx.HNSWEFConstruction > 0 {
		config["vector.hnsw.ef_construction"] = int64(idx.HNSWEFConstruction)
	}
	if idx.Dimensions > 0 {
		config["vector.dimensions"] = int64(idx.Dimensions)
	}
	if idx.DefaultSearchExpansionFactor > 0 {
		config["vector.default_search_expansion_factor"] = idx.DefaultSearchExpansionFactor
	}
	if idx.QuantizationType != "" {
		config["vector.quantization.type"] = strings.ToUpper(idx.QuantizationType)
	}
	if idx.QuantizationEnabled != nil {
		config["vector.quantization.enabled"] = *idx.QuantizationEnabled
	} else if idx.QuantizationType == "" {
		config["vector.quantization.enabled"] = true
	}
	return config
}

// showIndexCreateStatement writes the command that creates an index in the
// form that Neo4j shows: all names quoted and all settings listed.
func showIndexCreateStatement(name, kind, entityType string, entities, properties []string, config map[string]any) string {
	variable, tokens := "n", "labels"
	if entityType == "RELATIONSHIP" {
		variable, tokens = "r", "type"
	}
	head := "CREATE " + kind + " INDEX " + quoteCypherName(name) + " FOR " + showSchemaPattern(entityType, entities)
	references := showPropertyReferences(variable, properties)
	switch {
	case kind == "LOOKUP":
		return head + " ON EACH " + tokens + "(" + variable + ")"
	case kind == "FULLTEXT":
		head += " ON EACH [" + strings.Join(references, ", ") + "]"
	case kind == "VECTOR" && len(references) > 1:
		head += " ON (" + references[0] + ") WITH [" + strings.Join(references[1:], ", ") + "]"
	default:
		head += " ON (" + strings.Join(references, ", ") + ")"
	}
	if len(config) == 0 {
		return head
	}
	settings := make([]string, 0, len(config))
	for _, key := range slices.Sorted(maps.Keys(config)) {
		settings = append(settings, quoteCypherName(key)+": "+showSettingLiteral(config[key]))
	}
	return head + " OPTIONS {indexConfig: {" + strings.Join(settings, ",") + "}}"
}

func showConstraintCreateStatement(c uniqueConstraint) string {
	entityType, variable := normalizedConstraintEntity(c.EntityType), "n"
	if entityType == "RELATIONSHIP" {
		variable = "r"
	}
	requirement := ""
	switch kind := normalizedConstraintKind(c.Kind); {
	case strings.HasSuffix(kind, "_UNIQUENESS"):
		requirement = "UNIQUE"
	case strings.HasSuffix(kind, "_KEY"):
		requirement = entityType + " KEY"
	case strings.HasSuffix(kind, "_EXISTENCE"):
		requirement = "NOT NULL"
	default:
		requirement = ":: " + c.ValueType
	}
	return "CREATE CONSTRAINT " + quoteCypherName(c.Name) + " FOR " + showSchemaPattern(entityType, []string{c.Label}) +
		" REQUIRE (" + strings.Join(showPropertyReferences(variable, constraintProperties(c)), ", ") + ") IS " + requirement
}

func showSchemaPattern(entityType string, entities []string) string {
	names := make([]string, len(entities))
	for i, entity := range entities {
		names[i] = quoteCypherName(entity)
	}
	tokens := strings.Join(names, "|")
	if tokens != "" {
		tokens = ":" + tokens
	}
	if entityType == "RELATIONSHIP" {
		return "()-[r" + tokens + "]-()"
	}
	return "(n" + tokens + ")"
}

func showPropertyReferences(variable string, properties []string) []string {
	references := make([]string, len(properties))
	for i, property := range properties {
		references[i] = variable + "." + quoteCypherName(property)
	}
	return references
}

func showSettingLiteral(value any) string {
	switch value := value.(type) {
	case string:
		return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(value) + "'"
	case float64:
		return cypher.FormatFloat(value)
	case []any:
		parts := make([]string, len(value))
		for i, item := range value {
			parts[i] = showSettingLiteral(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []float64:
		parts := make([]string, len(value))
		for i, item := range value {
			parts[i] = showSettingLiteral(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return fmt.Sprint(value)
	}
}

// IndexNames returns a sorted snapshot of every schema index name visible in
// SHOW INDEXES, including lookup indexes and constraint-owned backing indexes.
func (d *DB) IndexNames() []string {
	result := d.showIndexes()
	names := make([]string, 0, len(result.Rows))
	for _, row := range result.Rows {
		if len(row) > 1 {
			if name, ok := row[1].(string); ok {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	return names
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
