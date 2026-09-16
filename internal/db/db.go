package db

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/storage"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type DatabaseInfo struct {
	ID           string `json:"id"`
	CreationDate string `json:"creationDate"`
}

func databaseInfoPath(root string) string { return filepath.Join(root, "database-info.json") }

func loadDatabaseInfo(root string) (DatabaseInfo, error) {
	return loadDatabaseInfoFrom(fileSchemaStore{root: root})
}

func loadDatabaseInfoFrom(store schemaStore) (DatabaseInfo, error) {
	data, err := store.Load("database-info.json")
	if err == nil {
		var info DatabaseInfo
		if err := json.Unmarshal(data, &info); err != nil {
			return DatabaseInfo{}, fmt.Errorf("load database info: %w", err)
		}
		if info.ID != "" && info.CreationDate != "" {
			return info, nil
		}
		return DatabaseInfo{}, fmt.Errorf("load database info: incomplete metadata")
	}
	if !os.IsNotExist(err) {
		return DatabaseInfo{}, err
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return DatabaseInfo{}, fmt.Errorf("create database id: %w", err)
	}
	info := DatabaseInfo{ID: fmt.Sprintf("%X", idBytes), CreationDate: time.Now().UTC().Format(time.RFC3339Nano)}
	data, err = json.MarshalIndent(info, "", "  ")
	if err != nil {
		return DatabaseInfo{}, err
	}
	if err := store.Save("database-info.json", data); err != nil {
		return DatabaseInfo{}, err
	}
	return info, nil
}

type accessMetadata struct {
	ReadOnly bool `json:"readOnly"`
}

type storeBackend interface {
	Graph() *graph.Graph
	Path() string
	Snapshot() (uint64, *graph.Graph)
	CommitTx(uint64, []storage.Mutation) error
	CheckIntegrity() error
	Backup(string) error
	BackupArchive(string) error
	Close() error
}

func loadReadOnly(path string) (bool, error) {
	return loadReadOnlyFrom(fileSchemaStore{root: path})
}

func loadReadOnlyFrom(store schemaStore) (bool, error) {
	data, err := store.Load("access.json")
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var metadata accessMetadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return false, fmt.Errorf("load database access mode: %w", err)
	}
	return metadata.ReadOnly, nil
}

func persistReadOnly(path string, readOnly bool) error {
	return persistReadOnlyTo(fileSchemaStore{root: path}, readOnly)
}

func persistReadOnlyTo(store schemaStore, readOnly bool) error {
	data, err := json.MarshalIndent(accessMetadata{ReadOnly: readOnly}, "", "  ")
	if err != nil {
		return err
	}
	return store.Save("access.json", data)
}

const walSegmentBytes int64 = 1 << 20 // rotate WAL segments at ~1 MiB

// DB is a graph database backed by a durable snapshot + write-ahead log. Reads take an MVCC snapshot of the
// committed version (an atomic pointer load) and run against it without blocking, so many readers proceed
// concurrently. Writers are serialized on wmu: each builds its result on a clone, appends the delta to the
// WAL, then atomically publishes the new committed version — giving writers linearizability and readers
// snapshot isolation.
type DB struct {
	ds            storeBackend
	accessMu      sync.RWMutex
	readOnly      bool
	constraintsMu sync.RWMutex
	constraints   []uniqueConstraint
	indexes       []propertyIndex
	fulltext      []graph.FulltextIndex
	vector        []graph.VectorIndex
	catalog       *graph.IndexCatalog
	schemaStore   schemaStore
	info          DatabaseInfo
}

// Open opens (or creates) the database rooted at path, backed by the default in-memory storage engine.
func Open(path string) (*DB, error) {
	if strings.HasSuffix(path, ".gqlite") {
		return OpenSingleFile(path)
	}
	return openWith(path, nil)
}

