package cypher

import (
	"reflect"
	"strings"
	"testing"
)

// The errors are those of Neo4j 2026.11, without the names of privileges that
// its manual does not describe.
func TestErrorsOfPrivilegeCommands(t *testing.T) {
	for _, test := range [][2]string{
		{"GRANT READ", "Invalid input '': expected '{' (line 1, column 11 (offset: 10))"},
		{"GRANT READ {", "Invalid input '': expected an identifier or '*' (line 1, column 13 (offset: 12))"},
		{"GRANT READ {a", "Invalid input '': expected ',' or '}' (line 1, column 14 (offset: 13))"},
		{"GRANT READ {a,} ON GRAPH * TO r", "Invalid input '}': expected an identifier (line 1, column 15 (offset: 14))"},
		{"GRANT READ {*}", "Invalid input '': expected 'ON' (line 1, column 15 (offset: 14))"},
		{"GRANT READ {*, a} ON GRAPH * TO r", "Invalid input ',': expected '}' (line 1, column 14 (offset: 13))"},
		{"GRANT READ {*} ON", "Invalid input '': expected 'GRAPH', 'HOME GRAPH' or 'GRAPHS' (line 1, column 18 (offset: 17))"},
		{"GRANT READ {*} ON DATABASE * TO r", "Invalid input 'DATABASE': expected 'GRAPH', 'HOME GRAPH' or 'GRAPHS' (line 1, column 19 (offset: 18))"},
		{"GRANT READ {*} ON GRAPH", "Invalid input '': expected a database name, a parameter or '*' (line 1, column 24 (offset: 23))"},
		{"GRANT READ {*} ON GRAPH a b TO r", "Invalid input 'b': expected a database name, ',', 'ELEMENT', 'ELEMENTS', 'FOR', 'NODE', 'NODES', 'RELATIONSHIP' or 'RELATIONSHIPS' (line 1, column 27 (offset: 26))"},
		{"GRANT READ {*} ON GRAPH a, * TO r", "Invalid input '*': expected a database name or a parameter (line 1, column 28 (offset: 27))"},
		{"GRANT READ {*} ON GRAPH * r", "Invalid input 'r': expected 'ELEMENT', 'ELEMENTS', 'FOR', 'NODE', 'NODES', 'RELATIONSHIP' or 'RELATIONSHIPS' (line 1, column 27 (offset: 26))"},
		{"GRANT READ {*} ON GRAPH * TO", "Invalid input '': expected a parameter or an identifier (line 1, column 29 (offset: 28))"},
		{"GRANT READ {*} ON GRAPH * TO r s", "Invalid input 's': expected ',' or <EOF> (line 1, column 32 (offset: 31))"},
		{"GRANT READ {*} ON HOME DATABASE TO r", "Invalid input 'DATABASE': expected 'GRAPH' (line 1, column 24 (offset: 23))"},
		{"GRANT READ {*} ON GRAPH * NODE", "Invalid input '': expected an identifier or '*' (line 1, column 31 (offset: 30))"},
		{"GRANT READ {*} ON GRAPH * NODES B, * TO r", "Invalid input '*': expected an identifier (line 1, column 36 (offset: 35))"},
		{"GRANT READ {*} ON GRAPH * NODES A B TO r", "Invalid input 'B': expected ',' or 'TO' (line 1, column 35 (offset: 34))"},
		{"GRANT READ {*} ON GRAPH * FOR", "Invalid input '': expected '(' (line 1, column 30 (offset: 29))"},
		{"GRANT READ {*} ON GRAPH * FOR (n:A) WHERE n.a = 1", "Invalid input '': expected an expression or 'TO' (line 1, column 50 (offset: 49))"},
		{"GRANT WRITE ON GRAPH * NODES A TO r", "Invalid input 'NODES': expected 'TO' (line 1, column 24 (offset: 23))"},
		{"DENY MERGE {*} ON GRAPH * TO r", "`DENY MERGE` is not supported. Use `DENY SET PROPERTY` and `DENY CREATE` instead. (line 1, column 1 (offset: 0))"},
		{"GRANT DELETE ON GRAPH * FOR (n) WHERE n.a = 1 TO r", "DELETE is not supported for property value access rules. (line 1, column 1 (offset: 0))"},
		{"GRANT SET", "Invalid input '': expected 'AUTH', 'DATABASE', 'LABEL', 'PASSWORD', 'PASSWORDS', 'PROPERTY' or 'USER' (line 1, column 10 (offset: 9))"},
		{"GRANT SET LABEL", "Invalid input '': expected an identifier or '*' (line 1, column 16 (offset: 15))"},
		{"GRANT SET LABEL A", "Invalid input '': expected ',' or 'ON' (line 1, column 18 (offset: 17))"},
		{"GRANT SET PROPERTY", "Invalid input '': expected '{' (line 1, column 19 (offset: 18))"},
		{"GRANT SET USER", "Invalid input '': expected 'HOME DATABASE', 'METADATA' or 'STATUS' (line 1, column 15 (offset: 14))"},
		{"GRANT SET DATABASE", "Invalid input '': expected 'ACCESS' or 'DEFAULT LANGUAGE' (line 1, column 19 (offset: 18))"},
		{"GRANT SET DATABASE DEFAULT", "Invalid input '': expected 'LANGUAGE' (line 1, column 27 (offset: 26))"},
		{"GRANT SET DATABASE ACCESS ON GRAPH * TO r", "Invalid input 'GRAPH': expected 'DATABASE', 'HOME DATABASE', 'DATABASES' or 'DBMS' (line 1, column 30 (offset: 29))"},
		{"GRANT REMOVE", "Invalid input '': expected 'LABEL', 'PRIVILEGE' or 'ROLE' (line 1, column 13 (offset: 12))"},
		{"GRANT ALL", "Invalid input '': expected 'DATABASE', 'DBMS', 'GRAPH', 'ON' or 'PRIVILEGES' (line 1, column 10 (offset: 9))"},
		{"GRANT ALL ON", "Invalid input '': expected 'DATABASE', 'DATABASES', 'DBMS', 'GRAPH', 'GRAPHS' or 'HOME' (line 1, column 13 (offset: 12))"},
		{"GRANT ALL ON HOME x", "Invalid input 'x': expected 'DATABASE' or 'GRAPH' (line 1, column 19 (offset: 18))"},
		{"GRANT ALL GRAPH PRIVILEGES ON DATABASE * TO r", "Invalid input 'DATABASE': expected \"GRAPH\" (line 1, column 31 (offset: 30))"},
		{"GRANT ACCESS ON", "Invalid input '': expected 'DATABASE', 'HOME DATABASE' or 'DATABASES' (line 1, column 16 (offset: 15))"},
		{"GRANT ACCESS ON HOME", "Invalid input '': expected 'DATABASE' (line 1, column 21 (offset: 20))"},
		{"GRANT ACCESS ON DATABASE *", "Invalid input '': expected 'TO' (line 1, column 27 (offset: 26))"},
		{"GRANT ACCESS ON DATABASE a.", "Invalid input '': expected an identifier (line 1, column 28 (offset: 27))"},
		{"GRANT ACCESS ON DATABASE $p x", "Invalid input 'x': expected ',' or 'TO' (line 1, column 29 (offset: 28))"},
		{"GRANT CREATE NEW", "Invalid input '': expected 'LABEL', 'LABELS', 'NAME', 'NAMES', 'NODE', 'PROPERTY', 'RELATIONSHIP', 'TYPE' or 'TYPES' (line 1, column 17 (offset: 16))"},
		{"GRANT TRANSACTION", "Invalid input '': expected '(', 'MANAGEMENT' or 'ON' (line 1, column 18 (offset: 17))"},
		{"GRANT TRANSACTION MANAGEMENT () ON DATABASE * TO r", "Invalid input ')': expected a parameter, an identifier or '*' (line 1, column 31 (offset: 30))"},
		{"GRANT TRANSACTION MANAGEMENT (a ON DATABASE * TO r", "Invalid input 'ON': expected ')' or ',' (line 1, column 33 (offset: 32))"},
		{"GRANT SHOW", "Invalid input '': expected 'ALIAS', 'CONSTRAINT', 'CONSTRAINTS', 'INDEX', 'INDEXES', 'PRIVILEGE', 'ROLE', 'AUTH RULE', 'SERVER', 'SERVERS', 'SETTING', 'SETTINGS', 'TRANSACTION', 'TRANSACTIONS' or 'USER' (line 1, column 11 (offset: 10))"},
		{"GRANT SHOW ROLE", "Invalid input '': expected 'ON DBMS' (line 1, column 16 (offset: 15))"},
		{"GRANT SHOW ROLE ON", "Invalid input '': expected 'DBMS' (line 1, column 19 (offset: 18))"},
		{"GRANT SHOW ROLE ON DATABASE * TO r", "Invalid input 'DATABASE': expected 'DBMS' (line 1, column 20 (offset: 19))"},
		{"GRANT SHOW USER", "Invalid input '': expected 'CREDENTIALS', 'ON DBMS' or 'METADATA' (line 1, column 16 (offset: 15))"},
		{"GRANT AUTH", "Invalid input '': expected 'RULE' (line 1, column 11 (offset: 10))"},
		{"GRANT RENAME", "Invalid input '': expected 'ROLE', 'AUTH RULE' or 'USER' (line 1, column 13 (offset: 12))"},
		{"GRANT IMPERSONATE", "Invalid input '': expected '(' or 'ON DBMS' (line 1, column 18 (offset: 17))"},
		{"GRANT EXECUTE", "Invalid input '': expected 'ADMIN', 'ADMINISTRATOR', 'BOOSTED', 'FUNCTION', 'FUNCTIONS', 'PROCEDURE', 'PROCEDURES' or 'USER' (line 1, column 14 (offset: 13))"},
		{"GRANT EXECUTE BOOSTED", "Invalid input '': expected 'FUNCTION', 'FUNCTIONS', 'PROCEDURE', 'PROCEDURES' or 'USER' (line 1, column 22 (offset: 21))"},
		{"GRANT EXECUTE PROCEDURE", "Invalid input '': expected an identifier, '*', '.' or '?' (line 1, column 24 (offset: 23))"},
		{"GRANT EXECUTE PROCEDURE * ON DATABASE * TO r", "Invalid input '': expected an identifier, '*', ',', '.', '?' or 'ON DBMS' (line 1, column 45 (offset: 44))"},
		{"GRANT LOAD", "Invalid input '': expected 'ON' (line 1, column 11 (offset: 10))"},
		{"GRANT LOAD ON", "Invalid input '': expected 'CIDR', 'ALL DATA' or 'URL' (line 1, column 14 (offset: 13))"},
		{"GRANT LOAD ON ALL", "Invalid input '': expected 'DATA' (line 1, column 18 (offset: 17))"},
		{"GRANT LOAD ON CIDR a TO r", "Invalid input 'a': expected a parameter or a string (line 1, column 20 (offset: 19))"},
		{"GRANT LOAD ON URL 'x' TO r", "LOAD privileges with a URL pattern are not currently supported (line 1, column 1 (offset: 0))"},
		{"DENY ROLE a TO r", "Invalid input 'a': expected 'MANAGEMENT' (line 1, column 11 (offset: 10))"},
		{"REVOKE GRANT ROLE a FROM r", "Invalid input 'a': expected 'MANAGEMENT' (line 1, column 19 (offset: 18))"},
		{"REVOKE ACCESS ON DATABASE *", "Invalid input '': expected 'FROM' (line 1, column 28 (offset: 27))"},
		{"GRANT READ {*} ON GRAPH * FOR (n:A) WHERE TO r", "Invalid input 'TO': expected an expression (line 1, column 43 (offset: 42))"},
	} {
		_, err := ParsePrivilegeCommand(test[0])
		if err == nil {
			t.Errorf("%s: no error", test[0])
			continue
		}
		place, _ := ErrorPlace(err, test[0])
		if got, _, _ := strings.Cut(strings.TrimPrefix(err.Error(), "cypher: ")+place, "\n"); got != test[1] {
			t.Errorf("%s:\n got %s\nwant %s", test[0], got, test[1])
		}
	}
}

