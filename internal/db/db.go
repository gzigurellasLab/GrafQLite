package db

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type DatabaseInfo struct {
	ID           string `json:"id"`
	CreationDate string `json:"creationDate"`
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
	Checkpoint() error
	Checkpoints() storage.Checkpoints
	Backup(string) error
	BackupArchive(string) error
	Close() error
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
	memory            cypher.MemoryPool // of the transactions
	ds                storeBackend
	databaseName      string
	accessMu          sync.RWMutex
	readOnly          atomic.Bool
	readOnlyInCluster atomic.Bool // the cluster stores it, and not the database
	constraintsMu     sync.RWMutex
	constraints       []uniqueConstraint
	indexes           []propertyIndex
	lookupIndexes     []propertyIndex
	fulltext          []graph.FulltextIndex
	vector            []graph.VectorIndex
	tokens            *tokenCatalog
	known             knownNames
	catalog           *graph.IndexCatalog
	graphType         graphTypeCatalog
	migrations        appliedMigrations
	schemaStore       schemaStore
	info              atomic.Pointer[DatabaseInfo]
	started           time.Time
	commitMu          sync.Mutex // held during a commit, after constraintsMu
	writeLocks        *writeLocks
	queryStatistics   cypher.QueryStatistics // see db.stats.collect
	mayWrite          func() error           // of a copy in a cluster
	group             string                 // the ID of the copies
	stopReplication   context.CancelFunc
	schemaReader      chan struct{}         // wakes readForeignSchema
	schemaFailure     atomic.Pointer[error] // of readForeignSchema
	planCacheMu       sync.RWMutex
	explainedPlans    map[string]struct{}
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
	if err := finishSaving(store); err != nil {
		_ = ds.Close()
		return nil, err
	}
	schema, err := loadSchema(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	info, err := loadDatabaseInfoFrom(store)
	if err != nil {
		_ = ds.Close()
		return nil, err
	}
	catalog := schema.catalog()
	ds.Graph().SetIndexCatalog(catalog)
	database := &DB{
		ds: ds, databaseName: cypher.DefaultDatabaseName, tokens: &tokenCatalog{store: store, tokens: schema.tokens},
		catalog: catalog, schemaStore: store, started: time.Now(),
		writeLocks: newWriteLocks(), explainedPlans: make(map[string]struct{}),
	}
	if file, ok := ds.(*storage.SingleFileStore); ok {
		file.RemoveChanges(database.obsoleteChanges)
		file.LimitLog(cypher.LogFileSize, obsoleteLog)
	}
	database.info.Store(&info)
	database.setSchema(schema.schemaState)
	database.readOnly.Store(schema.readOnly)
	return database, nil
}

// Path returns the database root directory.
func (d *DB) Path() string { return d.ds.Path() }

// Info returns the persistent identity metadata for this database.
func (d *DB) Info() DatabaseInfo { return *d.info.Load() }

// LastCommittedLSN returns the log position of the last committed graph write.
// It is persistent if it never goes back: a directory database counts from zero
// again when it is opened after a checkpoint.
func (d *DB) LastCommittedLSN() (lsn uint64, persistent bool) {
	lsn, _ = d.ds.Snapshot()
	_, persistent = d.ds.(*storage.SingleFileStore)
	return lsn, persistent
}

// Version returns the number of the last transaction. Transactions on the same
// copy, or on other copies in a cluster, have higher numbers later. The other
// result tells whether queries see it already, with its changes of the schema.
func (d *DB) Version() (version uint64, visible bool) {
	if file, ok := d.ds.(*storage.SingleFileStore); ok && file.Replicated() {
		return file.Version(), file.SchemaIsCurrent()
	}
	lsn, _ := d.LastCommittedLSN()
	return lsn, true
}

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
	if d.readOnly.Load() { // the settings are about the data
		return errReadOnly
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
	return d.statsSchemaRowsForGraph(nil)
}

func (d *DB) statsIndexRows() []any {
	_, current := d.ds.Snapshot()
	indexes, _ := d.statsSchemaRowsForGraph(current)
	return indexes
}

func (d *DB) statsSchemaRowsForGraph(g *graph.Graph) ([]any, []any) {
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
		totalSize, uniqueSize := graphIndexCardinality(g, row[4], row[5], schemaNames, properties)
		entry := map[string]any{
			"updatesSinceEstimation": int64(0),
			"indexType":              row[4],
			"totalSize":              totalSize,
			"indexProvider":          row[8],
			"properties":             properties,
			"estimatedUniqueSize":    uniqueSize,
		}
		if row[5] == "RELATIONSHIP" {
			entry["relationshipTypes"] = schemaNames
		} else {
			entry["labels"] = schemaNames
		}
		indexRows = append(indexRows, entry)
	}

	constraints := d.showConstraints("")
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

func graphIndexCardinality(g *graph.Graph, indexType, entityType any, schemaNames, rawProperties any) (int64, int64) {
	if g == nil || strings.EqualFold(fmt.Sprint(indexType), "LOOKUP") {
		return 0, 0
	}
	properties := statsStringSlice(rawProperties)
	if len(properties) == 0 {
		return 0, 0
	}
	entityKind := strings.ToUpper(fmt.Sprint(entityType))
	tokens := statsStringSlice(schemaNames)
	if len(tokens) == 0 {
		return 0, 0
	}
	seenEntities := make(map[uint64]struct{})
	uniqueValues := make(map[string]struct{})
	var totalSize int64
	visit := func(id uint64, props graph.Properties) {
		if _, seen := seenEntities[id]; seen {
			return
		}
		seenEntities[id] = struct{}{}
		var key strings.Builder
		for _, property := range properties {
			value, exists := props[property]
			if !exists || value == nil {
				return
			}
			encoded := graph.AppendValue(nil, value)
			key.WriteString(strconv.Itoa(len(encoded)))
			key.WriteByte(':')
			key.Write(encoded)
		}
		totalSize++
		uniqueValues[key.String()] = struct{}{}
	}
	for _, token := range tokens {
		if entityKind == "RELATIONSHIP" {
			for _, id := range g.RelIDsByType(token) {
				relationship := g.Rel(id)
				if relationship != nil {
					visit(id, relationship.Props)
				}
			}
			continue
		}
		for _, id := range g.NodesByLabel(token) {
			node := g.Node(id)
			if node != nil {
				visit(id, node.Props)
			}
		}
	}
	return totalSize, int64(len(uniqueValues))
}

func statsStringSlice(value any) []string {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if name, ok := value.(string); ok {
				result = append(result, name)
			}
		}
		return result
	default:
		return nil
	}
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
func (d *DB) Close() error {
	if d.stopReplication != nil {
		d.stopReplication()
	}
	return d.ds.Close()
}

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
	if _, err := loadSchemaTokensFrom(d.schemaStore); err != nil {
		return err
	}
	if _, err := loadGraphTypeFrom(d.schemaStore); err != nil {
		return err
	}
	if _, err := loadAppliedMigrationsFrom(d.schemaStore); err != nil {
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

// Checkpoint durably folds committed writes into the store's snapshot. It is
// available on a standalone database handle and does not require a manager or
// database catalog.
func (d *DB) Checkpoint() error {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	return d.ds.Checkpoint()
}

// Checkpoints returns what the checkpoints since the opening were, also those
// that the store has made on its own.
func (d *DB) Checkpoints() storage.Checkpoints { return d.ds.Checkpoints() }

func (d *DB) transactionID(params cypher.Params) string {
	if transactionID, ok := params[cypher.DatabaseTransactionIDParam].(string); ok && transactionID != "" {
		return transactionID
	}
	if connection, ok := params["__gql.connection"].(map[string]any); ok {
		connectionID, _ := connection["connectionId"].(string)
		number, _ := connection["transactionNumber"].(uint64)
		if connectionID != "" || number != 0 {
			return TransactionID(d.databaseName, connectionID, number)
		}
	}
	return TransactionID(d.databaseName, "", NextTransactionNumber())
}

// ListActiveLocks reports the entity locks that a transaction holds.
func (d *DB) ListActiveLocks(transactionID string) [][]any {
	if transactionID == "" {
		return nil
	}
	locks := d.writeLocks.list(transactionID)
	for i, lock := range locks {
		locks[i] = lock[:3]
	}
	return locks
}

// ListLocks returns a point-in-time view of locks currently held on this
// database handle. It is primarily used by the Bolt procedure adapter.
func (d *DB) ListLocks() [][]any { return d.writeLocks.list("") }

// BackupArchive creates a deterministic single-file backup container.
func (d *DB) BackupArchive(destination string) error {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	return d.ds.BackupArchive(destination)
}

// WriteArchive writes an archive of a database file that nobody uses. The archive
// has the name for the database.
func WriteArchive(path, name, destination string, compress bool) error {
	d, err := OpenSingleFile(path)
	if err != nil {
		return err
	}
	d.databaseName = name
	archive, err := d.OnlineBackup(compress, nil)
	if err = errors.Join(err, d.Close()); err != nil {
		return err
	}
	return os.WriteFile(destination, archive, 0o600)
}

// OnlineBackup returns an archive of the database, or of its changes after
// another archive. The database keeps its transactions from then on.
func (d *DB) OnlineBackup(compress bool, after *storage.BackupInformation) ([]byte, error) {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	file, ok := d.ds.(*storage.SingleFileStore)
	if !ok {
		if after != nil {
			return nil, storage.ErrNoLog
		}
		return d.archive()
	}
	request := storage.BackupRequest{Database: d.databaseName, DatabaseID: d.Info().ID, Compress: compress}
	if after != nil {
		request.After, request.Metadata = &after.Position, after.Metadata
	}
	return file.OnlineBackup(request)
}

// onlineBackup is OnlineBackup for a procedure. What another archive says about
// itself is in JSON, or empty.
func (d *DB) onlineBackup(compress bool, after string) ([]byte, error) {
	if after == "" {
		return d.OnlineBackup(compress, nil)
	}
	var parent storage.BackupInformation
	if err := json.Unmarshal([]byte(after), &parent); err != nil {
		return nil, fmt.Errorf("read the information of the former archive: %w", err)
	}
	return d.OnlineBackup(compress, &parent)
}

// archive returns what BackupArchive writes. The caller has constraintsMu.
func (d *DB) archive() ([]byte, error) {
	directory, err := os.MkdirTemp("", "gql-backup-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory) //nolint:errcheck
	file := filepath.Join(directory, "archive.gqlb")
	if err := d.ds.BackupArchive(file); err != nil {
		return nil, err
	}
	return os.ReadFile(file)
}

// RestoreArchive restores a single-file backup container into a new database
// directory and validates the archive contents before returning. A database in
// a single file is an archive too, if nobody has it open.
func RestoreArchive(source, destination string) error {
	return RestoreArchiveUntil(source, destination, storage.Until{})
}

// RestoreArchiveUntil is RestoreArchive for the state at a former time, which
// only the archives of running databases have.
func RestoreArchiveUntil(source, destination string, until storage.Until) error {
	if until != (storage.Until{}) && !strings.HasSuffix(destination, ".gqlite") {
		return errors.New("only a .gqlite file can have a former state")
	}
	if strings.HasSuffix(destination, ".gqlite") {
		restore := func(source, destination string) error {
			return storage.RestoreNativeArchiveUntil(source, destination, until)
		}
		if storage.IsSingleFile(source) && until == (storage.Until{}) {
			restore = storage.RestoreSingleFile
		}
		if err := restore(source, destination); err != nil {
			return err
		}
		restored, err := OpenSingleFile(destination)
		if err != nil {
			return fmt.Errorf("validate restored single-file archive: %w", err)
		}
		if err := restored.becomeIndependent(); err != nil {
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
	if err := restored.becomeIndependent(); err != nil {
		_ = restored.Close()
		return fmt.Errorf("validate restored single-file database: %w", err)
	}
	return restored.Close()
}

// becomeIndependent checks a restored database. If it comes from a cluster, it
// forgets the numbers of the changes there. It would otherwise take the first
// changes of another cluster for ones that it has already.
func (d *DB) becomeIndependent() error {
	if err := d.CheckIntegrity(); err != nil {
		return err
	}
	if file, ok := d.ds.(*storage.SingleFileStore); ok {
		return file.ForgetReplication()
	}
	return nil
}

// ReadOnly reports whether writes to this database are rejected, because of its
// access mode or of the settings of the server. The access mode is persisted
// beside the database snapshot so it survives manager restarts.
func (d *DB) ReadOnly() bool {
	return d.readOnly.Load() || d.readOnlyInCluster.Load() || cypher.ReadOnlyBySettings(d.databaseName)
}

// SetReadOnly changes and persists the database access mode.
func (d *DB) SetReadOnly(readOnly bool) error {
	d.accessMu.Lock()
	defer d.accessMu.Unlock()
	if err := persistReadOnlyTo(d.schemaStore, readOnly); err != nil {
		return err
	}
	d.readOnly.Store(readOnly)
	return nil
}

// errReadOnly is the error of a write to a read-only database. A query that has
// clauses for writes but changes nothing does not get it.
var errReadOnly = commandErrorf("Neo.ClientError.General.WriteOnReadOnlyAccessDatabase",
	"No write operations are allowed on this database. The database is in read-only mode on this GrafQLite instance.").
	with(gqlstatus.New("42N18"))

func (d *DB) ensureWritable() error {
	if d.ReadOnly() {
		return errReadOnly
	}
	if d.mayWrite == nil {
		return nil
	}
	if failure := d.schemaFailure.Load(); failure != nil {
		return *failure
	}
	return d.mayWrite()
}
