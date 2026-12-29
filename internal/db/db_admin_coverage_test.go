package db

import (
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestResolveShowTransactionSelector(t *testing.T) {
	for _, test := range []struct {
		name      string
		query     string
		params    cypher.Params
		want      []string
		wantTail  string
		selected  bool
		wantError bool
	}{
		{name: "comma-separated quoted strings", query: `SHOW TRANSACTIONS 'db-tx-1', "db-tx-2"`, want: []string{"db-tx-1", "db-tx-2"}, selected: true},
		{name: "expression list before yield", query: `SHOW TRANSACTIONS ['db-tx-1', 'db-tx-2'] YIELD transactionId`, want: []string{"db-tx-1", "db-tx-2"}, wantTail: "YIELD transactionId", selected: true},
		{name: "parameter list", query: `SHOW TRANSACTIONS $ids`, params: cypher.Params{"ids": []any{"db-tx-1", "db-tx-2"}}, want: []string{"db-tx-1", "db-tx-2"}, selected: true},
		{name: "Cypher 25 ignores null list members", query: `SHOW TRANSACTIONS $ids YIELD transactionId`, params: cypher.Params{"ids": []any{"db-tx-1", nil}, cypher.CypherVersionParam: "25"}, want: []string{"db-tx-1"}, wantTail: "YIELD transactionId", selected: true},
		{name: "Cypher 25 ignores null scalar", query: `SHOW TRANSACTIONS $id`, params: cypher.Params{"id": nil, cypher.CypherVersionParam: "25"}, want: []string{}, selected: true},
		{name: "Cypher 5 rejects null scalar", query: `SHOW TRANSACTIONS $id`, params: cypher.Params{"id": nil}, wantError: true, selected: true},
		{name: "string with clause keywords is not split", query: `SHOW TRANSACTIONS 'embedded YIELD and WHERE text'`, want: []string{"embedded YIELD and WHERE text"}, selected: true},
		{name: "empty list is an explicit empty selection", query: `SHOW TRANSACTIONS []`, want: []string{}, selected: true},
		{name: "no selector before yield", query: `SHOW TRANSACTIONS YIELD transactionId`, wantTail: "YIELD transactionId"},
		{name: "wrong list member", query: `SHOW TRANSACTIONS [1]`, wantError: true, selected: true},
		{name: "empty string", query: `SHOW TRANSACTIONS ''`, wantError: true, selected: true},
		{name: "non-show statement", query: `RETURN 1`},
		{name: "invalid command boundary", query: `SHOW TRANSACTIONX 'tx'`},
		{name: "empty selector command", query: `SHOW TRANSACTIONS`},
		{name: "selector parse error", query: `SHOW TRANSACTIONS [1`, wantError: true, selected: true},
		{name: "selector evaluation error", query: `SHOW TRANSACTIONS missingVariable`, wantError: true, selected: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ids, tail, selected, err := ResolveShowTransactionSelector(test.query, test.params)
			if (err != nil) != test.wantError || selected != test.selected {
				t.Fatalf("ResolveShowTransactionSelector() = %#v, %q, %t, %v", ids, tail, selected, err)
			}
			if test.wantError {
				return
			}
			if !reflect.DeepEqual(ids, test.want) || tail != test.wantTail {
				t.Fatalf("ResolveShowTransactionSelector() = %#v, %q; want %#v, %q", ids, tail, test.want, test.wantTail)
			}
		})
	}
}

func TestAdminTopLevelWordOffsetLexicalContexts(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
		want   string
	}{
		{name: "quoted clause word", source: `['YIELD', 'WHERE'] YIELD transactionId`, want: "YIELD transactionId"},
		{name: "doubled quote", source: `['text'' YIELD', 'x'] YIELD transactionId`, want: "YIELD transactionId"},
		{name: "escaped quote", source: "[\"text\\\" YIELD\", 'x'] YIELD transactionId", want: "YIELD transactionId"},
		{name: "backtick identifier", source: "[$map.`YIELD`] YIELD transactionId", want: "YIELD transactionId"},
		{name: "nested delimiters", source: `f({key: [1, 2]}, (3)) YIELD transactionId`, want: "YIELD transactionId"},
		{name: "line comment", source: "'tx' // YIELD ignored\n YIELD transactionId", want: "YIELD transactionId"},
		{name: "block comment", source: "'tx' /* YIELD ignored */ YIELD transactionId", want: "YIELD transactionId"},
		{name: "property boundary", source: `$params.YIELD YIELD transactionId`, want: "YIELD transactionId"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := adminTopLevelWordOffset(test.source, "YIELD")
			if got < 0 || test.source[got:] != test.want {
				t.Fatalf("adminTopLevelWordOffset() = %d (%q), want suffix %q", got, test.source[got:], test.want)
			}
		})
	}
	if got := adminTopLevelWordOffset("YIELDED value", "YIELD"); got != -1 {
		t.Fatalf("keyword prefix match offset = %d, want -1", got)
	}
}

