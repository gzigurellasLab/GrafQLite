package db

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type graphTypeConstraintRow struct {
	name, kind, entityType, element string
	properties                      []string
	options                         map[string]any
	propertyType, enforcedLabel     string
	classification, createStatement string
}

// graphTypeConstraintRows translates element-type declarations and explicit
// graph-type constraints into the constraint catalog surface exposed by SHOW.
// The same declarations are already enforced by validateGraphType; keeping
// this derived view separate avoids persisting duplicate schema state.
func graphTypeConstraintRows(catalog graphTypeCatalog) []graphTypeConstraintRow {
	var rows []graphTypeConstraintRow
	seen := map[string]bool{}
	add := func(row graphTypeConstraintRow) {
		key := strings.Join([]string{
			row.kind, row.entityType, row.element, strings.Join(row.properties, ","),
			row.propertyType, row.enforcedLabel, row.classification, graphTypeOptionsText(row.options),
		}, "\x00")
		if seen[key] {
			return
		}
		seen[key] = true
		if row.name == "" {
			row.name = generatedGraphTypeConstraintName(row, key)
			if row.createStatement != "" {
				row.createStatement = strings.Replace(row.createStatement, "CREATE CONSTRAINT", "CREATE CONSTRAINT "+quoteGraphTypeIdentifier(row.name), 1)
			}
		}
		rows = append(rows, row)
	}
	for _, element := range catalog.Nodes {
		for _, property := range element.Properties {
			if property.Type != "" && !strings.EqualFold(property.Type, "ANY") {
				add(graphTypeConstraintRow{kind: "NODE_PROPERTY_TYPE", entityType: "NODE", element: element.Name, properties: []string{property.Name}, propertyType: property.Type, classification: "dependent"})
			}
			if property.Required {
				add(graphTypeConstraintRow{kind: "NODE_PROPERTY_EXISTENCE", entityType: "NODE", element: element.Name, properties: []string{property.Name}, classification: "dependent"})
			}
		}
		for _, label := range element.ImpliedLabels {
			add(graphTypeConstraintRow{kind: "NODE_LABEL_EXISTENCE", entityType: "NODE", element: element.Name, enforcedLabel: label, classification: "dependent"})
		}
	}
	for _, element := range catalog.Relationships {
		for _, property := range element.Properties {
			if property.Type != "" && !strings.EqualFold(property.Type, "ANY") {
				add(graphTypeConstraintRow{kind: "RELATIONSHIP_PROPERTY_TYPE", entityType: "RELATIONSHIP", element: element.Name, properties: []string{property.Name}, propertyType: property.Type, classification: "dependent"})
			}
			if property.Required {
				add(graphTypeConstraintRow{kind: "RELATIONSHIP_PROPERTY_EXISTENCE", entityType: "RELATIONSHIP", element: element.Name, properties: []string{property.Name}, classification: "dependent"})
			}
		}
		for _, label := range element.SourceLabels {
			add(graphTypeConstraintRow{kind: "RELATIONSHIP_SOURCE_LABEL", entityType: "RELATIONSHIP", element: element.Name, enforcedLabel: label, classification: "dependent"})
		}
		for _, label := range element.TargetLabels {
			add(graphTypeConstraintRow{kind: "RELATIONSHIP_TARGET_LABEL", entityType: "RELATIONSHIP", element: element.Name, enforcedLabel: label, classification: "dependent"})
		}
	}
	for _, constraint := range catalog.Constraints {
		kind, classification := "", "independent"
		switch {
		case constraint.Key:
			kind, classification = "NODE_KEY", "undesignated"
			if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
				kind = "RELATIONSHIP_KEY"
			}
		case constraint.Unique:
			kind, classification = "NODE_PROPERTY_UNIQUENESS", "undesignated"
			if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
				kind = "RELATIONSHIP_PROPERTY_UNIQUENESS"
			}
		case constraint.Type != "":
			kind = "NODE_PROPERTY_TYPE"
			if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
				kind = "RELATIONSHIP_PROPERTY_TYPE"
			}
		case constraint.Required:
			kind = "NODE_PROPERTY_EXISTENCE"
			if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
				kind = "RELATIONSHIP_PROPERTY_EXISTENCE"
			}
		}
		if kind == "" {
			continue
		}
		row := graphTypeConstraintRow{
			name: constraint.Name, kind: kind, entityType: strings.ToUpper(constraint.EntityType),
			element: constraint.Element, properties: append([]string(nil), constraint.Properties...),
			options: cloneGraphTypeOptions(constraint.Options), propertyType: constraint.Type, classification: classification,
		}
		if len(row.properties) == 0 && !constraint.Key && !constraint.Unique {
			continue
		}
		row.createStatement = graphTypeConstraintCreateStatement(constraint)
		add(row)
	}
	sort.Slice(rows, func(i, j int) bool {
		left, right := rows[i], rows[j]
		if left.element != right.element {
			return left.element < right.element
		}
		if left.kind != right.kind {
			return left.kind < right.kind
		}
		if strings.Join(left.properties, ",") != strings.Join(right.properties, ",") {
			return strings.Join(left.properties, ",") < strings.Join(right.properties, ",")
		}
		return left.enforcedLabel < right.enforcedLabel
	})
	return rows
}

func generatedGraphTypeConstraintName(row graphTypeConstraintRow, identity string) string {
	if generated, ok := neo4jGraphTypeConstraintName(row); ok {
		return generated
	}
	digest := sha256.Sum256([]byte(identity))
	return "constraint_" + hex.EncodeToString(digest[:6])
}

func cloneGraphTypeOptions(options map[string]any) map[string]any {
	if len(options) == 0 {
		return nil
	}
	cloned := make(map[string]any, len(options))
	for key, value := range options {
		cloned[key] = value
	}
	return cloned
}

