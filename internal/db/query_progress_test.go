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
			"database": "gql", "connectionId": "bolt-progress",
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
