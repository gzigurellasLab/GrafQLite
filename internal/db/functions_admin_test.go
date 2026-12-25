package db

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestShowUserDefinedFunctionsCatalog(t *testing.T) {
	name := "app.identity"
	cypher.UnregisterUserFunction(name)
	t.Cleanup(func() { cypher.UnregisterUserFunction(name) })
	if err := cypher.RegisterUserFunction(name, "Returns its argument.", "app.identity(value :: ANY) :: ANY", "ANY", 1, 1, nil, func(args []any) (any, error) {
		return args[0], nil
	}); err != nil {
		t.Fatal(err)
	}
	d := openTestDB(t)
	defer d.Close()
	result, err := d.Query("SHOW USER DEFINED FUNCTIONS YIELD name, isBuiltIn, signature RETURN name, isBuiltIn, signature")
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{name, false, "app.identity(value :: ANY) :: ANY"}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("user-defined function catalog = %#v, want %#v", result.Rows, want)
	}
}

func TestShowAuthContextFunctionsCatalogWithoutGeneralExecution(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	result, err := d.Query(`SHOW FUNCTIONS YIELD name, category, signature, argumentDescription RETURN name, category, signature, argumentDescription`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string][]any{}
	for _, row := range result.Rows {
		if name, ok := row[0].(string); ok && strings.HasPrefix(name, "abac.") {
			seen[name] = row
		}
	}
	want := map[string][]any{
		"abac.native.user_tags": {"abac.native.user_tags", "Security", "abac.native.user_tags() :: LIST<STRING>", []any{}},
		"abac.oidc.user_attribute": {"abac.oidc.user_attribute", "Security", "abac.oidc.user_attribute(claimKey :: STRING) :: ANY", []any{map[string]any{
			"name": "claimKey", "type": "STRING", "isDeprecated": false,
			"description": "Name of the OIDC claim returned inside an authentication-rule condition.",
		}}},
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("authentication-context function catalog = %#v, want %#v", seen, want)
	}
	for _, query := range []string{
		`CYPHER 25 RETURN abac.native.user_tags()`,
		`CYPHER 25 RETURN abac.oidc.user_attribute('department')`,
	} {
		if _, err := d.Query(query); err == nil || !strings.Contains(err.Error(), "only available in authentication-rule conditions") {
			t.Errorf("security-only function query %q error = %v", query, err)
		}
	}
}