func graphTypeOptionsText(options map[string]any) string {
	if len(options) == 0 {
		return ""
	}
	keys := make([]string, 0, len(options))
	for key := range options {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	items := make([]string, 0, len(keys))
	for _, key := range keys {
		value, ok := options[key].(string)
		if !ok {
			continue
		}
		items = append(items, key+": "+strconv.Quote(value))
	}
	if len(items) == 0 {
		return ""
	}
	return "OPTIONS {" + strings.Join(items, ", ") + "}"
}

func graphTypeConstraintCreateStatement(constraint graphTypeConstraint) string {
	if len(constraint.Properties) == 0 {
		return ""
	}
	alias, pattern := "n", "(n:"+quoteGraphTypeIdentifier(constraint.Element)+")"
	if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
		alias, pattern = "r", "()-[r:"+quoteGraphTypeIdentifier(constraint.Element)+"]-()"
	}
	refs := make([]string, len(constraint.Properties))
	for index, property := range constraint.Properties {
		refs[index] = alias + "." + quoteGraphTypeIdentifier(property)
	}
	requirement := strings.Join(refs, ", ")
	if len(refs) > 1 {
		requirement = "(" + requirement + ")"
	}
	switch {
	case constraint.Key:
		if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
			requirement += " IS RELATIONSHIP KEY"
		} else {
			requirement += " IS NODE KEY"
		}
	case constraint.Unique:
		requirement += " IS UNIQUE"
	case constraint.Type != "":
		requirement += " IS :: " + constraint.Type
		if constraint.Required {
			requirement += " NOT NULL"
		}
	case constraint.Required:
		requirement += " IS NOT NULL"
	default:
		return ""
	}
	name := ""
	if constraint.Name != "" {
		name = " " + quoteGraphTypeIdentifier(constraint.Name)
	}
	statement := "CREATE CONSTRAINT" + name + " FOR " + pattern + " REQUIRE " + requirement
	if options := graphTypeOptionsText(constraint.Options); options != "" {
		statement += " " + options
	}
	return statement
}

func quoteGraphTypeIdentifier(identifier string) string {
	return "`" + strings.ReplaceAll(identifier, "`", "``") + "`"
}

const graphTypeCatalogName = "graph_type.json"

// graphTypeCatalog is the graph type of a database.
type graphTypeCatalog struct {
	Nodes         []graphTypeElement    `json:"nodes,omitempty"`
	Relationships []graphTypeElement    `json:"relationships,omitempty"`
	Constraints   []graphTypeConstraint `json:"constraints,omitempty"`
}

type graphTypeElement struct {
	Name          string              `json:"name"`
	ImpliedLabels []string            `json:"impliedLabels,omitempty"`
	SourceLabels  []string            `json:"sourceLabels,omitempty"`
	TargetLabels  []string            `json:"targetLabels,omitempty"`
	Properties    []graphTypeProperty `json:"properties,omitempty"`
}

type graphTypeProperty struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
	// Files of earlier versions have keys and unique values here. Now they are
	// constraints, see withoutInlineConstraints.
	Unique bool `json:"unique,omitempty"`
	Key    bool `json:"key,omitempty"`
}

type graphTypeConstraint struct {
	Name       string         `json:"name,omitempty"`
	EntityType string         `json:"entityType"`
	Element    string         `json:"element"`
	Properties []string       `json:"properties"`
	Key        bool           `json:"key,omitempty"`
	Unique     bool           `json:"unique,omitempty"`
	Required   bool           `json:"required,omitempty"`
	Type       string         `json:"type,omitempty"`
	Options    map[string]any `json:"options,omitempty"`
}

var (
	graphTypeIdentifier       = `(?:\x60(?:[^\x60]|\x60\x60)+\x60|[\p{L}_][\p{L}\p{N}\p{M}\p{Pc}]*)`
	graphTypeBareIdentifierRE = regexp.MustCompile(fmt.Sprintf(`(?is)^%s$`, graphTypeIdentifier))
	graphTypeVectorTypeRE     = regexp.MustCompile(`^VECTOR<(INTEGER8|INTEGER16|INTEGER32|INTEGER64|INTEGER|FLOAT32|FLOAT64|FLOAT)(?: NOT NULL)?>\(([1-9][0-9]*)\)$`)
	graphTypeVectorFunctionRE = regexp.MustCompile(`^VECTOR\(\s*([1-9][0-9]*)\s*,\s*(INTEGER8|INT8|INTEGER16|INT16|INTEGER32|INT32|INTEGER64|INT64|INTEGER|FLOAT32|FLOAT64|FLOAT)\s*\)$`)
	graphTypeNotNullBangRE    = regexp.MustCompile(`!(\s*>|$)`)
	graphTypeTypeSynonyms     = []struct {
		pattern *regexp.Regexp
		name    string
	}{
		{regexp.MustCompile(`\bBOOL\b`), "BOOLEAN"},
		{regexp.MustCompile(`\bSIGNED INTEGER\b|\bINT\b`), "INTEGER"},
		{regexp.MustCompile(`\bVARCHAR\b`), "STRING"},
		{regexp.MustCompile(`\bANY VALUE\b`), "ANY"},
		{regexp.MustCompile(`\bTIMESTAMP WITHOUT TIME ZONE\b|\bTIMESTAMP WITHOUT TIMEZONE\b`), "LOCAL DATETIME"},
		{regexp.MustCompile(`\bTIME WITHOUT TIME ZONE\b|\bTIME WITHOUT TIMEZONE\b`), "LOCAL TIME"},
		{regexp.MustCompile(`\bTIMESTAMP WITH TIME ZONE\b|\bTIMESTAMP WITH TIMEZONE\b`), "ZONED DATETIME"},
		{regexp.MustCompile(`\bTIME WITH TIME ZONE\b|\bTIME WITH TIMEZONE\b`), "ZONED TIME"},
	}
)

func loadGraphTypeFrom(store schemaStore) (graphTypeCatalog, error) {
	b, err := store.Load(graphTypeCatalogName)
	if err != nil {
		if isNotExist(err) {
			return graphTypeCatalog{}, nil
		}
		return graphTypeCatalog{}, fmt.Errorf("load graph type: %w", err)
	}
	var catalog graphTypeCatalog
	if err := json.Unmarshal(b, &catalog); err != nil {
		return graphTypeCatalog{}, fmt.Errorf("load graph type: %w", err)
	}
	return normalizeGraphType(catalog.withoutInlineConstraints()), nil
}

func (c graphTypeCatalog) withoutInlineConstraints() graphTypeCatalog {
	move := func(entity string, elements []graphTypeElement) {
		for _, element := range elements {
			for i, property := range element.Properties {
				if !property.Key && !property.Unique {
					continue
				}
				c.Constraints = append(c.Constraints, graphTypeConstraint{
					EntityType: entity, Element: element.Name, Properties: []string{property.Name}, Key: property.Key, Unique: property.Unique,
				})
				if property.Key {
					element.Properties[i].Required = false // it was set for the key
				}
				element.Properties[i].Key, element.Properties[i].Unique = false, false
			}
		}
	}
	move("NODE", c.Nodes)
	move("RELATIONSHIP", c.Relationships)
	return c
}

func persistGraphTypeTo(store schemaStore, catalog graphTypeCatalog) error {
	b, err := json.MarshalIndent(normalizeGraphType(catalog), "", "  ")
	if err != nil {
		return err
	}
	return store.Save(graphTypeCatalogName, b)
}

