package webserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func testServer(t *testing.T) http.Handler {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "graph.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Query(`CREATE (a:Person {name:"Alice", age:30})-[:KNOWS {since:2020}]->(b:Person {name:"Bob"}), (c:Company {name:"Acme"})`); err != nil {
		t.Fatal(err)
	}
	return NewHandler(database)
}

// localRequest is a request to the address that serves the editor.
func localRequest(method, path string, body io.Reader) *http.Request {
	return httptest.NewRequest(method, "http://127.0.0.1:8080"+path, body)
}

func getJSON(t *testing.T, handler http.Handler, path string, value any) {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := localRequest(http.MethodGet, path, nil)
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d body %s", path, recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), value); err != nil {
		t.Fatal(err)
	}
}

func TestBrandAssets(t *testing.T) {
	handler := testServer(t)
	assets := []string{
		"/brand/grafqlite-logo-light.png",
		"/brand/grafqlite-logo-dark.png",
		"/brand/grafqlite-logo-transparent.png",
		"/brand/grafqlite-mark.png",
	}
	for _, path := range assets {
		t.Run(path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, localRequest(http.MethodGet, path, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d body %s", path, recorder.Code, recorder.Body.String())
			}
			if got := recorder.Header().Get("Content-Type"); got != "image/png" {
				t.Fatalf("GET %s: content type %q", path, got)
			}
			if len(recorder.Body.Bytes()) == 0 {
				t.Fatalf("GET %s: empty asset", path)
			}
		})
	}

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, localRequest(http.MethodPost, assets[0], nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST %s: status %d, want %d", assets[0], recorder.Code, http.StatusMethodNotAllowed)
	}
}

