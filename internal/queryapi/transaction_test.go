package queryapi

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	transactionPath = "/db/neo4j/query/v2/tx"
	opened          = `"transaction":{"id":"T","expires":"E"}}`
)

// begin opens a transaction and returns its path.
func (a *testAPI) begin(body string) string {
	a.t.Helper()
	got := a.ask("POST", transactionPath, body)
	id := regexp.MustCompile(`"transaction":\{"id":"(\w+)"`).FindStringSubmatch(got.original)
	if got.status != 202 || id == nil {
		a.t.Fatalf("%d %s", got.status, got.original)
	}
	return transactionPath + "/" + id[1]
}

func (a *testAPI) wantClosed(path string) {
	a.t.Helper()
	id := path[strings.LastIndex(path, "/")+1:]
	a.want(path, a.ask("POST", path, statement("RETURN 1")), 404, errorBody(invalid, `Transaction with Id: "`+id+`" was not found. `+
		`It may have timed out and therefore rolled back or the routing header 'neo4j-cluster-affinity' was not provided.`))
}

func (a *testAPI) count(label string) string {
	got := a.query(statement("MATCH (n:" + label + ") RETURN count(n) AS x")).body
	return strings.TrimSuffix(strings.TrimPrefix(got, `{"data":{"fields":["x"],"values":[[`), `]]},"queryType":"r","bookmarks":["B"]}`)
}

func TestTransactions(t *testing.T) {
	api := newTestAPI(t)
	one := func(value, rest string) string {
		return `{"data":{"fields":["x"],"values":[[` + value + `]]},"queryType":"r",` + rest
	}
	for _, body := range []string{"", "{}", `{"statement":""}`, `{"statement":null,"parameters":{"a":1}}`} {
		api.want("begin "+body, api.ask("POST", transactionPath, body), 202, "{"+opened)
	}
	api.want("begin with a statement", api.ask("POST", transactionPath, statement("RETURN 1 AS x")), 202, one("1", opened))

	path := api.begin(`{"txMetadata":{"a":1}}`)
	api.want("create", api.ask("POST", path, statement("CREATE (n:A)")), 202, `{"data":{"fields":[],"values":[]},"queryType":"w",`+opened)
	api.want("read", api.ask("POST", path, statement("MATCH (n:A) RETURN count(n) AS x")), 202, one("1", opened))
	api.want("keep open", api.ask("POST", path, ""), 202, "{"+opened)
	if got := api.count("A"); got != "0" {
		t.Errorf("others see %s nodes", got)
	}
	// These two leave the transaction open.
	api.want("bad request", api.ask("POST", path, `{"statement"`), 400, errorBody(invalid, "Bad Request"))
	api.want("late option", api.ask("POST", path, `{"statement":"RETURN 1","accessMode":"READ"}`), 400, errorBody(invalid, "Bad Request"))
	api.want("commit", api.ask("POST", path+"/commit", ""), 202, `{"bookmarks":["B"]}`)
	if got := api.count("A"); got != "1" {
		t.Errorf("%s nodes after the commit", got)
	}
	api.wantClosed(path)

	path = api.begin(statement("CREATE (:B)"))
	api.want("roll back", api.ask("DELETE", path, ""), 200, "{}")
	api.wantClosed(path)
	path = api.begin(statement("CREATE (:B)"))
	api.want("last statement", api.ask("POST", path+"/commit", statement("MATCH (n:B) RETURN count(n) AS x")), 202, one("1", `"bookmarks":["B"]}`))
	if got := api.count("B"); got != "1" {
		t.Errorf("%s nodes after a roll back and a commit", got)
	}

	path = api.begin(`{"accessMode":"READ"}`)
	got := api.ask("POST", path, statement("CREATE (:B)"))
	api.want("write", got, 400, errorBody("Neo.ClientError.Statement.AccessMode", "Writing in read access mode not allowed. Attempted write to neo4j"))
	api.want("unknown database", api.ask("POST", "/db/nope/query/v2/tx", ""), 404, errorBody("Neo.ClientError.Database.DatabaseNotFound", "Graph not found: nope"))
	api.want("method", api.ask("GET", path, ""), 405, errorBody(invalid, "Method Not Allowed"))
}

