package boltserver

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRevokePartOfGrant(t *testing.T) {
	_, run := roleServer(t)
	run("CREATE ROLE part")
	privileges := func() string {
		return strings.Join(run("SHOW ROLE part PRIVILEGES AS COMMANDS"), "; ")
	}
	for _, test := range []struct{ change, take, want string }{
		{"GRANT READ {name, age} ON GRAPH * NODES A, B TO `part`", "REVOKE READ {age} ON GRAPH * NODES A FROM `part`",
			"GRANT READ {age} ON GRAPH * NODE B TO `part`; GRANT READ {name} ON GRAPH * NODE A TO `part`; GRANT READ {name} ON GRAPH * NODE B TO `part`"},
		{"DENY TRAVERSE ON GRAPH * ELEMENTS A TO `part`", "REVOKE DENY TRAVERSE ON GRAPH * NODES A FROM `part`",
			"DENY TRAVERSE ON GRAPH * RELATIONSHIP A TO `part`"},
		{"GRANT MATCH {*} ON GRAPH * TO `part`", "REVOKE MATCH {*} ON GRAPH * RELATIONSHIPS * FROM `part`",
			"GRANT MATCH {*} ON GRAPH * NODE * TO `part`"},
		{"GRANT MATCH {*} ON GRAPH * TO `part`", "REVOKE MATCH {*} ON GRAPH * FROM `part`", ""},
		{"GRANT EXECUTE PROCEDURE db.labels, db.info ON DBMS TO `part`", "REVOKE EXECUTE PROCEDURE db.info ON DBMS FROM `part`",
			"GRANT EXECUTE PROCEDURE db.labels ON DBMS TO `part`"},
		{"GRANT IMPERSONATE (ann, bob) ON DBMS TO `part`", "REVOKE IMPERSONATE (ann) ON DBMS FROM `part`",
			"GRANT IMPERSONATE (bob) ON DBMS TO `part`"},
		{"GRANT SHOW SETTING db.*, server.* ON DBMS TO `part`", "REVOKE SHOW SETTING db.* ON DBMS FROM `part`",
			"GRANT SHOW SETTING server.* ON DBMS TO `part`"},
		{"GRANT START ON DATABASES one, two TO `part`", "REVOKE START ON DATABASE `two` FROM `part`",
			"GRANT START ON DATABASE `one` TO `part`"},
		{"GRANT SET LABEL A, B ON GRAPH * TO `part`", "REVOKE SET LABEL A ON GRAPH * FROM `part`",
			"GRANT SET LABEL B ON GRAPH * TO `part`"},
	} {
		run(test.change)
		run(test.take)
		if got := privileges(); got != test.want {
			t.Errorf("%s, %s:\n got %s\nwant %s", test.change, test.take, got, test.want)
		}
		run("CREATE OR REPLACE ROLE part")
	}
}

// Earlier versions stored what one command granted as one privilege.
func TestPrivilegesOfEarlierVersionsAreSplit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	stored := `{"users": {"ann": {}}, "rolePrivileges": {"part": [
		{"effect": "GRANT", "action": "READ", "scope": "GRAPH", "graph": "one, two", "entityKind": "NODE", "elements": ["A"], "properties": ["x", "y"]}]}}`
	if err := os.WriteFile(path, []byte(stored), 0o600); err != nil {
		t.Fatal(err)
	}
	server := &Server{usersPath: path}
	server.loadUsers()
	var got []string
	for _, privilege := range server.privilegesOf("part") {
		got = append(got, fmt.Sprint(privilege.Graph, privilege.Elements, privilege.Properties))
	}
	if want := "one[A] [x] one[A] [y] two[A] [x] two[A] [y]"; strings.Join(got, " ") != want {
		t.Errorf("privileges: %s, want %s", got, want)
	}
}
