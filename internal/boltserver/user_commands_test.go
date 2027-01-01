package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// The messages are those of Neo4j 5.26.31.
func TestUserCommandErrors(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "graphdb 1.0", "neo4j", "password")
	admin := &connState{principal: "neo4j", roles: []string{"admin"}, database: "system"}
	params := cypher.Params{"u": "neo4j", "p": "pat", "n": int64(1), "e": ""}
	const (
		argument = "Neo.ClientError.Statement.ArgumentError"
		syntax   = "Neo.ClientError.Statement.SyntaxError"
		ownUser  = "Deleting yourself is not allowed."
		illegal  = " contains illegal characters.\nUse ascii characters that are not ',', ':' or whitespaces."
	)
	for _, test := range []struct{ query, code, message string }{
		{"CREATE USER $p SET PASSWORD 'password1'", "", ""},
		{"CREATE USER ada SET PASSWORD 'password1'", "", ""},
		{"CREATE USER $n SET PASSWORD 'password1'", "Neo.ClientError.Statement.TypeError", "Expected parameter $n to have type String but was Long(1)"},
		{"CREATE USER $x SET PASSWORD 'password1'", "Neo.ClientError.Statement.ParameterMissing", "Expected parameter(s): x"},
		{"CREATE USER bob SET PASSWORD $n", "Neo.ClientError.Statement.TypeError", "Expected password parameter $n to have type String but was Long"},
		{"CREATE USER `a b` SET PASSWORD 'password1'", argument, "Username 'a b'" + illegal},
		{"CREATE USER `a b` SET PASSWORD 'short'", argument, "A password must be at least 8 characters."},
		{"CREATE USER é SET PASSWORD 'password1'", argument, "Username 'é'" + illegal},
		{"CREATE USER `` SET PASSWORD 'password1'", argument, "The provided username is empty."},
		{"CREATE OR REPLACE USER ada IF NOT EXISTS SET PASSWORD 'password1'", syntax, "Failed to create the specified user 'ada': cannot have both `OR REPLACE` and `IF NOT EXISTS`."},
		{"CREATE OR REPLACE USER neo4j SET PASSWORD 'password1'", argument, "Failed to replace the specified user 'neo4j': " + ownUser},
		{"CREATE USER bob SET ENCRYPTED PASSWORD 'password1'", argument, "Incorrect format of encrypted password. Correct format is '<encryption-version>,<hash>,<salt>'."},
		{"CREATE USER bob SET STATUS ACTIVE", syntax, "No auth given for user."},
		{"CREATE USER bob SET PASSWORD CHANGE REQUIRED", syntax, "Clause `SET PASSWORD` is mandatory for auth provider `native`."},
		{"ALTER USER ada SET PASSWORD 'password1'", argument, "Failed to alter the specified user 'ada': Old password and new password cannot be the same."},
		{"ALTER USER neo4j SET STATUS SUSPENDED", argument, "Failed to alter the specified user 'neo4j': Changing your own activation status is not allowed."},
		{"ALTER USER $u SET PASSWORD 'password2' SET STATUS ACTIVE", argument, "Failed to alter the specified user 'neo4j': Changing your own activation status is not allowed."},
		{"ALTER USER bob SET STATUS SUSPENDED", argument, "Failed to alter the specified user 'bob': User does not exist."},
		{"ALTER USER `a b` IF EXISTS SET STATUS SUSPENDED", "", ""},
		{"ALTER USER ada SET STATUS SUSPENDED", "", ""},
		{"RENAME USER ada TO $p", argument, "Failed to rename the specified user 'ada' to 'pat': User 'pat' already exists."},
		{"RENAME USER bob TO eve", argument, "Failed to rename the specified user 'bob' to 'eve': The user 'bob' does not exist."},
		{"RENAME USER ada TO `x,y`", argument, "Username 'x,y'" + illegal},
		{"RENAME USER ada TO $e", argument, "The provided username is empty."},
		{"RENAME USER ada TO ada", "", ""},
		{"DROP USER $u", argument, "Failed to delete the specified user 'neo4j': " + ownUser},
		{"DROP USER bob", argument, "Failed to delete the specified user 'bob': User does not exist."},
		{"DROP USER $p", "", ""},
		{"DROP USER ada", "", ""},
	} {
		_, handled, err := server.executeAdminQueryWithParams(admin, test.query, params)
		code, message := "", ""
		if err != nil {
			code, message = boltErrorCode(err), strings.TrimPrefix(err.Error(), "cypher: ")
		}
		if !handled || code != test.code || message != test.message {
			t.Errorf("%s: handled %v, %s %q; want %s %q", test.query, handled, code, message, test.code, test.message)
		}
	}
}

func TestUserNamesDifferInCase(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "graphdb 1.0", "neo4j", "password")
	admin := &connState{principal: "neo4j", roles: []string{"admin"}, database: "system"}
	params := cypher.Params{"u": "Ada", "tags": []any{"x"}}
	for _, query := range []string{
		"CREATE USER $u SET PASSWORD 'password1' CHANGE NOT REQUIRED",
		"CREATE USER ada SET PASSWORD 'password2' CHANGE NOT REQUIRED",
		"CREATE USER `Neo4j` SET PASSWORD 'password3'",
		"DROP USER Neo4j",
		"ALTER USER Ada SET HOME DATABASE neo4j",
		"ALTER USER Ada SET TAGS $tags",
		"CREATE ROLE poet",
		"GRANT ROLE poet TO Ada",
		"GRANT IMPERSONATE (Ada) ON DBMS TO poet",
	} {
		if _, handled, err := server.executeAdminQueryWithParams(admin, query, params); !handled || err != nil {
			t.Fatalf("%s: handled %v, %v", query, handled, err)
		}
	}
	for name, password := range map[string]string{"Ada": "password1", "ada": "password2"} {
		if err := server.authenticateBolt(&connState{}, map[string]any{"scheme": "basic", "principal": name, "credentials": password}); err != nil {
			t.Errorf("%s cannot log in: %v", name, err)
		}
	}
	if upper, lower := server.users["Ada"], server.users["ada"]; upper.HomeDatabase != "neo4j" || len(upper.Tags) != 1 || len(upper.Roles) != 1 ||
		lower.HomeDatabase != "" || len(lower.Tags) != 0 || len(lower.Roles) != 0 {
		t.Errorf("Ada %+v, ada %+v", upper, lower)
	}
	for name, want := range map[string]bool{"Ada": true, "ada": false} {
		granted, _ := server.rolePrivilegeFlagsForUser([]string{"poet"}, "x", "neo4j", privilegeRequirement{Scope: "DBMS", Action: "IMPERSONATE", Element: name})
		if granted != want {
			t.Errorf("IMPERSONATE (Ada) covers %s: %v", name, granted)
		}
	}
	if server.transactionPrivilegeAllows(&connState{principal: "ada", database: "neo4j"}, "neo4j", "Ada", "SHOW TRANSACTION") {
		t.Error("ada sees the transactions of Ada")
	}
}
