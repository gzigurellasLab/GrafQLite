package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// tests/differential/neo4j/python/user_password_parity.py compares many more
// commands with Neo4j.
func TestUserPasswordClauses(t *testing.T) {
	for _, test := range []struct {
		name, command string
		params        cypher.Params
		password      string // "" keeps the first password
		required      bool
		wantErr       string
	}{
		{name: "require a change", command: "ALTER USER bob SET PASSWORD CHANGE REQUIRED", required: true},
		{name: "parameter", command: "ALTER USER bob SET PASSWORD $p", params: cypher.Params{"p": "password01"}, password: "password01"},
		{name: "missing parameter", command: "ALTER USER bob SET PASSWORD $p", wantErr: "Expected parameter(s): p"},
		{name: "server parameter", command: "ALTER USER bob SET PASSWORD $`__gql.principal`", params: cypher.Params{"__gql.principal": "password01"}, wantErr: "Expected parameter(s)"},
		{name: "plaintext", command: `ALTER USER bob SET PLAINTEXT PASSWORD "password01"`, password: "password01"},
		{name: "escaped backslash", command: `ALTER USER bob SET PASSWORD 'pass\\word1'`, password: `pass\word1`},
		{name: "keyword as password", command: "ALTER USER bob SET PASSWORD 'PASSWORD' SET PASSWORD CHANGE REQUIRED", password: "PASSWORD", required: true},
		{name: "native provider keeps the password", command: "ALTER USER bob SET AUTH PROVIDER 'native' {SET PASSWORD CHANGE REQUIRED}", required: true},
		{name: "short", command: "ALTER USER bob SET PASSWORD 'short'", wantErr: "at least 8 characters"},
		{name: "empty", command: "ALTER USER bob SET PASSWORD ''", wantErr: "cannot be empty"},
		{name: "change without SET", command: "ALTER USER bob CHANGE REQUIRED", wantErr: "Invalid input 'CHANGE'"},
		{name: "new users must change it", command: "CREATE OR REPLACE USER bob SET PASSWORD 'password01'", password: "password01", required: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			database, err := db.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
				"admin": {Password: "admin-password", Roles: []string{"admin"}},
				"bob":   {Password: "password00", Roles: []string{"reader"}},
			})
			admin := &connState{principal: "admin", roles: []string{"admin"}}
			params := test.params
			if params == nil {
				params = cypher.Params{}
			}
			_, _, err = server.executeAdminQueryWithParams(admin, test.command, params)
			if test.wantErr == "" && err != nil || test.wantErr != "" && (err == nil || !strings.Contains(err.Error(), test.wantErr)) {
				t.Fatalf("error = %v; want %q", err, test.wantErr)
			}
			password := test.password
			if password == "" {
				password = "password00"
			}
			user, _ := server.lookupUser("bob")
			if !verifyPassword(user, password) {
				t.Errorf("password %q does not verify", password)
			}
			if user.PasswordChangeRequired != test.required {
				t.Errorf("change required = %t; want %t", user.PasswordChangeRequired, test.required)
			}
		})
	}
}

// Without a native password, a change requirement must not enable native login.
func TestPasswordChangeNeedsANativePassword(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server := NewServerWithUsers(database, "graphdb 1.0", map[string]User{
		"admin": {Password: "admin-password", Roles: []string{"admin"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	if _, _, err := server.executeAdminQueryWithParams(admin, "CREATE USER sso SET AUTH 'oidc:work' {SET ID 'subject'}", nil); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{
		"ALTER USER sso SET PASSWORD CHANGE NOT REQUIRED",
		"ALTER USER sso SET AUTH 'native' {SET PASSWORD CHANGE NOT REQUIRED}",
	} {
		if _, _, err := server.executeAdminQueryWithParams(admin, command, cypher.Params{}); err == nil {
			t.Errorf("%s succeeded for a user without a password", command)
		}
	}
	if user, _ := server.lookupUser("sso"); containsAuthProvider(authProvidersForUser(user), "native") || verifyPassword(user, "") {
		t.Errorf("user can log in with a password: %+v", user)
	}
}

func TestPasswordClausePrivileges(t *testing.T) {
	commands := map[string]string{
		"ALTER USER bob SET PASSWORD $p":                                         "SET PASSWORDS",
		"ALTER USER bob SET PLAINTEXT PASSWORD \"password01\"":                   "SET PASSWORDS",
		"ALTER USER bob SET PASSWORD CHANGE REQUIRED":                            "SET PASSWORDS",
		"ALTER USER bob SET AUTH PROVIDER 'native' {SET PASSWORD $p}":            "SET AUTH",
		"ALTER USER bob SET AUTH 'native' {SET PASSWORD CHANGE REQUIRED}":        "SET AUTH",
		"ALTER USER bob SET PASSWORD 'x SET STATUS ACTIVE' SET STATUS SUSPENDED": "SET PASSWORDS,SET USER STATUS",
	}
	for command, want := range commands {
		match := alterUserRE.FindStringSubmatch(command)
		changes, err := parseAlterUserOptionsForAuthorization(match[3])
		var actions []string
		for _, requirement := range userAlterPrivilegeRequirements(changes) {
			actions = append(actions, requirement.Action)
		}
		if got := strings.Join(actions, ","); err != nil || got != want {
			t.Errorf("%s requires %q (error %v); want %q", command, got, err, want)
		}
	}
}
