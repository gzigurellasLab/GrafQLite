// Package grafqlite provides the supported public Go API for GrafQLite.
//
// The package intentionally exposes the database facade rather than the
// internal graph, parser, and storage implementation packages. Applications
// can use the same query and persistence behavior as the gql CLI without
// depending on internal types.
package grafqlite

import (
	"context"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Params contains named values referenced by $parameters in a query. A value can
// be nil, a boolean, a number, a string, a []byte, a time.Time, a time.Duration, one of
// the types of this package except Node, Relationship and Path, or a list, a
// map with strings as keys, or a pointer of them.
type Params map[string]any

// Result is the result of a query. The values in its rows are nil, bool, int64,
// float64, string, []byte, []any, map[string]any, time.Time, or a type of this package:
// Node, Relationship, Path, Date, Time, LocalTime, LocalDateTime, Duration,
// Point or Vector.
type Result struct {
	Columns []string
	Rows    [][]any
	Changes Changes
	Plan    *Plan // only for EXPLAIN and PROFILE

	source *source // nil if there was no query
}

// Stats is a point-in-time summary of database contents.
type Stats struct {
	Nodes         int
	Relationships int
	Labels        []string
	Types         []string
}

// UserFunction describes a process-local scalar Cypher function. Names are
// case-insensitive; a negative MaxArgs allows any arity at or above MinArgs.
// RolesExecution and RolesBoostedExecution are exposed by SHOW FUNCTIONS for
// authenticated inspection. Use RegisterContextualUserFunction when a
// function needs security-aware reads from graph entities passed as arguments.
type UserFunction struct {
	Name                  string
	Description           string
	Signature             string
	ReturnDescription     string
	MinArgs               int
	MaxArgs               int
	RolesExecution        []string
	RolesBoostedExecution []string
}

// RegisterUserFunction registers a scalar function for all GrafQLite queries
// in the current process. The implementation receives evaluated arguments, with
// the types that Result has, and returns a value that Params can have.
func RegisterUserFunction(function UserFunction, implementation func([]any) (any, error)) error {
	return cypher.RegisterUserFunctionWithRoles(function.Name, function.Description, function.Signature,
		function.ReturnDescription, function.MinArgs, function.MaxArgs,
		function.RolesExecution, function.RolesBoostedExecution, func(args []any) (any, error) {
			value, err := implementation(listOf(args))
			if err != nil {
				return nil, err
			}
			return toEngine(value)
		})
}

// UserFunctionContext is the restricted execution context provided to a
// contextual scalar UDF. Graph entities are opaque; read their properties only
// through Property or Properties so Bolt authorization filters are respected.
type UserFunctionContext struct{ inner cypher.UserFunctionContext }

// IsBoosted reports whether the caller has both EXECUTE and EXECUTE BOOSTED
// privileges for this function. Embedded callers always receive false.
func (c UserFunctionContext) IsBoosted() bool { return c.inner.IsBoosted() }

// Property reads a property from a node or relationship passed as an argument.
// Missing entities and properties return (nil, false, nil).
func (c UserFunctionContext) Property(entity any, property string) (any, bool, error) {
	value, found, err := c.inner.Property(entity, property)
	return fromEngine(value), found, err
}

// Properties returns a copy of the visible properties of an entity.
func (c UserFunctionContext) Properties(entity any) (map[string]any, error) {
	properties, err := c.inner.Properties(entity)
	if properties == nil || err != nil {
		return nil, err
	}
	return propertiesOf(properties), nil
}

// UserFunctionEntity is an opaque node or relationship argument to a
// contextual scalar UDF.
type UserFunctionEntity = cypher.UserFunctionEntity

// RegisterContextualUserFunction registers a scalar function that may inspect
// properties on entity arguments through UserFunctionContext. It has no
// graph-wide access or mutation API. In authenticated Bolt queries, property
// visibility is elevated only when the user has both execute privileges.
func RegisterContextualUserFunction(function UserFunction, implementation func(UserFunctionContext, []any) (any, error)) error {
	return cypher.RegisterContextualUserFunction(function.Name, function.Description, function.Signature,
		function.ReturnDescription, function.MinArgs, function.MaxArgs,
		function.RolesExecution, function.RolesBoostedExecution, func(ctx cypher.UserFunctionContext, args []any) (any, error) {
			value, err := implementation(UserFunctionContext{ctx}, listOf(args))
			if err != nil {
				return nil, err
			}
			return toEngine(value)
		})
}

// UnregisterUserFunction removes a process-local user-defined function.
func UnregisterUserFunction(name string) bool {
	return cypher.UnregisterUserFunction(name)
}

// UserAggregateFunction describes a process-local aggregating Cypher function.
// Initialize creates a new state for each group, Step consumes the evaluated
// arguments of one row, and Result returns the final group value.
type UserAggregateFunction struct {
	Name                  string
	Description           string
	Signature             string
	ReturnDescription     string
	MinArgs               int
	MaxArgs               int
	RolesExecution        []string
	RolesBoostedExecution []string
	Initialize            func() any
	Step                  func(state any, args []any) (any, error)
	Result                func(state any) (any, error)
}

// RegisterUserAggregateFunction registers a process-local aggregate for all
// GrafQLite queries in this process.
func RegisterUserAggregateFunction(function UserAggregateFunction) error {
	step, result := function.Step, function.Result
	if step != nil {
		step = func(state any, args []any) (any, error) { return function.Step(state, listOf(args)) }
	}
	if result != nil {
		result = func(state any) (any, error) {
			value, err := function.Result(state)
			if err != nil {
				return nil, err
			}
			return toEngine(value)
		}
	}
	return cypher.RegisterUserAggregateFunction(function.Name, function.Description, function.Signature,
		function.ReturnDescription, function.MinArgs, function.MaxArgs,
		function.RolesExecution, function.RolesBoostedExecution,
		function.Initialize, step, result)
}

// UnregisterUserAggregateFunction removes a process-local user aggregate.
func UnregisterUserAggregateFunction(name string) bool {
	return cypher.UnregisterUserAggregateFunction(name)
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

// ChangeCaptureMode reports the persisted CDC mode: OFF, FULL, or DIFF.
func (d *DB) ChangeCaptureMode() string { return d.inner.ChangeCaptureMode() }

// SetChangeCaptureMode enables or disables durable CDC for a native .gqlite
// file. Captured events are stored in the same file as graph commits.
func (d *DB) SetChangeCaptureMode(mode string) error {
	return d.inner.SetChangeCaptureMode(mode)
}

// Query parses and executes a Cypher statement. Read statements observe the
// committed graph; mutating statements are committed durably.
func (d *DB) Query(query string) (Result, error) {
	return d.QueryParams(query, nil)
}

// QueryParams executes a Cypher statement with named query parameters.
func (d *DB) QueryParams(query string, params Params) (Result, error) {
	return d.QueryContext(context.Background(), query, params)
}

// QueryContext is QueryParams for a query that stops when the context ends. It
// then returns an Error that wraps the error of the context.
func (d *DB) QueryContext(ctx context.Context, query string, params Params) (Result, error) {
	return runQuery(ctx, d.inner, query, params, func(params cypher.Params) (*cypher.Result, error) {
		return d.inner.QueryParams(query, params)
	})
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

func rowsOf(result *cypher.Result) [][]any {
	rows := result.RawRows
	if len(rows) == 0 {
		rows = result.Rows
	}
	if rows == nil {
		return nil
	}
	out := make([][]any, len(rows))
	for i, row := range rows {
		out[i] = listOf(row)
	}
	return out
}
