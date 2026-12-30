package db

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// uniqueConstraint is the first persisted schema primitive. Keeping the catalog
// beside the durable store makes it survive restart without changing the graph
// snapshot/WAL format.
type uniqueConstraint struct {
	Name        string         `json:"name"`
	Label       string         `json:"label"`
	Property    string         `json:"property"`
	Properties  []string       `json:"properties,omitempty"`
	Kind        string         `json:"kind,omitempty"`
	EntityType  string         `json:"entityType,omitempty"`
	ValueType   string         `json:"valueType,omitempty"`
	Required    bool           `json:"required,omitempty"`
	Options     map[string]any `json:"options,omitempty"`
	IfNotExists bool           `json:"-"`
}

type propertyIndex struct {
	Name             string         `json:"name"`
	Label            string         `json:"label,omitempty"`
	RelationshipType string         `json:"relationshipType,omitempty"`
	Property         string         `json:"property"`
	Properties       []string       `json:"properties,omitempty"`
	Type             string         `json:"type,omitempty"`
	EntityType       string         `json:"entityType,omitempty"`
	IndexConfig      map[string]any `json:"indexConfig,omitempty"`
	IfNotExists      bool           `json:"-"`
}

const schemaIndexIdentifier = `(?:\x60(?:[^\x60]|\x60\x60)+\x60|[\p{L}_][\p{L}\p{N}\p{M}\p{Pc}]*)`
const schemaIndexList = `(?:` + schemaIndexIdentifier + `|[^)])+`
const constraintCreatePrefix = `(?is)^\s*CREATE\s+CONSTRAINT(?:\s+(` + schemaIndexIdentifier + `))?\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*`

var (
	createUniqueConstraintRE                      = regexp.MustCompile(constraintCreatePrefix + `\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+REQUIRE\s+` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s+IS\s+UNIQUE\s*;?\s*$`)
	createCompositeUniqueConstraintRE             = regexp.MustCompile(constraintCreatePrefix + `\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+REQUIRE\s*\((` + schemaIndexList + `)\)\s+IS\s+UNIQUE\s*;?\s*$`)
	createRelationshipUniqueConstraintRE          = regexp.MustCompile(constraintCreatePrefix + `\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+REQUIRE\s+` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s+IS\s+UNIQUE\s*;?\s*$`)
	createRelationshipCompositeUniqueConstraintRE = regexp.MustCompile(constraintCreatePrefix + `\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+REQUIRE\s*\((` + schemaIndexList + `)\)\s+IS\s+UNIQUE\s*;?\s*$`)
	createRelationshipKeyConstraintRE             = regexp.MustCompile(constraintCreatePrefix + `\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+REQUIRE\s*(?:\((` + schemaIndexList + `)\)|` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `))\s+IS\s+(?:REL(?:ATIONSHIP)?\s+)?KEY\s*;?\s*$`)
	createExistenceConstraintRE                   = regexp.MustCompile(constraintCreatePrefix + `\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+REQUIRE\s+` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s+IS\s+NOT\s+NULL\s*;?\s*$`)
	createRelationshipExistenceConstraintRE       = regexp.MustCompile(constraintCreatePrefix + `\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+REQUIRE\s+` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s+IS\s+NOT\s+NULL\s*;?\s*$`)
	createTypeConstraintRE                        = regexp.MustCompile(constraintCreatePrefix + `\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+REQUIRE\s+` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s+(?:(?:IS\s*(?:::|TYPED)\s*)|::\s*)(.+?)\s*;?\s*$`)
	createRelationshipTypeConstraintRE            = regexp.MustCompile(constraintCreatePrefix + `\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+REQUIRE\s+` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s+(?:(?:IS\s*(?:::|TYPED)\s*)|::\s*)(.+?)\s*;?\s*$`)
	createNodeKeyConstraintRE                     = regexp.MustCompile(constraintCreatePrefix + `\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+REQUIRE\s*(?:\((` + schemaIndexList + `)\)|` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `))\s+IS\s+(?:NODE\s+)?KEY\s*;?\s*$`)
	dropConstraintRE                              = regexp.MustCompile(`(?is)^\s*DROP\s+CONSTRAINT\s+(` + schemaIndexIdentifier + `)(\s+IF\s+EXISTS)?\s*;?\s*$`)
)

