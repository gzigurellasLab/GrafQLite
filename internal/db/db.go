// Package db provides the top-level database facade: a durable store (snapshot plus write-ahead log)
// and a Cypher query entry point. Read queries observe the committed in-memory cache under a shared
// lock; mutating queries run on a clone, append their delta to the WAL (fsynced), then swap the
// validated result into place — so writes are durable across crashes without re-serializing the whole
// graph per statement.
package db

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/storage"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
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

// Stats summarizes the database from a lock-free MVCC snapshot: counts, distinct labels, and relationship
// types.
func (d *DB) Stats() Stats {
	g := d.ds.Graph()
	return Stats{Nodes: g.NodeCount(), Relationships: g.RelCount(), Labels: g.Labels(), Types: g.Types()}
}

// Node returns a point-in-time copy of a node. It is intended for read-only
// adapters such as the local web editor and avoids exposing the storage graph
// to callers outside this package.
func (d *DB) Node(id uint64) *graph.Node {
	n := d.ds.Graph().Node(id)
	if n == nil || n.Deleted {
		return nil
	}
	copyNode := *n
	copyNode.Labels = append([]string(nil), n.Labels...)
	copyNode.Props = cloneProperties(n.Props)
	return &copyNode
}

// Relationship returns a point-in-time copy of a relationship.
func (d *DB) Relationship(id uint64) *graph.Relationship {
	r := d.ds.Graph().Rel(id)
	if r == nil || r.Deleted {
		return nil
	}
	copyRel := *r
	copyRel.Props = cloneProperties(r.Props)
	return &copyRel
}

// ExploreNodes returns a bounded, deterministic page of nodes matching a
// label and a textual search over the id or property values. The scan stops as
// soon as the requested page and one look-ahead item are found, so callers do
// not receive an unbounded graph snapshot.
func (d *DB) ExploreNodes(labels []string, search string, offset, limit int) (nodes []*graph.Node, more bool) {
	if limit <= 0 {
		return []*graph.Node{}, false
	}
	search = strings.ToLower(search)
	matched := 0
	d.ds.Graph().ForEachNodeID(func(id uint64) bool {
		n := d.ds.Graph().Node(id)
		if n == nil || n.Deleted {
			return true
		}
		if len(labels) > 0 && !containsAnyString(n.Labels, labels) {
			return true
		}
		if search != "" {
			idText := strconv.FormatUint(id, 10)
			propsText := strings.ToLower(fmt.Sprint(n.Props))
			if !strings.Contains(idText, search) && !strings.Contains(propsText, search) {
				return true
			}
		}
		if matched < offset {
			matched++
			return true
		}
		if len(nodes) >= limit {
			more = true
			return false
		}
		nodes = append(nodes, d.Node(id))
		matched++
		return true
	})
	return nodes, more
}

