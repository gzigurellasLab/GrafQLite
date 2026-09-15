package db

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/graph"
)

// uniqueConstraint is the first persisted schema primitive. Keeping the catalog
// beside the durable store makes it survive restart without changing the graph
// snapshot/WAL format.
type uniqueConstraint struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Property    string   `json:"property"`
	Properties  []string `json:"properties,omitempty"`
	Kind        string   `json:"kind,omitempty"`
	EntityType  string   `json:"entityType,omitempty"`
	ValueType   string   `json:"valueType,omitempty"`
	IfNotExists bool     `json:"-"`
}

type propertyIndex struct {
	Name             string `json:"name"`
	Label            string `json:"label,omitempty"`
	RelationshipType string `json:"relationshipType,omitempty"`
	Property         string `json:"property"`
	Type             string `json:"type,omitempty"`
	EntityType       string `json:"entityType,omitempty"`
	IfNotExists      bool   `json:"-"`
}

var (
	createUniqueConstraintRE                      = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+REQUIRE\s+[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s+IS\s+UNIQUE\s*;?\s*$`)
	createCompositeUniqueConstraintRE             = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+REQUIRE\s*\(([^)]+)\)\s+IS\s+UNIQUE\s*;?\s*$`)
	createRelationshipUniqueConstraintRE          = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\]\s*-\(\s*\)\s+REQUIRE\s+[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s+IS\s+UNIQUE\s*;?\s*$`)
	createRelationshipCompositeUniqueConstraintRE = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\]\s*-\(\s*\)\s+REQUIRE\s*\(([^)]+)\)\s+IS\s+UNIQUE\s*;?\s*$`)
	createExistenceConstraintRE                   = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+REQUIRE\s+[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s+IS\s+NOT\s+NULL\s*;?\s*$`)
	createRelationshipExistenceConstraintRE       = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\]\s*-\(\s*\)\s+REQUIRE\s+[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s+IS\s+NOT\s+NULL\s*;?\s*$`)
	createTypeConstraintRE                        = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+REQUIRE\s+[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s+IS\s*::\s*([A-Za-z_]+(?:\s+[A-Za-z_]+)?)\s*;?\s*$`)
	createNodeKeyConstraintRE                     = regexp.MustCompile(`(?is)^\s*CREATE\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+REQUIRE\s*\(([^)]+)\)\s+IS\s+NODE\s+KEY\s*;?\s*$`)
	dropConstraintRE                              = regexp.MustCompile(`(?is)^\s*DROP\s+CONSTRAINT\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	createPropertyIndexRE                         = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+ON\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s*;?\s*$`)
	createRelationshipPropertyIndexRE             = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:RANGE\s+)?INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\]\s*-\(\s*\)\s+ON\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s*;?\s*$`)
	createTextIndexRE                             = regexp.MustCompile(`(?is)^\s*CREATE\s+TEXT\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+ON\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s*;?\s*$`)
	createTextRelIndexRE                          = regexp.MustCompile(`(?is)^\s*CREATE\s+TEXT\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\]\s*-\(\s*\)\s+ON\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s*;?\s*$`)
	dropIndexRE                                   = regexp.MustCompile(`(?is)^\s*DROP\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	createFulltextIndexRE                         = regexp.MustCompile(`(?is)^\s*CREATE\s+FULLTEXT\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*([^)]*)\)\s+ON\s+EACH\s+\[([^]]+)\](?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	createFulltextRelIndexRE                      = regexp.MustCompile(`(?is)^\s*CREATE\s+FULLTEXT\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*([^]]+)\]\s*-\(\s*\)\s+ON\s+EACH\s+\[([^]]+)\](?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	createVectorRelIndexRE                        = regexp.MustCompile(`(?is)^\s*CREATE\s+VECTOR\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*\)\s*-\[\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*([^]]+)\]\s*-\(\s*\)\s+ON\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)(?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	createVectorIndexRE                           = regexp.MustCompile(`(?is)^\s*CREATE\s+VECTOR\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)\s+(IF\s+NOT\s+EXISTS\s+)?FOR\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*:\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)\s+ON\s*\(\s*[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)(?:\s+OPTIONS\s*(\{.*\}))?\s*;?\s*$`)
	dropFulltextIndexRE                           = regexp.MustCompile(`(?is)^\s*DROP\s+FULLTEXT\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	dropVectorIndexRE                             = regexp.MustCompile(`(?is)^\s*DROP\s+VECTOR\s+INDEX\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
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
	constraintsCatalogName = "constraints.json"
	indexesCatalogName     = "indexes.json"
	fulltextCatalogName    = "fulltext_indexes.json"
	vectorCatalogName      = "vector_indexes.json"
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
		return graph.FulltextIndex{Name: m[1], RelationshipTypes: types, Properties: properties, EntityType: "RELATIONSHIP", Analyzer: analyzer, EventuallyConsistent: fulltextEventuallyConsistentOption(m[5]), IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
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
		return graph.FulltextIndex{Name: m[1], Labels: labels, Properties: properties, Analyzer: analyzer, EventuallyConsistent: fulltextEventuallyConsistentOption(m[5]), IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(src)), "CREATE FULLTEXT INDEX") {
		return graph.FulltextIndex{}, true, fmt.Errorf("unsupported full-text index syntax")
	}
	return graph.FulltextIndex{}, false, nil
}

func parseFulltextNames(src, kind string) ([]string, error) {
	var names []string
	for _, part := range strings.Split(src, "|") {
		name := strings.Trim(strings.TrimSpace(part), "`")
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(name) {
			return nil, fmt.Errorf("unsupported full-text %s expression %q", kind, part)
		}
		names = append(names, name)
	}
	return names, nil
}

func parseFulltextProperties(src string) ([]string, error) {
	var properties []string
	for _, part := range strings.Split(src, ",") {
		part = strings.TrimSpace(part)
		parts := strings.Split(part, ".")
		if len(parts) != 2 || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(strings.Trim(parts[1], "`")) {
			return nil, fmt.Errorf("unsupported full-text property expression %q", part)
		}
		properties = append(properties, strings.Trim(parts[1], "`"))
	}
	return properties, nil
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
	if m := createVectorRelIndexRE.FindStringSubmatch(src); m != nil {
		dimensions, similarity, quantization, quantizationType, hnswM, hnswEF, err := parseVectorIndexOptions(m[5])
		if err != nil {
			return graph.VectorIndex{}, true, err
		}
		types, err := parseFulltextNames(m[3], "relationship type")
		if err != nil || len(types) != 1 {
			if err == nil {
				err = fmt.Errorf("vector relationship indexes require exactly one relationship type")
			}
			return graph.VectorIndex{}, true, err
		}
		return graph.VectorIndex{Name: m[1], RelationshipTypes: types, EntityType: "RELATIONSHIP", Property: m[4], Dimensions: dimensions, Similarity: similarity, QuantizationEnabled: quantization, QuantizationType: quantizationType, HNSWM: hnswM, HNSWEFConstruction: hnswEF, IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
	}
	if m := createVectorIndexRE.FindStringSubmatch(src); m != nil {
		dimensions, similarity, quantization, quantizationType, hnswM, hnswEF, err := parseVectorIndexOptions(m[5])
		if err != nil {
			return graph.VectorIndex{}, true, err
		}
		return graph.VectorIndex{Name: m[1], Label: m[3], Property: m[4], Dimensions: dimensions, Similarity: similarity, QuantizationEnabled: quantization, QuantizationType: quantizationType, HNSWM: hnswM, HNSWEFConstruction: hnswEF, IfNotExists: strings.TrimSpace(m[2]) != ""}, true, nil
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(src)), "CREATE VECTOR INDEX") {
		return graph.VectorIndex{}, true, fmt.Errorf("unsupported vector index syntax")
	}
	return graph.VectorIndex{}, false, nil
}

func parseVectorIndexOptions(options string) (int, string, *bool, string, int, int, error) {
	dimensions := 0
	if dm := regexp.MustCompile(`(?is)vector\.dimensions[^:]*:\s*([0-9]+)`).FindStringSubmatch(options); dm != nil {
		dimensions, _ = strconv.Atoi(dm[1])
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

func parseVectorOptions(options string) (*bool, string, int, int, error) {
	var quantization *bool
	quantizationType := ""
	if m := regexp.MustCompile(`(?is)vector\.quantization\.enabled[^:]*:\s*(true|false)`).FindStringSubmatch(options); m != nil {
		value := strings.EqualFold(m[1], "true")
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
	parsePositive := func(key string) (int, error) {
		m := regexp.MustCompile(`(?is)` + regexp.QuoteMeta(key) + `[^:]*:\s*([0-9]+)`).FindStringSubmatch(options)
		if m == nil {
			return 0, nil
		}
		value, err := strconv.Atoi(m[1])
		if err != nil || value <= 0 {
			return 0, fmt.Errorf("vector option %s must be a positive integer", key)
		}
		return value, nil
	}
	m, err := parsePositive("vector.hnsw.m")
	if err != nil {
		return nil, "", 0, 0, err
	}
	ef, err := parsePositive("vector.hnsw.ef_construction")
	if err != nil {
		return nil, "", 0, 0, err
	}
	return quantization, quantizationType, m, ef, nil
}

func indexStatement(src string) (propertyIndex, bool, error) {
	if m := createTextRelIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: m[3], Property: m[4], Type: "TEXT", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createTextIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Type: "TEXT", EntityType: "NODE"}, true, nil
	}
	if m := createRelationshipPropertyIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", RelationshipType: m[3], Property: m[4], Type: "RANGE", EntityType: "RELATIONSHIP"}, true, nil
	}
	if m := createPropertyIndexRE.FindStringSubmatch(src); m != nil {
		return propertyIndex{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Type: "RANGE", EntityType: "NODE"}, true, nil
	}
	upper := strings.ToUpper(strings.TrimSpace(src))
	if strings.HasPrefix(upper, "CREATE INDEX") {
		return propertyIndex{}, true, fmt.Errorf("unsupported index syntax; only single-property node or relationship range indexes are supported")
	}
	return propertyIndex{}, false, nil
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
	return loadSchemaListFrom[propertyIndex](store, indexesCatalogName, "indexes")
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
		valueType := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(m[5])), " ", "")
		switch valueType {
		case "INTEGER", "FLOAT", "STRING", "BOOLEAN", "LIST", "DATE", "DATETIME", "ZONEDDATETIME", "LOCALDATETIME", "TIME", "ZONEDTIME", "LOCALTIME", "DURATION", "POINT":
		default:
			return uniqueConstraint{}, true, fmt.Errorf("unsupported property constraint type %q", valueType)
		}
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Property: m[4], Kind: "NODE_PROPERTY_TYPE", ValueType: valueType}, true, nil
	}
	if m := createNodeKeyConstraintRE.FindStringSubmatch(src); m != nil {
		properties, err := parseConstraintProperties(m[4])
		if err != nil {
			return uniqueConstraint{}, true, err
		}
		return uniqueConstraint{Name: m[1], IfNotExists: strings.TrimSpace(m[2]) != "", Label: m[3], Properties: properties, Kind: "NODE_KEY"}, true, nil
	}
	upper := strings.ToUpper(strings.TrimSpace(src))
	if strings.HasPrefix(upper, "CREATE CONSTRAINT") {
		return uniqueConstraint{}, true, fmt.Errorf("unsupported constraint syntax")
	}
	return uniqueConstraint{}, false, nil
}

