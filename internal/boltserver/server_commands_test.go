package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestServerCommandsWithParameters(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	server := NewServerWithManager(manager, "test")
	cs := &connState{database: "neo4j"}
	params := cypher.Params{"old": "one", "new": "two", "address": "127.0.0.1:1", "options": map[string]any{"modeConstraint": "PRIMARY", "tags": []any{"a"}}}
	for _, step := range []struct{ query, want string }{
		{"CREATE SERVER $old ADDRESS $address", "one Free NONE []"},
		{"ENABLE /* now */ SERVER $old OPTIONS $options // all of them", "one Enabled PRIMARY [a]"},
		{"ALTER SERVER \"one\" SET OPTIONS {modeConstraint: 'SECONDARY', tags: [$new]};", "one Enabled SECONDARY [two]"},
		{"RENAME SERVER $old TO $new", "two Enabled SECONDARY [two]"},
		{"DRYRUN DEALLOCATE DATABASE FROM SERVERS 'two', $new", "two Enabled SECONDARY [two]"},
		{"DEALLOCATE DATABASES FROM SERVER $new", "two Deallocated SECONDARY [two]"},
		{"DROP SERVER $new", "two Dropped SECONDARY [two]"},
	} {
		if _, err := server.executeQuery(cs, step.query, params); err != nil {
			t.Fatalf("%s: %v", step.query, err)
		}
		result, err := server.executeQuery(cs, "SHOW SERVERS YIELD name, state, modeConstraint, tags, address WHERE address = '127.0.0.1:1' RETURN name, state, modeConstraint, tags", nil)
		if err != nil || result.RowCount() != 1 {
			t.Fatalf("after %s: %v, %v", step.query, result, err)
		}
		if got := fmt.Sprintf("%v %v %v %v", result.Rows[0]...); got != step.want {
			t.Errorf("after %s: %s, want %s", step.query, got, step.want)
		}
	}
	if _, err := server.executeQuery(cs, "DROP SERVER $nope", nil); boltErrorCode(err) != "Neo.ClientError.Statement.ParameterMissing" {
		t.Errorf("DROP SERVER $nope: %v", err)
	}
	if _, err := server.executeQuery(cs, "SHOW SERVER 'a'", nil); boltErrorCode(err) != "Neo.ClientError.Statement.SyntaxError" || !strings.Contains(err.Error(), "Invalid input ''a'': expected 'WHERE', 'YIELD' or <EOF>") {
		t.Errorf("SHOW SERVER 'a': %v", err)
	}
	if _, err := server.executeQuery(cs, "CREATE server = (:Path)-[:OF]->(:Name)", nil); err != nil {
		t.Errorf("a path called server: %v", err)
	}
}
