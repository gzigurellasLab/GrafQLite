package db

import (
	"reflect"
	"testing"
)

// Tools look for the row with the name "Neo4j Kernel" and compare its version.
func TestComponentsNameTheVersionOfNeo4j(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	for version, want := range map[string][][]any{
		"5":  {{"Neo4j Kernel", []any{"5.26.31"}, "community"}},
		"25": {{"Neo4j Kernel", []any{"2026.11.0"}, "community"}, {"Cypher", []any{"5", "25"}, ""}},
	} {
		result, err := d.Query("CYPHER " + version + " CALL dbms.components()")
		if err != nil || !reflect.DeepEqual(result.Rows, want) {
			t.Errorf("Cypher %s: got %v, %v; want %v", version, result, err, want)
		}
	}
}
