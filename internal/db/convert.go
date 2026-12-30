package db

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Convert copies a database into a new storage format selected by the
// destination suffix. A .gqlite destination uses the native single-file
// backend; every other destination uses the directory-backed backend.
//
// The destination is built in a staging path and published only after the
// graph, vectors, schema catalogs, and integrity checks have completed. The
// converted database receives a new physical identity; its logical data and
// database-level schema are preserved.
func Convert(source, destination string) error {
	sourcePath, err := filepath.Abs(source)
	if err != nil {
		return fmt.Errorf("resolve conversion source: %w", err)
	}
	destinationPath, err := filepath.Abs(destination)
	if err != nil {
		return fmt.Errorf("resolve conversion destination: %w", err)
	}
	if sourcePath == destinationPath {
		return fmt.Errorf("conversion source and destination must be different")
	}
	if _, err := os.Stat(sourcePath); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("conversion source does not exist: %s", source)
		}
		return fmt.Errorf("stat conversion source: %w", err)
	}
	if _, err := os.Lstat(destinationPath); err == nil {
		return fmt.Errorf("conversion destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check conversion destination: %w", err)
	}

	sourceDB, err := Open(sourcePath)
	if err != nil {
		return fmt.Errorf("open conversion source: %w", err)
	}
	defer sourceDB.Close()

	stage, err := newConversionStage(destinationPath)
	if err != nil {
		return err
	}
	// For native output stage.path is a file inside stage.root; for directory
	// output stage.path is stage.root itself. In both cases the staging root is
	// no longer part of the published destination and can be cleaned up here.
	defer func() { _ = os.RemoveAll(stage.root) }()

	targetDB, err := Open(stage.path)
	if err != nil {
		return fmt.Errorf("open conversion destination: %w", err)
	}
	targetClosed := false
	defer func() {
		if !targetClosed {
			_ = targetDB.Close()
		}
	}()

	if err := copyConversionSchema(sourceDB, targetDB); err != nil {
		return fmt.Errorf("copy database schema: %w", err)
	}
	if err := copyConversionGraph(sourceDB, targetDB); err != nil {
		return fmt.Errorf("copy graph data: %w", err)
	}
	if sourceDB.ReadOnly() {
		if err := targetDB.SetReadOnly(true); err != nil {
			return fmt.Errorf("preserve read-only mode: %w", err)
		}
	}
	if err := targetDB.CheckIntegrity(); err != nil {
		return fmt.Errorf("validate converted database: %w", err)
	}
	if err := targetDB.Close(); err != nil {
		return fmt.Errorf("close converted database: %w", err)
	}
	targetClosed = true

	if err := os.Rename(stage.path, destinationPath); err != nil {
		return fmt.Errorf("publish converted database: %w", err)
	}
	if err := syncConversionDirectory(filepath.Dir(destinationPath)); err != nil {
		return fmt.Errorf("sync converted database: %w", err)
	}
	return nil
}

type conversionStage struct {
	root string
	path string
}

func newConversionStage(destination string) (conversionStage, error) {
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return conversionStage{}, fmt.Errorf("create conversion destination directory: %w", err)
	}
	root, err := os.MkdirTemp(parent, ".gqlite-convert-")
	if err != nil {
		return conversionStage{}, fmt.Errorf("create conversion staging path: %w", err)
	}
	if strings.HasSuffix(destination, ".gqlite") {
		return conversionStage{root: root, path: filepath.Join(root, filepath.Base(destination))}, nil
	}
	return conversionStage{root: root, path: root}, nil
}

func copyConversionSchema(source, target *DB) error {
	source.constraintsMu.RLock()
	constraints := cloneConstraints(source.constraints)
	indexes := clonePropertyIndexes(source.indexes)
	fulltext := cloneFulltextIndexes(source.fulltext)
	vector := cloneVectorIndexes(source.vector)
	tokens := schemaTokens{
		Labels:            append([]string(nil), source.tokens.Labels...),
		RelationshipTypes: append([]string(nil), source.tokens.RelationshipTypes...),
		Properties:        append([]string(nil), source.tokens.Properties...),
	}
	graphType := source.graphType
	source.constraintsMu.RUnlock()

	target.constraintsMu.Lock()
	defer target.constraintsMu.Unlock()
	if err := persistConstraintsTo(target.schemaStore, constraints); err != nil {
		return err
	}
	if err := persistIndexesTo(target.schemaStore, indexes); err != nil {
		return err
	}
	if err := persistSchemaListTo(target.schemaStore, fulltextCatalogName, fulltext); err != nil {
		return err
	}
	if err := persistSchemaListTo(target.schemaStore, vectorCatalogName, vector); err != nil {
		return err
	}
	if err := persistSchemaTokens(target.schemaStore, tokens); err != nil {
		return err
	}
	if err := persistGraphTypeTo(target.schemaStore, graphType); err != nil {
		return err
	}

	target.constraints = constraints
	target.indexes = indexes
	target.fulltext = fulltext
	target.vector = vector
	target.tokens = tokens
	target.graphType = graphType
	target.catalog = graph.NewIndexCatalog()
	target.catalog.SetPropertyIndexes(propertyIndexesForCatalog(indexes, constraints))
	for _, index := range fulltext {
		target.catalog.PutFulltext(index)
	}
	for _, index := range vector {
		target.catalog.PutVector(index)
	}
	target.ds.Graph().SetIndexCatalog(target.catalog)

	// Schema migration state is metadata rather than a schema catalog. Copy it
	// when present so a converted database remains at the same migration level.
	if data, ok, err := source.LoadMetadata(schemaMigrationsCatalogName); err != nil {
		return err
	} else if ok {
		if err := target.schemaStore.Save(schemaMigrationsCatalogName, data); err != nil {
			return err
		}
	}
	return nil
}

