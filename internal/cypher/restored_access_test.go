package cypher

import (
	"strings"
	"testing"
)

func TestPrivilegesForARestoredDatabase(t *testing.T) {
	for _, test := range []struct {
		command, want string
		home          bool
	}{
		{"GRANT ACCESS ON DATABASE `films` TO `critic`", "GRANT ACCESS ON DATABASE $database TO `critic`", false},
		{"GRANT ACCESS ON DATABASE films TO critic", "GRANT ACCESS ON DATABASE $database TO critic", false},
		{"GRANT ACCESS ON DATABASE `other` TO `critic`", "", false},
		{"DENY READ {`a ON GRAPH b`} ON GRAPH * NODES `X` TO `critic`", "DENY READ {`a ON GRAPH b`} ON GRAPH $database NODES `X` TO `critic`", false},
		{"GRANT TRAVERSE ON GRAPH `films` FOR (n:A) WHERE n.x = 'ON GRAPH y' TO `critic`", "GRANT TRAVERSE ON GRAPH $database FOR (n:A) WHERE n.x = 'ON GRAPH y' TO `critic`", false},
		{"GRANT IMMUTABLE ACCESS ON DATABASE `films` TO `critic`", "GRANT ACCESS ON DATABASE $database TO `critic`", false},
		{"GRANT MATCH {*} ON HOME GRAPH TO `critic`", "", false},
		{"GRANT MATCH {*} ON HOME GRAPH TO `critic`", "GRANT MATCH {*} ON GRAPH $database TO `critic`", true},
		{"GRANT ACCESS ON HOME DATABASE TO `PUBLIC`", "GRANT ACCESS ON DATABASE $database TO `PUBLIC`", true},
		{"GRANT ROLE MANAGEMENT ON DBMS TO `critic`", "", true},
		{"GRANT LOAD ON ALL DATA TO `critic`", "", true},
		{"GRANT ACCESS ON DATABASE `graph` TO `critic`", "", true},
	} {
		got, named := RestoredPrivilege(test.command, "Films", test.home)
		if got != test.want || named != (got != "" && strings.Contains(strings.ToLower(test.command), "films")) {
			t.Errorf("%s:\n got %s, %t\nwant %s", test.command, got, named, test.want)
		}
	}
	for command, want := range map[string]string{
		"CREATE USER `a b` SET STATUS ACTIVE":              "CREATE USER `a b` IF NOT EXISTS SET STATUS ACTIVE",
		"CREATE ROLE critic":                               "CREATE ROLE critic IF NOT EXISTS",
		"CREATE AUTH RULE r1 SET CONDITION 1 = 1":          "CREATE AUTH RULE r1 IF NOT EXISTS SET CONDITION 1 = 1",
		"CREATE AUTH RULE `USER x` SET CONDITION 'ROLE'=1": "CREATE AUTH RULE `USER x` IF NOT EXISTS SET CONDITION 'ROLE'=1",
	} {
		if got := CreatedIfMissing(command); got != want {
			t.Errorf("got %s\nwant %s", got, want)
		}
	}
}
