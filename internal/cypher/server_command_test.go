package cypher

import (
	"errors"
	"strings"
	"testing"
)

func TestErrorsOfServerCommands(t *testing.T) {
	for query, want := range map[string]string{
		"ENABLE SERVER a":                           "Invalid input 'a': expected a parameter or a string (line 1, column 15 (offset: 14))",
		"ENABLE SERVERS 'a'":                        "Invalid input 'SERVERS': expected 'SERVER' (line 1, column 8 (offset: 7))",
		"ENABLE SERVER 'a' 'b'":                     "Invalid input ''b'': expected 'OPTIONS' or <EOF> (line 1, column 19 (offset: 18))",
		"ENABLE SERVER 'a' OPTIONS [1]":             "Invalid input '[': expected a parameter or '{' (line 1, column 27 (offset: 26))",
		"ENABLE SERVER 'a' OPTIONS {a: 1} x":        "Invalid input 'x': expected <EOF> (line 1, column 34 (offset: 33))",
		"ALTER SERVER 'a'":                          "Invalid input '': expected 'SET' (line 1, column 17 (offset: 16))",
		"ALTER SERVER 'a' SET OPTION {a: 1}":        "Invalid input 'OPTION': expected 'OPTIONS' (line 1, column 22 (offset: 21))",
		"RENAME SERVER 'a' 'b'":                     "Invalid input ''b'': expected 'TO' (line 1, column 19 (offset: 18))",
		"RENAME SERVER 'a' TO 'b' 'c'":              "Invalid input ''c'': expected <EOF> (line 1, column 26 (offset: 25))",
		"DROP SERVER 'a' IF EXISTS":                 "Invalid input 'IF': expected <EOF> (line 1, column 17 (offset: 16))",
		"DEALLOCATE DATABASES FROM SERVERS 'a' 'b'": "Invalid input ''b'': expected ',' or <EOF> (line 1, column 39 (offset: 38))",
		"DEALLOCATE DATABASES FROM SERVERS 'a',":    "Invalid input '': expected a parameter or a string (line 1, column 39 (offset: 38))",
		"DEALLOCATE DATABASES FROM 'a'":             "Invalid input ''a'': expected 'SERVER' or 'SERVERS' (line 1, column 27 (offset: 26))",
		"DEALLOCATE SERVER 'a'":                     "Invalid input 'SERVER': expected 'DATABASE' or 'DATABASES' (line 1, column 12 (offset: 11))",
		"REALLOCATE DATABASE a":                     "Invalid input 'a': expected <EOF> (line 1, column 21 (offset: 20))",
		"DRYRUN ENABLE SERVER 'a'":                  "Invalid input 'ENABLE': expected 'DEALLOCATE' or 'REALLOCATE' (line 1, column 8 (offset: 7))",
	} {
		_, err := ParseServerCommand(query)
		if !errors.As(err, new(*SyntaxError)) {
			t.Errorf("%s: %v", query, err)
			continue
		}
		place, _ := ErrorPlace(err, query)
		place, _, _ = strings.Cut(place, "\n")
		if got := strings.TrimPrefix(err.Error(), "cypher: ") + place; got != want {
			t.Errorf("%s:\n got %q\nwant %q", query, got, want)
		}
	}
	for _, query := range []string{"CREATE server = (a)-[:R]->(b)", "CREATE (server)", "DROP ROLE server", "ALTER USER server SET PASSWORD 'a'", "MATCH (enable) RETURN enable", ""} {
		if command, err := ParseServerCommand(query); command != nil || err != nil {
			t.Errorf("%s: %v, %v", query, command, err)
		}
	}
}