func copyConversionGraph(source, target *DB) error {
	_, snapshot := source.ds.Snapshot()
	txn := target.BeginWorking()
	for _, id := range snapshot.AllNodeIDs() {
		node := snapshot.Node(id)
		if node == nil {
			return fmt.Errorf("node %d disappeared from source snapshot", id)
		}
		if err := txn.Work.AdoptNode(id, append([]string(nil), node.Labels...), cloneConversionProperties(node.Props)); err != nil {
			return fmt.Errorf("copy node %d: %w", id, err)
		}
	}
	for _, id := range snapshot.AllRelIDs() {
		rel := snapshot.Rel(id)
		if rel == nil {
			return fmt.Errorf("relationship %d disappeared from source snapshot", id)
		}
		if err := txn.Work.AdoptRel(id, rel.Type, rel.Start, rel.End, cloneConversionProperties(rel.Props)); err != nil {
			return fmt.Errorf("copy relationship %d: %w", id, err)
		}
	}
	for id, vector := range snapshot.AllVectors() {
		if err := txn.Work.SetVector(id, append([]float32(nil), vector...)); err != nil {
			return fmt.Errorf("copy vector %d: %w", id, err)
		}
	}
	if err := target.CommitWorking(txn); err != nil {
		return err
	}
	return nil
}

func cloneConstraints(values []uniqueConstraint) []uniqueConstraint {
	result := make([]uniqueConstraint, len(values))
	for i, value := range values {
		result[i] = value
		result[i].Properties = append([]string(nil), value.Properties...)
	}
	return result
}

func clonePropertyIndexes(values []propertyIndex) []propertyIndex {
	result := append([]propertyIndex(nil), values...)
	for i := range result {
		result[i].Properties = append([]string(nil), values[i].Properties...)
		result[i].IndexConfig = cloneIndexConfig(values[i].IndexConfig)
	}
	return result
}

func cloneFulltextIndexes(values []graph.FulltextIndex) []graph.FulltextIndex {
	result := make([]graph.FulltextIndex, len(values))
	for i, value := range values {
		result[i] = value
		result[i].Labels = append([]string(nil), value.Labels...)
		result[i].RelationshipTypes = append([]string(nil), value.RelationshipTypes...)
		result[i].Labels = append([]string(nil), value.Labels...)
		result[i].Properties = append([]string(nil), value.Properties...)
	}
	return result
}

func cloneVectorIndexes(values []graph.VectorIndex) []graph.VectorIndex {
	result := make([]graph.VectorIndex, len(values))
	for i, value := range values {
		result[i] = value
		result[i].RelationshipTypes = append([]string(nil), value.RelationshipTypes...)
		if value.QuantizationEnabled != nil {
			enabled := *value.QuantizationEnabled
			result[i].QuantizationEnabled = &enabled
		}
	}
	return result
}

func cloneConversionProperties(properties graph.Properties) graph.Properties {
	if properties == nil {
		return nil
	}
	result := make(graph.Properties, len(properties))
	for key, value := range properties {
		result[key] = clonePropertyValue(value)
	}
	return result
}

func clonePropertyValue(value any) any {
	switch value := value.(type) {
	case []any:
		result := make([]any, len(value))
		for i, item := range value {
			result[i] = clonePropertyValue(item)
		}
		return result
	case []string:
		return append([]string(nil), value...)
	case []int64:
		return append([]int64(nil), value...)
	case []float64:
		return append([]float64(nil), value...)
	case []bool:
		return append([]bool(nil), value...)
	case graph.Vector:
		return graph.NewVector(value.CoordinateType(), value.Coordinates())
	default:
		return value
	}
}

func syncConversionDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
