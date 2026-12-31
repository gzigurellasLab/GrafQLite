package cypher

import "strings"

// DefaultDatabaseName is the name of the database of a single file, and of the
// first database of a server with several. It is the default name of Neo4j, so
// a client that names the database works without a change.
const DefaultDatabaseName = "neo4j"

// formerDatabaseName is the default name of version 0.1.
const formerDatabaseName = "gql"

// IsDefaultDatabaseName reports whether the name selects the database of a
// single file: its name, or the one that it had in version 0.1.
func IsDefaultDatabaseName(name string) bool {
	name = strings.TrimSpace(name)
	return strings.EqualFold(name, DefaultDatabaseName) || strings.EqualFold(name, formerDatabaseName)
}
