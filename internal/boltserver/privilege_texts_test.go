package boltserver

import (
	"strings"
	"testing"
)

func TestPrivilegeCommandsAreWrittenAsInNeo4j(t *testing.T) {
	server, run := roleServer(t)
	run("CREATE ROLE `my role`")
	for _, command := range []string{
		"DENY LOAD ON CIDR \"127.0.0.1/32\" TO `my role`",
		"DENY READ {ssn} ON GRAPH `neo4j` NODE Patient TO `my role`",
		"GRANT ACCESS ON DATABASE `neo4j` TO `my role`",
		"GRANT ACCESS ON HOME DATABASE TO `my role`",
		"GRANT EXECUTE BOOSTED FUNCTION apoc.any.properties ON DBMS TO `my role`",
		"GRANT EXECUTE FUNCTION * ON DBMS TO `my role`",
		"GRANT IMPERSONATE (bob) ON DBMS TO `my role`",
		"GRANT READ {`first name`} ON GRAPH * NODE `A B` TO `my role`",
		"GRANT SET PASSWORD ON DBMS TO `my role`",
		"GRANT WRITE ON GRAPH * TO `my role`",
	} {
		run(command)
		if got := strings.Join(run("SHOW ROLE `my role` PRIVILEGES AS COMMANDS"), "\n"); got != command {
			t.Errorf("got  %s\nwant %s", got, command)
		}
		revoke := strings.Join(run("SHOW ROLE `my role` PRIVILEGES AS REVOKE COMMANDS"), "\n")
		if want := "REVOKE " + strings.Replace(command, " TO `", " FROM `", 1); revoke != want {
			t.Errorf("got  %s\nwant %s", revoke, want)
		}
		run(revoke)
		if left := server.privilegesOf("my role"); len(left) != 0 {
			t.Errorf("%s left %v", revoke, left)
			run("CREATE OR REPLACE ROLE `my role`")
		}
	}
	if got := strings.Join(run("SHOW ROLE PUBLIC PRIVILEGES AS COMMANDS"), "\n"); !strings.HasSuffix(got, " TO `PUBLIC`") {
		t.Errorf("commands of PUBLIC: %s", got)
	}
}

func TestPrivilegesOfAuthRulesNameTheResource(t *testing.T) {
	_, run := roleServer(t)
	run("CYPHER 25 CREATE AUTH RULE rule SET CONDITION true")
	run("CYPHER 25 GRANT ROLE reader TO AUTH RULE rule")
	got := strings.Join(run("CYPHER 25 SHOW AUTH RULE rule PRIVILEGES YIELD action, resource, segment WHERE action = 'match' RETURN *"), "; ")
	if want := "match all_properties NODE(*); match all_properties RELATIONSHIP(*)"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