func parseConstraintProperties(raw string) ([]string, error) {
	partRE := regexp.MustCompile(`(?is)^\s*[A-Za-z_][A-Za-z0-9_]*\s*\.\s*` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*$`)
	parts := strings.Split(raw, ",")
	properties := make([]string, 0, len(parts))
	for _, part := range parts {
		m := partRE.FindStringSubmatch(part)
		if m == nil {
			return nil, fmt.Errorf("invalid node-key property expression %q", strings.TrimSpace(part))
		}
		properties = append(properties, m[1])
	}
	if len(properties) < 2 {
		return nil, fmt.Errorf("node key requires at least two properties")
	}
	return properties, nil
}

func validateConstraints(g *graph.Graph, constraints []uniqueConstraint) error {
	for _, c := range constraints {
		if c.Kind == "RELATIONSHIP_PROPERTY_EXISTENCE" {
			for _, r := range g.Rels() {
				if r.Deleted || r.Type != c.Label {
					continue
				}
				v, ok := r.Props[c.Property]
				if !ok || v == nil {
					return fmt.Errorf("constraint `%s` violated: property `%s` is required on :%s", c.Name, c.Property, c.Label)
				}
			}
			continue
		}
		seen := make(map[string]uint64)
		if c.Kind == "RELATIONSHIP_UNIQUENESS" {
			for _, r := range g.Rels() {
				if r.Deleted || r.Type != c.Label {
					continue
				}
				properties := c.Properties
				if len(properties) == 0 {
					properties = []string{c.Property}
				}
				parts := make([]string, len(properties))
				missing := false
				for i, property := range properties {
					v, ok := r.Props[property]
					if !ok || v == nil {
						missing = true
						break
					}
					parts[i] = fmt.Sprintf("%T:%v", v, v)
				}
				if missing {
					continue
				}
				key := strings.Join(parts, "|")
				if prior, exists := seen[key]; exists && prior != r.ID {
					return fmt.Errorf("unique constraint `%s` violated for relationship type :%s", c.Name, c.Label)
				}
				seen[key] = r.ID
			}
			continue
		}
		for _, n := range g.Nodes() {
			if n.Deleted || !hasLabel(n.Labels, c.Label) {
				continue
			}
			if c.Kind == "NODE_KEY" || c.Kind == "NODE_UNIQUENESS" {
				parts := make([]string, len(c.Properties))
				missing := false
				for i, property := range c.Properties {
					v, ok := n.Props[property]
					if !ok || v == nil {
						if c.Kind == "NODE_UNIQUENESS" {
							missing = true
							break
						}
						return fmt.Errorf("constraint `%s` violated: node key properties are required on :%s", c.Name, c.Label)
					}
					parts[i] = fmt.Sprintf("%T:%v", v, v)
				}
				if missing {
					continue
				}
				key := strings.Join(parts, "|")
				if prior, exists := seen[key]; exists && prior != n.ID {
					if c.Kind == "NODE_UNIQUENESS" {
						return fmt.Errorf("unique constraint `%s` violated for :%s", c.Name, c.Label)
					}
					return fmt.Errorf("node key constraint `%s` violated on :%s", c.Name, c.Label)
				}
				seen[key] = n.ID
				continue
			}
			v, ok := n.Props[c.Property]
			if c.Kind == "NODE_PROPERTY_EXISTENCE" {
				if !ok || v == nil {
					return fmt.Errorf("constraint `%s` violated: property `%s` is required on :%s", c.Name, c.Property, c.Label)
				}
				continue
			}
			if c.Kind == "NODE_PROPERTY_TYPE" && ok && v != nil && !propertyMatchesType(v, c.ValueType) {
				return fmt.Errorf("constraint `%s` violated: property `%s` must be %s", c.Name, c.Property, c.ValueType)
			}
			if !ok || v == nil {
				continue // Neo4j uniqueness constraints allow missing/null values.
			}
			key := fmt.Sprintf("%T:%v", v, v)
			if prior, exists := seen[key]; exists && prior != n.ID {
				return fmt.Errorf("unique constraint `%s` violated for :%s(%s)", c.Name, c.Label, c.Property)
			}
			seen[key] = n.ID
		}
	}
	return nil
}

func propertyMatchesType(value any, want string) bool {
	switch want {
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
	case "LIST":
		_, ok := value.([]any)
		return ok
	case "DATE":
		_, ok := value.(cypher.DateValue)
		return ok
	case "DATETIME":
		_, ok := value.(cypher.DateTimeValue)
		return ok
	case "ZONEDDATETIME":
		_, ok := value.(cypher.DateTimeValue)
		return ok
	case "LOCALDATETIME":
		_, ok := value.(cypher.LocalDateTimeValue)
		return ok
	case "TIME":
		_, ok := value.(cypher.TimeValue)
		return ok
	case "ZONEDTIME":
		_, ok := value.(cypher.TimeValue)
		return ok
	case "LOCALTIME":
		_, ok := value.(cypher.LocalTimeValue)
		return ok
	case "DURATION":
		_, ok := value.(cypher.DurationValue)
		return ok
	case "POINT":
		_, ok := value.(cypher.PointValue)
		return ok
	default:
		return false
	}
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}
