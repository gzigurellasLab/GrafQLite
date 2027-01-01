package webserver

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestRequestsOfOtherSites(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "web.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	handler := NewHandler(database)
	for _, test := range []struct {
		name, method, host string
		headers            map[string]string
		allowed            bool
	}{
		{"a program", "POST", "127.0.0.1:8080", nil, true},
		{"the editor", "POST", "127.0.0.1:8080", map[string]string{"Origin": "http://127.0.0.1:8080", "Sec-Fetch-Site": "same-origin"}, true},
		{"the editor at localhost", "POST", "localhost:8080", map[string]string{"Origin": "http://localhost:8080"}, true},
		{"the editor over IPv6", "POST", "[::1]:8080", map[string]string{"Origin": "http://[::1]:8080"}, true},
		{"a form of another site", "POST", "127.0.0.1:8080", map[string]string{"Origin": "https://example.com", "Sec-Fetch-Site": "cross-site", "Content-Type": "text/plain"}, false},
		{"another site in an old browser", "POST", "127.0.0.1:8080", map[string]string{"Origin": "https://example.com"}, false},
		{"another local server", "POST", "127.0.0.1:8080", map[string]string{"Origin": "http://127.0.0.1:3000", "Sec-Fetch-Site": "same-site"}, false},
		{"a sandboxed page", "POST", "127.0.0.1:8080", map[string]string{"Origin": "null"}, false},
		{"a name that points to this machine", "POST", "example.com:8080", map[string]string{"Origin": "http://example.com:8080", "Sec-Fetch-Site": "same-origin"}, false},
		{"reading with such a name", "GET", "example.com:8080", map[string]string{"Sec-Fetch-Site": "same-origin"}, false},
		{"a name that starts like an address", "GET", "127.0.0.1.example.com:8080", nil, false},
		{"reading as the editor", "GET", "127.0.0.1:8080", map[string]string{"Sec-Fetch-Site": "same-origin"}, true},
		{"a link to the editor", "GET", "localhost:8080", map[string]string{"Sec-Fetch-Site": "cross-site"}, true},
	} {
		path, body := "/api/query", `{"query": "CREATE (:Written) RETURN 1"}`
		if test.method == "GET" {
			path, body = "/api/graph", ""
		}
		before := database.Stats().Nodes
		request := httptest.NewRequest(test.method, path, strings.NewReader(body))
		request.Host = test.host
		for name, value := range test.headers {
			request.Header.Set(name, value)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if allowed := response.Code == http.StatusOK; allowed != test.allowed || !allowed && response.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", test.name, response.Code, response.Body)
		}
		if wrote := database.Stats().Nodes != before; wrote != (test.allowed && test.method == "POST") {
			t.Errorf("%s: wrote %t", test.name, wrote)
		}
		if response.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: other sites can show the editor in a frame", test.name)
		}
		if policy := response.Header().Get("Content-Security-Policy"); !strings.HasPrefix(policy, "default-src 'self';") {
			t.Errorf("%s: policy %q", test.name, policy)
		}
	}
}
