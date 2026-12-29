package cypher

import "testing"

func TestExecutionModeAfterTheCypherPrefix(t *testing.T) {
	for query, want := range map[string][2]bool{
		"CYPHER 5 EXPLAIN RETURN 1":                 {true, false},
		"CYPHER 5 PROFILE RETURN 1":                 {false, true},
		"CYPHER 5 runtime=slotted EXPLAIN RETURN 1": {true, false},
		"CYPHER EXPLAIN RETURN 1":                   {true, false},
		"EXPLAIN CYPHER 5 RETURN 1":                 {true, false},
	} {
		q, err := Parse(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if q.Explain != want[0] || q.Profile != want[1] {
			t.Errorf("%s: explain %v, profile %v", query, q.Explain, q.Profile)
		}
	}
	if q, err := Parse("CYPHER 5 EXPLAIN RETURN 1"); err == nil && q.CypherVersion != "5" {
		t.Errorf("version %q", q.CypherVersion)
	}
	if _, err := Parse("EXPLAIN CYPHER 5 PROFILE RETURN 1"); err == nil {
		t.Error("two execution modes were accepted")
	}
}
