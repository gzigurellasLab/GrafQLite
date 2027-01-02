package queryapi

import (
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
)

// A client finds the addresses without a login. The names are those of Neo4j.
func TestDiscovery(t *testing.T) {
	connect := func(net.Addr, net.Addr) *boltserver.Connection { panic("no login") }
	for _, test := range []struct {
		config    Config
		url       string
		web, bolt string
	}{
		{Config{BoltAddress: ":7687"}, "http://a.b:7474/", "http://a.b:7474", "a.b:7687"},
		{Config{BoltAddress: ":7687"}, "https://a.b/", "https://a.b", "a.b:7687"},
		{Config{BoltAddress: ":7687"}, "http://[::1]:7474/", "http://[::1]:7474", "[::1]:7687"},
		{Config{BoltAddress: ":7687"}, "http://[::1]/", "http://[::1]", "[::1]:7687"},
		{Config{BoltAddress: "db.example.com:7000"}, "http://a.b:7474/", "http://a.b:7474", "db.example.com:7000"},
		{Config{BoltAddress: ":7687", InCluster: true}, "http://a.b:7474/", "http://a.b:7474", "a.b:7687"},
	} {
		test.config.Connect = connect
		answer := httptest.NewRecorder()
		New(test.config).ServeHTTP(answer, httptest.NewRequest("GET", test.url, nil))
		want := map[string]any{
			"bolt_routing": "neo4j://" + test.bolt, "bolt_direct": "bolt://" + test.bolt,
			"query": test.web + "/db/{databaseName}/query/v2", "query_api": test.web + "/db/{databaseName}/query/v{queryApiMajorVersion}",
			"transaction":        test.web + "/db/{databaseName}/tx",
			"query_api_versions": []any{"2.1"}, "neo4j_version": "2026.11.0", "neo4j_edition": "community",
		}
		if test.config.InCluster {
			want["dbms/cluster"], want["db/cluster"] = test.web+"/dbms/cluster", test.web+"/db/{databaseName}/cluster"
		}
		var got map[string]any
		if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || !maps.EqualFunc(got, want, func(a, b any) bool { return textOfJSON(a) == textOfJSON(b) }) {
			t.Errorf("%s: %v %s\nwant %s", test.url, err, answer.Body, textOfJSON(want))
		}
		if kind, vary := answer.Header().Get("Content-Type"), answer.Header().Get("Vary"); kind != jsonType || vary != "Accept" {
			t.Errorf("type %q, vary %q", kind, vary)
		}
	}
}

func textOfJSON(value any) string {
	text, _ := json.Marshal(value)
	return string(text)
}

func TestDiscoveryRequests(t *testing.T) {
	api := newTestAPI(t)
	api.user = ""
	for _, test := range []struct {
		method, accept string
		want           int
	}{
		{"GET", "*/*", 200}, {"GET", "text/html,*/*;q=0.8", 200}, {"HEAD", "", 200}, {"OPTIONS", "", 200},
		{"GET", "text/plain", http.StatusNotAcceptable}, {"POST", "", http.StatusMethodNotAllowed},
	} {
		got := api.ask(test.method, "/", "", "Accept: "+test.accept)
		if got.status != test.want || got.header.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s %s: %d %v", test.method, test.accept, got.status, got.header)
		}
		if allow := got.header.Get("Allow"); test.want == http.StatusMethodNotAllowed && allow != "GET,OPTIONS" {
			t.Errorf("allowed %q", allow)
		}
	}
}
