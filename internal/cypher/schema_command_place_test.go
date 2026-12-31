package cypher

import (
	"strings"
	"testing"
)

// The places are those that Neo4j 5.26 and 2026.x report.
func TestErrorsOfSchemaCommandsNameTheirPlace(t *testing.T) {
	for _, tc := range []struct{ version, query, at, message string }{
		{"5", "CREATE INDEX i FOR (n:A) ON (n.a, m.b)", "m.b)", "Variable `m` not defined"},
		{"5", "CREATE TEXT INDEX i FOR (n:A) ON (n.a, n.b)", "n.b)", "Only single property text indexes are supported"},
		{"5", "CREATE BTREE INDEX i FOR (n:A) ON (n.a)", "BTREE", "Invalid index type b-tree"},
		{"5", "CREATE INDEX ON :A(b)", "ON :A", "Invalid create index syntax"},
		{"5", "DROP INDEX ON :A(b)", "ON :A", "Indexes cannot be dropped by schema"},
		{"5", "CREATE OR REPLACE INDEX i FOR (n:A) ON (n.a)", "CREATE", "`OR REPLACE` cannot be used"},
		{"5", "CREATE LOOKUP INDEX i FOR (n) ON EACH type(n)", "CREATE", "Function 'type' is not allowed"},
		{"5", "CREATE LOOKUP INDEX i FOR (n) ON EACH labels(m)", "m)", "Variable `m` not defined"},
		{"5", "CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {a: 1}", "CREATE", "Invalid option provided"},
		{"25", "CREATE INDEX i FOR (n:A) ON (n.a) OPTIONS {a: 1}", "OPTIONS", "Invalid input 'a' for 'OPTIONS'"},
		{"5", "CREATE CONSTRAINT c FOR (n:A) REQUIRE (n.a, n.b) IS NOT NULL", ".b)", "does not allow multiple properties"},
		{"5", "CREATE CONSTRAINT c FOR ()-[r:A]-() REQUIRE r.a IS NODE KEY", "()-[r", "'IS NODE KEY' does not allow relationship patterns"},
		{"5", "CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS :: MAP", "MAP", "Invalid property type `MAP`"},
		{"5", "CREATE CONSTRAINT c ON (n:A) ASSERT n.a IS UNIQUE", "ON (n", "ON and ASSERT should not be used"},
		{"5", "CREATE CONSTRAINT c FOR (n:A) ASSERT n.a IS UNIQUE", "ASSERT", "FOR should not be used in combination with ASSERT"},
		{"5", "DROP CONSTRAINT ON (n:A) ASSERT n.a IS UNIQUE", "CONSTRAINT", "Uniqueness constraints cannot be dropped by schema"},
	} {
		query := "CYPHER " + tc.version + " " + tc.query
		q, err := Parse(query)
		if err == nil {
			err = AnalyzeQuery(q)
		}
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s: error %v, want %q", query, err, tc.message)
			continue
		}
		if _, place := ErrorPlace(err, query); place["offset"] != int64(strings.Index(query, tc.at)) {
			t.Errorf("%s: place %v, want that of %q", query, place, tc.at)
		}
	}
}
