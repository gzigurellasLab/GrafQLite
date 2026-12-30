package db

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// uniqueConstraint is the first persisted schema primitive. Keeping the catalog
// beside the durable store makes it survive restart without changing the graph
// snapshot/WAL format.
type uniqueConstraint struct {
	Name       string         `json:"name"`
	Label      string         `json:"label"`
	Property   string         `json:"property"`
	Properties []string       `json:"properties,omitempty"`
	Kind       string         `json:"kind,omitempty"`
	EntityType string         `json:"entityType,omitempty"`
	ValueType  string         `json:"valueType,omitempty"`
	Required   bool           `json:"required,omitempty"`
	Options    map[string]any `json:"options,omitempty"`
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
}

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
