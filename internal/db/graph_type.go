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
			if property.Required || property.Key {
				add(graphTypeConstraintRow{kind: "NODE_PROPERTY_EXISTENCE", entityType: "NODE", element: element.Name, properties: []string{property.Name}, classification: "dependent"})
			}
			if property.Key || property.Unique {
				kind := "NODE_PROPERTY_UNIQUENESS"
				if property.Key {
					kind = "NODE_KEY"
				}
				add(graphTypeConstraintRow{kind: kind, entityType: "NODE", element: element.Name, properties: []string{property.Name}, classification: "undesignated"})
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
			if property.Required || property.Key {
				add(graphTypeConstraintRow{kind: "RELATIONSHIP_PROPERTY_EXISTENCE", entityType: "RELATIONSHIP", element: element.Name, properties: []string{property.Name}, classification: "dependent"})
			}
			if property.Key || property.Unique {
				kind := "RELATIONSHIP_PROPERTY_UNIQUENESS"
				if property.Key {
					kind = "RELATIONSHIP_KEY"
				}
				add(graphTypeConstraintRow{kind: kind, entityType: "RELATIONSHIP", element: element.Name, properties: []string{property.Name}, classification: "undesignated"})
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

// graphTypeCatalog stores the normalized graph-type schema together with its
// source specification for atomic DDL mutations. SHOW renders the structured
// state canonically rather than exposing the original input formatting.
type graphTypeCatalog struct {
	Specification string                `json:"specification"`
	Nodes         []graphTypeElement    `json:"nodes,omitempty"`
	Relationships []graphTypeElement    `json:"relationships,omitempty"`
	Constraints   []graphTypeConstraint `json:"constraints,omitempty"`
}

type graphTypeElement struct {
	Name          string              `json:"name"`
	Alias         string              `json:"alias,omitempty"`
	ImpliedLabels []string            `json:"impliedLabels,omitempty"`
	SourceLabels  []string            `json:"sourceLabels,omitempty"`
	TargetLabels  []string            `json:"targetLabels,omitempty"`
	SourceAlias   string              `json:"sourceAlias,omitempty"`
	TargetAlias   string              `json:"targetAlias,omitempty"`
	Properties    []graphTypeProperty `json:"properties,omitempty"`
}

type graphTypeProperty struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
	Unique   bool   `json:"unique,omitempty"`
	Key      bool   `json:"key,omitempty"`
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
	graphTypeIdentifier      = `(?:\x60(?:[^\x60]|\x60\x60)+\x60|[\p{L}_][\p{L}\p{N}\p{M}\p{Pc}]*)`
	graphTypeNodeRE          = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*\(\s*(?:%s\s*)?(?::|\bIS\b)\s*(%s)(.*)\)\s*(.*)$`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeNodeAliasRE     = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*\(\s*(%s)\s*(?::|\bIS\b)\s*%s`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeBareNodeRE      = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*\(\s*(?:%s\s*)?\)\s*$`, graphTypeIdentifier))
	graphTypeBareNodeAliasRE = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*\(\s*(%s)\s*\)\s*$`, graphTypeIdentifier))
	// A relationship property identifier may be backtick-quoted and contain
	// `]`. Do not let the relationship-pattern terminator regex stop inside
	// that identifier; the escaped-backtick alternative consumes it as a unit.
	graphTypeRelRE             = regexp.MustCompile(fmt.Sprintf(`(?is)-\s*\[\s*(?:%s\s*)?(?::|\bIS\b)\s*(%s)((?:\x60(?:[^\x60]|\x60\x60)+\x60|[^\]])*)\]`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeRelAliasRE        = regexp.MustCompile(fmt.Sprintf(`(?is)-\s*\[\s*(%s)\s*(?::|\bIS\b)\s*%s`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeRelPatternRE      = regexp.MustCompile(`(?is)-\s*\[`)
	graphTypePropRE            = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*(%s)\s*(?:(?:\bIS\s+(?:::|TYPED)\s*)|::\s*)(.+?)\s*$`, graphTypeIdentifier))
	graphTypeRequireRE         = regexp.MustCompile(fmt.Sprintf(`(?is)\bREQUIRE\s+\(?\s*%s\.(%s(?:\s*,\s*%s\.%s)*)\s*\)?\s+IS\s+(?:NODE\s+|REL(?:ATIONSHIP)?\s+)?(KEY|UNIQUE)(?:\s+OPTIONS\s*(\{(?:[^{}]|\{[^{}]*\})*\}|\$[\p{L}_][\p{L}\p{N}_]*|\[.*\]))?`, graphTypeIdentifier, graphTypeIdentifier, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeConstraintRE      = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*CONSTRAINT(?:\s+%s)?\s+FOR\s+(.+?)\s+REQUIRE\s+(.+?)\s*$`, graphTypeIdentifier))
	graphTypeDropConstraintRE  = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*CONSTRAINT\s+(%s)\s*$`, graphTypeIdentifier))
	graphTypeConstraintIdentRE = regexp.MustCompile(fmt.Sprintf(`(?is)^\s*CONSTRAINT\s+(%s)(?:\s|$)`, graphTypeIdentifier))
	graphTypePropertyRefRE     = regexp.MustCompile(fmt.Sprintf(`(?is)%s\.(%s)`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypePropertyAliasRE   = regexp.MustCompile(fmt.Sprintf(`(?is)(%s)\s*\.\s*(%s)`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeBareIdentifierRE  = regexp.MustCompile(fmt.Sprintf(`(?is)^%s$`, graphTypeIdentifier))
	graphTypeAliasPropertyRE   = regexp.MustCompile(fmt.Sprintf(`(?is)^%s\.(%s)$`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeConstraintTypeRE  = regexp.MustCompile(fmt.Sprintf(`(?is)^(?:\(?\s*%s\.%s\s*\)?)\s*(?:(?:IS\s+(?:::|TYPED)\s*)|::\s*)(.+?)\s*$`, graphTypeIdentifier, graphTypeIdentifier))
	graphTypeVectorTypeRE      = regexp.MustCompile(`^VECTOR<(INTEGER8|INTEGER16|INTEGER32|INTEGER64|FLOAT32|FLOAT64)(?: NOT NULL)?>\(([1-9][0-9]*)\)$`)
	graphTypeVectorFunctionRE  = regexp.MustCompile(`^VECTOR\(\s*([1-9][0-9]*)\s*,\s*(INTEGER8|INT8|INTEGER16|INT16|INTEGER32|INT32|INTEGER64|INT64|INTEGER|FLOAT32|FLOAT64|FLOAT)\s*\)$`)
	graphTypeStmtRE            = regexp.MustCompile(`(?is)^\s*ALTER\s+CURRENT\s+GRAPH\s+TYPE\s+(SET|ADD|ALTER|DROP)\s*\{(.*)\}\s*;?\s*$`)
	graphTypeCypherPrefixRE    = regexp.MustCompile(`(?is)^\s*CYPHER\s+(5|25)(?:\s+[A-Za-z_][A-Za-z0-9_]*\s*=\s*[A-Za-z0-9_.-]+)*\s+`)
	graphTypeExplainPrefixRE   = regexp.MustCompile(`(?is)^\s*(EXPLAIN|PROFILE)\s+`)
	graphTypeRequirementsRE    = regexp.MustCompile(`(?is)\s+REQUIRE\s+`)
	graphTypeOptionsRE         = regexp.MustCompile(`(?is)\s+OPTIONS\s*(\{.*\}|\$[\p{L}_][\p{L}\p{N}_]*|\[.*\])\s*$`)
	graphTypeNotNullBangRE     = regexp.MustCompile(`!(\s*>|$)`)
	graphTypeTypeSynonyms      = []struct {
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
	catalog = normalizeGraphType(catalog)
	return catalog, nil
}

func persistGraphTypeTo(store schemaStore, catalog graphTypeCatalog) error {
	b, err := json.MarshalIndent(normalizeGraphType(catalog), "", "  ")
	if err != nil {
		return err
	}
	return store.Save(graphTypeCatalogName, b)
}

func normalizeGraphType(c graphTypeCatalog) graphTypeCatalog {
	c.Specification = strings.TrimSpace(c.Specification)
	for i := range c.Nodes {
		c.Nodes[i].Name = strings.TrimSpace(c.Nodes[i].Name)
		c.Nodes[i].Alias = strings.TrimSpace(c.Nodes[i].Alias)
		c.Nodes[i].ImpliedLabels = normalizeNames(c.Nodes[i].ImpliedLabels)
		for j := range c.Nodes[i].Properties {
			c.Nodes[i].Properties[j].Name = strings.TrimSpace(c.Nodes[i].Properties[j].Name)
			c.Nodes[i].Properties[j].Type = normalizeGraphTypeName(c.Nodes[i].Properties[j].Type)
		}
	}
	for i := range c.Relationships {
		c.Relationships[i].Name = strings.TrimSpace(c.Relationships[i].Name)
		c.Relationships[i].Alias = strings.TrimSpace(c.Relationships[i].Alias)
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

func parseGraphTypeSpecification(spec string, queryParams ...cypher.Params) (graphTypeCatalog, error) {
	var err error
	spec, err = stripGraphTypeComments(spec)
	if err != nil {
		return graphTypeCatalog{}, err
	}
	c := graphTypeCatalog{Specification: strings.TrimSpace(spec)}
	var params cypher.Params
	if len(queryParams) > 0 {
		params = queryParams[0]
	}
	spec = strings.TrimSpace(spec)
	// Remove only the declaration's outer brace pair. strings.Trim would also
	// strip the closing brace from a trailing OPTIONS map, corrupting its value.
	if len(spec) >= 2 && spec[0] == '{' && spec[len(spec)-1] == '}' {
		spec = strings.TrimSpace(spec[1 : len(spec)-1])
	}
	if spec == "" {
		return normalizeGraphType(c), nil
	}
	parts := splitGraphTypeItems(spec)
	if strings.HasSuffix(spec, ",") {
		parts = append(parts, "")
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return graphTypeCatalog{}, fmt.Errorf("invalid graph type declaration: empty element")
		}
		if constraint, err := parseGraphTypeConstraint(part, params); err != nil {
			return graphTypeCatalog{}, err
		} else if constraint != nil {
			c.Constraints = append(c.Constraints, *constraint)
			continue
		}
		if graphTypeRelPatternRE.MatchString(part) {
			if element, ok := parseGraphTypeRelationship(part); ok {
				if err := validateGraphTypeElementContent("RELATIONSHIP", element); err != nil {
					return graphTypeCatalog{}, err
				}
				c.Relationships = appendGraphTypeElement(c.Relationships, element)
				if err := appendElementRequirements(&c, "RELATIONSHIP", element.Name, part, params); err != nil {
					return graphTypeCatalog{}, err
				}
			} else {
				return graphTypeCatalog{}, fmt.Errorf("invalid graph type relationship declaration %q", part)
			}
			continue
		}
		if element, ok := parseGraphTypeNode(part); ok {
			if !graphTypeNodeHasImplication(part) {
				return graphTypeCatalog{}, fmt.Errorf("invalid graph type declaration %q", part)
			}
			if err := validateGraphTypeElementContent("NODE", element); err != nil {
				return graphTypeCatalog{}, err
			}
			c.Nodes = appendGraphTypeElement(c.Nodes, element)
			if err := appendElementRequirements(&c, "NODE", element.Name, part, params); err != nil {
				return graphTypeCatalog{}, err
			}
		} else {
			return graphTypeCatalog{}, fmt.Errorf("invalid graph type declaration %q", part)
		}
	}
	if err := resolveGraphTypeEndpointAliases(&c); err != nil {
		return graphTypeCatalog{}, err
	}
	if err := validateGraphTypePropertyTypes(c); err != nil {
		return graphTypeCatalog{}, err
	}
	return normalizeGraphType(c), nil
}

// validateGraphTypeElementContent enforces the minimum structural content
// required for a node or relationship element type. Endpoint aliases count as
// typed relationship endpoints and are resolved against node declarations
// after all elements have been parsed.
func validateGraphTypeElementContent(entityType string, element graphTypeElement) error {
	switch strings.ToUpper(entityType) {
	case "NODE":
		if len(element.ImpliedLabels) == 0 && len(element.Properties) == 0 {
			return fmt.Errorf("node element type requires an implied label or property declaration")
		}
	case "RELATIONSHIP":
		if len(element.SourceLabels) == 0 && element.SourceAlias == "" &&
			len(element.TargetLabels) == 0 && element.TargetAlias == "" && len(element.Properties) == 0 {
			return fmt.Errorf("relationship element type requires a typed endpoint or property declaration")
		}
	default:
		return fmt.Errorf("unknown graph type element entity %q", entityType)
	}
	return nil
}

// GraphTypeRequiresDropConstraint reports whether an ALTER CURRENT GRAPH TYPE
// SET or ALTER operation removes or replaces an existing graph-type
// constraint. Neo4j requires CREATE CONSTRAINT for new constraints and
// DROP CONSTRAINT only when the requested schema removes/replaces existing
// constraints; replacing an empty/current subset with additional types does
// not itself require DROP CONSTRAINT.
func (d *DB) GraphTypeRequiresDropConstraint(query string, queryParams ...cypher.Params) (bool, error) {
	originalQuery := query
	var err error
	query, err = stripGraphTypeComments(query)
	if err != nil {
		return false, err
	}
	statement := graphTypeStmtRE.FindStringSubmatch(query)
	if statement == nil {
		return false, fmt.Errorf("invalid ALTER CURRENT GRAPH TYPE statement")
	}
	action := strings.ToUpper(statement[1])
	if action == "DROP" {
		return true, nil
	}
	if action != "SET" && action != "ALTER" {
		return false, nil
	}
	requested, err := parseGraphTypeSpecification(statement[2], queryParams...)
	if err != nil {
		return false, graphTypeSyntaxErrorWithPosition(originalQuery, err)
	}
	if err := validateGraphTypeDeclarations(requested); err != nil {
		return false, err
	}
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	current := cloneGraphType(d.graphType)
	target := current
	if action == "SET" {
		target = requested
		if len(d.constraints) != 0 {
			// SET replaces the entire graph type and clears ordinary schema
			// constraints from the shared constraint catalog as well.
			return true, nil
		}
	} else {
		target = cloneGraphType(current)
		for _, element := range requested.Nodes {
			for index := range target.Nodes {
				if target.Nodes[index].Name == element.Name {
					target.Nodes[index] = preserveGraphTypeUniqueness(target.Nodes[index], element)
					target.Constraints = removeAlterableConstraintsForElement(target.Constraints, "NODE", element.Name)
					break
				}
			}
		}
		for _, element := range requested.Relationships {
			for index := range target.Relationships {
				if target.Relationships[index].Name == element.Name {
					target.Relationships[index] = preserveGraphTypeUniqueness(target.Relationships[index], element)
					target.Constraints = removeAlterableConstraintsForElement(target.Constraints, "RELATIONSHIP", element.Name)
					break
				}
			}
		}
	}
	return graphTypeConstraintsRemoved(current, target), nil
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

// GraphTypeRequiresNameManagement reports whether an ALTER CURRENT GRAPH TYPE
// SET, ADD, or ALTER statement introduces a label, relationship type, or
// property token that is not already present in this database. DROP never
// creates names. Parse errors fail closed by returning an error to callers.
func (d *DB) GraphTypeRequiresNameManagement(query string, queryParams ...cypher.Params) (bool, error) {
	originalQuery := query
	var err error
	query, err = stripGraphTypeComments(query)
	if err != nil {
		return false, err
	}
	statement := graphTypeStmtRE.FindStringSubmatch(query)
	if statement == nil {
		return false, fmt.Errorf("invalid ALTER CURRENT GRAPH TYPE statement")
	}
	if strings.EqualFold(statement[1], "DROP") {
		return false, nil
	}
	requested, err := parseGraphTypeSpecification(statement[2], queryParams...)
	if err != nil {
		return false, graphTypeSyntaxErrorWithPosition(originalQuery, err)
	}
	if err := validateGraphTypeDeclarations(requested); err != nil {
		return false, err
	}

	labels, relationshipTypes, properties := d.SchemaTokens()
	knownLabels := stringSet(labels)
	knownTypes := stringSet(relationshipTypes)
	knownProperties := stringSet(properties)
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	addElementNames := func(element graphTypeElement, relationship bool) {
		if relationship {
			knownTypes[element.Name] = true
			for _, label := range append(append([]string(nil), element.SourceLabels...), element.TargetLabels...) {
				knownLabels[label] = true
			}
		} else {
			knownLabels[element.Name] = true
			for _, label := range element.ImpliedLabels {
				knownLabels[label] = true
			}
		}
		for _, property := range element.Properties {
			knownProperties[property.Name] = true
		}
	}
	for _, element := range d.graphType.Nodes {
		addElementNames(element, false)
	}
	for _, element := range d.graphType.Relationships {
		addElementNames(element, true)
	}
	for _, constraint := range d.constraints {
		if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
			knownTypes[constraint.Label] = true
		} else {
			knownLabels[constraint.Label] = true
		}
		for _, property := range append(append([]string(nil), constraint.Properties...), constraint.Property) {
			if property != "" {
				knownProperties[property] = true
			}
		}
	}
	for _, index := range d.indexes {
		if index.RelationshipType != "" {
			knownTypes[index.RelationshipType] = true
		} else if index.Label != "" {
			knownLabels[index.Label] = true
		}
		for _, property := range append(append([]string(nil), index.Properties...), index.Property) {
			if property != "" {
				knownProperties[property] = true
			}
		}
	}
	for _, index := range d.fulltext {
		for _, label := range index.Labels {
			knownLabels[label] = true
		}
		for _, relationshipType := range index.RelationshipTypes {
			knownTypes[relationshipType] = true
		}
		for _, property := range index.Properties {
			knownProperties[property] = true
		}
	}
	for _, index := range d.vector {
		for _, label := range index.Labels {
			if label != "" {
				knownLabels[label] = true
			}
		}
		if index.Label != "" {
			knownLabels[index.Label] = true
		}
		for _, relationshipType := range index.RelationshipTypes {
			knownTypes[relationshipType] = true
		}
		if index.Property != "" {
			knownProperties[index.Property] = true
		}
	}

	for _, element := range requested.Nodes {
		if !knownLabels[element.Name] {
			return true, nil
		}
		for _, label := range element.ImpliedLabels {
			if !knownLabels[label] {
				return true, nil
			}
		}
		for _, property := range element.Properties {
			if !knownProperties[property.Name] {
				return true, nil
			}
		}
	}
	for _, element := range requested.Relationships {
		if !knownTypes[element.Name] {
			return true, nil
		}
		for _, label := range append(append([]string(nil), element.SourceLabels...), element.TargetLabels...) {
			if !knownLabels[label] {
				return true, nil
			}
		}
		for _, property := range element.Properties {
			if !knownProperties[property.Name] {
				return true, nil
			}
		}
	}
	for _, constraint := range requested.Constraints {
		if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
			if !knownTypes[constraint.Element] {
				return true, nil
			}
		} else if !knownLabels[constraint.Element] {
			return true, nil
		}
		for _, property := range constraint.Properties {
			if !knownProperties[property] {
				return true, nil
			}
		}
	}
	return false, nil
}

func stringSet(values []string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}

func validateGraphTypePropertyTypes(c graphTypeCatalog) error {
	for _, elements := range [][]graphTypeElement{c.Nodes, c.Relationships} {
		for _, element := range elements {
			for _, property := range element.Properties {
				if !validGraphTypeType(property.Type) {
					return fmt.Errorf("unsupported graph type property type %q", property.Type)
				}
				if graphTypeTypeIncludesAny(property.Type) && !property.Required && !property.Key {
					return fmt.Errorf("graph type property %q uses ANY and must be NOT NULL", property.Name)
				}
			}
		}
	}
	for _, constraint := range c.Constraints {
		if constraint.Type != "" && !validGraphTypeType(constraint.Type) {
			return fmt.Errorf("unsupported graph type constraint type %q", constraint.Type)
		}
		if graphTypeTypeIncludesAny(constraint.Type) {
			return fmt.Errorf("graph type property type constraints do not support ANY for %q", constraint.Element)
		}
	}
	return nil
}

// graphTypeSyntaxErrorWithPosition upgrades the local semantic validator's
// unknown-type diagnostic to the parser-shaped error Neo4j emits for an
// unrecognized graph-type property type. Keep the token list in parser order:
// clients and the direct-Bolt compatibility corpus observe this message.
func graphTypeSyntaxErrorWithPosition(source string, err error) error {
	if err == nil {
		return nil
	}
	match := regexp.MustCompile(`unsupported graph type (?:property|constraint) type "([^"]+)"`).FindStringSubmatch(err.Error())
	if match != nil {
		token := match[1]
		start := strings.Index(strings.ToUpper(source), strings.ToUpper(token))
		if start >= 0 {
			if strings.HasPrefix(strings.ToUpper(token), "LIST<") && strings.HasSuffix(token, ">") {
				innerType := strings.TrimSpace(token[len("LIST<") : len(token)-1])
				if !strings.HasSuffix(strings.ToUpper(innerType), " NOT NULL") {
					return graphTypeNullableListSyntaxError(source, start, token)
				}
			}
			expectedTypes := []string{
				"ANY", "ARRAY", "BOOL", "BOOLEAN", "DATE", "DURATION", "EDGE", "FLOAT", "FLOAT64", "INT", "INT64", "INTEGER", "INTEGER64", "LIST", "LOCAL", "MAP", "NODE", "NOTHING", "NULL", "PATH", "PATHS", "POINT", "RELATIONSHIP", "SIGNED", "STRING", "TIME", "TIMESTAMP", "UUID", "PROPERTY VALUE", "VARCHAR", "VECTOR", "VERTEX", "ZONED",
			}
			quotedTypes := make([]string, len(expectedTypes))
			for index, typ := range expectedTypes {
				quotedTypes[index] = "'" + typ + "'"
			}
			expected := strings.Join(quotedTypes[:len(quotedTypes)-1], ", ") + " or " + quotedTypes[len(quotedTypes)-1]
			return graphTypeExpectedSyntaxErrorWithTokenLength(source, start, len(token), expected)
		}
	}
	invalidDeclaration := regexp.MustCompile(`invalid graph type (?:relationship )?declaration ("(?:[^"\\]|\\.)*")`).FindStringSubmatch(err.Error())
	if invalidDeclaration != nil {
		declaration, unquoteErr := strconv.Unquote(invalidDeclaration[1])
		if unquoteErr == nil {
			declarationStart := strings.Index(source, declaration)
			if declarationStart >= 0 {
				isRelationship := strings.Contains(strings.ToLower(err.Error()), "relationship declaration")
				if isRelationship {
					if propertyMap := strings.Index(declaration, "{"); propertyMap >= 0 {
						return graphTypeExpectedSyntaxError(source, declarationStart+propertyMap, "'=' or 'IMPLIES'")
					}
					if relationshipEnd := strings.Index(declaration, "]"); relationshipEnd >= 0 {
						return graphTypeExpectedSyntaxError(source, declarationStart+relationshipEnd, "'=' or 'IMPLIES'")
					}
				} else {
					if propertyMap := strings.Index(declaration, "{"); propertyMap >= 0 {
						return graphTypeExpectedSyntaxError(source, declarationStart+propertyMap, "')', '=' or 'IMPLIES'")
					}
					if declarationEnd := strings.Index(source[declarationStart+len(declaration):], "}"); declarationEnd >= 0 {
						return graphTypeExpectedSyntaxError(source, declarationStart+len(declaration)+declarationEnd, "'-'")
					}
				}
			}
		}
	}
	return err
}

