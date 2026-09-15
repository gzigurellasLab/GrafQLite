package boltserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
)

func TestUserAndRoleAdministration(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	run := func(query string) *cypher.Result {
		result, handled, err := s.executeAdminQueryWithParams(admin, query, nil)
		if err != nil || !handled {
			t.Fatalf("admin query %q: handled=%v err=%v", query, handled, err)
		}
		return result
	}

	run("CREATE USER alice SET PASSWORD 'one' CHANGE REQUIRED")
	run("GRANT ROLE reader TO alice")
	result := run("SHOW USERS")
	if len(result.Rows) != 2 || result.Rows[0][0] != "admin" || result.Rows[1][0] != "alice" {
		t.Fatalf("SHOW USERS rows = %#v", result.Rows)
	}
	if required, ok := result.Rows[1][2].(bool); !ok || !required {
		t.Fatalf("passwordChangeRequired = %#v", result.Rows[1][2])
	}
	current := &connState{principal: "alice", roles: []string{"reader"}}
	currentResult, handled, err := s.executeAdminQueryWithParams(current, "SHOW CURRENT USER", nil)
	if err != nil || !handled || len(currentResult.Rows) != 1 || currentResult.Rows[0][2] != true {
		t.Fatalf("SHOW CURRENT USER passwordChangeRequired = %#v, handled=%v err=%v", currentResult, handled, err)
	}
	projected, handled, err := s.executeAdminQueryWithParams(current, "SHOW CURRENT USER YIELD passwordChangeRequired RETURN passwordChangeRequired", nil)
	if err != nil || !handled || len(projected.Rows) != 1 || projected.Rows[0][0] != true {
		t.Fatalf("SHOW CURRENT USER projection = %#v, handled=%v err=%v", projected, handled, err)
	}
	if len(result.Columns) != 5 || result.Rows[1][4] != nil {
		t.Fatalf("SHOW USERS home column = %#v, want null Community field", result)
	}
	if _, ok := s.lookupUser("alice"); !ok {
		t.Fatal("created user is not available for authentication")
	}
	run("ALTER USER alice SET PASSWORD 'two' CHANGE NOT REQUIRED")
	user, _ := s.lookupUser("alice")
	if user.PasswordChangeRequired || !verifyPassword(user, "two") || verifyPassword(user, "one") {
		t.Fatal("updated password was not persisted as a valid replacement")
	}
	// Role changes must take effect on an already-open session, not only after
	// a new Bolt HELLO exchange.
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err != nil {
		t.Fatalf("granted reader role was not visible on existing session: %v", err)
	}
	run("ALTER USER alice SET STATUS SUSPENDED")
	user, _ = s.lookupUser("alice")
	if !user.Suspended {
		t.Fatal("user was not suspended")
	}
	if err := s.authorizeQuery(&connState{principal: "alice", roles: []string{"reader"}}, "MATCH (n) RETURN n"); err == nil {
		t.Fatal("suspended user retained access on an existing connection")
	}
	run("ALTER USER alice SET STATUS ACTIVE")
	user, _ = s.lookupUser("alice")
	if user.Suspended {
		t.Fatal("user was not reactivated")
	}
	run("REVOKE ROLE reader FROM alice")
	user, _ = s.lookupUser("alice")
	if len(user.Roles) != 0 {
		t.Fatalf("revoked roles = %#v", user.Roles)
	}
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err == nil {
		t.Fatal("revoked reader role remained effective on existing session")
	}
	run("DROP USER alice")
	if _, ok := s.lookupUser("alice"); ok {
		t.Fatal("dropped user remains in auth catalog")
	}
}

func TestUserCatalogSurvivesDatabaseRestart(t *testing.T) {
	path := t.TempDir() + "/graph.db"
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServerWithUsers(d, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	admin := &connState{principal: "admin", roles: []string{"admin"}}
	if _, _, err := s.executeAdminQueryWithParams(admin, "CREATE USER restartable SET PASSWORD 'persisted'", nil); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	restarted := NewServerWithUsers(d2, "gql", nil)
	user, ok := restarted.lookupUser("restartable")
	if !ok || !verifyPassword(user, "persisted") {
		t.Fatalf("persisted user unavailable after restart: ok=%v user=%#v", ok, user)
	}
	data, err := os.ReadFile(path + ".auth.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "persisted") {
		t.Fatal("auth catalog contains a plaintext password")
	}
}

func TestAuthCatalogPersistenceFailureIsReturned(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck
	s := NewServerWithUsers(d, "gql", map[string]User{
		"admin": {Password: "secret", Roles: []string{"admin"}},
	})
	s.usersPath = filepath.Join(t.TempDir(), "missing", "auth.json")
	if _, handled, err := s.executeAdminQueryWithParams(&connState{principal: "admin", roles: []string{"admin"}}, "CREATE USER alice SET PASSWORD 'secret'", nil); !handled || err == nil {
		t.Fatalf("persistence failure handled=%v err=%v, want an error", handled, err)
	}
	if _, ok := s.lookupUser("alice"); ok {
		t.Fatal("failed user creation remained in the live catalog")
	}
	if _, err := os.Stat(s.usersPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("persistence failure left temporary auth file: %v", err)
	}
}

func TestCurrentUserPasswordChangeRequiredWorkflow(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServerWithUsers(d, "gql", map[string]User{
		"alice": {Password: "old", Roles: []string{"reader"}, PasswordChangeRequired: true},
	})
	current := &connState{principal: "alice", roles: []string{"reader"}}
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err == nil {
		t.Fatal("query was allowed before required password change")
	}
	if _, _, err := s.executeAdminQueryWithParams(current, "ALTER CURRENT USER SET PASSWORD FROM 'old' TO 'new'", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.authorizeQuery(current, "MATCH (n) RETURN n"); err != nil {
		t.Fatalf("query remained blocked after password change: %v", err)
	}
	user, _ := s.lookupUser("alice")
	if user.PasswordChangeRequired || !verifyPassword(user, "new") {
		t.Fatalf("password-change state = %#v", user)
	}
}