type schemaStore interface {
	Load(name string) ([]byte, error)
	Save(name string, data []byte) error
}

type fileSchemaStore struct{ root string }

func (s fileSchemaStore) Load(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.root, name))
}
func (s fileSchemaStore) Save(name string, data []byte) error {
	path := filepath.Join(s.root, name)
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	installed = true
	dir, err := os.Open(s.root)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

type singleFileSchemaStore struct {
	store interface {
		Metadata(string) ([]byte, bool)
		PutMetadata(string, []byte) error
	}
}

func (s singleFileSchemaStore) Load(name string) ([]byte, error) {
	data, ok := s.store.Metadata(name)
	if !ok {
		return nil, os.ErrNotExist
	}
	return data, nil
}

func (s singleFileSchemaStore) Save(name string, data []byte) error {
	return s.store.PutMetadata(name, data)
}

const (
	constraintsCatalogName   = "constraints.json"
	indexesCatalogName       = "indexes.json"
	lookupIndexesCatalogName = "lookup_indexes.json"
	fulltextCatalogName      = "fulltext_indexes.json"
	vectorCatalogName        = "vector_indexes.json"
)

func loadConstraintsFrom(store schemaStore) ([]uniqueConstraint, error) {
	return loadSchemaListFrom[uniqueConstraint](store, constraintsCatalogName, "constraints")
}

func pointIndexCoordinateNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case int:
		return float64(number), true
	case int8:
		return float64(number), true
	case int16:
		return float64(number), true
	case int32:
		return float64(number), true
	case int64:
		return float64(number), true
	case float32:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}

// Neo4j reports the effective spatial bounds for all coordinate reference
// systems in SHOW INDEXES, including values that were not specified in the
// CREATE POINT INDEX statement. Keep these defaults in the durable catalog so
// introspection is stable across reopen and explicit settings override only
// their matching bound.
func defaultPointIndexConfig() map[string]any {
	return map[string]any{
		"spatial.cartesian.min":    []float64{-1_000_000, -1_000_000},
		"spatial.cartesian.max":    []float64{1_000_000, 1_000_000},
		"spatial.cartesian-3d.min": []float64{-1_000_000, -1_000_000, -1_000_000},
		"spatial.cartesian-3d.max": []float64{1_000_000, 1_000_000, 1_000_000},
		"spatial.wgs-84.min":       []float64{-180, -90},
		"spatial.wgs-84.max":       []float64{180, 90},
		"spatial.wgs-84-3d.min":    []float64{-180, -90, -1_000_000},
		"spatial.wgs-84-3d.max":    []float64{180, 90, 1_000_000},
	}
}

func effectivePointIndexConfig(config map[string]any) map[string]any {
	effective := defaultPointIndexConfig()
	for key, value := range normalizeIndexConfig(config) {
		effective[key] = value
	}
	return effective
}

func normalizeSchemaIdentifier(identifier string) string {
	identifier = strings.TrimSpace(identifier)
	if len(identifier) >= 2 && identifier[0] == '`' && identifier[len(identifier)-1] == '`' {
		return strings.ReplaceAll(identifier[1:len(identifier)-1], "``", "`")
	}
	return identifier
}

func persistConstraintsTo(store schemaStore, constraints []uniqueConstraint) error {
	return persistSchemaListTo(store, constraintsCatalogName, constraints)
}