func graphTypeNullableListSyntaxError(source string, offset int, propertyType string) error {
	if offset < 0 || offset >= len(source) {
		return fmt.Errorf("invalid graph type syntax error offset %d", offset)
	}
	line := strings.Count(source[:offset], "\n") + 1
	lineStart := strings.LastIndex(source[:offset], "\n") + 1
	lineEnd := len(source)
	if nextLine := strings.IndexByte(source[offset:], '\n'); nextLine >= 0 {
		lineEnd = offset + nextLine
	}
	column := offset - lineStart + 1
	lineText := source[lineStart:lineEnd]
	message := fmt.Sprintf("Failed to create graph type constraint: Invalid property type `%s`. Lists cannot have nullable inner types. (line %d, column %d (offset: %d))\n\"%s\"\n%s^",
		propertyType, line, column, offset, lineText, strings.Repeat(" ", column))
	return fmt.Errorf("%s", message)
}

func graphTypeExpectedSyntaxError(source string, offset int, expected string) error {
	return graphTypeExpectedSyntaxErrorWithTokenLength(source, offset, 1, expected)
}

func graphTypeExpectedSyntaxErrorWithTokenLength(source string, offset, tokenLength int, expected string) error {
	start := offset
	if start < 0 || start >= len(source) {
		return fmt.Errorf("invalid graph type syntax error offset %d", offset)
	}
	end := min(len(source), start+tokenLength)
	line := strings.Count(source[:start], "\n") + 1
	lineStart := strings.LastIndex(source[:start], "\n") + 1
	lineEnd := len(source)
	if nextLine := strings.IndexByte(source[start:], '\n'); nextLine >= 0 {
		lineEnd = start + nextLine
	}
	column := start - lineStart + 1
	lineText := source[lineStart:lineEnd]
	message := fmt.Sprintf("Invalid input '%s': expected %s (line %d, column %d (offset: %d))\n\"%s\"\n%s^",
		source[start:end], expected, line, column, start, lineText, strings.Repeat(" ", column))
	return fmt.Errorf("%s", message)
}

