package db

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// A search after a write reads the texts of the written elements, not of all.
func TestFulltextSearchesAfterAWriteReuseTheirIndex(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "UNWIND range(1, 5000) AS i CREATE (a:A {id: i, name: 'word' + i})-[:N {id: i, name: 'word' + i}]->(a)")
	mustQuery(t, d, "CREATE INDEX FOR (a:A) ON (a.id)")
	mustQuery(t, d, "CREATE FULLTEXT INDEX nodes FOR (a:A|B) ON EACH [a.name]")
	mustQuery(t, d, "CREATE FULLTEXT INDEX relationships FOR ()-[r:N]-() ON EACH [r.name]")
	nodes := "CALL db.index.fulltext.queryNodes('nodes', 'other') YIELD node RETURN node.id ORDER BY node.id"
	relationships := "CALL db.index.fulltext.queryRelationships('relationships', 'other') YIELD relationship RETURN relationship.id"
	found := func(run func(string) (*cypher.Result, error), query string) []any {
		t.Helper()
		result, err := run(query)
		if err != nil {
			t.Fatal(err)
		}
		ids := []any{}
		for _, row := range result.Rows {
			ids = append(ids, row...)
		}
		return ids
	}
	found(d.Query, nodes)
	found(d.Query, relationships)
	step := 0
	allocations := testing.AllocsPerRun(1, func() {
		step++
		for _, change := range []struct {
			write     string
			nodes, on []any
		}{
			{"MATCH (a:A {id: 5}) SET a.name = 'other'", []any{int64(5)}, []any{}},
			{"MATCH (a:A {id: 5})-[r:N]->() SET r.name = 'an other'", []any{int64(5)}, []any{int64(5)}},
			{"CREATE (:B {id: 0, name: 'other'})", []any{int64(0), int64(5)}, []any{int64(5)}},
			{"MATCH (b:B) REMOVE b:B", []any{int64(5)}, []any{int64(5)}},
			{"MATCH (b {id: 0}) DELETE b", []any{int64(5)}, []any{int64(5)}},
			{"MATCH (a:A {id: 5})-[r:N]->() SET a.name = null, r = {id: 5}", []any{}, []any{}},
		} {
			mustQuery(t, d, change.write)
			if got := found(d.Query, nodes); !slices.Equal(got, change.nodes) {
				t.Errorf("%s: nodes %v, want %v", change.write, got, change.nodes)
			}
			if got := found(d.Query, relationships); !slices.Equal(got, change.on) {
				t.Errorf("%s: relationships %v, want %v", change.write, got, change.on)
			}
		}
	})
	if allocations > 50_000 {
		t.Errorf("six writes and their searches make %v allocations", allocations)
	}
}

// A transaction finds its own writes between searches, and others do not.
func TestFulltextSearchesInATransaction(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE FULLTEXT INDEX nodes FOR (a:A) ON EACH [a.name]")
	mustQuery(t, d, "CREATE (:A {name: 'first'})")
	search := "CALL db.index.fulltext.queryNodes('nodes', 'first OR second') YIELD node RETURN collect(node.name)"
	result, err := d.Query("MATCH (a:A) SET a.name = 'second' WITH a CALL db.index.fulltext.queryNodes('nodes', 'second') YIELD node " +
		"WITH a, count(*) AS found SET a.name = 'third' WITH a, found CALL db.index.fulltext.queryNodes('nodes', 'second OR third') YIELD node RETURN found, node.name")
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(result.Rows); got != "[[1 third]]" {
		t.Errorf("in the query: %s", got)
	}
	if result, err = d.Query(search); err != nil || fmt.Sprint(result.Rows) != "[[[]]]" {
		t.Errorf("after the query: %v, %v", result.Rows, err)
	}
}
