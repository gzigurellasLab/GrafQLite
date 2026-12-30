package db

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func (d *DB) createConstraint(c uniqueConstraint) (string, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if c.Name != "" && hasNamedGraphTypeConstraint(d.graphType.Constraints, c.Name) {
		if c.IfNotExists {
			return graphTypeConstraintCreateStatementByName(d.graphType.Constraints, c.Name), nil
		}
		return "", fmt.Errorf("constraint `%s` already exists", c.Name)
	}
	for _, existing := range d.constraints {
		if existing.Name == c.Name {
			if c.IfNotExists {
				return schemaConstraintCreateStatement(existing), nil
			}
			return "", fmt.Errorf("constraint `%s` already exists", c.Name)
		}
	}
	for _, existing := range d.constraints {
		if sameConstraintSchema(existing, c) {
			if c.IfNotExists {
				return schemaConstraintCreateStatement(existing), nil
			}
			return "", fmt.Errorf("equivalent constraint `%s` already exists", existing.Name)
		}
	}
	for _, existing := range d.graphType.Constraints {
		if sameGraphTypeConstraintSchema(existing, c) {
			if c.IfNotExists {
				return graphTypeConstraintCreateStatement(existing), nil
			}
			return "", fmt.Errorf("equivalent graph type constraint `%s` already exists", existing.Name)
		}
	}
	if c.Name == "" {
		baseName := generatedConstraintName(c)
		c.Name = baseName
		for suffix := 1; d.schemaObjectNameExists(c.Name); suffix++ {
			c.Name = fmt.Sprintf("%s_%d", baseName, suffix)
		}
	}
	if c.Name != "" && d.schemaObjectNameExists(c.Name) {
		if c.IfNotExists {
			return d.schemaObjectCreateStatementByName(c.Name), nil
		}
		return "", fmt.Errorf("constraint `%s` already exists", c.Name)
	}
	next := append(append([]uniqueConstraint(nil), d.constraints...), c)
	if err := validateGraphTypeConstraintBindings(d.graphType, next); err != nil {
		return "", err
	}
	if err := validateConstraints(d.ds.Graph(), []uniqueConstraint{c}); err != nil {
		constraintName := constraintCreationDisplayName(c)
		constraintName = strings.ReplaceAll(constraintName, "'", "''")
		return "", fmt.Errorf("constraint validation during schema creation: Unable to create '%s'. %w", constraintName, err)
	}
	if err := persistConstraintsTo(d.schemaStore, next); err != nil {
		return "", err
	}
	d.constraints = next
	return "", nil
}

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

func generatedSchemaIndexName(statement string) string {
	if generated, ok := neo4jGeneratedSchemaIndexName(statement); ok {
		return generated
	}
	digest := sha256.Sum256([]byte(strings.TrimSpace(statement)))
	return "index_" + hex.EncodeToString(digest[:8])
}

func (d *DB) schemaObjectCreateStatementByName(name string) string {
	for _, index := range d.lookupIndexes {
		if index.Name == name {
			return schemaPropertyIndexCreateStatement(index)
		}
	}
	for _, index := range d.indexes {
		if index.Name == name {
			return schemaPropertyIndexCreateStatement(index)
		}
	}
	for _, index := range d.fulltext {
		if index.Name == name {
			return schemaFulltextIndexCreateStatement(index)
		}
	}
	for _, index := range d.vector {
		if index.Name == name {
			return schemaVectorIndexCreateStatement(index)
		}
	}
	for _, constraint := range d.constraints {
		if constraint.Name == name {
			return schemaConstraintCreateStatement(constraint)
		}
	}
	return graphTypeConstraintCreateStatementByName(d.graphType.Constraints, name)
}

func graphTypeConstraintCreateStatementByName(constraints []graphTypeConstraint, name string) string {
	for _, constraint := range constraints {
		if constraint.Name == name {
			return graphTypeConstraintCreateStatement(constraint)
		}
	}
	return ""
}

func schemaPropertyIndexCreateStatement(index propertyIndex) string {
	if strings.EqualFold(index.Type, "LOOKUP") {
		entityType := strings.ToUpper(index.EntityType)
		if entityType == "RELATIONSHIP" {
			return "CREATE LOOKUP INDEX " + quoteCypherSchemaName(index.Name) + " IF NOT EXISTS FOR (e) ON EACH type(e)"
		}
		return "CREATE LOOKUP INDEX " + quoteCypherSchemaName(index.Name) + " IF NOT EXISTS FOR (e) ON EACH labels(e)"
	}
	statement, err := topologyPropertyIndexStatement(index)
	if err != nil {
		return ""
	}
	if strings.EqualFold(index.Type, "POINT") && reflect.DeepEqual(index.IndexConfig, defaultPointIndexConfig()) {
		if optionsAt := strings.Index(statement, " OPTIONS "); optionsAt >= 0 {
			statement = statement[:optionsAt]
		}
	}
	return statement
}

