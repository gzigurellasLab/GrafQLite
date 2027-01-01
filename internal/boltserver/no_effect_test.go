package boltserver

import (
	"strings"
	"testing"
)

func TestCommandsOnRolesWithoutEffect(t *testing.T) {
	server, _ := roleServer(t)
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	for _, setup := range []string{"CREATE USER jane SET PASSWORD 'password'", "CREATE USER `o'neil` SET PASSWORD 'password'", "CREATE ROLE clerk", "GRANT ROLE clerk TO jane", "CREATE AUTH RULE staff SET CONDITION true"} {
		if _, _, err := server.executeAdminQueryWithParams(admin, setup, nil); err != nil {
			t.Fatalf("%s: %v", setup, err)
		}
	}
	for _, test := range []struct{ command, want string }{
		{"GRANT ROLE clerk, reader TO jane", "00N70 `GRANT ROLE clerk TO jane` has no effect. The user already has the role."},
		{"GRANT ROLE clerk TO `o'neil`", ""},
		{"REVOKE ROLE reader, editor FROM `o'neil`", "00N71 `REVOKE ROLE reader FROM `o'neil`` has no effect. The user does not have the role.; 00N71 `REVOKE ROLE editor FROM `o'neil`` has no effect. The user does not have the role."},
		{"REVOKE ROLE reader FROM AUTH RULE staff", "00N71 `REVOKE ROLE reader FROM AUTH RULE staff` has no effect. The auth rule does not have the role."},
		{"GRANT ROLE reader TO AUTH RULE staff", ""},
		{"GRANT ROLE reader TO AUTH RULE staff", "00N70 `GRANT ROLE reader TO AUTH RULE staff` has no effect. The auth rule already has the role."},
		{"GRANT TRAVERSE ON GRAPH * NODE * TO clerk", ""},
		{"GRANT TRAVERSE ON GRAPH * TO clerk", "00N70 `GRANT TRAVERSE ON GRAPH * NODE * TO clerk` has no effect. The role already has the privilege."},
		{"REVOKE DENY TRAVERSE ON GRAPH * NODE * FROM clerk", "00N71 `REVOKE DENY TRAVERSE ON GRAPH * NODE * FROM clerk` has no effect. The role does not have the privilege."},
		{"REVOKE WRITE ON GRAPH * FROM reader", "00N71 `REVOKE GRANT WRITE ON GRAPH * FROM reader` has no effect. The role does not have the privilege.; 00N71 `REVOKE DENY WRITE ON GRAPH * FROM reader` has no effect. The role does not have the privilege."},
		{"REVOKE TRAVERSE ON GRAPH * FROM clerk", ""},
	} {
		result, _, err := server.executeAdminQueryWithParams(admin, test.command, nil)
		if err != nil {
			t.Errorf("%s: %v", test.command, err)
			continue
		}
		var notes []string
		for _, status := range result.Statuses {
			status := status.(map[string]any)
			text := strings.TrimSuffix(status["description"].(string), " See Status Codes documentation for more information.")
			notes = append(notes, status["gql_status"].(string)+" "+status["title"].(string)+" "+text)
		}
		if got := strings.Join(notes, "; "); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.command, got, test.want)
		}
	}
}