func TestBoundedExploreAndNeighbors(t *testing.T) {
	handler := testServer(t)
	var overview overviewResponse
	getJSON(t, handler, "/api/overview", &overview)
	if overview.Nodes != 3 || overview.Relationships != 1 || len(overview.Labels) != 2 {
		t.Fatalf("unexpected overview: %+v", overview)
	}
	var sample struct {
		Graph  graphResponse `json:"graph"`
		Total  int           `json:"total"`
		Offset int           `json:"offset"`
		Limit  int           `json:"limit"`
		More   bool          `json:"hasMore"`
	}
	getJSON(t, handler, "/api/explore?label=Person&limit=1", &sample)
	if len(sample.Graph.Nodes) != 1 || sample.Total != 2 || sample.Offset != 0 || sample.Limit != 1 || !sample.More {
		t.Fatalf("expected bounded sample with more flag: %+v", sample)
	}
	var lastSample struct {
		Graph  graphResponse `json:"graph"`
		Total  int           `json:"total"`
		Offset int           `json:"offset"`
		Limit  int           `json:"limit"`
		More   bool          `json:"hasMore"`
	}
	getJSON(t, handler, "/api/explore?label=Person&offset=1&limit=1", &lastSample)
	if len(lastSample.Graph.Nodes) != 1 || lastSample.Graph.Nodes[0].ID != "1" || lastSample.Total != 2 || lastSample.Offset != 1 || lastSample.Limit != 1 || lastSample.More {
		t.Fatalf("expected final bounded page metadata: %+v", lastSample)
	}
	var fullSample struct {
		Graph graphResponse `json:"graph"`
	}
	getJSON(t, handler, "/api/explore?label=Person&limit=50", &fullSample)
	if len(fullSample.Graph.Relationships) != 1 || fullSample.Graph.Nodes[0].ID != "0" || fullSample.Graph.Relationships[0].Start != "0" {
		t.Fatalf("expected relationships inside sample: %+v", fullSample.Graph)
	}
	var combined struct {
		Graph graphResponse `json:"graph"`
	}
	getJSON(t, handler, "/api/explore?label=Person&label=Company&limit=50", &combined)
	if len(combined.Graph.Nodes) != 3 {
		t.Fatalf("expected OR semantics for multiple labels: %+v", combined.Graph)
	}
	var neighbors struct {
		Graph graphResponse `json:"graph"`
	}
	getJSON(t, handler, "/api/neighbors?id=0&direction=out&limit=50", &neighbors)
	if len(neighbors.Graph.Nodes) != 2 || len(neighbors.Graph.Relationships) != 1 {
		t.Fatalf("unexpected neighbors: %+v", neighbors.Graph)
	}
	var search struct {
		Graph graphResponse `json:"graph"`
	}
	getJSON(t, handler, "/api/explore?q=alice&limit=50", &search)
	if len(search.Graph.Nodes) != 1 || search.Graph.Nodes[0].Properties["name"] != "Alice" {
		t.Fatalf("property search failed: %+v", search.Graph)
	}
	var structured struct {
		Graph graphResponse `json:"graph"`
		Total int           `json:"total"`
	}
	getJSON(t, handler, "/api/explore?q=label:Person+name:alice", &structured)
	if structured.Total != 1 || len(structured.Graph.Nodes) != 1 || structured.Graph.Nodes[0].ID != "0" {
		t.Fatalf("structured property search failed: %+v", structured)
	}
	var byID struct {
		Graph graphResponse `json:"graph"`
	}
	getJSON(t, handler, "/api/explore?q=id:1", &byID)
	if len(byID.Graph.Nodes) != 1 || byID.Graph.Nodes[0].ID != "1" {
		t.Fatalf("structured id search failed: %+v", byID.Graph)
	}
	var byType struct {
		Graph graphResponse `json:"graph"`
	}
	getJSON(t, handler, "/api/explore?q=type:KNOWS", &byType)
	if len(byType.Graph.Nodes) != 2 || len(byType.Graph.Relationships) != 1 || byType.Graph.Relationships[0].Type != "KNOWS" {
		t.Fatalf("relationship type search failed: %+v", byType.Graph)
	}
	var empty struct {
		Graph graphResponse `json:"graph"`
		Total int           `json:"total"`
	}
	getJSON(t, handler, "/api/explore?q=name:nobody", &empty)
	if empty.Total != 0 || len(empty.Graph.Nodes) != 0 {
		t.Fatalf("expected a successful empty search: %+v", empty)
	}
	var connected struct {
		Graph graphResponse `json:"graph"`
		More  bool          `json:"hasMore"`
	}
	getJSON(t, handler, "/api/connected?limit=1", &connected)
	if len(connected.Graph.Nodes) != 2 || len(connected.Graph.Relationships) != 1 || !connected.More {
		t.Fatalf("expected relationship-centered page: %+v", connected)
	}
}

func TestObservedSchemaAndManualMetadata(t *testing.T) {
	handler := testServer(t)
	var response schemaResponse
	getJSON(t, handler, "/api/schema", &response)
	if len(response.Observed.Labels) != 2 {
		t.Fatalf("unexpected observed labels: %+v", response.Observed.Labels)
	}
	var person db.ObservedLabel
	for _, label := range response.Observed.Labels {
		if label.Name == "Person" {
			person = label
		}
	}
	if person.Count != 2 || len(person.Fields) != 2 {
		t.Fatalf("unexpected Person schema: %+v", person)
	}
	var age db.ObservedField
	for _, field := range person.Fields {
		if field.Name == "age" {
			age = field
		}
	}
	if age.Present != 1 || age.Total != 2 || len(age.Types) != 1 || age.Types[0] != "integer" {
		t.Fatalf("expected optional integer age field: %+v", age)
	}

	manual := manualDocument{Version: 1, Labels: map[string]manualLabelDoc{
		"Person": {Description: "People in the graph", Fields: map[string]manualFieldDoc{
			"age": {Description: "Optional age", Type: "integer"},
		}},
	}, Relationships: map[string]manualEntityDoc{}}
	body, _ := json.Marshal(manual)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, localRequest(http.MethodPut, "/api/manual", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("manual save status %d body %s", recorder.Code, recorder.Body.String())
	}
	var saved schemaResponse
	getJSON(t, handler, "/api/schema", &saved)
	if saved.Manual.Labels["Person"].Fields["age"].Description != "Optional age" {
		t.Fatalf("manual metadata did not persist: %+v", saved.Manual)
	}
}