// RelationshipsBetween returns only relationships whose two endpoints are in
// the supplied bounded node set.
func (d *DB) RelationshipsBetween(nodeIDs map[uint64]bool, limit int) (rels []*graph.Relationship, more bool) {
	if limit <= 0 {
		return []*graph.Relationship{}, false
	}
	for _, id := range d.ds.Graph().AllRelIDs() {
		rel := d.ds.Graph().Rel(id)
		if rel == nil || rel.Deleted || !nodeIDs[rel.Start] || !nodeIDs[rel.End] {
			continue
		}
		if len(rels) >= limit {
			return rels, true
		}
		rels = append(rels, d.Relationship(id))
	}
	return rels, false
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func containsAnyString(values, wanted []string) bool {
	for _, candidate := range wanted {
		if containsString(values, candidate) {
			return true
		}
	}
	return false
}

func cloneProperties(props graph.Properties) graph.Properties {
	if props == nil {
		return graph.Properties{}
	}
	out := make(graph.Properties, len(props))
	for key, value := range props {
		out[key] = value
	}
	return out
}

// Stats is a point-in-time summary of database contents.
type Stats struct {
	Nodes         int      `json:"nodes"`
	Relationships int      `json:"relationships"`
	Labels        []string `json:"labels"`
	Types         []string `json:"types"`
}

// SchemaTokens returns the currently materialized schema-token names. It is a
// snapshot used by Bolt authorization to distinguish editor writes to existing
// tokens from publisher writes that introduce new tokens.
func (d *DB) SchemaTokens() (labels, types, properties []string) {
	g := d.ds.Graph()
	seenLabels := make(map[string]struct{})
	seenTypes := make(map[string]struct{})
	seenProperties := make(map[string]struct{})
	for _, n := range g.Nodes() {
		for _, label := range n.Labels {
			seenLabels[label] = struct{}{}
		}
		for key := range n.Props {
			seenProperties[key] = struct{}{}
		}
	}
	for _, r := range g.Rels() {
		seenTypes[r.Type] = struct{}{}
		for key := range r.Props {
			seenProperties[key] = struct{}{}
		}
	}
	for value := range seenLabels {
		labels = append(labels, value)
	}
	for value := range seenTypes {
		types = append(types, value)
	}
	for value := range seenProperties {
		properties = append(properties, value)
	}
	sort.Strings(labels)
	sort.Strings(types)
	sort.Strings(properties)
	return labels, types, properties
}

// Query parses and executes a Cypher statement. Mutating statements are committed durably; read
// statements observe the committed graph.
func (d *DB) Query(src string) (*cypher.Result, error) {
	return d.QueryParams(src, nil)
}

// QueryParams parses and executes a Cypher statement with query parameters.
func (d *DB) QueryParams(src string, p cypher.Params) (*cypher.Result, error) {
	params := make(cypher.Params, len(p)+1)
	for key, value := range p {
		params[key] = value
	}
	if _, ok := params["__gql.databaseInfo"]; !ok {
		params["__gql.databaseInfo"] = map[string]any{
			"id":           d.info.ID,
			"name":         "gql",
			"creationDate": d.info.CreationDate,
		}
	}
	if _, ok := params["__gql.statsIndexes"]; !ok {
		indexes, constraints := d.statsSchemaRows()
		params["__gql.statsIndexes"] = indexes
		params["__gql.statsConstraints"] = constraints
	}
	p = params
	if c, ok, err := constraintStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.createConstraint(c)
	}
	if m := dropConstraintRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.dropConstraint(m[1], strings.TrimSpace(m[2]) != "")
	}
	if idx, ok, err := indexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.createIndex(idx)
	}
	if idx, ok, err := fulltextIndexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.createFulltextIndex(idx)
	}
	if idx, ok, err := vectorIndexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.createVectorIndex(idx)
	}
	if m := dropFulltextIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.dropFulltextIndex(m[1], strings.TrimSpace(m[2]) != "")
	}
	if m := dropVectorIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.dropVectorIndex(m[1], strings.TrimSpace(m[2]) != "")
	}
	if m := dropIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		return &cypher.Result{}, d.dropAnyIndex(m[1], strings.TrimSpace(m[2]) != "")
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW CONSTRAINTS") {
		return d.showConstraints(), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW INDEXES") {
		return d.showIndexes(), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW FULLTEXT INDEXES") {
		return d.showIndexesByType("FULLTEXT"), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW VECTOR INDEXES") {
		return d.showIndexesByType("VECTOR"), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW RANGE INDEXES") {
		return d.showIndexesByType("RANGE"), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW TEXT INDEXES") {
		return d.showIndexesByType("TEXT"), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW LOOKUP INDEXES") {
		return d.showIndexesByType("LOOKUP"), nil
	}
	if result, handled, err := showAdminPipeline(src, "SHOW PROCEDURES YIELD ", d.showProcedures()); handled {
		return result, err
	}
	if result, handled, err := showAdminPipeline(src, "SHOW DATABASES YIELD ", d.showDatabases()); handled {
		return result, err
	}
	for _, view := range []struct {
		prefix string
		result *cypher.Result
	}{
		{"SHOW CONSTRAINTS YIELD ", d.showConstraints()},
		{"SHOW INDEXES YIELD ", d.showIndexes()},
		{"SHOW FULLTEXT INDEXES YIELD ", d.showIndexesByType("FULLTEXT")},
		{"SHOW VECTOR INDEXES YIELD ", d.showIndexesByType("VECTOR")},
		{"SHOW RANGE INDEXES YIELD ", d.showIndexesByType("RANGE")},
		{"SHOW TEXT INDEXES YIELD ", d.showIndexesByType("TEXT")},
		{"SHOW LOOKUP INDEXES YIELD ", d.showIndexesByType("LOOKUP")},
	} {
		if result, handled, err := showAdminPipeline(src, view.prefix, view.result); handled {
			return result, err
		}
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW DATABASES") {
		return d.showDatabases(), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW PROCEDURES") {
		return d.showProcedures(), nil
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(src, ";")), "SHOW TRANSACTIONS") {
		return d.showTransactions(p), nil
	}
	if match := showTransactionsByIDRE.FindStringSubmatch(src); match != nil {
		ids, err := parseTransactionIDs(match[1])
		if err != nil {
			return &cypher.Result{}, err
		}
		filtered := make(cypher.Params, len(p)+1)
		for key, value := range p {
			filtered[key] = value
		}
		filtered["__gql.transactionIDs"] = ids
		return d.showTransactions(filtered), nil
	}
	if result, handled, err := showAdminPipeline(src, "SHOW TRANSACTIONS YIELD ", d.showTransactions(p)); handled {
		return result, err
	}
	q, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	if cypher.HasCreate(q) {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, err
		}
		d.constraintsMu.RLock()
		defer d.constraintsMu.RUnlock()
		// Multi-writer: execute on a private clone with no global lock held (writers run concurrently), then
		// commit optimistically. On a write conflict we retry against a fresh snapshot; bounded so a livelock
		// cannot spin forever.
		// Conflicts are transient (a retried CREATE re-clones a fresh base and allocates new IDs), so we retry
		// until success. The cap is only a safety bound against pathological livelock; finite workloads always
		// terminate well before it because each retry advances the base past prior concurrent commits.
		const maxAttempts = 100_000
		var lastErr error
		for range maxAttempts {
			// Capture the base version and its graph atomically so they can never skew apart; a skewed pair would let a
			// writer re-allocate an ID another commit just created and pass conflict detection (a lost update).
			base, before := d.ds.Snapshot()
			next := graph.Clone(before)
			res, err := cypher.ExecParams(next, q, p)
			if err != nil {
				return res, err // failed write: nothing is logged or applied
			}
			if err := validateConstraints(next, d.constraints); err != nil {
				return res, err
			}
			delta := storage.DiffGraphs(before, next)
			if len(delta) == 0 && os.Getenv("GDB_DBG_COMMIT") != "" {
				fmt.Fprintf(os.Stderr, "EMPTY-DELTA write base=%d beforeNodes=%d nextNodes=%d\n", base, before.NodeCount(), next.NodeCount())
			}
			cerr := d.ds.CommitTx(base, delta)
			if cerr == nil {
				return res, nil
			}
			lastErr = cerr
			if !errors.Is(cerr, storage.ErrConflict) {
				return res, cerr // non-conflict error: do not retry
			}
			// conflict: another commit touched our write set; loop to rebase and try again
		}
		return nil, lastErr
	}
	// Read: run against a consistent MVCC snapshot of the committed state. No lock is taken, so concurrent
	// reads never block each other or writers.
	snap := d.Begin()
	res, err := cypher.ExecParams(snap.g, q, p)
	return res, err
}

