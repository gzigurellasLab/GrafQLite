package db

import "testing"

func TestProfileOfSchemaCommands(t *testing.T) {
	d := openTestDB(t)
	for _, test := range []struct{ query, operator, details string }{
		{"PROFILE CREATE INDEX i FOR (n:A) ON (n.a)", "CreateIndex", "RANGE INDEX i FOR (:A) ON (a)"},
		{"PROFILE CREATE INDEX i IF NOT EXISTS FOR (n:A) ON (n.a)", "CreateIndex", "RANGE INDEX i FOR (:A) ON (a)"},
		{"PROFILE DROP INDEX i", "DropIndex", "INDEX i"},
		{"CYPHER 25 PROFILE CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS UNIQUE", "CreateConstraint", "CONSTRAINT c FOR (n:A) REQUIRE (n.a) IS UNIQUE"},
		{"PROFILE DROP CONSTRAINT c", "DropConstraint", "CONSTRAINT c"},
	} {
		result, err := d.Query(test.query)
		if err != nil {
			t.Fatalf("%s: %v", test.query, err)
		}
		details, _ := result.Profile["args"].(map[string]any)
		if result.Profile["operatorType"] != test.operator || details["Details"] != test.details || result.Plan != nil {
			t.Errorf("%s: %v", test.query, result.Profile)
		}
	}
	if _, err := d.Query("PROFILE DROP INDEX i"); err == nil {
		t.Error("the command did not run")
	}
}
