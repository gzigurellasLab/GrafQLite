package queryapi

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	olderPath  = "/db/neo4j/tx"
	deprecated = `"notifications":[{"code":"Neo.ClientNotification.Request.FeatureDeprecationWarning","severity":"WARNING",` +
		`"title":"This feature is deprecated and will be removed in future versions.","description":"HTTP API is deprecated. It is replaced by Query API."}]`
	lastBookmarks = `"lastBookmarks":["B"]}`
)

// statements returns the body of a request.
func statements(texts ...string) string {
	all := make([]string, len(texts))
	for i, text := range texts {
		all[i] = statement(text)
	}
	return `{"statements":[` + strings.Join(all, ",") + "]}"
}

// olderBody returns an answer with results, errors, and the last fields.
func olderBody(results, errors, last string) string {
	if last != "" {
		last = "," + last
	}
	return `{"results":[` + results + `],` + deprecated + `,"errors":[` + errors + "]" + strings.TrimSuffix(last, "}") + "}"
}

func olderError(code, message string) string {
	return `{"code":"` + code + `","message":"` + message + `"}`
}

// older sends statements to the API before the Query API.
func (a *testAPI) older(path, body string, headers ...string) answer {
	a.t.Helper()
	got := a.ask("POST", path, body, headers...)
	got.body = olderVarying.ReplaceAllString(got.body, `"expires":"E"`)
	got.body = olderNumbers.ReplaceAllString(got.body, `/tx/N/commit`)
	got.body = olderBookmarks.ReplaceAllString(got.body, `"lastBookmarks":["B"]`)
	got.body = strings.ReplaceAll(got.body, a.url, "")
	return got
}

var (
	olderVarying   = regexp.MustCompile(`"expires":"\w{3}, \d\d? \w{3} \d{4} \d\d:\d\d:\d\d GMT"`)
	olderNumbers   = regexp.MustCompile(`/tx/\d+/commit`)
	olderBookmarks = regexp.MustCompile(`"lastBookmarks":\["[^"]+"\]`)
)

