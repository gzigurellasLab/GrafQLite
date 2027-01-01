package cypher

import (
	"strings"
	"testing"
)

// The errors are those of Neo4j 2026.11.
func TestParseAuthRuleCommand(t *testing.T) {
	for _, test := range [][2]string{
		{"CREATE AUTH RULE", "Invalid input '': expected a parameter or an identifier (line 1, column 17 (offset: 16))"},
		{"CREATE AUTH RULE 1", "Invalid input '1': expected a parameter or an identifier (line 1, column 18 (offset: 17))"},
		{"CREATE AUTH RULE a", "Invalid input '': expected 'SET' (line 1, column 19 (offset: 18))"},
		{"CREATE AUTH RULE a x", "Invalid input 'x': expected 'SET' (line 1, column 20 (offset: 19))"},
		{"CREATE AUTH RULE a IF", "Invalid input '': expected 'NOT EXISTS' (line 1, column 22 (offset: 21))"},
		{"CREATE AUTH RULE a IF NOT EXISTS", "Invalid input '': expected 'SET' (line 1, column 33 (offset: 32))"},
		{"CREATE AUTH RULE a SET", "Invalid input '': expected 'CONDITION' or 'ENABLED' (line 1, column 23 (offset: 22))"},
		{"CREATE AUTH RULE a SET x", "Invalid input 'x': expected 'CONDITION' or 'ENABLED' (line 1, column 24 (offset: 23))"},
		{"CREATE AUTH RULE a SET CONDITION", "Invalid input '': expected an expression (line 1, column 33 (offset: 32))"},
		{"CREATE AUTH RULE a SET CONDITION true x", "Invalid input 'x': expected an expression, 'SET' or <EOF> (line 1, column 39 (offset: 38))"},
		{"CREATE AUTH RULE a SET CONDITION true", ""},
		{"CREATE AUTH RULE $p SET CONDITION true", ""},
		{"CREATE AUTH RULE a SET CONDITION true SET", "Invalid input '': expected 'CONDITION' or 'ENABLED' (line 1, column 42 (offset: 41))"},
		{"CREATE AUTH RULE a SET CONDITION true SET ENABLED", "Invalid input '': expected 'FALSE' or 'TRUE' (line 1, column 50 (offset: 49))"},
		{"CREATE AUTH RULE a SET CONDITION true SET ENABLED x", "Invalid input 'x': expected 'FALSE' or 'TRUE' (line 1, column 51 (offset: 50))"},
		{"CREATE AUTH RULE a SET CONDITION true SET ENABLED true", ""},
		{"CREATE AUTH RULE a SET CONDITION true SET ENABLED true x", "Invalid input 'x': expected 'SET' or <EOF> (line 1, column 56 (offset: 55))"},
		{"CREATE AUTH RULE a SET CONDITION true SET ENABLED $p", "Invalid input '$': expected 'FALSE' or 'TRUE' (line 1, column 51 (offset: 50))"},
		{"CREATE AUTH RULE a SET CONDITION true SET CONDITION false", "Duplicate SET CONDITION clause (line 1, column 39 (offset: 38))"},
		{"CREATE AUTH RULE a SET CONDITION true SET ENABLED true SET ENABLED false", "Duplicate SET ENABLED clause (line 1, column 56 (offset: 55))"},
		{"CREATE AUTH RULE a SET ENABLED true", "Invalid input. 'SET CONDITION' needs to be specified."},
		{"CREATE AUTH RULE a SET ENABLED true SET CONDITION true", ""},
		{"CREATE AUTH RULE a ENABLED true", "Invalid input 'ENABLED': expected 'SET' (line 1, column 20 (offset: 19))"},
		{"CREATE OR REPLACE AUTH RULE a IF NOT EXISTS SET CONDITION true", "Failed to create the specified auth rule 'a': cannot have both `OR REPLACE` and `IF NOT EXISTS`. (line 1, column 1 (offset: 0))"},
		{"CREATE OR REPLACE AUTH RULE a SET CONDITION true", ""},
		{"CREATE OR REPLACE AUTH", "Invalid input '': expected 'RULE' (line 1, column 23 (offset: 22))"},
		{"CREATE AUTH RULE a SET CONDITION true;", ""},
		{"CREATE AUTH RULE a, b SET CONDITION true", "Invalid input ',': expected 'SET' (line 1, column 19 (offset: 18))"},
		{"CREATE AUTH RULE `a b` SET CONDITION 1 = $p", ""},
		{"CREATE AUTH RULE a SET CONDITION 1 +", "Invalid input '': expected an expression (line 1, column 37 (offset: 36))"},
		{"CREATE AUTH RULE a SET CONDITION $p", ""},
		{"CREATE AUTH RULE a SET CONDITION a.b = 1", ""},
		{"CREATE AUTH RULE a SET CONDITION 1", ""},
		{"CREATE AUTH RULE a SET CONDITION EXISTS { (a) }", ""},
		{"CREATE AUTH RULE a SET CONDITION date() > date.transaction('UTC')", ""},
		{"CREATE AUTH RULE a SET CONDITION date({timezone: 'UTC'}) > date()", ""},
		{"CREATE AUTH RULE a SET CONDITION count(*) > 1", ""},
		{"CREATE AUTH RULE a SET CONDITION 'SET ENABLED TRUE' = 'a' SET ENABLED false", ""},
		{"ALTER AUTH", "Invalid input '': expected 'RULE' (line 1, column 11 (offset: 10))"},
		{"ALTER AUTH RULE", "Invalid input '': expected a parameter or an identifier (line 1, column 16 (offset: 15))"},
		{"ALTER AUTH RULE a", "Invalid input '': expected 'SET' (line 1, column 18 (offset: 17))"},
		{"ALTER AUTH RULE a x", "Invalid input 'x': expected 'SET' (line 1, column 19 (offset: 18))"},
		{"ALTER AUTH RULE a IF", "Invalid input '': expected 'EXISTS' (line 1, column 21 (offset: 20))"},
		{"ALTER AUTH RULE a IF EXISTS", "Invalid input '': expected 'SET' (line 1, column 28 (offset: 27))"},
		{"ALTER AUTH RULE a IF NOT EXISTS SET ENABLED true", "Invalid input 'NOT': expected 'EXISTS' (line 1, column 22 (offset: 21))"},
		{"ALTER AUTH RULE a SET", "Invalid input '': expected 'CONDITION' or 'ENABLED' (line 1, column 22 (offset: 21))"},
		{"ALTER AUTH RULE a SET x", "Invalid input 'x': expected 'CONDITION' or 'ENABLED' (line 1, column 23 (offset: 22))"},
		{"ALTER AUTH RULE a SET CONDITION", "Invalid input '': expected an expression (line 1, column 32 (offset: 31))"},
		{"ALTER AUTH RULE a SET CONDITION true", ""},
		{"ALTER AUTH RULE a SET CONDITION true x", "Invalid input 'x': expected an expression, 'SET' or <EOF> (line 1, column 38 (offset: 37))"},
		{"ALTER AUTH RULE a SET CONDITION true SET ENABLED false", ""},
		{"ALTER AUTH RULE a SET ENABLED false SET CONDITION true", ""},
		{"ALTER AUTH RULE a SET ENABLED false SET", "Invalid input '': expected 'CONDITION' or 'ENABLED' (line 1, column 40 (offset: 39))"},
		{"ALTER AUTH RULE a SET ENABLED false", ""},
		{"ALTER AUTH RULE a SET ENABLED false x", "Invalid input 'x': expected 'SET' or <EOF> (line 1, column 37 (offset: 36))"},
		{"ALTER AUTH RULE a SET ENABLED 1", "Invalid input '1': expected 'FALSE' or 'TRUE' (line 1, column 31 (offset: 30))"},
		{"ALTER AUTH RULE a SET ENABLED false SET ENABLED true", "Duplicate SET ENABLED clause (line 1, column 37 (offset: 36))"},
		{"ALTER AUTH RULE $p SET ENABLED false", ""},
		{"ALTER AUTH RULES a SET ENABLED true", "Invalid input 'RULES': expected 'RULE' (line 1, column 12 (offset: 11))"},
		{"DROP AUTH", "Invalid input '': expected 'RULE' (line 1, column 10 (offset: 9))"},
		{"DROP AUTH RULE", "Invalid input '': expected a parameter or an identifier (line 1, column 15 (offset: 14))"},
		{"DROP AUTH RULE 1", "Invalid input '1': expected a parameter or an identifier (line 1, column 16 (offset: 15))"},
		{"DROP AUTH RULE a", ""},
		{"DROP AUTH RULE $p", ""},
		{"DROP AUTH RULE a x", "Invalid input 'x': expected 'IF EXISTS' or <EOF> (line 1, column 18 (offset: 17))"},
		{"DROP AUTH RULE a IF", "Invalid input '': expected 'EXISTS' (line 1, column 20 (offset: 19))"},
		{"DROP AUTH RULE a IF EXISTS", ""},
		{"DROP AUTH RULE a IF EXISTS x", "Invalid input 'x': expected <EOF> (line 1, column 28 (offset: 27))"},
		{"DROP AUTH RULE a IF NOT EXISTS", "Invalid input 'NOT': expected 'EXISTS' (line 1, column 21 (offset: 20))"},
		{"DROP AUTH RULE a, b", "Invalid input ',': expected 'IF EXISTS' or <EOF> (line 1, column 17 (offset: 16))"},
		{"RENAME AUTH", "Invalid input '': expected 'RULE' (line 1, column 12 (offset: 11))"},
		{"RENAME AUTH RULE", "Invalid input '': expected a parameter or an identifier (line 1, column 17 (offset: 16))"},
		{"RENAME AUTH RULE a", "Invalid input '': expected 'IF EXISTS' or 'TO' (line 1, column 19 (offset: 18))"},
		{"RENAME AUTH RULE a x", "Invalid input 'x': expected 'IF EXISTS' or 'TO' (line 1, column 20 (offset: 19))"},
		{"RENAME AUTH RULE a IF", "Invalid input '': expected 'EXISTS' (line 1, column 22 (offset: 21))"},
		{"RENAME AUTH RULE a IF EXISTS", "Invalid input '': expected 'TO' (line 1, column 29 (offset: 28))"},
		{"RENAME AUTH RULE a IF EXISTS TO b", ""},
		{"RENAME AUTH RULE a TO", "Invalid input '': expected a parameter or an identifier (line 1, column 22 (offset: 21))"},
		{"RENAME AUTH RULE a TO b", ""},
		{"RENAME AUTH RULE a TO b x", "Invalid input 'x': expected <EOF> (line 1, column 25 (offset: 24))"},
		{"RENAME AUTH RULE $a TO $b", ""},
		{"RENAME AUTH RULE a TO 1", "Invalid input '1': expected a parameter or an identifier (line 1, column 23 (offset: 22))"},
	} {
		command, err := ParseAuthRuleCommand(test[0])
		got := ""
		if err != nil {
			place, _ := ErrorPlace(err, test[0])
			got = strings.TrimPrefix(err.Error(), "cypher: ") + place
			got, _, _ = strings.Cut(got, "\n")
		} else if command == nil {
			got = "not a command on auth rules"
		}
		if got != test[1] {
			t.Errorf("%s:\n got %s\nwant %s", test[0], got, test[1])
		}
	}
	command, err := ParseAuthRuleCommand("alter auth rule `a b` if exists set enabled false set condition 'SET ENABLED true' = $x  ;")
	if err != nil || command.Verb != "ALTER" || command.Name.text != "a b" || !command.Conditional || *command.Enabled || command.Condition != "'SET ENABLED true' = $x" {
		t.Errorf("got %+v, %v", command, err)
	}
	for _, query := range []string{"CREATE (auth {rule: 1})", "CREATE AUTH = (a)", "ALTER USER auth SET PASSWORD 'x'", "DROP ROLE auth"} {
		if command, err := ParseAuthRuleCommand(query); command != nil || err != nil {
			t.Errorf("%s: %v, %v", query, command, err)
		}
	}
}
