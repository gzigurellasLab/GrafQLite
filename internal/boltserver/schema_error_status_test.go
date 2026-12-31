package boltserver

import (
	"strings"
	"testing"
)

// The statuses are those of Neo4j 2026.11. The codes at the end of each line
// are of the error, then of its cause.
func TestSchemaErrorStatuses(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	for _, query := range []string{
		"CREATE INDEX xi FOR (n:X) ON (n.a)",
		"CREATE CONSTRAINT xc FOR (n:X) REQUIRE n.c IS UNIQUE",
		"CREATE FULLTEXT INDEX xf FOR (n:XF) ON EACH [n.t]",
		"CREATE VECTOR INDEX xv FOR (n:XV) ON (n.v) OPTIONS {indexConfig: {`vector.dimensions`: 2}}",
	} {
		if err := runForErrorOrNil(t, driver, "neo4j", query); err != nil {
			t.Fatal(err)
		}
	}
	const (
		config    = "CREATE %s INDEX xn FOR (n:X) ON (n.q) OPTIONS {indexConfig: {%s}}"
		wrongType = "22G03 error: data exception - invalid value type"
		invalid   = "42001 error: syntax error or access rule violation - invalid syntax"
	)
	with := func(kind, setting string) string {
		return strings.Replace(strings.Replace(config, "%s", kind, 1), "%s", setting, 1)
	}
	for _, test := range []struct{ query, status, cause string }{
		{"CREATE INDEX xi FOR (n:X) ON (n.a)", "22N70 error: data exception - equivalent index already exists. An equivalent index already exists: 'xi'", ""},
		{"CREATE INDEX xi FOR (n:X) ON (n.b)", "22N71 error: data exception - duplicated index name. An index with the same name already exists: `xi`", ""},
		{"CREATE INDEX xn FOR (n:X) ON (n.a)", "22N70 error: data exception - equivalent index already exists. An equivalent index already exists: '(:X {a})'", ""},
		{"CREATE INDEX xc FOR (n:Z) ON (n.a)", "22N67 error: data exception - duplicated constraint name. A constraint with the same name already exists: `xc`", ""},
		{"CREATE INDEX xn FOR (n:X) ON (n.c)", "22N74 error: data exception - index conflicts with existing constraint. Index conflicts with already existing index owned by constraint `xc`.",
			"22N70: An equivalent index already exists: '(:X {c})'"},
		{"CREATE CONSTRAINT xc FOR (n:X) REQUIRE n.c IS UNIQUE", "22N65 error: data exception - equivalent constraint already exists. An equivalent constraint already exists: 'xc'", ""},
		{"CREATE CONSTRAINT xc FOR (n:X) REQUIRE n.d IS UNIQUE", "22N67 error: data exception - duplicated constraint name. A constraint with the same name already exists: `xc`", ""},
		{"CREATE CONSTRAINT xi FOR (n:X) REQUIRE n.d IS UNIQUE", "22N71 error: data exception - duplicated index name. An index with the same name already exists: `xi`", ""},
		{"CREATE CONSTRAINT xn FOR (n:X) REQUIRE n.a IS UNIQUE", "22N73 error: data exception - constraint conflicts with existing index. Constraint conflicts with already existing index '(:X {a})'.", ""},
		{"CREATE INDEX xn FOR (n:X) ON (n.q, n.q)", "22N76 error: data exception - index contains duplicated tokens. The index specified by '(:X {q, q})' includes a label, relationship type, or property key with name 'q' more than once.", ""},
		{"CREATE FULLTEXT INDEX xn FOR (n:X|X) ON EACH [n.q]", "22N76 error: data exception - index contains duplicated tokens. The index specified by '(:X|X {q})' includes a label, relationship type, or property key with name 'X' more than once.", ""},
		{"CREATE CONSTRAINT xn FOR ()-[r:X]-() REQUIRE (r.q, r.q) IS UNIQUE", "22N75 error: data exception - constraint contains duplicated tokens. The constraint specified by '()-[:X {q, q}]-()' includes a label, relationship type, or property key with name 'q' more than once.", ""},
		{"DROP INDEX nope", "50N10 error: general processing exception - index drop failed. Unable to drop 'nope'.", "22N69: The index 'nope' does not exist."},
		{"DROP INDEX xc", "50N10 error: general processing exception - index drop failed. Unable to drop 'xc'.", "22NBC: Index belongs to constraint 'xc'."},
		{"DROP CONSTRAINT nope", "50N12 error: general processing exception - constraint drop failed. Unable to drop 'nope'.", "22N64: The constraint 'nope' does not exist."},
		{"CREATE INDEX xn FOR (n:X) ON (n.q) OPTIONS {indexConfig: 1}", wrongType, "22N27: Invalid input '1' for 'indexConfig'. Expected to be MAP."},
		{with("", "a: 1"), invalid, "22N04: Invalid input '{a: 1}' for index config. Expected nothing."},
		{with("POINT", "a: 1"), wrongType, "22N27: Invalid input '{a: 1}' for 'indexConfig'. Expected to be MAP<STRING, LIST<FLOAT>>."},
		{with("POINT", "`spatial.cartesian.min`: [1.0]"), "22000 error: data exception", ""},
		{with("POINT", "`fulltext.analyzer`: true"), invalid, "22N04: Invalid input '{fulltext.analyzer: true}' for index config. Expected 'spatial.cartesian-3d.max', 'spatial.cartesian-3d.min', 'spatial.cartesian.max', 'spatial.cartesian.min', 'spatial.wgs-84-3d.max', 'spatial.wgs-84-3d.min', 'spatial.wgs-84.max' or 'spatial.wgs-84.min'."},
		{with("VECTOR", "`vector.dimensions`: 'x'"), wrongType, "22N27: Invalid input '\"x\"' for 'vector.dimensions'. Expected to be INTEGER."},
		{with("VECTOR", "`vector.dimensions`: 0"), "22003 error: data exception - numeric value out of range. The numeric value 0 is outside the required range.",
			"22N03: Expected 'vector.dimensions' to be of type INTEGER NOT NULL and in the range 1 to 4096 but found 0."},
		{with("VECTOR", "`vector.default_search_expansion_factor`: 0.5"), "22003 error: data exception - numeric value out of range. The numeric value 0.5 is outside the required range.",
			"22N03: Expected 'vector.default_search_expansion_factor' to be of type FLOAT NOT NULL and in the range 1.0 to 10000.0 but found 0.5."},
		{with("VECTOR", "`vector.similarity_function`: 'foo'"), invalid, "22N04: Invalid input 'FOO' for vector.similarity_function. Expected 'COSINE' or 'EUCLIDEAN'."},
		{with("VECTOR", "`vector.quantization.type`: 'foo'"), invalid, "22N04: Invalid input 'FOO' for vector.quantization.type. Expected 'BINARY', 'NONE' or 'SCALAR'."},
		{"CREATE FULLTEXT INDEX xn FOR (n:X) ON EACH [n.q] OPTIONS {indexConfig: {`fulltext.eventually_consistent`: 'foo'}}", wrongType, "22N01: Expected the value foo to be of type Boolean, but was of type String."},
		{"CREATE CONSTRAINT xn FOR (n:X) REQUIRE n.q IS NOT NULL OPTIONS {indexConfig: {}}", "22N81 error: data exception - expression type unsupported here. Invalid input: 'OPTIONS' is not supported in node property existence constraints.", ""},
		{"MATCH (n) SEARCH n IN (VECTOR INDEX nope FOR [1.0] LIMIT 1) RETURN n", "22N69 error: data exception - index does not exist. The index 'nope' does not exist.", ""},
		{"MATCH (n) SEARCH n IN (VECTOR INDEX xi FOR [1.0] LIMIT 1) RETURN n", "22NCG error: data exception - wrong index type. Expected the index `xi` to be a vector index but was a range index.", ""},
		{"MATCH ()-[r]->() SEARCH r IN (FULLTEXT INDEX xf FOR 'x' LIMIT 1) RETURN r", wrongType, "22N01: Expected the value `r` to be of type NODE, but was of type RELATIONSHIP."},
		{"CALL db.index.vector.queryNodes('nope', 1, [1.0])", "22N69 error: data exception - index does not exist. The index 'nope' does not exist.",
			"52N02: Execution of the procedure db.index.vector.queryNodes() failed due to a client error."},
		{"CALL db.index.vector.queryNodes(null, 1, [1.0])", "52N37 error: procedure exception - procedure execution error. Execution of the procedure db.index.vector.queryNodes() failed.",
			"22N06: Invalid input. 'indexName' needs to be specified."},
		{"CALL db.index.vector.queryNodes('xv', 0, [1.0])", "52N37 error: procedure exception - procedure execution error. Execution of the procedure db.index.vector.queryNodes() failed.",
			"22N38: Invalid argument to the function index.vector.queryNodes()."},
		{"CALL db.index.vector.queryNodes('xv', 1, [1.0])", "52N37 error: procedure exception - procedure execution error. Execution of the procedure db.index.vector.queryNodes() failed.",
			"51N65: Vector index `xv` has a configured dimensionality of 2, but the provided vector has a dimension 1."},
		{"CALL db.index.vector.queryNodes('xv', 1, [1.0, 1e300])", "52N37 error: procedure exception - procedure execution error. Execution of the procedure db.index.vector.queryNodes() failed.",
			"22NBG: Invalid vector coordinates. The vector coordinates must be finite, but are [1.0, 1.0E300]."},
		{"CALL db.index.vector.queryRelationships('xv', 1, [1.0])", "52N16 error: procedure exception - invalid procedure argument list. Invalid arguments to procedure.",
			"52N36: Invalid argument `xv` for `indexName` on procedure index.vector.queryRelationships(). The expected format of `indexName` is outlined in the an index on relationships API documentation."},
		{"CALL db.index.fulltext.queryNodes('nope', 'x')", "52N37 error: procedure exception - procedure execution error. Execution of the procedure db.index.fulltext.queryNodes() failed.",
			"52U00: Execution of the procedure db.index.fulltext.queryNodes() failed due to java.lang.IllegalArgumentException: There is no such fulltext schema index: nope."},
	} {
		err := runForError(t, driver, "neo4j", "CYPHER 25 "+test.query)
		if err == nil {
			continue
		}
		if got := err.GqlStatus + " " + err.GqlStatusDescription; got != test.status {
			t.Errorf("%s\n got %s\nwant %s", test.query, got, test.status)
		}
		cause := ""
		if err.GqlCause != nil {
			cause = err.GqlCause.Msg
			if !strings.HasPrefix(cause, err.GqlCause.GqlStatus+": ") {
				t.Errorf("%s: the cause has the status %s and the message %s", test.query, err.GqlCause.GqlStatus, cause)
			}
		}
		if cause != test.cause {
			t.Errorf("%s\n got the cause %s\nwant          %s", test.query, cause, test.cause)
		}
		var classification any = "CLIENT_ERROR"
		switch err.GqlStatus {
		case "50N10":
			classification = "DATABASE_ERROR"
		case "52N37":
			classification = nil
		}
		if got := err.GqlDiagnosticRecord["_classification"]; got != classification {
			t.Errorf("%s has the classification %v", test.query, got)
		}
	}
}