func normalizeGraphType(c graphTypeCatalog) graphTypeCatalog {
	for i := range c.Nodes {
		c.Nodes[i].Name = strings.TrimSpace(c.Nodes[i].Name)
		c.Nodes[i].ImpliedLabels = normalizeNames(c.Nodes[i].ImpliedLabels)
		for j := range c.Nodes[i].Properties {
			c.Nodes[i].Properties[j].Name = strings.TrimSpace(c.Nodes[i].Properties[j].Name)
			c.Nodes[i].Properties[j].Type = normalizeGraphTypeName(c.Nodes[i].Properties[j].Type)
		}
	}
	for i := range c.Relationships {
		c.Relationships[i].Name = strings.TrimSpace(c.Relationships[i].Name)
		c.Relationships[i].SourceLabels = normalizeNames(c.Relationships[i].SourceLabels)
		c.Relationships[i].TargetLabels = normalizeNames(c.Relationships[i].TargetLabels)
		for j := range c.Relationships[i].Properties {
			c.Relationships[i].Properties[j].Name = strings.TrimSpace(c.Relationships[i].Properties[j].Name)
			c.Relationships[i].Properties[j].Type = normalizeGraphTypeName(c.Relationships[i].Properties[j].Type)
		}
	}
	for i := range c.Constraints {
		c.Constraints[i].Name = strings.TrimSpace(c.Constraints[i].Name)
		c.Constraints[i].EntityType = strings.ToUpper(strings.TrimSpace(c.Constraints[i].EntityType))
		c.Constraints[i].Element = strings.TrimSpace(c.Constraints[i].Element)
		c.Constraints[i].Properties = normalizeNames(c.Constraints[i].Properties)
		c.Constraints[i].Options = cloneGraphTypeOptions(c.Constraints[i].Options)
	}
	return c
}

func normalizeNames(names []string) []string {
	for i := range names {
		names[i] = normalizeGraphTypeIdentifier(names[i])
	}
	return names
}

func normalizeGraphTypeIdentifier(identifier string) string {
	identifier = strings.TrimSpace(identifier)
	if len(identifier) >= 2 && identifier[0] == '`' && identifier[len(identifier)-1] == '`' {
		identifier = strings.ReplaceAll(identifier[1:len(identifier)-1], "``", "`")
	}
	return identifier
}

func normalizeGraphTypeName(s string) string {
	typ := strings.ToUpper(strings.Join(strings.Fields(s), " "))
	if match := graphTypeVectorTypeRE.FindStringSubmatch(typ); match != nil {
		// Vector coordinates are intrinsically non-null. Neo4j's canonical
		// graph-type rendering makes that implicit element nullability explicit;
		// normalize both spellings to one internal form so SHOW output can be
		// replayed as DDL without changing the declared property semantics.
		typ = "VECTOR<" + match[1] + ">(" + match[2] + ")"
	}
	if match := graphTypeVectorFunctionRE.FindStringSubmatch(typ); match != nil {
		typ = "VECTOR<" + match[2] + ">(" + match[1] + ")"
	}
	switch typ {
	case "PROPERTY VALUE", "ANY PROPERTY VALUE":
		typ = "ANY"
	}
	// Cypher's ANY<T | U> form is a naming alias for a closed dynamic union.
	// Its angle brackets are nested syntax, not part of the union separator.
	if strings.HasPrefix(typ, "ANY<") && strings.HasSuffix(typ, ">") {
		typ = strings.TrimSpace(typ[len("ANY<") : len(typ)-1])
	}
	for alias, canonical := range map[string]string{
		"VECTOR<INT8>": "VECTOR<INTEGER8>", "VECTOR<INT16>": "VECTOR<INTEGER16>",
		"VECTOR<INT32>": "VECTOR<INTEGER32>", "VECTOR<INT64>": "VECTOR<INTEGER64>",
		"VECTOR<INTEGER>": "VECTOR<INTEGER64>", "VECTOR<FLOAT>": "VECTOR<FLOAT64>",
	} {
		typ = strings.ReplaceAll(typ, alias, canonical)
	}
	typ = graphTypeNotNullBangRE.ReplaceAllString(typ, " NOT NULL$1")
	for _, synonym := range graphTypeTypeSynonyms {
		typ = synonym.pattern.ReplaceAllString(typ, synonym.name)
	}
	if strings.HasPrefix(typ, "ARRAY<") && strings.HasSuffix(typ, ">") {
		typ = "LIST<" + strings.TrimSpace(typ[len("ARRAY<"):len(typ)-1]) + ">"
	} else if strings.HasSuffix(typ, " ARRAY") || strings.HasSuffix(typ, " LIST") {
		width := len(" ARRAY")
		if strings.HasSuffix(typ, " LIST") {
			width = len(" LIST")
		}
		typ = "LIST<" + strings.TrimSpace(typ[:len(typ)-width]) + ">"
	}
	return normalizeGraphTypeUnion(strings.Join(strings.Fields(typ), " "))
}

// normalizeGraphTypeUnion orders closed dynamic unions using Neo4j's Cypher
// type order. The order is observable in SHOW CURRENT GRAPH TYPE AS GRAPH's
// virtual property specifications, including unions nested inside LIST types.
func normalizeGraphTypeUnion(typ string) string {
	typ = strings.TrimSpace(typ)
	parts := splitGraphTypeUnion(typ)
	if len(parts) > 1 {
		for index := range parts {
			parts[index] = normalizeGraphTypeUnion(parts[index])
		}
		sort.Slice(parts, func(i, j int) bool { return graphTypeTypeLess(parts[i], parts[j]) })
		return strings.Join(parts, " | ")
	}
	if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
		inner := typ[len("LIST<") : len(typ)-1]
		return "LIST<" + normalizeGraphTypeUnion(inner) + ">"
	}
	return typ
}