func TestShowFunctionsCatalogAndPipeline(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	defaultView, err := d.Query("SHOW FUNCTIONS")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(defaultView.Columns, []string{"name", "category", "description"}) || defaultView.RowCount() == 0 {
		t.Fatalf("SHOW FUNCTIONS default view = %#v", defaultView)
	}
	all, err := d.Query("SHOW FUNCTIONS YIELD *")
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Columns) != 12 {
		t.Fatalf("SHOW FUNCTIONS YIELD * columns = %v", all.Columns)
	}
	seen := map[string]bool{}
	signatures := map[string]string{}
	arguments := map[string][]any{}
	categories := map[string]string{}
	replaceSignatures := map[string]bool{}
	replaceArgumentCounts := map[int]bool{}
	uuidSignatures := map[string]int{}
	for _, row := range all.Rows {
		name := row[0].(string)
		seen[name] = true
		categories[name] = row[1].(string)
		signatures[name] = row[3].(string)
		arguments[name] = row[5].([]any)
		if name == "replace" {
			replaceSignatures[row[3].(string)] = true
			replaceArgumentCounts[len(row[5].([]any))] = true
		}
		if name == "uuid" {
			uuidSignatures[row[3].(string)] = len(row[5].([]any))
		}
	}
	existsFunction, idDeprecated := false, false
	for _, row := range all.Rows {
		switch row[0] {
		case "exists":
			existsFunction = row[1] == "Predicate" && row[3] == "exists(input :: ANY) :: BOOLEAN" && row[10] == false && row[11] == nil
		case "id":
			idDeprecated = row[3] == "id(input :: NODE | RELATIONSHIP) :: INTEGER" && row[10] == true && row[11] == nil
		}
	}
	if !existsFunction {
		t.Fatal("SHOW FUNCTIONS omitted the exists() predicate signature or metadata")
	}
	if !idDeprecated {
		t.Fatal("SHOW FUNCTIONS did not match Neo4j id() deprecation metadata")
	}
	for _, name := range []string{"allReduce", "exists", "id", "valueType", "size", "cardinality", "format", "collect_list", "percentileCont", "percentileDisc", "percentile_cont", "percentile_disc", "coll.distinct", "coll.flatten", "coll.indexOf", "coll.insert", "coll.max", "coll.min", "coll.remove", "coll.sort", "point.distance", "zoned_datetime", "local_date_time", "local_time", "zoned_time", "duration_between", "string.indexOf", "string.join", "string.regexReplace", "replace", "graph.propertiesByName"} {
		if !seen[name] {
			t.Errorf("SHOW FUNCTIONS omitted evaluator function %q", name)
		}
	}
	for name, want := range map[string]string{
		"collect_list":           "collect_list(input :: ANY) :: LIST<ANY>",
		"percentile_cont":        "percentile_cont(input :: FLOAT, percentile :: FLOAT) :: FLOAT",
		"percentile_disc":        "percentile_disc(input :: INTEGER | FLOAT, percentile :: FLOAT) :: INTEGER | FLOAT",
		"cardinality":            "cardinality(input :: MAP | LIST<ANY> | PATH) :: INTEGER",
		"format":                 "format(value :: DATE | LOCAL TIME | ZONED TIME | LOCAL DATETIME | ZONED DATETIME | DURATION[, pattern :: STRING]) :: STRING",
		"size":                   "size(input :: STRING | LIST<ANY>) :: INTEGER",
		"valueType":              "valueType(input :: ANY) :: STRING",
		"allReduce":              "allReduce(accumulator :: VARIABLE = initial :: ANY, variable :: VARIABLE IN list :: LIST<ANY> | reducer :: ANY, predicate :: BOOLEAN) :: BOOLEAN",
		"coll.flatten":           "coll.flatten(list :: LIST<ANY>, depth = 1 :: INTEGER) :: LIST<ANY>",
		"coll.indexOf":           "coll.indexOf(list :: LIST<ANY>, value :: ANY) :: INTEGER",
		"zoned_datetime":         "zoned_datetime(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: ZONED DATETIME",
		"local_date_time":        "local_date_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: LOCAL DATETIME",
		"local_time":             "local_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: LOCAL TIME",
		"zoned_time":             "zoned_time(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: ZONED TIME",
		"duration_between":       "duration_between(from :: ANY, to :: ANY) :: DURATION",
		"string.indexOf":         "string.indexOf(input :: STRING, value :: STRING) :: INTEGER",
		"string.join":            "string.join(input :: LIST<STRING>, delimiter :: STRING) :: STRING",
		"string.regexReplace":    "string.regexReplace(original :: STRING, regex :: STRING, replacement :: STRING) :: STRING",
		"graph.propertiesByName": "graph.propertiesByName(graphName :: STRING) :: MAP",
	} {
		if signatures[name] != want {
			t.Errorf("SHOW FUNCTIONS signature for %q = %q, want %q", name, signatures[name], want)
		}
	}
	for _, name := range []string{"zoned_datetime", "local_date_time", "local_time", "zoned_time", "duration_between"} {
		if categories[name] != "Temporal" {
			t.Errorf("SHOW FUNCTIONS category for %q = %q, want Temporal", name, categories[name])
		}
	}
	for name, wantCount := range map[string]int{"valueType": 1, "size": 1, "cardinality": 1, "format": 2, "coll.flatten": 2, "coll.insert": 3, "coll.remove": 2} {
		if got := len(arguments[name]); got != wantCount {
			t.Errorf("SHOW FUNCTIONS argumentDescription for %q has %d entries, want %d: %#v", name, got, wantCount, arguments[name])
		}
	}
	for _, signature := range []string{
		"replace(original :: STRING, search :: STRING, replace :: STRING) :: STRING",
		"replace(original :: STRING, search :: STRING, replace :: STRING, limit :: INTEGER) :: STRING",
	} {
		if !replaceSignatures[signature] {
			t.Errorf("SHOW FUNCTIONS omitted replace overload %q", signature)
		}
	}
	if !replaceArgumentCounts[3] || !replaceArgumentCounts[4] {
		t.Errorf("SHOW FUNCTIONS replace argument overloads = %v", replaceArgumentCounts)
	}
	for signature, wantArguments := range map[string]int{
		"uuid() :: UUID":               0,
		"uuid(name :: STRING) :: UUID": 1,
		"uuid(mostSigBits :: INTEGER, leastSigBits :: INTEGER) :: UUID": 2,
	} {
		if got, ok := uuidSignatures[signature]; !ok || got != wantArguments {
			t.Errorf("SHOW FUNCTIONS UUID overload %q arguments=%d present=%v; want %d", signature, got, ok, wantArguments)
		}
	}
	flattenArgs := arguments["coll.flatten"][1].(map[string]any)
	if flattenArgs["name"] != "depth" || flattenArgs["default"] != int64(1) || flattenArgs["type"] != "INTEGER" {
		t.Errorf("coll.flatten optional argument metadata = %#v", flattenArgs)
	}
	projected, err := d.Query("SHOW BUILT IN FUNCTIONS YIELD name AS fn, isBuiltIn WHERE fn STARTS WITH 'coll.' RETURN fn, isBuiltIn ORDER BY fn")
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{
		{"coll.distinct", true}, {"coll.flatten", true}, {"coll.indexOf", true},
		{"coll.insert", true}, {"coll.max", true}, {"coll.min", true},
		{"coll.remove", true}, {"coll.sort", true},
	}
	if !reflect.DeepEqual(projected.Rows, want) {
		t.Fatalf("SHOW BUILT IN FUNCTIONS pipeline = %#v, want %#v", projected.Rows, want)
	}
	allBuiltIns, err := d.Query("SHOW BUILT IN FUNCTIONS YIELD name ORDER BY name RETURN name")
	if err != nil || len(allBuiltIns.Rows) < 3 {
		t.Fatalf("SHOW built-in function baseline = %#v, err=%v", allBuiltIns, err)
	}
	wantPage := allBuiltIns.Rows[1:3]
	pageByOffset, err := d.Query("SHOW BUILT IN FUNCTIONS YIELD name ORDER BY name OFFSET 1 LIMIT 2 RETURN name")
	if err != nil || !reflect.DeepEqual(pageByOffset.Rows, wantPage) {
		t.Fatalf("SHOW pagination with OFFSET before LIMIT = %#v, err=%v", pageByOffset, err)
	}
	pageBySkip, err := d.Query("SHOW BUILT IN FUNCTIONS YIELD name RETURN name ORDER BY name SKIP 1 LIMIT 2")
	if err != nil || !reflect.DeepEqual(pageBySkip.Rows, wantPage) {
		t.Fatalf("SHOW SKIP page = %#v, OFFSET page = %#v, err=%v", pageBySkip, pageByOffset, err)
	}
	for _, invalid := range []string{
		"SHOW BUILT IN FUNCTIONS YIELD name ORDER BY name SKIP 1 OFFSET 1 RETURN name",
		"SHOW BUILT IN FUNCTIONS YIELD name RETURN name LIMIT 2 OFFSET 1",
	} {
		if _, err := d.Query(invalid); err == nil {
			t.Errorf("invalid SHOW pagination sequence was accepted: %s", invalid)
		}
	}
	userFunctions, err := d.Query("SHOW USER DEFINED FUNCTIONS")
	if err != nil || userFunctions.RowCount() != 0 {
		t.Fatalf("SHOW USER DEFINED FUNCTIONS = %#v, err=%v", userFunctions, err)
	}
	executable, err := d.Query("SHOW FUNCTIONS EXECUTABLE BY CURRENT USER")
	if err != nil || executable.RowCount() != all.RowCount() || !reflect.DeepEqual(executable.Columns, []string{"name", "category", "description"}) {
		t.Fatalf("SHOW FUNCTIONS EXECUTABLE BY CURRENT USER = %#v, err=%v", executable, err)
	}
	singularExecutable, err := d.Query("SHOW FUNCTION EXECUTABLE YIELD name, isBuiltIn RETURN name, isBuiltIn")
	if err != nil || singularExecutable.RowCount() != all.RowCount() || len(singularExecutable.Columns) != 2 {
		t.Fatalf("singular SHOW FUNCTION EXECUTABLE projection = %#v, err=%v", singularExecutable, err)
	}
	executableProjection, err := d.Query("SHOW BUILT IN FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name, rolesExecution RETURN name, rolesExecution ORDER BY name")
	if err != nil || executableProjection.RowCount() != all.RowCount() {
		t.Fatalf("executable function projection = %#v, err=%v", executableProjection, err)
	}
	executableUserDefined, err := d.Query("SHOW USER DEFINED FUNCTIONS EXECUTABLE BY CURRENT USER")
	if err != nil || executableUserDefined.RowCount() != 0 {
		t.Fatalf("SHOW USER DEFINED FUNCTIONS EXECUTABLE BY CURRENT USER = %#v, err=%v", executableUserDefined, err)
	}
}