func TestShowTransactionIDsFromValue(t *testing.T) {
	for _, test := range []struct {
		name       string
		value      any
		ignoreNull bool
		want       []string
		wantError  bool
	}{
		{name: "typed string list", value: []string{"tx-1", "tx-2"}, want: []string{"tx-1", "tx-2"}},
		{name: "empty list", value: []any{}, want: []string{}},
		{name: "list null ignored", value: []any{"tx-1", nil}, ignoreNull: true, want: []string{"tx-1"}},
		{name: "list null rejected", value: []any{"tx-1", nil}, wantError: true},
		{name: "wrong list value", value: []any{int64(1)}, wantError: true},
		{name: "wrong scalar type", value: int64(1), wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := showTransactionIDsFromValue(test.value, test.ignoreNull)
			if (err != nil) != test.wantError {
				t.Fatalf("showTransactionIDsFromValue(%#v) = %#v, %v", test.value, got, err)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("showTransactionIDsFromValue(%#v) = %#v, want %#v", test.value, got, test.want)
			}
		})
	}
}

func TestShowTransactionSelectorHelperDispatch(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	params := cypher.Params{"ids": []any{"gql-transaction-bolt-1"}}
	if _, handled, err := database.queryShowTransactionsSelector(`RETURN 1`, params); handled || err != nil {
		t.Fatalf("non-selector dispatch = handled %t, err %v", handled, err)
	}
	if _, handled, err := database.queryShowTransactionsSelector(`SHOW TRANSACTIONS [`, params); !handled || err == nil {
		t.Fatalf("invalid selector dispatch = handled %t, err %v", handled, err)
	}
	if result, handled, err := database.queryShowTransactionsSelector(`SHOW TRANSACTIONS $ids`, params); !handled || err != nil || len(result.Rows) != 0 {
		t.Fatalf("selector without continuation = %#v handled=%t err=%v", result, handled, err)
	}
}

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
	if len(result.Rows) != 1 || result.Rows[0][0] != "analytics" || result.Rows[0][1] != "analytics-transaction-bolt-7" || result.Rows[0][3] != "bolt-7" || result.Rows[0][5] != "reader" || result.Rows[0][6] != "RETURN 1" {
		t.Fatalf("SHOW TRANSACTIONS row = %#v", result.Rows)
	}
	if metadata, ok := result.Rows[0][10].(map[string]any); !ok || metadata["request"] != "test" {
		t.Fatalf("transaction metadata = %#v", result.Rows[0][10])
	}
	if got := result.Rows[0][9].(cypher.DurationValue).Seconds; got < 1 {
		t.Fatalf("elapsed time = %d seconds, want at least 1", got)
	}
	filtered := (&DB{}).showTransactions(cypherParams(map[string]any{
		"__gql.connection":     connection,
		"__gql.transactionIDs": []string{"another-transaction"},
	}))
	if len(filtered.Rows) != 0 {
		t.Fatalf("non-matching transaction filter returned %#v", filtered.Rows)
	}
	emptyFilter := (&DB{}).showTransactions(cypherParams(map[string]any{
		"__gql.connection":              connection,
		"__gql.transactionIDs":          []string{},
		"__gql.transactionIDsSpecified": true,
	}))
	if len(emptyFilter.Rows) != 0 {
		t.Fatalf("explicit empty transaction filter returned %#v", emptyFilter.Rows)
	}
	if rows := (&DB{}).showTransactions(cypher.Params{}); len(rows.Rows) != 0 || len(rows.Columns) != 11 {
		t.Fatalf("empty SHOW TRANSACTIONS result = %#v", rows)
	}
	stringList := (&DB{}).showTransactions(cypher.Params{
		"__gql.connections": []map[string]any{{
			"connectionId": "bolt-7", "database": "", "queryStarted": time.Now().Add(time.Hour),
			"currentQueryProgress": map[string]any{"nodesCreated": int64(2)},
		}},
		cypher.CypherVersionParam: "25",
	})
	if len(stringList.Rows) != 1 || len(stringList.Columns) != 12 || stringList.Rows[0][0] != "gql" || stringList.Rows[0][5] != "" || stringList.Rows[0][11].(map[string]any)["nodesCreated"] != int64(2) || stringList.Rows[0][9].(cypher.DurationValue).Seconds != 0 {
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
	if err != nil || !handled || len(empty.Rows) != 0 {
		t.Fatalf("empty SHOW TRANSACTIONS selection = %#v handled=%t err=%v", empty, handled, err)
	}
}

func TestDefaultShowTransactionsHandlesNilAndTruncatesRows(t *testing.T) {
	if defaultShowTransactions(nil) != nil {
		t.Fatal("nil SHOW TRANSACTIONS result should stay nil")
	}
	result := &cypher.Result{
		Columns: make([]string, 11),
		Rows:    [][]any{{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
		RawRows: [][]any{{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
	}
	if got := defaultShowTransactions(result); got != result {
		t.Fatal("SHOW TRANSACTIONS result identity changed")
	}
	if len(result.Columns) != 10 || len(result.Rows[0]) != 10 || len(result.RawRows[0]) != 10 {
		t.Fatalf("default SHOW TRANSACTIONS did not trim metadata column: %#v", result)
	}
	short := &cypher.Result{Columns: make([]string, 10)}
	if defaultShowTransactions(short) != short {
		t.Fatal("result without metadata column should be returned unchanged")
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