func graphTypeTypeLess(left, right string) bool {
	left = strings.TrimSpace(left)
	right = strings.TrimSpace(right)
	leftNotNull := strings.HasSuffix(left, " NOT NULL")
	rightNotNull := strings.HasSuffix(right, " NOT NULL")
	left = strings.TrimSpace(strings.TrimSuffix(left, " NOT NULL"))
	right = strings.TrimSpace(strings.TrimSuffix(right, " NOT NULL"))
	if left == right {
		return leftNotNull && !rightNotNull
	}

	rank := func(typ string) int {
		switch typ {
		case "NOTHING":
			return 0
		case "NULL":
			return 1
		case "BOOLEAN":
			return 2
		case "STRING":
			return 3
		case "UUID":
			return 4
		case "INTEGER8":
			return 5
		case "INTEGER16":
			return 6
		case "INTEGER32":
			return 7
		case "INTEGER", "INTEGER64":
			return 8
		case "FLOAT32":
			return 9
		case "FLOAT", "FLOAT64":
			return 10
		case "DATE":
			return 11
		case "LOCAL TIME":
			return 12
		case "ZONED TIME":
			return 13
		case "LOCAL DATETIME":
			return 14
		case "ZONED DATETIME":
			return 15
		case "DURATION":
			return 16
		case "POINT":
			return 17
		case "NODE":
			return 18
		case "RELATIONSHIP":
			return 19
		case "PATH":
			return 23
		case "ANY":
			return 25
		}
		if strings.HasPrefix(typ, "VECTOR") {
			return 20
		}
		if typ == "MAP" {
			return 21
		}
		if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
			return 22
		}
		if len(splitGraphTypeUnion(typ)) > 1 {
			return 24
		}
		return 26
	}
	leftRank, rightRank := rank(left), rank(right)
	if leftRank != rightRank {
		return leftRank < rightRank
	}
	if strings.HasPrefix(left, "LIST<") && strings.HasPrefix(right, "LIST<") {
		leftInner := left[len("LIST<") : len(left)-1]
		rightInner := right[len("LIST<") : len(right)-1]
		if leftInner != rightInner {
			return graphTypeTypeLess(leftInner, rightInner)
		}
	}
	if strings.HasPrefix(left, "VECTOR") && strings.HasPrefix(right, "VECTOR") {
		return left < right
	}
	return left < right
}