func loadIndexesFrom(store schemaStore) ([]propertyIndex, error) {
	indexes, err := loadSchemaListFrom[propertyIndex](store, indexesCatalogName, "indexes")
	if err != nil {
		return nil, err
	}
	for i := range indexes {
		indexes[i].IndexConfig = normalizeIndexConfig(indexes[i].IndexConfig)
		if strings.EqualFold(indexes[i].Type, "POINT") {
			indexes[i].IndexConfig = effectivePointIndexConfig(indexes[i].IndexConfig)
		}
	}
	return indexes, nil
}

func loadLookupIndexesFrom(store schemaStore) ([]propertyIndex, error) {
	_, err := store.Load(lookupIndexesCatalogName)
	if os.IsNotExist(err) {
		defaults := []propertyIndex{
			{Name: "gql_lookup_node", Type: "LOOKUP", EntityType: "NODE"},
			{Name: "gql_lookup_relationship", Type: "LOOKUP", EntityType: "RELATIONSHIP"},
		}
		if err := persistSchemaListTo(store, lookupIndexesCatalogName, defaults); err != nil {
			return nil, fmt.Errorf("initialize token lookup indexes: %w", err)
		}
		return defaults, nil
	}
	if err != nil {
		return nil, err
	}
	indexes, err := loadSchemaListFrom[propertyIndex](store, lookupIndexesCatalogName, "token lookup indexes")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	seenNames := map[string]bool{}
	for _, index := range indexes {
		entity := strings.ToUpper(index.EntityType)
		nameKey := strings.ToLower(index.Name)
		if !strings.EqualFold(index.Type, "LOOKUP") || index.Name == "" || (entity != "NODE" && entity != "RELATIONSHIP") || seen[entity] || seenNames[nameKey] {
			return nil, fmt.Errorf("load token lookup indexes: invalid or duplicate %s index", entity)
		}
		seen[entity] = true
		seenNames[nameKey] = true
	}
	return indexes, nil
}

func persistIndexesTo(store schemaStore, indexes []propertyIndex) error {
	return persistSchemaListTo(store, indexesCatalogName, indexes)
}

func loadFulltextIndexesFrom(store schemaStore) ([]graph.FulltextIndex, error) {
	return loadSchemaListFrom[graph.FulltextIndex](store, fulltextCatalogName, "full-text indexes")
}
func loadVectorIndexesFrom(store schemaStore) ([]graph.VectorIndex, error) {
	return loadSchemaListFrom[graph.VectorIndex](store, vectorCatalogName, "vector indexes")
}

const schemaCatalogVersion = 1

type schemaCatalog[T any] struct {
	Version int `json:"version"`
	Entries []T `json:"entries"`
}

func persistSchemaListTo[T any](store schemaStore, name string, values []T) error {
	b, err := marshalSchemaList(values)
	if err != nil {
		return err
	}
	return store.Save(name, b)
}

func marshalSchemaList[T any](values []T) ([]byte, error) {
	return json.MarshalIndent(schemaCatalog[T]{Version: schemaCatalogVersion, Entries: values}, "", "  ")
}

func loadSchemaListFrom[T any](store schemaStore, name, label string) ([]T, error) {
	b, err := store.Load(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(b))
	if strings.HasPrefix(trimmed, "[") {
		var legacy []T
		if err := json.Unmarshal(b, &legacy); err != nil {
			return nil, fmt.Errorf("load %s: %w", label, err)
		}
		if err := persistSchemaListTo(store, name, legacy); err != nil {
			return nil, fmt.Errorf("migrate %s catalog: %w", label, err)
		}
		return legacy, nil
	}
	var catalog schemaCatalog[T]
	if err := json.Unmarshal(b, &catalog); err != nil {
		return nil, fmt.Errorf("load %s: %w", label, err)
	}
	if catalog.Version != schemaCatalogVersion {
		return nil, fmt.Errorf("load %s: unsupported catalog version %d", label, catalog.Version)
	}
	return catalog.Entries, nil
}

