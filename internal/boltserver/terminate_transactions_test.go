package boltserver

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestTerminateTransactionsAmongOtherClauses(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	driver := newDriver(t, uri)
	const missing = "'neo4j-transaction-9999'"
	for query, want := range map[string][]any{
		"TERMINATE TRANSACTIONS " + missing:                                                                     {"neo4j-transaction-9999", nil, "Transaction not found."},
		"UNWIND [" + missing + "] AS t TERMINATE TRANSACTIONS t YIELD message AS m RETURN *":                    {"neo4j-transaction-9999", "Transaction not found."},
		"CALL { TERMINATE TRANSACTIONS " + missing + " YIELD message RETURN message } RETURN message":           {"Transaction not found."},
		"TERMINATE TRANSACTIONS " + missing + " YIELD message CREATE (n:Ended) RETURN labels(n)[0]":             {"Ended"},
		"TERMINATE TRANSACTIONS " + missing + " YIELD message SHOW FUNCTIONS YIELD name RETURN message LIMIT 1": {"Transaction not found."},
		"TERMINATE TRANSACTIONS " + missing + " YIELD message RETURN 1 AS x UNION RETURN 1 AS x":                {int64(1)},
		"TERMINATE TRANSACTION null": {nil, nil, "Transaction not found."},
	} {
		records := runQuery(t, driver, "CYPHER 25 "+query, nil)
		if len(records) != 1 || !reflect.DeepEqual(records[0].Values, want) {
			t.Errorf("%s: got %v, want %v", query, records, want)
		}
	}

	const code = "Neo.ClientError.Statement."
	for query, want := range map[string]string{
		"TERMINATE FOO":                              code + "SyntaxError: Invalid input 'FOO': expected 'TRANSACTION' or 'TRANSACTIONS'",
		"TERMINATE TRANSACTIONS":                     code + "SyntaxError: Invalid input '': expected a string or an expression",
		"TERMINATE TRANSACTION 'x' WHERE true":       code + "SyntaxError: `WHERE` is not allowed by itself, please use `TERMINATE TRANSACTION ... YIELD ... WHERE ...` instead",
		"TERMINATE TRANSACTIONS 'x' YIELD foo":       code + "SyntaxError: Trying to YIELD non-existing column: `foo`",
		"TERMINATE TRANSACTIONS []":                  code + "SemanticError: Missing transaction id to terminate",
		"TERMINATE TRANSACTIONS 1":                   code + "TypeError: Expected a string or a list of strings, but got: Long(1)",
		"TERMINATE TRANSACTIONS 'abc' YIELD message": "Neo.ClientError.General.InvalidArguments: Could not parse id (expected format: <databasename>-transaction-<id>)",
	} {
		err := runForError(t, driver, "neo4j", "CYPHER 25 "+query)
		if got := err.Code + ": " + err.Msg; !strings.HasPrefix(got, want) {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
}

// Users can end their own transactions, and others only with the privilege.
func TestTerminateAsClauseChecksEachTransaction(t *testing.T) {
	const query = "UNWIND ['neo4j-transaction-peer'] AS t TERMINATE TRANSACTIONS t YIELD message RETURN message"
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "test", map[string]User{"alice": {Roles: []string{"reader"}}, "bob": {Roles: []string{"reader"}}})
	peer := &connState{database: "neo4j", connectionID: "peer", principal: "alice"}
	peer.txOpen.Store(true)
	server.registerConnection(peer)
	for _, test := range []struct {
		requester *connState
		message   string
	}{
		{&connState{database: "neo4j", principal: "bob", roles: []string{"reader"}}, "Transaction not found."},
		{&connState{database: "neo4j", principal: "alice", roles: []string{"reader"}}, "Transaction terminated."},
	} {
		result, err := server.executeQuery(test.requester, query, cypher.Params{})
		if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != test.message {
			t.Errorf("%s: got %v, %v; want %s", test.requester.principal, result, err, test.message)
		}
	}
}
