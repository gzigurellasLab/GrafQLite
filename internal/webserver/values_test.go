package webserver

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// answer sends a request and returns the text of the answer.
func answer(t *testing.T, database *db.DB, method, path, body string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	NewHandler(database).ServeHTTP(recorder, localRequest(method, path, strings.NewReader(body)))
	return recorder.Body.String()
}

func webDatabase(t *testing.T, setup string) *db.DB {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "graph.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Query(setup); err != nil {
		t.Fatal(err)
	}
	return database
}

func TestValuesWithoutJSONType(t *testing.T) {
	database := webDatabase(t, "CREATE ({n: 0.0/0.0, d: date('2020-01-02'), f: 1.0})-[:R {n: -1.0/0.0}]->()")
	for _, path := range []string{"/api/graph", "/api/explore", "/api/connected", "/api/connected?nodes=1", "/api/neighbors?id=0"} {
		got := answer(t, database, "GET", path, "")
		for _, want := range []string{`"n":"NaN"`, `"d":"2020-01-02"`, `"f":1.0`, `"labels":[]`} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %s in %s", path, want, got)
			}
		}
	}
	for body, want := range map[string]string{
		`{"query": "MATCH (n)-[r]->() RETURN n, r"}`:                                `"n":"-Infinity"`,
		`{"query": "CYPHER 25 RETURN vector([1, 2], 2, INT8) AS v"}`:                `"rows":[[{"coordinates":[1,2],"type":"INTEGER8"}]]`,
		`{"query": "CREATE ()"}`:                                                    `"columns":[],"rows":[]`,
		`{"query": "RETURN valueType($a) + $b AS x", "params": {"a": 2.0, "b": 1}}`: `FLOAT NOT NULL1`,
		`{"query": "RETURN $a", "params": {"a": 99999999999999999999}}`:             `"error":"invalid JSON: a: `,
	} {
		if got := answer(t, database, "POST", "/api/query", body); !strings.Contains(got, want) {
			t.Errorf("%s: %s", body, got)
		}
	}
}

func TestEditorUsesDefaultLanguage(t *testing.T) {
	database := webDatabase(t, "CREATE (:A)")
	if err := cypher.SetDefaultLanguage("25"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cypher.SetDefaultLanguage("") })
	if got := answer(t, database, "POST", "/api/query", `{"query": "RETURN coll.max([1, 2]) AS m"}`); !strings.Contains(got, `"rows":[[2]]`) {
		t.Errorf("got %s", got)
	}
	if got := answer(t, database, "POST", "/api/query", `{"query": "RETURN x"}`); !strings.Contains(got, "line 1, column 8") {
		t.Errorf("got %s", got)
	}
}