func TestQueryReturnsGraphAndPersistsWrites(t *testing.T) {
	handler := testServer(t)
	body, _ := json.Marshal(map[string]any{"query": "MATCH (n)-[r]->(m) RETURN n, r, m", "params": map[string]any{}})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, localRequest(http.MethodPost, "/api/query", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("query status %d body %s", recorder.Code, recorder.Body.String())
	}
	var result queryResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Graph.Nodes) != 2 || len(result.Graph.Relationships) != 1 || result.Mutated {
		t.Fatalf("unexpected graph query result: %+v", result)
	}

	body, _ = json.Marshal(map[string]any{"query": `MATCH (n:Person) WHERE n.name = "Missing" RETURN n`, "params": map[string]any{}})
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, localRequest(http.MethodPost, "/api/query", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("empty query status %d body %s", recorder.Code, recorder.Body.String())
	}
	var emptyResult queryResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &emptyResult); err != nil {
		t.Fatal(err)
	}
	if len(emptyResult.Rows) != 0 || len(emptyResult.Graph.Nodes) != 0 || len(emptyResult.Graph.Relationships) != 0 || bytes.Contains(recorder.Body.Bytes(), []byte(`"rows":null`)) {
		t.Fatalf("unexpected empty query result: %s", recorder.Body.String())
	}

	body, _ = json.Marshal(map[string]any{"query": "CREATE (n:Person {name:$name})", "params": map[string]any{"name": "Cara"}})
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, localRequest(http.MethodPost, "/api/query", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("write query status %d body %s", recorder.Code, recorder.Body.String())
	}
	var writeResult queryResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &writeResult); err != nil {
		t.Fatal(err)
	}
	if !writeResult.Mutated {
		t.Fatal("write query was not marked mutated")
	}
	if writeResult.CanPage {
		t.Fatal("write query must not be pageable because loading another page would re-run it")
	}
}

