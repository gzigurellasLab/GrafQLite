package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// changeRoles executes a command on roles.
func changeRoles(server *Server, query string) error {
	command, err := cypher.ParseRoleCommand(query)
	if err == nil {
		_, err = server.changeRoles(command, nil)
	}
	return err
}

const noFuture = " Make sure nothing is misspelled. This notification will become an error in a future major version. See Status Codes documentation for more information."

// outcomes returns a function that executes a command as an administrator and
// tells its error or its notifications.
func outcomes(server *Server, params cypher.Params) func(query string) string {
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	return func(query string) string {
		result, handled, err := server.executeAdminQueryWithParams(admin, query, params)
		if !handled {
			return "not handled"
		}
		if err != nil {
			text := err.Error()
			for status := gqlstatus.Of(err); status != nil; status = status.Cause {
				text += " " + status.Code
			}
			return text
		}
		var notes []string
		for _, status := range result.Statuses {
			status := status.(map[string]any)
			notes = append(notes, status["gql_status"].(string)+" "+status["title"].(string)+" "+status["description"].(string))
		}
		return strings.Join(notes, "; ")
	}
}

func TestErrorsOfRoleCommands(t *testing.T) {
	server, _ := roleServer(t)
	params := cypher.Params{"new": "clerk", "nope": "nope", "ann": "ann"}
	run := outcomes(server, params)
	for _, test := range []struct{ query, want string }{
		{"CREATE ROLE $new", ""},
		{"CREATE ROLE $new", "Failed to create the specified role 'clerk': Role already exists. 42001 42N13"},
		{"CREATE ROLE a AS COPY OF $nope", "Failed to create a role as copy of 'nope': Role does not exist. 42001 42N51 42N10"},
		{"DROP ROLE nope", "Failed to delete the specified role 'nope': Role does not exist. 42001 42N10"},
		{"DROP ROLE $nope", "Failed to delete the specified role 'nope': Role does not exist. 42001 42N51 42N10"},
		{"RENAME ROLE nope TO b", "Failed to rename the specified role 'nope' to 'b': The role 'nope' does not exist. 42001 42N10"},
		{"RENAME ROLE clerk TO reader", "Failed to rename the specified role 'clerk' to 'reader': Role 'reader' already exists. 42001 42N13"},
		{"CREATE AUTH RULE staff SET CONDITION true", ""},
		{"GRANT ROLES clerk, reader TO $ann, bob", "00N70 `GRANT ROLE reader TO ann` has no effect. The user already has the role. See Status Codes documentation for more information."},
		{"GRANT ROLE clerk TO USER neo4j", ""},
		{"GRANT ROLE nope TO ann", "Failed to grant role 'nope' to user 'ann': Role does not exist. 42001 42N10"},
		{"GRANT ROLE clerk TO $nope", "Failed to grant role 'clerk' to user 'nope': User does not exist. 42001 42N51 42N09"},
		{"GRANT ROLE clerk TO AUTH RULE nope", "Failed to grant role 'clerk' to auth rule 'nope': Auth rule does not exist. 42001 42NAD"},
		{"CYPHER 25 REVOKE ROLE nope FROM ann", "Failed to revoke role 'nope' from user 'ann': Role does not exist. 42001 42N10"},
		{"CYPHER 25 REVOKE ROLE clerk FROM nope", "Failed to revoke role 'clerk' from user 'nope': User does not exist. 42001 42N09"},
		{"CYPHER 5 REVOKE ROLES nope, clerk FROM ann", "01N70 `REVOKE ROLE nope FROM ann` has no effect. Role does not exist." + noFuture},
		{"REVOKE ROLE clerk FROM ann, nope", "00N71 `REVOKE ROLE clerk FROM ann` has no effect. The user does not have the role. See Status Codes documentation for more information.; " +
			"01N70 `REVOKE ROLE clerk FROM nope` has no effect. User does not exist." + noFuture},
		{"REVOKE ROLE clerk FROM AUTH RULE nope", "01N70 `REVOKE ROLE clerk FROM AUTH RULE nope` has no effect. Auth rule does not exist." + noFuture},
		{"DENY TRAVERSE ON GRAPH * TO clerk", ""},
		{"GRANT ROLE clerk TO AUTH RULE staff", "Failed to grant role 'clerk' to auth rule 'staff': The role has denied privileges. 42001 22ND2"},
	} {
		got := run(test.query)
		if got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
	if user, _ := server.lookupUser("ann"); strings.Join(user.Roles, " ") != "reader" {
		t.Errorf("roles of ann: %v", user.Roles)
	}
	if user, _ := server.lookupUser("bob"); strings.Join(user.Roles, " ") != "editor clerk reader" {
		t.Errorf("roles of bob: %v", user.Roles)
	}
}
