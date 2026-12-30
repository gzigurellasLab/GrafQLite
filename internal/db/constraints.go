package db

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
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
	createPropertyIndexRE                         = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)\s*;?\s*$`)
	createRelationshipPropertyIndexRE             = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)\s*;?\s*$`)
	createCompositePropertyIndexRE                = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+ON\s*\((` + schemaIndexList + `)\)\s*;?\s*$`)
	createCompositeRelationshipPropertyIndexRE    = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+ON\s*\((` + schemaIndexList + `)\)\s*;?\s*$`)
	createPointIndexRE                            = regexp.MustCompile(`(?is)^\s*CREATE\s+POINT\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)(?:\s+OPTIONS\s*(?:\{(.*)\}|\$([\p{L}_][\p{L}\p{N}_]*)))?\s*;?\s*$`)
	createCompositePointIndexRE                   = regexp.MustCompile(`(?is)^\s*CREATE\s+POINT\s+INDEX\b.*\bON\s*\([^)]*,`)
	createRelationshipPointIndexRE                = regexp.MustCompile(`(?is)^\s*CREATE\s+POINT\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)(?:\s+OPTIONS\s*(?:\{(.*)\}|\$([\p{L}_][\p{L}\p{N}_]*)))?\s*;?\s*$`)
	createTextIndexRE                             = regexp.MustCompile(`(?is)^\s*CREATE\s+TEXT\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)\s*;?\s*$`)
	createTextRelIndexRE                          = regexp.MustCompile(`(?is)^\s*CREATE\s+TEXT\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)\s*;?\s*$`)
	createNodeLookupIndexRE                       = regexp.MustCompile(`(?is)^\s*CREATE\s+LOOKUP\s+INDEX(?:\s+(` + schemaIndexIdentifier + `))?(?:\s+(IF\s+NOT\s+EXISTS))?\s+FOR\s*\(\s*(` + schemaIndexIdentifier + `)\s*\)\s+ON\s+EACH\s+LABELS\s*\(\s*(` + schemaIndexIdentifier + `)\s*\)\s*;?\s*$`)
	createRelationshipLookupIndexRE               = regexp.MustCompile(`(?is)^\s*CREATE\s+LOOKUP\s+INDEX(?:\s+(` + schemaIndexIdentifier + `))?(?:\s+(IF\s+NOT\s+EXISTS))?\s+FOR\s*\(\s*\)\s*-\[\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+ON\s+EACH\s+TYPE\s*\(\s*(` + schemaIndexIdentifier + `)\s*\)\s*;?\s*$`)
	dropIndexRE                                   = regexp.MustCompile(`(?is)^\s*DROP\s+INDEX\s+(` + schemaIndexIdentifier + `)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	createFulltextIndexRE                         = regexp.MustCompile(`(?is)^\s*CREATE\s+FULLTEXT\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*(?:` + schemaIndexIdentifier + `)\s*:\s*([^)]*)\)\s+ON\s+EACH\s+\[([^]]+)\](?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	createFulltextRelIndexRE                      = regexp.MustCompile(`(?is)^\s*CREATE\s+FULLTEXT\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*(?:` + schemaIndexIdentifier + `)\s*:\s*([^]]+)\]\s*-\(\s*\)\s+ON\s+EACH\s+\[([^]]+)\](?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	createVectorRelIndexRE                        = regexp.MustCompile(`(?is)^\s*CREATE\s+VECTOR\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*` + schemaIndexIdentifier + `\s*:\s*([^]]+)\]\s*-\(\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)(?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	createVectorIndexRE                           = regexp.MustCompile(`(?is)^\s*CREATE\s+VECTOR\s+INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*(?:` + schemaIndexIdentifier + `)\s*:\s*((?:` + schemaIndexIdentifier + `)(?:\s*\|\s*` + schemaIndexIdentifier + `)*)\s*\)\s+ON\s*\(\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)(?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	dropFulltextIndexRE                           = regexp.MustCompile(`(?is)^\s*DROP\s+FULLTEXT\s+INDEX\s+(` + schemaIndexIdentifier + `)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	createEscapedRangeNodeIndexRE                 = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*(` + schemaIndexIdentifier + `)\s*:\s*(` + schemaIndexIdentifier + `)\s*\)\s+ON\s*\((` + schemaIndexList + `)\)\s*;?\s*$`)
	createEscapedRangeRelationshipIndexRE         = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+(` + schemaIndexIdentifier + `)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*(` + schemaIndexIdentifier + `)\s*:\s*(` + schemaIndexIdentifier + `)\s*\]\s*-\(\s*\)\s+ON\s*\((` + schemaIndexList + `)\)\s*;?\s*$`)
	dropVectorIndexRE                             = regexp.MustCompile(`(?is)^\s*DROP\s+VECTOR\s+INDEX\s+(` + schemaIndexIdentifier + `)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	dropLookupIndexRE                             = regexp.MustCompile(`(?is)^\s*DROP\s+LOOKUP\s+INDEX\s+(` + schemaIndexIdentifier + `)(\s+IF\s+EXISTS)?\s*;?\s*$`)
)

func constraintCatalogPath(root string) string { return filepath.Join(root, "constraints.json") }
func indexCatalogPath(root string) string      { return filepath.Join(root, "indexes.json") }
func fulltextCatalogPath(root string) string   { return filepath.Join(root, "fulltext_indexes.json") }
func vectorCatalogPath(root string) string     { return filepath.Join(root, "vector_indexes.json") }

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

func loadConstraints(root string) ([]uniqueConstraint, error) {
	return loadConstraintsFrom(fileSchemaStore{root: root})
}

func loadConstraintsFrom(store schemaStore) ([]uniqueConstraint, error) {
	return loadSchemaListFrom[uniqueConstraint](store, constraintsCatalogName, "constraints")
}

func fulltextIndexStatement(src string) (graph.FulltextIndex, bool, error) {
	if m := createFulltextRelIndexRE.FindStringSubmatch(src); m != nil {
		types, err := parseFulltextNames(m[3], "relationship type")
		if err != nil {
			return graph.FulltextIndex{}, true, err
		}
		properties, err := parseFulltextProperties(m[4])
		if err != nil {
			return graph.FulltextIndex{}, true, err
		}
		analyzer := fulltextAnalyzerOption(m[5])
		return graph.FulltextIndex{Name: normalizeSchemaIdentifier(m[1]), RelationshipTypes: types, Properties: properties, EntityType: "RELATIONSHIP", Analyzer: analyzer, EventuallyConsistent: fulltextEventuallyConsistentOption(m[5]), IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
	}
	if m := createFulltextIndexRE.FindStringSubmatch(src); m != nil {
		labels, err := parseFulltextNames(m[3], "label")
		if err != nil {
			return graph.FulltextIndex{}, true, err
		}
		properties, err := parseFulltextProperties(m[4])
		if err != nil {
			return graph.FulltextIndex{}, true, err
		}
		analyzer := fulltextAnalyzerOption(m[5])
		return graph.FulltextIndex{Name: normalizeSchemaIdentifier(m[1]), Labels: labels, Properties: properties, Analyzer: analyzer, EventuallyConsistent: fulltextEventuallyConsistentOption(m[5]), IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(src)), "CREATE FULLTEXT INDEX") {
		return graph.FulltextIndex{}, true, fmt.Errorf("unsupported full-text index syntax")
	}
	return graph.FulltextIndex{}, false, nil
}

func parseFulltextNames(src, kind string) ([]string, error) {
	var names []string
	seen := make(map[string]bool)
	identifierRE := regexp.MustCompile(`(?is)^\s*(` + schemaIndexIdentifier + `)\s*$`)
	for _, part := range splitSchemaIdentifierList(src, '|') {
		match := identifierRE.FindStringSubmatch(part)
		if match == nil {
			return nil, fmt.Errorf("unsupported full-text %s expression %q", kind, part)
		}
		name := normalizeSchemaIdentifier(match[1])
		if seen[name] {
			return nil, fmt.Errorf("duplicate full-text %s %q", kind, name)
		}
		seen[name] = true
		names = append(names, name)
	}
	return names, nil
}

func parseFulltextProperties(src string) ([]string, error) {
	var properties []string
	propertyRE := regexp.MustCompile(`(?is)^\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*$`)
	for _, part := range splitGraphTypeItems(src) {
		match := propertyRE.FindStringSubmatch(part)
		if match == nil {
			return nil, fmt.Errorf("unsupported full-text property expression %q", part)
		}
		properties = append(properties, normalizeSchemaIdentifier(match[1]))
	}
	return properties, nil
}

func splitSchemaIdentifierList(source string, separator byte) []string {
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
		if source[index] == separator && !quoted {
			parts = append(parts, strings.TrimSpace(source[start:index]))
			start = index + 1
		}
	}
	parts = append(parts, strings.TrimSpace(source[start:]))
	return parts
}

func fulltextAnalyzerOption(options string) string {
	if am := regexp.MustCompile(`(?is)fulltext\.analyzer[^:]*:\s*['"` + "`" + `]?([^'"` + "`" + `}\s]+)`).FindStringSubmatch(options); am != nil {
		return am[1]
	}
	return ""
}

func fulltextEventuallyConsistentOption(options string) bool {
	if m := regexp.MustCompile(`(?is)fulltext\.eventually_consistent[^:]*:\s*(true|false)`).FindStringSubmatch(options); m != nil {
		return strings.EqualFold(m[1], "true")
	}
	return false
}

func vectorIndexStatement(src string) (graph.VectorIndex, bool, error) {
	filterProperties, source, err := parseVectorFilterProperties(src)
	if err != nil {
		return graph.VectorIndex{}, true, err
	}
	if m := createVectorRelIndexRE.FindStringSubmatch(source); m != nil {
		if err := validateVectorIndexConfigKeys(m[5]); err != nil {
			return graph.VectorIndex{}, true, err
		}
		dimensions, similarity, quantization, quantizationType, hnswM, hnswEF, err := parseVectorIndexOptions(m[5])
		if err != nil {
			return graph.VectorIndex{}, true, err
		}
		types, err := parseFulltextNames(m[3], "relationship type")
		if err != nil || len(types) == 0 {
			if err == nil {
				err = fmt.Errorf("vector relationship indexes require at least one relationship type")
			}
			return graph.VectorIndex{}, true, err
		}
		expansion, err := parseVectorDefaultSearchExpansionFactor(m[5])
		if err != nil {
			return graph.VectorIndex{}, true, err
		}
		return graph.VectorIndex{Name: normalizeSchemaIdentifier(m[1]), RelationshipTypes: types, EntityType: "RELATIONSHIP", Property: normalizeSchemaIdentifier(m[4]), FilterProperties: filterProperties, Dimensions: dimensions, Similarity: similarity, QuantizationEnabled: quantization, QuantizationType: quantizationType, DefaultSearchExpansionFactor: expansion, HNSWM: hnswM, HNSWEFConstruction: hnswEF, IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
	}
	if m := createVectorIndexRE.FindStringSubmatch(source); m != nil {
		if err := validateVectorIndexConfigKeys(m[5]); err != nil {
			return graph.VectorIndex{}, true, err
		}
		dimensions, similarity, quantization, quantizationType, hnswM, hnswEF, err := parseVectorIndexOptions(m[5])
		if err != nil {
			return graph.VectorIndex{}, true, err
		}
		expansion, err := parseVectorDefaultSearchExpansionFactor(m[5])
		if err != nil {
			return graph.VectorIndex{}, true, err
		}
		labels, err := parseFulltextNames(m[3], "label")
		if err != nil || len(labels) == 0 {
			if err == nil {
				err = fmt.Errorf("vector node indexes require at least one label")
			}
			return graph.VectorIndex{}, true, err
		}
		return graph.VectorIndex{Name: normalizeSchemaIdentifier(m[1]), Label: labels[0], Labels: labels, Property: normalizeSchemaIdentifier(m[4]), FilterProperties: filterProperties, Dimensions: dimensions, Similarity: similarity, QuantizationEnabled: quantization, QuantizationType: quantizationType, DefaultSearchExpansionFactor: expansion, HNSWM: hnswM, HNSWEFConstruction: hnswEF, IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(src)), "CREATE VECTOR INDEX") {
		return graph.VectorIndex{}, true, fmt.Errorf("unsupported vector index syntax")
	}
	return graph.VectorIndex{}, false, nil
}

var supportedVectorIndexConfigKeys = map[string]struct{}{
	"vector.dimensions":                      {},
	"vector.similarity_function":             {},
	"vector.quantization.enabled":            {},
	"vector.quantization.type":               {},
	"vector.default_search_expansion_factor": {},
	"vector.hnsw.m":                          {},
	"vector.hnsw.ef_construction":            {},
}

func validateVectorIndexConfigKeys(options string) error {
	indexConfig := regexp.MustCompile(`(?is)\bindexConfig\s*:\s*\{([^}]*)\}`).FindStringSubmatch(options)
	if indexConfig == nil {
		return nil
	}
	for _, entry := range splitSchemaIdentifierList(indexConfig[1], ',') {
		separator := strings.IndexByte(entry, ':')
		if separator < 0 {
			return fmt.Errorf("invalid vector index configuration entry %q", strings.TrimSpace(entry))
		}
		key := strings.Trim(strings.TrimSpace(entry[:separator]), "'\"`")
		if _, supported := supportedVectorIndexConfigKeys[key]; !supported {
			return fmt.Errorf("unknown vector index configuration setting %q", key)
		}
	}
	return nil
}

