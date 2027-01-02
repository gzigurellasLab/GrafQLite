package queryapi

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

const (
	plainJSON = "application/json"
	invalid   = "Neo.ClientError.Request.Invalid"
)

// testAPI is the Query API of a server with the user neo4j.
type testAPI struct {
	t    *testing.T
	url  string
	user string // with the password
}

func newTestAPI(t *testing.T) *testAPI {
	t.Helper()
	return newTestAPIWith(t, time.Minute)
}

// newTestAPIWith returns an API that ends idle transactions after a time.
func newTestAPIWith(t *testing.T, idle time.Duration) *testAPI {
	t.Helper()
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	server := boltserver.NewServerWithManagerUsers(manager, "test", map[string]boltserver.User{
		"neo4j": {Password: "password", Roles: []string{"admin"}},
	})
	listener := httptest.NewServer(New(Config{Connect: server.Connect, Idle: idle, OlderIdle: idle, BoltAddress: ":7687"}))
	t.Cleanup(listener.Close)
	return &testAPI{t, listener.URL, "neo4j:password"}
}

type answer struct {
	status   int
	header   http.Header
	body     string // without the parts that differ each time
	original string
}

// these parts of an answer differ each time.
var varying = []struct {
	pattern *regexp.Regexp
	with    string
}{
	{regexp.MustCompile(`"bookmarks":\["[^"]+"\]`), `"bookmarks":["B"]`},
	{regexp.MustCompile(`,"resultAvailableAfter":\d+,"resultConsumedAfter":\d+`), ""},
	{regexp.MustCompile(`"transaction":\{"id":"\w{16}","expires":"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ"\}`), `"transaction":{"id":"T","expires":"E"}`},
	{regexp.MustCompile(`"gql1:[^"]+:(\d+)"`), `"id $1"`},
}

// ask sends a request. Headers are like "Accept: text/plain".
func (a *testAPI) ask(method, path, body string, headers ...string) answer {
	a.t.Helper()
	request, err := http.NewRequest(method, a.url+path, strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	if user, password, given := strings.Cut(a.user, ":"); given {
		request.SetBasicAuth(user, password)
	}
	request.Header.Set("Content-Type", plainJSON)
	for _, header := range headers {
		name, value, _ := strings.Cut(header, ": ")
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		a.t.Fatal(err)
	}
	defer response.Body.Close()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	got := answer{response.StatusCode, response.Header, string(text), string(text)}
	for _, part := range varying {
		got.body = part.pattern.ReplaceAllString(got.body, part.with)
	}
	return got
}

func (a *testAPI) query(body string, headers ...string) answer {
	a.t.Helper()
	return a.ask("POST", "/db/neo4j/query/v2", body, headers...)
}

// statement returns a request with a statement.
func statement(text string) string {
	quoted, _ := json.Marshal(text)
	return `{"statement":` + string(quoted) + `}`
}

func (a *testAPI) want(what string, got answer, status int, body string) {
	a.t.Helper()
	if got.status != status || got.body != body {
		a.t.Errorf("%s: %d %s\nwant %d %s", what, got.status, got.body, status, body)
	}
}

func errorBody(code, message string) string {
	quoted, _ := json.Marshal(message)
	return `{"errors":[{"code":"` + code + `","message":` + string(quoted) + `}]}`
}

// The answers are those of Neo4j 2026.11.
func TestPlainValues(t *testing.T) {
	api := newTestAPI(t)
	api.query(statement("CREATE (:A {id: 1, s: 'x'})-[:R {w: 1}]->(:A:B)"))
	for query, want := range map[string]string{
		"RETURN 1 AS a, true AS b, null AS c, 'é\"\\u0001/<' AS d":      `"a","b","c","d"],"values":[[1,true,null,"é\"\u0001/<"]]},"queryType":"r"`,
		"RETURN 0.001 AS a, 0.0009 AS b, 1e7 AS c, -0.0 AS d, 1.0 AS e": `"a","b","c","d","e"],"values":[[0.001,9.0E-4,1.0E7,-0.0,1.0]]},"queryType":"r"`,
		"RETURN 1.0/0 AS a, -1.0/0 AS b, 0.0/0 AS c":                    `"a","b","c"],"values":[["Infinity","-Infinity","NaN"]]},"queryType":"r"`,
		"RETURN {b: [1, 2.5], a: null} AS m":                            `"m"],"values":[[{"a":null,"b":[1,2.5]}]]},"queryType":"r"`,
		"RETURN date('2015-03-26') AS a, localtime('12:50') AS b, time('12:50:35.556+01:00') AS c, localdatetime('2015-07-04T19:32') AS d": `"a","b","c","d"],"values":[["2015-03-26","12:50:00","12:50:35.556+01:00","2015-07-04T19:32:00"]]},"queryType":"r"`,
		"RETURN datetime('2015-11-21T21:40:32.142[Antarctica/Troll]') AS a, duration('P1Y14DT16H12M3.5S') AS b":                            `"a","b"],"values":[["2015-11-21T21:40:32.142Z","P1Y14DT16H12M3.5S"]]},"queryType":"r"`,
		"RETURN point({longitude: 1, latitude: 2, height: 3}) AS a, point({x: 1, y: 2.5}) AS b":                                            `"a","b"],"values":[["SRID=4979;POINT Z (1.0 2.0 3.0)","SRID=7203;POINT (1.0 2.5)"]]},"queryType":"r"`,
		"CYPHER 25 RETURN vector([1, 2.5], 2, FLOAT32) AS a, vector([1, 2], 2, INT8) AS b":                                                 `"a","b"],"values":[[[1.0,2.5],[1,2]]]},"queryType":"r"`,
		"MATCH (n:B) RETURN n": `"n"],"values":[[{"elementId":"id 1","labels":["A","B"],"properties":{}}]]},"queryType":"r"`,
		"MATCH p = (:B)<--() RETURN p": `"p"],"values":[[[{"elementId":"id 1","labels":["A","B"],"properties":{}},` +
			`{"elementId":"id 0","startNodeElementId":"id 0","endNodeElementId":"id 1","type":"R","properties":{"w":1}},` +
			`{"elementId":"id 0","labels":["A"],"properties":{"id":1,"s":"x"}}]]]},"queryType":"r"`,
		"UNWIND range(1, 3) AS i RETURN i": `"i"],"values":[[1],[2],[3]]},"queryType":"r"`,
		"CREATE (:C)":                      `],"values":[]},"queryType":"w"`,
		"CREATE (n:C) RETURN 1 AS x":       `"x"],"values":[[1]]},"queryType":"rw"`,
		"MATCH (n:B {w: 1}) RETURN n":      `"n"],"values":[]},"queryType":"r"`,
		"CREATE INDEX FOR (n:C) ON (n.i)":  `],"values":[]},"queryType":"s"`,
	} {
		api.want(query, api.query(statement(query)), 202, `{"data":{"fields":[`+want+`,"bookmarks":["B"]}`)
	}
	got := api.query(statement("RETURN 1"))
	if got.header.Get("Content-Type") != plainJSON || got.header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("headers %v", got.header)
	}
}

