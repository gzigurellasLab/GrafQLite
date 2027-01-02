package boltserver

import (
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// A wrong SHOW command is a syntax error, wherever the command executes.
func TestErrorsOfWrongShowCommands(t *testing.T) {
	driver := administrator(t)
	for query, want := range map[string]string{
		"SHOW INDEXES foo":                         "Invalid input 'foo': expected 'BRIEF', 'SHOW', 'TERMINATE', 'VERBOSE', 'WHERE', 'YIELD' or <EOF> (line 1, column 14 (offset: 13))",
		"CYPHER 5 USE neo4j SHOW INDEXES foo":      "Invalid input 'foo': expected 'BRIEF', 'SHOW', 'TERMINATE', 'VERBOSE', 'WHERE', 'YIELD' or <EOF> (line 1, column 33 (offset: 32))",
		"SHOW FOO CONSTRAINTS":                     "Invalid input 'FOO': expected 'ALIAS', ",
		"SHOW FUNCTIONS foo":                       "Invalid input 'foo': expected 'EXECUTABLE', 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF> (line 1, column 16 (offset: 15))",
		"SHOW SETTINGS 'a' foo":                    "Invalid input 'foo': expected an expression, ',', 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF> (line 1, column 19 (offset: 18))",
		"SHOW BTREE INDEXES":                       "Invalid index type b-tree, please omit the `BTREE` filter. (line 1, column 6 (offset: 5))",
		"SHOW CURRENT":                             "Invalid input '': expected 'USER' (line 1, column 13 (offset: 12))",
		"CYPHER 25 SHOW CURRENT x":                 "Invalid input 'x': expected 'GRAPH TYPE' or 'USER' (line 1, column 24 (offset: 23))",
		"SHOW USER DEFINED":                        "Invalid input '': expected ',', 'FUNCTION', 'FUNCTIONS', 'PRIVILEGE' or 'PRIVILEGES' (line 1, column 18 (offset: 17))",
		"SHOW USERS YIELD":                         "Invalid input '': expected a variable name, '*', ',', 'PRIVILEGE' or 'PRIVILEGES' (line 1, column 17 (offset: 16))",
		"SHOW FUNCTIONS EXECUTABLE BY $p":          "Invalid input '$': expected an identifier or 'CURRENT USER' (line 1, column 30 (offset: 29))",
		"SHOW PROCEDURES EXECUTABLE BY 1":          "Invalid input '1': expected an identifier or 'CURRENT USER' (line 1, column 31 (offset: 30))",
		"SHOW INDEXES YIELD":                       "Invalid input '': expected a variable name or '*' (line 1, column 19 (offset: 18))",
		"SHOW INDEXES YIELD name,":                 "Invalid input '': expected an identifier (line 1, column 25 (offset: 24))",
		"CYPHER 25 SHOW INDEXES YIELD name AS":     "Invalid input '': expected a variable name (line 1, column 37 (offset: 36))",
		"SHOW INDEXES YIELD name.x":                "Invalid input '.': expected ',', 'AS', 'ORDER BY', 'LIMIT', 'OFFSET', 'RETURN', 'SKIP', 'WHERE' or <EOF> (line 1, column 24 (offset: 23))",
		"SHOW INDEXES YIELD name AS a b":           "Invalid input 'b': expected ',', 'ORDER BY', 'LIMIT', 'OFFSET', 'RETURN', 'SKIP', 'WHERE' or <EOF> (line 1, column 30 (offset: 29))",
		"SHOW INDEXES YIELD *, name":               "Invalid input ',': expected 'ORDER BY', 'LIMIT', 'OFFSET', 'RETURN', 'SKIP', 'WHERE' or <EOF> (line 1, column 21 (offset: 20))",
		"CYPHER 25 SHOW INDEXES YIELD name x":      "Invalid input 'x': expected ',', 'AS', 'ORDER BY', 'CALL', 'CREATE', 'LOAD CSV', 'DELETE', 'DETACH', 'FILTER', 'FINISH', 'FOR', 'FOREACH', 'INSERT', 'LET', 'LIMIT', ",
		"CYPHER 25 SHOW INDEXES YIELD name RETURN": "Invalid input '': expected an expression, '*', 'ALL' or 'DISTINCT' (line 1, column 41 (offset: 40))",
		"SHOW INDEXES YIELD name AS a, type AS a":  "Multiple result columns with the same name are not supported (line 1, column 39 (offset: 38))",
		"SHOW FUNCTIONS YIELD x":                   "Trying to YIELD non-existing column: `x` (line 1, column 22 (offset: 21))",
		"SHOW DATABASES YIELD name, nope":          "Trying to YIELD non-existing column: `nope` (line 1, column 28 (offset: 27))",
		"SHOW USERS YIELD nope":                    "Variable `nope` not defined (line 1, column 18 (offset: 17))",
		"SHOW USERS YIELD user WHERE nope = 1":     "Variable `nope` not defined (line 1, column 29 (offset: 28))",
		"SHOW INDEXES YIELD name ORDER BY nope":    "Variable `nope` not defined (line 1, column 34 (offset: 33))",
		"SHOW INDEXES WHERE nope = 1":              "Variable `nope` not defined (line 1, column 20 (offset: 19))",
		"SHOW USERS WHERE nope = 1; ":              "Variable `nope` not defined (line 1, column 18 (offset: 17))",
		"SHOW DATABASES YIELD nope":                "Trying to YIELD non-existing column: `nope` (line 1, column 22 (offset: 21))",
		"SHOW INDEXES YIELD * RETURN *, nope":      "Variable `nope` not defined (line 1, column 32 (offset: 31))",
		"SHOW":                                     "Invalid input '': expected 'ALIAS', ",
	} {
		for _, database := range []string{"neo4j", "system"} {
			if database == "system" && !strings.HasPrefix(query, "SHOW FUNCTIONS") {
				continue
			}
			_, err := collectRows(driver, database, query)
			failure, ok := err.(*neo4j.Neo4jError)
			if !ok || failure.Code != "Neo.ClientError.Statement.SyntaxError" || !strings.HasPrefix(failure.Msg, want) {
				t.Errorf("%s on %s: %v\nwant a syntax error: %s", query, database, err, want)
			}
		}
	}
}
