package webserver

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestHTTPAPIIsDocumented compares the routes with docs/http-api.md: the API is
// stable from 1.0.
func TestHTTPAPIIsDocumented(t *testing.T) {
	text, err := os.ReadFile("../../docs/http-api.md")
	if err != nil {
		t.Fatal(err)
	}
	var documented, served []string
	for _, heading := range regexp.MustCompile("(?m)^### `([A-Z]+ /api/.*)`$").FindAllStringSubmatch(string(text), -1) {
		documented = append(documented, heading[1])
	}
	for pattern := range routes {
		if strings.Contains(pattern, " /api/") {
			served = append(served, pattern)
		}
	}
	slices.Sort(documented)
	slices.Sort(served)
	if !slices.Equal(documented, served) {
		t.Errorf("documented %q\nserved %q", documented, served)
	}
}

func TestErrorsOfTheHTTPAPI(t *testing.T) {
	database := webDatabase(t, "CREATE (:A)")
	for _, test := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"POST", "/api/query", `{"query": "RETURN 1 AS"}`, 400, `{"error":"Invalid input '': expected an identifier (line 1, column 12 (offset: 11))\n\"RETURN 1 AS\"\n            ^","code":"Neo.ClientError.Statement.SyntaxError"}`},
		{"POST", "/api/query", `{"query": "RETURN 1/0"}`, 400, `{"error":"/ by zero","code":"Neo.ClientError.Statement.ArithmeticError"}`},
		{"POST", "/api/query", `{"query": ""}`, 400, `{"error":"query cannot be empty"}`},
		{"POST", "/api/query", `{"other": 1}`, 400, `{"error":"invalid JSON: json: unknown field \"other\""}`},
		{"PATCH", "/api/nodes/7", `{"labels": []}`, 404, `{"error":"node 7 not found"}`},
		{"PATCH", "/api/nodes/x", `{}`, 400, `"error":"invalid element id`},
		{"DELETE", "/api/query", ``, 405, ``},
		{"GET", "/api/unknown", ``, 404, ``},
		{"GET", "/other", ``, 404, ``},
	} {
		recorder := httptest.NewRecorder()
		NewHandler(database).ServeHTTP(recorder, localRequest(test.method, test.path, strings.NewReader(test.body)))
		if recorder.Code != test.status || !strings.Contains(recorder.Body.String(), test.want) {
			t.Errorf("%s %s %s: %d %s", test.method, test.path, test.body, recorder.Code, recorder.Body)
		}
		if recorder.Code == http.StatusMethodNotAllowed && recorder.Header().Get("Allow") == "" {
			t.Errorf("%s %s: no Allow header", test.method, test.path)
		}
	}
}
