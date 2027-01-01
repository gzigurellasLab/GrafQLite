package queryapi

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const jsonLines = "application/jsonl"

// lines returns a stream with a header, the events of a statement, and an end.
func lines(header string, rest ...string) string {
	return `{"$event":"Header","_body":{` + header + "}}\n" + strings.Join(rest, "\n") + "\n"
}

func event(kind, body string) string { return `{"$event":"` + kind + `","_body":` + body + "}" }

// The events are those of Neo4j 2026.11, without spaces between them.
func TestEvents(t *testing.T) {
	api := newTestAPI(t)
	const accept = "Accept: " + jsonLines
	byZero := `[{"code":"Neo.ClientError.Statement.ArithmeticError","message":"/ by zero"}]`
	got := api.query(statement("UNWIND [1, 2] AS x RETURN x, 'a' AS y"), accept)
	api.want("rows", got, 202, lines(`"fields":["x","y"]`, event("Record", `[1,"a"]`), event("Record", `[2,"a"]`), event("Summary", `{"queryType":"r","bookmarks":["B"]}`)))
	if kind := got.header.Get("Content-Type"); kind != jsonLines {
		t.Errorf("type %q", kind)
	}
	api.want("no columns", api.query(statement("CREATE (:A)"), accept), 202, lines(`"fields":[]`, event("Summary", `{"queryType":"w","bookmarks":["B"]}`)))
	api.want("counters", api.query(`{"statement":"RETURN 1 AS x","includeCounters":true}`, accept), 202,
		lines(`"fields":["x"]`, event("Record", "[1]"), event("Summary", "{"+countersOf(nil)+`,"queryType":"r","bookmarks":["B"]}`)))
	api.want("error while it runs", api.query(statement("RETURN 1/0 AS x"), accept), 202, lines(`"fields":["x"]`, event("Error", byZero)))
	api.want("error before", api.query(statement("RETURN $a"), accept), 400,
		event("Error", `[{"code":"Neo.ClientError.Statement.ParameterMissing","message":"Expected parameter(s): a"}]`)+"\n")
	for _, version := range []string{".v1.0", ".v1.1", ".v1.2"} {
		got := api.query(statement("RETURN 1 AS x"), "Accept: "+typedJSON+version+"+jsonl")
		api.want("with types", got, 202, lines(`"fields":["x"]`, event("Record", `[{"$type":"Integer","_value":"1"}]`), event("Summary", `{"queryType":"r","bookmarks":["B"]}`)))
	}
	got = api.query(statement("CYPHER 25 RETURN 1 AS x, vector([1], 1, INT64) AS y"), "Accept: "+typedJSON+".v1.0+jsonl")
	api.want("unknown type", got, 202, lines(`"fields":["x","y"]`, event("Record", `[{"$type":"Integer","_value":"1"}]`), event("Error", `[{"code":"Neo.ClientError.Request.Invalid","message":"Type VECTOR is not supported."}]`)))

	transaction := `"transaction":{"id":"T","expires":"E"}`
	path := api.begin("")
	api.want("statement", api.ask("POST", path, statement("RETURN 1 AS x"), accept), 202, lines(`"fields":["x"]`, event("Record", "[1]"), event("Summary", `{"queryType":"r",`+transaction+"}")))
	api.want("keep open", api.ask("POST", path, "", accept), 202, lines("", event("Summary", "{"+transaction+"}")))
	api.want("commit", api.ask("POST", path+"/commit", "", accept), 202, lines("", event("Summary", `{"bookmarks":["B"]}`)))
	api.want("roll back", api.ask("DELETE", api.begin(""), "", accept), 200, lines("", event("Summary", "{}")))
	if got := api.query(statement("RETURN 1"), "Content-Type: "+jsonLines); got.status != 415 {
		t.Errorf("as the type of a request: %d", got.status)
	}
}

// A short text does not wait for more.
func TestStreamSendsShortTexts(t *testing.T) {
	received := make(chan bool)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		out := &stream{out: bufio.NewWriter(w), control: http.NewResponseController(w)}
		defer out.close()
		for range 2 {
			_, _ = io.WriteString(out, "a\n")
			select {
			case <-received:
			case <-time.After(10 * time.Second):
				t.Error("the client got nothing")
			}
		}
		_, _ = io.WriteString(out, "end\n")
	}))
	defer server.Close()
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	read := bufio.NewScanner(response.Body)
	for read.Scan() && read.Text() == "a" {
		received <- true
	}
	if read.Text() != "end" {
		t.Errorf("last line %q", read.Text())
	}
}
