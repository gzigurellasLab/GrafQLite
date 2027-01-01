package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestShowPrivilegesOfSeveralUsers(t *testing.T) {
	server, run := roleServer(t)
	run("CREATE ROLE `show as yield where`")
	run("GRANT ROLE `show as yield where` TO ann")
	run("GRANT EXECUTE PROCEDURE db.labels ON DBMS TO `show as yield where`")
	for query, want := range map[string]string{
		"SHOW USER ann, bob PRIVILEGES AS REVOKE COMMANDS WHERE command CONTAINS 'db.labels'": "REVOKE GRANT EXECUTE PROCEDURE db.labels ON DBMS FROM $role [ann]",
		"SHOW USER ann PRIVILEGES\nWHERE action = 'write'":                                    "",
		"SHOW USER bob PRIVILEGES\nYIELD action, segment\nWHERE action = 'write'":             "write NODE(*); write RELATIONSHIP(*)",
		"SHOW ROLE `show as yield where` PRIVILEGES AS COMMANDS":                              "GRANT EXECUTE PROCEDURE db.labels ON DBMS TO `show as yield where`",
		"SHOW ROLES\nAS COMMANDS\nWHERE command ENDS WITH 'where`'":                           "CREATE ROLE `show as yield where`",
		"SHOW USERS\nWHERE user = 'ann'\n":                                                    "ann [reader show as yield where PUBLIC] false false <nil>",
		"SHOW USER // all\n YIELD user ORDER BY user LIMIT 1":                                 "ann",
	} {
		if got := strings.Join(run(query), "; "); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	result, _, err := server.executeAdminQueryWithParams(admin, "SHOW USER $name PRIVILEGES AS COMMANDS WHERE command CONTAINS 'db.labels'", cypher.Params{"name": "ann"})
	if err != nil || result.RowCount() != 1 {
		t.Errorf("name in a parameter: %v %v", result, err)
	}
}

func TestShowCommandsReturnTheirDefaultColumns(t *testing.T) {
	server, _ := roleServer(t)
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	for query, want := range map[string]string{
		"SHOW ROLES AS COMMANDS":                 "[command]",
		"SHOW ROLES WITH USERS AS COMMANDS":      "[command member]",
		"SHOW ROLES WITH AUTH RULES AS COMMANDS": "[command authRule]",
		"SHOW AUTH RULES AS COMMANDS":            "[command]",
		"SHOW USERS WITH AUTH AS COMMANDS":       "[command provider auth]",
		"SHOW AUTH RULES AS COMMANDS YIELD *":    "[command roles]",
	} {
		result, _, err := server.executeAdminQueryWithParams(admin, query, nil)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Columns); got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
}

func TestShowCommandsNeedTheirPrivileges(t *testing.T) {
	server, _ := roleServer(t)
	ann := &connState{principal: "ann", roles: []string{"reader"}}
	for _, query := range []string{
		"SHOW USER", "SHOW ROLE", "SHOW ROLES WITH USERS", "SHOW PRIVILEGE", "SHOW ROLE reader PRIVILEGE", "SHOW AUTH RULE",
		"SHOW USER ann, bob PRIVILEGES", "SHOW USER Ann PRIVILEGES", "SHOW USERS /* */ AS COMMAND", "SHOW SUPPORTED PRIVILEGE",
	} {
		if err := server.authorizeQuery(ann, query); err == nil || !strings.Contains(err.Error(), "requires privilege") {
			t.Errorf("%s: got %v", query, err)
		}
	}
	for _, query := range []string{"SHOW CURRENT USER", "SHOW USER PRIVILEGE", "SHOW USER ann PRIVILEGES AS COMMANDS"} {
		if err := server.authorizeQuery(ann, query); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}