func constraintStatement(src string) (uniqueConstraint, bool, error) {
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(src)), "CREATE CONSTRAINT") {
		if err := validateConstraintAliasBindings(src); err != nil {
			return uniqueConstraint{}, true, err
		}
		src = constraintSinglePropertyRE.ReplaceAllString(src, "REQUIRE $1 ")
	}
	if m := createRelationshipKeyConstraintRE.FindStringSubmatch(src); m != nil {
		properties := []string{}
		if strings.TrimSpace(m[4]) != "" {
			parsed, err := parseConstraintPropertyRefs(m[4], 1)
			if err != nil {
				return uniqueConstraint{}, true, err
			}
			properties = parsed
		} else {
			properties = []string{normalizeSchemaIdentifier(m[5])}
		}
		return uniqueConstraint{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: normalizeSchemaIdentifier(m[3]), Properties: properties, Kind: "RELATIONSHIP_KEY", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createRelationshipTypeConstraintRE.FindStringSubmatch(src); m != nil {
		valueType := canonicalConstraintPropertyType(m[5])
		if !validConstraintPropertyType(valueType) {
			return uniqueConstraint{}, true, fmt.Errorf("unsupported property constraint type %q", valueType)
		}
		return uniqueConstraint{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: normalizeSchemaIdentifier(m[3]), Property: normalizeSchemaIdentifier(m[4]), Kind: "RELATIONSHIP_PROPERTY_TYPE", EntityType: "RELATIONSHIP", ValueType: valueType, Required: strings.HasSuffix(valueType, " NOT NULL")}, true, nil
	}
	if m := createRelationshipCompositeUniqueConstraintRE.FindStringSubmatch(src); m != nil {
		properties, err := parseConstraintProperties(m[4])
		if err != nil {
			return uniqueConstraint{}, true, err
		}
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Properties: properties, Kind: "RELATIONSHIP_UNIQUENESS", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createRelationshipUniqueConstraintRE.FindStringSubmatch(src); m != nil {
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Kind: "RELATIONSHIP_UNIQUENESS", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createCompositeUniqueConstraintRE.FindStringSubmatch(src); m != nil {
		properties, err := parseConstraintProperties(m[4])
		if err != nil {
			return uniqueConstraint{}, true, err
		}
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Properties: properties, Kind: "NODE_UNIQUENESS", EntityType: "NODE"}, true, nil
	}
	if m := createUniqueConstraintRE.FindStringSubmatch(src); m != nil {
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Kind: "PROPERTY_UNIQUENESS"}, true, nil
	}
	if m := createExistenceConstraintRE.FindStringSubmatch(src); m != nil {
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Kind: "NODE_PROPERTY_EXISTENCE"}, true, nil
	}
	if m := createRelationshipExistenceConstraintRE.FindStringSubmatch(src); m != nil {
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Kind: "RELATIONSHIP_PROPERTY_EXISTENCE", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createTypeConstraintRE.FindStringSubmatch(src); m != nil {
		valueType := canonicalConstraintPropertyType(m[5])
		if !validConstraintPropertyType(valueType) {
			return uniqueConstraint{}, true, fmt.Errorf("unsupported property constraint type %q", valueType)
		}
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Kind: "NODE_PROPERTY_TYPE", ValueType: valueType, Required: strings.HasSuffix(valueType, " NOT NULL")}, true, nil
	}
	if m := createNodeKeyConstraintRE.FindStringSubmatch(src); m != nil {
		var properties []string
		if strings.TrimSpace(m[4]) != "" {
			parsed, err := parseConstraintPropertyRefs(m[4], 1)
			if err != nil {
				return uniqueConstraint{}, true, err
			}
			properties = parsed
		} else {
			properties = []string{normalizeSchemaIdentifier(m[5])}
		}
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Properties: properties, Kind: "NODE_KEY"}, true, nil
	}
	upper := strings.ToUpper(strings.TrimSpace(src))
	if strings.HasPrefix(upper, "CREATE CONSTRAINT") {
		return uniqueConstraint{}, true, fmt.Errorf("unsupported constraint syntax")
	}
	return uniqueConstraint{}, false, nil
}