func TestShowFunctionsSizeMetadataFollowsCypherVersion(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	for _, test := range []struct {
		query     string
		signature string
		argType   string
	}{
		{"CYPHER 5 SHOW FUNCTIONS YIELD name, signature, argumentDescription WHERE name = 'size' RETURN signature, argumentDescription", "size(input :: STRING | LIST<ANY>) :: INTEGER", "STRING | LIST<ANY>"},
		{"CYPHER 25 SHOW FUNCTIONS YIELD name, signature, argumentDescription WHERE name = 'size' RETURN signature, argumentDescription", "size(input :: STRING | VECTOR | LIST<ANY>) :: INTEGER", "STRING | VECTOR | LIST<ANY>"},
	} {
		result, err := d.Query(test.query)
		if err != nil || result.RowCount() != 1 {
			t.Fatalf("%s result=%#v err=%v", test.query, result, err)
		}
		if result.Rows[0][0] != test.signature {
			t.Errorf("%s signature = %v, want %q", test.query, result.Rows[0][0], test.signature)
		}
		arguments, ok := result.Rows[0][1].([]any)
		if !ok || len(arguments) != 1 {
			t.Errorf("%s arguments = %#v, want one typed argument", test.query, result.Rows[0][1])
			continue
		}
		metadata, ok := arguments[0].(map[string]any)
		if !ok || metadata["type"] != test.argType {
			t.Errorf("%s argument metadata = %#v, want type %q", test.query, arguments[0], test.argType)
		}
	}
}

