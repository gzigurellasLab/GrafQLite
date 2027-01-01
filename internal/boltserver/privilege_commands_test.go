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

func TestErrorsOfPrivilegeCommands(t *testing.T) {
	server, _ := roleServer(t)
	run := outcomes(server, cypher.Params{"nope": "nope", "any": "*"})
	idle := " See Status Codes documentation for more information."
	for _, test := range []struct{ query, want string }{
		{"CREATE ROLE clerk", ""},
		{"CREATE AUTH RULE staff SET CONDITION true", ""},
		{"GRANT ROLE editor TO AUTH RULE staff", ""},
		{"GRANT ACCESS ON DATABASE * TO clerk, nope", "Failed to grant the privilege to role 'nope': Role does not exist. 42001 42N10"},
		{"DENY ACCESS ON DATABASE * TO $nope", "Failed to deny the privilege to role 'nope': Role does not exist. 42001 42N51 42N10"},
		{"DENY READ {a} ON GRAPH * NODE A TO clerk, editor", "Failed to deny the privilege to role 'editor': The role is granted to an auth rule. 42001 22ND1"},
		{"GRANT ACCESS ON DATABASE $any TO clerk", "Parameterized database and graph names do not support wildcards."},
		{"CYPHER 25 REVOKE ACCESS ON DATABASE * FROM $nope", "Failed to revoke the privilege from role 'nope': Role does not exist. 42001 42N51 42N10"},
		{"CYPHER 25 REVOKE ACCESS ON DATABASE neo3j FROM clerk", "Failed to revoke the privilege from role 'clerk': Database 'neo3j' does not exist. 42001 42N00"},
		{"REVOKE GRANT WRITE ON GRAPH * FROM nope, clerk", "01N70 `REVOKE GRANT WRITE ON GRAPH * FROM nope` has no effect. Role does not exist." + noFuture +
			"; 00N71 `REVOKE GRANT WRITE ON GRAPH * FROM clerk` has no effect. The role does not have the privilege." + idle},
		{"REVOKE WRITE ON GRAPH * FROM nope", "01N70 `REVOKE WRITE ON GRAPH * FROM nope` has no effect. Role does not exist." + noFuture},
		{"REVOKE GRANT WRITE ON GRAPH neo3j FROM clerk", "01N70 `REVOKE GRANT WRITE ON GRAPH neo3j FROM clerk` has no effect. Database `neo3j` does not exist." + noFuture},
		{"CYPHER 5 REVOKE GRANT ACCESS ON DATABASE neo3j, neo4j FROM clerk", "01N70 `REVOKE GRANT ACCESS ON DATABASE neo3j FROM clerk` has no effect. Database `neo3j` does not exist." + noFuture +
			"; 00N71 `REVOKE GRANT ACCESS ON DATABASE neo4j FROM clerk` has no effect. The role does not have the privilege." + idle},
		{"REVOKE GRANT CREATE ON GRAPH $any FROM PUBLIC", "01N70 `REVOKE GRANT CREATE ON GRAPH $any FROM PUBLIC` has no effect. Database `*` does not exist." + noFuture},
		{"GRANT START ON DATABASE later TO clerk", ""}, // as an extension
		{"CYPHER 25 REVOKE START ON DATABASE later FROM clerk", ""},
		{"GRANT IMMUTABLE START ON DATABASE * TO clerk", "Failed to grant the privilege to role 'clerk': Immutable privileges can only be changed while authentication is disabled."},
	} {
		if got := run(test.query); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
}