func TestParsePrivilegeCommand(t *testing.T) {
	name := func(text string) CommandText { return CommandText{text: text} }
	parameter := func(name string) CommandText { return CommandText{parameter: name} }
	roles := []CommandText{name("r")}
	for query, want := range map[string]PrivilegeCommand{
		"GRANT READ {a, `b c`} ON GRAPHS a.b, $g NODES A, `B``C` TO r, $r;": {Verb: "GRANT", Action: "READ", Properties: []string{"a", "b c"},
			Scope: "GRAPH", On: []CommandText{name("a.b"), parameter("g")}, Entity: "NODE", Elements: []string{"A", "B`C"}, Roles: []CommandText{name("r"), parameter("r")}},
		"revoke immutable deny match {*} on home graph for (n:A {to: 1}) where n.to = ' TO ' from r": {Verb: "REVOKE", Effect: "DENY", Immutable: true,
			Action: "MATCH", Properties: []string{"*"}, Scope: "GRAPH", Home: true, Pattern: "(n:A {to: 1}) where n.to = ' TO '", Roles: roles},
		"GRANT SET LABEL A, B ON GRAPH * TO r": {Verb: "GRANT", Action: "SET LABEL", Labels: []string{"A", "B"}, Scope: "GRAPH", Roles: roles},
		"DENY SHOW TRANSACTIONS (a, $u) ON DATABASE neo4j TO r": {Verb: "DENY", Action: "SHOW TRANSACTION", Users: []CommandText{name("a"), parameter("u")},
			Scope: "DATABASE", On: []CommandText{name("neo4j")}, Roles: roles},
		"GRANT IMPERSONATE (*) ON DBMS TO r":                         {Verb: "GRANT", Action: "IMPERSONATE", AllUsers: true, Scope: "DBMS", Roles: roles},
		"GRANT ALL PRIVILEGES ON DATABASES * TO r":                   {Verb: "GRANT", Action: "ALL DATABASE PRIVILEGES", Scope: "DATABASE", Roles: roles},
		"GRANT EXECUTE USER FUNCTIONS a.*, b . `c d`?x ON DBMS TO r": {Verb: "GRANT", Action: "EXECUTE USER DEFINED FUNCTION", Names: []string{"a.*", "b.`c d`?x"}, Scope: "DBMS", Roles: roles},
		"GRANT LOAD ON CIDR $c TO r":                                 {Verb: "GRANT", Action: "LOAD", Scope: "FILE", CIDR: &CommandText{parameter: "c"}, Roles: roles},
		"GRANT ROLE MANAGEMENT ON DBMS TO r":                         {Verb: "GRANT", Action: "ROLE MANAGEMENT", Scope: "DBMS", Roles: roles},
		// Ours.
		"GRANT READ SECRETS {vault-key, b} ON DBMS TO r": {Verb: "GRANT", Action: "READ SECRETS", Properties: []string{"vault-key", "b"}, Scope: "DBMS", Roles: roles},
		"REVOKE ACCESS ON HOME DATABASE TO r":            {Verb: "REVOKE", Action: "ACCESS", Scope: "DATABASE", Home: true, Roles: roles},
		"GRANT READ ON GRAPH my-graph*, *x TO r":         {Verb: "GRANT", Action: "READ", Scope: "GRAPH", On: []CommandText{name("my-graph*"), name("*x")}, Roles: roles},
		"GRANT SHOW SETTINGS ON DBMS TO r":               {Verb: "GRANT", Action: "SHOW SETTING", Names: []string{"*"}, Scope: "DBMS", Roles: roles},
	} {
		got, err := ParsePrivilegeCommand(query)
		if err != nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("%s:\n got %+v, %v\nwant %+v", query, got, err, want)
		}
	}
	for _, query := range []string{"MATCH (grant) RETURN grant", "GRANT ROLE a TO b", "REVOKE ROLE a FROM b", "CREATE ROLE a"} {
		if command, err := ParsePrivilegeCommand(query); command != nil || err != nil {
			t.Errorf("%s: %v, %v", query, command, err)
		}
	}
	for _, query := range []string{
		"GRANT ACCESS ON DATABASES a, b TO r",
		"GRANT ALL DBMS PRIVILEGES ON DBMS TO r",
		"GRANT ALL PRIVILEGES ON GRAPH * TO r",
		"GRANT ALTER AUTH RULE ON DBMS TO r",
		"GRANT CREATE ALIAS ON DBMS TO r",
		"GRANT CREATE DATABASE ON DBMS TO r",
		"GRANT CREATE NEW PROPERTY NAMES ON DATABASE * TO r",
		"GRANT CREATE NEW RELATIONSHIP TYPES ON DATABASE * TO r",
		"GRANT CREATE ROLE ON DBMS TO r",
		"GRANT DELETE ON GRAPH * TO r",
		"GRANT DROP INDEX ON DATABASE * TO r",
		"GRANT DROP USER ON DBMS TO r",
		"GRANT EXECUTE ADMINISTRATOR PROCEDURES ON DBMS TO r",
		"GRANT EXECUTE BOOSTED USER DEFINED FUNCTION a.* ON DBMS TO r",
		"GRANT EXECUTE FUNCTION a.* ON DBMS TO r",
		"GRANT EXECUTE PROCEDURE `a b`.c ON DBMS TO r",
		"GRANT EXECUTE PROCEDURE a. ON DBMS TO r",
		"GRANT IMPERSONATE (*) ON DBMS TO r",
		"GRANT INDEX MANAGEMENT ON DATABASE * TO r",
		"GRANT MERGE {*} ON GRAPH * TO r",
		"GRANT NAME MANAGEMENT ON DATABASE * TO r",
		"GRANT READ {*} ON GRAPH * ELEMENT * TO r",
		"GRANT READ {*} ON GRAPH * FOR (n:A|B WHERE n.a = 1) TO r",
		"GRANT READ {*} ON GRAPH * NODES A, B TO r",
		"GRANT READ {*} ON GRAPH a.b TO r",
		"GRANT READ {*} ON GRAPH a.b.c TO r",
		"GRANT REMOVE LABEL A ON GRAPH * TO r",
		"GRANT REMOVE PRIVILEGE ON DBMS TO r",
		"GRANT SERVER MANAGEMENT ON DBMS TO r",
		"GRANT SET AUTH ON DBMS TO r",
		"GRANT SET DATABASE ACCESS ON DATABASE a TO r",
		"GRANT SET LABEL A ON GRAPH * TO r",
		"GRANT SET PASSWORDS ON DBMS TO r",
		"GRANT SET USER HOME DATABASE ON DBMS TO r",
		"GRANT SHOW ALIAS ON DBMS TO r",
		"GRANT SHOW CONSTRAINTS ON DATABASE * TO r",
		"GRANT SHOW INDEXES ON DATABASE * TO r",
		"GRANT SHOW USER METADATA ON DBMS TO r",
		"GRANT TERMINATE TRANSACTIONS (a) ON HOME DATABASE TO r",
		"GRANT TRANSACTION MANAGEMENT (*) ON DATABASE * TO r",
		"GRANT TRANSACTION MANAGEMENT (a, $b) ON DATABASE * TO r",
		"GRANT TRAVERSE ON GRAPH * NODES A TO r",
		"GRANT TRAVERSE ON GRAPH * TO r",
		"GRANT USER METADATA MANAGEMENT ON DBMS TO r",
		"REVOKE ACCESS ON DATABASE * FROM r",
	} {
		if command, err := ParsePrivilegeCommand(query); command == nil {
			t.Errorf("%s: %v", query, err)
		}
	}
}