// showAdminPipeline applies the read-only projection clauses commonly
// used with Neo4j's SHOW table outputs. Keep this separate from the
// Cypher parser: SHOW is an administrative table source, not a graph clause,
// but its YIELD/WHERE/RETURN/ORDER BY tail still has observable semantics.
func showAdminPipeline(src, prefix string, source *cypher.Result) (*cypher.Result, bool, error) {
	text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(src), ";"))
	if len(text) < len(prefix) || !strings.EqualFold(text[:len(prefix)], prefix) {
		return nil, false, nil
	}
	rest := strings.TrimSpace(text[len(prefix):])
	returnAt := indexFold(rest, " RETURN ")
	hasReturn := returnAt >= 0
	yieldText := rest
	returnText := ""
	if hasReturn {
		yieldText = strings.TrimSpace(rest[:returnAt])
		returnText = strings.TrimSpace(rest[returnAt+len(" RETURN "):])
	}
	orderText := ""
	orderSource := &returnText
	if !hasReturn {
		orderSource = &yieldText
	}
	if orderAt := indexFold(*orderSource, " ORDER BY "); orderAt >= 0 {
		orderText = strings.TrimSpace((*orderSource)[orderAt+len(" ORDER BY "):])
		*orderSource = strings.TrimSpace((*orderSource)[:orderAt])
	}
	whereText := ""
	if whereAt := indexFold(yieldText, " WHERE "); whereAt >= 0 {
		whereText = strings.TrimSpace(yieldText[whereAt+len(" WHERE "):])
		yieldText = strings.TrimSpace(yieldText[:whereAt])
	}
	if !hasReturn {
		returnText = yieldText
	}

	available := make(map[string]int, len(source.Columns))
	for i, column := range source.Columns {
		available[column] = i
	}
	selected, err := parseShowSelectors(yieldText, available)
	if err != nil {
		return nil, true, err
	}
	rows := make([]map[string]any, 0, len(source.Rows))
	for _, row := range source.Rows {
		values := make(map[string]any, len(source.Columns))
		for i, column := range source.Columns {
			if i < len(row) {
				values[column] = row[i]
			}
		}
		if whereText != "" && !showProcedureWhere(values, whereText) {
			continue
		}
		projected := make(map[string]any, len(selected))
		for _, selector := range selected {
			projected[selector.alias] = values[selector.source]
		}
		rows = append(rows, projected)
	}
	returned, err := parseShowSelectors(returnText, nil)
	if err != nil {
		return nil, true, err
	}
	if orderText != "" {
		order, descending, err := parseShowOrder(orderText)
		if err != nil {
			return nil, true, err
		}
		sort.SliceStable(rows, func(i, j int) bool {
			left, right := fmt.Sprint(rows[i][order]), fmt.Sprint(rows[j][order])
			if descending {
				return left > right
			}
			return left < right
		})
	}
	result := &cypher.Result{}
	for _, selector := range returned {
		result.Columns = append(result.Columns, selector.alias)
	}
	for _, row := range rows {
		out := make([]any, len(returned))
		for i, selector := range returned {
			out[i] = row[selector.source]
		}
		result.Rows = append(result.Rows, out)
		result.RawRows = append(result.RawRows, out)
	}
	return result, true, nil
}