func graphTypeTypeIncludesAny(typ string) bool {
	typ = normalizeGraphTypeName(typ)
	typ = strings.TrimSpace(strings.TrimSuffix(typ, " NOT NULL"))
	if typ == "ANY" {
		return true
	}
	for _, alternative := range splitGraphTypeUnion(typ) {
		if alternative != typ && graphTypeTypeIncludesAny(alternative) {
			return true
		}
	}
	return false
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

func validateGraphTypeDeclarations(c graphTypeCatalog) error {
	for _, element := range c.Nodes {
		if len(element.ImpliedLabels) == 0 && len(element.Properties) == 0 {
			return fmt.Errorf("node graph type :%s requires implied labels or a property map", element.Name)
		}
	}
	for _, element := range c.Relationships {
		if len(element.SourceLabels) == 0 && len(element.TargetLabels) == 0 && len(element.Properties) == 0 {
			return fmt.Errorf("relationship graph type :%s requires a typed endpoint or a property map", element.Name)
		}
	}
	return nil
}

func validGraphTypeType(typ string) bool {
	typ = normalizeGraphTypeName(typ)
	if typ == "" {
		return false
	}
	if alternatives := splitGraphTypeUnion(typ); len(alternatives) > 1 {
		nonNull := strings.HasSuffix(strings.TrimSpace(alternatives[0]), " NOT NULL")
		for _, alternative := range alternatives {
			if strings.HasSuffix(strings.TrimSpace(alternative), " NOT NULL") != nonNull {
				return false
			}
			if !validGraphTypeType(alternative) {
				return false
			}
		}
		return true
	}
	typ = strings.TrimSpace(strings.TrimSuffix(typ, " NOT NULL"))
	if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
		itemType := strings.TrimSpace(typ[len("LIST<") : len(typ)-1])
		alternatives := splitGraphTypeUnion(itemType)
		if len(alternatives) == 0 {
			alternatives = []string{itemType}
		}
		for _, alternative := range alternatives {
			if !strings.HasSuffix(alternative, " NOT NULL") {
				return false
			}
			item := strings.TrimSpace(strings.TrimSuffix(alternative, " NOT NULL"))
			switch item {
			case "BOOLEAN", "STRING", "INTEGER", "FLOAT", "DATE", "LOCAL TIME", "ZONED TIME", "LOCAL DATETIME", "ZONED DATETIME", "DURATION", "POINT", "UUID":
			default:
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(typ, "VECTOR<") {
		match := graphTypeVectorTypeRE.FindStringSubmatch(typ)
		if match == nil {
			return false
		}
		dimension := 0
		if _, err := fmt.Sscanf(match[2], "%d", &dimension); err != nil {
			return false
		}
		return dimension > 0 && dimension <= 4096
	}
	switch typ {
	case "BOOLEAN", "STRING", "INTEGER", "FLOAT", "DATE", "LOCAL TIME", "ZONED TIME", "LOCAL DATETIME", "ZONED DATETIME", "DURATION", "POINT", "UUID", "ANY":
		return true
	default:
		return false
	}
}

func splitGraphTypeItems(spec string) []string {
	var parts []string
	start, parens, braces, brackets := 0, 0, 0, 0
	quote := rune(0)
	escapedBacktick := false
	for i, r := range spec {
		if quote != 0 {
			if escapedBacktick {
				escapedBacktick = false
				continue
			}
			if quote == '`' && r == '`' && i+1 < len(spec) && spec[i+1] == '`' {
				escapedBacktick = true
				continue
			}
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\'', '"', '`':
			quote = r
		case '(':
			parens++
		case ')':
			parens--
		case '{':
			braces++
		case '}':
			braces--
		case '[':
			brackets++
		case ']':
			brackets--
		case ',':
			if parens == 0 && braces == 0 && brackets == 0 {
				parts = append(parts, strings.TrimSpace(spec[start:i]))
				start = i + 1
			}
		}
	}
	if start < len(spec) {
		parts = append(parts, strings.TrimSpace(spec[start:]))
	}
	return parts
}

func parseGraphTypeNode(part string) (graphTypeElement, bool) {
	part = stripGraphTypeRequirements(part)
	m := graphTypeNodeRE.FindStringSubmatch(part)
	if m == nil || strings.TrimSpace(m[3]) != "" {
		return graphTypeElement{}, false
	}
	properties, valid := parseGraphTypeProperties(m[2], "NODE")
	if !valid {
		return graphTypeElement{}, false
	}
	element := graphTypeElement{Name: normalizeGraphTypeIdentifier(m[1]), Properties: properties}
	if alias := graphTypeNodeAliasRE.FindStringSubmatch(part); alias != nil {
		element.Alias = normalizeGraphTypeIdentifier(alias[1])
	}
	if remainder := impliedTypeRemainder(m[2]); remainder != "" {
		if brace := firstUnquotedGraphTypeByte(remainder, '{'); brace >= 0 {
			remainder = remainder[:brace]
		}
		labels, valid := parseGraphTypeImpliedLabels(remainder)
		if !valid {
			return graphTypeElement{}, false
		}
		element.ImpliedLabels = appendUniqueNames(element.ImpliedLabels, labels...)
	}
	return element, true
}

// graphTypeNodeHasImplication validates the required connector after the
// identifying label for top-level node element declarations. Endpoint node
// patterns in relationship declarations intentionally use parseGraphTypeNode
// without this requirement: Neo4j's relationship grammar uses those patterns
// as label references rather than complete node element declarations.
func graphTypeNodeHasImplication(part string) bool {
	part = stripGraphTypeRequirements(part)
	match := graphTypeNodeRE.FindStringSubmatch(part)
	if match == nil {
		return false
	}
	index, _ := graphTypeImplicationOffset(match[2])
	return index >= 0
}

func parseGraphTypeImpliedLabels(source string) ([]string, bool) {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, true
	}
	parts := splitGraphTypeImpliedLabels(source)
	labels := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		// The graph-type grammar permits each implied label to be introduced
		// independently with either `IS` or `:` (for example,
		// `=> IS Resident&:Employee`). Normalize those spelling variants,
		// but do not silently discard an empty or malformed list member.
		if len(part) >= 2 && strings.EqualFold(part[:2], "IS") && (len(part) == 2 || isGraphTypeWhitespace(part[2])) {
			part = strings.TrimSpace(part[2:])
		}
		if strings.HasPrefix(part, ":") {
			part = strings.TrimSpace(part[1:])
		}
		if part == "" || !graphTypeBareIdentifierRE.MatchString(part) {
			return nil, false
		}
		labels = append(labels, normalizeGraphTypeIdentifier(part))
	}
	return labels, true
}

func isGraphTypeWhitespace(char byte) bool {
	switch char {
	case ' ', '\t', '\n', '\r':
		return true
	default:
		return false
	}
}

// splitGraphTypeImpliedLabels splits the `&`-joined implied-label list while
// preserving ampersands inside escaped backtick identifiers.
func splitGraphTypeImpliedLabels(source string) []string {
	var labels []string
	start := 0
	quoted := false
	for index := 0; index < len(source); index++ {
		if source[index] == '`' {
			if quoted && index+1 < len(source) && source[index+1] == '`' {
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		if source[index] == '&' && !quoted {
			labels = append(labels, strings.TrimSpace(source[start:index]))
			start = index + 1
		}
	}
	labels = append(labels, strings.TrimSpace(source[start:]))
	return labels
}

func parseGraphTypeRelationship(part string) (graphTypeElement, bool) {
	declaration := stripGraphTypeRequirements(part)
	m := graphTypeRelRE.FindStringSubmatch(declaration)
	if m == nil {
		return graphTypeElement{}, false
	}
	implicationIndex, _ := graphTypeImplicationOffset(m[2])
	if implicationIndex < 0 {
		return graphTypeElement{}, false
	}
	properties, valid := parseGraphTypeProperties(m[2], "RELATIONSHIP")
	if !valid {
		return graphTypeElement{}, false
	}
	element := graphTypeElement{Name: normalizeGraphTypeIdentifier(m[1]), Properties: properties}
	if alias := graphTypeRelAliasRE.FindStringSubmatch(declaration); alias != nil {
		element.Alias = normalizeGraphTypeIdentifier(alias[1])
	}
	if remainder := impliedTypeRemainder(m[2]); remainder != "" {
		element.Properties, valid = parseGraphTypeProperties(remainder, "RELATIONSHIP")
		if !valid {
			return graphTypeElement{}, false
		}
	}
	if indexes := graphTypeRelRE.FindStringIndex(declaration); indexes != nil {
		sourceLabels, sourceAlias, sourceOK := parseGraphTypeNodeEndpoint(declaration[:indexes[0]])
		target := strings.TrimSpace(declaration[indexes[1]:])
		if !strings.HasPrefix(target, "->") {
			return graphTypeElement{}, false
		}
		targetLabels, targetAlias, targetOK := parseGraphTypeNodeEndpoint(strings.TrimSpace(strings.TrimPrefix(target, "->")))
		if !sourceOK || !targetOK {
			return graphTypeElement{}, false
		}
		element.SourceLabels = sourceLabels
		element.TargetLabels = targetLabels
		element.SourceAlias = sourceAlias
		element.TargetAlias = targetAlias
	}
	return element, true
}

func parseGraphTypeNodeEndpoint(pattern string) ([]string, string, bool) {
	if element, ok := parseGraphTypeNode(pattern); ok {
		return appendUniqueNames([]string{element.Name}, element.ImpliedLabels...), "", true
	}
	if alias := graphTypeBareNodeAliasRE.FindStringSubmatch(pattern); alias != nil {
		return nil, normalizeGraphTypeIdentifier(alias[1]), true
	}
	return nil, "", graphTypeBareNodeRE.MatchString(pattern)
}

// resolveGraphTypeEndpointAliases expands relationship endpoint references
// such as (person)-[:KNOWS]->(city) to the labels required by the referenced
// node element types. Endpoint aliases are scoped to one graph type
// specification and are resolved before the catalog is validated or stored.
func resolveGraphTypeEndpointAliases(catalog *graphTypeCatalog) error {
	aliases := make(map[string]graphTypeElement, len(catalog.Nodes))
	seenAliases := make(map[string]bool, len(catalog.Nodes)+len(catalog.Relationships))
	for _, node := range catalog.Nodes {
		if node.Alias == "" {
			continue
		}
		key := node.Alias
		if seenAliases[key] {
			return fmt.Errorf("graph type element alias %q is not unique", node.Alias)
		}
		seenAliases[key] = true
		aliases[key] = node
	}
	for index := range catalog.Relationships {
		relationship := &catalog.Relationships[index]
		if relationship.Alias != "" {
			key := relationship.Alias
			if seenAliases[key] {
				return fmt.Errorf("graph type element alias %q is not unique", relationship.Alias)
			}
			seenAliases[key] = true
		}
		for _, endpoint := range []struct {
			alias  string
			labels *[]string
			which  string
		}{{relationship.SourceAlias, &relationship.SourceLabels, "source"}, {relationship.TargetAlias, &relationship.TargetLabels, "target"}} {
			if endpoint.alias == "" {
				continue
			}
			node, exists := aliases[endpoint.alias]
			if !exists {
				return fmt.Errorf("graph type relationship :%s %s endpoint references unknown node element alias %q", relationship.Name, endpoint.which, endpoint.alias)
			}
			*endpoint.labels = appendUniqueNames(*endpoint.labels, node.Name)
			*endpoint.labels = appendUniqueNames(*endpoint.labels, node.ImpliedLabels...)
		}
		relationship.SourceAlias = ""
		relationship.TargetAlias = ""
	}
	return nil
}

func stripGraphTypeRequirements(part string) string {
	if index := graphTypeRequirementsRE.FindStringIndex(part); index != nil {
		return strings.TrimSpace(part[:index[0]])
	}
	return part
}

func impliedTypeRemainder(body string) string {
	index, width := graphTypeImplicationOffset(body)
	if index < 0 {
		return ""
	}
	return strings.TrimSpace(body[index+width:])
}

// graphTypeImplicationOffset finds an implication operator outside quoted
// identifiers and property maps, so token-like text in a property name cannot
// change the structure of a graph type declaration.
func graphTypeImplicationOffset(source string) (int, int) {
	quoted := false
	propertyDepth := 0
	for index := 0; index < len(source); index++ {
		if source[index] == '`' {
			if quoted && index+1 < len(source) && source[index+1] == '`' {
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		switch source[index] {
		case '{':
			propertyDepth++
			continue
		case '}':
			if propertyDepth > 0 {
				propertyDepth--
			}
			continue
		}
		if propertyDepth != 0 {
			continue
		}
		if source[index] == '=' && index+1 < len(source) && source[index+1] == '>' {
			return index, 2
		}
		const keyword = "IMPLIES"
		if index+len(keyword) <= len(source) && strings.EqualFold(source[index:index+len(keyword)], keyword) &&
			(index == 0 || !isGraphTypeIdentifierByte(source[index-1])) &&
			(index+len(keyword) == len(source) || !isGraphTypeIdentifierByte(source[index+len(keyword)])) {
			return index, len(keyword)
		}
	}
	return -1, 0
}

func isGraphTypeIdentifierByte(value byte) bool {
	return value >= 0x80 || value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9' || value == '_'
}

func firstUnquotedGraphTypeByte(source string, target byte) int {
	quoted := false
	for index := 0; index < len(source); index++ {
		if source[index] == '`' {
			if quoted && index+1 < len(source) && source[index+1] == '`' {
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		if source[index] == target && !quoted {
			return index
		}
	}
	return -1
}

func parseGraphTypeConstraint(part string, queryParams ...cypher.Params) (*graphTypeConstraint, error) {
	var params cypher.Params
	if len(queryParams) > 0 {
		params = queryParams[0]
	}
	m := graphTypeConstraintRE.FindStringSubmatch(part)
	if m == nil {
		return nil, nil
	}
	entityType, element := "NODE", ""
	patternAlias := ""
	if graphTypeRelPatternRE.MatchString(m[1]) {
		entityType = "RELATIONSHIP"
		rel := graphTypeRelRE.FindStringSubmatch(m[1])
		if rel != nil {
			element = normalizeGraphTypeIdentifier(rel[1])
		}
		if alias := graphTypeRelAliasRE.FindStringSubmatch(m[1]); alias != nil {
			patternAlias = normalizeGraphTypeIdentifier(alias[1])
		}
	} else if node := graphTypeNodeRE.FindStringSubmatch(m[1]); node != nil {
		element = normalizeGraphTypeIdentifier(node[1])
		if alias := graphTypeNodeAliasRE.FindStringSubmatch(m[1]); alias != nil {
			patternAlias = normalizeGraphTypeIdentifier(alias[1])
		}
	}
	properties := []string{}
	for _, prop := range graphTypePropertyAliasRE.FindAllStringSubmatch(m[2], -1) {
		if patternAlias == "" || patternAlias != normalizeGraphTypeIdentifier(prop[1]) {
			return nil, nil
		}
		properties = append(properties, normalizeGraphTypeIdentifier(prop[2]))
	}
	if element == "" || len(properties) == 0 {
		return nil, nil
	}
	name := ""
	if named := graphTypeConstraintIdentRE.FindStringSubmatch(part); named != nil && !strings.EqualFold(named[1], "FOR") {
		name = normalizeGraphTypeIdentifier(named[1])
	}
	requirement := strings.TrimSpace(m[2])
	upper := strings.ToUpper(requirement)
	constraint := &graphTypeConstraint{Name: name, EntityType: entityType, Element: element, Properties: properties}
	baseRequirement, options, err := parseGraphTypeOptionsSuffix(requirement, params)
	if err != nil {
		return nil, err
	}
	upper = strings.ToUpper(baseRequirement)
	if graphTypeConstraintQualifierMismatch(upper, entityType) {
		return nil, nil
	}
	constraint.Options = options
	switch {
	case strings.Contains(upper, " IS NODE KEY"), strings.Contains(upper, " IS REL KEY"), strings.Contains(upper, " IS RELATIONSHIP KEY"), strings.HasSuffix(upper, " IS KEY"):
		constraint.Key, constraint.Required = true, true
	case strings.Contains(upper, " IS NODE UNIQUE"), strings.Contains(upper, " IS REL UNIQUE"), strings.Contains(upper, " IS RELATIONSHIP UNIQUE"), strings.HasSuffix(upper, " IS UNIQUE"):
		constraint.Unique = true
	default:
		if typed := graphTypeConstraintTypeRE.FindStringSubmatch(baseRequirement); typed != nil {
			constraint.Type = normalizeGraphTypeName(typed[1])
			if graphTypeTypeIsNonNull(constraint.Type) {
				constraint.Required = true
				if len(splitGraphTypeUnion(constraint.Type)) == 1 {
					constraint.Type = strings.TrimSpace(strings.TrimSuffix(constraint.Type, " NOT NULL"))
				}
			}
		} else if strings.HasSuffix(upper, " IS NOT NULL") || strings.HasSuffix(upper, " NOT NULL") {
			constraint.Required = true
		} else {
			return nil, nil
		}
	}
	return constraint, nil
}

func graphTypeConstraintQualifierMismatch(requirement, entityType string) bool {
	for _, suffix := range []string{"IS NODE KEY", "IS NODE UNIQUE"} {
		if strings.HasSuffix(requirement, suffix) {
			return !strings.EqualFold(entityType, "NODE")
		}
	}
	for _, suffix := range []string{"IS REL KEY", "IS RELATIONSHIP KEY", "IS REL UNIQUE", "IS RELATIONSHIP UNIQUE"} {
		if strings.HasSuffix(requirement, suffix) {
			return !strings.EqualFold(entityType, "RELATIONSHIP")
		}
	}
	return false
}

func appendElementRequirements(c *graphTypeCatalog, entityType, element, part string, params cypher.Params) error {
	for _, m := range graphTypeRequireRE.FindAllStringSubmatch(part, -1) {
		alias := graphTypeDeclarationAlias(part, entityType)
		if alias == "" {
			return fmt.Errorf("graph type REQUIRE on %s :%s requires a declared element variable", strings.ToLower(entityType), element)
		}
		for _, reference := range graphTypeRequirementReferences(part) {
			if alias != reference {
				return fmt.Errorf("graph type REQUIRE variable %q does not match declared variable %q", reference, alias)
			}
		}
		props := []string{}
		for _, reference := range splitGraphTypeCommaList(m[1]) {
			if property := graphTypeRequirementProperty(reference); property != "" {
				props = append(props, property)
			}
		}
		if len(props) != 0 {
			var options map[string]any
			if m[3] != "" {
				_, parsed, err := parseGraphTypeOptionsSuffix(" OPTIONS "+m[3], params)
				if err != nil {
					return fmt.Errorf("graph type constraint options: %w", err)
				}
				options = parsed
			}
			c.Constraints = append(c.Constraints, graphTypeConstraint{
				EntityType: entityType,
				Element:    element,
				Properties: props,
				Key:        strings.EqualFold(m[2], "KEY"),
				Unique:     strings.EqualFold(m[2], "UNIQUE"),
				Options:    options,
			})
		}
	}
	return nil
}

func parseGraphTypeOptionsSuffix(source string, params cypher.Params) (string, map[string]any, error) {
	match := graphTypeOptionsRE.FindStringSubmatchIndex(source)
	if match == nil {
		return strings.TrimSpace(source), nil, nil
	}
	optionExpr := strings.TrimSpace(source[match[2]:match[3]])
	query, err := cypher.Parse("RETURN " + optionExpr)
	if err != nil {
		return "", nil, fmt.Errorf("invalid OPTIONS expression: %w", err)
	}
	result, err := cypher.ExecParams(graph.New(), query, params)
	if err != nil {
		return "", nil, fmt.Errorf("evaluate OPTIONS expression: %w", err)
	}
	if result == nil || len(result.Rows) != 1 || len(result.Rows[0]) != 1 {
		return "", nil, fmt.Errorf("OPTIONS must evaluate to a map")
	}
	options, ok := result.Rows[0][0].(map[string]any)
	if !ok || options == nil {
		return "", nil, fmt.Errorf("OPTIONS must evaluate to a non-null map")
	}
	for key, value := range options {
		switch strings.ToLower(key) {
		case "indexprovider":
			provider, ok := value.(string)
			if !ok || !strings.EqualFold(provider, "range-1.0") {
				return "", nil, fmt.Errorf("graph type constraints support only the range-1.0 index provider")
			}
			options[key] = "range-1.0"
		case "indexconfig":
			config, ok := value.(map[string]any)
			if !ok || config == nil || len(config) != 0 {
				return "", nil, fmt.Errorf("graph type range constraints support only an empty indexConfig map")
			}
		default:
			return "", nil, fmt.Errorf("unsupported graph type constraint option %q", key)
		}
	}
	return strings.TrimSpace(source[:match[0]]), options, nil
}

func graphTypeDeclarationAlias(part, entityType string) string {
	var match []string
	if strings.EqualFold(entityType, "RELATIONSHIP") {
		match = graphTypeRelAliasRE.FindStringSubmatch(part)
	} else {
		match = graphTypeNodeAliasRE.FindStringSubmatch(part)
	}
	if len(match) < 2 {
		return ""
	}
	return normalizeGraphTypeIdentifier(match[1])
}

func graphTypeRequirementReferences(part string) []string {
	var references []string
	for _, match := range graphTypePropertyAliasRE.FindAllStringSubmatch(part, -1) {
		references = append(references, normalizeGraphTypeIdentifier(match[1]))
	}
	return references
}

func graphTypeRequirementProperty(reference string) string {
	reference = strings.TrimSpace(reference)
	// graphTypeRequireRE captures the first property without its variable, then
	// captures each remaining property as alias.property. Prefer a full-string
	// match so dots inside a quoted property cannot be mistaken for that alias
	// separator.
	if graphTypeBareIdentifierRE.MatchString(reference) {
		return normalizeGraphTypeIdentifier(reference)
	}
	if property := graphTypeAliasPropertyRE.FindStringSubmatch(reference); property != nil {
		return normalizeGraphTypeIdentifier(property[1])
	}
	return ""
}

func graphTypeRequirementPropertyName(reference string) string {
	reference = strings.TrimSpace(reference)
	separator := lastUnquotedGraphTypeByte(reference, '.')
	if separator >= 0 {
		reference = strings.TrimSpace(reference[separator+1:])
	}
	return normalizeGraphTypeIdentifier(reference)
}

func lastUnquotedGraphTypeByte(source string, target byte) int {
	quoted := false
	last := -1
	for index := 0; index < len(source); index++ {
		if source[index] == '`' {
			if quoted && index+1 < len(source) && source[index+1] == '`' {
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		if source[index] == target && !quoted {
			last = index
		}
	}
	return last
}

func splitGraphTypeCommaList(source string) []string {
	var parts []string
	start := 0
	quoted := false
	for index := 0; index < len(source); index++ {
		if source[index] == '`' {
			if quoted && index+1 < len(source) && source[index+1] == '`' {
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		if source[index] == ',' && !quoted {
			parts = append(parts, strings.TrimSpace(source[start:index]))
			start = index + 1
		}
	}
	parts = append(parts, strings.TrimSpace(source[start:]))
	return parts
}

func appendGraphTypeElement(elements []graphTypeElement, element graphTypeElement) []graphTypeElement {
	for i := range elements {
		if elements[i].Name != element.Name {
			continue
		}
		elements[i].ImpliedLabels = appendUniqueNames(elements[i].ImpliedLabels, element.ImpliedLabels...)
		elements[i].SourceLabels = appendUniqueNames(elements[i].SourceLabels, element.SourceLabels...)
		elements[i].TargetLabels = appendUniqueNames(elements[i].TargetLabels, element.TargetLabels...)
		for _, property := range element.Properties {
			found := false
			for j := range elements[i].Properties {
				if elements[i].Properties[j].Name == property.Name {
					elements[i].Properties[j] = property
					found = true
					break
				}
			}
			if !found {
				elements[i].Properties = append(elements[i].Properties, property)
			}
		}
		return elements
	}
	return append(elements, element)
}

func appendUniqueNames(names []string, values ...string) []string {
	for _, value := range values {
		found := false
		for _, name := range names {
			if name == value {
				found = true
				break
			}
		}
		if !found && value != "" {
			names = append(names, value)
		}
	}
	return names
}

func parseGraphTypeProperties(body, entityType string) ([]graphTypeProperty, bool) {
	open, close := strings.Index(body, "{"), strings.LastIndex(body, "}")
	if open < 0 && close < 0 {
		return nil, true
	}
	if open < 0 || close <= open || strings.TrimSpace(body[close+1:]) != "" {
		return nil, false
	}
	body = body[open+1 : close]
	var out []graphTypeProperty
	seen := make(map[string]struct{})
	for _, part := range splitGraphTypeItems(body) {
		if strings.TrimSpace(part) == "" {
			return nil, false
		}
		match := graphTypePropRE.FindStringSubmatch(part)
		if match == nil {
			return nil, false
		}
		name := normalizeGraphTypeIdentifier(match[1])
		if _, duplicate := seen[name]; duplicate {
			return nil, false
		}
		seen[name] = struct{}{}
		typeName := strings.TrimSpace(match[2])
		upper := strings.ToUpper(typeName)
		property := graphTypeProperty{Name: name}
		suffixes := []struct {
			text                  string
			key, unique, required bool
		}{
			{" IS KEY", true, false, true},
			{" IS UNIQUE", false, true, false},
			{" NOT NULL", false, false, true},
			{"!", false, false, true},
		}
		if strings.EqualFold(entityType, "NODE") {
			suffixes = append(suffixes, struct {
				text                  string
				key, unique, required bool
			}{" IS NODE KEY", true, false, true}, struct {
				text                  string
				key, unique, required bool
			}{" IS NODE UNIQUE", false, true, false})
		} else {
			suffixes = append(suffixes, struct {
				text                  string
				key, unique, required bool
			}{" IS REL KEY", true, false, true}, struct {
				text                  string
				key, unique, required bool
			}{" IS RELATIONSHIP KEY", true, false, true}, struct {
				text                  string
				key, unique, required bool
			}{" IS REL UNIQUE", false, true, false}, struct {
				text                  string
				key, unique, required bool
			}{" IS RELATIONSHIP UNIQUE", false, true, false})
		}
		for _, suffix := range suffixes {
			if (suffix.text == " NOT NULL" || suffix.text == "!") && len(splitGraphTypeUnion(normalizeGraphTypeName(typeName))) > 1 {
				continue // preserve per-member nullability on a closed union
			}
			if strings.HasSuffix(upper, suffix.text) {
				typeName = strings.TrimSpace(typeName[:len(typeName)-len(suffix.text)])
				property.Key, property.Unique, property.Required = suffix.key, suffix.unique, suffix.required
				break
			}
		}
		property.Type = normalizeGraphTypeName(typeName)
		if graphTypeTypeIsNonNull(property.Type) {
			property.Required = true
			if len(splitGraphTypeUnion(property.Type)) == 1 {
				property.Type = strings.TrimSpace(strings.TrimSuffix(property.Type, " NOT NULL"))
			}
		}
		out = append(out, property)
	}
	return out, true
}

func (d *DB) queryGraphTypeStatement(src string, params cypher.Params) (*cypher.Result, bool, error) {
	originalSource := src
	trimmed, commentErr := stripGraphTypeComments(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(src), ";")))
	trimmed = strings.TrimSpace(trimmed)
	if commentErr != nil {
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE") || strings.HasPrefix(upper, "ALTER CURRENT GRAPH TYPE") {
			return &cypher.Result{}, true, commentErr
		}
		return nil, false, nil
	}
	version := ""
	if configured, ok := params[cypher.CypherVersionParam].(string); ok && configured != "" {
		version = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(configured)), "CYPHER ")
	}
	if prefix := graphTypeCypherPrefixRE.FindStringSubmatchIndex(trimmed); prefix != nil {
		version = trimmed[prefix[2]:prefix[3]]
		trimmed = strings.TrimSpace(trimmed[prefix[1]:])
		src = trimmed
		withVersion := make(cypher.Params, len(params)+1)
		for key, value := range params {
			withVersion[key] = value
		}
		withVersion[cypher.CypherVersionParam] = version
		params = withVersion
	}
	planMode := ""
	if prefix := graphTypeExplainPrefixRE.FindStringSubmatchIndex(trimmed); prefix != nil {
		planMode = strings.ToUpper(trimmed[prefix[2]:prefix[3]])
		trimmed = strings.TrimSpace(trimmed[prefix[1]:])
		src = trimmed
		// Neo4j accepts both PROFILE CYPHER 25 ... and CYPHER 25 PROFILE ...;
		// the outer CYPHER prefix was already consumed above, so consume the
		// version prefix here as well for the other ordering.
		if versionPrefix := graphTypeCypherPrefixRE.FindStringSubmatchIndex(trimmed); versionPrefix != nil {
			version = trimmed[versionPrefix[2]:versionPrefix[3]]
			trimmed = strings.TrimSpace(trimmed[versionPrefix[1]:])
			src = trimmed
			withVersion := make(cypher.Params, len(params)+1)
			for key, value := range params {
				withVersion[key] = value
			}
			withVersion[cypher.CypherVersionParam] = version
			params = withVersion
		}
	}
	upper := strings.ToUpper(trimmed)
	isGraphTypeCommand := strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE") || strings.HasPrefix(upper, "ALTER CURRENT GRAPH TYPE")
	if isGraphTypeCommand && version != "" && version != "25" {
		return &cypher.Result{}, true, fmt.Errorf("cypher: graph type commands are only available in Cypher 25")
	}
	if planMode != "" && strings.HasPrefix(upper, "ALTER CURRENT GRAPH TYPE") {
		if planMode == "EXPLAIN" {
			plan, err := graphTypeAdministrationPlan(trimmed, params)
			if err != nil {
				return &cypher.Result{}, true, err
			}
			return &cypher.Result{Plan: plan}, true, nil
		}
		plan, err := graphTypeAdministrationPlan(trimmed, params)
		if err != nil {
			return &cypher.Result{}, true, err
		}
		started := time.Now()
		result, handled, err := d.queryGraphTypeStatement(trimmed, params)
		if !handled || err != nil {
			return result, handled, err
		}
		profile := make(map[string]any, len(plan)+3)
		for key, value := range plan {
			profile[key] = value
		}
		profile["rows"] = int64(0)
		profile["time"] = time.Since(started).Microseconds()
		// Graph-type DDL validates the current graph, but this statement path
		// does not expose measured per-record reads. Omit dbHits instead of
		// manufacturing an operator counter.
		result.Profile = profile
		return result, true, nil
	}
	if planMode != "" && strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE") {
		asGraph := strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE AS GRAPH")
		if !strings.EqualFold(trimmed, "SHOW CURRENT GRAPH TYPE") && !strings.EqualFold(trimmed, "SHOW CURRENT GRAPH TYPE AS GRAPH") {
			if where := graphTypeImplicitWhereOffset(trimmed); where >= 0 {
				showSource, handled, err := d.queryGraphTypeStatement(trimmed[:where], params)
				if !handled || err != nil {
					return showSource, handled, err
				}
				rest := graphTypeDefaultWhereContinuation(showSource, trimmed, where)
				sourceElapsedMicros := int64(0)
				result, continued, err := showGeneralCypherPipelineWithExecutorMode(rest, showSource, func(query string, values cypher.Params, rows []map[string]any, declared []string) (*cypher.Result, error) {
					return d.queryParamsWithInitialVariables(query, values, rows, declared)
				}, planMode, params)
				if err != nil {
					return result, true, err
				}
				if !continued {
					return &cypher.Result{}, true, fmt.Errorf("unsupported clause after SHOW CURRENT GRAPH TYPE WHERE")
				}
				if planMode == "EXPLAIN" && result.Plan != nil {
					if !attachGraphTypeShowSource(result.Plan, asGraph, false, showSource.RowCount(), 0) {
						return &cypher.Result{}, true, fmt.Errorf("cypher: unable to attach SHOW source to continuation plan")
					}
				} else if planMode == "PROFILE" && result.Profile != nil {
					if !attachGraphTypeShowSource(result.Profile, asGraph, true, showSource.RowCount(), sourceElapsedMicros) {
						return &cypher.Result{}, true, fmt.Errorf("cypher: unable to attach SHOW source to continuation profile")
					}
				}
				return result, true, nil
			}
			showTail := graphTypeCypherTailOffset(trimmed)
			if showTail < 0 {
				return &cypher.Result{}, true, fmt.Errorf("cypher: invalid SHOW CURRENT GRAPH TYPE continuation")
			}
			yield := strings.Index(strings.ToUpper(trimmed[:showTail]), " YIELD ")
			yieldBodyStart := 0
			whereOffset := -1
			if yield >= 0 {
				yieldBodyStart = yield + len(" YIELD ")
				whereOffset = graphTypeTopLevelWordOffset(trimmed, yieldBodyStart, showTail, "WHERE")
			}
			sourceEnd := showTail
			if whereOffset >= 0 {
				sourceEnd = whereOffset
			}
			sourceStarted := time.Now()
			showSource, handled, err := d.queryGraphTypeStatement(trimmed[:sourceEnd], params)
			sourceElapsedMicros := time.Since(sourceStarted).Microseconds()
			if !handled || err != nil {
				return showSource, handled, err
			}
			rest := strings.TrimSpace(trimmed[yieldBodyStart:])
			if yield < 0 {
				rest = graphTypeDefaultWhereContinuation(showSource, trimmed, showTail)
			} else if whereOffset >= 0 {
				rest = strings.Join(showSource.Columns, ", ") + " " + strings.TrimSpace(trimmed[whereOffset:])
			} else if strings.HasPrefix(rest, "*") {
				rest = strings.Join(showSource.Columns, ", ") + rest[1:]
			}
			result, continued, err := showGeneralCypherPipelineWithExecutorMode(rest, showSource, func(query string, values cypher.Params, rows []map[string]any, declared []string) (*cypher.Result, error) {
				return d.queryParamsWithInitialVariables(query, values, rows, declared)
			}, planMode, params)
			if err != nil {
				return result, true, err
			}
			if !continued {
				return &cypher.Result{}, true, fmt.Errorf("unsupported clause after SHOW CURRENT GRAPH TYPE YIELD")
			}
			if planMode == "EXPLAIN" && result.Plan != nil {
				if !attachGraphTypeShowSource(result.Plan, asGraph, false, showSource.RowCount(), 0) {
					return &cypher.Result{}, true, fmt.Errorf("cypher: unable to attach SHOW source to continuation plan")
				}
			} else if planMode == "PROFILE" && result.Profile != nil {
				if !attachGraphTypeShowSource(result.Profile, asGraph, true, showSource.RowCount(), sourceElapsedMicros) {
					return &cypher.Result{}, true, fmt.Errorf("cypher: unable to attach SHOW source to continuation profile")
				}
			}
			return result, true, nil
		}
		plan := graphTypeShowPlan(asGraph)
		if planMode == "EXPLAIN" {
			return &cypher.Result{Plan: plan}, true, nil
		}
		started := time.Now()
		result, handled, err := d.queryGraphTypeStatement(trimmed, params)
		if !handled || err != nil {
			return result, handled, err
		}
		result.Profile = graphTypeShowProfile(plan, int64(result.RowCount()), time.Since(started).Microseconds())
		return result, true, nil
	}
	if tail := graphTypeCypherTailOffset(trimmed); tail >= 0 {
		showSource, handled, err := d.queryGraphTypeStatement(trimmed[:tail], params)
		if !handled || err != nil {
			return showSource, handled, err
		}
		yield := strings.Index(strings.ToUpper(trimmed[:tail]), " YIELD ")
		if yield < 0 {
			rest := graphTypeDefaultWhereContinuation(showSource, trimmed, tail)
			result, continued, err := showGeneralCypherPipelineWithExecutor(rest, showSource, func(query string, values cypher.Params, rows []map[string]any, declared []string) (*cypher.Result, error) {
				return d.queryParamsWithInitialVariables(query, values, rows, declared)
			}, params)
			if err != nil {
				return result, true, err
			}
			if !continued {
				return &cypher.Result{}, true, fmt.Errorf("unsupported clause after SHOW CURRENT GRAPH TYPE WHERE")
			}
			return result, true, nil
		}
		yieldBodyStart := yield + len(" YIELD ")
		if graphTypeTopLevelWordOffset(trimmed, yieldBodyStart, tail, "WHERE") >= 0 {
			rest := strings.Join(showSource.Columns, ", ") + " " + strings.TrimSpace(trimmed[tail:])
			result, continued, err := showGeneralCypherPipelineWithExecutor(rest, showSource, func(query string, values cypher.Params, rows []map[string]any, declared []string) (*cypher.Result, error) {
				return d.queryParamsWithInitialVariables(query, values, rows, declared)
			}, params)
			if err != nil {
				return result, true, err
			}
			if !continued {
				return &cypher.Result{}, true, fmt.Errorf("unsupported clause after SHOW CURRENT GRAPH TYPE YIELD")
			}
			return result, true, nil
		}
		rest := strings.TrimSpace(trimmed[yieldBodyStart:])
		if strings.HasPrefix(rest, "*") {
			rest = strings.Join(showSource.Columns, ", ") + rest[1:]
		}
		result, continued, err := showGeneralCypherPipelineWithExecutor(rest, showSource, func(query string, values cypher.Params, rows []map[string]any, declared []string) (*cypher.Result, error) {
			return d.queryParamsWithInitialVariables(query, values, rows, declared)
		}, params)
		if err != nil {
			return result, true, err
		}
		if !continued {
			return &cypher.Result{}, true, fmt.Errorf("unsupported clause after SHOW CURRENT GRAPH TYPE YIELD")
		}
		return result, true, nil
	}
	const asGraphPrefix = "SHOW CURRENT GRAPH TYPE AS GRAPH"
	if strings.EqualFold(trimmed, asGraphPrefix) || strings.HasPrefix(strings.ToUpper(trimmed), asGraphPrefix+" YIELD ") || strings.HasPrefix(strings.ToUpper(trimmed), asGraphPrefix+" WHERE ") {
		d.constraintsMu.RLock()
		nodes, relationships := graphTypeVirtualValues(d.graphType, d.constraints)
		d.constraintsMu.RUnlock()
		source := &cypher.Result{
			Columns: []string{"nodes", "relationships"},
			Rows:    [][]any{{nodes, relationships}},
			RawRows: [][]any{{nodes, relationships}},
		}
		if strings.EqualFold(trimmed, asGraphPrefix) {
			return source, true, nil
		}
		prefix := asGraphPrefix + " YIELD "
		if strings.HasPrefix(strings.ToUpper(trimmed), asGraphPrefix+" WHERE ") {
			filtered := asGraphPrefix + " YIELD nodes, relationships " + strings.TrimSpace(trimmed[len(asGraphPrefix):])
			return ShowAdminPipeline(filtered, prefix, source)
		}
		return ShowAdminPipeline(src, prefix, source)
	}
	const graphTypePrefix = "SHOW CURRENT GRAPH TYPE"
	if strings.EqualFold(trimmed, graphTypePrefix) || strings.HasPrefix(strings.ToUpper(trimmed), graphTypePrefix+" YIELD ") || strings.HasPrefix(strings.ToUpper(trimmed), graphTypePrefix+" WHERE ") {
		d.constraintsMu.RLock()
		spec := graphTypeSpecificationWithConstraints(d.graphType, d.constraints)
		d.constraintsMu.RUnlock()
		source := &cypher.Result{Columns: []string{"specification"}, Rows: [][]any{{spec}}, RawRows: [][]any{{spec}}}
		if strings.EqualFold(trimmed, "SHOW CURRENT GRAPH TYPE") {
			return source, true, nil
		}
		prefix := graphTypePrefix + " YIELD "
		if strings.HasPrefix(strings.ToUpper(trimmed), graphTypePrefix+" WHERE ") {
			filtered := graphTypePrefix + " YIELD specification " + strings.TrimSpace(trimmed[len(graphTypePrefix):])
			return ShowAdminPipeline(filtered, prefix, source)
		}
		return ShowAdminPipeline(src, prefix, source)
	}
	m := graphTypeStmtRE.FindStringSubmatch(src)
	if m == nil {
		return nil, false, nil
	}
	if err := d.ensureWritable(); err != nil {
		return &cypher.Result{}, true, err
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	action, body := strings.ToUpper(m[1]), strings.TrimSpace(m[2])
	next := cloneGraphType(d.graphType)
	nextConstraints := append([]uniqueConstraint(nil), d.constraints...)
	constraintsChanged := false
	switch action {
	case "SET":
		parsed, err := parseGraphTypeSpecification(body, params)
		if err != nil {
			return &cypher.Result{}, true, graphTypeSyntaxErrorWithPosition(originalSource, err)
		}
		if err := validateGraphTypeDeclarations(parsed); err != nil {
			return &cypher.Result{}, true, err
		}
		next = parsed
		// SET replaces the database's current graph type and constraints as one
		// schema definition. Standalone constraints therefore cannot remain in
		// the independent constraint catalog after the replacement.
		constraintsChanged = len(nextConstraints) != 0
		nextConstraints = nil
	case "ADD":
		added, err := parseGraphTypeSpecification(body, params)
		if err != nil {
			return &cypher.Result{}, true, graphTypeSyntaxErrorWithPosition(originalSource, err)
		}
		if err := validateGraphTypeDeclarations(added); err != nil {
			return &cypher.Result{}, true, err
		}
		for _, element := range added.Nodes {
			if hasGraphTypeElement(next.Nodes, element.Name) {
				return &cypher.Result{}, true, fmt.Errorf("graph type ADD cannot alter existing node element :%s", element.Name)
			}
		}
		for _, element := range added.Relationships {
			if hasGraphTypeElement(next.Relationships, element.Name) {
				return &cypher.Result{}, true, fmt.Errorf("graph type ADD cannot alter existing relationship type :%s", element.Name)
			}
		}
		for index, constraint := range added.Constraints {
			if constraint.Name != "" && hasNamedGraphTypeConstraint(next.Constraints, constraint.Name) {
				return &cypher.Result{}, true, fmt.Errorf("graph type constraint %q already exists", constraint.Name)
			}
			for _, earlier := range added.Constraints[:index] {
				if constraint.Name != "" && earlier.Name == constraint.Name {
					return &cypher.Result{}, true, fmt.Errorf("graph type constraint %q already exists", constraint.Name)
				}
			}
			for _, existing := range next.Constraints {
				if sameGraphTypeConstraintDefinition(existing, constraint) {
					return &cypher.Result{}, true, fmt.Errorf("graph type constraint on %s :%s already exists", strings.ToLower(constraint.EntityType), constraint.Element)
				}
			}
			for _, earlier := range added.Constraints[:index] {
				if sameGraphTypeConstraintDefinition(earlier, constraint) {
					return &cypher.Result{}, true, fmt.Errorf("duplicate graph type constraint on %s :%s", strings.ToLower(constraint.EntityType), constraint.Element)
				}
			}
		}
		next.Nodes = append(next.Nodes, added.Nodes...)
		next.Relationships = append(next.Relationships, added.Relationships...)
		next.Constraints = append(next.Constraints, added.Constraints...)
		next.Specification = appendGraphTypeText(next.Specification, body)
	case "ALTER":
		altered, err := parseGraphTypeSpecification(body, params)
		if err != nil {
			return &cypher.Result{}, true, graphTypeSyntaxErrorWithPosition(originalSource, err)
		}
		if err := validateGraphTypeDeclarations(altered); err != nil {
			return &cypher.Result{}, true, err
		}
		for _, element := range append(append([]graphTypeElement(nil), altered.Nodes...), altered.Relationships...) {
			if graphTypeElementHasUniqueness(element) {
				if syntaxErr := graphTypeAlterConstraintSyntaxError(originalSource); syntaxErr != nil {
					return &cypher.Result{}, true, syntaxErr
				}
			}
		}
		if len(altered.Constraints) != 0 {
			return &cypher.Result{}, true, fmt.Errorf("graph type ALTER accepts element types, not independent constraints")
		}
		for _, element := range altered.Nodes {
			if graphTypeElementHasUniqueness(element) {
				return &cypher.Result{}, true, fmt.Errorf("graph type ALTER cannot define key or uniqueness constraints for node element :%s", element.Name)
			}
		}
		for _, element := range altered.Relationships {
			if graphTypeElementHasUniqueness(element) {
				return &cypher.Result{}, true, fmt.Errorf("graph type ALTER cannot define key or uniqueness constraints for relationship type :%s", element.Name)
			}
		}
		for _, element := range altered.Nodes {
			replaced := false
			for i := range next.Nodes {
				if next.Nodes[i].Name == element.Name {
					next.Nodes[i] = preserveGraphTypeUniqueness(next.Nodes[i], element)
					replaced = true
					break
				}
			}
			if !replaced {
				return &cypher.Result{}, true, fmt.Errorf("graph type ALTER cannot add new node element :%s", element.Name)
			}
			next.Constraints = removeAlterableConstraintsForElement(next.Constraints, "NODE", element.Name)
		}
		for _, element := range altered.Relationships {
			replaced := false
			for i := range next.Relationships {
				if next.Relationships[i].Name == element.Name {
					next.Relationships[i] = preserveGraphTypeUniqueness(next.Relationships[i], element)
					replaced = true
					break
				}
			}
			if !replaced {
				return &cypher.Result{}, true, fmt.Errorf("graph type ALTER cannot add new relationship type :%s", element.Name)
			}
			next.Constraints = removeAlterableConstraintsForElement(next.Constraints, "RELATIONSHIP", element.Name)
		}
		drops := make([]string, 0, len(altered.Nodes)+len(altered.Relationships))
		for _, element := range altered.Nodes {
			drops = append(drops, "(:"+element.Name+")")
		}
		for _, element := range altered.Relationships {
			drops = append(drops, "()-[:"+element.Name+"]->()")
		}
		next.Specification = appendGraphTypeText(dropGraphTypeText(next.Specification, drops), body)
	case "DROP":
		drops := splitGraphTypeItems(strings.TrimSpace(strings.Trim(body, "{}")))
		var retainedConstraints []graphTypeConstraint
		for _, drop := range drops {
			if named := graphTypeDropConstraintRE.FindStringSubmatch(drop); named != nil {
				namedConstraint := normalizeGraphTypeIdentifier(named[1])
				updated, removed, dropErr := removeShownGraphTypeConstraint(next, namedConstraint)
				if dropErr != nil {
					return &cypher.Result{}, true, dropErr
				}
				if removed {
					next = updated
				} else {
					found := false
					kept := make([]uniqueConstraint, 0, len(nextConstraints))
					for _, constraint := range nextConstraints {
						if constraint.Name == namedConstraint {
							found = true
							continue
						}
						kept = append(kept, constraint)
					}
					if !found {
						return &cypher.Result{}, true, fmt.Errorf("constraint %q does not exist", named[1])
					}
					nextConstraints = kept
					constraintsChanged = true
				}
				continue
			}
			if graphTypeRelPatternRE.MatchString(drop) {
				element, ok := parseGraphTypeRelationship(drop)
				if !ok || !hasGraphTypeImplication(drop) {
					return &cypher.Result{}, true, fmt.Errorf("invalid graph type relationship drop declaration %q", drop)
				}
				current, found := graphTypeElementByName(next.Relationships, element.Name)
				if !found {
					return &cypher.Result{}, true, fmt.Errorf("relationship graph type :%s does not exist", element.Name)
				}
				identityOnly := len(element.Properties) == 0 && len(element.SourceLabels) == 0 && len(element.TargetLabels) == 0
				if !identityOnly && !sameGraphTypeElementDefinition(current, element) {
					return &cypher.Result{}, true, fmt.Errorf(
						"The relationship element type %s identified by the relationship type %s is different to the one specified in the query %s.",
						canonicalRelationshipElement(next, current), quoteGraphTypeIdentifier(current.Name),
						canonicalRelationshipElement(graphTypeCatalog{}, element),
					)
				}
				var retained []graphTypeConstraint
				next.Constraints, retained = detachGraphTypeElementConstraints(next.Constraints, "RELATIONSHIP", current)
				retainedConstraints = append(retainedConstraints, retained...)
				next.Relationships = dropGraphTypeElement(next.Relationships, graphTypeElement{Name: element.Name})
				continue
			}
			element, ok := parseGraphTypeNode(drop)
			if !ok || !hasGraphTypeImplication(drop) {
				return &cypher.Result{}, true, fmt.Errorf("invalid graph type node drop declaration %q", drop)
			}
			current, found := graphTypeElementByName(next.Nodes, element.Name)
			if !found {
				return &cypher.Result{}, true, fmt.Errorf("node graph type :%s does not exist", element.Name)
			}
			identityOnly := len(element.Properties) == 0 && len(element.ImpliedLabels) == 0
			if !identityOnly && !sameGraphTypeElementDefinition(current, element) {
				return &cypher.Result{}, true, fmt.Errorf(
					"The node element type %s identified by the label %s is different to the one specified in the query %s.",
					canonicalNodeElement(current), quoteGraphTypeIdentifier(current.Name), canonicalNodeElement(element),
				)
			}
			if err := rejectReferencedNodeGraphTypeDrop(next, current); err != nil {
				return &cypher.Result{}, true, err
			}
			var retained []graphTypeConstraint
			next.Constraints, retained = detachGraphTypeElementConstraints(next.Constraints, "NODE", current)
			retainedConstraints = append(retainedConstraints, retained...)
			next.Nodes = dropGraphTypeElement(next.Nodes, graphTypeElement{Name: element.Name})
		}
		next.Specification = dropGraphTypeText(next.Specification, drops)
		for _, constraint := range retainedConstraints {
			next.Specification = appendGraphTypeText(next.Specification, graphTypeConstraintText(constraint))
		}
	}
	if err := validateGraphTypeConstraintBindings(next, nextConstraints); err != nil {
		return &cypher.Result{}, true, err
	}
	if err := validateGraphTypeConstraintNames(next, nextConstraints); err != nil {
		return &cypher.Result{}, true, err
	}
	for _, constraint := range next.Constraints {
		if constraint.Name != "" && d.schemaIndexNameExists(constraint.Name) {
			return &cypher.Result{}, true, fmt.Errorf("constraint %q already exists", constraint.Name)
		}
	}
	if err := validateGraphType(d.ds.Graph(), next); err != nil {
		return &cypher.Result{}, true, fmt.Errorf("graph type schema creation failed: %w", err)
	}
	if constraintsChanged {
		if err := persistConstraintsTo(d.schemaStore, nextConstraints); err != nil {
			return &cypher.Result{}, true, err
		}
	}
	if err := persistGraphTypeTo(d.schemaStore, next); err != nil {
		if constraintsChanged {
			if rollbackErr := persistConstraintsTo(d.schemaStore, d.constraints); rollbackErr != nil {
				return &cypher.Result{}, true, fmt.Errorf("persist graph type: %v; restore constraints: %w", err, rollbackErr)
			}
		}
		return &cypher.Result{}, true, err
	}
	d.graphType = next
	d.constraints = nextConstraints
	return &cypher.Result{}, true, nil
}

// stripGraphTypeComments removes Cypher comments without interpreting comment
// markers inside strings and escaped identifiers. Each comment is replaced by
// a separator (and its newlines are retained) so comments between keywords do
// not leave arbitrary whitespace that defeats the structural grammar.
func stripGraphTypeComments(source string) (string, error) {
	return cypher.StripComments(source)
}

func graphTypeAlterConstraintSyntaxError(source string) error {
	offset := graphTypeAlterConstraintKeywordOffset(source)
	if offset < 0 {
		return nil
	}
	line := strings.Count(source[:offset], "\n") + 1
	lineStart := strings.LastIndex(source[:offset], "\n") + 1
	lineEnd := strings.IndexByte(source[offset:], '\n')
	if lineEnd < 0 {
		lineEnd = len(source)
	} else {
		lineEnd += offset
	}
	lineText := strings.TrimSuffix(source[lineStart:lineEnd], "\r")
	column := offset - lineStart + 1
	message := "Constraint definitions are not supported in the ALTER CURRENT GRAPH TYPE ALTER operation."
	return fmt.Errorf("%s (line %d, column %d (offset: %d))\n%q\n%s^", message, line, column, offset, lineText, strings.Repeat(" ", column))
}

// graphTypeAlterConstraintKeywordOffset finds constraint operators in code,
// ignoring quoted identifiers/literals and comments so text such as a
// backtick-quoted property named `IS UNIQUE` cannot produce a false syntax
// diagnostic.
func graphTypeAlterConstraintKeywordOffset(source string) int {
	for index := 0; index < len(source); {
		switch source[index] {
		case '\'', '"', '`':
			quote := source[index]
			index++
			for index < len(source) {
				if source[index] == quote {
					if index+1 < len(source) && source[index+1] == quote {
						index += 2
						continue
					}
					index++
					break
				}
				if quote != '`' && source[index] == '\\' && index+1 < len(source) {
					index += 2
					continue
				}
				index++
			}
			continue
		case '/':
			if index+1 < len(source) && source[index+1] == '/' {
				index += 2
				for index < len(source) && source[index] != '\n' && source[index] != '\r' {
					index++
				}
				continue
			}
			if index+1 < len(source) && source[index+1] == '*' {
				index += 2
				for index+1 < len(source) && !(source[index] == '*' && source[index+1] == '/') {
					index++
				}
				if index+1 < len(source) {
					index += 2
				} else {
					return -1
				}
				continue
			}
		}

		if index+2 <= len(source) && strings.EqualFold(source[index:index+2], "IS") &&
			(index == 0 || !isGraphTypeIdentifierByte(source[index-1])) &&
			(index+2 == len(source) || !isGraphTypeIdentifierByte(source[index+2])) {
			first, next, ok := graphTypeConstraintWord(source, index+2)
			if ok {
				switch first {
				case "UNIQUE", "KEY":
					return index
				case "NODE", "RELATIONSHIP":
					second, _, secondOK := graphTypeConstraintWord(source, next)
					if secondOK && (second == "UNIQUE" || second == "KEY") {
						return index
					}
				}
			}
		}
		index++
	}
	return -1
}

func graphTypeConstraintWord(source string, index int) (string, int, bool) {
	index = skipGraphTypeConstraintTrivia(source, index)
	start := index
	for index < len(source) && isGraphTypeIdentifierByte(source[index]) {
		index++
	}
	if start == index {
		return "", index, false
	}
	return strings.ToUpper(source[start:index]), index, true
}

func skipGraphTypeConstraintTrivia(source string, index int) int {
	for index < len(source) {
		switch source[index] {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			index++
		case '/':
			if index+1 < len(source) && source[index+1] == '/' {
				index += 2
				for index < len(source) && source[index] != '\n' && source[index] != '\r' {
					index++
				}
			} else if index+1 < len(source) && source[index+1] == '*' {
				index += 2
				for index+1 < len(source) && !(source[index] == '*' && source[index+1] == '/') {
					index++
				}
				if index+1 >= len(source) {
					return len(source)
				}
				index += 2
			} else {
				return index
			}
		default:
			return index
		}
	}
	return index
}

// graphTypeCypherTailOffset finds a top-level Cypher clause following the
// explicit YIELD of a SHOW CURRENT GRAPH TYPE source. Quoted text and nested
// expressions are skipped so clause words in literals are not mistaken for
// the hand-off point.
func graphTypeCypherTailOffset(query string) int {
	yield := strings.Index(strings.ToUpper(query), " YIELD ")
	if yield < 0 || !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "SHOW CURRENT GRAPH TYPE") {
		return -1
	}
	keywords := []string{
		"OPTIONAL MATCH", "OPTIONAL CALL", "DETACH DELETE", "LOAD CSV",
		"WITH", "UNWIND", "MATCH", "CALL", "CREATE", "USE", "SEARCH",
		"INSERT", "MERGE", "SET", "REMOVE", "DELETE", "LET", "FOR",
		"FILTER", "NEXT", "FINISH", "OFFSET", "UNION", "RETURN",
	}
	quote := byte(0)
	depth := 0
	for i := yield + len(" YIELD "); i < len(query); i++ {
		ch := query[i]
		if quote != 0 {
			if ch == quote {
				if i+1 < len(query) && query[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' {
			quote = ch
			continue
		}
		switch ch {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth != 0 || (i > 0 && !isCypherSpace(query[i-1])) {
			continue
		}
		for _, keyword := range keywords {
			if !strings.HasPrefix(strings.ToUpper(query[i:]), keyword) {
				continue
			}
			end := i + len(keyword)
			if end < len(query) && !isCypherSpace(query[end]) && query[end] != ';' {
				continue
			}
			return i
		}
	}
	return -1
}

func graphTypeImplicitWhereOffset(query string) int {
	trimmed := strings.TrimLeft(query, " \t\r\n")
	upper := strings.ToUpper(trimmed)
	if !strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE") {
		return -1
	}
	start := len("SHOW CURRENT GRAPH TYPE")
	if strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE AS GRAPH") {
		start = len("SHOW CURRENT GRAPH TYPE AS GRAPH")
	}
	start += len(query) - len(trimmed)
	where := graphTypeTopLevelWordOffset(query, start, len(query), "WHERE")
	if where < 0 || graphTypeTopLevelWordOffset(query, start, where, "YIELD") >= 0 {
		return -1
	}
	return where
}

func graphTypeTopLevelWordOffset(query string, start, end int, word string) int {
	if start < 0 {
		start = 0
	}
	if end > len(query) {
		end = len(query)
	}
	if start >= end || word == "" {
		return -1
	}
	quote := byte(0)
	depth := 0
	for i := start; i < end && i < len(query); i++ {
		ch := query[i]
		if quote != 0 {
			if ch == quote {
				if i+1 < end && query[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' {
			quote = ch
			continue
		}
		switch ch {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth != 0 || i+len(word) > end || (i > start && !isCypherSpace(query[i-1])) || !strings.EqualFold(query[i:i+len(word)], word) {
			continue
		}
		wordEnd := i + len(word)
		if wordEnd < end && !isCypherSpace(query[wordEnd]) {
			continue
		}
		return i
	}
	return -1
}

func graphTypeDefaultWhereContinuation(source *cypher.Result, query string, where int) string {
	columns := strings.Join(source.Columns, ", ")
	rest := columns + " " + strings.TrimSpace(query[where:])
	whereEnd := where + len("WHERE")
	if graphTypeTopLevelWordOffset(query, whereEnd, len(query), "RETURN") < 0 {
		rest += " RETURN " + columns
	}
	return rest
}

func isCypherSpace(ch byte) bool { return ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' }

func validateGraphTypeConstraintNames(catalog graphTypeCatalog, constraints []uniqueConstraint) error {
	for _, graphConstraint := range catalog.Constraints {
		if graphConstraint.Name == "" {
			continue
		}
		for _, constraint := range constraints {
			if graphConstraint.Name == constraint.Name {
				return fmt.Errorf("constraint %q already exists", graphConstraint.Name)
			}
		}
	}
	return nil
}

// Property existence/type constraints on an identifying label or type must
// be declared as part of its graph-type element. Key and uniqueness
// constraints are allowed independently and are folded into the graph-type
// schema view.
func validateGraphTypeConstraintBindings(catalog graphTypeCatalog, constraints []uniqueConstraint) error {
	for _, constraint := range constraints {
		kind := normalizedConstraintKind(constraint.Kind)
		switch kind {
		case "NODE_PROPERTY_EXISTENCE", "NODE_PROPERTY_TYPE", "RELATIONSHIP_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_TYPE":
		default:
			continue
		}
		entityType := normalizedConstraintEntity(constraint.EntityType)
		if hasGraphTypeElementForEntity(catalog, entityType, constraint.Label) {
			kind := "label"
			if strings.EqualFold(entityType, "RELATIONSHIP") {
				kind = "relationship type"
			}
			return fmt.Errorf("Independent constraints cannot be defined on %s %s", kind, quoteGraphTypeIdentifier(constraint.Label))
		}
	}
	return nil
}

func hasGraphTypeElementForEntity(catalog graphTypeCatalog, entityType, name string) bool {
	var elements []graphTypeElement
	if strings.EqualFold(entityType, "RELATIONSHIP") {
		elements = catalog.Relationships
	} else {
		elements = catalog.Nodes
	}
	for _, element := range elements {
		if element.Name == name {
			return true
		}
	}
	return false
}

func graphTypeSpecificationWithConstraints(catalog graphTypeCatalog, constraints []uniqueConstraint) string {
	return canonicalGraphTypeSpecification(catalog, constraints)
}

func graphTypeAdministrationPlan(source string, params cypher.Params) (map[string]any, error) {
	match := graphTypeStmtRE.FindStringSubmatch(source)
	if match == nil {
		return nil, fmt.Errorf("cypher: invalid ALTER CURRENT GRAPH TYPE statement")
	}
	action := strings.ToUpper(match[1])
	body := strings.TrimSpace(match[2])
	details := "{ " + strings.Join(strings.Fields(body), " ") + " }"
	if action == "DROP" {
		for _, item := range splitGraphTypeItems(strings.TrimSpace(strings.Trim(body, "{}"))) {
			if graphTypeDropConstraintRE.MatchString(item) {
				continue
			}
			if graphTypeRelPatternRE.MatchString(item) {
				if _, ok := parseGraphTypeRelationship(item); !ok || !hasGraphTypeImplication(item) {
					return nil, fmt.Errorf("invalid graph type relationship drop declaration %q", item)
				}
				continue
			}
			if _, ok := parseGraphTypeNode(item); !ok || !hasGraphTypeImplication(item) {
				return nil, fmt.Errorf("invalid graph type node drop declaration %q", item)
			}
		}
	} else {
		parsed, err := parseGraphTypeSpecification(body, params)
		if err != nil {
			return nil, err
		}
		if err := validateGraphTypeDeclarations(parsed); err != nil {
			return nil, err
		}
		details = canonicalGraphTypeSpecification(parsed, nil)
	}
	operator := map[string]string{
		"SET": "AlterCurrentGraphTypeSet", "ADD": "AlterCurrentGraphTypeAdd",
		"ALTER": "AlterCurrentGraphTypeAlter", "DROP": "AlterCurrentGraphTypeDrop",
	}[action]
	return map[string]any{
		"operatorType": operator,
		"args":         map[string]any{"Details": details, "planner": "ADMINISTRATION", "runtime": "SCHEMA"},
		"identifiers":  []any{},
		"children":     []any{},
	}, nil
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

func canonicalGraphTypeSpecification(catalog graphTypeCatalog, constraints []uniqueConstraint) string {
	catalog = normalizeGraphType(cloneGraphType(catalog))
	var elements []string
	nodes := append([]graphTypeElement(nil), catalog.Nodes...)
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	for _, node := range nodes {
		elements = append(elements, canonicalNodeElement(node))
	}
	relationships := append([]graphTypeElement(nil), catalog.Relationships...)
	sort.Slice(relationships, func(i, j int) bool { return relationships[i].Name < relationships[j].Name })
	for _, relationship := range relationships {
		elements = append(elements, canonicalRelationshipElement(catalog, relationship))
	}
	for _, constraint := range constraints {
		properties := append([]string(nil), constraint.Properties...)
		if len(properties) == 0 && constraint.Property != "" {
			properties = []string{constraint.Property}
		}
		catalog.Constraints = append(catalog.Constraints, graphTypeConstraint{
			Name: constraint.Name, EntityType: normalizedConstraintEntity(constraint.EntityType),
			Element: constraint.Label, Properties: properties,
			Key:      strings.HasSuffix(strings.ToUpper(constraint.Kind), "_KEY"),
			Unique:   strings.Contains(strings.ToUpper(constraint.Kind), "UNIQUENESS"),
			Required: constraint.Required || strings.Contains(strings.ToUpper(constraint.Kind), "EXISTENCE"),
			Type:     normalizeGraphTypeName(constraint.ValueType), Options: cloneGraphTypeOptions(constraint.Options),
		})
	}
	rows := graphTypeConstraintRows(catalog)
	var nodeConstraintLines, explicitConstraintLines, relationshipConstraintLines []string
	for _, row := range rows {
		line, ok := canonicalGraphTypeConstraint(catalog, row)
		if !ok {
			continue
		}
		if strings.EqualFold(row.entityType, "NODE") && hasGraphTypeElement(catalog.Nodes, row.element) {
			nodeConstraintLines = append(nodeConstraintLines, line)
		} else if strings.EqualFold(row.entityType, "RELATIONSHIP") && hasGraphTypeElement(catalog.Relationships, row.element) {
			relationshipConstraintLines = append(relationshipConstraintLines, line)
		} else {
			explicitConstraintLines = append(explicitConstraintLines, line)
		}
	}
	// Neo4j's SHOW CURRENT GRAPH TYPE canonical order groups implicit node
	// requirements first, standalone constraints next, and implicit
	// relationship requirements last. graphTypeConstraintRows already orders
	// each group by element, kind, and property, keeping the rendering stable.
	elements = append(elements, nodeConstraintLines...)
	elements = append(elements, explicitConstraintLines...)
	elements = append(elements, relationshipConstraintLines...)
	if len(elements) == 0 {
		return "{}"
	}
	return "{\n  " + strings.Join(elements, ",\n  ") + "\n}"
}

func canonicalNodeElement(element graphTypeElement) string {
	var labels []string
	for _, label := range element.ImpliedLabels {
		labels = append(labels, quoteGraphTypeIdentifier(label))
	}
	sort.Strings(labels)
	var builder strings.Builder
	builder.WriteString("(:")
	builder.WriteString(quoteGraphTypeIdentifier(element.Name))
	builder.WriteString(" =>")
	for index, label := range labels {
		if index == 0 {
			builder.WriteString(" :")
		} else {
			builder.WriteString("&:")
		}
		builder.WriteString(label)
	}
	properties := canonicalGraphTypeProperties(element.Properties)
	if properties != "" {
		builder.WriteString(" {")
		builder.WriteString(properties)
		builder.WriteString("}")
	}
	builder.WriteByte(')')
	return builder.String()
}

func canonicalGraphTypeEndpoint(catalog graphTypeCatalog, labels []string) string {
	if len(labels) == 0 {
		return "()"
	}
	identifying := labels[0]
	var implied []string
	if len(labels) > 1 {
		implied = append(implied, labels[1:]...)
		sort.Strings(implied)
	}
	var builder strings.Builder
	builder.WriteString("(:")
	builder.WriteString(quoteGraphTypeIdentifier(identifying))
	if hasGraphTypeElement(catalog.Nodes, identifying) || len(implied) > 0 {
		builder.WriteString(" =>")
		for index, label := range implied {
			if index == 0 {
				builder.WriteString(" :")
			} else {
				builder.WriteString("&:")
			}
			builder.WriteString(quoteGraphTypeIdentifier(label))
		}
	} else {
		for _, label := range implied {
			builder.WriteString("&:")
			builder.WriteString(quoteGraphTypeIdentifier(label))
		}
	}
	builder.WriteByte(')')
	return builder.String()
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
			if property.Required && !property.Key && !graphTypeTypeIsNonNull(property.Type) {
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

func hasNamedGraphTypeConstraint(constraints []graphTypeConstraint, name string) bool {
	for _, constraint := range constraints {
		if constraint.Name == name {
			return true
		}
	}
	return false
}

func sameGraphTypeConstraintDefinition(left, right graphTypeConstraint) bool {
	leftEntity, rightEntity := strings.ToUpper(strings.TrimSpace(left.EntityType)), strings.ToUpper(strings.TrimSpace(right.EntityType))
	if leftEntity == "" {
		leftEntity = "NODE"
	}
	if rightEntity == "" {
		rightEntity = "NODE"
	}
	if leftEntity != rightEntity || left.Element != right.Element ||
		left.Key != right.Key || left.Unique != right.Unique || left.Required != right.Required ||
		normalizeGraphTypeName(left.Type) != normalizeGraphTypeName(right.Type) {
		return false
	}
	leftProperties, rightProperties := normalizeNames(append([]string(nil), left.Properties...)), normalizeNames(append([]string(nil), right.Properties...))
	sort.Slice(leftProperties, func(i, j int) bool { return strings.ToLower(leftProperties[i]) < strings.ToLower(leftProperties[j]) })
	sort.Slice(rightProperties, func(i, j int) bool { return strings.ToLower(rightProperties[i]) < strings.ToLower(rightProperties[j]) })
	if len(leftProperties) != len(rightProperties) {
		return false
	}
	for index := range leftProperties {
		if leftProperties[index] != rightProperties[index] {
			return false
		}
	}
	return true
}

func graphTypeElementHasUniqueness(element graphTypeElement) bool {
	for _, property := range element.Properties {
		if property.Key || property.Unique {
			return true
		}
	}
	return false
}

func preserveGraphTypeUniqueness(original, replacement graphTypeElement) graphTypeElement {
	for _, existing := range original.Properties {
		if !existing.Key && !existing.Unique {
			continue
		}
		found := false
		for i := range replacement.Properties {
			if replacement.Properties[i].Name != existing.Name {
				continue
			}
			replacement.Properties[i].Key = existing.Key
			replacement.Properties[i].Unique = existing.Unique
			if existing.Key {
				replacement.Properties[i].Required = true
			}
			found = true
			break
		}
		if !found {
			replacement.Properties = append(replacement.Properties, existing)
		}
	}
	return replacement
}

func removeAlterableConstraintsForElement(constraints []graphTypeConstraint, entityType, element string) []graphTypeConstraint {
	kept := constraints[:0]
	for _, constraint := range constraints {
		if strings.EqualFold(constraint.EntityType, entityType) && constraint.Element == element && !constraint.Key && !constraint.Unique {
			continue
		}
		kept = append(kept, constraint)
	}
	return kept
}

func appendGraphTypeText(current, addition string) string {
	current = strings.TrimSpace(strings.Trim(current, "{}"))
	addition = strings.TrimSpace(strings.Trim(addition, "{}"))
	if current == "" {
		return addition
	}
	if addition == "" {
		return current
	}
	return current + ", " + addition
}

func dropGraphTypeElement(elements []graphTypeElement, drop graphTypeElement) []graphTypeElement {
	for i := range elements {
		if elements[i].Name != drop.Name {
			continue
		}
		return append(elements[:i], elements[i+1:]...)
	}
	return elements
}

func hasGraphTypeImplication(declaration string) bool {
	index, _ := graphTypeImplicationOffset(declaration)
	return index >= 0
}

func graphTypeElementByName(elements []graphTypeElement, name string) (graphTypeElement, bool) {
	for _, element := range elements {
		if element.Name == name {
			return element, true
		}
	}
	return graphTypeElement{}, false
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
			if property.Name == candidate.Name &&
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

func rejectReferencedNodeGraphTypeDrop(catalog graphTypeCatalog, node graphTypeElement) error {
	for _, relationship := range catalog.Relationships {
		if containsName(relationship.SourceLabels, node.Name) || containsName(relationship.TargetLabels, node.Name) {
			return fmt.Errorf("The node element type identified by the label `%s` is referenced in a relationship type and cannot be dropped.", node.Name)
		}
	}
	return nil
}

// detachGraphTypeElementConstraints removes constraints whose existence/type
// semantics were introduced by an element type, while preserving key and
// uniqueness constraints as constraints on the now non-identifying label or
// relationship type.
func detachGraphTypeElementConstraints(constraints []graphTypeConstraint, entityType string, element graphTypeElement) ([]graphTypeConstraint, []graphTypeConstraint) {
	kept := constraints[:0]
	var retained []graphTypeConstraint
	for _, constraint := range constraints {
		if !strings.EqualFold(constraint.EntityType, entityType) || constraint.Element != element.Name {
			kept = append(kept, constraint)
			continue
		}
		if constraint.Key || constraint.Unique {
			kept = append(kept, constraint)
			retained = append(retained, constraint)
		}
	}
	for _, property := range element.Properties {
		if !property.Key && !property.Unique {
			continue
		}
		candidate := graphTypeConstraint{
			EntityType: entityType, Element: element.Name,
			Properties: []string{property.Name}, Key: property.Key, Unique: property.Unique,
		}
		duplicate := false
		for _, existing := range retained {
			if existing.Key == candidate.Key && existing.Unique == candidate.Unique && sameGraphTypeNames(existing.Properties, candidate.Properties) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			kept = append(kept, candidate)
			retained = append(retained, candidate)
		}
	}
	return kept, retained
}

func graphTypeConstraintText(constraint graphTypeConstraint) string {
	alias, pattern, prefix := "n", "(n:"+constraint.Element+")", ""
	if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
		alias, pattern = "r", "()-[r:"+constraint.Element+"]-()"
	}
	if constraint.Name != "" {
		prefix = "CONSTRAINT " + constraint.Name + " "
	} else {
		prefix = "CONSTRAINT "
	}
	properties := make([]string, len(constraint.Properties))
	for i, property := range constraint.Properties {
		properties[i] = alias + "." + property
	}
	requirement := properties[0]
	if len(properties) > 1 {
		requirement = "(" + strings.Join(properties, ", ") + ")"
	}
	suffix := "IS UNIQUE"
	if constraint.Key {
		if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
			suffix = "IS RELATIONSHIP KEY"
		} else {
			suffix = "IS NODE KEY"
		}
	}
	return prefix + "FOR " + pattern + " REQUIRE " + requirement + " " + suffix
}

// dropNamedGraphTypeConstraint implements the ordinary DROP CONSTRAINT spelling
// for named constraints that are owned by the current graph type.
func (d *DB) dropNamedGraphTypeConstraint(name string) (bool, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next, found, err := removeShownGraphTypeConstraint(d.graphType, name)
	if err != nil {
		return true, err
	}
	if !found {
		return false, nil
	}
	if err := persistGraphTypeTo(d.schemaStore, next); err != nil {
		return true, err
	}
	d.graphType = next
	return true, nil
}

// removeShownGraphTypeConstraint removes a constraint by the name exposed in
// SHOW CONSTRAINTS. That name may be generated for inline KEY/UNIQUE
// declarations, which do not have a persisted name in the source catalog.
func removeShownGraphTypeConstraint(catalog graphTypeCatalog, name string) (graphTypeCatalog, bool, error) {
	for _, row := range graphTypeConstraintRows(catalog) {
		if row.name != name {
			continue
		}
		next := cloneGraphType(catalog)
		for index, constraint := range next.Constraints {
			if !graphTypeConstraintMatchesRow(constraint, row) {
				continue
			}
			next.Constraints = append(next.Constraints[:index], next.Constraints[index+1:]...)
			if constraint.Name != "" {
				next.Specification = dropGraphTypeText(next.Specification, []string{"CONSTRAINT " + constraint.Name})
			} else {
				next.Specification = dropGraphTypeConstraintDeclarationText(next.Specification, row)
				if next.Specification == catalog.Specification {
					next.Specification = dropGraphTypeRequirementText(next.Specification, row)
				}
			}
			return next, true, nil
		}

		if row.classification != "undesignated" || (row.kind != "NODE_KEY" && row.kind != "RELATIONSHIP_KEY" &&
			row.kind != "NODE_PROPERTY_UNIQUENESS" && row.kind != "RELATIONSHIP_PROPERTY_UNIQUENESS") {
			return catalog, true, fmt.Errorf("dependent graph type constraint %q cannot be dropped independently", name)
		}
		properties := next.Nodes
		if strings.EqualFold(row.entityType, "RELATIONSHIP") {
			properties = next.Relationships
		}
		for elementIndex := range properties {
			if properties[elementIndex].Name != row.element {
				continue
			}
			for propertyIndex := range properties[elementIndex].Properties {
				property := &properties[elementIndex].Properties[propertyIndex]
				if len(row.properties) != 1 || property.Name != row.properties[0] {
					continue
				}
				if row.kind == "NODE_KEY" || row.kind == "RELATIONSHIP_KEY" {
					if !property.Key {
						continue
					}
					property.Key = false
				} else {
					if !property.Unique {
						continue
					}
					property.Unique = false
				}
				// KEY implies existence. Preserve an explicit NOT NULL type
				// qualifier, but remove existence that came only from KEY.
				property.Required = strings.HasSuffix(strings.ToUpper(strings.TrimSpace(property.Type)), " NOT NULL")
				next.Specification = dropInlineGraphTypeConstraintText(next.Specification, row)
				return next, true, nil
			}
		}
		return catalog, true, fmt.Errorf("graph type constraint %q has no removable declaration", name)
	}
	return catalog, false, nil
}

func graphTypeConstraintMatchesRow(constraint graphTypeConstraint, row graphTypeConstraintRow) bool {
	if (constraint.Name != "" && constraint.Name != row.name) ||
		!strings.EqualFold(constraint.EntityType, row.entityType) || constraint.Element != row.element ||
		!sameGraphTypeNames(constraint.Properties, row.properties) {
		return false
	}
	switch row.kind {
	case "NODE_KEY", "RELATIONSHIP_KEY":
		return constraint.Key
	case "NODE_PROPERTY_UNIQUENESS", "RELATIONSHIP_PROPERTY_UNIQUENESS":
		return constraint.Unique
	case "NODE_PROPERTY_TYPE", "RELATIONSHIP_PROPERTY_TYPE":
		return normalizeGraphTypeName(constraint.Type) == normalizeGraphTypeName(row.propertyType)
	case "NODE_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_EXISTENCE":
		return constraint.Required
	default:
		return false
	}
}

func dropInlineGraphTypeConstraintText(specification string, row graphTypeConstraintRow) string {
	items := splitGraphTypeItems(strings.TrimSpace(strings.Trim(specification, "{}")))
	for itemIndex, item := range items {
		var element graphTypeElement
		var parsed bool
		if strings.EqualFold(row.entityType, "RELATIONSHIP") {
			element, parsed = parseGraphTypeRelationship(item)
		} else {
			element, parsed = parseGraphTypeNode(item)
		}
		if !parsed || element.Name != row.element {
			continue
		}
		open, close := strings.Index(item, "{"), strings.LastIndex(item, "}")
		if open < 0 || close <= open {
			continue
		}
		properties := splitGraphTypeItems(item[open+1 : close])
		for propertyIndex, source := range properties {
			declaration, valid := parseGraphTypeProperties("{"+source+"}", row.entityType)
			if !valid || len(declaration) != 1 || declaration[0].Name != row.properties[0] {
				continue
			}
			var suffix *regexp.Regexp
			if row.kind == "NODE_KEY" || row.kind == "RELATIONSHIP_KEY" {
				suffix = regexp.MustCompile(`(?i)\s+IS\s+(?:(?:NODE|REL(?:ATIONSHIP)?)\s+)?KEY\s*$`)
			} else {
				suffix = regexp.MustCompile(`(?i)\s+IS\s+(?:(?:NODE|REL(?:ATIONSHIP)?)\s+)?UNIQUE\s*$`)
			}
			properties[propertyIndex] = suffix.ReplaceAllString(source, "")
			item = item[:open+1] + strings.Join(properties, ", ") + item[close:]
			items[itemIndex] = item
			return strings.Join(items, ", ")
		}
	}
	return specification
}

func dropGraphTypeRequirementText(specification string, row graphTypeConstraintRow) string {
	items := splitGraphTypeItems(strings.TrimSpace(strings.Trim(specification, "{}")))
	for itemIndex, item := range items {
		var element graphTypeElement
		var parsed bool
		if strings.EqualFold(row.entityType, "RELATIONSHIP") {
			element, parsed = parseGraphTypeRelationship(item)
		} else {
			element, parsed = parseGraphTypeNode(item)
		}
		if !parsed || element.Name != row.element {
			continue
		}
		for _, match := range graphTypeRequireRE.FindAllStringSubmatchIndex(item, -1) {
			properties := make([]string, 0, len(row.properties))
			for _, reference := range splitGraphTypeCommaList(item[match[2]:match[3]]) {
				properties = append(properties, graphTypeRequirementPropertyName(reference))
			}
			if !sameGraphTypeNames(properties, row.properties) {
				continue
			}
			requirement := strings.ToUpper(item[match[4]:match[5]])
			wantKey := row.kind == "NODE_KEY" || row.kind == "RELATIONSHIP_KEY"
			if (requirement == "KEY") != wantKey {
				continue
			}
			items[itemIndex] = strings.TrimSpace(item[:match[0]] + item[match[1]:])
			return strings.Join(items, ", ")
		}
	}
	return specification
}

func dropGraphTypeConstraintDeclarationText(specification string, row graphTypeConstraintRow) string {
	items := splitGraphTypeItems(strings.TrimSpace(strings.Trim(specification, "{}")))
	kept := make([]string, 0, len(items))
	removed := false
	for _, item := range items {
		constraint, _ := parseGraphTypeConstraint(item)
		if constraint != nil && graphTypeConstraintMatchesRow(*constraint, row) {
			removed = true
			continue
		}
		kept = append(kept, strings.TrimSpace(item))
	}
	if removed {
		return strings.Join(kept, ", ")
	}
	return specification
}

func containsName(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}

func dropGraphTypeText(specification string, drops []string) string {
	parts := splitGraphTypeItems(strings.TrimSpace(strings.Trim(specification, "{}")))
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		remove := false
		for _, drop := range drops {
			if named := graphTypeDropConstraintRE.FindStringSubmatch(drop); named != nil {
				if found := graphTypeConstraintIdentRE.FindStringSubmatch(part); found != nil && normalizeGraphTypeIdentifier(found[1]) == normalizeGraphTypeIdentifier(named[1]) {
					remove = true
				}
				continue
			}
			if element, ok := parseGraphTypeNode(drop); ok {
				if current, parsed := parseGraphTypeNode(part); parsed && current.Name == element.Name {
					remove = true
				}
			} else if element, ok := parseGraphTypeRelationship(drop); ok {
				if current, parsed := parseGraphTypeRelationship(part); parsed && current.Name == element.Name {
					remove = true
				}
			}
		}
		if !remove && strings.TrimSpace(part) != "" {
			kept = append(kept, strings.TrimSpace(part))
		}
	}
	return strings.Join(kept, ", ")
}

func validateGraphType(g *graph.Graph, catalog graphTypeCatalog) error {
	for _, node := range g.Nodes() {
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
	for _, rel := range g.Rels() {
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
		if err := validateGraphTypeUniqueness(g.Nodes(), "NODE", element.Name, element.Properties, catalog.Constraints); err != nil {
			return err
		}
	}
	for _, element := range catalog.Relationships {
		if err := validateRelationshipGraphTypeUniqueness(g.Rels(), element.Name, element.Properties, catalog.Constraints); err != nil {
			return err
		}
	}
	for _, constraint := range catalog.Constraints {
		declaration := graphTypeProperty{Name: "", Type: constraint.Type, Required: constraint.Required || constraint.Key}
		if len(constraint.Properties) == 1 && (declaration.Required || declaration.Type != "") {
			declaration.Name = constraint.Properties[0]
			if constraint.EntityType == "NODE" {
				for _, node := range g.Nodes() {
					if node != nil && !node.Deleted && hasLabel(node.Labels, constraint.Element) {
						if err := validateGraphTypeProperties("node", constraint.Element, node.ID, node.Props, []graphTypeProperty{declaration}); err != nil {
							return err
						}
					}
				}
			} else if constraint.EntityType == "RELATIONSHIP" {
				for _, rel := range g.Rels() {
					if rel != nil && !rel.Deleted && rel.Type == constraint.Element {
						if err := validateGraphTypeProperties("relationship", constraint.Element, rel.ID, rel.Props, []graphTypeProperty{declaration}); err != nil {
							return err
						}
					}
				}
			}
		}
		if constraint.EntityType == "NODE" && !hasGraphTypeElement(catalog.Nodes, constraint.Element) {
			if err := validateGraphTypeUniqueness(g.Nodes(), "NODE", constraint.Element, nil, []graphTypeConstraint{constraint}); err != nil {
				return err
			}
		}
		if constraint.EntityType == "RELATIONSHIP" && !hasGraphTypeElement(catalog.Relationships, constraint.Element) {
			if err := validateRelationshipGraphTypeUniqueness(g.Rels(), constraint.Element, nil, []graphTypeConstraint{constraint}); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasGraphTypeElement(elements []graphTypeElement, name string) bool {
	for _, element := range elements {
		if element.Name == name {
			return true
		}
	}
	return false
}

func validateGraphTypeUniqueness(nodes []*graph.Node, entityType, label string, properties []graphTypeProperty, constraints []graphTypeConstraint) error {
	for _, property := range properties {
		if !property.Unique && !property.Key {
			continue
		}
		key := property.Name
		if err := validateNodeUniqueProperties(nodes, label, []string{key}, property.Key); err != nil {
			return err
		}
	}
	for _, constraint := range constraints {
		if constraint.EntityType == entityType && constraint.Element == label && (constraint.Key || constraint.Unique) {
			if err := validateNodeUniqueProperties(nodes, label, constraint.Properties, constraint.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateNodeUniqueProperties(nodes []*graph.Node, label string, keys []string, required bool) error {
	seen := map[string]uint64{}
	for _, node := range nodes {
		if node == nil || node.Deleted || !hasLabel(node.Labels, label) {
			continue
		}
		value, complete := graphTypeCompositeValue(node.Props, keys)
		if !complete {
			if required {
				return fmt.Errorf("graph type violation: node :%s requires key properties %v", label, keys)
			}
			continue
		}
		if prior, ok := seen[value]; ok && prior != node.ID {
			return fmt.Errorf("graph type violation: duplicate unique properties %v on node :%s", keys, label)
		}
		seen[value] = node.ID
	}
	return nil
}

func validateRelationshipGraphTypeUniqueness(rels []*graph.Relationship, typ string, properties []graphTypeProperty, constraints []graphTypeConstraint) error {
	for _, property := range properties {
		if property.Unique || property.Key {
			if err := validateRelUniqueProperties(rels, typ, []string{property.Name}, property.Key); err != nil {
				return err
			}
		}
	}
	for _, constraint := range constraints {
		if constraint.EntityType == "RELATIONSHIP" && constraint.Element == typ && (constraint.Key || constraint.Unique) {
			if err := validateRelUniqueProperties(rels, typ, constraint.Properties, constraint.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateRelUniqueProperties(rels []*graph.Relationship, typ string, keys []string, required bool) error {
	seen := map[string]uint64{}
	for _, rel := range rels {
		if rel == nil || rel.Deleted || rel.Type != typ {
			continue
		}
		value, complete := graphTypeCompositeValue(rel.Props, keys)
		if !complete {
			if required {
				return fmt.Errorf("graph type violation: relationship :%s requires key properties %v", typ, keys)
			}
			continue
		}
		if prior, ok := seen[value]; ok && prior != rel.ID {
			return fmt.Errorf("graph type violation: duplicate unique properties %v on relationship :%s", keys, typ)
		}
		seen[value] = rel.ID
	}
	return nil
}

func graphTypeCompositeValue(properties graph.Properties, keys []string) (string, bool) {
	parts := make([]string, len(keys))
	for i, key := range keys {
		value, ok := properties[key]
		if !ok || value == nil {
			return "", false
		}
		parts[i] = fmt.Sprintf("%T:%#v", value, value)
	}
	return strings.Join(parts, "|"), true
}

func validateGraphTypeProperties(kind, element string, entityID uint64, props graph.Properties, declarations []graphTypeProperty) error {
	for _, declaration := range declarations {
		value, present := props[declaration.Name]
		if (declaration.Required || declaration.Key) && (!present || value == nil) {
			return fmt.Errorf("graph type violation: %s :%s requires property %q", kind, element, declaration.Name)
		}
		if present && value != nil && declaration.Type != "" && !graphTypeValueMatches(value, declaration.Type) {
			entityName, selector := "Node", "label"
			if kind == "relationship" {
				entityName, selector = "Relationship", "type"
			}
			return fmt.Errorf(
				"%s(%d) with %s `%s` required the property `%s` to be of type `%s`, but was of type `%s`.",
				entityName, entityID, selector, element, declaration.Name, graphTypeNeo4jTypeName(declaration.Type), graphTypeRuntimeTypeName(value),
			)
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
	if values, ok := value.([]any); ok {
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
	if _, ok := value.(graph.Float32List); ok {
		return "LIST<FLOAT NOT NULL> NOT NULL"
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
	reflected := reflect.ValueOf(value)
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
