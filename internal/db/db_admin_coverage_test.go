package db

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestShowTransactionsFiltersIDsAndBuildsStableRows(t *testing.T) {
	started := time.Now().Add(-2 * time.Second)
	connection := map[string]any{
		"database": "analytics", "connectionId": "bolt-7", "username": "reader",
		"clientAddress": "127.0.0.1:9000", "currentQuery": "RETURN 1",
		"queryStarted": started, "connectTime": started, "metaData": map[string]any{"request": "test"},
	}
	result := (&DB{}).showTransactions(cypherParams(map[string]any{
		"__gql.connection":     connection,
		"__gql.transactionIDs": []string{"analytics-transaction-bolt-7"},
	}))
	value := func(result *cypher.Result, column string) any {
		t.Helper()
		if len(result.Rows) != 1 {
			t.Fatalf("SHOW TRANSACTIONS rows = %#v", result.Rows)
		}
		return result.Rows[0][slices.Index(result.Columns, column)]
	}
	for column, want := range map[string]any{
		"database": "analytics", "transactionId": "analytics-transaction-bolt-7", "connectionId": "bolt-7",
		"username": "reader", "currentQuery": "RETURN 1", "metaData": map[string]any{"request": "test"},
	} {
		if got := value(result, column); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", column, got, want)
		}
	}
	if got := value(result, "elapsedTime").(cypher.DurationValue).Seconds; got < 1 {
		t.Fatalf("elapsed time = %d seconds, want at least 1", got)
	}
	filtered := (&DB{}).showTransactions(cypherParams(map[string]any{
		"__gql.connection":        connection,
		SelectedTransactionsParam: []any{"another-transaction"},
	}))
	if len(filtered.Rows) != 0 {
		t.Fatalf("non-matching transaction filter returned %#v", filtered.Rows)
	}
	emptyFilter := (&DB{}).showTransactions(cypherParams(map[string]any{
		"__gql.connection":        connection,
		SelectedTransactionsParam: []any{""},
	}))
	if len(emptyFilter.Rows) != 0 {
		t.Fatalf("explicit empty transaction filter returned %#v", emptyFilter.Rows)
	}
	if rows := (&DB{}).showTransactions(cypher.Params{}); len(rows.Rows) != 0 || len(rows.Columns) != 39 {
		t.Fatalf("empty SHOW TRANSACTIONS result = %#v", rows)
	}
	stringList := (&DB{}).showTransactions(cypher.Params{
		"__gql.connections": []map[string]any{{
			"connectionId": "bolt-7", "database": "", "queryStarted": time.Now().Add(time.Hour),
			"currentQueryProgress": map[string]any{"nodesCreated": int64(2)},
		}},
		cypher.CypherVersionParam: "25",
	})
	if len(stringList.Columns) != 40 || value(stringList, "database") != "neo4j" || value(stringList, "username") != "" ||
		value(stringList, "currentQueryProgress").(map[string]any)["nodesCreated"] != int64(2) ||
		value(stringList, "elapsedTime").(cypher.DurationValue).Seconds != 0 {
		t.Fatalf("connection-list SHOW TRANSACTIONS result = %#v", stringList)
	}
}

func TestShowTransactionsIDExpressionsFilterRowsBeforeYield(t *testing.T) {
	connection := map[string]any{
		"database": "analytics", "connectionId": "bolt-7", "username": "reader",
		"currentQuery": "RETURN 1", "queryStarted": time.Now(), "connectTime": time.Now(),
	}
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	params := cypher.Params{
		"__gql.connection":        connection,
		"ids":                     []any{"analytics-transaction-bolt-7", "missing-transaction", nil},
		cypher.CypherVersionParam: "25",
	}
	shown, handled, err := database.queryAdministration(`CYPHER 25 SHOW TRANSACTIONS $ids YIELD transactionId RETURN transactionId`, params)
	if err != nil || !handled || !reflect.DeepEqual(shown.Rows, [][]any{{"analytics-transaction-bolt-7"}}) {
		t.Fatalf("parameterized SHOW TRANSACTIONS selection = %#v handled=%t err=%v", shown, handled, err)
	}
	empty, handled, err := database.queryAdministration(`CYPHER 25 SHOW TRANSACTIONS []`, params)
	if err != nil || !handled || len(empty.Rows) != 1 {
		t.Fatalf("SHOW TRANSACTIONS with an empty list = %#v handled=%t err=%v", empty, handled, err)
	}
}

// cypherParams keeps these package-internal unit tests explicit about the
// protocol metadata map without exposing another test-only production helper.
func cypherParams(values map[string]any) cypher.Params {
	params := make(cypher.Params, len(values))
	for key, value := range values {
		params[key] = value
	}
	return params
}
