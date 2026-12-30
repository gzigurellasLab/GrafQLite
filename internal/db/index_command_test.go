package db

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestIndexOptionErrors(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	const (
		ranges   = "CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS "
		point    = "CREATE POINT INDEX i FOR (n:A) ON (n.a) OPTIONS {indexConfig: "
		fulltext = "CREATE FULLTEXT INDEX i FOR (n:A) ON EACH [n.a] OPTIONS {indexConfig: "
		vector   = "CREATE VECTOR INDEX i FOR (n:A) ON (n.a) OPTIONS {indexConfig: "
	)
	params := cypher.Params{
		"text": "x", "null": nil, "list": []any{int64(1)}, "unknown": map[string]any{"nope": 1}, "number": 3, "blank": " ",
	}
	for _, test := range []struct{ query, code, message string }{
		{ranges + "$text", invalidArguments, `Could not create range node property index with options 'String("x")'. Expected a map value.`},
		{ranges + "$null", invalidArguments, "with options 'NO_VALUE'. Expected a map value."},
		{ranges + "$list", invalidArguments, "with options 'List{Long(1)}'. Expected a map value."},
		{ranges + "$unknown", invalidArguments, "Failed to create range node property index: Invalid option provided"},
		{"CYPHER 25 " + ranges + "$unknown", invalidArguments, "Invalid input 'nope' for 'OPTIONS'. Expected 'indexConfig'."},
		{ranges + "{indexProvider: 2}", invalidArguments, "with specified index provider 'Long(2)'. Expected String value."},
		{ranges + "{indexProvider: 'text-1.0'}", invalidArguments, "with specified index provider 'text-1.0'."},
		{ranges + "{indexConfig: 1}", invalidArguments, "with specified index config '1'. Expected a map."},
		{ranges + "{indexConfig: {b: [1, 'x'], a: null}}", invalidArguments, `index config '{a: <null>, b: [1, "x"]}': range indexes have no valid config values.`},
		{ranges + "{indexConfig: {`spatial.cartesian.min`: [1.0, 2.0]}}", invalidArguments, "contains spatial config settings options.\nTo create point index, please use 'CREATE POINT INDEX ...'."},
		{"CREATE TEXT INDEX i FOR (n:A) ON (n.a) OPTIONS {indexConfig: {`vector.dimensions`: 1}}", invalidArguments, "contains vector config options.\nTo create vector index,"},
		{"CREATE LOOKUP INDEX i FOR (n) ON EACH labels(n) OPTIONS {indexConfig: {a: 1}}", invalidArguments, "Could not create token lookup index with specified index config '{a: 1}': lookup indexes have"},

		{point + "{nope: 1}}", invalidArguments, "Expected a map from String to Double[]."},
		{point + "{nope: [1.0]}}", argumentError, "Invalid index config key 'nope', it was not recognized as an index setting."},
		{point + "{`spatial.cartesian.min`: [1.0]}}", argumentError, "Invalid spatial index settings."},
		{point + "{`spatial.cartesian.min`: [2000000.0, 0.0]}}", argumentError, "Invalid spatial index settings."},
		{point + "{`vector.dimensions`: 3}}", invalidArguments, "contains vector config options.\nTo create vector index,"},

		{fulltext + "{`fulltext.analyzer`: 3}}", invalidArguments, "Expected a map from String to Strings and Booleans."},
		{fulltext + "{`fulltext.analyzer`: 'nope'}}", argumentError, "No such full-text analyzer: 'nope'."},
		{fulltext + "{`fulltext.eventually_consistent`: 'true'}}", argumentError, "Wrong type for fulltext.eventually_consistent. Expected Boolean, got String"},
		{fulltext + "{nope: 'a'}}", argumentError, "Invalid index config key 'nope'"},

		{vector + "{`vector.dimensions`: [1]}}", invalidArguments, "Expected a map from String to Booleans, Strings, Integers and Doubles."},
		{vector + "{`vector.dimensions`: 0}}", invalidArguments, "'vector.dimensions' must be between 1 and 4096 inclusively"},
		{vector + "{`vector.dimensions`: 3.0}}", invalidArguments, "with specified index config 'vector.dimensions'. Expected an Integer."},
		{vector + "{`vector.hnsw.m`: 513}}", invalidArguments, "'vector.hnsw.m' must be between 1 and 512 inclusively"},
		{vector + "{`vector.similarity_function`: 'l3'}}", invalidArguments, "'L3' is an unsupported 'vector.similarity_function'. Supported: [COSINE, EUCLIDEAN]"},
		{vector + "{`vector.quantization.enabled`: 1}}", invalidArguments, "'vector.quantization.enabled'. Expected a Boolean."},
		{vector + "{`vector.quantization.enabled`: true, `vector.quantization.type`: 'none'}}", argumentError, "conflicts with"},
		{vector + "{`vector.nope`: 1}}", invalidArguments, "'vector.nope' is an unrecognized setting. Supported: [vector.default_search_expansion_factor, vector.dimensions,"},

		{"CREATE INDEX i FOR (n:A) ON (n.a, n.a)", "Neo.ClientError.Schema.RepeatedPropertyInCompositeSchema", "Index on (:A {a, a}) includes a property more than once."},
		{"CREATE FULLTEXT INDEX i FOR ()-[r:A|A]-() ON EACH [r.a]", "Neo.ClientError.Schema.RepeatedLabelInSchema", "Index on ()-[:A:A {a}]-() includes a label more than once."},
		{"CREATE INDEX $blank FOR (n:A) ON (n.a)", argumentError, "Schema rule name cannot be the empty string or only contain whitespace."},
	} {
		_, err := d.QueryParams(test.query, params)
		var command *CommandError
		if !errors.As(err, &command) || command.Code != test.code || !strings.Contains(command.Message, test.message) {
			t.Errorf("%s:\n got %#v\nwant %s %s", test.query, err, test.code, test.message)
		}
	}
	if _, err := d.QueryParams("DROP INDEX $number", params); !errors.As(err, new(*cypher.TypeError)) || !strings.Contains(err.Error(), "Expected String, but got: Long") {
		t.Errorf("DROP INDEX with a number as the name: %v", err)
	}
	if _, err := d.Query("CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {indexConfig: $missing}"); !errors.As(err, new(*cypher.MissingParameterError)) {
		t.Errorf("a missing parameter inside OPTIONS: %v", err)
	}
}