func parseVectorDefaultSearchExpansionFactor(options string) (float64, error) {
	m := regexp.MustCompile(`(?is)vector\.default_search_expansion_factor[^:]*:\s*([^,}\s]+)`).FindStringSubmatch(options)
	if m == nil {
		return 0, nil
	}
	raw := strings.TrimSpace(m[1])
	if strings.HasPrefix(raw, "'") || strings.HasPrefix(raw, "\"") || strings.EqualFold(raw, "true") || strings.EqualFold(raw, "false") {
		return 0, fmt.Errorf("vector.default_search_expansion_factor must be a number")
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 1 || value > 10000 {
		return 0, fmt.Errorf("'vector.default_search_expansion_factor' must be between 1.0 and 10000.0 inclusively; numeric value %s is outside the required range", raw)
	}
	return value, nil
}

// parseVectorFilterProperties extracts the optional Cypher 25 WITH property
// list and validates that it refers to the same variable as the vector key.
func parseVectorFilterProperties(src string) ([]string, string, error) {
	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(src)), "CREATE VECTOR INDEX") {
		return nil, src, nil
	}
	withRE := regexp.MustCompile(`(?is)\s+WITH\s*\[([^\]]*)\]`)
	matches := withRE.FindAllStringSubmatchIndex(src, -1)
	if len(matches) == 0 {
		return nil, src, nil
	}
	if len(matches) != 1 {
		return nil, src, fmt.Errorf("vector index supports one WITH property list")
	}
	m := matches[0]
	body := src[m[2]:m[3]]
	propertyRE := regexp.MustCompile(`(?is)^\s*(` + schemaIndexIdentifier + `)\s*\.\s*(` + schemaIndexIdentifier + `)\s*$`)
	var variable string
	seen := map[string]bool{}
	properties := make([]string, 0)
	for _, item := range splitSchemaIdentifierList(body, ',') {
		part := propertyRE.FindStringSubmatch(item)
		if part == nil {
			return nil, src, fmt.Errorf("invalid vector index WITH property %q", strings.TrimSpace(item))
		}
		itemVariable := normalizeSchemaIdentifier(part[1])
		property := normalizeSchemaIdentifier(part[2])
		if variable == "" {
			variable = itemVariable
		} else if variable != itemVariable {
			return nil, src, fmt.Errorf("vector index WITH properties must use one variable")
		}
		if seen[property] {
			return nil, src, fmt.Errorf("duplicate vector index WITH property %q", property)
		}
		seen[property] = true
		properties = append(properties, property)
	}
	indexedVariableRE := regexp.MustCompile(`(?is)\bON\s*\(\s*(` + schemaIndexIdentifier + `)\s*\.`)
	indexed := indexedVariableRE.FindStringSubmatch(src)
	if indexed == nil || normalizeSchemaIdentifier(indexed[1]) != variable {
		return nil, src, fmt.Errorf("vector index WITH properties must use the indexed entity variable")
	}
	indexedPropertyRE := regexp.MustCompile(`(?is)\bON\s*\(\s*(` + schemaIndexIdentifier + `)\s*\.\s*(` + schemaIndexIdentifier + `)\s*\)`)
	indexedProperty := indexedPropertyRE.FindStringSubmatch(src)
	if indexedProperty == nil {
		return nil, src, fmt.Errorf("vector index WITH properties require a valid indexed property")
	}
	indexedPropertyName := normalizeSchemaIdentifier(indexedProperty[2])
	if seen[indexedPropertyName] {
		return nil, src, fmt.Errorf("vector index WITH property %q duplicates the vector property", indexedPropertyName)
	}
	stripped := src[:m[0]] + src[m[1]:]
	return properties, stripped, nil
}

