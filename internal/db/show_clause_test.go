package db

import (
	"fmt"
	"strings"
	"testing"
)

func TestShowCommandAsAClause(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE INDEX first FOR (n:A) ON (n.k)")
	mustQuery(t, d, "CREATE INDEX second FOR (n:B) ON (n.k)")
	mustQuery(t, d, "CREATE CONSTRAINT only FOR (n:C) REQUIRE n.k IS UNIQUE")
	for _, test := range []struct{ query, want string }{
		{"UNWIND ['abs', 'acos'] AS x SHOW FUNCTIONS YIELD name WHERE name = x RETURN x, name", "[[abs abs] [acos acos]]"},
		{"UNWIND [1, 2] AS x SHOW RANGE INDEXES YIELD name AS n ORDER BY n, x LIMIT 3 RETURN x, n", "[[1 first] [2 first] [1 only]]"},
		{"UNWIND [1, 2] AS x SHOW INDEXES YIELD name ORDER BY name DESC, x SKIP 1 LIMIT 1 RETURN x, name", "[[2 second]]"},
		{"WITH 1 AS x SHOW CONSTRAINTS YIELD name, type SHOW FUNCTIONS YIELD name AS f WHERE f = 'abs' RETURN x, name, f", "[[1 only abs]]"},
		{"WITH 1 AS x SHOW FUNCTIONS YIELD name, name WHERE name = 'abs' RETURN name", "[[abs]]"},
		{"WITH 1 AS x SHOW FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name WHERE name = 'abs' RETURN name", "[[abs]]"},
		{"CALL () { SHOW INDEXES YIELD name WHERE name = 'first' RETURN name } RETURN name", "[[first]]"},
		{"WITH 'first' AS x CALL (x) { SHOW INDEXES YIELD name WHERE name = x RETURN count(*) AS c } RETURN c", "[[1]]"},
		{"RETURN COLLECT { SHOW RANGE INDEXES YIELD name ORDER BY name RETURN name } AS x", "[[[first only second]]]"},
		{"RETURN EXISTS { SHOW INDEXES YIELD name WHERE name = 'first' RETURN name } AS x", "[[true]]"},
		{"RETURN COUNT { SHOW RANGE INDEXES YIELD name WHERE name <> 'first' } AS x", "[[2]]"},
		{"CALL () { SHOW CONSTRAINTS } RETURN name", "[[only]]"},
		{"WITH 1 AS x SHOW CONSTRAINTS YIELD * RETURN x, name", "[[1 only]]"},
		{"CALL () { SHOW INDEXES WHERE name = 'first' } RETURN labelsOrTypes", "[[[A]]]"},
		{"RETURN 1 AS x NEXT SHOW INDEXES YIELD name WHERE name = 'first' RETURN x, name", "[[1 first]]"},
		{"WITH 1 AS x SHOW CONSTRAINTS YIELD name CREATE (n:Copy {name: name}) RETURN n.name", "[[only]]"},
	} {
		result, err := d.Query("CYPHER 25 " + test.query)
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
			continue
		}
		if got := fmt.Sprint(result.Rows); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
}

func TestShowCommandAsAWrongClause(t *testing.T) {
	d := openTestDB(t)
	const conclusion = "Query cannot conclude with YIELD (must be a RETURN clause, a FINISH clause, an update clause, a unit subquery call, or a procedure call with no YIELD)."
	for _, test := range []struct{ query, want string }{
		{"WITH 1 AS x SHOW FUNCTIONS RETURN x", "When combining `SHOW FUNCTIONS` with other show and/or terminate commands, `YIELD` is mandatory."},
		{"WITH 1 AS x SHOW RANGE INDEXES WHERE true RETURN x", "When combining `SHOW INDEXES` with other show and/or terminate commands, `YIELD` is mandatory."},
		{"WITH 1 AS x SHOW FUNCTIONS YIELD foo RETURN foo", "Trying to YIELD non-existing column: `foo`"},
		{"WITH 1 AS x SHOW FUNCTIONS YIELD name AS x RETURN x", "Variable `x` already declared"},
		{"WITH 1 AS x SHOW FUNCTIONS YIELD name WHERE category = 'x' RETURN x", "Variable `category` not defined"},
		{"WITH 1 AS x SHOW FUNCTIONS YIELD name", conclusion},
		{"WITH 1 AS x SHOW FUNCTIONS YIELD name LIMIT 1", conclusion},
		{"FOREACH (x IN [1] | SHOW FUNCTIONS YIELD name)", "Invalid use of SHOW FUNCTIONS inside FOREACH"},
		{"RETURN COLLECT { SHOW FUNCTIONS } AS x", "A Collect Expression must end with a single return column."},
	} {
		_, err := d.Query("CYPHER 25 " + test.query)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %v, want %s", test.query, err, test.want)
		}
	}
}

func TestCombinedShowCommands(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE INDEX first FOR (n:A) ON (n.k)")
	mustQuery(t, d, "CREATE CONSTRAINT only FOR (n:C) REQUIRE n.k IS UNIQUE")
	for _, test := range []struct{ query, want string }{
		{"SHOW RANGE INDEXES YIELD name AS i SHOW CONSTRAINTS YIELD name AS c RETURN i, c ORDER BY i", "[[first only] [only only]]"},
		{"SHOW RANGE INDEXES YIELD name ORDER BY name LIMIT 1 MATCH (n) RETURN name", "[]"},
		{"SHOW RANGE INDEXES YIELD name FILTER name = 'first' RETURN name", "[[first]]"},
		{"SHOW RANGE INDEXES YIELD name RETURN name ORDER BY name NEXT RETURN collect(name) AS all", "[[[first only]]]"},
		{"SHOW CONSTRAINTS YIELD name RETURN name UNION ALL SHOW RANGE INDEXES YIELD name WHERE name = 'first' RETURN name", "[[only] [first]]"},
		{"SHOW CONSTRAINTS YIELD name RETURN name UNION RETURN 'x' AS name", "[[only] [x]]"},
		{"SHOW CONSTRAINTS YIELD name CREATE (n:Copy {name: name}) RETURN n.name", "[[only]]"},
	} {
		result, err := d.Query("CYPHER 25 " + test.query)
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
			continue
		}
		if got := fmt.Sprint(result.Rows); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
	const unfinished = "When combining show and/or terminate commands, `RETURN` isn't optional."
	if _, err := d.Query("CYPHER 25 SHOW CONSTRAINTS YIELD name SHOW FUNCTIONS YIELD name AS f"); err == nil || !strings.Contains(err.Error(), unfinished) {
		t.Errorf("without RETURN: %v", err)
	}
}
