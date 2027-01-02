package db

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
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
	if err := checkExists(source); err != nil {
		return err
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

	return Create(destinationPath, false, func(target *DB) error {
		if err := copyConversionSchema(sourceDB, target); err != nil {
			return fmt.Errorf("copy database schema: %w", err)
		}
		if err := copyConversionGraph(sourceDB, target); err != nil {
			return fmt.Errorf("copy graph data: %w", err)
		}
		if sourceDB.readOnly.Load() {
			if err := target.SetReadOnly(true); err != nil {
				return fmt.Errorf("preserve read-only mode: %w", err)
			}
		}
		return nil
	})
}

// Create makes a database at a path. It is there only once fill has written all
// of it and the checks have passed. It can replace a file that nobody uses.
func Create(path string, replace bool, fill func(*DB) error) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		if !replace {
			return fmt.Errorf("%s already exists", path)
		}
		release, err := storage.LockUnused(path)
		if err != nil {
			return err
		}
		defer release()
	} else if !os.IsNotExist(err) {
		return err
	}
	stage, err := newConversionStage(path)
	if err != nil {
		return err
	}
	// For native output stage.path is a file inside stage.root; for directory
	// output stage.path is stage.root itself. In both cases the staging root is
	// no longer part of the published destination and can be cleaned up here.
	defer func() { _ = os.RemoveAll(stage.root) }()

	target, err := Open(stage.path)
	if err != nil {
		return fmt.Errorf("open the new database: %w", err)
	}
	err = fill(target)
	if err == nil {
		err = target.CheckIntegrity()
	}
	if err := errors.Join(err, target.Close()); err != nil {
		return err
	}
	if err := os.Rename(stage.path, path); err != nil {
		return err
	}
	return syncConversionDirectory(filepath.Dir(path))
}

// Change runs change with a copy of the database in a file, which then is the
// file to. This can be the same file as from, or "" if nobody needs the result.
// After an error, both files are as before.
func Change(from, to string, change func(*DB) error) error {
	from, err := filepath.Abs(from)
	if err != nil {
		return err
	}
	release, err := storage.LockUnused(from)
	if err != nil {
		return err
	}
	defer release()
	destination := to
	if to == "" {
		destination = from
	}
	if destination, err = filepath.Abs(destination); err != nil {
		return err
	}
	stage, err := newConversionStage(destination)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage.root) }()
	if err := copyDatabaseFile(from, stage.path); err != nil {
		return err
	}
	target, err := Open(stage.path)
	if err != nil {
		return err
	}
	err = change(target)
	if err == nil && to != "" {
		if err = target.Checkpoint(); err == nil {
			err = target.CheckIntegrity()
		}
	}
	if err := errors.Join(err, target.Close()); err != nil || to == "" {
		return err
	}
	return moveDatabaseFile(stage.path, destination)
}

// Replace puts the database in the file from in the place of the one in path, if
// allowed has no error for this one.
func Replace(path, from string, allowed func(*DB) error) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	release, err := storage.LockUnused(path)
	if err != nil {
		return err
	}
	release()
	before, err := Open(path) // and keep others away
	if err != nil {
		return err
	}
	if err = allowed(before); err == nil {
		err = moveDatabaseFile(from, path)
	}
	return errors.Join(err, before.Close())
}

// Overwrite puts the database in the file from in the place of the one in path,
// which can be damaged. Nobody may have it open.
func Overwrite(path, from string) error {
	release, err := storage.LockUnused(path)
	if err != nil {
		return err
	}
	release()
	if before, err := Open(path); err == nil {
		replicated := before.Replicated()
		if err := before.Close(); err != nil {
			return err
		}
		if replicated {
			return fmt.Errorf("%s is the copy of a server in a cluster: restore to another file, and create a database from it", path)
		}
	}
	return moveDatabaseFile(from, path)
}

func moveDatabaseFile(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return syncConversionDirectory(filepath.Dir(to))
}

func copyDatabaseFile(from, to string) error {
	source, err := os.Open(from) // #nosec G304 -- who changes the database chooses the file
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	information, err := source.Stat()
	if err != nil {
		return err
	}
	target, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, information.Mode().Perm()) // #nosec G304 -- next to from
	if err != nil {
		return err
	}
	_, err = io.Copy(target, source)
	return errors.Join(err, target.Sync(), target.Close())
}

// Load makes g the graph of an empty database in a single file. Nobody may
// change g later.
func (d *DB) Load(g *graph.Graph) error {
	file, ok := d.ds.(*storage.SingleFileStore)
	if !ok {
		return errors.New("only a .gqlite file can load a graph")
	}
	d.commitMu.Lock()
	defer d.commitMu.Unlock()
	g.SetIndexCatalog(d.catalog)
	return file.Load(g)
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
	target.setSchema(schema)
	target.catalog.CopyFrom(source.catalog)
	if err := target.tokens.replace(source.tokens.names()); err != nil {
		return err
	}
	data, exists, err := source.LoadMetadata(EditorMetadataName)
	if err == nil && exists {
		err = target.schemaStore.Save(EditorMetadataName, data)
	}
	return err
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