func schemaFulltextIndexCreateStatement(index graph.FulltextIndex) string {
	statement, err := topologyFulltextIndexStatement(index)
	if err != nil {
		return ""
	}
	return statement
}

func schemaVectorIndexCreateStatement(index graph.VectorIndex) string {
	statement, err := topologyVectorIndexStatement(index)
	if err != nil {
		return ""
	}
	return statement
}

func schemaConstraintCreateStatement(constraint uniqueConstraint) string {
	statement, err := topologyConstraintStatement(constraint)
	if err != nil {
		return ""
	}
	return statement
}

var schemaNotificationAliasRE = regexp.MustCompile(`\b(?:n|r)([:.])`)
var schemaNotificationQuotedIdentifierRE = regexp.MustCompile("`([A-Za-z_][A-Za-z0-9_]*)`")
var schemaNotificationQuotedOptionKeyRE = regexp.MustCompile("'([A-Za-z_][A-Za-z0-9_.-]*)'(\\s*:)")
var schemaNotificationIntegerOptionRE = regexp.MustCompile(`(:\s*)([0-9]+)(\s*[,}])`)

func schemaAlreadyExistsNotification(command, existing string) map[string]any {
	command = canonicalSchemaNotificationStatement(command)
	existing = canonicalSchemaNotificationStatement(existing)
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

func canonicalSchemaNotificationStatement(statement string) string {
	statement = schemaNotificationAliasRE.ReplaceAllString(statement, "e$1")
	statement = schemaNotificationQuotedIdentifierRE.ReplaceAllString(statement, "$1")
	statement = schemaNotificationQuotedOptionKeyRE.ReplaceAllString(statement, "`$1`$2")
	statement = strings.Replace(statement, "CREATE INDEX ", "CREATE RANGE INDEX ", 1)
	if optionsAt := strings.Index(strings.ToUpper(statement), " OPTIONS "); optionsAt >= 0 {
		optionClause := statement[optionsAt:]
		autoParameter := 0
		optionClause = schemaNotificationIntegerOptionRE.ReplaceAllStringFunc(optionClause, func(match string) string {
			autoParameter++
			parts := schemaNotificationIntegerOptionRE.FindStringSubmatch(match)
			return parts[1] + "$autoint_" + strconv.Itoa(autoParameter) + parts[3]
		})
		statement = statement[:optionsAt] + optionClause
	}
	if strings.HasPrefix(statement, "CREATE CONSTRAINT ") {
		statement = strings.ReplaceAll(statement, " IS RELATIONSHIP KEY", " IS KEY")
		statement = strings.ReplaceAll(statement, " IS NODE KEY", " IS KEY")
		upper := strings.ToUpper(statement)
		requirement := strings.Index(upper, " REQUIRE ")
		if requirement >= 0 {
			propertyStart := requirement + len(" REQUIRE ")
			propertyEnd := strings.Index(upper[propertyStart:], " IS ")
			if propertyEnd >= 0 {
				propertyEnd += propertyStart
				property := strings.TrimSpace(statement[propertyStart:propertyEnd])
				if strings.HasPrefix(property, "e.") && !strings.HasPrefix(property, "(") {
					statement = statement[:propertyStart] + "(" + property + ")" + statement[propertyEnd:]
				}
			}
		}
	}
	return statement
}

func neo4jGeneratedSchemaIndexName(statement string) (string, bool) {
	match := unnamedIndexNamePositionRE.FindStringSubmatchIndex(statement)
	if match == nil {
		return "", false
	}
	named := statement[:match[3]] + " gql_generated_index " + statement[match[3]:]
	if fulltext, matched, err := fulltextIndexStatement(named); matched && err == nil {
		entityType := fulltext.EntityType
		tokens := fulltext.Labels
		if strings.EqualFold(entityType, "RELATIONSHIP") {
			tokens = fulltext.RelationshipTypes
		}
		return neo4jSchemaIndexName(entityType, "FULLTEXT", tokens, fulltext.Properties)
	}
	if vector, matched, err := vectorIndexStatement(named); matched && err == nil {
		entityType := vector.EntityType
		tokens := vector.Labels
		if strings.EqualFold(entityType, "RELATIONSHIP") {
			tokens = vector.RelationshipTypes
		}
		return neo4jSchemaIndexName(entityType, "VECTOR", tokens, []string{vector.Property})
	}
	if index, matched, err := indexStatement(named); matched && err == nil {
		tokens := []string{index.Label}
		if strings.EqualFold(index.EntityType, "RELATIONSHIP") {
			tokens = []string{index.RelationshipType}
		}
		properties := index.Properties
		if len(properties) == 0 && index.Property != "" {
			properties = []string{index.Property}
		}
		return neo4jSchemaIndexName(index.EntityType, index.Type, tokens, properties)
	}
	return "", false
}

func sameConstraintSchema(left, right uniqueConstraint) bool {
	leftKind, rightKind := normalizedConstraintKind(left.Kind), normalizedConstraintKind(right.Kind)
	return normalizedConstraintEntity(left.EntityType) == normalizedConstraintEntity(right.EntityType) &&
		left.Label == right.Label && reflect.DeepEqual(constraintProperties(left), constraintProperties(right)) &&
		leftKind == rightKind && left.ValueType == right.ValueType && left.Required == right.Required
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

func sameGraphTypeConstraintSchema(graphConstraint graphTypeConstraint, constraint uniqueConstraint) bool {
	if graphConstraint.Element != constraint.Label ||
		graphConstraint.EntityType != normalizedConstraintEntity(constraint.EntityType) ||
		!reflect.DeepEqual(graphConstraint.Properties, constraintProperties(constraint)) {
		return false
	}
	kind := normalizedConstraintKind(constraint.Kind)
	switch {
	case graphConstraint.Key:
		return kind == "NODE_KEY" || kind == "RELATIONSHIP_KEY"
	case graphConstraint.Unique:
		return kind == "NODE_UNIQUENESS" || kind == "RELATIONSHIP_UNIQUENESS"
	case graphConstraint.Required:
		return kind == "NODE_PROPERTY_EXISTENCE" || kind == "RELATIONSHIP_PROPERTY_EXISTENCE"
	case graphConstraint.Type != "":
		return (kind == "NODE_PROPERTY_TYPE" || kind == "RELATIONSHIP_PROPERTY_TYPE") &&
			graphConstraint.Type == constraint.ValueType && graphConstraint.Required == constraint.Required
	default:
		return false
	}
}

func (d *DB) dropConstraint(name string, ifExists bool) (bool, error) {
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
			return false, nil
		}
		return false, fmt.Errorf("constraint `%s` does not exist", name)
	}
	if err := persistConstraintsTo(d.schemaStore, next); err != nil {
		return false, err
	}
	d.constraints = next
	return true, nil
}