func parseVectorIndexOptions(options string) (int, string, *bool, string, int, int, error) {
	dimensions := 0
	if value, present, err := parseBoundedVectorIntegerOption(options, "vector.dimensions", 1, 4096); err != nil {
		return 0, "", nil, "", 0, 0, err
	} else if present {
		dimensions = value
	}
	similarity := "cosine"
	if sm := regexp.MustCompile(`(?is)vector\.similarity_function[^:]*:\s*['"` + "`" + `]?([^'"` + "`" + `}\s]+)`).FindStringSubmatch(options); sm != nil {
		similarity = strings.ToLower(sm[1])
	}
	switch similarity {
	case "cosine", "euclidean", "l2", "inner_product":
	default:
		return 0, "", nil, "", 0, 0, fmt.Errorf("unsupported vector similarity function %q", similarity)
	}
	quantization, quantizationType, hnswM, hnswEF, err := parseVectorOptions(options)
	return dimensions, similarity, quantization, quantizationType, hnswM, hnswEF, err
}

func parseBoundedVectorIntegerOption(options, key string, minimum, maximum int) (int, bool, error) {
	pattern := regexp.MustCompile(`(?is)` + regexp.QuoteMeta(key) + `[^:]*:\s*([^,}\s]+)`)
	match := pattern.FindStringSubmatch(options)
	if match == nil {
		return 0, false, nil
	}
	raw := strings.TrimSpace(match[1])
	if strings.HasPrefix(raw, "'") || strings.HasPrefix(raw, "\"") || strings.EqualFold(raw, "true") || strings.EqualFold(raw, "false") {
		return 0, true, fmt.Errorf("%s must be an integer", key)
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, true, fmt.Errorf("%s must be an integer", key)
	}
	if value < minimum || value > maximum {
		return 0, true, fmt.Errorf("'%s' must be between %d and %d inclusively; numeric value %s is outside the required range", key, minimum, maximum, raw)
	}
	return value, true, nil
}

