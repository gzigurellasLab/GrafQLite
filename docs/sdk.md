# Go SDK

Go applications should use the public `pkg/grafqlite` package instead of
importing `internal/` packages. The SDK opens the same native `.gqlite` and
directory-backed database paths used by the CLI.

```go
package main

import "github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"

func main() {
	database, err := grafqlite.Open("./people.gqlite")
	if err != nil {
		panic(err)
	}
	defer database.Close()

	result, err := database.Query(`MATCH (p:Person) RETURN p.name`)
	if err != nil {
		panic(err)
	}
	_ = result
}
```

The package deliberately exposes a small compatibility-oriented surface. Keep
advanced engine and storage access behind the public API boundary unless the
repository documents a stable contract.

## Values

The rows of a result and the arguments of user-defined functions have these
types:

| Cypher | Go |
| --- | --- |
| `null`, `BOOLEAN`, `INTEGER`, `FLOAT`, `STRING` | `nil`, `bool`, `int64`, `float64`, `string` |
| `LIST`, `MAP` | `[]any`, `map[string]any` |
| `LIST` of bytes that came from a `[]byte` parameter | `[]byte` |
| `NODE`, `RELATIONSHIP`, `PATH` | `Node`, `Relationship`, `Path` |
| `ZONED DATETIME` | `time.Time` |
| `DATE`, `ZONED TIME`, `LOCAL TIME`, `LOCAL DATETIME` | `Date`, `Time`, `LocalTime`, `LocalDateTime` |
| `DURATION`, `POINT`, `VECTOR` | `Duration`, `Point`, `Vector` |

Parameters take the same types, except nodes, relationships and paths. They
also take the other number types of Go, `time.Duration`, and pointers, lists
and maps of any of these types:

```go
result, err := database.QueryParams(
	"MATCH (p:Person) WHERE p.born < $day AND p.city IN $cities RETURN p",
	grafqlite.Params{"day": grafqlite.DateOf(1990, 1, 1), "cities": []string{"Rome", "Milan"}},
)
for _, row := range result.Rows {
	person := row[0].(grafqlite.Node)
	fmt.Println(person.Labels, person.Properties["name"])
}
```

`encoding/json` writes temporal values and points as Cypher shows them.

`Changes` counts what the query has changed, like the counters of a Neo4j
driver:

```go
result, err := database.Query("CREATE (:Person {name: 'Ada'})")
fmt.Println(result.Changes.NodesCreated) // 1
```

`Notifications()` returns the hints that Neo4j sends with a result, such as a
deprecated function, a label that the database does not have, or two patterns
without a connection:

```go
for _, hint := range result.Notifications() {
	fmt.Println(hint.Severity, hint.Title, hint.Line, hint.Column)
}
```

A query that begins with `EXPLAIN` or `PROFILE` has a `Plan`: a tree of
operators with their details, estimates and, for `PROFILE`, measurements.

## Errors

A query that fails returns an error of the type `*grafqlite.Error`. It has the
code, the GQL status and the text that the Bolt server and Neo4j send:

```go
_, err := database.Query("RETURN 1,\n  n")

var failure *grafqlite.Error
if errors.As(err, &failure) {
	fmt.Println(failure.Code)                 // Neo.ClientError.Statement.SyntaxError
	fmt.Println(failure.GQLStatus)            // 42001
	fmt.Println(failure.Message)              // Variable `n` not defined
	fmt.Println(failure.Line, failure.Column) // 2 3
}
```

`Causes` has the more specific GQL statuses. `Retryable()` tells whether the
same work can succeed if it runs again, as after a conflict with another write.

## Transactions

`Transaction` runs a function in a transaction and commits it. An error or a
panic rolls the transaction back.

```go
err := database.Transaction(ctx, func(tx *grafqlite.Tx) error {
	result, err := tx.QueryParams(`MATCH (a:Account {id: $id}) SET a.locked = true RETURN a.balance`, params)
	if err != nil {
		return err
	}
	if len(result.Rows) == 0 || result.Rows[0][0].(int64) < amount {
		return errNotEnough
	}
	_, err = tx.QueryParams(`MATCH (a:Account {id: $id}) SET a.balance = a.balance - $amount`, params)
	return err
})
```

- After a deadlock with another transaction, `Transaction` runs the function
  again. The function must therefore have no other effects.
- `Begin`, `Commit` and `Rollback` give the same control without a function.
  Call `defer tx.Rollback()` after `Begin`; it does nothing after a commit.
- An error of a query ends the transaction, as in Neo4j.
- Only the transaction sees its changes until the commit. Each of its queries
  sees what others have committed until then.
- A query that writes to a node or relationship locks it until the end of the
  transaction. Queries of others that write to it wait. A query that only reads
  locks nothing: before you compute a new value from one that you have read,
  write to the node, as `SET a.locked = true` does above.
- Do not call `database.Query` for the same data while a transaction is open in
  the same goroutine: it would wait for itself.