func TestParameters(t *testing.T) {
	api := newTestAPI(t)
	for parameter, want := range map[string]string{
		`5`: `5,"INTEGER NOT NULL"`, `-9223372036854775808`: `-9223372036854775808,"INTEGER NOT NULL"`,
		`1e2`: `100.0,"FLOAT NOT NULL"`, `1.0`: `1.0,"FLOAT NOT NULL"`, `"a\u00e9"`: `"aé","STRING NOT NULL"`, `null`: `null,"NULL"`,
		`[1, 2.0, null, {"a": "b"}]`: `[1,2.0,null,{"a":"b"}],"LIST<INTEGER | FLOAT | MAP> NOT NULL"`, `true`: `true,"BOOLEAN NOT NULL"`,
	} {
		got := api.query(`{"statement":"RETURN $p AS p, valueType($p) AS t","parameters":{"p":` + parameter + `}}`)
		api.want(parameter, got, 202, `{"data":{"fields":["p","t"],"values":[[`+want+`]]},"queryType":"r","bookmarks":["B"]}`)
	}
}

func TestErrors(t *testing.T) {
	api := newTestAPI(t)
	one := statement("RETURN 1")
	badRequest := errorBody(invalid, "Bad Request")
	for _, test := range []struct {
		name string
		got  answer
		want int
		body string
	}{
		{"syntax", api.query(statement("RETURN oops")), 400, errorBody("Neo.ClientError.Statement.SyntaxError", "Variable `oops` not defined (line 1, column 8 (offset: 7))\n\"RETURN oops\"\n        ^")},
		{"running", api.query(statement("RETURN 1/0 AS x")), 202, `{"data":{"fields":["x"],"values":[]},"errors":[{"code":"Neo.ClientError.Statement.ArithmeticError","message":"/ by zero"}]}`},
		{"missing parameter", api.query(statement("RETURN $a")), 400, errorBody("Neo.ClientError.Statement.ParameterMissing", "Expected parameter(s): a")},
		{"no statement", api.query(`{"parameters":{}}`), 400, errorBody(invalid, "statement cannot be null or empty")},
		{"empty statement", api.query(`{"statement":""}`), 400, errorBody(invalid, "statement cannot be null or empty")},
		{"no body", api.query(""), 400, errorBody(invalid, "statement cannot be null or empty")},
		{"no JSON", api.query(`{"statement"`), 400, badRequest},
		{"list", api.query("[]"), 400, badRequest},
		{"unknown field", api.query(`{"statement":"RETURN 1","other":1}`), 400, badRequest},
		{"wrong parameters", api.query(`{"statement":"RETURN 1","parameters":[]}`), 400, badRequest},
		{"large number", api.query(`{"statement":"RETURN 1","parameters":{"a":12345678901234567890}}`), 400, badRequest},
		{"no database", api.ask("POST", "/db/nope/query/v2", one), 404, errorBody("Neo.ClientError.Database.DatabaseNotFound", "Graph not found: nope")},
		{"no such path", api.ask("GET", "/db/neo4j/query/v3", ""), 404, errorBody(invalid, "Not Found")},
		{"method", api.ask("GET", "/db/neo4j/query/v2", ""), 405, errorBody(invalid, "Method Not Allowed")},
		{"wanted type", api.query(one, "Accept: text/plain"), 406, errorBody(invalid, "Not Acceptable")},
		{"sent type", api.query(one, "Content-Type: text/plain"), 415, errorBody(invalid, "Unsupported Media Type")},
	} {
		api.want(test.name, test.got, test.want, test.body)
		if got := test.got.header.Get("Content-Type"); got != plainJSON {
			t.Errorf("%s: type %q", test.name, got)
		}
	}
	for _, accept := range []string{"*/*", "application/*", "text/html, application/json;q=0.9", ""} {
		if got := api.query(one, "Accept: "+accept); got.status != 202 {
			t.Errorf("Accept: %s: %d %s", accept, got.status, got.body)
		}
	}
	if got := api.query(one, "Content-Type: application/json; charset=utf-8"); got.status != 202 {
		t.Errorf("type with a character set: %d %s", got.status, got.body)
	}
}