var (
	constraintStatementPrefixRE = regexp.MustCompile(constraintCreatePrefix)
	constraintRequireKeywordRE  = regexp.MustCompile(`(?is)\bREQUIRE\b`)
	constraintSinglePropertyRE  = regexp.MustCompile(`(?is)\bREQUIRE\s*\(\s*(` + schemaIndexIdentifier + `\s*\.\s*` + schemaIndexIdentifier + `)\s*\)`)
	constraintNodeBindingRE     = regexp.MustCompile(`(?is)\bFOR\s*\(\s*(` + schemaIndexIdentifier + `)\s*(?::|\bIS\b)\s*` + schemaIndexIdentifier)
	constraintRelBindingRE      = regexp.MustCompile(`(?is)\bFOR\s*\(\s*\)\s*-\[\s*(` + schemaIndexIdentifier + `)\s*(?::|\bIS\b)\s*` + schemaIndexIdentifier)
	constraintPropertyRefRE     = regexp.MustCompile(`(?is)(` + schemaIndexIdentifier + `)\s*\.\s*` + schemaIndexIdentifier)
)

func validateConstraintAliasBindings(source string) error {
	prefix := constraintStatementPrefixRE.FindStringIndex(source)
	if prefix == nil {
		return nil // The regular constraint parser will report malformed syntax.
	}
	require := constraintRequireKeywordRE.FindStringIndex(source)
	forClause := regexp.MustCompile(`(?is)\bFOR\s*`).FindStringIndex(source)
	if require == nil || forClause == nil || forClause[0] >= require[0] {
		return nil
	}
	requireIndex := require[0]
	forSource := source[forClause[0]:requireIndex]
	pattern := constraintNodeBindingRE
	if strings.Contains(forSource, "-[") {
		pattern = constraintRelBindingRE
	}
	match := pattern.FindStringSubmatch(forSource)
	if len(match) < 2 {
		return nil
	}
	forAlias := normalizeSchemaIdentifier(match[1])
	for _, propertyMatch := range constraintPropertyRefRE.FindAllStringSubmatch(source[requireIndex:], -1) {
		requireAlias := normalizeSchemaIdentifier(propertyMatch[1])
		if requireAlias != forAlias {
			return fmt.Errorf("constraint variable %q in REQUIRE does not match FOR variable %q", requireAlias, forAlias)
		}
	}
	return nil
}

func validConstraintPropertyType(valueType string) bool {
	return valueType == "LIST" || validGraphTypeType(valueType)
}

func canonicalConstraintPropertyType(valueType string) string {
	valueType = normalizeGraphTypeName(valueType)
	if strings.HasSuffix(valueType, " NOT NULL") {
		base := strings.TrimSpace(strings.TrimSuffix(valueType, " NOT NULL"))
		return canonicalConstraintPropertyType(base) + " NOT NULL"
	}
	switch valueType {
	case "DATETIME":
		return "ZONED DATETIME"
	case "TIME":
		return "ZONED TIME"
	default:
		return valueType
	}
}

func parseConstraintProperties(raw string) ([]string, error) {
	return parseConstraintPropertyRefs(raw, 2)
}

func parseConstraintPropertyRefs(raw string, minimum int) ([]string, error) {
	partRE := regexp.MustCompile(`(?is)^\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*$`)
	// Property identifiers may be backtick-quoted and contain commas. Reuse the
	// schema-list splitter so only commas outside identifiers delimit entries.
	parts := splitGraphTypeItems(raw)
	properties := make([]string, 0, len(parts))
	for _, part := range parts {
		m := partRE.FindStringSubmatch(part)
		if m == nil {
			return nil, fmt.Errorf("invalid constraint property expression %q", strings.TrimSpace(part))
		}
		properties = append(properties, normalizeSchemaIdentifier(m[1]))
	}
	if len(properties) < minimum {
		if minimum == 1 {
			return nil, fmt.Errorf("key constraint requires at least one property")
		}
		return nil, fmt.Errorf("composite constraint requires at least two properties")
	}
	return properties, nil
}