func TestIndexCommandsNotifyThatTheIndexExists(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		"CREATE INDEX i FOR ()-[r:`A b`]-() ON (r.a, r.`b c`)",
		"CREATE VECTOR INDEX v FOR (n:A) ON (n.a) OPTIONS {indexConfig: {`vector.dimensions`: 3}}",
		"DROP INDEX $missing IF EXISTS",
	} {
		if _, err := d.QueryParams(query, cypher.Params{"missing": "zz"}); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for query, want := range map[string]string{
		"CREATE INDEX IF NOT EXISTS FOR ()<-[n:`A b`]-() ON (n.a, n.`b c`)":                                              "`CREATE RANGE INDEX IF NOT EXISTS FOR ()-[e:`A b`]-() ON (e.a, e.`b c`)` has no effect.",
		"CREATE VECTOR INDEX w IF NOT EXISTS FOR (n:A) ON n.a OPTIONS {indexConfig: {`vector.dimensions`: 3}}":           "`CREATE VECTOR INDEX w IF NOT EXISTS FOR (e:A) ON (e.a) OPTIONS {indexConfig: {`vector.dimensions`: 3}}` has no effect.",
		"CYPHER 25 CREATE VECTOR INDEX w IF NOT EXISTS FOR (n:A) ON n.a OPTIONS {indexConfig: {`vector.dimensions`: 3}}": "`CREATE VECTOR INDEX w IF NOT EXISTS FOR (e:A) ON (e.a) OPTIONS {indexConfig: {`vector.dimensions`: $autoint_1}}` has no effect.",
		"CREATE LOOKUP INDEX l IF NOT EXISTS FOR ()-[r]-() ON type(r)":                                                   "`CREATE LOOKUP INDEX l IF NOT EXISTS FOR ()-[e]-() ON EACH type(e)` has no effect.",
	} {
		result, err := d.Query(query)
		if err != nil || len(result.Statuses) != 1 {
			t.Errorf("%s: %+v, %v", query, result, err)
			continue
		}
		if title := result.Statuses[0].(map[string]any)["title"]; title != want {
			t.Errorf("%s:\n got %s\nwant %s", query, title, want)
		}
	}
}
