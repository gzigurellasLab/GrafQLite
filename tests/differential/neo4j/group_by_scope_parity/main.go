// group_by_scope_parity compares Cypher 25 grouped projection scope over Bolt.
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

type outcome struct {
	values [][]any
	code   string
	status string
	detail string
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tmp, err := os.MkdirTemp("", "gqlite-group-by-scope-")
	check(err)
	defer os.RemoveAll(tmp)
	database, err := db.OpenSingleFile(filepath.Join(tmp, "scope.gqlite"))
	check(err)
	defer database.Close()
	const password = "password"
	server := boltserver.NewServerWithAuth(database, "GrafQLite", "neo4j", password)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()

	neo, err := neo4j.NewDriverWithContext(env("NEO4J_URI", "bolt://127.0.0.1:17688"), neo4j.BasicAuth(env("NEO4J_USER", "neo4j"), env("NEO4J_PASSWORD", password), ""))
	check(err)
	defer neo.Close(ctx)
	gql, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check(err)
	defer gql.Close(ctx)

	cases := []struct {
		name, query string
	}{
		{"RETURN ORDER BY cannot reference pre-group variable", `CYPHER 25 WITH 1 AS prior RETURN 1 AS projected GROUP BY () ORDER BY prior`},
		{"WITH WHERE cannot reference pre-group variable", `CYPHER 25 UNWIND [1] AS prior WITH 1 AS projected GROUP BY () WHERE prior = 1 RETURN projected`},
		{"grouping alias is visible after grouping", `CYPHER 25 WITH 1 AS prior RETURN prior AS grouped, count(*) AS total GROUP BY grouped ORDER BY grouped`},
		{"non-grouped WITH preserves incoming scope", `CYPHER 25 UNWIND [1] AS prior WITH 1 AS projected WHERE prior = 1 RETURN projected`},
		{"GROUP BY alias shadows an incoming variable", `CYPHER 25 UNWIND [1, 1, 2] AS value RETURN value + 1 AS value, count(*) AS total GROUP BY value ORDER BY value`},
		{"grouped WITH WHERE sees projected aggregate and alias", `CYPHER 25 UNWIND [1, 1, 2] AS raw WITH raw + 1 AS bucket, count(*) AS total GROUP BY bucket WHERE bucket > 1 AND total > 1 RETURN bucket, total ORDER BY bucket`},
		{"GROUP BY ALL ORDER BY cannot reference hidden input", `CYPHER 25 UNWIND [1] AS prior RETURN prior + 1 AS projected, count(*) AS total GROUP BY ALL ORDER BY prior`},
	}
	for _, test := range cases {
		want := run(ctx, neo, "neo4j", test.query)
		got := run(ctx, gql, "", test.query)
		if want.code != got.code || want.status != got.status || !reflect.DeepEqual(want.values, got.values) {
			fmt.Printf("FAIL %s\n Neo4j:   %#v\n GrafQLite: %#v\n", test.name, want, got)
			os.Exit(1)
		}
		fmt.Printf("PASS %s: %#v\n", test.name, got)
	}
}

func run(ctx context.Context, driver neo4j.DriverWithContext, database, query string) outcome {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	rows, err := session.Run(ctx, query, nil)
	if err != nil {
		return failed(err)
	}
	var values [][]any
	for rows.Next(ctx) {
		values = append(values, append([]any(nil), rows.Record().Values...))
	}
	if err := rows.Err(); err != nil {
		return failed(err)
	}
	return outcome{values: values}
}

func failed(err error) outcome {
	result := outcome{code: strings.TrimSpace(err.Error()), detail: err.Error()}
	if neoErr, ok := err.(*neo4j.Neo4jError); ok {
		result.code = neoErr.Code
		result.status = neoErr.GqlStatus
	}
	return result
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}