// The answers are those of Neo4j 2026.11.
func TestOlderStatements(t *testing.T) {
	api := newTestAPI(t)
	for _, test := range []struct{ what, body, results, errors string }{
		{"two", statements("RETURN 1 AS x, 'a' AS y", "UNWIND [1, 2] AS z RETURN z"),
			`{"columns":["x","y"],"data":[{"row":[1,"a"],"meta":[null,null]}]},{"columns":["z"],"data":[{"row":[1],"meta":[null]},{"row":[2],"meta":[null]}]}`, ""},
		{"nothing", "", "", ""},
		{"none", `{"statements":[]}`, "", ""},
		{"parameters", `{"statements":[{"statement":"RETURN $a AS a, $b AS b","parameters":{"a":{"x":[1,2.5,null]},"b":9007199254740993},"z":1}],"more":1}`,
			`{"columns":["a","b"],"data":[{"row":[{"x":[1,2.5,null]},9007199254740993],"meta":[null,null,null,null]}]}`, ""},
		{"changes", `{"statements":[{"statement":"CREATE (:A)","includeStats":true}]}`,
			`{"columns":[],"data":[],"stats":{"contains_updates":true,"nodes_created":1,"nodes_deleted":0,"properties_set":0,"relationships_created":0,"relationship_deleted":0,` +
				`"labels_added":1,"labels_removed":0,"indexes_added":0,"indexes_removed":0,"constraints_added":0,"constraints_removed":0,"contains_system_updates":false,"system_updates":0}}`, ""},
		{"unknown variable", statements("CREATE (:B)", "RETURN oops", "RETURN 1"), `{"columns":[],"data":[]}`,
			olderError("Neo.ClientError.Statement.SyntaxError", `Variable `+"`oops`"+` not defined (line 1, column 8 (offset: 7))\n\"RETURN oops\"\n        ^`)},
		{"error while it runs", statements("CREATE (:B)", "RETURN 1/0 AS x"), `{"columns":[],"data":[]},{"columns":["x"],"data":[]}`,
			olderError("Neo.ClientError.Statement.ArithmeticError", "/ by zero")},
		{"missing parameter", statements("RETURN $a"), "", olderError("Neo.ClientError.Statement.ParameterMissing", "Expected parameter(s): a")},
		{"empty object", "{}", "", olderError(invalidFormat, "Unable to deserialize request. Expected [START_OBJECT, FIELD_NAME, START_ARRAY], found [START_OBJECT, END_OBJECT, null].")},
		{"list", "[]", "", olderError(invalidFormat, "Unable to deserialize request. Expected [START_OBJECT, FIELD_NAME, START_ARRAY], found [START_ARRAY, END_ARRAY, null].")},
		{"number", "1", "", olderError(invalidFormat, "Unable to deserialize request. Expected [START_OBJECT, FIELD_NAME, START_ARRAY], found [VALUE_NUMBER_INT, null, null].")},
		{"null", `{"statements":null}`, "", olderError(invalidFormat, "Unable to deserialize request. Expected [START_OBJECT, FIELD_NAME, START_ARRAY], found [START_OBJECT, FIELD_NAME, VALUE_NULL].")},
		{"another field", statement("RETURN 1"), "", olderError(invalidFormat, "Unable to deserialize request. Expected first field to be 'statements', but was 'statement'.")},
		{"no text", `{"statements":[{"x":1}]}`, "", olderError(invalidFormat, "No statement provided.")},
		{"wrong parameters", `{"statements":[{"statement":"RETURN 1","parameters":[1]}]}`, "", olderError(invalidFormat, "Could not map the incoming JSON")},
		{"not JSON", `{"statements":[{"statement":"RETURN 1"`, "", olderError(invalidFormat, "Could not parse the incoming JSON")},
		{"unknown contents", `{"statements":[{"statement":"RETURN 1","resultDataContents":["bad"]}]}`, "", olderError("Neo.DatabaseError.Statement.ExecutionFailed", "Invalid result data content specifier: bad")},
	} {
		last := lastBookmarks
		if test.errors != "" {
			last = ""
		}
		api.want(test.what, api.older(olderPath+"/commit", test.body), 200, olderBody(test.results, test.errors, last))
	}
	if got := api.count("B"); got != "0" {
		t.Errorf("%s nodes after an error in the same request", got)
	}
	got := api.older("/db/nope/tx/commit", statements("RETURN 1"))
	api.want("unknown database", got, 404, olderBody("", olderError("Neo.ClientError.Database.DatabaseNotFound", "The database requested does not exists. Requested database name: 'nope'."), ""))
	if got := api.older(olderPath+"/commit", statements("RETURN 1"), "Accept: application/json;charset=UTF-8"); got.status != 200 || got.header.Get("Content-Type") != "application/json;charset=utf-8" {
		t.Errorf("with a character set: %d %v", got.status, got.header)
	}
	if got := api.ask("GET", olderPath+"/commit", ""); got.status != 405 {
		t.Errorf("method: %d", got.status)
	}
	if got := api.older(olderPath+"/commit", statements("RETURN 1"), "Content-Type: text/plain"); got.status != 415 {
		t.Errorf("type: %d", got.status)
	}
	api.user = "neo4j:wrong"
	if got := api.older(olderPath+"/commit", statements("RETURN 1")); got.status != 401 {
		t.Errorf("wrong password: %d", got.status)
	}
}