// ShowAdminPipeline applies the same projection/filter/order semantics used
// by the database's SHOW views to an administrative result owned by another
// package, such as Bolt user administration.
func ShowAdminPipeline(src, prefix string, source *cypher.Result) (*cypher.Result, bool, error) {
	return showAdminPipeline(src, prefix, source)
}

type showSelector struct{ source, alias string }

func parseShowSelectors(text string, available map[string]int) ([]showSelector, error) {
	if strings.TrimSpace(text) == "*" {
		if available == nil {
			return nil, fmt.Errorf("cypher: SHOW PROCEDURES RETURN * requires YIELD columns")
		}
		out := make([]showSelector, 0, len(available))
		for column := range available {
			out = append(out, showSelector{source: column, alias: column})
		}
		sort.Slice(out, func(i, j int) bool { return available[out[i].source] < available[out[j].source] })
		return out, nil
	}
	var out []showSelector
	for _, item := range strings.Split(text, ",") {
		fields := strings.Fields(strings.TrimSpace(item))
		if len(fields) == 0 || len(fields) > 3 || (len(fields) == 3 && !strings.EqualFold(fields[1], "AS")) {
			return nil, fmt.Errorf("cypher: invalid SHOW PROCEDURES selector %q", item)
		}
		selector := showSelector{source: fields[0], alias: fields[0]}
		if len(fields) == 3 {
			selector.alias = fields[2]
		}
		if available != nil {
			if _, ok := available[selector.source]; !ok {
				return nil, fmt.Errorf("cypher: unknown SHOW PROCEDURES column %q", selector.source)
			}
		}
		out = append(out, selector)
	}
	return out, nil
}

func showProcedureWhere(values map[string]any, expression string) bool {
	if match := regexp.MustCompile(`(?is)^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*['"]([^'"]*)['"]$`).FindStringSubmatch(strings.TrimSpace(expression)); match != nil {
		return fmt.Sprint(values[match[1]]) == match[2]
	}
	if match := regexp.MustCompile(`(?is)^([A-Za-z_][A-Za-z0-9_]*)\s+IN\s*\[(.*)\]$`).FindStringSubmatch(strings.TrimSpace(expression)); match != nil {
		for _, item := range strings.Split(match[2], ",") {
			item = strings.Trim(strings.TrimSpace(item), "'\"")
			if fmt.Sprint(values[match[1]]) == item {
				return true
			}
		}
	}
	return false
}

func parseShowOrder(text string) (string, bool, error) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 || len(fields) > 2 {
		return "", false, fmt.Errorf("cypher: invalid SHOW PROCEDURES ORDER BY")
	}
	return fields[0], len(fields) == 2 && strings.EqualFold(fields[1], "DESC"), nil
}

func indexFold(text, needle string) int {
	return strings.Index(strings.ToLower(text), strings.ToLower(needle))
}

// Begin starts a read transaction, capturing an MVCC snapshot of the current committed state: an immutable
// graph reference plus the commit LSN at which it was taken. Reads run against this frozen view; commits that
// land after Begin() are invisible to it (snapshot isolation). The returned Snapshot is safe for concurrent use.
func (d *DB) Begin() *Snapshot {
	snap, g := d.ds.Snapshot()
	return &Snapshot{g: g, ts: snap}
}

// Snapshot is a point-in-time, read-only view of committed data for MVCC reads. It holds an immutable graph
// reference and the commit LSN at which it was taken; concurrent writes after capture do not affect it.
type Snapshot struct {
	g  *graph.Graph
	ts uint64 // commit LSN observed when the snapshot was taken
}

// CommitID returns the commit (LSN) this snapshot reflects — its MVCC version for isolation bookkeeping.
func (s *Snapshot) CommitID() uint64 { return s.ts }

// WorkingTxn is a mutable working copy of the committed graph backing an explicit transaction. Statements run against
// Work so they observe each other's writes; Before and BaseLSN are captured atomically at begin so the accumulated
// mutations can later be diffed and published atomically (commit) or simply dropped (rollback). This mirrors Neo4j's
// explicit-transaction model on top of the MVCC store.
type WorkingTxn struct {
	Before  *graph.Graph // committed snapshot at begin — the diff baseline
	Work    *graph.Graph // mutable working copy statements execute against
	BaseLSN uint64       // LSN the eventual commit is validated against
}

// BeginWorking captures an MVCC snapshot of the current committed state and returns a private working copy for it. Run
// Cypher statements against txn.Work (via cypher.ExecParams) to accumulate changes; publish them with CommitWorking or drop
// the txn to roll back.
func (d *DB) BeginWorking() *WorkingTxn {
	snap, before := d.ds.Snapshot()
	return &WorkingTxn{Before: before, Work: graph.Clone(before), BaseLSN: snap}
}

