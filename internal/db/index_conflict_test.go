package db

import (
	"errors"
	"strings"
	"testing"
)

func TestIndexConflicts(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for _, query := range []string{
		"CREATE INDEX a FOR (n:X) ON (n.a)",
		"CREATE INDEX b FOR (n:X) ON (n.b)",
		"CREATE INDEX FOR (n:X) ON (n.unnamed)",
		"CREATE CONSTRAINT owner FOR (n:X) REQUIRE n.c IS UNIQUE",
		"CREATE CONSTRAINT required FOR (n:X) REQUIRE n.d IS NOT NULL",
		"CREATE TEXT INDEX text FOR (n:X) ON (n.c)",
		"CREATE FULLTEXT INDEX fulltext FOR (n:X|Y) ON EACH [n.a, n.`b b`]",
		"CREATE POINT INDEX point FOR ()-[r:R]-() ON (r.p)",
		"CYPHER 25 CREATE VECTOR INDEX vector FOR (n:X) ON n.v WITH [n.a]",
	} {
		if _, err := d.Query(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	const (
		equivalent     = "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
		sameName       = "Neo.ClientError.Schema.IndexWithNameAlreadyExists"
		sameSchema     = "Neo.ClientError.Schema.IndexAlreadyExists"
		constraintName = "Neo.ClientError.Schema.ConstraintWithNameAlreadyExists"
		constraint     = "Neo.ClientError.Schema.ConstraintAlreadyExists"
		notDropped     = "Neo.DatabaseError.Schema.IndexDropFailed"
	)
	for _, test := range []struct{ query, code, message string }{
		{"CREATE INDEX a FOR (n:X) ON (n.a)", equivalent, "name='a', type='RANGE', schema=(:X {a}), indexProvider='range-1.0' )'."},
		{"CREATE INDEX FOR (n:X) ON (n.unnamed)", equivalent, "type='RANGE', schema=(:X {unnamed}), indexProvider='range-1.0' )'."},
		{"CREATE INDEX a FOR (n:X) ON (n.b)", sameName, "There already exists an index called 'a'."},
		{"CREATE TEXT INDEX a FOR (n:X) ON (n.a)", sameName, "There already exists an index called 'a'."},
		{"CREATE LOOKUP INDEX a FOR (n) ON EACH labels(n)", sameName, "There already exists an index called 'a'."},
		{"CREATE INDEX new FOR (n:X) ON (n.a)", sameSchema, "There already exists an index (:X {a})."},
		{"CREATE INDEX owner FOR (n:X) ON (n.c)", constraintName, "There already exists a constraint called 'owner'."},
		{"CREATE INDEX required FOR (n:X) ON (n.z)", constraintName, "There already exists a constraint called 'required'."},
		{"CREATE INDEX new FOR (n:X) ON (n.c)", constraint, "There is a uniqueness constraint on (:X {c}), so an index is already created that matches this."},
		{"CREATE FULLTEXT INDEX new FOR (n:X|Y) ON EACH [n.a, n.`b b`]", sameSchema, "There already exists an index (:X:Y {a, b b})."},
		{"CYPHER 25 CREATE FULLTEXT INDEX new FOR (n:X|Y) ON EACH [n.a, n.`b b`]", sameSchema, "There already exists an index (:X|Y {a, b b})."},
		{"CREATE FULLTEXT INDEX fulltext FOR (n:X|Y) ON EACH [n.a, n.`b b`] OPTIONS {indexConfig: {`fulltext.analyzer`: 'english'}}", equivalent, "type='FULLTEXT', schema=(:X:Y {a, b b})"},
		{"CREATE POINT INDEX new FOR ()-[r:R]-() ON (r.p) OPTIONS {indexConfig: {`spatial.cartesian.min`: [0.0, 0.0]}}", sameSchema, "There already exists an index ()-[:R {p}]-()."},
		{"CYPHER 25 CREATE VECTOR INDEX vector FOR (n:X) ON n.v WITH [n.a] OPTIONS {indexConfig: {`vector.dimensions`: 3}}", equivalent, "type='VECTOR', schema=(:X {v, a})"},
		{"CREATE LOOKUP INDEX new FOR (n) ON EACH labels(n)", sameSchema, "There already exists an index (:<any-labels>)."},
		{"CREATE LOOKUP INDEX new FOR ()-[r]-() ON EACH type(r)", sameSchema, "There already exists an index ()-[:<any-types>]-()."},

		{"DROP INDEX nope", notDropped, "Unable to drop index called `nope`. There is no such index."},
		{"DROP INDEX owner", notDropped, "Unable to drop index: Index belongs to constraint: `owner`"},
		{"DROP INDEX owner IF EXISTS", notDropped, "Unable to drop index: Index belongs to constraint: `owner`"},
	} {
		_, err := d.Query(test.query)
		var command *CommandError
		if !errors.As(err, &command) || command.Code != test.code || !strings.Contains(command.Message, test.message) {
			t.Errorf("%s:\n got %#v\nwant %s %s", test.query, err, test.code, test.message)
		}
	}
	for query, want := range map[string]string{
		"CREATE INDEX a IF NOT EXISTS FOR (n:X) ON (n.b)":                             "`RANGE INDEX b FOR (e:X) ON (e.b)` already exists.",
		"CREATE INDEX a IF NOT EXISTS FOR (n:X) ON (n.z)":                             "`RANGE INDEX a FOR (e:X) ON (e.a)` already exists.",
		"CREATE INDEX a IF NOT EXISTS FOR (n:X) ON (n.c)":                             "`RANGE INDEX owner FOR (e:X) ON (e.c)` already exists.",
		"CREATE INDEX owner IF NOT EXISTS FOR (n:X) ON (n.z)":                         "`RANGE INDEX owner FOR (e:X) ON (e.c)` already exists.",
		"CREATE TEXT INDEX a IF NOT EXISTS FOR (n:X) ON (n.a)":                        "`RANGE INDEX a FOR (e:X) ON (e.a)` already exists.",
		"CREATE FULLTEXT INDEX a IF NOT EXISTS FOR (n:X|Y) ON EACH [n.a, n.`b b`]":    "`FULLTEXT INDEX fulltext FOR (e:X|Y) ON EACH [e.a, e.`b b`]` already exists.",
		"CYPHER 25 CREATE VECTOR INDEX new IF NOT EXISTS FOR (n:X) ON n.v WITH [n.a]": "`VECTOR INDEX vector FOR (e:X) ON (e.v) WITH [e.a]` already exists.",
		"CREATE POINT INDEX new IF NOT EXISTS FOR ()-[r:R]-() ON (r.p) OPTIONS {}":    "`POINT INDEX point FOR ()-[e:R]-() ON (e.p)` already exists.",
		"CREATE LOOKUP INDEX new IF NOT EXISTS FOR ()-[r]-() ON EACH type(r)":         "`LOOKUP INDEX gql_lookup_relationship FOR ()-[e]-() ON EACH type(e)` already exists.",
	} {
		result, err := d.Query(query)
		if err != nil || len(result.Statuses) == 0 {
			t.Errorf("%s: %+v, %v", query, result, err)
			continue
		}
		if got := result.Statuses[0].(map[string]any)["description"]; got != want {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
	if _, err := d.Query("CREATE INDEX required IF NOT EXISTS FOR (n:X) ON (n.z)"); err == nil {
		t.Error("an index took the name of a constraint that has no index")
	}
	// The order of the labels and properties makes another full-text index.
	if _, err := d.Query("CREATE FULLTEXT INDEX other FOR (n:Y|X) ON EACH [n.a, n.`b b`]"); err != nil {
		t.Error(err)
	}
}