func graphTypeConstraintsRemoved(current, target graphTypeCatalog) bool {
	requested := graphTypeConstraintRows(target)
	for _, existing := range graphTypeConstraintRows(current) {
		found := false
		for _, candidate := range requested {
			if existing.name == candidate.name &&
				strings.EqualFold(existing.kind, candidate.kind) &&
				strings.EqualFold(existing.entityType, candidate.entityType) &&
				existing.element == candidate.element &&
				sameGraphTypeNames(existing.properties, candidate.properties) &&
				strings.EqualFold(existing.propertyType, candidate.propertyType) &&
				existing.enforcedLabel == candidate.enforcedLabel &&
				reflect.DeepEqual(existing.options, candidate.options) {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

func stringSet(values []string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

// graphTypeTypeIsNonNull returns true only when a scalar type or every member
// of a closed union explicitly excludes null. Nullability belongs to each
// union member in Cypher type syntax; treating a final `NOT NULL` as applying
// to the whole union would incorrectly accept mixed-nullability unions.
func graphTypeTypeIsNonNull(typ string) bool {
	typ = normalizeGraphTypeName(typ)
	if alternatives := splitGraphTypeUnion(typ); len(alternatives) > 1 {
		for _, alternative := range alternatives {
			if !strings.HasSuffix(strings.TrimSpace(alternative), " NOT NULL") {
				return false
			}
		}
		return true
	}
	return strings.HasSuffix(strings.TrimSpace(typ), " NOT NULL")
}

func graphTypeShowPlan(asGraph bool) map[string]any {
	columnDetails, graphDetails, outputIdentifiers := "specification", "graphTypeAsString, defaultColumns", []any{"specification"}
	if asGraph {
		columnDetails, graphDetails = "nodes, relationships", "graphTypeAsGraph, defaultColumns"
		outputIdentifiers = []any{"nodes", "relationships"}
	}
	return map[string]any{
		"operatorType":  "ProduceResults",
		"args":          map[string]any{"Details": columnDetails},
		"identifiers":   outputIdentifiers,
		"estimatedRows": float64(1),
		"children": []any{map[string]any{
			"operatorType":  "ShowCurrentGraphType",
			"args":          map[string]any{"Details": graphDetails},
			"identifiers":   append([]any(nil), outputIdentifiers...),
			"estimatedRows": float64(1),
			"children":      []any{},
		}},
	}
}

func graphTypeShowProfile(plan map[string]any, rows, elapsedMicros int64) map[string]any {
	root := make(map[string]any, len(plan)+4)
	for key, value := range plan {
		root[key] = value
	}
	children, _ := plan["children"].([]any)
	if len(children) == 1 {
		if operator, ok := children[0].(map[string]any); ok {
			child := make(map[string]any, len(operator)+3)
			for key, value := range operator {
				child[key] = value
			}
			child["rows"] = rows
			// The SHOW operator reads one graph-type catalog snapshot. The
			// ProduceResults parent itself performs no catalog access.
			child["dbHits"] = int64(1)
			root["children"] = []any{child}
		}
	}
	root["rows"] = rows
	root["dbHits"] = int64(0)
	root["time"] = elapsedMicros
	return root
}

var showCurrentGraphTypeRE = regexp.MustCompile(`(?is)^\s*SHOW\s+CURRENT\s+GRAPH\s+TYPE(\s+AS\s+GRAPH)?(?:\s+((?:YIELD|WHERE)\b.*))?$`)

// showCurrentGraphType runs SHOW CURRENT GRAPH TYPE, with the text from YIELD
// or WHERE on in tail.
func (d *DB) showCurrentGraphType(asGraph bool, tail, planMode string, params cypher.Params) (*cypher.Result, error) {
	started := time.Now()
	columns, row := []string{"specification"}, []any(nil)
	d.constraintsMu.RLock()
	if asGraph {
		nodes, relationships := graphTypeVirtualValues(d.graphType, d.constraints)
		columns, row = []string{"nodes", "relationships"}, []any{nodes, relationships}
	} else {
		row = []any{canonicalGraphTypeSpecification(d.graphType, d.constraints)}
	}
	d.constraintsMu.RUnlock()
	source := &cypher.Result{Columns: columns, Rows: [][]any{row}, RawRows: [][]any{row}}
	elapsedMicros := time.Since(started).Microseconds()
	if tail == "" {
		switch planMode {
		case "EXPLAIN":
			return &cypher.Result{Plan: graphTypeShowPlan(asGraph)}, nil
		case "PROFILE":
			source.Profile = graphTypeShowProfile(graphTypeShowPlan(asGraph), int64(source.RowCount()), elapsedMicros)
		}
		return source, nil
	}
	if strings.EqualFold(tail[:len("YIELD")], "YIELD") {
		tail = tail[len("YIELD"):]
	} else {
		tail = "* " + tail
	}
	result, err := showYield(tail, source, d.queryParamsWithInitialVariables, planMode, params)
	if err != nil {
		return result, err
	}
	attached := true
	if planMode == "EXPLAIN" && result.Plan != nil {
		attached = attachGraphTypeShowSource(result.Plan, asGraph, false, source.RowCount(), 0)
	} else if planMode == "PROFILE" && result.Profile != nil {
		attached = attachGraphTypeShowSource(result.Profile, asGraph, true, source.RowCount(), elapsedMicros)
	}
	if !attached {
		return nil, fmt.Errorf("cypher: unable to attach SHOW source to continuation plan")
	}
	return result, nil
}

// attachGraphTypeShowSource replaces the synthetic initial-row Argument in a
// continuation plan with the actual graph-type table source. In PROFILE mode
// the source accounts for the single catalog snapshot already taken to build
// the input rows; it does not claim measurements for the continuation itself.
func attachGraphTypeShowSource(root map[string]any, asGraph, profile bool, rows int, sourceElapsedMicros int64) bool {
	sourcePlan := graphTypeShowPlan(asGraph)
	children, _ := sourcePlan["children"].([]any)
	if len(children) != 1 {
		return false
	}
	source, ok := children[0].(map[string]any)
	if !ok {
		return false
	}
	if profile {
		source["rows"] = int64(rows)
		source["dbHits"] = int64(1)
		source["time"] = sourceElapsedMicros
		elapsed, _ := root["time"].(int64)
		root["time"] = elapsed + sourceElapsedMicros
	}
	var replace func(map[string]any) bool
	replace = func(operator map[string]any) bool {
		if operator == nil {
			return false
		}
		children, _ := operator["children"].([]any)
		for index, child := range children {
			nested, ok := child.(map[string]any)
			if !ok {
				continue
			}
			if nested["operatorType"] == "Argument" {
				children[index] = source
				operator["children"] = children
				return true
			}
			if replace(nested) {
				return true
			}
		}
		return false
	}
	if replace(root) {
		return true
	}
	// A RETURN-only continuation is planned from a unit row and may fuse its
	// initial Argument into the Projection operator. In that case attach the
	// SHOW source at the deepest plan leaf.
	var attachAtLeaf func(map[string]any) bool
	attachAtLeaf = func(operator map[string]any) bool {
		if operator == nil {
			return false
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok && attachAtLeaf(nested) {
				return true
			}
		}
		if len(children) != 0 || operator["operatorType"] == "ProduceResults" {
			return false
		}
		operator["children"] = []any{source}
		return true
	}
	return attachAtLeaf(root)
}

// canonicalGraphTypeSpecification writes the graph type as SHOW CURRENT GRAPH
// TYPE does, with the constraints that are not in it.
func canonicalGraphTypeSpecification(catalog graphTypeCatalog, constraints []uniqueConstraint) string {
	return graphTypeText(graphTypeLines(catalog.with(constraints)))
}

func graphTypeText(lines []string) string {
	if len(lines) == 0 {
		return "{}"
	}
	return "{\n  " + strings.Join(lines, ",\n  ") + "\n}"
}

// with returns the graph type with more constraints.
func (c graphTypeCatalog) with(constraints []uniqueConstraint) graphTypeCatalog {
	c = normalizeGraphType(cloneGraphType(c))
	for _, constraint := range constraints {
		kind := constraint.commandKind()
		c.Constraints = append(c.Constraints, graphTypeConstraint{
			Name: constraint.Name, EntityType: normalizedConstraintEntity(constraint.EntityType),
			Element: constraint.Label, Properties: constraintProperties(constraint),
			Key: kind == "KEY", Unique: kind == "UNIQUE", Required: constraint.Required || kind == "NOT NULL",
			Type: normalizeGraphTypeName(constraint.ValueType), Options: cloneGraphTypeOptions(constraint.Options),
		})
	}
	return c
}

func graphTypeElementLines(catalog graphTypeCatalog) (lines []string) {
	byName := func(a, b graphTypeElement) int { return strings.Compare(a.Name, b.Name) }
	for _, node := range slices.SortedFunc(slices.Values(catalog.Nodes), byName) {
		lines = append(lines, canonicalNodeElement(node))
	}
	for _, relationship := range slices.SortedFunc(slices.Values(catalog.Relationships), byName) {
		lines = append(lines, canonicalRelationshipElement(catalog, relationship))
	}
	return lines
}

// graphTypeLines has the constraints of nodes with an element type before the
// others, and those of relationships with one at the end.
func graphTypeLines(catalog graphTypeCatalog) []string {
	var ofNodes, others, ofRelationships []string
	for _, row := range graphTypeConstraintRows(catalog) {
		line, ok := canonicalGraphTypeConstraint(catalog, row)
		switch {
		case !ok:
		case row.entityType == "NODE" && hasGraphTypeElement(catalog.Nodes, row.element):
			ofNodes = append(ofNodes, line)
		case row.entityType == "RELATIONSHIP" && hasGraphTypeElement(catalog.Relationships, row.element):
			ofRelationships = append(ofRelationships, line)
		default:
			others = append(others, line)
		}
	}
	return slices.Concat(graphTypeElementLines(catalog), ofNodes, others, ofRelationships)
}

func canonicalNodeElement(element graphTypeElement) string {
	text := "(:" + quoteGraphTypeIdentifier(element.Name) + " =>" + impliedLabelsText(element.ImpliedLabels)
	if properties := canonicalGraphTypeProperties(element.Properties); properties != "" {
		text += " {" + properties + "}"
	}
	return text + ")"
}

func impliedLabelsText(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	quoted := make([]string, len(labels))
	for i, label := range labels {
		quoted[i] = quoteGraphTypeIdentifier(label)
	}
	slices.Sort(quoted)
	return " :" + strings.Join(quoted, "&")
}

// canonicalGraphTypeEndpoint writes a node of a relationship. More than one
// label is an extension of GrafQLite.
func canonicalGraphTypeEndpoint(catalog graphTypeCatalog, labels []string) string {
	if len(labels) == 0 {
		return "()"
	}
	text := "(:" + quoteGraphTypeIdentifier(labels[0])
	if hasGraphTypeElement(catalog.Nodes, labels[0]) || len(labels) > 1 {
		text += " =>" + impliedLabelsText(labels[1:])
	}
	return text + ")"
}

func canonicalRelationshipElement(catalog graphTypeCatalog, element graphTypeElement) string {
	var builder strings.Builder
	builder.WriteString(canonicalGraphTypeEndpoint(catalog, element.SourceLabels))
	builder.WriteString("-[:")
	builder.WriteString(quoteGraphTypeIdentifier(element.Name))
	builder.WriteString(" =>")
	properties := canonicalGraphTypeProperties(element.Properties)
	if properties != "" {
		builder.WriteString(" {")
		builder.WriteString(properties)
		builder.WriteString("}")
	}
	builder.WriteString("]->")
	builder.WriteString(canonicalGraphTypeEndpoint(catalog, element.TargetLabels))
	return builder.String()
}

func canonicalGraphTypeProperties(properties []graphTypeProperty) string {
	properties = append([]graphTypeProperty(nil), properties...)
	sort.Slice(properties, func(i, j int) bool { return properties[i].Name < properties[j].Name })
	items := make([]string, 0, len(properties))
	for _, property := range properties {
		item := quoteGraphTypeIdentifier(property.Name)
		if property.Type != "" {
			item += " :: " + graphTypeVirtualTypeName(property.Type)
			if property.Required && !graphTypeTypeIsNonNull(property.Type) {
				item += " NOT NULL"
			}
		} else if property.Required {
			item += " :: ANY NOT NULL"
		}
		items = append(items, item)
	}
	return strings.Join(items, ", ")
}

func canonicalGraphTypeConstraint(catalog graphTypeCatalog, row graphTypeConstraintRow) (string, bool) {
	if len(row.properties) == 0 || row.name == "" {
		return "", false
	}
	switch row.kind {
	case "NODE_PROPERTY_TYPE", "NODE_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_TYPE", "RELATIONSHIP_PROPERTY_EXISTENCE":
		if row.classification != "independent" {
			return "", false
		}
	case "NODE_KEY", "NODE_PROPERTY_UNIQUENESS", "RELATIONSHIP_KEY", "RELATIONSHIP_PROPERTY_UNIQUENESS":
	default:
		return "", false
	}
	entityType := strings.ToUpper(row.entityType)
	alias := "n"
	pattern := "(`n`:`" + strings.ReplaceAll(row.element, "`", "``") + "`)"
	if entityType == "RELATIONSHIP" {
		alias = "r"
		pattern = "()-[`r`:`" + strings.ReplaceAll(row.element, "`", "``") + "`]->()"
	}
	if entityType == "NODE" && hasGraphTypeElement(catalog.Nodes, row.element) {
		pattern = strings.TrimSuffix(pattern, ")") + " =>)"
	}
	if entityType == "RELATIONSHIP" && hasGraphTypeElement(catalog.Relationships, row.element) {
		pattern = strings.Replace(pattern, "`]->()", "` =>]->()", 1)
	}
	properties := append([]string(nil), row.properties...)
	refs := make([]string, len(properties))
	for index, property := range properties {
		refs[index] = "`" + alias + "`.`" + strings.ReplaceAll(property, "`", "``") + "`"
	}
	requirement := refs[0]
	if len(refs) > 1 {
		requirement = "(" + strings.Join(refs, ", ") + ")"
	} else {
		requirement = "(" + requirement + ")"
	}
	suffix := ""
	switch row.kind {
	case "NODE_KEY", "RELATIONSHIP_KEY":
		suffix = "IS KEY"
	case "NODE_PROPERTY_UNIQUENESS", "RELATIONSHIP_PROPERTY_UNIQUENESS":
		suffix = "IS UNIQUE"
	case "NODE_PROPERTY_TYPE", "RELATIONSHIP_PROPERTY_TYPE":
		suffix = "IS :: " + normalizeGraphTypeName(row.propertyType)
	case "NODE_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_EXISTENCE":
		suffix = "IS NOT NULL"
	}
	name := quoteGraphTypeIdentifier(row.name)
	line := "CONSTRAINT " + name + " FOR " + pattern + " REQUIRE " + requirement + " " + suffix
	if options := graphTypeOptionsText(row.options); options != "" {
		line += " " + options
	}
	return line, true
}

func cloneGraphType(c graphTypeCatalog) graphTypeCatalog {
	c.Nodes = append([]graphTypeElement(nil), c.Nodes...)
	for i := range c.Nodes {
		c.Nodes[i].ImpliedLabels = append([]string(nil), c.Nodes[i].ImpliedLabels...)
		c.Nodes[i].Properties = append([]graphTypeProperty(nil), c.Nodes[i].Properties...)
	}
	c.Relationships = append([]graphTypeElement(nil), c.Relationships...)
	for i := range c.Relationships {
		c.Relationships[i].SourceLabels = append([]string(nil), c.Relationships[i].SourceLabels...)
		c.Relationships[i].TargetLabels = append([]string(nil), c.Relationships[i].TargetLabels...)
		c.Relationships[i].Properties = append([]graphTypeProperty(nil), c.Relationships[i].Properties...)
	}
	c.Constraints = append([]graphTypeConstraint(nil), c.Constraints...)
	for i := range c.Constraints {
		c.Constraints[i].Properties = append([]string(nil), c.Constraints[i].Properties...)
		c.Constraints[i].Options = cloneGraphTypeOptions(c.Constraints[i].Options)
	}
	return c
}

func sameGraphTypeElementDefinition(current, requested graphTypeElement) bool {
	if !sameGraphTypeNames(current.ImpliedLabels, requested.ImpliedLabels) ||
		!sameGraphTypeNames(current.SourceLabels, requested.SourceLabels) ||
		!sameGraphTypeNames(current.TargetLabels, requested.TargetLabels) ||
		len(current.Properties) != len(requested.Properties) {
		return false
	}
	for _, property := range current.Properties {
		found := false
		for _, candidate := range requested.Properties {
			if property.Name == candidate.Name && property.Required == candidate.Required &&
				normalizeGraphTypeName(property.Type) == normalizeGraphTypeName(candidate.Type) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func sameGraphTypeNames(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for _, name := range left {
		if !containsName(right, name) {
			return false
		}
	}
	return true
}

func containsName(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}

func (c graphTypeCatalog) empty() bool {
	return len(c.Nodes) == 0 && len(c.Relationships) == 0 && len(c.Constraints) == 0
}

func validateGraphType(w written, catalog graphTypeCatalog) error {
	if catalog.empty() {
		return nil
	}
	g := w.graph
	for _, node := range w.nodes {
		if node.Deleted {
			continue
		}
		for _, element := range catalog.Nodes {
			if !hasLabel(node.Labels, element.Name) {
				continue
			}
			for _, implied := range element.ImpliedLabels {
				if !hasLabel(node.Labels, implied) {
					return fmt.Errorf("graph type violation: node :%s must also have label :%s", element.Name, implied)
				}
			}
			if err := validateGraphTypeProperties("node", element.Name, node.ID, node.Props, element.Properties); err != nil {
				return err
			}
		}
	}
	for _, rel := range withIncident(w) {
		if rel.Deleted {
			continue
		}
		for _, element := range catalog.Relationships {
			if rel.Type != element.Name {
				continue
			}
			if err := validateGraphTypeProperties("relationship", element.Name, rel.ID, rel.Props, element.Properties); err != nil {
				return err
			}
			if start := g.Node(rel.Start); start != nil {
				for _, label := range element.SourceLabels {
					if !hasLabel(start.Labels, label) {
						return fmt.Errorf("graph type violation: :%s relationship source must have label :%s", element.Name, label)
					}
				}
			}
			if end := g.Node(rel.End); end != nil {
				for _, label := range element.TargetLabels {
					if !hasLabel(end.Labels, label) {
						return fmt.Errorf("graph type violation: :%s relationship target must have label :%s", element.Name, label)
					}
				}
			}
		}
	}
	for _, element := range catalog.Nodes {
		if err := validateGraphTypeUniqueness(w, false, element.Name, catalog.Constraints); err != nil {
			return err
		}
	}
	for _, element := range catalog.Relationships {
		if err := validateGraphTypeUniqueness(w, true, element.Name, catalog.Constraints); err != nil {
			return err
		}
	}
	for _, constraint := range catalog.Constraints {
		declaration := graphTypeProperty{Name: "", Type: constraint.Type, Required: constraint.Required || constraint.Key}
		if len(constraint.Properties) == 1 && (declaration.Required || declaration.Type != "") {
			declaration.Name = constraint.Properties[0]
			if constraint.EntityType == "NODE" {
				for _, node := range w.nodes {
					if node != nil && !node.Deleted && hasLabel(node.Labels, constraint.Element) {
						if err := validateGraphTypeProperties("node", constraint.Element, node.ID, node.Props, []graphTypeProperty{declaration}); err != nil {
							return err
						}
					}
				}
			} else if constraint.EntityType == "RELATIONSHIP" {
				for _, rel := range w.rels {
					if rel != nil && !rel.Deleted && rel.Type == constraint.Element {
						if err := validateGraphTypeProperties("relationship", constraint.Element, rel.ID, rel.Props, []graphTypeProperty{declaration}); err != nil {
							return err
						}
					}
				}
			}
		}
		if constraint.EntityType == "NODE" && !hasGraphTypeElement(catalog.Nodes, constraint.Element) {
			if err := validateGraphTypeUniqueness(w, false, constraint.Element, []graphTypeConstraint{constraint}); err != nil {
				return err
			}
		}
		if constraint.EntityType == "RELATIONSHIP" && !hasGraphTypeElement(catalog.Relationships, constraint.Element) {
			if err := validateGraphTypeUniqueness(w, true, constraint.Element, []graphTypeConstraint{constraint}); err != nil {
				return err
			}
		}
	}
	return nil
}

// withIncident returns the written relationships and those of the written nodes,
// whose labels they depend on.
func withIncident(w written) []*graph.Relationship {
	if !w.partly {
		return w.rels
	}
	seen := map[uint64]bool{}
	var found []*graph.Relationship
	add := func(relationships []*graph.Relationship) {
		for _, relationship := range relationships {
			if !seen[relationship.ID] {
				seen[relationship.ID] = true
				found = append(found, relationship)
			}
		}
	}
	add(w.rels)
	for _, node := range w.nodes {
		add(w.graph.Neighbors(node.ID, graph.Either, ""))
	}
	return found
}

func hasGraphTypeElement(elements []graphTypeElement, name string) bool {
	for _, element := range elements {
		if element.Name == name {
			return true
		}
	}
	return false
}

func validateGraphTypeUniqueness(w written, relationships bool, token string, constraints []graphTypeConstraint) error {
	for _, constraint := range constraints {
		if (constraint.EntityType == "RELATIONSHIP") == relationships && constraint.Element == token && (constraint.Key || constraint.Unique) {
			if err := validateUniqueProperties(w, relationships, token, constraint.Properties, constraint.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateUniqueProperties(w written, relationships bool, token string, names []string, required bool) error {
	entity, constraint := "node", uniqueConstraint{EntityType: "NODE", Label: token}
	if relationships {
		entity, constraint.EntityType = "relationship", "RELATIONSHIP"
	}
	equal := duplicates{written: w, relationships: relationships, token: token, properties: names, equalNaN: true}
	for _, element := range constraint.elements(w) {
		if slices.ContainsFunc(names, func(name string) bool { return element.properties[name] == nil }) {
			if required {
				return fmt.Errorf("graph type violation: %s :%s requires key properties %v", entity, token, names)
			}
			continue
		}
		if _, exists := equal.of(element); exists {
			return fmt.Errorf("graph type violation: duplicate unique properties %v on %s :%s", names, entity, token)
		}
	}
	return nil
}

func validateGraphTypeProperties(kind, element string, entityID uint64, props graph.Properties, declarations []graphTypeProperty) error {
	for _, declaration := range declarations {
		value, present := props[declaration.Name]
		if declaration.Required && (!present || value == nil) {
			return fmt.Errorf("graph type violation: %s :%s requires property %q", kind, element, declaration.Name)
		}
		if present && value != nil && declaration.Type != "" && !graphTypeValueMatches(value, declaration.Type) {
			message, status := (&violation{
				constraint: uniqueConstraint{
					Kind: strings.ToUpper(kind) + "_PROPERTY_TYPE", EntityType: strings.ToUpper(kind),
					Label: element, Property: declaration.Name, ValueType: declaration.Type,
				},
				element: constrained{entityID, props},
			}).report(false)
			return commandErrorf(constraintViolated, "%s", message).with(status)
		}
	}
	return nil
}

func graphTypeNeo4jTypeName(typ string) string {
	typ = normalizeGraphTypeName(typ)
	return strings.TrimSpace(strings.TrimSuffix(typ, " NOT NULL"))
}

func graphTypeRuntimeTypeName(value any) string {
	switch value.(type) {
	case string:
		return "STRING"
	case bool:
		return "BOOLEAN"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "INTEGER"
	case float32, float64:
		return "FLOAT"
	}
	if _, ok := value.(graph.UUID); ok {
		return "UUID"
	}
	if vector, ok := value.(graph.Vector); ok {
		return fmt.Sprintf("VECTOR<%s>(%d)", vector.CoordinateType(), len(vector.Coordinates()))
	}
	if _, ok := value.(graph.Temporal); ok {
		switch reflect.TypeOf(value).Name() {
		case "DateValue":
			return "DATE"
		case "DateTimeValue", "LocalDateTimeValue":
			return "DATETIME"
		case "TimeValue", "LocalTimeValue":
			return "TIME"
		case "DurationValue":
			return "DURATION"
		case "PointValue":
			return "POINT"
		}
	}
	if values, ok := graph.Expand(value).([]any); ok {
		if len(values) == 0 {
			return "LIST<NOTHING NOT NULL> NOT NULL"
		}
		types := make([]string, 0, len(values))
		for _, item := range values {
			if item == nil {
				continue
			}
			typ := graphTypeRuntimeTypeName(item) + " NOT NULL"
			if !strings.Contains("|"+strings.Join(types, "|")+"|", "|"+typ+"|") {
				types = append(types, typ)
			}
		}
		if len(types) == 0 {
			types = append(types, "NULL")
		}
		return "LIST<" + strings.Join(types, " | ") + "> NOT NULL"
	}
	return "ANY"
}

func graphTypeValueMatches(value any, typ string) bool {
	typ = normalizeGraphTypeName(typ)
	if alternatives := splitGraphTypeUnion(typ); len(alternatives) > 1 {
		for _, alternative := range alternatives {
			if graphTypeValueMatches(value, alternative) {
				return true
			}
		}
		return false
	}
	typ = strings.TrimSpace(strings.TrimSuffix(typ, " NOT NULL"))
	if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
		itemType := strings.TrimSpace(typ[len("LIST<") : len(typ)-1])
		itemNotNull := strings.HasSuffix(itemType, " NOT NULL")
		itemType = strings.TrimSpace(strings.TrimSuffix(itemType, " NOT NULL"))
		return graphTypeListValueMatches(value, itemType, itemNotNull)
	}
	if typ == "VECTOR" {
		switch value.(type) {
		case graph.Vector, graph.Float32List:
			return true
		default:
			return false
		}
	}
	if strings.HasPrefix(typ, "VECTOR<") {
		close := strings.Index(typ, ">")
		if close < 0 {
			return false
		}
		coordinate := strings.TrimSpace(typ[len("VECTOR<"):close])
		dimension := 0
		if open := strings.Index(typ[close+1:], "("); open >= 0 {
			end := strings.Index(typ[close+1+open:], ")")
			if end > 0 {
				_, _ = fmt.Sscanf(typ[close+1+open+1:close+1+open+end], "%d", &dimension)
			}
		}
		var values []any
		declaredCoordinate := ""
		strictTypedVector := false
		switch vector := value.(type) {
		case graph.Vector:
			values = vector.Coordinates()
			declaredCoordinate = vector.CoordinateType()
			strictTypedVector = true
		case graph.Float32List:
			values = make([]any, len(vector))
			for i, v := range vector {
				values[i] = v
			}
			declaredCoordinate = "FLOAT32"
		case []any:
			return false // VECTOR is a distinct property type; an ordinary LIST is not a vector
		default:
			return false
		}
		if strictTypedVector && declaredCoordinate != coordinate {
			return false
		}
		if dimension > 0 && len(values) != dimension {
			return false
		}
		switch coordinate {
		case "FLOAT32", "FLOAT64":
			for _, coordinateValue := range values {
				switch coordinateValue.(type) {
				case float32, float64:
				default:
					return false
				}
				if coordinate == "FLOAT32" {
					var number float64
					switch coordinate := coordinateValue.(type) {
					case float32:
						number = float64(coordinate)
					case float64:
						number = coordinate
					}
					if math.IsInf(number, 0) || math.IsNaN(number) || math.Abs(number) > math.MaxFloat32 {
						return false
					}
				}
			}
		case "INTEGER8", "INTEGER16", "INTEGER32", "INTEGER64":
			bits := map[string]int{"INTEGER8": 8, "INTEGER16": 16, "INTEGER32": 32, "INTEGER64": 64}[coordinate]
			for _, coordinateValue := range values {
				integer, ok := coordinateValue.(int64)
				if !ok {
					return false
				}
				if bits < 64 {
					limit := int64(1) << (bits - 1)
					if integer < -limit || integer >= limit {
						return false
					}
				}
			}
		default:
			return false
		}
		return true
	}
	switch typ {
	case "INTEGER":
		_, ok := value.(int64)
		return ok
	case "FLOAT":
		_, ok := value.(float64)
		return ok
	case "STRING":
		_, ok := value.(string)
		return ok
	case "BOOLEAN":
		_, ok := value.(bool)
		return ok
	case "DATE":
		_, ok := value.(cypher.DateValue)
		return ok
	case "ZONED DATETIME", "DATETIME":
		_, ok := value.(cypher.DateTimeValue)
		return ok
	case "LOCAL DATETIME":
		_, ok := value.(cypher.LocalDateTimeValue)
		return ok
	case "TIME", "ZONED TIME":
		_, ok := value.(cypher.TimeValue)
		return ok
	case "LOCAL TIME":
		_, ok := value.(cypher.LocalTimeValue)
		return ok
	case "DURATION":
		_, ok := value.(cypher.DurationValue)
		return ok
	case "POINT":
		_, ok := value.(cypher.PointValue)
		return ok
	case "VECTOR":
		switch value.(type) {
		case []float32, []float64:
			return true
		default:
			return false
		}
	case "UUID":
		_, ok := value.(cypher.UUIDValue)
		return ok
	case "ANY":
		return true
	case "LIST":
		reflected := reflect.ValueOf(value)
		return reflected.IsValid() && (reflected.Kind() == reflect.Slice || reflected.Kind() == reflect.Array)
	default:
		return false
	}
}

func graphTypeListValueMatches(value any, itemType string, itemNotNull bool) bool {
	reflected := reflect.ValueOf(graph.Expand(value))
	if !reflected.IsValid() || (reflected.Kind() != reflect.Slice && reflected.Kind() != reflect.Array) {
		return false
	}
	for i := 0; i < reflected.Len(); i++ {
		item := reflected.Index(i).Interface()
		if item == nil {
			if itemNotNull {
				return false
			}
			continue
		}
		if !graphTypeValueMatches(item, itemType) {
			return false
		}
	}
	return true
}

func splitGraphTypeUnion(typ string) []string {
	var parts []string
	depth := 0
	start := 0
	for i, r := range typ {
		switch r {
		case '<':
			depth++
		case '>':
			depth--
		case '|':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(typ[start:i]))
				start = i + 1
			}
		}
	}
	if start > 0 {
		parts = append(parts, strings.TrimSpace(typ[start:]))
	}
	return parts
}

func isNotExist(err error) bool {
	return errors.Is(err, os.ErrNotExist) || (err != nil && strings.Contains(strings.ToLower(err.Error()), "file does not exist"))
}
