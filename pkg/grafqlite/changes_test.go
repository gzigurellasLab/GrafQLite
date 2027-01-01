package grafqlite_test

import (
	"context"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func TestResultCountsChanges(t *testing.T) {
	database := open(t)
	steps := []struct {
		query string
		want  grafqlite.Changes
	}{
		{"CREATE (:A:B {x: 1})-[:R {y: 1}]->(:A)", grafqlite.Changes{NodesCreated: 2, RelationshipsCreated: 1, PropertiesSet: 2, LabelsAdded: 3}},
		{"MATCH (n:A) RETURN n", grafqlite.Changes{}},
		{"MATCH (n:B) SET n.x = 2, n:C REMOVE n:B", grafqlite.Changes{PropertiesSet: 1, LabelsAdded: 1, LabelsRemoved: 1}},
		{"UNWIND range(1, 5) AS i CALL (i) { CREATE (:D {i: i}) } IN TRANSACTIONS OF 2 ROWS", grafqlite.Changes{NodesCreated: 5, PropertiesSet: 5, LabelsAdded: 5}},
		{"CREATE INDEX a FOR (n:A) ON (n.x)", grafqlite.Changes{IndexesAdded: 1}},
		{"DROP INDEX a", grafqlite.Changes{IndexesRemoved: 1}},
		{"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.x IS UNIQUE", grafqlite.Changes{ConstraintsAdded: 1}},
		{"CREATE CONSTRAINT c IF NOT EXISTS FOR (n:A) REQUIRE n.x IS UNIQUE", grafqlite.Changes{}},
		{"DROP CONSTRAINT c", grafqlite.Changes{ConstraintsRemoved: 1}},
		{"MATCH (n) DETACH DELETE n", grafqlite.Changes{NodesDeleted: 7, RelationshipsDeleted: 1}},
	}
	for _, step := range steps {
		result, err := database.Query(step.query)
		if err != nil {
			t.Fatalf("%s: %v", step.query, err)
		}
		if result.Changes != step.want || result.Changes.Any() != (step.want != grafqlite.Changes{}) {
			t.Errorf("%s: %+v, want %+v", step.query, result.Changes, step.want)
		}
	}
	err := database.Transaction(context.Background(), func(tx *grafqlite.Tx) error {
		for i := range 2 {
			result, err := tx.Query("CREATE (:A)")
			if err != nil {
				return err
			}
			if want := (grafqlite.Changes{NodesCreated: 1, LabelsAdded: 1}); result.Changes != want {
				t.Errorf("query %d of a transaction: %+v", i, result.Changes)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
