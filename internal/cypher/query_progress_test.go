package cypher

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestQueryProgressTracksGraphMutationsAndCSVRows(t *testing.T) {
	g := graph.New()
	progress := NewQueryProgress()
	params := Params{QueryProgressParam: progress}
	queries := []string{
		`CREATE (a:A {name: "Ada"})-[:KNOWS {since: 2020}]->(b:B)`,
		`MATCH (a:A)-[:KNOWS]->(b:B) CREATE (a)-[:LIKES]->(b)`,
		`MATCH (a:A) SET a.active = true, a:Current:Current`,
		`MATCH (a:A) SET a.name = null`,
		`MATCH (a:A) REMOVE a.active`,
		`MATCH (a:A) SET a = {fresh: 1, name: "Ada"}`,
		`MATCH (a:A) SET a = {}`,
		`MATCH (a:A) REMOVE a:Current`,
		`MATCH (a:A)-[r:KNOWS]->() DELETE r`,
		`MATCH (a:A) DETACH DELETE a`,
	}
	for _, query := range queries {
		if _, err := ExecParams(g, mustParseT(t, query), params); err != nil {
			t.Fatalf("execute %q: %v", query, err)
		}
	}
	csvPath := filepath.Join(t.TempDir(), "progress.csv")
	if err := os.WriteFile(csvPath, []byte("name\nAda\nGrace\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, mustParseT(t, `LOAD CSV WITH HEADERS FROM $file AS row RETURN row.name`), Params{
		"file": csvPath, QueryProgressParam: progress,
	}); err != nil {
		t.Fatalf("LOAD CSV for progress: %v", err)
	}
	want := map[string]any{
		"nodesCreated": int64(2), "nodesDeleted": int64(1),
		"relationshipsCreated": int64(2), "relationshipsDeleted": int64(2),
		"propertiesSet": int64(9), "labelsAdded": int64(3),
		"labelsRemoved": int64(1), "fileLinesRead": int64(3),
		"transactionsStarted": int64(0), "transactionsCommitted": int64(0),
		"transactionsRolledBack": int64(0),
	}
	if got := progress.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("query progress = %#v, want %#v", got, want)
	}
}

func TestQueryProgressTracksTransactionalSubqueryOutcomes(t *testing.T) {
	progress := NewQueryProgress()
	query := mustParseT(t, `UNWIND [1, 0, 2] AS x CALL (x) { CREATE (:BatchProgress {x: x}) RETURN 1 / x AS value } IN TRANSACTIONS OF 1 ROW ON ERROR CONTINUE REPORT STATUS AS status RETURN x, status.committed`)
	if _, err := ExecParams(graph.New(), query, Params{QueryProgressParam: progress}); err != nil {
		t.Fatalf("execute transactional query: %v", err)
	}
	got := progress.Snapshot()
	for metric, want := range map[string]any{
		"nodesCreated":        int64(2),
		"transactionsStarted": int64(3), "transactionsCommitted": int64(2),
		"transactionsRolledBack": int64(1),
	} {
		if got[metric] != want {
			t.Errorf("%s = %#v, want %#v (all metrics: %#v)", metric, got[metric], want, got)
		}
	}
}
