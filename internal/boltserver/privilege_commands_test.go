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