func TestOlderValues(t *testing.T) {
	api := newTestAPI(t)
	row := func(what, query, values, meta string) {
		t.Helper()
		api.want(what, api.older(olderPath+"/commit", statements(query)), 200, olderBody(`{"columns":["x"],"data":[{"row":[`+values+`],"meta":[`+meta+`]}]}`, "", lastBookmarks))
	}
	kind := func(name string) string { return `{"type":"` + name + `"}` }
	element := func(id, name, deleted string) string {
		return `{"id":` + id + `,"elementId":"id ` + id + `","type":"` + name + `","deleted":` + deleted + "}"
	}
	row("date", "RETURN date('2020-01-02') AS x", `"2020-01-02"`, kind("date"))
	row("datetime", "RETURN datetime('2020-01-02T03:04:05.6[Europe/Rome]') AS x", `"2020-01-02T03:04:05.600+01:00[Europe/Rome]"`, kind("datetime"))
	row("localdatetime", "RETURN localdatetime('2020-01-02T03:04') AS x", `"2020-01-02T03:04"`, kind("localdatetime"))
	row("time", "RETURN time('03:04+01:00') AS x", `"03:04+01:00"`, kind("time"))
	row("localtime", "RETURN localtime('03:04:05.1234') AS x", `"03:04:05.123400"`, kind("localtime"))
	row("duration", "RETURN duration('P1Y2M3DT4.5S') AS x", `"P1Y2M3DT4.5S"`, kind("duration"))
	row("point", "RETURN point({x: 1, y: 2}) AS x", `{"type":"Point","coordinates":[1.0,2.0],"crs":{"srid":7203,"name":"cartesian","type":"link","properties":`+
		`{"href":"https://spatialreference.org/ref/sr-org/7203/ogcwkt/","type":"ogcwkt"}}}`, kind("point"))
	row("point on the earth", "RETURN point({longitude: 1.5, latitude: 2, height: 3}) AS x", `{"type":"Point","coordinates":[1.5,2.0,3.0],"crs":{"srid":4979,"name":"wgs-84-3d","type":"link","properties":`+
		`{"href":"https://spatialreference.org/ref/epsg/4979/ogcwkt/","type":"ogcwkt"}}}`, kind("point"))
	row("numbers", "RETURN [1e30, 0.0/0.0, 1] AS x", `[1.0E30,"NaN",1]`, "null,null,null")
	row("empty", "RETURN [[], {}] AS x", "[[],{}]", "")

	row("elements", "CREATE p = (n:A {a: 1})-[r:R {c: 2}]->(m:A:B) RETURN [n, r, p, {k: m}] AS x",
		`[{"a":1},{"c":2},[{"a":1},{"c":2},{}],{"k":{}}]`,
		element("0", "node", "false")+","+element("0", "relationship", "false")+",["+element("0", "node", "false")+","+element("0", "relationship", "false")+","+element("1", "node", "false")+"],"+element("1", "node", "false"))
	graph := `{"nodes":[{"id":"0","elementId":"id 0","labels":["A"],"properties":{"a":1}},{"id":"1","elementId":"id 1","labels":["A","B"],"properties":{}}],` +
		`"relationships":[{"id":"0","elementId":"id 0","type":"R","startNode":"0","startNodeElementId":"id 0","endNode":"1","endNodeElementId":"id 1","properties":{"c":2}}]}`
	for query, contents := range map[string]string{
		"MATCH p = (:A)-->() RETURN {a: p} AS x": `{"graph":` + graph + "}",
		"MATCH ()-[r]->() RETURN r AS x":         `{"graph":` + graph + "}", // with its nodes
	} {
		body := `{"statements":[{"statement":"` + query + `","resultDataContents":["graph"]}]}`
		api.want(query, api.older(olderPath+"/commit", body), 200, olderBody(`{"columns":["x"],"data":[`+contents+"]}", "", lastBookmarks))
	}
	both := `{"statements":[{"statement":"MATCH (n:B) RETURN n AS x","resultDataContents":["GRAPH","row"]}]}`
	api.want("both", api.older(olderPath+"/commit", both), 200, olderBody(`{"columns":["x"],"data":[{"graph":{"nodes":[{"id":"1","elementId":"id 1","labels":["A","B"],"properties":{}}],"relationships":[]},`+
		`"row":[{}],"meta":[`+element("1", "node", "false")+"]}]}", "", lastBookmarks))
	row("deleted", "MATCH (n:B)<-[r]-(m) DELETE n, r RETURN [n, r, m] AS x", `[{},{},{"a":1}]`, element("1", "node", "true")+","+element("0", "relationship", "true")+","+element("0", "node", "false"))
}

func TestOlderPlansAndNotifications(t *testing.T) {
	api := newTestAPI(t)
	got := api.older(olderPath+"/commit", statements("EXPLAIN MATCH (n) RETURN n")).body
	for _, want := range []string{`{"columns":["n"],"data":[],"plan":{"root":{"operatorType":"ProduceResults@neo4j",`, `"planner":"COST"`, `"identifiers":["n"],"children":[{"operatorType":"AllNodesScan@neo4j",`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %s", want, got)
		}
	}
	if got := api.older(olderPath+"/commit", statements("PROFILE RETURN 1 AS x")).body; !strings.Contains(got, `{"row":[1],"meta":[null]}],"plan":{"root":`) || !strings.Contains(got, `"DbHits":0`) {
		t.Errorf("profile %s", got)
	}
	warning := `{"code":"Neo.ClientNotification.Statement.UnknownLabelWarning","severity":"WARNING","title":"The provided label is not in the database.","description":"One of the labels in your query is not available in the database, ` +
		`make sure you didn't misspell it or that the label is available when you run this statement in your application (the missing label name is: Nope)","position":{"offset":9,"line":1,"column":10}}`
	api.want("unknown label", api.older(olderPath+"/commit", statements("MATCH (n:Nope) RETURN n")), 200,
		strings.Replace(olderBody(`{"columns":["n"],"data":[]}`, "", lastBookmarks), `"notifications":[`, `"notifications":[`+warning+",", 1))
}

