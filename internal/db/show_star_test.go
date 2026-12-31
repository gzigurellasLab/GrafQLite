package db

import (
	"slices"
	"testing"
)

// The columns of the SHOW commands before RETURN * come last, as YIELD names
// them. Others are in alphabetical order.
func TestShowColumnsOfReturnStar(t *testing.T) {
	d := openTestDB(t)
	for query, want := range map[string][]string{
		"UNWIND [1] AS z UNWIND [2] AS b SHOW FUNCTIONS YIELD name, category AS a RETURN * LIMIT 1":               {"b", "z", "name", "a"},
		"UNWIND [1] AS z SHOW FUNCTIONS YIELD name, category ORDER BY name LIMIT 1 RETURN *":                      {"z", "name", "category"},
		"SHOW FUNCTIONS YIELD name, category SHOW PROCEDURES YIELD mode, admin RETURN DISTINCT *, 1 AS b LIMIT 1": {"name", "category", "mode", "admin", "b"},
		"CALL { SHOW FUNCTIONS } RETURN *":                                            {"category", "description", "name"},
		"CALL { SHOW FUNCTIONS WHERE name = 'abs' } RETURN *":                         {"category", "description", "name"},
		"UNWIND [1] AS z SHOW FUNCTIONS YIELD name, category WITH * LIMIT 1 RETURN *": {"category", "name", "z"},
	} {
		result, err := d.Query("CYPHER 25 " + query)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(result.Columns, want) {
			t.Errorf("%s: got %v, want %v", query, result.Columns, want)
		}
	}
}