func TestRelationshipTypeChangeReplacesRelationship(t *testing.T) {
	handler := testServer(t)
	body, _ := json.Marshal(map[string]any{"type": "FOLLOWS", "properties": map[string]any{"since": 2024}})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, localRequest(http.MethodPatch, "/api/relationships/0", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("relationship type change status %d body %s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ID == "" || response.ID == "0" {
		t.Fatalf("expected replacement relationship id, got %+v", response)
	}
	var result queryResponse
	body, _ = json.Marshal(map[string]any{"query": "MATCH ()-[r]->() RETURN type(r), r.since", "params": map[string]any{}})
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, localRequest(http.MethodPost, "/api/query", bytes.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("relationship verification status %d body %s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Rows[0][0] != "FOLLOWS" {
		t.Fatalf("expected replaced relationship, got %+v", result.Rows)
	}
}

func TestReadOnlyOverviewAndQueryGuard(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "readonly.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Query(`CREATE (:Person {name:"Alice"})`); err != nil {
		t.Fatal(err)
	}
	if err := database.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(database)

	var overview overviewResponse
	getJSON(t, handler, "/api/overview", &overview)
	if !overview.ReadOnly {
		t.Fatal("overview did not report read-only access")
	}

	readBody, _ := json.Marshal(map[string]any{"query": "MATCH (n) RETURN n", "params": map[string]any{}})
	readRecorder := httptest.NewRecorder()
	handler.ServeHTTP(readRecorder, localRequest(http.MethodPost, "/api/query", bytes.NewReader(readBody)))
	if readRecorder.Code != http.StatusOK {
		t.Fatalf("read query status %d body %s", readRecorder.Code, readRecorder.Body.String())
	}

	writeBody, _ := json.Marshal(map[string]any{"query": "CREATE (:Blocked)", "params": map[string]any{}})
	writeRecorder := httptest.NewRecorder()
	handler.ServeHTTP(writeRecorder, localRequest(http.MethodPost, "/api/query", bytes.NewReader(writeBody)))
	if writeRecorder.Code != http.StatusConflict {
		t.Fatalf("write query status %d body %s", writeRecorder.Code, writeRecorder.Body.String())
	}
	if !bytes.Contains(writeRecorder.Body.Bytes(), []byte("read-only database: write queries are not allowed")) {
		t.Fatalf("write query error was not explanatory: %s", writeRecorder.Body.String())
	}
}

func TestQueryPaginationAndServerLimit(t *testing.T) {
	handler := testServer(t)
	postQuery := func(t *testing.T, query string, offset, limit int) queryResponse {
		t.Helper()
		body, err := json.Marshal(queryRequest{Query: query, Offset: offset, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, localRequest(http.MethodPost, "/api/query", bytes.NewReader(body)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("query status %d body %s", recorder.Code, recorder.Body.String())
		}
		var result queryResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	page := postQuery(t, "UNWIND range(1, 5) AS n RETURN n", 2, 2)
	if page.Offset != 2 || page.Limit != 2 || page.TotalRows != 5 || !page.HasMore || !page.CanPage || !page.Truncated || page.ServerLimit != maxQueryRows {
		t.Fatalf("unexpected paginated metadata: %+v", page)
	}
	if len(page.Rows) != 2 || page.Rows[0][0].(float64) != 3 || page.Rows[1][0].(float64) != 4 {
		t.Fatalf("unexpected paginated rows: %+v", page.Rows)
	}

	lastPage := postQuery(t, "UNWIND range(1, 5) AS n RETURN n", 4, 2)
	if lastPage.HasMore || lastPage.Truncated || len(lastPage.Rows) != 1 || lastPage.Rows[0][0].(float64) != 5 {
		t.Fatalf("unexpected final page: %+v", lastPage)
	}

	bounded := postQuery(t, "UNWIND range(1, 1005) AS n RETURN n", 0, 0)
	if len(bounded.Rows) != maxQueryRows || bounded.TotalRows != 1005 || !bounded.HasMore || !bounded.Truncated || bounded.Limit != maxQueryRows {
		t.Fatalf("unexpected server-bounded result: rows=%d response=%+v", len(bounded.Rows), bounded)
	}
}

func TestConcurrentHTTPRequests(t *testing.T) {
	handler := testServer(t)
	server := httptest.NewServer(handler)
	defer server.Close()

	client := server.Client()
	readPaths := []string{
		"/api/overview",
		"/api/schema",
		"/api/explore?limit=50",
		"/api/connected?limit=50",
	}
	errs := make(chan error, 32)
	var wait sync.WaitGroup

	for i := 0; i < 16; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			if index%2 == 0 {
				request, err := http.NewRequest(http.MethodPost, server.URL+"/api/nodes", bytes.NewReader([]byte(fmt.Sprintf(`{"labels":["Concurrent"],"properties":{"id":%d}}`, index))))
				if err != nil {
					errs <- err
					return
				}
				request.Header.Set("Content-Type", "application/json")
				response, err := client.Do(request)
				if err != nil {
					errs <- err
					return
				}
				defer response.Body.Close()
				if response.StatusCode != http.StatusCreated {
					errs <- fmt.Errorf("POST /api/nodes: status %d", response.StatusCode)
				}
				return
			}

			response, err := client.Get(server.URL + readPaths[index%len(readPaths)])
			if err != nil {
				errs <- err
				return
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				errs <- fmt.Errorf("GET %s: status %d", readPaths[index%len(readPaths)], response.StatusCode)
			}
		}(i)
	}

	wait.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
