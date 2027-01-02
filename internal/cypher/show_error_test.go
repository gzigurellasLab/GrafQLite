package cypher

import (
	"strings"
	"testing"
)

func TestShowCommandError(t *testing.T) {
	const (
		briefText   = "no longer allows the `BRIEF` and `VERBOSE` keywords,\nplease omit `BRIEF` and use `YIELD *` instead of `VERBOSE`."
		existsText  = "`SHOW CONSTRAINTS` no longer allows the `EXISTS` keyword, please use `EXIST` or `PROPERTY EXISTENCE` instead."
		clauses     = "'ORDER BY', 'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', 'MATCH', 'MERGE', 'NEXT', 'NODETACH', 'OFFSET', 'OPTIONAL', 'REMOVE', 'RETURN', 'SET', 'SHOW', 'SKIP', 'TERMINATE', 'UNION', 'UNWIND', 'USE', 'WHERE', 'WITH', 'YIELD' or <EOF>"
		first5      = "'ALIAS', 'ALIASES', 'ALL', 'BTREE', 'CONSTRAINT', 'CONSTRAINTS', 'DATABASE', 'DEFAULT DATABASE', 'HOME DATABASE', 'DATABASES', 'EXIST', 'EXISTENCE', 'EXISTS', 'FULLTEXT', 'FUNCTION', 'FUNCTIONS', 'BUILT IN', 'INDEX', 'INDEXES', 'KEY', 'LOOKUP', 'NODE', 'POINT', 'POPULATED', 'PRIVILEGE', 'PRIVILEGES', 'PROCEDURE', 'PROCEDURES', 'PROPERTY', 'RANGE', 'REL', 'RELATIONSHIP', 'ROLE', 'ROLES', 'SERVER', 'SERVERS', 'SETTING', 'SETTINGS', 'SUPPORTED', 'TEXT', 'TRANSACTION', 'TRANSACTIONS', 'UNIQUE', 'UNIQUENESS', 'USER', 'CURRENT USER', 'USERS' or 'VECTOR'"
		first25     = "'ALIAS', 'ALIASES', 'ALL', 'AUTH', 'CONSTRAINT', 'CONSTRAINTS', 'CURRENT', 'DATABASE', 'DEFAULT DATABASE', 'HOME DATABASE', 'DATABASES', 'EXIST', 'EXISTENCE', 'FULLTEXT', 'FUNCTION', 'FUNCTIONS', 'BUILT IN', 'INDEX', 'INDEXES', 'KEY', 'LOOKUP', 'NODE', 'POINT', 'POPULATED', 'PRIVILEGE', 'PRIVILEGES', 'PROCEDURE', 'PROCEDURES', 'PROPERTY', 'RANGE', 'REL', 'RELATIONSHIP', 'ROLE', 'ROLES', 'SERVER', 'SERVERS', 'SETTING', 'SETTINGS', 'SUPPORTED', 'TEXT', 'TRANSACTION', 'TRANSACTIONS', 'UNIQUE', 'UNIQUENESS', 'USER', 'USERS' or 'VECTOR'"
		constraints = "expected 'CONSTRAINT' or 'CONSTRAINTS'"
	)
	for _, test := range []struct{ query, at, want5, want25 string }{
		{"SHOW", "", "expected " + first5, "expected " + first25},
		{"SHOW FOO INDEXES", "FOO", "expected " + first5, "expected " + first25},
		{"SHOW BTREE INDEX", "BTREE", "Invalid index type b-tree, please omit the `BTREE` filter.", "expected " + first25},
		{"SHOW EXISTS CONSTRAINTS BRIEF", "EXISTS", existsText, "expected " + first25},
		{"SHOW NODE EXISTS CONSTRAINTS", "EXISTS", existsText, "expected 'EXIST', 'EXISTENCE', 'KEY', 'PROPERTY', 'UNIQUE' or 'UNIQUENESS'"},
		{"SHOW NODE INDEXES", "INDEXES", "expected 'EXIST', 'EXISTENCE', 'EXISTS', 'KEY', 'PROPERTY', 'UNIQUE' or 'UNIQUENESS'", "expected 'EXIST', 'EXISTENCE', 'KEY', 'PROPERTY', 'UNIQUE' or 'UNIQUENESS'"},
		{"SHOW REL FOO", "FOO", "expected 'EXIST', 'EXISTENCE', 'KEY', 'PROPERTY', 'UNIQUE' or 'UNIQUENESS'", "expected 'EXIST', 'EXISTENCE', 'KEY', 'PROPERTY', 'UNIQUE' or 'UNIQUENESS'"},
		{"SHOW NODE PROPERTY FOO", "FOO", "expected 'EXIST', 'EXISTENCE' or 'TYPE'", "expected 'EXIST', 'EXISTENCE', 'TYPE', 'UNIQUE' or 'UNIQUENESS'"},
		{"SHOW NODE KEY INDEXES", "INDEXES", constraints, constraints},
		{"SHOW UNIQUE INDEXES", "INDEXES", constraints, constraints},
		{"SHOW RANGE CONSTRAINTS", "CONSTRAINTS", "expected 'INDEX' or 'INDEXES'", "expected 'INDEX' or 'INDEXES'"},
		{"SHOW BUILT INDEXES", "INDEXES", "expected 'IN'", "expected 'IN'"},
		{"SHOW BUILT IN INDEXES", "INDEXES", "expected 'FUNCTION' or 'FUNCTIONS'", "expected 'FUNCTION' or 'FUNCTIONS'"},
		{"SHOW ALL FOO", "FOO", "expected 'CONSTRAINT', 'CONSTRAINTS', 'FUNCTION', 'FUNCTIONS', 'INDEX', 'INDEXES', 'PRIVILEGE', 'PRIVILEGES', 'ROLE' or 'ROLES'", "expected 'CONSTRAINT', "},
		{"SHOW INDEXES foo", "foo", "expected 'BRIEF', 'SHOW', 'TERMINATE', 'VERBOSE', 'WHERE', 'YIELD' or <EOF>", "expected " + clauses},
		{"SHOW RANGE INDEXES foo", "foo", "expected 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF>", "expected " + clauses},
		{"SHOW INDEXES BRIEF OUTPUT", "BRIEF", "`SHOW INDEXES` " + briefText, "expected " + clauses},
		{"SHOW BTREE INDEXES VERBOSE", "VERBOSE", "`SHOW INDEXES` " + briefText, ""},
		{"SHOW CONSTRAINTS VERBOSE", "VERBOSE", "`SHOW CONSTRAINTS` " + briefText, "expected " + clauses},
		{"SHOW INDEXES RETURN name", "RETURN", "expected 'BRIEF', ", ""},
		{"SHOW INDEXES RETURN name", "SHOW", "", "When combining `SHOW INDEXES` with other show and/or terminate commands, `YIELD` is mandatory."},
		{"SHOW FUNCTIONS foo", "foo", "expected 'EXECUTABLE', 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF>", "expected 'ORDER BY', 'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'EXECUTABLE', "},
		{"SHOW FUNCTIONS EXECUTABLE foo", "foo", "expected 'BY', 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF>", "expected 'BY', 'ORDER BY', "},
		{"SHOW PROCEDURES EXECUTABLE BY a foo", "foo", "expected 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF>", "expected " + clauses},
		{"SHOW SETTINGS 'a' foo", "foo", "expected an expression, ',', 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF>", "expected an expression, ',', 'ORDER BY', "},
		{"SHOW TRANSACTIONS a foo", "foo", "expected an expression, 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF>", "expected an expression, 'ORDER BY', "},
		{"SHOW INDEXES WHERE", "", "expected an expression", "expected an expression"},
		{"SHOW ROLES foo", "", "expected 'PRIVILEGE' or 'PRIVILEGES'", "expected 'PRIVILEGE' or 'PRIVILEGES'"},
	} {
		for version, want := range map[string]string{"5": test.want5, "25": test.want25} {
			if want == "" {
				continue
			}
			query := "CYPHER " + version + " " + test.query
			err := ShowCommandError(query, "")
			if err == nil {
				t.Errorf("%s: no error", query)
				continue
			}
			if text := strings.TrimPrefix(err.Error(), "cypher: "); !strings.HasPrefix(text, want) && !strings.HasPrefix(text, "Invalid input '"+test.at+"': "+want) {
				t.Errorf("%s:\n got %s\nwant %s", query, text, want)
			}
			offset := len(query)
			if test.at != "" {
				offset = strings.LastIndex(query, test.at)
			}
			if _, place := ErrorPlace(err, query); place["offset"] != int64(offset) {
				t.Errorf("%s: error at %d, want %d", query, place["offset"], offset)
			}
		}
	}
	// Commands without a known error, some of them our own.
	for _, query := range []string{"SHOW INDEXES", "SHOW FUNCTIONS EXECUTABLE BY CURRENT USER YIELD name", "SHOW ROLES", "SHOW FUNCTIONS EXECUTABLE BY someone", "SHOW TRANSACTIONS", "SHOW USER foo PRIVILEGES", "SHOW SUPPORTED PRIVILEGES", "RETURN 1", "SHOW 'a", "SHOW SETTINGS WHERE true"} {
		if err := ShowCommandError(query, ""); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}