func parseVectorOptions(options string) (*bool, string, int, int, error) {
	var quantization *bool
	quantizationType := ""
	if m := regexp.MustCompile(`(?is)vector\.quantization\.enabled[^:]*:\s*([^,}\s]+)`).FindStringSubmatch(options); m != nil {
		raw := strings.Trim(strings.TrimSpace(m[1]), "'\"`")
		if !strings.EqualFold(raw, "true") && !strings.EqualFold(raw, "false") {
			return nil, "", 0, 0, fmt.Errorf("vector.quantization.enabled must be a boolean")
		}
		value := strings.EqualFold(raw, "true")
		quantization = &value
	}
	if m := regexp.MustCompile(`(?is)vector\.quantization\.type[^:]*:\s*['"` + "`" + `]?([^'"` + "`" + `}\s]+)`).FindStringSubmatch(options); m != nil {
		quantizationType = strings.ToLower(m[1])
		switch quantizationType {
		case "none":
			value := false
			if quantization != nil && *quantization {
				return nil, "", 0, 0, fmt.Errorf("vector quantization type %q conflicts with vector.quantization.enabled", quantizationType)
			}
			quantization = &value
		case "scalar", "binary":
			value := true
			if quantization != nil && !*quantization {
				return nil, "", 0, 0, fmt.Errorf("vector quantization type %q conflicts with vector.quantization.enabled", quantizationType)
			}
			quantization = &value
		default:
			return nil, "", 0, 0, fmt.Errorf("unsupported vector quantization type %q", quantizationType)
		}
	}
	m, _, err := parseBoundedVectorIntegerOption(options, "vector.hnsw.m", 1, 512)
	if err != nil {
		return nil, "", 0, 0, err
	}
	ef, _, err := parseBoundedVectorIntegerOption(options, "vector.hnsw.ef_construction", 1, 3200)
	if err != nil {
		return nil, "", 0, 0, err
	}
	return quantization, quantizationType, m, ef, nil
}

