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
		"SHOW INDEXES foo":                    "Invalid input 'foo': expected 'BRIEF', 'SHOW', 'TERMINATE', 'VERBOSE', 'WHERE', 'YIELD' or <EOF> (line 1, column 14 (offset: 13))",
		"CYPHER 5 USE neo4j SHOW INDEXES foo": "Invalid input 'foo': expected 'BRIEF', 'SHOW', 'TERMINATE', 'VERBOSE', 'WHERE', 'YIELD' or <EOF> (line 1, column 33 (offset: 32))",
		"SHOW FOO CONSTRAINTS":                "Invalid input 'FOO': expected 'ALIAS', ",
		"SHOW FUNCTIONS foo":                  "Invalid input 'foo': expected 'EXECUTABLE', 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF> (line 1, column 16 (offset: 15))",
		"SHOW SETTINGS 'a' foo":               "Invalid input 'foo': expected an expression, ',', 'SHOW', 'TERMINATE', 'WHERE', 'YIELD' or <EOF> (line 1, column 19 (offset: 18))",
		"SHOW BTREE INDEXES":                  "Invalid index type b-tree, please omit the `BTREE` filter. (line 1, column 6 (offset: 5))",
		"SHOW":                                "Invalid input '': expected 'ALIAS', ",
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