func TestOlderHeaders(t *testing.T) {
	api := newTestAPI(t)
	path := olderPath + "/commit"
	refused := func(code, message string) string { return olderBody("", olderError(code, message), "") }
	api.want("reading", api.older(path, statements("CREATE (:A)"), "Access-Mode: READ"), 200, refused("Neo.ClientError.Statement.AccessMode", "Writing in read access mode not allowed. Attempted write to neo4j"))
	api.want("another mode", api.older(path, statements("RETURN 1"), "Access-Mode: x"), 200, refused(invalidFormat, "The header 'access-mode' should be either 'WRITE' or 'READ' but found 'x'."))
	noList := "Invalid bookmarks header. `bookmarks` must be an array of non-empty string values."
	api.want("no list", api.older(path, statements("RETURN 1"), "Bookmarks: x"), 200, refused(invalidFormat, noList))
	api.want("empty bookmark", api.older(path, statements("RETURN 1"), `Bookmarks: [""]`), 200, refused(invalidFormat, noList))
	last := regexp.MustCompile(`"lastBookmarks":(\[.*?\])`).FindStringSubmatch(api.older(path, statements("CREATE (:A)")).original)
	if last == nil {
		t.Fatal("no bookmark")
	}
	api.want("bookmark", api.older(path, statements("MATCH (n:A) RETURN count(n) AS x"), "Bookmarks: "+last[1], "Access-Mode: read"), 200,
		olderBody(`{"columns":["x"],"data":[{"row":[1],"meta":[null]}]}`, "", lastBookmarks))
}

// Statements with transactions of their own come first, and stay if a later one
// fails.
func TestOlderStatementsInTransactions(t *testing.T) {
	api := newTestAPI(t)
	batches := "UNWIND [1, 2] AS x CALL (x) { CREATE (:A) } IN TRANSACTIONS OF 1 ROWS"
	got := api.older(olderPath+"/commit", statements(batches, "CREATE (:B)", "RETURN 1/0 AS x"))
	if got.status != 200 || !strings.Contains(got.body, "ArithmeticError") || api.count("A") != "2" || api.count("B") != "0" {
		t.Errorf("first: %s, %s and %s nodes", got.body, api.count("A"), api.count("B"))
	}
	got = api.older(olderPath+"/commit", statements("CREATE (:B)", batches))
	if !strings.Contains(got.body, `"errors":[{`) || api.count("A") != "2" || api.count("B") != "0" {
		t.Errorf("later: %s, %s and %s nodes", got.body, api.count("A"), api.count("B"))
	}
}

