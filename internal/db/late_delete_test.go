package db

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// As in Neo4j 2026.11, a node can be deleted before its relationships. Only the
// commit checks that none is left.
func TestNodesCanBeDeletedBeforeTheirRelationships(t *testing.T) {
	const setup = "CREATE (:A {k: 1})-[:R {k: 1}]->(:A {k: 2})<-[:R {k: 3}]-(:A {k: 3})"
	for _, tc := range []struct {
		queries    []string
		nodes      int64
		fails      bool
		lastResult any
	}{
		{queries: []string{"MATCH (a:A {k: 1})-[r]->() DELETE a DELETE r"}, nodes: 2},
		{queries: []string{"MATCH (a:A)-[r]->() FOREACH (x IN [a] | DELETE x) DELETE r"}, nodes: 1},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a"}, nodes: 3, fails: true},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a", "MATCH ()-[r]->(b:A) DELETE r"}, nodes: 2},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a", "MATCH (b:A {k: 2}) DETACH DELETE b"}, nodes: 1},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a", "MATCH (:A {k: 2})<-[r {k: 3}]-() DELETE r"}, nodes: 3, fails: true},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a", "MATCH (n) RETURN count(n) AS x"}, nodes: 3, fails: true, lastResult: int64(2)},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a", "MATCH (n:A) WHERE n.k > 0 RETURN count(*) AS x"}, nodes: 3, fails: true, lastResult: int64(2)},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a", "MATCH (:A {k: 2})<-[r]-() RETURN count(r) AS x"}, nodes: 3, fails: true, lastResult: int64(2)},
		{queries: []string{"MATCH (a:A {k: 1}) DELETE a", "MATCH (:A {k: 2})<-[{k: 1}]-(x) RETURN [x:A, x IS NULL, keys(x)] AS x"}, nodes: 3, fails: true, lastResult: []any{false, false, []any{}}},
	} {
		d := openTestDB(t)
		mustQuery(t, d, setup)
		txn := d.BeginWorking()
		var last any
		for _, source := range tc.queries {
			query, err := cypher.Parse(source)
			if err != nil {
				t.Fatal(err)
			}
			result, err := cypher.ExecParams(txn.Work, query, nil)
			if err != nil {
				t.Fatalf("%s: %v", source, err)
			}
			if len(result.RawRows) == 1 {
				last = result.RawRows[0][0]
			}
		}
		if tc.lastResult != nil && cypher.ValueText(last) != cypher.ValueText(tc.lastResult) {
			t.Errorf("%v: %v, want %v", tc.queries, last, tc.lastResult)
		}
		checkLateDelete(t, tc.queries, d.CommitWorking(txn), tc.fails)
		if left, err := d.Query("MATCH (n) RETURN count(n) AS x"); err != nil || left.Rows[0][0] != tc.nodes {
			t.Errorf("%v: %v nodes, %v, want %d", tc.queries, left, err, tc.nodes)
		}
		if len(tc.queries) > 1 {
			continue
		}

		d = openTestDB(t)
		mustQuery(t, d, setup)
		_, err := d.Query(tc.queries[0])
		checkLateDelete(t, tc.queries, err, tc.fails)
	}

	d := openTestDB(t)
	mustQuery(t, d, setup)
	_, err := d.Query("MATCH (a:A {k: 1}) CALL (a) { DELETE a } IN TRANSACTIONS")
	checkLateDelete(t, []string{"CALL IN TRANSACTIONS"}, err, true)
}

func checkLateDelete(t *testing.T, queries []string, err error, fails bool) {
	t.Helper()
	const want = "Cannot delete node<0>, because it still has relationships. To delete this node, you must first delete its relationships."
	var command *CommandError
	switch {
	case !fails && err != nil:
		t.Errorf("%v: %v", queries, err)
	case fails && (!errors.As(err, &command) || command.Code != constraintViolated || command.Message != want || command.GQLStatus().Code != "G1001"):
		t.Errorf("%v: error %v, want %q", queries, err, want)
	}
}
