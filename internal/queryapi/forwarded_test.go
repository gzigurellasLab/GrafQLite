package queryapi

import (
	"net"
	"net/http/httptest"
	"strings"
	"testing"
)

// The addresses for clients behind a proxy are those of Neo4j 2026.11.
func TestForwardedAddresses(t *testing.T) {
	trusting := Forwarding{Enabled: true}
	for _, test := range []struct {
		from        Forwarding
		host, proto string
		want        string
	}{
		{trusting, "a.b", "", "http://a.b:7474"},
		{trusting, "a.b:88", "https", "https://a.b:88"},
		{trusting, "a.b, c.d", "", "http://a.b:7474"},
		{trusting, "8.8.8.8", "", "http://8.8.8.8:7474"},
		{trusting, "", "https", "https://server:7474"},
		{trusting, "", "ftp", "http://server:7474"},
		{trusting, "a.b:x", "", "http://server:7474"}, // an error in Neo4j
		{trusting, "a.b/x", "", "http://server:7474"},
		{trusting, "10.1.2.3", "", "http://server:7474"},
		{trusting, "192.168.1.1", "", "http://server:7474"},
		{trusting, "169.254.1.1", "", "http://server:7474"},
		{trusting, "127.0.0.1", "", "http://server:7474"},
		{trusting, "localhost", "", "http://server:7474"},
		{trusting, "[fd00::1]", "", "http://server:7474"},
		{Forwarding{Enabled: true, PrivateHosts: true}, "10.1.2.3", "", "http://10.1.2.3:7474"},
		{Forwarding{Enabled: true, PrivateHosts: true}, "localhost:88", "", "http://localhost:88"},
		{Forwarding{}, "a.b", "https", "http://server:7474"},
		{Forwarding{Enabled: true, Hosts: []string{"a.b"}}, "a.b:88", "", "http://a.b:88"},
		{Forwarding{Enabled: true, Hosts: []string{"a.b"}}, "c.d", "", "http://server:7474"},
		{Forwarding{Enabled: true, Proxies: []string{"192.0.2.1"}}, "a.b", "", "http://a.b:7474"}, // httptest uses this address
		{Forwarding{Enabled: true, Proxies: []string{"192.0.2.2"}}, "a.b", "https", "http://server:7474"},
	} {
		request := httptest.NewRequest("GET", "http://server:7474/", nil)
		request.Header.Set("X-Forwarded-Host", test.host)
		request.Header.Set("X-Forwarded-Proto", test.proto)
		answer := httptest.NewRecorder()
		New(Config{BoltAddress: ":7687", Forwarding: test.from}).ServeHTTP(answer, request)
		host, _, _ := net.SplitHostPort(strings.SplitAfter(test.want, "//")[1])
		if got := answer.Body.String(); !strings.Contains(got, `"query":"`+test.want+"/db/") || !strings.Contains(got, `"bolt_direct":"bolt://`+host+`:7687"`) {
			t.Errorf("%+v, %q %q: want %s, got %s", test.from, test.host, test.proto, test.want, got)
		}
	}
}

func TestOtherOrigin(t *testing.T) {
	answer := httptest.NewRecorder()
	New(Config{AllowOrigin: "https://example.com"}).ServeHTTP(answer, httptest.NewRequest("GET", "/", nil))
	if got := answer.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Errorf("origin %q", got)
	}
}

func TestWithoutStatements(t *testing.T) {
	service := New(Config{BoltAddress: ":7687", WithoutQueryAPI: true, WithoutOlderAPI: true})
	answer := httptest.NewRecorder()
	service.ServeHTTP(answer, httptest.NewRequest("GET", "/", nil))
	if got := answer.Body.String(); strings.Contains(got, `"query`+`"`) || strings.Contains(got, `"query_api"`) || !strings.Contains(got, `"query_api_versions":[]`) {
		t.Errorf("addresses %s", got)
	}
	answer = httptest.NewRecorder()
	service.ServeHTTP(answer, httptest.NewRequest("POST", "/db/neo4j/query/v2", strings.NewReader(statement("RETURN 1"))))
	if answer.Code != 404 {
		t.Errorf("statement: %d %s", answer.Code, answer.Body)
	}
}