## Time limits

`QueryContext` and `Begin` take a context. Its end stops a running query, also
one that waits for a lock. The error has a code of Neo4j and wraps
`context.DeadlineExceeded` or `context.Canceled`.

```go
ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
defer cancel()
result, err := database.QueryContext(ctx, `MATCH (n) RETURN count(n)`, nil)
```

## Schema migrations

`MigrateSchema` brings the indexes and constraints of a database to the version
that the application needs. Give it all migrations at each start; it applies
those that the database does not have yet.

```go
err := database.MigrateSchema([]grafqlite.SchemaMigration{
	{Version: 1, Name: "people", Statements: []string{
		"CREATE CONSTRAINT person FOR (p:Person) REQUIRE p.id IS UNIQUE",
	}},
	{Version: 2, Name: "names", Statements: []string{
		"CREATE INDEX person_name FOR (p:Person) ON (p.name)",
	}},
})
```

- The migrations of one call are applied in one transaction: after an error or
  a crash, the database has the schema from before.
- The versions count from 1. A migration that was applied keeps its name; add a
  new one instead of changing it.
- The statements are schema commands. To change data, use a transaction.
- `SchemaVersion` returns the version of the database.
- There is no way back to an older version. Make a copy with `Backup` before.

## User-defined functions

Applications can register process-local scalar and aggregating Cypher functions
for queries executed by any GrafQLite database handle in the same process.
Registrations are not persisted with the database and must be installed during
application startup:

```go
import "strings"

err := grafqlite.RegisterUserFunction(grafqlite.UserFunction{
	Name: "app.normalizeName", Description: "Normalizes a display name.",
	Signature: "app.normalizeName(value :: STRING) :: STRING",
	ReturnDescription: "STRING", MinArgs: 1, MaxArgs: 1,
}, func(args []any) (any, error) {
	return strings.TrimSpace(strings.ToLower(args[0].(string))), nil
})
```

An aggregate callback maintains a fresh state per group. `Step` receives the
current state and the evaluated arguments for each row; `Result` produces the
value for the group:

```go
import "strings"

err := grafqlite.RegisterUserAggregateFunction(grafqlite.UserAggregateFunction{
	Name: "app.concatValues", Description: "Concatenates non-null values.",
	Signature: "app.concatValues(value :: STRING) :: STRING",
	ReturnDescription: "STRING", MinArgs: 1, MaxArgs: 1,
	Initialize: func() any { return []string{} },
	Step: func(state any, args []any) (any, error) {
		values := state.([]string)
		if args[0] != nil {
			values = append(values, args[0].(string))
		}
		return values, nil
	},
	Result: func(state any) (any, error) {
		return strings.Join(state.([]string), ","), nil
	},
})
```

Function definitions appear in `SHOW FUNCTIONS` and `SHOW USER DEFINED
FUNCTIONS`. Authenticated Bolt calls require a matching DBMS
`EXECUTE USER DEFINED FUNCTION` grant; `RolesExecution` restrictions and
`DENY` overrides are enforced, and executable-function listings honor those
grants for scalar and aggregate functions. Registration is process-global,
case-insensitive by name, and cannot
replace built-ins. `RolesBoostedExecution` is shown as function metadata, but
the callback APIs have no graph transaction to elevate; Neo4j-style boosted
UDF execution is therefore not implemented by this API.

For the full product and persistence contracts, see the
[developer guide](README.md) and the [compatibility gap
matrix](compatibility/gap-matrix.md).

## User-defined procedures

A procedure returns rows and can run queries in the transaction of the query
that calls it:

```go
err := grafqlite.RegisterProcedure(grafqlite.Procedure{
	Name: "app.friendsOf", Description: "Finds the friends of a person.",
	Arguments: []grafqlite.ProcedureArgument{{Name: "name", Type: "STRING"}},
	Results:   []grafqlite.ProcedureResult{{Name: "friend", Type: "NODE"}},
}, func(call *grafqlite.ProcedureCall, args []any) ([][]any, error) {
	result, err := call.Query("MATCH (:Person {name: $name})-[:KNOWS]-(f) RETURN DISTINCT f",
		grafqlite.Params{"name": args[0]})
	return result.Rows, err
})

result, err := database.Query("CALL app.friendsOf('Ada') YIELD friend RETURN friend.name")
```

- The types are those of `IS ::` in Cypher. The arguments and the rows are
  checked against them. A `FLOAT` argument also takes an integer.
- A procedure that changes the graph needs `Writes: true`. Its changes are
  stored or dropped together with those of the calling query.
- An error of the procedure, or of a query that it runs, fails the calling query.
  The error wraps yours, so `errors.Is` finds it.
- A query that conflicts with another transaction runs again, and so do its
  procedures: they must have no effects outside the database.
- `call.Context()` ends when the calling query has to stop.
- Schema commands and `CALL { } IN TRANSACTIONS` are not possible in a procedure.
