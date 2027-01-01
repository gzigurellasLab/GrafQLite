package boltserver

import (
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// changePrivilege executes GRANT, DENY or REVOKE of a privilege.
func changePrivilege(server *Server, query string) error {
	command, err := cypher.ParsePrivilegeCommand(query)
	if err == nil {
		_, err = server.changePrivileges(command, nil)
	}
	return err
}

func privilegeAction(words string) string {
	action, _ := cypher.PrivilegeAction(words)
	return action
}

func privilegeAppliesTo(words, scope string) bool {
	_, scopes := cypher.PrivilegeAction(words)
	return slices.Contains(scopes, scope)
}

func TestPrivilegeCommandsWithParameters(t *testing.T) {
	server, _ := roleServer(t)
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	params := cypher.Params{"db": "neo4j", "role": "clerk", "user": "ann", "range": "10.0.0.0/8", "any": "neo*"}
	execute := func(query string) error {
		_, handled, err := server.executeAdminQueryWithParams(admin, query, params)
		if !handled {
			t.Errorf("%s: not handled", query)
		}
		return err
	}
	for _, query := range []string{
		"CREATE ROLE clerk",
		"GRANT READ {name} ON GRAPH $db NODES A TO $role",
		"GRANT ACCESS ON DATABASE $db TO $role",
		"DENY SHOW TRANSACTION ($user) ON DATABASE * TO $role",
		"GRANT LOAD ON CIDR $range TO $role",
		"GRANT START ON DATABASE $db TO $role",
		"REVOKE START ON DATABASE $db FROM $role",
	} {
		if err := execute(query); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	var got []string
	for _, row := range server.showPrivilegeCommands([]string{"clerk"}, false, false).Rows {
		got = append(got, row[0].(string))
	}
	want := []string{
		"DENY SHOW TRANSACTION (ann) ON DATABASE * TO `clerk`",
		"GRANT ACCESS ON DATABASE `neo4j` TO `clerk`",
		"GRANT LOAD ON CIDR \"10.0.0.0/8\" TO `clerk`",
		"GRANT READ {name} ON GRAPH `neo4j` NODE A TO `clerk`",
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	err := execute("GRANT ACCESS ON DATABASE $any TO clerk")
	if err == nil || err.Error() != "Parameterized database and graph names do not support wildcards." {
		t.Errorf("a parameter with a wildcard: %v", err)
	}
	if err := execute("GRANT ACCESS ON DATABASE $missing TO clerk"); err == nil {
		t.Error("a missing parameter is accepted")
	}
}

func TestShownPrivilegesCanRunAgain(t *testing.T) {
	server, _ := roleServer(t)
	shown := func() (commands []string) {
		for _, row := range server.showPrivilegeCommands([]string{"reader"}, false, false).Rows {
			commands = append(commands, row[0].(string))
		}
		return commands
	}
	initial := shown()
	for _, command := range []string{
		"GRANT EXECUTE PROCEDURE `a b`.c, d.?e*, `x``y.z`.f ON DBMS TO reader",
		"GRANT EXECUTE BOOSTED FUNCTION `my-app`.* ON DBMS TO reader",
		"GRANT SHOW SETTING `a-b`.*, db.* ON DBMS TO reader",
		"GRANT IMPERSONATE (`a b`) ON DBMS TO reader",
		"GRANT SET LABEL `A B` ON GRAPH * TO reader",
		"GRANT TRAVERSE ON GRAPH * FOR (`n m`:`A B` {`a b`: 1}) TO reader",
	} {
		if err := changePrivilege(server, command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	before := shown()
	for _, command := range before {
		if slices.Contains(initial, command) {
			continue
		}
		if err := changePrivilege(server, "REVOKE "+command[:len(command)-len(" TO `reader`")]+" FROM reader"); err != nil {
			t.Errorf("%s: %v", command, err)
		}
	}
	if left := shown(); !slices.Equal(left, initial) {
		t.Errorf("REVOKE of the shown commands leaves %q", left)
	}
}