func indexStatement(src string, queryParams ...cypher.Params) (propertyIndex, bool, error) {
	return indexStatementForCypherVersion(src, "", queryParams...)
}

func indexStatementForCypherVersion(src, cypherVersion string, queryParams ...cypher.Params) (propertyIndex, bool, error) {
	var params cypher.Params
	if len(queryParams) > 0 {
		params = queryParams[0]
	}
	if match := createNodeLookupIndexRE.FindStringSubmatch(src); match != nil {
		if normalizeSchemaIdentifier(match[3]) != normalizeSchemaIdentifier(match[4]) {
			return propertyIndex{}, true, fmt.Errorf("lookup index ON EACH labels() must use the indexed node variable")
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(match[1]), IfNotExists: strings.TrimSpace(match[2]) != "", Type: "LOOKUP", EntityType: "NODE"}, true, nil
	}
	if match := createRelationshipLookupIndexRE.FindStringSubmatch(src); match != nil {
		if normalizeSchemaIdentifier(match[3]) != normalizeSchemaIdentifier(match[4]) {
			return propertyIndex{}, true, fmt.Errorf("lookup index ON EACH type() must use the indexed relationship variable")
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(match[1]), IfNotExists: strings.TrimSpace(match[2]) != "", Type: "LOOKUP", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createEscapedRangeRelationshipIndexRE.FindStringSubmatch(src); m != nil {
		properties, err := parseIndexProperties(m[5])
		if err != nil {
			return propertyIndex{}, true, err
		}
		if len(properties) == 1 {
			return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: normalizeSchemaIdentifier(m[4]), Property: properties[0], Type: "RANGE", EntityType: "RELATIONSHIP"}, true, nil
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: normalizeSchemaIdentifier(m[4]), Properties: properties, Type: "RANGE", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createEscapedRangeNodeIndexRE.FindStringSubmatch(src); m != nil {
		properties, err := parseIndexProperties(m[5])
		if err != nil {
			return propertyIndex{}, true, err
		}
		if len(properties) == 1 {
			return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: normalizeSchemaIdentifier(m[4]), Property: properties[0], Type: "RANGE", EntityType: "NODE"}, true, nil
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: normalizeSchemaIdentifier(m[4]), Properties: properties, Type: "RANGE", EntityType: "NODE"}, true, nil
	}
	if m := createRelationshipPointIndexRE.FindStringSubmatch(src); m != nil {
		options, err := pointIndexOptionsArgument(m[5], m[6], params)
		if err != nil {
			return propertyIndex{}, true, err
		}
		config, err := parsePointIndexOptionsForCypherVersion(options, cypherVersion)
		if err != nil {
			return propertyIndex{}, true, err
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: normalizeSchemaIdentifier(m[3]), Property: normalizeSchemaIdentifier(m[4]), Type: "POINT", EntityType: "RELATIONSHIP", IndexConfig: config}, true, nil
	}
	if m := createPointIndexRE.FindStringSubmatch(src); m != nil {
		options, err := pointIndexOptionsArgument(m[5], m[6], params)
		if err != nil {
			return propertyIndex{}, true, err
		}
		config, err := parsePointIndexOptionsForCypherVersion(options, cypherVersion)
		if err != nil {
			return propertyIndex{}, true, err
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: normalizeSchemaIdentifier(m[3]), Property: normalizeSchemaIdentifier(m[4]), Type: "POINT", EntityType: "NODE", IndexConfig: config}, true, nil
	}
	if m := createCompositeRelationshipPropertyIndexRE.FindStringSubmatch(src); m != nil {
		properties, err := parseIndexProperties(m[4])
		if err != nil {
			return propertyIndex{}, true, err
		}
		if len(properties) == 1 {
			return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: normalizeSchemaIdentifier(m[3]), Property: properties[0], Type: "RANGE", EntityType: "RELATIONSHIP"}, true, nil
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: normalizeSchemaIdentifier(m[3]), Properties: properties, Type: "RANGE", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createCompositePropertyIndexRE.FindStringSubmatch(src); m != nil {
		properties, err := parseIndexProperties(m[4])
		if err != nil {
			return propertyIndex{}, true, err
		}
		if len(properties) == 1 {
			return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: properties[0], Type: "RANGE", EntityType: "NODE"}, true, nil
		}
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Properties: properties, Type: "RANGE", EntityType: "NODE"}, true, nil
	}
	if m := createTextRelIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: normalizeSchemaIdentifier(m[3]), Property: normalizeSchemaIdentifier(m[4]), Type: "TEXT", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createTextIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: normalizeSchemaIdentifier(m[3]), Property: normalizeSchemaIdentifier(m[4]), Type: "TEXT", EntityType: "NODE"}, true, nil
	}
	if m := createRelationshipPropertyIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: normalizeSchemaIdentifier(m[3]), Property: normalizeSchemaIdentifier(m[4]), Type: "RANGE", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createPropertyIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: normalizeSchemaIdentifier(m[1]), IfNotExists: strings.TrimSpace(m[2]) != "", Label: normalizeSchemaIdentifier(m[3]), Property: normalizeSchemaIdentifier(m[4]), Type: "RANGE", EntityType: "NODE"}, true, nil
	}
	upper := strings.ToUpper(strings.TrimSpace(src))
	if strings.HasPrefix(upper, "CREATE LOOKUP INDEX") {
		return propertyIndex{}, true, fmt.Errorf("unsupported token lookup index syntax")
	}
	if strings.HasPrefix(upper, "CREATE INDEX") {
		return propertyIndex{}, true, fmt.Errorf("unsupported index syntax")
	}
	if strings.HasPrefix(upper, "CREATE POINT INDEX") {
		if createCompositePointIndexRE.MatchString(src) {
			return propertyIndex{}, true, fmt.Errorf("only single property point indexes are supported")
		}
		return propertyIndex{}, true, fmt.Errorf("unsupported point index syntax")
	}
	return propertyIndex{}, false, nil
}

