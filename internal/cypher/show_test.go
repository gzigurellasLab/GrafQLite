package cypher

import "testing"

func TestCanonicalShowCommand(t *testing.T) {
	for command, want := range map[string]string{
		"SHOW INDEXES":                             "SHOW INDEXES",
		" show  all\nindex ;":                      "SHOW INDEXES ;",
		"SHOW ALL FUNCTION YIELD name":             "SHOW FUNCTIONS YIELD name",
		"SHOW BUILT  IN FUNCTION YIELD *":          "SHOW BUILT IN FUNCTIONS YIELD *",
		"SHOW FUNCTION WHERE name = 'a'":           "SHOW FUNCTIONS YIELD `name`, `category`, `description` WHERE (name = 'a'\n)",
		"SHOW INDEX WHERE name = 'a';":             "SHOW INDEXES YIELD " + quotedNames(ShowDefaultColumns("INDEXES", "5")) + " WHERE (name = 'a'\n)",
		"SHOW FUNCTION EXECUTABLE BY yield":        "SHOW FUNCTIONS EXECUTABLE BY yield",
		"SHOW PROCEDURE EXECUTABLE BY bob YIELD *": "SHOW PROCEDURES EXECUTABLE BY bob YIELD *",
		"SHOW TRANSACTION 'yield' YIELD username":  "SHOW TRANSACTIONS 'yield' YIELD username",
		"SHOW SETTING ['a', 'b'] YIELD name":       "SHOW SETTINGS ['a', 'b'] YIELD name",
		"SHOW NODE KEY CONSTRAINT":                 "SHOW NODE KEY CONSTRAINTS",
		"SHOW USER index PRIVILEGES YIELD *":       "SHOW USER index PRIVILEGES YIELD *",
		"SHOW USERS WHERE user = 'index'":          "SHOW USERS WHERE user = 'index'",
		"MATCH (n) RETURN n":                       "MATCH (n) RETURN n",
	} {
		if got := CanonicalShowCommand(command, "5"); got != want {
			t.Errorf("%s: got %q, want %q", command, got, want)
		}
	}
}
