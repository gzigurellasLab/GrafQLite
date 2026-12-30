package cypher

import (
	"strings"
	"testing"
)

// A second statement used to be ignored without an error.
func TestParseAcceptsOneStatement(t *testing.T) {
	const several = "Expected exactly one statement per query but got: "
	for query, want := range map[string]string{
		"RETURN 1 AS r;":                         "",
		"RETURN 1 AS r ; // comment":             "",
		"RETURN ';' AS `;`":                      "",
		"RETURN 1; RETURN 2":                     several + "2",
		"RETURN 1; RETURN 2; RETURN 3;":          several + "3",
		"CREATE (:A); MATCH (n) DETACH DELETE n": several + "2",
		"CALL db.labels(); CALL db.labels()":     several + "2",
		"EXPLAIN RETURN 1; RETURN 2":             several + "2",
		"RETURN 1;;":                             "Invalid input ';'",
		"RETURN 1; garbage":                      "expected",
		"CALL { RETURN 1 AS x; } RETURN x":       "Invalid input ';'",
		"RETURN 1 }":                             "Invalid input '}'",
		"RETURN 1 )":                             "Invalid input ')'",
		"RETURN 1 UNION RETURN 2 }":              "Invalid input '}'",
	} {
		_, err := Parse(query)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: got %v, want %q", query, err, want)
		}
	}
}
