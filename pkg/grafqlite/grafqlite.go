// Package grafqlite provides the supported public Go API for GrafQLite.
//
// The package intentionally exposes the database facade rather than the
// internal graph, parser, and storage implementation packages. Applications
// can use the same query and persistence behavior as the gql CLI without
// depending on internal types.
package grafqlite

import (
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
)

// Params contains named values referenced by $parameters in a query.
type Params map[string]any

// Result is the stable public representation of a query result.
type Result struct {
	Columns []string
	Rows    [][]any
}

// Stats is a point-in-time summary of database contents.
type Stats struct {
	Nodes         int
	Relationships int
	Labels        []string
	Types         []string
}

// DB is a GrafQLite database handle. Close it when the application is done
// with the database; it releases the database lock and closes durable storage.
type DB struct {
	inner *db.DB
}

// Open opens or creates a GrafQLite database. Paths ending in .gqlite use the
// native single-file format; other paths use the directory-backed format.
func Open(path string) (*DB, error) {
	inner, err := db.Open(path)
	if err != nil {
		return nil, err
	}
	return &DB{inner: inner}, nil
}

// Close closes the database and releases its storage resources.
func (d *DB) Close() error { return d.inner.Close() }

// Query parses and executes a Cypher statement. Read statements observe the
// committed graph; mutating statements are committed durably.
func (d *DB) Query(query string) (Result, error) {
	return d.QueryParams(query, nil)
}

// QueryParams executes a Cypher statement with named query parameters.
func (d *DB) QueryParams(query string, params Params) (Result, error) {
	result, err := d.inner.QueryParams(query, cypher.Params(params))
	if err != nil {
		return Result{}, err
	}
	return Result{
		Columns: append([]string(nil), result.Columns...),
		Rows:    cloneRows(result.Rows),
	}, nil
}

// Stats returns a point-in-time summary of the graph.
func (d *DB) Stats() Stats {
	value := d.inner.Stats()
	return Stats{
		Nodes:         value.Nodes,
		Relationships: value.Relationships,
		Labels:        append([]string(nil), value.Labels...),
		Types:         append([]string(nil), value.Types...),
	}
}

// CheckIntegrity validates the database snapshot, WAL, and schema catalogs.
func (d *DB) CheckIntegrity() error { return d.inner.CheckIntegrity() }

// Backup creates a validated backup copy. For directory-backed databases use
// a directory destination; for native files use a .gqlite destination.
func (d *DB) Backup(destination string) error { return d.inner.Backup(destination) }

// BackupArchive creates a deterministic .gqlb archive backup.
func (d *DB) BackupArchive(destination string) error {
	return d.inner.BackupArchive(destination)
}

// RestoreArchive restores a .gqlb archive into a new destination.
func RestoreArchive(source, destination string) error {
	return db.RestoreArchive(source, destination)
}

// RestoreSingleFile restores a native .gqlite backup into a new destination.
func RestoreSingleFile(source, destination string) error {
	return db.RestoreSingleFile(source, destination)
}

// Convert copies a database into a new storage format selected by the
// destination suffix. A .gqlite destination is a native single file; any
// other destination is directory-backed. The destination must not exist.
func Convert(source, destination string) error {
	return db.Convert(source, destination)
}

func cloneRows(rows [][]any) [][]any {
	if rows == nil {
		return nil
	}
	out := make([][]any, len(rows))
	for i, row := range rows {
		out[i] = append([]any(nil), row...)
	}
	return out
}
