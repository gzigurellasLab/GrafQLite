package boltserver

import (
	"fmt"
	"testing"
)

func TestDebugPrivilege(t *testing.T) {
	_, run := roleServer(t)
	run("CREATE ROLE queryDebugger")
	for _, step := range []struct{ command, shown string }{
		{"CYPHER 25 GRANT DEBUG ON DBMS TO queryDebugger", "[GRANT DEBUG ON DBMS TO `queryDebugger`]"},
		{"CYPHER 25 DENY DEBUG ON DBMS TO queryDebugger", "[DENY DEBUG ON DBMS TO `queryDebugger` GRANT DEBUG ON DBMS TO `queryDebugger`]"},
		{"CYPHER 25 REVOKE GRANT DEBUG ON DBMS FROM queryDebugger", "[DENY DEBUG ON DBMS TO `queryDebugger`]"},
		{"CYPHER 25 REVOKE DEBUG ON DBMS FROM queryDebugger", "[]"},
	} {
		run(step.command)
		if got := fmt.Sprint(run("SHOW ROLE queryDebugger PRIVILEGES AS COMMANDS")); got != step.shown {
			t.Errorf("%s: got %s, want %s", step.command, got, step.shown)
		}
	}
	if got := fmt.Sprint(run("SHOW SUPPORTED PRIVILEGES YIELD action, target, scope, qualifier WHERE action = 'debug' RETURN target, scope, qualifier")); got != "[dbms <nil> <nil>]" {
		t.Errorf("supported privileges: %s", got)
	}
	if !privilegeActionCovers("ALL DBMS PRIVILEGES", "DEBUG") {
		t.Error("ALL DBMS PRIVILEGES does not include DEBUG")
	}
}
