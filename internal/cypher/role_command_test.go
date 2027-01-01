package cypher

import (
	"slices"
	"strings"
	"testing"
)

// The errors are those of Neo4j 2026.11.
func TestParseRoleCommand(t *testing.T) {
	for _, test := range [][2]string{
		{"CREATE ROLE", "Invalid input '': expected a graph pattern, a parameter or an identifier (line 1, column 12 (offset: 11))"},
		{"CREATE ROLE 1", "Invalid input '1': expected a graph pattern, a parameter or an identifier (line 1, column 13 (offset: 12))"},
		{"CREATE ROLE a b", "Invalid input 'b': expected 'IF NOT EXISTS', 'AS COPY OF' or <EOF> (line 1, column 15 (offset: 14))"},
		{"CREATE ROLE $p", ""},
		{"CREATE ROLE a IF", "Invalid input '': expected 'NOT EXISTS' (line 1, column 17 (offset: 16))"},
		{"CREATE ROLE a IF NOT", "Invalid input '': expected 'EXISTS' (line 1, column 21 (offset: 20))"},
		{"CREATE ROLE a IF EXISTS", "Invalid input 'EXISTS': expected 'NOT EXISTS' (line 1, column 18 (offset: 17))"},
		{"CREATE ROLE a IF NOT EXISTS x", "Invalid input 'x': expected 'AS COPY OF' or <EOF> (line 1, column 29 (offset: 28))"},
		{"CREATE ROLE a AS", "Invalid input '': expected 'COPY OF' (line 1, column 17 (offset: 16))"},
		{"CREATE ROLE a AS COPY", "Invalid input '': expected 'OF' (line 1, column 22 (offset: 21))"},
		{"CREATE ROLE a AS COPY OF", "Invalid input '': expected a parameter or an identifier (line 1, column 25 (offset: 24))"},
		{"CREATE ROLE a AS COPY OF $p", ""},
		{"CREATE ROLE a AS COPY OF b c", "Invalid input 'c': expected <EOF> (line 1, column 28 (offset: 27))"},
		{"CREATE ROLE a AS COPY OF b IF NOT EXISTS", "Invalid input 'IF': expected <EOF> (line 1, column 28 (offset: 27))"},
		{"CREATE ROLE a, b", "Invalid input ',': expected 'IF NOT EXISTS', 'AS COPY OF' or <EOF> (line 1, column 14 (offset: 13))"},
		{"CREATE ROLE a.b", "Invalid input '.': expected 'IF NOT EXISTS', 'AS COPY OF' or <EOF> (line 1, column 14 (offset: 13))"},
		{"CREATE ROLE 'a'", "Invalid input ''a'': expected a graph pattern, a parameter or an identifier (line 1, column 13 (offset: 12))"},
		{"CREATE IMMUTABLE ROLE a", ""},
		{"CREATE OR REPLACE ROLE a IF NOT EXISTS", "Failed to create the specified role 'a': cannot have both `OR REPLACE` and `IF NOT EXISTS`. (line 1, column 1 (offset: 0))"},
		{"CREATE OR REPLACE ROLE $p IF NOT EXISTS", "Failed to create the specified role '$p': cannot have both `OR REPLACE` and `IF NOT EXISTS`. (line 1, column 1 (offset: 0))"},
		{"CREATE OR REPLACE IMMUTABLE ROLE a AS COPY OF b", ""},
		{"CREATE OR REPLACE ROLE", "Invalid input '': expected a parameter or an identifier (line 1, column 23 (offset: 22))"},
		{"DROP ROLE", "Invalid input '': expected a parameter or an identifier (line 1, column 10 (offset: 9))"},
		{"DROP ROLE a b", "Invalid input 'b': expected 'IF EXISTS' or <EOF> (line 1, column 13 (offset: 12))"},
		{"DROP ROLE a IF", "Invalid input '': expected 'EXISTS' (line 1, column 15 (offset: 14))"},
		{"DROP ROLE a IF NOT EXISTS", "Invalid input 'NOT': expected 'EXISTS' (line 1, column 16 (offset: 15))"},
		{"DROP ROLE $p IF EXISTS", ""},
		{"DROP ROLE a, b", "Invalid input ',': expected 'IF EXISTS' or <EOF> (line 1, column 12 (offset: 11))"},
		{"DROP ROLE a IF EXISTS x", "Invalid input 'x': expected <EOF> (line 1, column 23 (offset: 22))"},
		{"RENAME ROLE a", "Invalid input '': expected 'IF EXISTS' or 'TO' (line 1, column 14 (offset: 13))"},
		{"RENAME ROLE", "Invalid input '': expected a parameter or an identifier (line 1, column 12 (offset: 11))"},
		{"RENAME ROLE a TO", "Invalid input '': expected a parameter or an identifier (line 1, column 17 (offset: 16))"},
		{"RENAME ROLE a TO b c", "Invalid input 'c': expected <EOF> (line 1, column 20 (offset: 19))"},
		{"RENAME ROLE a IF EXISTS", "Invalid input '': expected 'TO' (line 1, column 24 (offset: 23))"},
		{"RENAME ROLE $p IF EXISTS TO $q", ""},
		{"RENAME ROLE a IF x", "Invalid input 'x': expected 'EXISTS' (line 1, column 18 (offset: 17))"},
		{"GRANT ROLE", "Invalid input '': expected a parameter, an identifier or 'MANAGEMENT' (line 1, column 11 (offset: 10))"},
		{"GRANT ROLE a", "Invalid input '': expected ',' or 'TO' (line 1, column 13 (offset: 12))"},
		{"GRANT ROLE a,", "Invalid input '': expected a parameter or an identifier (line 1, column 14 (offset: 13))"},
		{"GRANT ROLE a b", "Invalid input 'b': expected ',' or 'TO' (line 1, column 14 (offset: 13))"},
		{"GRANT ROLES a, $p TO b, $q", ""},
		{"GRANT ROLE a TO", "Invalid input '': expected a parameter, an identifier, 'AUTH', 'USER' or 'USERS' (line 1, column 16 (offset: 15))"},
		{"GRANT ROLE a TO b c", "Invalid input 'c': expected ',' or <EOF> (line 1, column 19 (offset: 18))"},
		{"GRANT ROLE a TO b,", "Invalid input '': expected a parameter or an identifier (line 1, column 19 (offset: 18))"},
		{"GRANT ROLE a TO USER b", ""},
		{"GRANT ROLE a TO USERS b", ""},
		{"GRANT ROLE a TO AUTH RULE b", ""},
		{"GRANT ROLE a TO AUTH RULES b, c", ""},
		{"GRANT ROLE a TO AUTH RULE", "Invalid input '': expected a parameter or an identifier (line 1, column 26 (offset: 25))"},
		{"GRANT ROLE a TO AUTH", ""},
		{"GRANT ROLE a TO AUTH x", "Invalid input 'x': expected ',', 'RULE', 'RULES' or <EOF> (line 1, column 22 (offset: 21))"},
		{"GRANT ROLE a TO auth, b", ""},
		{"GRANT ROLE a TO ROLE b", "Invalid input 'b': expected ',' or <EOF> (line 1, column 22 (offset: 21))"},
		{"GRANT ROLE a FROM b", "Invalid input 'FROM': expected ',' or 'TO' (line 1, column 14 (offset: 13))"},
		{"REVOKE ROLE", "Invalid input '': expected a parameter, an identifier or 'MANAGEMENT' (line 1, column 12 (offset: 11))"},
		{"REVOKE ROLE a", "Invalid input '': expected ',' or 'FROM' (line 1, column 14 (offset: 13))"},
		{"REVOKE ROLE a FROM", "Invalid input '': expected a parameter, an identifier, 'AUTH', 'USER' or 'USERS' (line 1, column 19 (offset: 18))"},
		{"REVOKE ROLE a FROM b c", "Invalid input 'c': expected ',' or <EOF> (line 1, column 22 (offset: 21))"},
		{"REVOKE ROLES a, b FROM c, d", ""},
		{"REVOKE ROLE a FROM USER b", ""},
		{"REVOKE ROLE a FROM AUTH RULE b x", "Invalid input 'x': expected ',' or <EOF> (line 1, column 32 (offset: 31))"},
		{"REVOKE ROLE a FROM AUTH RULE $p", ""},
		{"REVOKE ROLE a TO b", "Invalid input 'TO': expected ',' or 'FROM' (line 1, column 15 (offset: 14))"},
		{"REVOKE ROLE `a` FROM `b`", ""},
		{"GRANT ROLE a TO b;", ""},
		{"CREATE ROLE ``", ""},
		{"CREATE ROLE IF NOT EXISTS", "Invalid input 'NOT': expected 'IF NOT EXISTS', 'AS COPY OF' or <EOF> (line 1, column 16 (offset: 15))"},
	} {
		command, err := ParseRoleCommand(test[0])
		got := ""
		if err != nil {
			place, _ := ErrorPlace(err, test[0])
			got, _, _ = strings.Cut(strings.TrimPrefix(err.Error(), "cypher: ")+place, "\n")
		} else if command == nil {
			got = "not a command on roles"
		}
		if got != test[1] {
			t.Errorf("%s:\n got %s\nwant %s", test[0], got, test[1])
		}
	}
	for _, query := range []string{"CREATE (n)", "CREATE role = (a)", "GRANT ROLE MANAGEMENT ON DBMS TO a", "GRANT WRITE ON GRAPH * TO a", "MATCH (role) RETURN role", "CREATE USER role SET PASSWORD 'password'"} {
		if command, err := ParseRoleCommand(query); command != nil || err != nil {
			t.Errorf("%s: %#v, %v", query, command, err)
		}
	}
	command, err := ParseRoleCommand("revoke roles management, $r from users, user, `o'neil`, $u;")
	if err != nil {
		t.Fatal(err)
	}
	params := Params{"r": "role", "u": "ann"}
	var names []string
	for _, text := range slices.Concat(command.Names, command.Targets) {
		name, err := text.Value(params)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if got := strings.Join(names, " "); got != "management role users user o'neil ann" {
		t.Errorf("names = %s", got)
	}
}
