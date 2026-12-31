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
	schema := source.schemaState()
	if err := saveSchemaChanges(target.schemaStore, target.schemaState(), schema); err != nil {
		return err
	}
	target.constraints, target.indexes, target.lookupIndexes = schema.constraints, schema.indexes, schema.lookupIndexes
	target.fulltext, target.vector, target.graphType = schema.fulltext, schema.vector, schema.graphType
	target.catalog.CopyFrom(source.catalog)
	if err := target.tokens.replace(source.tokens.names()); err != nil {
		return err
	}
	for _, name := range []string{schemaMigrationsCatalogName, EditorMetadataName} {
		data, exists, err := source.LoadMetadata(name)
		if err == nil && exists {
			err = target.schemaStore.Save(name, data)
		}
		if err != nil {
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