func TestLogins(t *testing.T) {
	api := newTestAPI(t)
	one := statement("RETURN 1")
	for _, test := range []struct {
		name, user, header string
		want               int
		code, message      string
	}{
		{"wrong password", "neo4j:nope", "X-None: ", 401, "Neo.ClientError.Security.Unauthorized", "The client is unauthorized due to authentication failure."},
		{"no login", "", "X-None: ", 401, "Neo.ClientError.Security.Unauthorized", "No authentication header supplied."},
		{"unknown scheme", "", "Authorization: Digest abc", 400, "Neo.ClientError.Request.InvalidFormat", "Invalid authentication header."},
		{"no base64", "", "Authorization: Basic !!", 400, "Neo.ClientError.Request.InvalidFormat", "Invalid authentication header."},
		{"wrong token", "", "Authorization: Bearer abc", 401, "Neo.ClientError.Security.Unauthorized", "The client is unauthorized due to authentication failure."},
	} {
		api.user = test.user
		got := api.query(one, test.header)
		api.want(test.name, got, test.want, errorBody(test.code, test.message))
		if challenged := got.header.Get("WWW-Authenticate") == `Basic realm="Neo4j", Bearer realm="Neo4j"`; challenged != (test.want == 401) {
			t.Errorf("%s: headers %v", test.name, got.header)
		}
	}
}

// A page of another site may use the API with a login, as with Neo4j.
func TestPreflight(t *testing.T) {
	api := newTestAPI(t)
	api.user = ""
	got := api.ask("OPTIONS", "/db/neo4j/query/v2", "", "Origin: http://example.com", "Access-Control-Request-Method: POST", "Access-Control-Request-Headers: authorization")
	if got.status != 200 || got.header.Get("Allow") != "POST,OPTIONS" || got.header.Get("Access-Control-Allow-Origin") != "*" ||
		got.header.Get("Access-Control-Allow-Methods") != "POST" || got.header.Get("Access-Control-Allow-Headers") != "authorization" {
		t.Errorf("%d %v", got.status, got.header)
	}
}

// The query ends when its client is gone.
func TestClientLeaves(t *testing.T) {
	api := newTestAPI(t)
	body := statement("UNWIND range(1, 100000) AS a CALL (a) { UNWIND range(1, 10000) AS b WITH b WHERE b < 0 RETURN count(*) AS c } RETURN sum(c) AS endless")
	connection, err := net.Dial("tcp", strings.TrimPrefix(api.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(connection, "POST /db/neo4j/query/v2 HTTP/1.1\r\nHost: x\r\nAuthorization: Basic bmVvNGo6cGFzc3dvcmQ=\r\nContent-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
	running := func() bool {
		return strings.Contains(api.query(statement("SHOW TRANSACTIONS YIELD currentQuery WHERE currentQuery ENDS WITH 'AS endless' RETURN count(*) AS c")).body, "[[1]]")
	}
	waitUntil(t, "the query runs", running)
	_ = connection.Close()
	waitUntil(t, "the query has ended", func() bool { return !running() })
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not true: " + what)
		}
	}
}