func validateConstraints(g *graph.Graph, constraints []uniqueConstraint) error {
	for _, c := range constraints {
		if c.EntityType == "RELATIONSHIP" || strings.HasPrefix(c.Kind, "RELATIONSHIP_") {
			seen := make(map[string]uint64)
			for _, r := range g.Rels() {
				if r.Deleted || r.Type != c.Label {
					continue
				}
				switch c.Kind {
				case "RELATIONSHIP_PROPERTY_EXISTENCE":
					v, ok := r.Props[c.Property]
					if !ok || v == nil {
						return relationshipPropertiesRequired(r, c.Label, []string{c.Property})
					}
				case "RELATIONSHIP_PROPERTY_TYPE":
					v, ok := r.Props[c.Property]
					if c.Required && (!ok || v == nil) {
						return relationshipPropertiesRequired(r, c.Label, []string{c.Property})
					}
					if ok && v != nil && !propertyMatchesType(v, c.ValueType) {
						return fmt.Errorf("RELATIONSHIP (%d) with type '%s' must have the property %s with value type %s.",
							r.ID, c.Label, quoteConstraintProperty(c.Property), graphTypeNeo4jTypeName(c.ValueType))
					}
				case "RELATIONSHIP_KEY", "RELATIONSHIP_UNIQUENESS":
					properties := c.Properties
					if len(properties) == 0 {
						properties = []string{c.Property}
					}
					parts := make([]string, len(properties))
					missingProperties := make([]string, 0, len(properties))
					for i, property := range properties {
						v, ok := r.Props[property]
						if !ok || v == nil {
							missingProperties = append(missingProperties, property)
							continue
						}
						parts[i] = fmt.Sprintf("%T:%v", v, v)
					}
					if len(missingProperties) > 0 {
						if c.Kind == "RELATIONSHIP_KEY" {
							return relationshipPropertiesRequired(r, c.Label, properties)
						}
						continue
					}
					key := strings.Join(parts, "|")
					if prior, exists := seen[key]; exists && prior != r.ID {
						return relationshipUniquenessViolation(g, prior, c.Label, properties)
					}
					seen[key] = r.ID
				}
			}
			continue
		}
		seen := make(map[string]uint64)
		for _, n := range g.Nodes() {
			if n.Deleted || !hasLabel(n.Labels, c.Label) {
				continue
			}
			if c.Kind == "NODE_KEY" || c.Kind == "NODE_UNIQUENESS" {
				parts := make([]string, len(c.Properties))
				missingProperties := make([]string, 0, len(c.Properties))
				for i, property := range c.Properties {
					v, ok := n.Props[property]
					if !ok || v == nil {
						if c.Kind == "NODE_UNIQUENESS" {
							missingProperties = append(missingProperties, property)
							continue
						}
						missingProperties = append(missingProperties, property)
						continue
					}
					parts[i] = fmt.Sprintf("%T:%v", v, v)
				}
				if len(missingProperties) > 0 {
					if c.Kind == "NODE_KEY" {
						return nodePropertiesRequired(n, c.Label, c.Properties)
					}
					continue
				}
				key := strings.Join(parts, "|")
				if prior, exists := seen[key]; exists && prior != n.ID {
					return nodeUniquenessViolation(g, prior, c.Label, c.Properties)
				}
				seen[key] = n.ID
				continue
			}
			v, ok := n.Props[c.Property]
			if c.Kind == "NODE_PROPERTY_EXISTENCE" {
				if !ok || v == nil {
					return nodePropertiesRequired(n, c.Label, []string{c.Property})
				}
				continue
			}
			if c.Kind == "NODE_PROPERTY_TYPE" {
				if c.Required && (!ok || v == nil) {
					return nodePropertiesRequired(n, c.Label, []string{c.Property})
				}
				if ok && v != nil && !propertyMatchesType(v, c.ValueType) {
					return fmt.Errorf("NODE (%d) with label '%s' must have the property %s with value type %s.",
						n.ID, c.Label, quoteConstraintProperty(c.Property), graphTypeNeo4jTypeName(c.ValueType))
				}
				continue
			}
			if !ok || v == nil {
				continue // Neo4j uniqueness constraints allow missing/null values.
			}
			key := fmt.Sprintf("%T:%v", v, v)
			if prior, exists := seen[key]; exists && prior != n.ID {
				return nodeUniquenessViolation(g, prior, c.Label, []string{c.Property})
			}
			seen[key] = n.ID
		}
	}
	return nil
}