func TestOlderTransactions(t *testing.T) {
	api := newTestAPI(t)
	const commit = `"commit":"/db/neo4j/tx/N/commit"`
	open := commit + `,"transaction":{"expires":"E"}}`
	begin := func(body string) string {
		t.Helper()
		got := api.older(olderPath, body)
		path := strings.TrimPrefix(got.header.Get("Location"), api.url)
		if got.status != 201 || !regexp.MustCompile(`^/db/neo4j/tx/\d+$`).MatchString(path) {
			t.Fatalf("%d %v %s", got.status, got.header, got.original)
		}
		return path
	}
	closed := func(path string) {
		t.Helper()
		api.want(path, api.older(path, statements("RETURN 1")), 404,
			olderBody("", olderError("Neo.ClientError.Transaction.TransactionNotFound", "Unrecognized transaction id. Transaction may have timed out and been rolled back."), ""))
	}
	one := `{"columns":["x"],"data":[{"row":[1],"meta":[null]}]}`
	api.want("begin", api.older(olderPath, statements("RETURN 1 AS x")), 201, olderBody(one, "", open))
	path := begin("")
	api.want("create", api.older(path, statements("CREATE (:A)")), 200, olderBody(`{"columns":[],"data":[]}`, "", open))
	api.want("keep open", api.older(path, ""), 200, olderBody("", "", open))
	if got := api.count("A"); got != "0" {
		t.Errorf("others see %s nodes", got)
	}
	api.want("commit", api.older(path+"/commit", statements("MATCH (n:A) RETURN count(n) AS x")), 200, olderBody(one, "", commit+","+lastBookmarks))
	if got := api.count("A"); got != "1" {
		t.Errorf("%s nodes after the commit", got)
	}
	closed(path)
	path = begin(statements("CREATE (:A)"))
	api.want("roll back", api.ask("DELETE", path, ""), 200, olderBody("", "", ""))
	closed(path)
	path = begin("")
	api.want("error", api.older(path, statements("RETURN 1/0 AS x")), 200,
		olderBody(`{"columns":["x"],"data":[]}`, olderError("Neo.ClientError.Statement.ArithmeticError", "/ by zero"), commit))
	closed(path)
	closed(olderPath + "/99999")
	if got := api.older(olderPath+"/abc", ""); got.status != 404 || got.body != errorBody(invalid, "Not Found") {
		t.Errorf("not a number: %d %s", got.status, got.body)
	}
	if got := api.older("/db/nope/tx", ""); got.status != 404 {
		t.Errorf("unknown database: %d %s", got.status, got.body)
	}
	if got := api.count("A"); got != "1" {
		t.Errorf("%s nodes at the end", got)
	}
}

func TestOlderTransactionsEndWhenIdle(t *testing.T) {
	api := newTestAPIWith(t, 200*time.Millisecond)
	path := strings.TrimPrefix(api.older(olderPath, "").header.Get("Location"), api.url)
	if path == "" {
		t.Fatal("no transaction")
	}
	waitUntil(t, "the transaction has ended", func() bool {
		return !strings.Contains(api.query(statement("SHOW TRANSACTIONS YIELD database, currentQuery WHERE currentQuery = '' RETURN database")).body, "neo4j")
	})
	if got := api.older(path+"/commit", ""); got.status != 404 {
		t.Errorf("%d %s", got.status, got.body)
	}
}

func TestOlderTransactionsInUse(t *testing.T) {
	api := newTestAPI(t)
	begin := func() string {
		return strings.TrimPrefix(api.older(olderPath, "").header.Get("Location"), api.url)
	}
	refused := func(code, message string) string {
		return olderBody("", olderError("Neo.ClientError.Transaction."+code, message), "")
	}
	path, slow := begin(), make(chan answer, 1)
	go func() {
		slow <- api.older(path, statements("UNWIND range(1, 1000000000) AS x WITH x % 3 AS y RETURN count(y) AS x"))
	}()
	waitUntil(t, "the query runs", func() bool {
		return strings.Contains(api.query(statement("SHOW TRANSACTIONS YIELD currentQuery")).body, "range(1, 1000000000)")
	})
	api.want("another request", api.older(path, ""), 404, refused("TransactionAccessedConcurrently", "The requested transaction is being used concurrently by another request."))
	api.want("roll back", api.ask("DELETE", path, ""), 200, olderBody("", "", ""))
	if got := <-slow; got.status != 200 || !strings.Contains(got.body, `"errors":[{"code":"Neo.ClientError.Transaction.Terminated","message":"The transaction has been terminated.`) {
		t.Errorf("the query: %d %s", got.status, got.body)
	}
	unknown := refused("TransactionNotFound", "Unrecognized transaction id. Transaction may have timed out and been rolled back.")
	api.want("after that", api.older(path, ""), 404, unknown)

	api.query(statement("CREATE USER other SET PASSWORD 'password' CHANGE NOT REQUIRED"))
	path = begin()
	api.user = "other:password"
	api.want("of another user", api.older(path, ""), 404, unknown)
	api.want("roll back as another user", api.ask("DELETE", path, ""), 404, unknown)
	api.user = "neo4j:password"
	if got := api.older(path+"/commit", ""); got.status != 200 {
		t.Errorf("commit: %d %s", got.status, got.body)
	}
}
