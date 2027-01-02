package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected results are those of Neo4j 2026.11.
func TestDeletedEntities(t *testing.T) {
	const deleted = "CREATE (a:A {k: 1})-[r:R {k: 1}]->(b) DELETE r, a "
	result := run(t, graph.New(), deleted+"SET a.k = 2 SET a = {k: 3} SET a += {k: 4} SET r.k = 5 REMOVE a.k, r.k DELETE a, r "+
		"RETURN a:A, keys(a), properties(a), a IS NULL, type(r), count(*)")
	want := []any{false, []any{}, map[string]any{}, false, "R", int64(1)}
	for i := range want {
		if got := ValueText(result.RawRows[0][i]); got != ValueText(want[i]) {
			t.Errorf("column %d = %s, want %s", i, got, ValueText(want[i]))
		}
	}

	for tail, kind := range map[string]string{
		"RETURN a.k":                    "Node with id 0",
		"RETURN a['k']":                 "Node with id 0",
		"RETURN labels(a)":              "Node with id 0",
		"RETURN r.k":                    "Relationship with id 0",
		"RETURN keys(r)":                "Relationship with id 0",
		"RETURN properties(r)":          "Relationship with id 0",
		"SET a:B":                       "Node with id 0",
		"REMOVE a:A":                    "Node with id 0",
		"CREATE (a)-[:R]->()":           "Node with id 0",
		"MERGE (b)-[:R]->(a)":           "Node with id 0",
		"RETURN toString(a.k)":          "Node with id 0",
		"WITH a WHERE a.k = 1 RETURN 1": "Node with id 0",
	} {
		_, err := Exec(graph.New(), mustParse(t, deleted+tail))
		if want := "cypher: " + kind + " has been deleted in this transaction"; !errors.As(err, new(*DeletedEntityError)) || err.Error() != want {
			t.Errorf("%s: error %v, want %q", tail, err, want)
		} else if status := gqlstatus.Of(err); status == nil || status.Code != "25N13" {
			t.Errorf("%s: status %v", tail, status)
		}
	}
}

func TestDeletedNodesCountOnce(t *testing.T) {
	for _, query := range []string{
		"DETACH DELETE a",
		"DELETE a DETACH DELETE a",
		"DETACH DELETE a DELETE a",
		"DELETE a WITH a DETACH DELETE a",
		"FOREACH (x IN [1, 2] | DELETE a) DETACH DELETE a",
	} {
		g := graph.New()
		g.AllowLateDeletes()
		progress := NewQueryProgress()
		if _, err := ExecParams(g, mustParse(t, "CREATE (a)-[:R]->() "+query), Params{QueryProgressParam: progress}); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		counts := progress.UpdateCounts()
		if counts["nodes-deleted"] != int64(1) || counts["relationships-deleted"] != int64(1) {
			t.Errorf("%s: counts %v, want one node and one relationship", query, counts)
		}
	}
}