func relationshipPropertiesRequired(rel *graph.Relationship, relationshipType string, properties []string) error {
	return fmt.Errorf("RELATIONSHIP (%d) with type '%s' must have the following properties: %s.",
		rel.ID, relationshipType, quoteConstraintProperties(properties))
}

func nodePropertiesRequired(node *graph.Node, label string, properties []string) error {
	return fmt.Errorf("NODE (%d) with label '%s' must have the following properties: %s.",
		node.ID, label, quoteConstraintProperties(properties))
}

func relationshipUniquenessViolation(g *graph.Graph, existingID uint64, relationshipType string, properties []string) error {
	for _, relationship := range g.Rels() {
		if relationship.ID == existingID {
			return fmt.Errorf("Property uniqueness constraint violated: Relationship(%d) already exists with type `%s` and %s.",
				relationship.ID, relationshipType, formatConstraintProperties(relationship.Props, properties))
		}
	}
	return fmt.Errorf("Property uniqueness constraint violated: relationship with type `%s` already exists for %s.",
		relationshipType, strings.Join(quoteConstraintPropertyList(properties), ", "))
}

func nodeUniquenessViolation(g *graph.Graph, existingID uint64, label string, properties []string) error {
	for _, node := range g.Nodes() {
		if node.ID == existingID {
			return fmt.Errorf("Property uniqueness constraint violated: Node(%d) already exists with label `%s` and %s.",
				node.ID, label, formatConstraintProperties(node.Props, properties))
		}
	}
	return fmt.Errorf("Property uniqueness constraint violated: node with label `%s` already exists for %s.",
		label, strings.Join(quoteConstraintPropertyList(properties), ", "))
}

func quoteConstraintProperty(property string) string {
	return "`" + strings.ReplaceAll(property, "`", "``") + "`"
}

func quoteConstraintPropertyList(properties []string) []string {
	quoted := make([]string, len(properties))
	for index, property := range properties {
		quoted[index] = quoteConstraintProperty(property)
	}
	return quoted
}

func quoteConstraintProperties(properties []string) string {
	return strings.Join(quoteConstraintPropertyList(properties), ", ")
}

func formatConstraintProperties(properties graph.Properties, names []string) string {
	parts := make([]string, len(names))
	for index, name := range names {
		parts[index] = quoteConstraintProperty(name) + " = " + formatConstraintValue(properties[name])
	}
	if len(parts) == 1 {
		return "property " + parts[0]
	}
	return "properties " + strings.Join(parts, ", ")
}

func formatConstraintValue(value any) string {
	switch value := value.(type) {
	case string:
		return "'" + strings.ReplaceAll(value, "'", "\\'") + "'"
	case []any:
		items := make([]string, len(value))
		for index, item := range value {
			items[index] = formatConstraintValue(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	default:
		return fmt.Sprint(value)
	}
}

func propertyMatchesType(value any, want string) bool {
	want = normalizeGraphTypeName(want)
	want = strings.TrimSpace(strings.TrimSuffix(want, " NOT NULL"))
	return graphTypeValueMatches(value, want)
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}