// CommitWorking atomically publishes the mutations observed between txn.Before and txn.Work by diffing them and committing
// against txn.BaseLSN. It returns an error (e.g. a write conflict) if the store rejects the commit; on error the caller
// should treat the transaction as rolled back.
func (d *DB) CommitWorking(txn *WorkingTxn) error {
	if err := d.ensureWritable(); err != nil {
		return err
	}
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	if err := validateConstraints(txn.Work, d.constraints); err != nil {
		return err
	}
	return d.ds.CommitTx(txn.BaseLSN, storage.DiffGraphs(txn.Before, txn.Work))
}

func (d *DB) createConstraint(c uniqueConstraint) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	for _, existing := range d.constraints {
		if existing.Name == c.Name {
			if existing.Label == c.Label && existing.Property == c.Property && reflect.DeepEqual(existing.Properties, c.Properties) && existing.Kind == c.Kind && existing.EntityType == c.EntityType && existing.ValueType == c.ValueType {
				if c.IfNotExists {
					return nil
				}
				return fmt.Errorf("constraint `%s` already exists", c.Name)
			}
			return fmt.Errorf("constraint `%s` already exists", c.Name)
		}
	}
	if err := validateConstraints(d.ds.Graph(), []uniqueConstraint{c}); err != nil {
		return err
	}
	next := append(append([]uniqueConstraint(nil), d.constraints...), c)
	if err := persistConstraintsTo(d.schemaStore, next); err != nil {
		return err
	}
	d.constraints = next
	return nil
}

func (d *DB) dropConstraint(name string, ifExists bool) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]uniqueConstraint, 0, len(d.constraints))
	found := false
	for _, c := range d.constraints {
		if c.Name == name {
			found = true
			continue
		}
		next = append(next, c)
	}
	if !found {
		if ifExists {
			return nil
		}
		return fmt.Errorf("constraint `%s` does not exist", name)
	}
	if err := persistConstraintsTo(d.schemaStore, next); err != nil {
		return err
	}
	d.constraints = next
	return nil
}

func (d *DB) showConstraints() *cypher.Result {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	cols := []string{"id", "name", "type", "entityType", "labelsOrTypes", "properties", "ownedIndex", "propertyType", "indexType", "options"}
	res := &cypher.Result{Columns: cols}
	for i, c := range d.constraints {
		typ := c.Kind
		if typ == "" {
			typ = "PROPERTY_UNIQUENESS"
		}
		if typ == "NODE_UNIQUENESS" {
			typ = "UNIQUENESS"
		}
		propertyType := any(nil)
		if c.ValueType != "" {
			propertyType = c.ValueType
		}
		properties := c.Properties
		if len(properties) == 0 {
			properties = []string{c.Property}
		}
		entityType := c.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		row := []any{int64(i), c.Name, typ, entityType, []any{c.Label}, properties, nil, propertyType, "RANGE", map[string]any{}}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func (d *DB) createIndex(idx propertyIndex) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if idx.EntityType == "" {
		idx.EntityType = "NODE"
	}
	for _, existing := range d.indexes {
		if existing.Name == idx.Name {
			existingEntityType := existing.EntityType
			if existingEntityType == "" {
				existingEntityType = "NODE"
			}
			existingType := existing.Type
			if existingType == "" {
				existingType = "RANGE"
			}
			if existing.Label == idx.Label && existing.RelationshipType == idx.RelationshipType && existing.Property == idx.Property && existingType == idx.Type && existingEntityType == idx.EntityType && idx.IfNotExists {
				return nil
			}
			return fmt.Errorf("index `%s` already exists", idx.Name)
		}
	}
	next := append(append([]propertyIndex(nil), d.indexes...), idx)
	if err := persistIndexesTo(d.schemaStore, next); err != nil {
		return err
	}
	d.indexes = next
	return nil
}

func (d *DB) dropIndex(name string, ifExists bool) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]propertyIndex, 0, len(d.indexes))
	found := false
	for _, idx := range d.indexes {
		if idx.Name == name {
			found = true
			continue
		}
		next = append(next, idx)
	}
	if !found {
		if ifExists {
			return nil
		}
		return fmt.Errorf("index `%s` does not exist", name)
	}
	if err := persistIndexesTo(d.schemaStore, next); err != nil {
		return err
	}
	d.indexes = next
	return nil
}

// dropAnyIndex implements Neo4j's generic DROP INDEX spelling.  The
// type-specific forms remain available, but Neo4j accepts the generic form
// for range, text, full-text, and vector indexes alike.
func (d *DB) dropAnyIndex(name string, ifExists bool) error {
	d.constraintsMu.RLock()
	fulltext := false
	vector := false
	for _, idx := range d.fulltext {
		if idx.Name == name {
			fulltext = true
			break
		}
	}
	if !fulltext {
		for _, idx := range d.vector {
			if idx.Name == name {
				vector = true
				break
			}
		}
	}
	d.constraintsMu.RUnlock()
	if fulltext {
		return d.dropFulltextIndex(name, ifExists)
	}
	if vector {
		return d.dropVectorIndex(name, ifExists)
	}
	return d.dropIndex(name, ifExists)
}

