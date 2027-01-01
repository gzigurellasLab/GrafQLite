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
