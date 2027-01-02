package queryapi

import (
	"regexp"
	"strings"
	"testing"
)

func TestRequestOptions(t *testing.T) {
	api := newTestAPI(t)
	ask := func(text, options string, headers ...string) answer {
		return api.query(strings.TrimSuffix(statement(text), "}")+","+options+"}", headers...)
	}
	shown := "SHOW TRANSACTIONS YIELD metaData, currentQuery WHERE currentQuery STARTS WITH 'SHOW T' RETURN metaData AS x"
	refused := errorBody("Neo.ClientError.Statement.AccessMode", "Writing in read access mode not allowed. Attempted write to neo4j")
	api.query(statement("CREATE USER reader SET PASSWORD 'password' CHANGE NOT REQUIRED"))
	api.want("mode", ask("CREATE (:A)", `"accessMode":"Read"`), 400, refused)
	for _, test := range []struct{ query, options, want string }{
		{"RETURN 1 AS x", `"accessMode":"WRITE"`, "1"},
		{"RETURN 1 AS x", `"accessMode":null,"bookmarks":[],"impersonatedUser":"","txType":"other","maxExecutionTime":"1.5"`, "1"},
		{"RETURN 1 AS x", `"maxExecutionTime":-1`, "1"},
		{"SHOW TRANSACTIONS YIELD username, currentQuery WHERE currentQuery STARTS WITH 'SHOW T' RETURN username AS x", `"impersonatedUser":"reader"`, `"reader"`},
		{shown, `"txMetadata":{"a":1,"b":{"c":[1.5]}}`, `{"a":1,"b":{"c":[1.5]}}`},
	} {
		api.want(test.options, ask(test.query, test.options), 202, `{"data":{"fields":["x"],"values":[[`+test.want+`]]},"queryType":"r","bookmarks":["B"]}`)
	}
	got := ask(shown, `"txMetadata":{"a":{"$type":"Date","_value":"2015-01-01"}}`, "Content-Type: "+typedJSON)
	api.want("metadata with types", got, 202, `{"data":{"fields":["x"],"values":[[{"a":"2015-01-01"}]]},"queryType":"r","bookmarks":["B"]}`)
	for _, wrong := range []string{`"accessMode":"x"`, `"accessMode":""`, `"bookmarks":"x"`, `"maxExecutionTime":"x"`, `"txMetadata":[1]`, `"impersonatedUser":[]`} {
		api.want(wrong, ask("RETURN 1", wrong), 400, errorBody(invalid, "Bad Request"))
	}
	if got := ask("RETURN 1", `"bookmarks":["x"]`); got.status != 400 || !strings.Contains(got.body, "InvalidBookmark") {
		t.Errorf("wrong bookmark: %d %s", got.status, got.body)
	}
	if got := ask("RETURN 1", `"impersonatedUser":"nobody"`); got.status != 400 {
		t.Errorf("unknown user: %d %s", got.status, got.body)
	}
	got = ask("UNWIND range(1, 100000000) AS a UNWIND range(1, 1000000) AS b WITH a, b WHERE a < 0 RETURN a", `"maxExecutionTime":0.05`)
	if got.status != 202 || !strings.Contains(got.body, `"values":[]},"errors":[{"code":"Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration"`) {
		t.Errorf("time limit: %d %s", got.status, got.body)
	}
}

// A bookmark of an answer makes a later request wait for the same state.
func TestBookmarks(t *testing.T) {
	api := newTestAPI(t)
	created := api.query(statement("CREATE (:A)"))
	bookmarks := regexp.MustCompile(`"bookmarks":\["[^"]+"\]`).FindString(created.original)
	if bookmarks == "" {
		t.Fatal(created.original)
	}
	got := api.query(`{"statement":"MATCH (n:A) RETURN count(n) AS x",` + bookmarks + `}`)
	if got.status != 202 || !strings.Contains(got.body, "[[1]]") {
		t.Errorf("%d %s", got.status, got.body)
	}
}
