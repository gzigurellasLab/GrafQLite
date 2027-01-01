package cypher

import (
	"reflect"
	"strings"
	"testing"
)

// A list that is only known when the query runs is true if it has elements.
func TestListAsCondition(t *testing.T) {
	g := fixture(t)
	const values = "UNWIND [{list: [1], empty: [], yes: true, no: false}] AS m "
	for expression, want := range map[string]any{
		"NOT m.list":                               false,
		"NOT m.empty":                              true,
		"m.list AND m.yes":                         true,
		"m.yes AND m.empty":                        false,
		"m.empty AND m.missing":                    false,
		"m.list AND m.missing":                     nil,
		"m.no OR m.list":                           true,
		"m.empty OR m.no":                          false,
		"m.list OR m.missing":                      true,
		"m.list XOR m.no":                          true,
		"m.yes XOR m.list":                         false,
		"m.list AND m.empty":                       false,
		"CASE WHEN m.empty THEN 1 ELSE 2 END":      int64(2),
		"[x IN [1, 2] WHERE m.list]":               []any{int64(1), int64(2)},
		"EXISTS { WITH m WHERE m.empty RETURN 1 }": false,
		// Neo4j leaves out a literal that cannot change the result.
		"m.list AND true":  []any{int64(1)},
		"m.list XOR false": []any{int64(1)},
		"false XOR m.list": []any{int64(1)},
	} {
		if got := run(t, g, values+"RETURN "+expression+" AS a").Rows[0][0]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
	if rows := run(t, g, values+"WITH m WHERE m.list RETURN 1 AS a").Rows; len(rows) != 1 {
		t.Errorf("a list with an element gave %d rows, want 1", len(rows))
	}
	if rows := run(t, g, values+"WITH m WHERE m.empty RETURN 1 AS a").Rows; len(rows) != 0 {
		t.Errorf("an empty list gave %d rows, want none", len(rows))
	}
	if err := runErr(t, g, "UNWIND [{text: 'a'}] AS m RETURN NOT m.text"); !strings.Contains(err.Error(), "as a predicate") {
		t.Errorf("a text as condition: %v", err)
	}
}

// A map that is only known when the query runs is true, also without keys.
func TestMapAsCondition(t *testing.T) {
	g := fixture(t)
	for expression, want := range map[string]any{
		"NOT m.map":                    false,
		"NOT m.empty":                  false,
		"m.empty AND m.no":             false,
		"CASE WHEN m.map THEN 1 END":   int64(1),
		"size([x IN [1] WHERE m.map])": int64(1),
	} {
		query := "UNWIND [{map: {a: 1}, empty: {}, no: false}] AS m RETURN " + expression + " AS a"
		if got := run(t, g, query).Rows[0][0]; got != want {
			t.Errorf("%s = %v, want %v", expression, got, want)
		}
	}
	if err := runErr(t, g, "CREATE (n:Condition) WITH [n, 1] AS list RETURN NOT list[0]"); !strings.Contains(err.Error(), "as a predicate") {
		t.Errorf("a node as condition: %v", err)
	}
}
