// scalar_bolt_parity compares typed scalar and nested Bolt values against
// Neo4j while GrafQLite is backed by one temporary standalone .gqlite file.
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

type queryCase struct {
	name   string
	query  string
	params map[string]any
}

type queryResult struct {
	values  [][]any
	code    string
	message string
}

func main() {
	neoURI := envOr("NEO4J_URI", "bolt://127.0.0.1:17688")
	user := envOr("NEO4J_USER", "neo4j")
	password := envOr("NEO4J_PASSWORD", "password")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	tempDir, err := os.MkdirTemp("", "gqlite-scalar-bolt-")
	check("create temporary directory: %v", err)
	defer os.RemoveAll(tempDir)
	database, err := db.OpenSingleFile(filepath.Join(tempDir, "values.gqlite"))
	check("open standalone GrafQLite file: %v", err)
	defer database.Close()

	server := boltserver.NewServerWithAuth(database, "GrafQLite 1.0", "neo4j", password)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	check("listen for GrafQLite Bolt: %v", err)
	defer listener.Close()
	go func() { _ = server.Serve(listener) }()

	neoDriver, err := neo4j.NewDriverWithContext(neoURI, neo4j.BasicAuth(user, password, ""))
	check("connect to Neo4j: %v", err)
	defer neoDriver.Close(ctx)
	gqlDriver, err := neo4j.NewDriverWithContext("bolt://"+listener.Addr().String(), neo4j.BasicAuth("neo4j", password, ""))
	check("connect to single-file GrafQLite: %v", err)
	defer gqlDriver.Close(ctx)

	cases := []queryCase{
		{name: "duration sum and average", query: "UNWIND [duration('P2DT3H'), duration('PT1H45S')] AS d RETURN sum(d) AS total, avg(d) AS mean"},
		{name: "duration quarters map field", query: "RETURN duration({quarters: 2}) AS quarterDuration, duration({years: 1, quarters: 2, months: 1}) AS combinedDuration"},
		{name: "integer limits and float", query: "RETURN $max AS max, $min AS min, $large AS large", params: map[string]any{"max": int64(1<<63 - 1), "min": int64(-1 << 63), "large": 1e308}},
		{name: "positive integer overflow", query: "UNWIND [9223372036854775807, 1] AS x RETURN sum(x) AS total"},
		{name: "negative integer overflow", query: "UNWIND [-9223372036854775808, -1] AS x RETURN sum(x) AS total"},
		{name: "nested map and list parameter", query: "RETURN {a: [1, null, {b: true}], c: $value} AS value", params: map[string]any{"value": map[string]any{"x": []any{int64(1), int64(2)}}}},
		{name: "deep nested parameter access", query: "RETURN $value.outer.inner[1].name AS nested, $value.rows[1][0] AS cell", params: map[string]any{"value": map[string]any{"outer": map[string]any{"inner": []any{map[string]any{"name": "first"}, map[string]any{"name": "second"}}}, "rows": []any{[]any{int64(1)}, []any{int64(2), int64(3)}}}}},
		{name: "nested list and map comprehension", query: "RETURN [row IN $rows | row{.id, values: [value IN row.values WHERE value IS NOT NULL | {value: value, doubled: value * 2}]}] AS result", params: map[string]any{"rows": []any{map[string]any{"id": "a", "values": []any{int64(1), nil, int64(3)}}, map[string]any{"id": "b", "values": []any{int64(2)}}}}},
		{name: "integer and string addition", query: `RETURN 1 + "text"`},
		{name: "string and integer addition", query: `RETURN "text" + 1`},
		{name: "boolean and string addition", query: `RETURN true + "!"`},
		{name: "string and boolean addition", query: `RETURN "value=" + false`},
		{name: "string plus list remains a list", query: `RETURN "prefix" + [1, 2]`},
		{name: "list plus string remains a list", query: `RETURN [1, 2] + "suffix"`},
		{name: "string and map addition", query: `RETURN "value=" + {a: 1}`},
		{name: "string and map parameter addition", query: `RETURN $prefix + $value`, params: map[string]any{"prefix": "value=", "value": map[string]any{"a": int64(1)}}},
		{name: "boolean arithmetic is a type error", query: "RETURN true + 1"},
		{name: "map is not an arithmetic scalar", query: "RETURN {a: 1} + 1"},
		{name: "list may contain a map value", query: "RETURN [1] + {a: 2}"},
		{name: "map addition is rejected during semantic analysis", query: "WITH {outer: {left: 1}, keep: [1, 2]} AS original RETURN original + {outer: {right: 2}} AS merged"},
		{name: "map parameter addition type error", query: "RETURN $left + $right", params: map[string]any{"left": map[string]any{"a": int64(1)}, "right": map[string]any{"b": int64(2)}}},
		{name: "scalar string conversions", query: "RETURN toBoolean('true') AS bool, toBoolean('yes') AS invalidBool, toInteger('42') AS integer, toInteger('42.5') AS invalidInteger, toFloat('1.25e2') AS float"},
		{name: "scalar conversion boundaries", query: "UNWIND ['42', '42.5', '1e3', 'TRUE', 'yes', ''] AS input RETURN input, toBoolean(input) AS boolean, toInteger(input) AS integer, toFloat(input) AS float ORDER BY input"},
		{name: "toFloat overflow and underflow", query: "RETURN toFloat('1e309') AS positiveInfinity, toFloat('-1e309') AS negativeInfinity, toFloat('1e-9999') AS positiveZero, toFloat('-1e-9999') AS negativeZero, toFloatOrNull('1e309') AS nullSafeInfinity"},
		{name: "null-safe conversion behavior", query: "RETURN toFloatOrNull([1]) AS invalidFloat, toBooleanOrNull(1.5) AS invalidBoolean, toBooleanOrNull(true) AS validBoolean, toBooleanOrNull('false') AS booleanString"},
		{name: "oversized integer string conversion error", query: "RETURN toInteger('9223372036854775808') AS value"},
		{name: "undersized integer string conversion error", query: "RETURN toInteger('-9223372036854775809') AS value"},
		{name: "oversized decimal integer conversion error", query: "RETURN toInteger('9223372036854775807.9') AS value"},
		{name: "undersized decimal integer conversion error", query: "RETURN toInteger('-9223372036854775808.9') AS value"},
		{name: "decimal integer endpoints", query: "RETURN toInteger('9223372036854775807.0') AS max, toInteger('-9223372036854775808.0') AS min"},
		{name: "non-finite and non-decimal integer strings", query: "RETURN toInteger('Infinity') AS positive, toInteger('-Infinity') AS negative, toInteger('NaN') AS nan, toInteger('0x1p2') AS hex"},
		{name: "decimal exponent integer overflow", query: "RETURN toInteger('1e9999') AS value"},
		{name: "oversized integer string or-null conversion", query: "RETURN toIntegerOrNull('9223372036854775808') AS value"},
		{name: "float-to-integer saturation", query: "RETURN toInteger(1e100) AS positive, toInteger(-1e100) AS negative"},
		{name: "nested map and list rewrite", query: "WITH {a: [1, null, {b: true}], c: {x: [1, 2]}} AS value RETURN {a: value.a, c: {x: value.c.x + [3]}} AS value"},
		{name: "nested map list comprehension", query: "WITH {outer: {inner: {items: [1, 2]}}} AS value RETURN [x IN value.outer.inner.items | {ordinal: x, doubled: x * 2}] AS value"},
	}
	var mismatches []string
	for _, test := range cases {
		neoResult := run(ctx, neoDriver, "neo4j", test.query, test.params)
		gqlResult := run(ctx, gqlDriver, "gql", test.query, test.params)
		if !reflect.DeepEqual(neoResult.values, gqlResult.values) || neoResult.code != gqlResult.code {
			mismatches = append(mismatches, fmt.Sprintf("%s differs over Bolt\n  Neo4j:    %#v (%s)\n  GrafQLite: %#v (%s)", test.name, neoResult, neoResult.message, gqlResult, gqlResult.message))
			continue
		}
		fmt.Printf("PASS %s: %#v\n", test.name, gqlResult.values)
	}
	if len(mismatches) > 0 {
		panic(strings.Join(mismatches, "\n"))
	}
	fmt.Println("SCALAR/NESTED BOLT VALUE DIFFERENTIAL: PASS (GrafQLite OpenSingleFile)")
}

func run(ctx context.Context, driver neo4j.DriverWithContext, database, query string, params map[string]any) queryResult {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database, AccessMode: neo4j.AccessModeRead})
	defer session.Close(ctx)
	result, err := session.Run(ctx, query, params)
	if err != nil {
		return queryResult{code: neo4jErrorCode(err), message: strings.TrimSpace(err.Error())}
	}
	var values [][]any
	for result.Next(ctx) {
		values = append(values, append([]any(nil), result.Record().Values...))
	}
	if err := result.Err(); err != nil {
		return queryResult{code: neo4jErrorCode(err), message: strings.TrimSpace(err.Error())}
	}
	if _, err := result.Consume(ctx); err != nil {
		return queryResult{code: neo4jErrorCode(err), message: strings.TrimSpace(err.Error())}
	}
	return queryResult{values: values}
}

func neo4jErrorCode(err error) string {
	if neoErr, ok := err.(*neo4j.Neo4jError); ok {
		return neoErr.Code
	}
	return fmt.Sprintf("%T: %s", err, strings.TrimSpace(err.Error()))
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func check(format string, err error) {
	if err != nil {
		panic(fmt.Sprintf(format, err))
	}
}
