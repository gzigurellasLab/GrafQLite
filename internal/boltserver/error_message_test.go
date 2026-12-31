package boltserver

import (
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
)

func TestErrorMessagesDoNotNameAPackage(t *testing.T) {
	address, _ := startServer(t)
	driver := newDriver(t, address)
	defer driver.Close()
	for query, want := range map[string]string{
		"MATCH (n) RETURN m": "Variable `m` not defined (line 1, column 18 (offset: 17))\n\"MATCH (n) RETURN m\"\n                  ^",
		"RETURN $x":          "Expected parameter(s): x",
		"RETURN 1/0":         "/ by zero",
		"RETURN [1][true]":   "Type mismatch: list index must be given as Integer, but was Boolean (line 1, column 12 (offset: 11))\n\"RETURN [1][true]\"\n            ^",
	} {
		if got := runForError(t, driver, "", query).Msg; got != want {
			t.Errorf("%s: message %q, want %q", query, got, want)
		}
	}
	for message, want := range map[string]string{
		"storage: file is locked":             "file is locked",
		"cypher: storage: file is locked":     "file is locked",
		"Expected: a value":                   "Expected: a value",
		"graph: node 7 not found, cypher: no": "node 7 not found, cypher: no",
	} {
		if got := errorcode.Message(message); got != want {
			t.Errorf("message %q, want %q", got, want)
		}
	}
}

func TestSyntaxErrorsShowTheQueryOfTheUser(t *testing.T) {
	address, _ := startServer(t)
	driver := newDriver(t, address)
	defer driver.Close()
	for query, want := range map[string]string{
		"RETURN 1 +": "Invalid input '': expected an expression (line 1, column 11 (offset: 10))\n\"RETURN 1 +\"\n           ^",
		// The server reads parts of these in queries of its own.
		"SHOW INDEXES YIELD name RETURN name +": "Invalid input '': expected an expression (line 1, column 38 (offset: 37))\n\"SHOW INDEXES YIELD name RETURN name +\"\n                                      ^",
		"SHOW TRANSACTIONS 'a' +":               "Invalid input '': expected an expression (line 1, column 24 (offset: 23))\n\"SHOW TRANSACTIONS 'a' +\"\n                        ^",
	} {
		if got := runForError(t, driver, "", query).Msg; got != want {
			t.Errorf("%s: message %q, want %q", query, got, want)
		}
	}
}
