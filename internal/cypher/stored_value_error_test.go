package cypher

import (
	"strings"
	"testing"
)

// The messages are those of Neo4j 2026.11. Where its messages show names of its
// own code, ours show the expression.
func TestErrorsOfWrittenValues(t *testing.T) {
	const (
		single  = "Property values can only be of primitive types or arrays thereof. Encountered: "
		mixed   = "Neo4j only supports a subset of Cypher types for storage as singleton or array properties. Please refer to section cypher/syntax/values of the manual for more details."
		nulls   = "Collections containing null values can not be stored in properties."
		nested  = "Collections containing collections can not be stored in properties."
		pointOf = "BOOLEAN, STRING, INTEGER, FLOAT, DATE, LOCAL TIME, ZONED TIME, LOCAL DATETIME, ZONED DATETIME, DURATION or POINT"
	)
	storable := func(value, typ string) string {
		return "Expected the value " + value + " to be of type " + pointOf + ", but was of type " + typ + "."
	}
	cannotStore := func(value string) string {
		return "Value " + value + " cannot be stored in properties."
	}
	null := func(kind, name, pattern string) (message, cause string) {
		return "Cannot merge the following " + kind + " because of null property value for '" + name + "': " + pattern,
			"The " + kind + " property `" + name + "` in '" + pattern + "' is invalid. 'MERGE' cannot be used with a graph element property value that is null."
	}
	type expected struct{ query, kind, message, code, cause string }
	tests := []expected{
		{"CREATE (n {p: {a: 1}})", "type", single + "Map{a -> Long(1)}.", "22N01", storable("Map{a -> Long(1)}", "MAP NOT NULL")},
		{"CREATE ()-[:T {p: {}}]->()", "type", single + "Map{}.", "22N01", storable("Map{}", "MAP NOT NULL")},
		{"CREATE (n) SET n.p = [{a: 1}, 1]", "type", single + "Map{a -> Long(1)}.", "22N01", storable("Map{a -> Long(1)}", "MAP NOT NULL")},
		{"CREATE (n) SET n = {p: {b: 1}}", "type", single + "Map{b -> Long(1)}.", "22N01", storable("Map{b -> Long(1)}", "MAP NOT NULL")},
		{"CREATE (n) SET n += {p: [1, 'a', null]}", "type", mixed, "22N39", cannotStore(`String("a")`)},
		{"MERGE (n {p: ['a', {b: 1}]})", "type", mixed, "22N39", cannotStore("Map{b -> Long(1)}")},
		{"MERGE (n:New) ON CREATE SET n.p = [localtime('10:00'), time('10:00Z')]", "type", mixed, "22N39", cannotStore("10:00:00Z")},
		{"UNWIND [1, [date('2020-01-01'), 1]] AS x CREATE (n {p: x})", "type", mixed, "22N39", cannotStore("Long(1)")},
		{"CREATE (n {p: ['a', null]})", "type", nulls, "22N39", cannotStore("['a', NULL]")},
		{"CREATE (n {p: [null, [1]]})", "type", nulls, "22N39", cannotStore("[NULL, [1]]")},
		{"FOREACH (x IN [1] | CREATE (n {p: [x, [2]]}))", "type", nested, "22N39", cannotStore("[1, [2]]")},

		{"CREATE (n) WITH n UNWIND [1, {}] AS x SET n = x", "type", "Expected a map, but it was: Long(1)", "22N01", "Expected the value 1 to be of type MAP, but was of type INTEGER NOT NULL."},
		{"CREATE (n) WITH n UNWIND [null, {}] AS x SET n += x", "type", "Expected a map, but it was: NO_VALUE", "22N01", "Expected the value NO_VALUE to be of type MAP, but was of type NULL."},
		{"UNWIND ['a', 1] AS x CREATE (n) SET n[x] = 1", "type", "Expected Long(1) to be a STRING", "22N01", "Expected the value 1 to be of type STRING, but was of type INTEGER NOT NULL."},
		{"UNWIND [1, null] AS x SET x.a = 1", "argument", "The expression `x` should have been a node or a relationship, but got Long(1)", "22N27", "Invalid input 'Long(1)' for `x`. Expected to be NODE or RELATIONSHIP."},
		{"UNWIND [1, null] AS x SET x += {}", "argument", "The expression `x` should have been a node or a relationship, but got Long(1)", "22N27", "Invalid input 'Long(1)' for `x`. Expected to be NODE or RELATIONSHIP."},
		{"UNWIND [1, null] AS x REMOVE x.a", "argument", "The expression `x` should have been a node or a relationship, but got Long(1)", "22N27", "Invalid input 'Long(1)' for `x`. Expected to be NODE or RELATIONSHIP."},
		{"UNWIND [1, null] AS x SET x:A", "type", "Expected Long(1) to be a NODE", "22N01", "Expected the value 1 to be of type NODE, but was of type INTEGER NOT NULL."},
	}
	for _, null3 := range [][4]string{
		{"MERGE (n:A {p: null})", "node", "p", "(:A {p: null})"},
		{"MERGE ({k: null})", "node", "k", "( {k: null})"},
		{"UNWIND [null] AS x MERGE (a:A&B {i: 1, k: x, l: x})", "node", "k", "(:A:B {k: null})"},
		{"MERGE (:A)-[r:T {p: null}]->()", "relationship", "p", "()-[:T {p: null}]->()"},
		{"MERGE (a:A)<-[r:T {k: null}]-(b)", "relationship", "k", "(b)-[:T {k: null}]->(a)"},
		{"UNWIND [null] AS x MERGE (a:A)-[r:T {j: 1, k: x}]-(:B)", "relationship", "k", "(a)-[:T {k: null}]->()"},
		{"UNWIND [null] AS x MERGE (a)-[:T {k: x}]->(b:A {k: x})", "node", "k", "(:A {k: null})"},
		{"CYPHER 5 MERGE (a {x: b.x})-[:R]->(b {x: 1})", "node", "x", "( {x: null})"},
	} {
		message, cause := null(null3[1], null3[2], null3[3])
		tests = append(tests, expected{null3[0], "semantic", message, "22N31", cause})
	}
	var explained []explainedError
	for _, test := range tests {
		query := test.query
		if !strings.HasPrefix(query, "CYPHER") {
			query = "CYPHER 25 " + query
		}
		explained = append(explained, explainedError{query, test.kind, test.message, "22G03", test.code + " " + test.cause})
	}
	testExplainedErrors(t, explained)
}