func pointIndexOptionsArgument(literal, parameter string, params cypher.Params) (string, error) {
	if parameter == "" {
		return literal, nil
	}
	value, exists := params[parameter]
	if !exists {
		return "", fmt.Errorf("cypher: missing parameter $%s", parameter)
	}
	options, ok := value.(map[string]any)
	if !ok || options == nil {
		return "", fmt.Errorf("point index OPTIONS parameter $%s must be a map", parameter)
	}
	var entries []string
	optionNames := make([]string, 0, len(options))
	for key := range options {
		optionNames = append(optionNames, key)
	}
	sort.Strings(optionNames)
	for _, key := range optionNames {
		value := options[key]
		switch strings.ToLower(key) {
		case "indexprovider":
			provider, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("point index provider must be a string")
			}
			entries = append(entries, "indexProvider: "+strconv.Quote(provider))
		case "indexconfig":
			config, ok := value.(map[string]any)
			if !ok || config == nil {
				return "", fmt.Errorf("point indexConfig must be a map")
			}
			keys := make([]string, 0, len(config))
			for name := range config {
				keys = append(keys, name)
			}
			sort.Strings(keys)
			var configEntries []string
			for _, name := range keys {
				var coordinates []any
				switch values := config[name].(type) {
				case []any:
					coordinates = values
				case []float64:
					for _, coordinate := range values {
						coordinates = append(coordinates, coordinate)
					}
				default:
					return "", fmt.Errorf("point index configuration %q must be a coordinate list", name)
				}
				formatted := make([]string, len(coordinates))
				for index, coordinate := range coordinates {
					number, ok := pointIndexCoordinateNumber(coordinate)
					if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
						return "", fmt.Errorf("point index configuration %q contains an invalid coordinate", name)
					}
					formatted[index] = strconv.FormatFloat(number, 'g', -1, 64)
				}
				configEntries = append(configEntries, strconv.Quote(name)+": ["+strings.Join(formatted, ", ")+"]")
			}
			entries = append(entries, "indexConfig: {"+strings.Join(configEntries, ", ")+"}")
		default:
			return "", fmt.Errorf("unsupported point index option %q", key)
		}
	}
	return strings.Join(entries, ", "), nil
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

