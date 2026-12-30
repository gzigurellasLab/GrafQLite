package db

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

var entityIDs = regexp.MustCompile(`(Node|Relationship|NODE|RELATIONSHIP) ?\(\d+\)`)

// violationOf runs the query, which must break a constraint.
func violationOf(t *testing.T, d *DB, query, code string) (message string, status *gqlstatus.Status) {
	t.Helper()
	_, err := d.Query(query)
	var command *CommandError
	if !errors.As(err, &command) || command.Code != code {
		t.Errorf("%s: %v, want an error with the code %s", query, err, code)
		return "", nil
	}
	return entityIDs.ReplaceAllString(command.Message, "$1(#)"), command.GQLStatus()
}

func mustQuery(t *testing.T, d *DB, query string) {
	t.Helper()
	if _, err := d.Query(query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

const constraintBroken = "Neo.ClientError.Schema.ConstraintValidationFailed"

func TestEqualValuesOfUniqueProperties(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE CONSTRAINT FOR (n:U) REQUIRE n.a IS UNIQUE")
	for _, test := range []struct{ first, second, shown string }{
		{"1", "1", "1"},
		{"1", "1.0", "1.0"},
		{"0.0", "0", "0"},
		{"-0.0", "-0.0", "-0.0"},
		{"'it\\'s'", "'it\\'s'", "'it's'"},
		{"[1]", "[1.0]", "[1.0]"},
		{"['a', 'b']", "['a', 'b']", "['a', 'b']"},
		{"9007199254740992", "9007199254740992.0", "9.007199254740992E15"},
		{"date('2020-01-01')", "date('2020-01-01')", "2020-01-01"},
		{"localtime('10:00')", "localtime('10:00')", "10:00:00"},
		{"time('10:00+02:30')", "time('10:00+02:30')", "10:00:00+02:30"},
		{"localdatetime('2020-01-01T10:20:30.123')", "localdatetime('2020-01-01T10:20:30.123')", "2020-01-01T10:20:30.123"},
		{"datetime('2020-06-01T00:00[Europe/Rome]')", "datetime('2020-06-01T00:00[Europe/Rome]')", "2020-06-01T00:00:00+02:00[Europe/Rome]"},
		{"duration('PT60S')", "duration('PT1M')", "PT1M"},
		{"point({x: 1, y: 2})", "point({x: 1.0, y: 2.0})", `{geometry: {type: "Point", coordinates: [1.0, 2.0], crs: {type: link, properties: {href: "https://spatialreference.org/ref/sr-org/7203/", code: 7203}}}}`},
		{"point({longitude: 1.5, latitude: 2, height: 3})", "point({longitude: 1.5, latitude: 2, height: 3})", `{geometry: {type: "Point", coordinates: [1.5, 2.0, 3.0], crs: {type: link, properties: {href: "https://spatialreference.org/ref/epsg/4979/", code: 4979}}}}`},
		{"[point({x: 1, y: 2})]", "[point({x: 1, y: 2})]", "[point({x: 1.0, y: 2.0, crs: 'cartesian'})]"},
	} {
		mustQuery(t, d, "MATCH (n:U) DELETE n")
		mustQuery(t, d, "CREATE (:U {a: "+test.first+"})")
		message, _ := violationOf(t, d, "CREATE (:U {a: "+test.second+"})", constraintBroken)
		if want := "Node(#) already exists with label `U` and property `a` = " + test.shown; message != want {
			t.Errorf("%s, %s\n got %s\nwant %s", test.first, test.second, message, want)
		}
	}
	for _, test := range [][2]string{
		{"0.0", "-0.0"}, {"0", "-0.0"}, {"1", "'1'"}, {"1", "true"}, {"9007199254740993", "9007199254740992.0"},
		{"0.0 / 0.0", "0.0 / 0.0"}, {"duration('P1D')", "duration('PT24H')"}, {"['a', 'b']", "['a, b']"}, {"[1, 2]", "[12]"},
		{"datetime('2020-01-01T00:00Z')", "datetime('2020-01-01T01:00+01:00')"},
	} {
		mustQuery(t, d, "MATCH (n:U) DELETE n")
		mustQuery(t, d, "CREATE (:U {a: "+test[0]+"}), (:U {a: "+test[1]+"})")
	}
}

func TestViolatedConstraints(t *testing.T) {
	d := openTestDB(t)
	for _, constraint := range []string{
		"FOR (n:Pair) REQUIRE (n.a, n.b) IS UNIQUE",
		"FOR ()-[r:R]-() REQUIRE r.a IS UNIQUE",
		"FOR (n:Key) REQUIRE (n.a, n.b) IS KEY",
		"FOR ()-[r:Must]-() REQUIRE r.a IS NOT NULL",
		"FOR (n:Typed) REQUIRE n.a IS :: INTEGER",
	} {
		mustQuery(t, d, "CREATE CONSTRAINT "+constraint)
	}
	mustQuery(t, d, "CREATE (:Pair {a: 1, b: 'x'})-[:R {a: 1}]->(:Pair {a: 'a|string:b', b: 'c'})")
	mustQuery(t, d, "CREATE (:Pair {a: 'a', b: 'b|string:c'}), (:Pair {a: 1}), (:Pair {a: 1})")
	for _, test := range []struct{ query, message, status, cause string }{
		{"CREATE (:Pair {b: 'x', a: 1})", "Node(#) already exists with label `Pair` and properties `a` = 1, `b` = 'x'", "22N79", "22N80"},
		{"CREATE ()-[:R {a: 1}]->()", "Relationship(#) already exists with type `R` and property `a` = 1", "22N79", "22N80"},
		{"CREATE (:Key {a: 1})", "Node(#) with label `Key` must have the properties (`a`, `b`)", "22N77", ""},
		{"CREATE ()-[:Must]->()", "Relationship(#) with type `Must` must have the property `a`", "22N77", ""},
		{"CREATE (:Typed {a: 'x'})", "Node(#) with label `Typed` required the property `a` to be of type `INTEGER`, but was of type `STRING`.", "22N78", ""},
	} {
		message, status := violationOf(t, d, test.query, constraintBroken)
		if message != test.message {
			t.Errorf("%s\n got %s\nwant %s", test.query, message, test.message)
		}
		if status == nil || status.Code != test.status || (status.Cause == nil) != (test.cause == "") || status.Cause != nil && status.Cause.Code != test.cause {
			t.Errorf("%s has the status %+v, want %s and the cause %q", test.query, status, test.status, test.cause)
		}
	}
}

func TestCreateConstraintOnDataThatBreaksIt(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE (:U {a: 1, `x y`: 0.0 / 0.0}), (:U {a: 1.0, `x y`: 0.0 / 0.0}), (:V)-[:R {a: 'x'}]->(:V)")
	for _, test := range []struct{ command, constraint, violation, name, cause string }{
		{"CREATE CONSTRAINT u FOR (n:U) REQUIRE n.a IS UNIQUE", "name='u', type='UNIQUENESS', schema=(:U {a})",
			"Both Node(#) and Node(#) have the label `U` and property `a` = 1", "u", "22N79"},
		{"CYPHER 25 CREATE CONSTRAINT u FOR (n:U) REQUIRE n.`x y` IS UNIQUE", "name='u', type='NODE PROPERTY UNIQUENESS', schema=(:U {x y}), graphTypeDependence='UNDESIGNATED'",
			"Both Node(#) and Node(#) have the label `U` and property `x y` = NaN", "u", "22N79"},
		{"CREATE CONSTRAINT u FOR (n:V) REQUIRE n.a IS NOT NULL", "type='NODE PROPERTY EXISTENCE', schema=(:V {a})",
			"Node(#) with label `V` must have the property `a`", "Constraint( type='NODE PROPERTY EXISTENCE', schema=(:V {a}), graphTypeDependence='INDEPENDENT' )", "22N77"},
		{"CREATE CONSTRAINT u FOR ()-[r:R]-() REQUIRE r.a IS :: INTEGER", "name='u', type='RELATIONSHIP PROPERTY TYPE', schema=()-[:R {a}]-(), propertyType=INTEGER",
			"Relationship(#) with type `R` required the property `a` to be of type `INTEGER`, but was of type `STRING`", "u", "22N78"},
	} {
		message, status := violationOf(t, d, test.command, "Neo.DatabaseError.Schema.ConstraintCreationFailed")
		want := "Unable to create Constraint( " + test.constraint + " ):\n" + test.violation + ". Note that only the first found violation is shown."
		// Which of the two equal values is shown does not matter.
		if message = strings.Replace(message, "`a` = 1.0", "`a` = 1", 1); message != want {
			t.Errorf("%s\n got %s\nwant %s", test.command, message, want)
		}
		if status == nil {
			t.Errorf("%s has no status", test.command)
		} else if status.Code != "50N11" || status.Message != "Unable to create '"+test.name+"'." || status.Cause == nil || status.Cause.Code != test.cause {
			t.Errorf("%s has the status %+v with the cause %+v", test.command, status, status.Cause)
		}
	}
}
