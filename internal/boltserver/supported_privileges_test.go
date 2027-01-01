package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The example of the operations manual, with the privileges only GrafQLite has.
func TestSupportedPrivilegesAreListedOnce(t *testing.T) {
	_, run := roleServer(t)
	got := strings.Join(run("SHOW SUPPORTED PRIVILEGES YIELD * ORDER BY action DESC LIMIT 14 RETURN action"), ", ")
	want := "write secrets, write, user metadata management, user management, traverse, transaction management, " +
		"terminate transactions, stop, start, show user metadata, show user credentials, show user, show transactions, show settings"
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	seen := map[string]any{}
	for _, row := range showSupportedPrivileges().Rows {
		action, _ := cypher.PrivilegeAction(row[0].(string))
		if action == "" {
			continue
		}
		key := fmt.Sprint(action, row[1], row[2])
		if seen[key] != nil {
			t.Errorf("%v and %v are the same privilege", seen[key], row[0])
		}
		seen[key] = row[0]
	}
}