func parsePointIndexOptions(options string) (map[string]any, error) {
	options = strings.TrimSpace(options)
	if options == "" {
		return defaultPointIndexConfig(), nil
	}
	remaining := options
	providerRE := regexp.MustCompile(`(?is)indexProvider\s*:\s*['"` + "`" + `]?([^'"` + "`" + `,}\s]+)['"` + "`" + `]?`)
	if provider := providerRE.FindStringSubmatch(remaining); provider != nil {
		if !strings.EqualFold(provider[1], "point-1.0") {
			return nil, fmt.Errorf("unsupported point index provider %q", provider[1])
		}
		remaining = providerRE.ReplaceAllString(remaining, "")
	} else if strings.Contains(strings.ToLower(remaining), "indexprovider") {
		return nil, fmt.Errorf("invalid point index provider option")
	}
	configRE := regexp.MustCompile(`(?is)indexConfig\s*:\s*\{(.*?)\}`)
	configMatch := configRE.FindStringSubmatch(remaining)
	config := map[string]any{}
	if configMatch != nil {
		remaining = configRE.ReplaceAllString(remaining, "")
		entryRE := regexp.MustCompile("(?is)(?:`([^`]+)`|'([^']+)'|\"([^\"]+)\")\\s*:\\s*\\[([^\\]]*)\\]")
		unparsed := entryRE.ReplaceAllString(configMatch[1], "")
		if strings.TrimSpace(strings.ReplaceAll(unparsed, ",", "")) != "" {
			return nil, fmt.Errorf("unsupported point index configuration syntax %q", strings.TrimSpace(unparsed))
		}
		for _, match := range entryRE.FindAllStringSubmatch(configMatch[1], -1) {
			key := match[1]
			if key == "" {
				key = match[2]
			}
			if key == "" {
				key = match[3]
			}
			dimension, supported := map[string]int{
				"spatial.cartesian.min": 2, "spatial.cartesian.max": 2,
				"spatial.cartesian-3d.min": 3, "spatial.cartesian-3d.max": 3,
				"spatial.wgs-84.min": 2, "spatial.wgs-84.max": 2,
				"spatial.wgs-84-3d.min": 3, "spatial.wgs-84-3d.max": 3,
			}[key]
			if !supported {
				return nil, fmt.Errorf("unsupported point index configuration key %q", key)
			}
			parts := strings.Split(match[4], ",")
			if len(parts) != dimension {
				return nil, fmt.Errorf("point index configuration %q requires %d coordinates", key, dimension)
			}
			coordinates := make([]float64, len(parts))
			for i, part := range parts {
				value, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
				if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
					return nil, fmt.Errorf("point index configuration %q contains an invalid coordinate", key)
				}
				coordinates[i] = value
			}
			config[key] = coordinates
		}
	}
	if strings.Trim(strings.TrimSpace(remaining), "{} ,") != "" {
		return nil, fmt.Errorf("unsupported point index OPTIONS syntax %q", strings.TrimSpace(remaining))
	}
	for _, crs := range []string{"spatial.cartesian", "spatial.cartesian-3d", "spatial.wgs-84", "spatial.wgs-84-3d"} {
		min, hasMin := config[crs+".min"].([]float64)
		max, hasMax := config[crs+".max"].([]float64)
		if hasMin && hasMax {
			for i := range min {
				if min[i] > max[i] {
					return nil, fmt.Errorf("point index minimum exceeds maximum for %s coordinate %d", crs, i)
				}
			}
		}
	}
	return effectivePointIndexConfig(config), nil
}