func TestShowFunctionsDatePatternMetadataIsCypher25Only(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	for _, test := range []struct {
		query     string
		signature string
		arguments int
	}{
		{"CYPHER 5 SHOW FUNCTIONS YIELD name, signature, argumentDescription WHERE name = 'date' RETURN signature, argumentDescription", "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY) :: DATE", 1},
		{"CYPHER 25 SHOW FUNCTIONS YIELD name, signature, argumentDescription WHERE name = 'date' RETURN signature, argumentDescription", "date(input = DEFAULT_TEMPORAL_ARGUMENT :: ANY, pattern = DEFAULT_TEMPORAL_ARGUMENT :: STRING) :: DATE", 2},
	} {
		result, err := d.Query(test.query)
		if err != nil || result.RowCount() != 1 {
			t.Fatalf("%s result=%#v err=%v", test.query, result, err)
		}
		arguments, ok := result.Rows[0][1].([]any)
		if result.Rows[0][0] != test.signature || !ok || len(arguments) != test.arguments {
			t.Errorf("%s signature=%v arguments=%#v", test.query, result.Rows[0][0], result.Rows[0][1])
		}
	}
}

// TestQueryAdministrationIgnoresOrdinaryStatementsCheaply guards the per-query
// cost of administration dispatch. Every statement passes through it, so a
// statement that is not SHOW must be declined without building the function,
// procedure, index, or constraint tables that only SHOW returns.
func TestQueryAdministrationIgnoresOrdinaryStatementsCheaply(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	// One function catalog alone costs thousands of allocations.
	const maxAllocations = 200
	for _, source := range []string{
		"MATCH (n:Bench {id: 7}) RETURN n.id",
		"CYPHER 25 MATCH (n) RETURN n",
		"EXPLAIN MATCH (n) RETURN n",
		"CREATE (:Bench {name: 'SHOW FUNCTIONS'})",
		"RETURN 1 AS show UNION RETURN 2 AS show",
		"SHOWCASE",
		"",
	} {
		allocations := testing.AllocsPerRun(5, func() {
			if _, handled, err := database.queryAdministration(source, nil); handled || err != nil {
				t.Errorf("queryAdministration(%q) handled=%t err=%v, want declined", source, handled, err)
			}
		})
		if allocations > maxAllocations {
			t.Errorf("queryAdministration(%q) made %.0f allocations, want at most %d", source, allocations, maxAllocations)
		}
	}
}

func TestQueryAdministrationRecognizesShowSpellings(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, source := range []string{
		"SHOW FUNCTIONS",
		"show functions;",
		" \t\n SHOW PROCEDURES ;",
		"CYPHER 25 SHOW FUNCTIONS YIELD name",
		"\nshow\tconstraints",
		"\nShow\n indexes YIELD name",
		"SHOW DATABASES YIELD name",
		"SHOW TRANSACTIONS",
		"SHOW FUNCTIONS YIELD name RETURN name UNION SHOW PROCEDURES YIELD name RETURN name",
	} {
		if _, handled, err := database.queryAdministration(source, nil); !handled || err != nil {
			t.Errorf("queryAdministration(%q) handled=%t err=%v, want handled", source, handled, err)
		}
	}
}