// OpenWith opens (or creates) the database rooted at path and lets the caller choose which StorageEngine backs it. A nil
// newEngine uses the default in-memory engine; pass a factory returning another graph.StorageEngine (for example a
// disk-backed one) to select that backend without changing any query API. This is how the manager injects its chosen
// storage implementation.
func OpenWith(path string, newEngine func() graph.StorageEngine) (*DB, error) {
	if strings.HasSuffix(path, ".gqlite") {
		return OpenSingleFile(path)
	}
	return openWith(path, newEngine)
}

func openWith(path string, newEngine func() graph.StorageEngine) (*DB, error) {
	ds, err := storage.OpenDurableWith(path, walSegmentBytes, newEngine)
	if err != nil {
		return nil, err
	}
	return openWithBackend(ds, fileSchemaStore{root: ds.Path()})
}

// OpenSingleFile opens the native single-file backend through the same Cypher
// facade. Schema catalogs and database metadata are stored as metadata records
// in the file; no sidecar directory is created.
func OpenSingleFile(path string) (*DB, error) {
	ds, err := storage.OpenSingleFile(path, 0)
	if err != nil {
		return nil, err
	}
	return openWithBackend(ds, singleFileSchemaStore{store: ds})
}

func openWithBackend(ds storeBackend, store schemaStore) (*DB, error) {
	constraints, err := loadConstraintsFrom(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	indexes, err := loadIndexesFrom(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	fulltext, err := loadFulltextIndexesFrom(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	vector, err := loadVectorIndexesFrom(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	info, err := loadDatabaseInfoFrom(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	catalog := graph.NewIndexCatalog()
	for _, index := range fulltext {
		catalog.PutFulltext(index)
	}
	for _, index := range vector {
		catalog.PutVector(index)
	}
	ds.Graph().SetIndexCatalog(catalog)
	readOnly, err := loadReadOnlyFrom(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	return &DB{ds: ds, readOnly: readOnly, constraints: constraints, indexes: indexes, fulltext: fulltext, vector: vector, catalog: catalog, schemaStore: store, info: info}, nil
}

// Path returns the database root directory.
func (d *DB) Path() string { return d.ds.Path() }

// Info returns the persistent identity metadata for this database.
func (d *DB) Info() DatabaseInfo { return d.info }

// LoadMetadata reads an application metadata value. Directory databases use
// a durable sidecar file; single-file databases store the same value inside
// the .gqlite file.
func (d *DB) LoadMetadata(name string) ([]byte, bool, error) {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	data, err := d.schemaStore.Load(name)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return append([]byte(nil), data...), true, nil
}

// SaveMetadata durably replaces an application metadata value.
func (d *DB) SaveMetadata(name string, data []byte) error {
	if err := d.ensureWritable(); err != nil {
		return err
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	return d.schemaStore.Save(name, append([]byte(nil), data...))
}

// statsSchemaRows adapts the administrative schema catalog to the shape used
// by db.stats.retrieve('GRAPH COUNTS'). The statistics procedure runs inside
// Cypher and therefore receives this immutable snapshot through reserved
// context values, just like database identity metadata.
func (d *DB) statsSchemaRows() ([]any, []any) {
	indexes := d.showIndexes()
	indexRows := make([]any, 0, len(indexes.Rows))
	for _, row := range indexes.Rows {
		if len(row) < 9 {
			continue
		}
		properties := row[7]
		if properties == nil {
			properties = []any{}
		}
		schemaNames := row[6]
		if schemaNames == nil {
			schemaNames = []any{}
		}
		entry := map[string]any{
			"updatesSinceEstimation": int64(0),
			"indexType":              row[4],
			"totalSize":              int64(0),
			"indexProvider":          row[8],
			"properties":             properties,
			"estimatedUniqueSize":    int64(0),
		}
		if row[5] == "RELATIONSHIP" {
			entry["relationshipTypes"] = schemaNames
		} else {
			entry["labels"] = schemaNames
		}
		indexRows = append(indexRows, entry)
	}

	constraints := d.showConstraints()
	constraintRows := make([]any, 0, len(constraints.Rows))
	for _, row := range constraints.Rows {
		if len(row) < 6 {
			continue
		}
		entry := map[string]any{
			"type":       row[2],
			"properties": row[5],
		}
		if row[3] == "RELATIONSHIP" {
			entry["relationshipTypes"] = row[4]
		} else {
			entry["label"] = firstSchemaName(row[4])
		}
		constraintRows = append(constraintRows, entry)
	}
	return indexRows, constraintRows
}

func firstSchemaName(value any) any {
	if values, ok := value.([]any); ok && len(values) > 0 {
		return values[0]
	}
	if values, ok := value.([]string); ok && len(values) > 0 {
		return values[0]
	}
	return value
}

// Close releases the underlying store handle.
func (d *DB) Close() error { return d.ds.Close() }

// CheckIntegrity validates the durable snapshot and WAL without changing the
// live database state.
func (d *DB) CheckIntegrity() error {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	if err := d.ds.CheckIntegrity(); err != nil {
		return err
	}
	// Reloading the catalogs validates their JSON shape and schema metadata too.
	if _, err := loadConstraintsFrom(d.schemaStore); err != nil {
		return err
	}
	if _, err := loadIndexesFrom(d.schemaStore); err != nil {
		return err
	}
	if _, err := loadFulltextIndexesFrom(d.schemaStore); err != nil {
		return err
	}
	if _, err := loadVectorIndexesFrom(d.schemaStore); err != nil {
		return err
	}
	return nil
}

// Backup creates a validated, checkpointed copy of the complete database
// directory. The destination must not already exist.
func (d *DB) Backup(destination string) error {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	return d.ds.Backup(destination)
}

// BackupArchive creates a deterministic single-file backup container.
func (d *DB) BackupArchive(destination string) error {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	return d.ds.BackupArchive(destination)
}

// RestoreArchive restores a single-file backup container into a new database
// directory and validates the archive contents before returning.
func RestoreArchive(source, destination string) error {
	if strings.HasSuffix(destination, ".gqlite") {
		if err := storage.RestoreNativeArchive(source, destination); err != nil {
			return err
		}
		restored, err := OpenSingleFile(destination)
		if err != nil {
			return fmt.Errorf("validate restored single-file archive: %w", err)
		}
		if err := restored.CheckIntegrity(); err != nil {
			_ = restored.Close()
			return fmt.Errorf("validate restored single-file archive: %w", err)
		}
		return restored.Close()
	}
	if err := storage.RestoreArchive(source, destination); err != nil {
		return err
	}
	restored, err := Open(destination)
	if err != nil {
		return fmt.Errorf("validate restored backup: %w", err)
	}
	if err := restored.CheckIntegrity(); err != nil {
		_ = restored.Close()
		return fmt.Errorf("validate restored backup: %w", err)
	}
	return restored.Close()
}

// RestoreSingleFile validates and installs a native single-file database.
func RestoreSingleFile(source, destination string) error {
	if err := storage.RestoreSingleFile(source, destination); err != nil {
		return err
	}
	restored, err := OpenSingleFile(destination)
	if err != nil {
		return fmt.Errorf("validate restored single-file database: %w", err)
	}
	if err := restored.CheckIntegrity(); err != nil {
		_ = restored.Close()
		return fmt.Errorf("validate restored single-file database: %w", err)
	}
	return restored.Close()
}

// ReadOnly reports whether writes to this database are rejected. The setting
// is persisted beside the database snapshot so it survives manager restarts.
func (d *DB) ReadOnly() bool {
	d.accessMu.RLock()
	defer d.accessMu.RUnlock()
	return d.readOnly
}

// SetReadOnly changes and persists the database access mode.
func (d *DB) SetReadOnly(readOnly bool) error {
	d.accessMu.Lock()
	defer d.accessMu.Unlock()
	if err := persistReadOnlyTo(d.schemaStore, readOnly); err != nil {
		return err
	}
	d.readOnly = readOnly
	return nil
}

var errReadOnly = errors.New("database is read-only")

func (d *DB) ensureWritable() error {
	if d.ReadOnly() {
		return errReadOnly
	}
	return nil
}
