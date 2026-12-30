package db

import (
	"path/filepath"
	"testing"
)

// operatorsOf returns the names of all operators in the plan of a query.
func operatorsOf(t *testing.T, d *DB, query string) map[string]bool {
	t.Helper()
	result, err := d.Query("EXPLAIN " + query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	found := map[string]bool{}
	var visit func(plan map[string]any)
	visit = func(plan map[string]any) {
		found[plan["operatorType"].(string)] = true
		children, _ := plan["children"].([]any)
		for _, child := range children {
			visit(child.(map[string]any))
		}
	}
	visit(result.Plan)
	return found
}

func TestQueriesSeekInTheIndexesOfConstraints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "constraints.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"CREATE CONSTRAINT person_id FOR (p:Person) REQUIRE p.id IS UNIQUE",
		"CREATE CONSTRAINT place_key FOR (p:Place) REQUIRE (p.x, p.y) IS NODE KEY",
		"CREATE CONSTRAINT visit_id FOR ()-[v:VISIT]-() REQUIRE v.id IS UNIQUE",
		"CREATE CONSTRAINT person_name FOR (p:Person) REQUIRE p.name IS :: STRING",
		"UNWIND range(1, 200) AS i CREATE (:Person {id: i, name: 'n' + i})-[:VISIT {id: i}]->(:Place {x: i, y: i})",
	} {
		mustQuery(t, d, query)
	}
	tests := []struct{ query, operator string }{
		{"MATCH (p:Person {id: 5}) RETURN count(*)", "NodeUniqueIndexSeek"},
		{"MATCH (p:Person) WHERE p.id = 5 RETURN count(*)", "NodeUniqueIndexSeek"},
		{"MATCH (p:Person) WHERE p.id > 199 RETURN count(*)", "NodeUniqueIndexSeekByRange"},
		{"MATCH (p:Place {x: 5, y: 5}) RETURN count(*)", "NodeUniqueIndexSeek"},
		{"MATCH (a)-[v:VISIT {id: 5}]->(b) RETURN count(*)", "DirectedRelationshipUniqueIndexSeek"},
		{"MATCH (a)-[v:VISIT]->(b) WHERE v.id > 199 RETURN count(*)", "DirectedRelationshipUniqueIndexSeekByRange"},
	}
	check := func(when string, want bool) {
		t.Helper()
		for _, test := range tests {
			if operators := operatorsOf(t, d, test.query); operators[test.operator] != want {
				t.Errorf("%s: %s: operators %v, %s is there: %v", when, test.query, operators, test.operator, !want)
			}
			if rows := rowsOf(t, d, test.query); len(rows) != 1 || rows[0][0] != int64(1) {
				t.Errorf("%s: %s: %v, want 1", when, test.query, rows)
			}
		}
	}
	check("created", true)
	if operators := operatorsOf(t, d, "MATCH (p:Person) WHERE p.name = 'n5' RETURN p"); operators["NodeUniqueIndexSeek"] {
		t.Error("a type constraint has an index")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	check("opened again", true)
	for _, name := range []string{"person_id", "place_key", "visit_id"} {
		mustQuery(t, d, "DROP CONSTRAINT "+name)
	}
	check("dropped", false)
}
