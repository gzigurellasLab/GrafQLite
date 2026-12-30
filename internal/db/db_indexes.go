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

func (d *DB) schemaObjectCreateStatementByName(name string) string {
	for _, entry := range d.indexEntries() {
		if entry.name == name && entry.owner == nil {
			return entry.statement()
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
