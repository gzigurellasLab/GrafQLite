package db

import (
	"strings"
	"testing"
)

// These forms are extensions: Neo4j rejects them.

func TestDropIndexCanNameTheKind(t *testing.T) {
	d := openTestDB(t)
	for _, index := range []struct{ kind, schema string }{
		{"RANGE", "FOR (n:A) ON (n.a)"},
		{"TEXT", "FOR (n:A) ON (n.a)"},
		{"POINT", "FOR (n:A) ON (n.a)"},
		{"FULLTEXT", "FOR (n:A) ON EACH [n.a]"},
		{"VECTOR", "FOR (n:A) ON (n.a) OPTIONS {indexConfig: {`vector.dimensions`: 2}}"},
	} {
		for _, version := range []string{"CYPHER 5 ", "CYPHER 25 "} {
			mustQuery(t, d, "CREATE "+index.kind+" INDEX i "+index.schema)
			mustQuery(t, d, version+"DROP "+index.kind+" INDEX i")
			if rows := rowsOf(t, d, "SHOW INDEXES WHERE name = 'i'"); len(rows) != 0 {
				t.Errorf("DROP %s INDEX left the index", index.kind)
			}
		}
	}
	mustQuery(t, d, "CREATE INDEX i FOR (n:A) ON (n.a)")
	if _, err := d.Query("DROP TEXT INDEX i"); err == nil || !strings.Contains(err.Error(), "Unable to drop index called `i`. There is no such index.") {
		t.Errorf("a RANGE index as TEXT: got %v", err)
	}
	mustQuery(t, d, "DROP TEXT INDEX i IF EXISTS")
	if rows := rowsOf(t, d, "SHOW INDEXES WHERE name = 'i'"); len(rows) != 1 {
		t.Error("DROP TEXT INDEX IF EXISTS dropped a RANGE index")
	}
}

func TestVectorIndexExtensions(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, `CYPHER 5 CREATE VECTOR INDEX i FOR (n:A|B) ON (n.a) WITH [n.b]
		OPTIONS {'indexConfig': {'vector.dimensions': 2, "vector.similarity_function": 'L2'}}`)
	row := rowsOf(t, d, "SHOW INDEXES YIELD * WHERE name = 'i' RETURN options.indexConfig['vector.similarity_function'], labelsOrTypes, properties")[0]
	if row[0] != "EUCLIDEAN" {
		t.Errorf("l2 is %v, want EUCLIDEAN", row[0])
	}
	if len(row[1].([]any)) != 2 || len(row[2].([]any)) != 2 {
		t.Errorf("got the labels %v and the properties %v", row[1], row[2])
	}
}

func TestPropertyTypeExtensions(t *testing.T) {
	d := openTestDB(t)
	for _, test := range []struct{ required, shown, valid, invalid string }{
		{"STRING NOT NULL", "STRING NOT NULL", "a: 'x'", "a: 1"},
		{"STRING!", "STRING NOT NULL", "a: 'x'", "b: 1"},
		{"LIST<STRING NOT NULL> NOT NULL", "LIST<STRING NOT NULL> NOT NULL", "a: ['x']", "b: 1"},
		{"DATETIME", "ZONED DATETIME", "a: datetime()", "a: localdatetime()"},
		{"ANY NOT NULL", "ANY NOT NULL", "a: 1", "b: 1"},
		{"UUID", "UUID", "b: 1", "a: 1"},
		{"VECTOR<INT>(2)", "VECTOR<INTEGER NOT NULL>(2)", "b: 1", "a: 1"},
	} {
		mustQuery(t, d, "CYPHER 5 CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS :: "+test.required)
		if got := rowsOf(t, d, "SHOW CONSTRAINTS YIELD propertyType")[0][0]; got != test.shown {
			t.Errorf("%s is shown as %v, want %s", test.required, got, test.shown)
		}
		mustQuery(t, d, "CREATE (:A {"+test.valid+"})")
		if _, err := d.Query("CREATE (:A {" + test.invalid + "})"); err == nil {
			t.Errorf("%s accepted {%s}", test.required, test.invalid)
		}
		mustQuery(t, d, "DROP CONSTRAINT c")
		mustQuery(t, d, "MATCH (n) DELETE n")
	}
	for _, name := range []string{"ANY", "ANY PROPERTY VALUE"} {
		mustQuery(t, d, "CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS :: "+name)
		mustQuery(t, d, "CREATE (:A {a: [1]}), (:A)")
		if got := rowsOf(t, d, "SHOW CONSTRAINTS YIELD propertyType")[0][0]; got != "ANY" {
			t.Errorf("%s is shown as %v", name, got)
		}
		mustQuery(t, d, "DROP CONSTRAINT c")
	}
}

// An existing graph is checked for the type and for missing values.
func TestRequiredTypeOfExistingGraph(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE (:A)")
	if _, err := d.Query("CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS :: STRING NOT NULL"); err == nil {
		t.Error("a node without the property was accepted")
	}
}

func rowsOf(t *testing.T, d *DB, query string) [][]any {
	t.Helper()
	result, err := d.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return result.Rows
}