func parsePointIndexOptionsForCypherVersion(options, cypherVersion string) (map[string]any, error) {
	if cypherVersion == "25" && regexp.MustCompile(`(?is)\bindexProvider\s*:`).MatchString(options) {
		return nil, fmt.Errorf("indexProvider is not supported in Cypher 25 POINT index OPTIONS; specify indexConfig only")
	}
	return parsePointIndexOptions(options)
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

func parseIndexProperties(raw string) ([]string, error) {
	parts := splitGraphTypeItems(raw)
	properties := make([]string, 0, len(parts))
	for _, part := range parts {
		m := regexp.MustCompile(`(?is)^\s*` + schemaIndexIdentifier + `\s*\.\s*(` + schemaIndexIdentifier + `)\s*$`).FindStringSubmatch(part)
		if m == nil {
			return nil, fmt.Errorf("invalid index property expression %q", strings.TrimSpace(part))
		}
		properties = append(properties, normalizeSchemaIdentifier(m[1]))
	}
	return properties, nil
}

func normalizeSchemaIdentifier(identifier string) string {
	identifier = strings.TrimSpace(identifier)
	if len(identifier) >= 2 && identifier[0] == '`' && identifier[len(identifier)-1] == '`' {
		return strings.ReplaceAll(identifier[1:len(identifier)-1], "``", "`")
	}
	return identifier
}

func persistConstraints(root string, constraints []uniqueConstraint) error {
	return persistConstraintsTo(fileSchemaStore{root: root}, constraints)
}

func persistConstraintsTo(store schemaStore, constraints []uniqueConstraint) error {
	return persistSchemaListTo(store, constraintsCatalogName, constraints)
}

func loadIndexes(root string) ([]propertyIndex, error) {
	return loadIndexesFrom(fileSchemaStore{root: root})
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

func persistIndexes(root string, indexes []propertyIndex) error {
	return persistIndexesTo(fileSchemaStore{root: root}, indexes)
}

func persistIndexesTo(store schemaStore, indexes []propertyIndex) error {
	return persistSchemaListTo(store, indexesCatalogName, indexes)
}

func loadFulltextIndexes(root string) ([]graph.FulltextIndex, error) {
	return loadFulltextIndexesFrom(fileSchemaStore{root: root})
}
func loadFulltextIndexesFrom(store schemaStore) ([]graph.FulltextIndex, error) {
	return loadSchemaListFrom[graph.FulltextIndex](store, fulltextCatalogName, "full-text indexes")
}
func loadVectorIndexes(root string) ([]graph.VectorIndex, error) {
	return loadVectorIndexesFrom(fileSchemaStore{root: root})
}
func loadVectorIndexesFrom(store schemaStore) ([]graph.VectorIndex, error) {
	return loadSchemaListFrom[graph.VectorIndex](store, vectorCatalogName, "vector indexes")
}

const schemaCatalogVersion = 1

type schemaCatalog[T any] struct {
	Version int `json:"version"`
	Entries []T `json:"entries"`
}

func persistSchemaList[T any](path string, values []T) error {
	b, err := marshalSchemaList(values)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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

func loadSchemaList[T any](path, label string) ([]T, error) {
	return loadSchemaListFrom[T](fileSchemaStore{root: filepath.Dir(path)}, filepath.Base(path), label)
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
