# Go SDK

Go applications should use the public `pkg/grafqlite` package instead of
importing `internal/` packages. The SDK opens the same native `.gqlite` and
directory-backed database paths used by the CLI.

```go
package main

import "github.com/gzigurella/GrafQLite/pkg/grafqlite"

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

For the full product and persistence contracts, see the
[developer guide](README.md) and the [compatibility gap
matrix](compatibility/gap-matrix.md).
