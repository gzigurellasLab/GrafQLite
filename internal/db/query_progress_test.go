package db

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestShowTransactionsYieldsCurrentQueryProgress(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	progress := map[string]any{
		"nodesCreated": int64(2), "nodesDeleted": int64(0),
		"relationshipsCreated": int64(1), "relationshipsDeleted": int64(0),
		"propertiesSet": int64(3), "labelsAdded": int64(2),
		"labelsRemoved": int64(0), "fileLinesRead": int64(4),
	}
	params := cypher.Params{
		"__gql.connection": map[string]any{
			"database": "neo4j", "connectionId": "bolt-progress",
			"currentQueryProgress": progress,
		},
	}
	legacy, err := d.QueryParams(`SHOW TRANSACTIONS YIELD *`, params)
	if err != nil {
		t.Fatalf("Cypher 5 SHOW TRANSACTIONS YIELD *: %v", err)
	}
	for _, column := range legacy.Columns {
		if column == "currentQueryProgress" {
			t.Fatal("Cypher 5 exposed the Cypher-25-only currentQueryProgress column")
		}
	}
	if _, err := d.QueryParams(`SHOW TRANSACTIONS YIELD currentQueryProgress RETURN currentQueryProgress`, params); err == nil {
		t.Fatal("Cypher 5 accepted the Cypher-25-only currentQueryProgress column")
	}
	result, err := d.QueryParams(`CYPHER 25 SHOW TRANSACTIONS YIELD currentQueryProgress RETURN currentQueryProgress`, params)
	if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0][0], progress) {
		t.Fatalf("SHOW TRANSACTIONS progress = %#v, err=%v; want %#v", result, err, progress)
	}
}

// A write that conflicts with another commit runs again. Only the attempt that
// commits counts.
func TestQueryProgressCountsARetriedWriteOnce(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query("CREATE (:Retried {value: 0})"); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	name := "test.conflictOnce"
	if err := cypher.RegisterUserFunction(name, "", name+"() :: INTEGER", "", 0, 0, nil, func([]any) (any, error) {
		attempts++
		if attempts == 1 {
			if _, err := database.Query("MATCH (n:Retried) SET n:Other"); err != nil {
				return nil, err
			}
		}
		return int64(2), nil
	}); err != nil {
		t.Fatal(err)
	}
	defer cypher.UnregisterUserFunction(name)

	progress := cypher.NewQueryProgress()
	_, err = database.QueryParams("MATCH (n:Retried) SET n.value = "+name+"(), n:Changed", cypher.Params{cypher.QueryProgressParam: progress})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d; want 2", attempts)
	}
	if got := progress.UpdateCounts()["properties-set"]; got != int64(1) {
		t.Errorf("properties set = %v; want 1", got)
	}
}