// An error ends the transaction.
func TestTransactionsEndWithErrors(t *testing.T) {
	api := newTestAPI(t)
	byZero := `{"data":{"fields":["x"],"values":[]},"errors":[{"code":"Neo.ClientError.Statement.ArithmeticError","message":"/ by zero"}]}`
	for _, end := range []string{"", "/commit"} {
		path := api.begin(statement("CREATE (:A)"))
		api.want("running", api.ask("POST", path+end, statement("RETURN 1/0 AS x")), 202, byZero)
		api.wantClosed(path)
		path = api.begin(statement("CREATE (:A)"))
		if got := api.ask("POST", path+end, statement("RETURN oops")); got.status != 400 {
			t.Errorf("syntax: %d %s", got.status, got.body)
		}
		api.wantClosed(path)
	}
	api.want("first statement", api.ask("POST", transactionPath, statement("RETURN 1/0 AS x")), 202, byZero)
	api.query(statement("CREATE CONSTRAINT one FOR (n:C) REQUIRE n.id IS UNIQUE"))
	api.query(statement("CREATE (:C {id: 1})"))
	path := api.begin(statement("CREATE (:C {id: 1})"))
	got := api.ask("POST", path+"/commit", "")
	if got.status != 400 || !strings.Contains(got.body, "ConstraintValidationFailed") {
		t.Errorf("commit: %d %s", got.status, got.body)
	}
	path = api.begin(statement("CREATE (:C {id: 1})"))
	got = api.ask("POST", path+"/commit", statement("RETURN 1 AS x"))
	if got.status != 202 || !strings.HasPrefix(got.body, `{"data":{"fields":["x"],"values":[[1]]},"errors":[{"code":"Neo.ClientError.Schema.ConstraintValidationFailed"`) {
		t.Errorf("commit after a statement: %d %s", got.status, got.body)
	}
	if got := api.count("A"); got != "0" {
		t.Errorf("%s nodes are left", got)
	}
}

func TestTransactionsBelongToTheirUsers(t *testing.T) {
	api := newTestAPI(t)
	api.query(statement("CREATE USER other SET PASSWORD 'password' CHANGE NOT REQUIRED"))
	path := api.begin(statement("CREATE (:A)"))
	api.user = "other:password"
	api.wantClosed(path)
	if got := api.ask("DELETE", path, ""); got.status != 404 {
		t.Errorf("DELETE: %d", got.status)
	}
	api.user = "neo4j:password"
	if got := api.ask("POST", strings.Replace(path, "/neo4j/", "/system/", 1), ""); got.status != 404 {
		t.Errorf("other database: %d", got.status)
	}
	api.want("commit", api.ask("POST", strings.Replace(path, "/neo4j/", "/NEO4J/", 1)+"/commit", ""), 202, `{"bookmarks":["B"]}`)
}

func TestOneRequestAtATimeInATransaction(t *testing.T) {
	api := newTestAPI(t)
	path := api.begin("")
	done := make(chan answer)
	go func() {
		done <- api.ask("POST", path, statement("UNWIND range(1, 100000) AS a UNWIND range(1, 1000000) AS b WITH a, b WHERE a + b < 0 RETURN count(*) AS slow"))
	}()
	const own = " AND NOT currentQuery STARTS WITH 'SHOW'"
	waitUntil(t, "the query runs", func() bool {
		return strings.Contains(api.query(statement("SHOW TRANSACTIONS YIELD currentQuery WHERE currentQuery ENDS WITH 'AS slow'"+own+" RETURN count(*) AS x")).body, "[[1]]")
	})
	busy := errorBody("Neo.ClientError.Transaction.TransactionAccessedConcurrently", "Another request is currently accessing this transaction.")
	api.want("statement", api.ask("POST", path, statement("RETURN 1")), 400, busy)
	api.want("roll back", api.ask("DELETE", path, ""), 400, busy)
	shown := api.query(statement("SHOW TRANSACTIONS YIELD transactionId, currentQuery WHERE currentQuery ENDS WITH 'AS slow'" + own + " RETURN transactionId"))
	id := regexp.MustCompile(`\[\["(.+)"\]\]`).FindStringSubmatch(shown.original)
	if id == nil {
		t.Fatal(shown.original)
	}
	api.query(statement("TERMINATE TRANSACTIONS '" + id[1] + "'"))
	if got := <-done; got.status != 202 || !strings.Contains(got.body, "Neo.ClientError.Transaction.Terminated") {
		t.Errorf("%d %s", got.status, got.body)
	}
	api.wantClosed(path)
}

func TestIdleTransactionsEnd(t *testing.T) {
	api := newTestAPIWith(t, 300*time.Millisecond)
	path := api.begin(statement("CREATE (:A)"))
	for range 4 {
		time.Sleep(150 * time.Millisecond)
		api.want("keep open", api.ask("POST", path, ""), 202, "{"+opened)
	}
	left := func() string {
		return api.query(statement("SHOW TRANSACTIONS YIELD database WHERE database = 'neo4j' RETURN count(*) AS x")).body
	}
	if got := left(); !strings.Contains(got, "[[2]]") {
		t.Errorf("before: %s", got)
	}
	waitUntil(t, "the server has ended the transaction", func() bool { return strings.Contains(left(), "[[1]]") })
	api.wantClosed(path)
}
