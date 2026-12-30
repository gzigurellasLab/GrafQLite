package boltserver

import (
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// Drivers and applications decide by the code. These codes come from Neo4j
// 5.26.
func TestCompileErrorCodesOverWire(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	const syntax = "Neo.ClientError.Statement.SyntaxError"
	for query, want := range map[string]string{
		"RETURN 1 AS a, 2 AS a":                         syntax,
		"RETURN 1 AS a UNION RETURN 2 AS b":             syntax,
		"RETURN *":                                      syntax,
		"WITH 1 RETURN 1":                               syntax,
		"MATCH (n) WHERE count(n) > 1 RETURN n":         syntax,
		"CREATE (a)-[r]->(b)":                           syntax,
		"CREATE (a)--(b)":                               syntax,
		"RETURN EXISTS { CREATE (n) }":                  syntax,
		"RETURN 'a":                                     syntax,
		"RETURN 0x":                                     syntax,
		"RETURN 9223372036854775808":                    syntax,
		"RETURN coalesce()":                             syntax,
		"MATCH (n) CALL (n) { RETURN 1 AS n } RETURN n": syntax,
		"MATCH (n:A) USING SCAN n:B RETURN n":           syntax,
		"EXPLAIN RETURN 1 AS a, 2 AS a":                 syntax,
		"CALL db.labels(1)":                             syntax,
		"RETURN 1 LIMIT -1":                             syntax,
		"RETURN 1 SKIP -1":                              syntax,
		"RETURN 1 LIMIT 'a'":                            syntax,
		"WITH 1 AS x LIMIT 1.5 RETURN x":                syntax,
		"RETURN 1 LIMIT $negative":                      "Neo.ClientError.Statement.ArgumentError",
		"RETURN 1 SKIP $negative":                       "Neo.ClientError.Statement.ArgumentError",
		"RETURN range(1, 2, 0)":                         "Neo.ClientError.Statement.ArgumentError",
		"CYPHER runtime=nope RETURN 1":                  "Neo.ClientError.Statement.ArgumentError",
		"RETURN $missing":                               "Neo.ClientError.Statement.ParameterMissing",
		"MERGE (a {k: $missing})":                       "Neo.ClientError.Statement.ParameterMissing",
		"CALL db.labels() YIELD * RETURN 1":             "Neo.ClientError.Statement.SyntaxError",
		"CALL nope()":                                   "Neo.ClientError.Procedure.ProcedureNotFound",
		"CREATE (n {k: [[1]]})":                         "Neo.ClientError.Statement.TypeError",
		"RETURN 1/0":                                    "Neo.ClientError.Statement.ArithmeticError",
	} {
		for _, explicit := range []bool{false, true} {
			session := drv.NewSession(neo4j.SessionConfig{})
			run := func() (neo4j.Result, error) { return session.Run(query, map[string]any{"negative": -1}) }
			if explicit {
				tx, err := session.BeginTransaction()
				if err != nil {
					t.Fatal(err)
				}
				run = func() (neo4j.Result, error) { return tx.Run(query, map[string]any{"negative": -1}) }
			}
			result, err := run()
			if err == nil {
				_, err = result.Consume()
			}
			if !hasNeo4jCode(err, want) {
				t.Errorf("%s (explicit = %v): %v, want %s", query, explicit, err, want)
			}
			session.Close()
		}
	}
}