func (d *DB) showIndexes() *cypher.Result {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	cols := []string{"id", "name", "state", "populationPercent", "type", "entityType", "labelsOrTypes", "properties", "indexProvider", "owningConstraint", "options", "failureMessage"}
	res := &cypher.Result{Columns: cols}
	for i, idx := range d.indexes {
		entityType := idx.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		labelsOrTypes := []any{idx.Label}
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = []any{idx.RelationshipType}
		}
		indexType := idx.Type
		if indexType == "" {
			indexType = "RANGE"
		}
		provider := "range-1.0"
		if indexType == "TEXT" {
			provider = "text-2.0"
		}
		row := []any{int64(i), idx.Name, "ONLINE", float64(100), indexType, entityType, labelsOrTypes, []any{idx.Property}, provider, nil, map[string]any{}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	for i, idx := range d.fulltext {
		config := map[string]any{}
		if idx.Analyzer != "" {
			config["fulltext.analyzer"] = idx.Analyzer
		}
		config["fulltext.eventually_consistent"] = idx.EventuallyConsistent
		entityType := idx.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		labelsOrTypes := append([]string(nil), idx.Labels...)
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = append([]string(nil), idx.RelationshipTypes...)
		}
		row := []any{int64(len(d.indexes) + i), idx.Name, "ONLINE", float64(100), "FULLTEXT", entityType, labelsOrTypes, append([]string(nil), idx.Properties...), "fulltext-1.0", nil, map[string]any{"indexConfig": config}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	for i, idx := range d.vector {
		config := map[string]any{}
		if idx.Dimensions > 0 {
			config["vector.dimensions"] = int64(idx.Dimensions)
		}
		if idx.Similarity != "" && idx.Similarity != "cosine" {
			config["vector.similarity_function"] = idx.Similarity
		}
		if idx.QuantizationEnabled != nil {
			config["vector.quantization.enabled"] = *idx.QuantizationEnabled
		}
		if idx.QuantizationType != "" {
			config["vector.quantization.type"] = strings.ToUpper(idx.QuantizationType)
		}
		if idx.HNSWM > 0 {
			config["vector.hnsw.m"] = int64(idx.HNSWM)
		}
		if idx.HNSWEFConstruction > 0 {
			config["vector.hnsw.ef_construction"] = int64(idx.HNSWEFConstruction)
		}
		entityType := idx.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		labelsOrTypes := []string{idx.Label}
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = append([]string(nil), idx.RelationshipTypes...)
		}
		row := []any{int64(len(d.indexes) + len(d.fulltext) + i), idx.Name, "ONLINE", float64(100), "VECTOR", entityType, labelsOrTypes, []string{idx.Property}, "vector-1.0", nil, map[string]any{"indexConfig": config}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	// Neo4j maintains token lookup indexes for every database. Their names and
	// IDs are generated by Neo4j, so gql exposes deterministic names while
	// preserving the stable administrative shape and provider metadata.
	for i, entityType := range []string{"NODE", "RELATIONSHIP"} {
		row := []any{int64(len(d.indexes) + len(d.fulltext) + len(d.vector) + i),
			"gql_lookup_" + strings.ToLower(entityType), "ONLINE", float64(100),
			"LOOKUP", entityType, nil, nil, "token-lookup-1.0", nil, map[string]any{}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	// Neo4j exposes the range indexes owned by uniqueness and node-key
	// constraints in SHOW INDEXES as well. Keep these catalog rows derived from
	// the persisted constraint catalog; they are not independently droppable.
	for i, constraint := range d.constraints {
		if constraint.Kind != "PROPERTY_UNIQUENESS" && constraint.Kind != "NODE_UNIQUENESS" && constraint.Kind != "RELATIONSHIP_UNIQUENESS" && constraint.Kind != "NODE_KEY" {
			continue
		}
		entityType := constraint.EntityType
		if entityType == "" {
			entityType = "NODE"
		}
		properties := constraint.Properties
		if len(properties) == 0 {
			properties = []string{constraint.Property}
		}
		labelsOrTypes := []any{constraint.Label}
		if entityType == "RELATIONSHIP" {
			labelsOrTypes = []any{constraint.Label}
		}
		propertyValues := make([]any, len(properties))
		for j, property := range properties {
			propertyValues[j] = property
		}
		row := []any{int64(len(d.indexes) + len(d.fulltext) + len(d.vector) + 2 + i), constraint.Name, "ONLINE", float64(100), "RANGE", entityType, labelsOrTypes, propertyValues, "range-1.0", constraint.Name, map[string]any{}, nil}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func (d *DB) showIndexesByType(indexType string) *cypher.Result {
	all := d.showIndexes()
	filtered := &cypher.Result{Columns: append([]string(nil), all.Columns...)}
	for i, row := range all.Rows {
		if len(row) > 4 && row[4] == indexType {
			filtered.Rows = append(filtered.Rows, row)
			if i < len(all.RawRows) {
				filtered.RawRows = append(filtered.RawRows, all.RawRows[i])
			}
		}
	}
	return filtered
}

func (d *DB) showDatabases() *cypher.Result {
	return &cypher.Result{
		Columns: []string{"name", "type", "aliases", "access", "address", "role", "writer", "requestedStatus", "currentStatus", "statusMessage", "default"},
		Rows:    [][]any{{"gql", "standard", []any{}, "read-write", nil, "primary", true, "online", "online", "", true}},
		RawRows: [][]any{{"gql", "standard", []any{}, "read-write", nil, "primary", true, "online", "online", "", true}},
	}
}

func (d *DB) showTransactions(params cypher.Params) *cypher.Result {
	columns := []string{"database", "transactionId", "currentQueryId", "connectionId", "clientAddress", "username", "currentQuery", "startTime", "status", "elapsedTime"}
	result := &cypher.Result{Columns: columns}
	connections, _ := params["__gql.connections"].([]map[string]any)
	if len(connections) == 0 {
		if connection, ok := params["__gql.connection"].(map[string]any); ok {
			connections = []map[string]any{connection}
		}
	}
	filter, _ := params["__gql.transactionIDs"].([]string)
	allowed := func(id string) bool {
		if len(filter) == 0 {
			return true
		}
		for _, wanted := range filter {
			if wanted == id {
				return true
			}
		}
		return false
	}
	if len(connections) == 0 {
		return result
	}
	for _, connection := range connections {
		database, _ := connection["database"].(string)
		if database == "" {
			database = "gql"
		}
		connectionID, _ := connection["connectionId"].(string)
		username, _ := connection["username"].(string)
		clientAddress, _ := connection["clientAddress"].(string)
		currentQuery, _ := connection["currentQuery"].(string)
		elapsed := time.Duration(0)
		if started, ok := connection["queryStarted"].(time.Time); ok && !started.IsZero() {
			elapsed = time.Since(started)
			if elapsed < 0 {
				elapsed = 0
			}
		}
		elapsedDuration := cypher.NewDurationValue(0, 0, int64(elapsed/time.Second), int64(elapsed%time.Second))
		row := []any{
			database,
			database + "-transaction-" + connectionID,
			database + "-query-" + connectionID,
			connectionID,
			clientAddress,
			username,
			currentQuery,
			connection["connectTime"],
			"Running",
			elapsedDuration,
		}
		if !allowed(row[1].(string)) {
			continue
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

var showTransactionsByIDRE = regexp.MustCompile(`(?is)^\s*SHOW\s+TRANSACTIONS?\s+((?:['"][^'"]+['"]\s*,?\s*)+);?\s*$`)

func parseTransactionIDs(spec string) ([]string, error) {
	parts := strings.Split(strings.TrimSpace(spec), ",")
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if len(part) < 2 || (part[0] != '\'' && part[0] != '"') || part[len(part)-1] != part[0] {
			return nil, fmt.Errorf("transaction IDs must be quoted strings")
		}
		id := part[1 : len(part)-1]
		if id == "" {
			return nil, fmt.Errorf("transaction ID cannot be empty")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (d *DB) showProcedures() *cypher.Result {
	// Keep the first four columns compatible with the original adapter while
	// exposing the administrative metadata returned by Neo4j SHOW PROCEDURES.
	cols := []string{"name", "signature", "description", "mode", "worksOnSystem", "worksOnSystemDatabase", "admin", "option"}
	res := &cypher.Result{Columns: cols}
	for _, name := range cypher.RegisteredProcedureNames() {
		mode := "READ"
		if cypher.HasWriteProcedure(name) {
			mode = "WRITE"
		}
		if displayMode, ok := cypher.ProcedureDisplayMode(name); ok && displayMode != "" {
			mode = displayMode
		}
		description, worksOnSystem, worksOnSystemDatabase, admin := cypher.ProcedureMetadata(name)
		options, _ := cypher.ProcedureOptions(name)
		signature, _ := cypher.ProcedureSignature(name)
		row := []any{name, signature, description, mode, worksOnSystem, worksOnSystemDatabase, admin, options}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func (d *DB) createFulltextIndex(idx graph.FulltextIndex) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	if !cypher.IsKnownFulltextAnalyzer(idx.Analyzer) {
		return fmt.Errorf("unsupported full-text analyzer %q", idx.Analyzer)
	}
	for _, existing := range d.fulltext {
		if existing.Name == idx.Name {
			if reflect.DeepEqual(existing.Labels, idx.Labels) && reflect.DeepEqual(existing.RelationshipTypes, idx.RelationshipTypes) && reflect.DeepEqual(existing.Properties, idx.Properties) && existing.EntityType == idx.EntityType && existing.Analyzer == idx.Analyzer && existing.EventuallyConsistent == idx.EventuallyConsistent && idx.IfNotExists {
				return nil
			}
			return fmt.Errorf("full-text index `%s` already exists", idx.Name)
		}
	}
	next := append(append([]graph.FulltextIndex(nil), d.fulltext...), idx)
	if err := persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err != nil {
		return err
	}
	d.fulltext = next
	d.catalog.PutFulltext(idx)
	return nil
}

func (d *DB) createVectorIndex(idx graph.VectorIndex) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	for _, existing := range d.vector {
		if existing.Name == idx.Name {
			existingSimilarity := existing.Similarity
			if existingSimilarity == "" {
				existingSimilarity = "cosine"
			}
			if reflect.DeepEqual(existing, idx) || (existing.Label == idx.Label && reflect.DeepEqual(existing.RelationshipTypes, idx.RelationshipTypes) && existing.EntityType == idx.EntityType && existing.Property == idx.Property && existing.Dimensions == idx.Dimensions && existingSimilarity == idx.Similarity && reflect.DeepEqual(existing.QuantizationEnabled, idx.QuantizationEnabled) && existing.QuantizationType == idx.QuantizationType && existing.HNSWM == idx.HNSWM && existing.HNSWEFConstruction == idx.HNSWEFConstruction && idx.IfNotExists) {
				return nil
			}
			return fmt.Errorf("vector index `%s` already exists", idx.Name)
		}
	}
	next := append(append([]graph.VectorIndex(nil), d.vector...), idx)
	if err := persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err != nil {
		return err
	}
	d.vector = next
	d.catalog.PutVector(idx)
	return nil
}

func (d *DB) dropFulltextIndex(name string, ifExists bool) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]graph.FulltextIndex, 0, len(d.fulltext))
	found := false
	for _, idx := range d.fulltext {
		if idx.Name == name {
			found = true
		} else {
			next = append(next, idx)
		}
	}
	if !found {
		if ifExists {
			return nil
		}
		return fmt.Errorf("full-text index `%s` does not exist", name)
	}
	if err := persistSchemaListTo(d.schemaStore, fulltextCatalogName, next); err != nil {
		return err
	}
	d.fulltext = next
	d.catalog.DeleteFulltext(name)
	return nil
}

func (d *DB) dropVectorIndex(name string, ifExists bool) error {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := make([]graph.VectorIndex, 0, len(d.vector))
	found := false
	for _, idx := range d.vector {
		if idx.Name == name {
			found = true
		} else {
			next = append(next, idx)
		}
	}
	if !found {
		if ifExists {
			return nil
		}
		return fmt.Errorf("vector index `%s` does not exist", name)
	}
	if err := persistSchemaListTo(d.schemaStore, vectorCatalogName, next); err != nil {
		return err
	}
	d.vector = next
	d.catalog.DeleteVector(name)
	return nil
}

// IsolationLevel selects how a read transaction observes committed data. Both levels are backed by MVCC
// snapshots of the durable store; they differ only in when each statement's snapshot is captured.
type IsolationLevel int

const (
	// ReadCommitted captures a fresh MVCC snapshot at the start of every statement, so later statements observe
	// commits that land between them — Cypher/Neo4j per-statement read semantics.
	ReadCommitted IsolationLevel = iota
	// SnapshotIsolation pins the MVCC version captured when the transaction opened and serves every statement from
	// that single immutable view: reads are internally consistent and phantom-free for the life of the txn.
	SnapshotIsolation
)

func (l IsolationLevel) String() string {
	switch l {
	case ReadCommitted:
		return "READ_COMMITTED"
	default:
		return "SNAPSHOT"
	}
}

// Txn is a read-only transaction honoring an isolation level over the MVCC store. It never mutates shared state,
// so it is safe for concurrent use; mutating statements are issued through DB.Query and commit optimistically.
type Txn struct {
	d     *DB
	level IsolationLevel
	pin   *Snapshot // pinned view, populated only under SnapshotIsolation
}

// OpenTxn starts a read transaction at the given isolation level. Under SnapshotIsolation it captures the current
// committed version immediately; under ReadCommitted each statement captures its own fresh snapshot on execution.
func (d *DB) OpenTxn(level IsolationLevel) *Txn {
	t := &Txn{d: d, level: level}
	if level == SnapshotIsolation {
		t.pin = d.Begin() // pin the version now; all statements read from it
	}
	return t
}

// Query executes a read statement within the transaction under its isolation level and returns the result.
func (t *Txn) Query(src string, p cypher.Params) (*cypher.Result, error) {
	q, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	snap := t.pin    // SnapshotIsolation: reuse the pinned view...
	if snap == nil { // ReadCommitted: capture a fresh snapshot for this statement
		snap = t.d.Begin()
	}
	return cypher.ExecParams(snap.g, q, p)
}

// CommitID reports the MVCC version this transaction reads from — the pinned version under SnapshotIsolation, or
// 0 under ReadCommitted (which has no single fixed version). Useful for asserting isolation behavior.
func (t *Txn) CommitID() uint64 {
	if t.pin != nil {
		return t.pin.CommitID()
	}
	return 0
}

// Close ends the transaction. Snapshots are immutable and need no cleanup; this mirrors a typical transaction
// lifecycle so callers can signal intent. It always succeeds.
func (t *Txn) Close() error { return nil }