func (d *DB) showConstraints() *cypher.Result {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	columns := []string{"id", "name", "type", "entityType", "labelsOrTypes", "properties", "ownedIndex", "propertyType", "options", "createStatement"}
	graphTyped := len(d.graphType.Nodes)+len(d.graphType.Relationships)+len(d.graphType.Constraints) > 0
	if graphTyped {
		columns = slices.Insert(columns, 6, "enforcedLabel", "classification")
	}
	var rows [][]any
	for i, c := range d.constraints {
		kind := c.Kind
		if normalizedConstraintKind(kind) == "NODE_UNIQUENESS" {
			kind = "UNIQUENESS"
		}
		row := []any{int64(i), c.Name, kind, normalizedConstraintEntity(c.EntityType), []any{c.Label}, anyStrings(constraintProperties(c)), nil, nil, nil, nil}
		if c.ValueType != "" {
			row[7] = c.ValueType
		}
		if options := constraintShowOptions(c); options != nil {
			row[6], row[8] = c.Name, options
		}
		row[9] = showConstraintCreateStatement(c)
		if graphTyped {
			row = slices.Insert(row, 6, any(nil), any(nil))
		}
		rows = append(rows, row)
	}
	for i, c := range graphTypeConstraintRows(d.graphType) {
		var properties, options any
		if c.properties != nil {
			properties = anyStrings(c.properties)
		}
		if c.options != nil {
			options = cloneGraphTypeOptions(c.options)
		}
		rows = append(rows, []any{
			int64(len(d.constraints) + i), c.name, c.kind, c.entityType, []any{c.element}, properties,
			nullIfEmpty(c.enforcedLabel), c.classification, nil, nullIfEmpty(c.propertyType), options, nullIfEmpty(c.createStatement),
		})
	}
	return schemaTable(columns, rows)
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

func (d *DB) createIndex(idx propertyIndex) (string, error) {
	if strings.EqualFold(idx.Type, "LOOKUP") {
		return d.createLookupIndex(idx)
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if idx.EntityType == "" {
		idx.EntityType = "NODE"
	}
	if strings.EqualFold(idx.Type, "POINT") {
		idx.IndexConfig = effectivePointIndexConfig(idx.IndexConfig)
	}
	for _, existing := range d.indexes {
		if samePropertyIndexSchema(existing, idx) {
			if idx.IfNotExists {
				return schemaPropertyIndexCreateStatement(existing), nil
			}
			return "", fmt.Errorf("index `%s` already exists", existing.Name)
		}
	}
	if d.schemaObjectNameExists(idx.Name) {
		if idx.IfNotExists {
			return d.schemaObjectCreateStatementByName(idx.Name), nil
		}
		return "", fmt.Errorf("index `%s` already exists", idx.Name)
	}
	next := append(append([]propertyIndex(nil), d.indexes...), idx)
	if err := persistIndexesTo(d.schemaStore, next); err != nil {
		return "", err
	}
	d.indexes = next
	d.catalog.SetPropertyIndexes(propertyIndexesForCatalog(next))
	return "", nil
}

func (d *DB) createLookupIndex(idx propertyIndex) (string, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	entityType := strings.ToUpper(strings.TrimSpace(idx.EntityType))
	if entityType == "" {
		entityType = "NODE"
	}
	if entityType != "NODE" && entityType != "RELATIONSHIP" {
		return "", fmt.Errorf("invalid token lookup index entity type %q", idx.EntityType)
	}
	for _, existing := range d.lookupIndexes {
		if strings.EqualFold(existing.EntityType, entityType) {
			if idx.IfNotExists {
				return schemaPropertyIndexCreateStatement(existing), nil
			}
			return "", fmt.Errorf("%s token lookup index `%s` already exists", strings.ToLower(entityType), existing.Name)
		}
	}
	if idx.Name == "" {
		id, err := randomServerID()
		if err != nil {
			return "", fmt.Errorf("generate token lookup index name: %w", err)
		}
		idx.Name = "gql_lookup_" + strings.ToLower(entityType) + "_" + strings.ReplaceAll(id, "-", "")[:8]
	}
	if d.schemaObjectNameExists(idx.Name) {
		if idx.IfNotExists {
			return d.schemaObjectCreateStatementByName(idx.Name), nil
		}
		return "", fmt.Errorf("index `%s` already exists", idx.Name)
	}
	idx.Type = "LOOKUP"
	idx.EntityType = entityType
	next := append(append([]propertyIndex(nil), d.lookupIndexes...), idx)
	if err := persistSchemaListTo(d.schemaStore, lookupIndexesCatalogName, next); err != nil {
		return "", err
	}
	d.lookupIndexes = next
	return "", nil
}

func samePropertyIndexSchema(left, right propertyIndex) bool {
	leftEntity, rightEntity := left.EntityType, right.EntityType
	if leftEntity == "" {
		leftEntity = "NODE"
	}
	if rightEntity == "" {
		rightEntity = "NODE"
	}
	leftType, rightType := left.Type, right.Type
	if leftType == "" {
		leftType = "RANGE"
	}
	if rightType == "" {
		rightType = "RANGE"
	}
	return leftEntity == rightEntity && leftType == rightType && left.Label == right.Label &&
		left.RelationshipType == right.RelationshipType && left.Property == right.Property &&
		reflect.DeepEqual(left.Properties, right.Properties) && reflect.DeepEqual(left.IndexConfig, right.IndexConfig)
}

// schemaObjectNameExists must be called with constraintsMu held. Neo4j index
// names are unique across range, point, text, full-text, vector indexes, and
// constraints, rather than independently within each catalog.
func (d *DB) schemaObjectNameExists(name string) bool {
	if d.schemaIndexNameExists(name) {
		return true
	}
	for _, constraint := range d.constraints {
		if constraint.Name == name {
			return true
		}
	}
	for _, constraint := range d.graphType.Constraints {
		if constraint.Name == name {
			return true
		}
	}
	return false
}

// schemaIndexNameExists must be called with constraintsMu held. Index names
// share the same namespace as standalone and graph-type constraints.
func (d *DB) schemaIndexNameExists(name string) bool {
	for _, index := range d.lookupIndexes {
		if index.Name == name {
			return true
		}
	}
	for _, index := range d.indexes {
		if index.Name == name {
			return true
		}
	}
	for _, index := range d.fulltext {
		if index.Name == name {
			return true
		}
	}
	for _, index := range d.vector {
		if index.Name == name {
			return true
		}
	}
	return false
}

func (d *DB) dropIndex(name string, ifExists bool) (bool, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	lookupNext := make([]propertyIndex, 0, len(d.lookupIndexes))
	lookupFound := false
	for _, idx := range d.lookupIndexes {
		if idx.Name == name {
			lookupFound = true
			continue
		}
		lookupNext = append(lookupNext, idx)
	}
	if lookupFound {
		if err := persistSchemaListTo(d.schemaStore, lookupIndexesCatalogName, lookupNext); err != nil {
			return false, err
		}
		d.lookupIndexes = lookupNext
		return true, nil
	}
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
			return false, nil
		}
		return false, fmt.Errorf("index `%s` does not exist", name)
	}
	if err := persistIndexesTo(d.schemaStore, next); err != nil {
		return false, err
	}
	d.indexes = next
	d.catalog.SetPropertyIndexes(propertyIndexesForCatalog(next))
	return true, nil
}

