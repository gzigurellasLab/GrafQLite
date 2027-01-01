package boltserver

import (
	"strings"
	"testing"
)

// Cypher has other spaces than those of ASCII. Commands with them need the
// same privileges.
func TestCommandsWithOtherSpaces(t *testing.T) {
	server, _ := aliasServer(t)
	server.users = map[string]User{"neo4j": {Roles: []string{"admin"}}, "ann": {Roles: []string{"reader"}}}
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	reader := &connState{principal: "ann", roles: []string{"reader"}}
	for _, command := range []string{
		"CREATE ALIAS films FOR DATABASE movies",
		"SHOW ALIASES FOR DATABASE",
		"ALTER ALIAS films SET DATABASE TARGET other",
		"DROP ALIAS films FOR DATABASE",
		"SHOW DATABASES",
		"CREATE ROLE clerk",
		"GRANT WRITE ON GRAPH * TO reader",
		"CREATE AUTH RULE staff SET CONDITION true",
		"STOP DATABASE other",
	} {
		for _, space := range []string{"\u00a0", "\u2003", "\u0085", "\x1c", "\u3000"} {
			if err := server.authorizeQuery(reader, strings.ReplaceAll(command, " ", space)); err == nil {
				t.Errorf("a reader is allowed to run %q", strings.ReplaceAll(command, " ", space))
			}
		}
		if _, handled, err := server.executeAdminQueryWithParams(admin, strings.ReplaceAll(command, " ", "\u00a0"), nil); err != nil || !handled {
			t.Errorf("%s: %v, %v", command, handled, err)
		}
	}
}
