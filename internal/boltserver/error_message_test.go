package boltserver

import "testing"

func TestErrorMessagesDoNotNameAPackage(t *testing.T) {
	address, _ := startServer(t)
	driver := newDriver(t, address)
	defer driver.Close()
	for query, want := range map[string]string{
		"MATCH (n) RETURN m": `variable "m" not defined`,
		"RETURN $x":          "Expected parameter(s): x",
		"RETURN 1/0":         "/ by zero",
		"RETURN [1][true]":   "Type mismatch: list index must be given as Integer, but was Boolean",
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
		if got := boltFailureMessage("", message); got != want {
			t.Errorf("message %q, want %q", got, want)
		}
	}
}
