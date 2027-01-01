package boltserver

import (
	"fmt"
	"testing"
)

func TestStatusCheckWithoutACluster(t *testing.T) {
	server, _ := clientServer(t)
	for names, want := range map[string]string{
		"":        "[]",
		"Movies":  "The database 'Movies' has only one primary.",
		"system":  "The database 'system' has only one primary.",
		"nothing": "The database 'nothing' does not exist on this server.",
	} {
		given := []any{}
		if names != "" {
			given = append(given, names)
			want = fmt.Sprintf("[[%s %s]]", names, want)
		}
		rows, err := server.callServerProcedure("", "dbms.cluster.statusCheck", []any{given, nil})
		for i, row := range rows {
			if row[8] != true || row[4] != false {
				t.Errorf("%s: %v", names, row)
			}
			rows[i] = []any{row[0], row[9]}
		}
		if err != nil || fmt.Sprint(rows) != want {
			t.Errorf("%s: got %v, %v, want %s", names, rows, err, want)
		}
	}
}
