package grafqlite_test

import (
	"context"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func TestResultHasNotifications(t *testing.T) {
	database := open(t)
	for _, test := range []struct {
		query, code, status, severity, category string
		line, column                            int
	}{
		{"RETURN 1", "", "", "", "", 0, 0},
		{"MATCH (n)\nWHERE n:Missing RETURN n", "Neo.ClientNotification.Statement.UnknownLabelWarning", "01N50", "WARNING", "UNRECOGNIZED", 2, 9},
		{"MATCH (n), (m) RETURN count(*)", "Neo.ClientNotification.Statement.CartesianProduct", "03N90", "INFORMATION", "PERFORMANCE", 1, 1},
		{"DROP INDEX missing IF EXISTS", "Neo.ClientNotification.Schema.IndexOrConstraintDoesNotExist", "00NA1", "INFORMATION", "SCHEMA", 0, 0},
	} {
		check := func(result grafqlite.Result, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", test.query, err)
			}
			got := result.Notifications()
			if test.code == "" {
				if len(got) != 0 {
					t.Errorf("%s: %+v", test.query, got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("%s: %+v", test.query, got)
			}
			n := got[0]
			if n.Code != test.code || n.GQLStatus != test.status || n.Severity != test.severity || n.Category != test.category ||
				n.Line != test.line || n.Column != test.column || n.Title == "" || n.Description == "" {
				t.Errorf("%s: %+v", test.query, n)
			}
		}
		check(database.Query(test.query))
		tx, err := database.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		check(tx.Query(test.query))
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	if got := (grafqlite.Result{}).Notifications(); got != nil {
		t.Errorf("no query: %v", got)
	}
}