func propertyIndexesForCatalog(indexes []propertyIndex) []graph.PropertyIndex {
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

// dropAnyIndex implements Neo4j's generic DROP INDEX spelling.  The
// type-specific forms remain available, but Neo4j accepts the generic form
// for range, text, full-text, and vector indexes alike.
func (d *DB) dropAnyIndex(name string, ifExists bool) (bool, error) {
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
	columns := []string{"id", "name", "state", "populationPercent", "type", "entityType", "labelsOrTypes", "properties", "indexProvider", "owningConstraint", "lastRead", "readCount", "trackedSince", "options", "failureMessage", "createStatement"}
	var rows [][]any
	add := func(name, kind, entityType string, entities, properties []string, provider string, config map[string]any) []any {
		if entityType == "" {
			entityType = "NODE"
		}
		if config == nil {
			config = map[string]any{}
		}
		var labelsOrTypes, propertyNames any
		if kind != "LOOKUP" {
			labelsOrTypes, propertyNames = anyStrings(entities), anyStrings(properties)
		}
		options := map[string]any{"indexConfig": config, "indexProvider": provider}
		row := []any{
			int64(len(rows)), name, "ONLINE", float64(100), kind, entityType, labelsOrTypes, propertyNames, provider,
			nil, nil, nil, nil, options, "", showIndexCreateStatement(name, kind, entityType, entities, properties, config),
		}
		rows = append(rows, row)
		return row
	}
	for _, idx := range d.indexes {
		kind := idx.Type
		if kind == "" {
			kind = "RANGE"
		}
		entity := idx.Label
		if idx.EntityType == "RELATIONSHIP" {
			entity = idx.RelationshipType
		}
		properties := idx.Properties
		if len(properties) == 0 {
			properties = []string{idx.Property}
		}
		provider := map[string]string{"RANGE": "range-1.0", "TEXT": "text-2.0", "POINT": "point-1.0"}[kind]
		add(idx.Name, kind, idx.EntityType, []string{entity}, properties, provider, cloneIndexConfig(idx.IndexConfig))
	}
	for _, idx := range d.fulltext {
		analyzer := idx.Analyzer
		if analyzer == "" {
			analyzer = defaultFulltextAnalyzer
		}
		entities := idx.Labels
		if idx.EntityType == "RELATIONSHIP" {
			entities = idx.RelationshipTypes
		}
		add(idx.Name, "FULLTEXT", idx.EntityType, entities, idx.Properties, "fulltext-1.0", map[string]any{
			"fulltext.analyzer": analyzer, "fulltext.eventually_consistent": idx.EventuallyConsistent,
		})
	}
	for _, idx := range d.vector {
		entities := idx.Labels
		if len(entities) == 0 && idx.Label != "" {
			entities = []string{idx.Label}
		}
		if idx.EntityType == "RELATIONSHIP" {
			entities = idx.RelationshipTypes
		}
		properties := append([]string{idx.Property}, idx.FilterProperties...)
		add(idx.Name, "VECTOR", idx.EntityType, entities, properties, "vector-2.0", showVectorIndexConfig(idx))
	}
	for _, idx := range d.lookupIndexes {
		add(idx.Name, "LOOKUP", idx.EntityType, nil, nil, "token-lookup-1.0", nil)
	}
	// Neo4j also shows the range indexes that uniqueness and key constraints
	// own. They are derived from the constraints and cannot be dropped alone.
	for _, constraint := range d.constraints {
		options := constraintShowOptions(constraint)
		if options == nil {
			continue
		}
		config, _ := options["indexConfig"].(map[string]any)
		row := add(constraint.Name, "RANGE", constraint.EntityType, []string{constraint.Label}, constraintProperties(constraint), options["indexProvider"].(string), config)
		row[9], row[15] = constraint.Name, showConstraintCreateStatement(constraint)
	}
	return schemaTable(columns, rows)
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
