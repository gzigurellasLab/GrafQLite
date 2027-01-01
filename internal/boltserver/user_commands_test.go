package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The users of roleServer are neo4j, ann and bob.
func TestUserAuthProviders(t *testing.T) {
	server, _ := roleServer(t)
	params := cypher.Params{"id": "ann-2", "gone": []any{"oidc-okta", "ldap"}}
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	alter := func(query string) error {
		t.Helper()
		_, _, err := server.executeAdminQueryWithParams(admin, query, params)
		return err
	}
	providers := func(name string) string {
		user, _ := server.lookupUser(name)
		var texts []string
		for _, provider := range authProvidersForUser(user) {
			texts = append(texts, provider.Name+"="+provider.ID)
		}
		return strings.Join(texts, " ")
	}
	if err := alter("ALTER USER ann SET AUTH 'oidc-okta' {SET ID 'ann-1'} SET AUTH PROVIDER 'ldap' {SET ID $id}"); err != nil {
		t.Fatal(err)
	}
	if got := providers("ann"); got != "native= oidc-okta=ann-1 ldap=ann-2" {
		t.Errorf("providers %q", got)
	}
	server.providers.NeedsLocalUser = true
	if name, err := server.userOfLogin("oidc-okta", "ann-1"); name != "ann" || err != nil {
		t.Errorf("the provider okta finds %q", name)
	}
	for query, want := range map[string]string{
		"ALTER USER ann REMOVE ALL AUTH":                                       "User has no auth provider",
		"ALTER USER ann REMOVE AUTH 'foo'":                                     "does not have the auth provider 'foo'",
		"ALTER USER ann REMOVE AUTH 'native' SET PASSWORD CHANGE NOT REQUIRED": "Clause `SET PASSWORD` is mandatory",
		"ALTER USER ann SET AUTH 'oidc-okta' {SET ID ''}":                      "not allowed to be an empty string",
	} {
		if err := alter(query); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v; want %q", query, err, want)
		}
	}
	if err := alter("ALTER USER ann REMOVE AUTH $gone REMOVE AUTH 'native' SET AUTH 'native' {SET PASSWORD 'password2'}"); err != nil {
		t.Fatal(err)
	}
	user, _ := server.lookupUser("ann")
	if got := providers("ann"); got != "native=" || !user.PasswordChangeRequired || !verifyPassword(user, "password2") {
		t.Errorf("providers %q, change required %v", got, user.PasswordChangeRequired)
	}
	if err := alter("ALTER USER ann REMOVE ALL AUTH SET AUTH 'oidc-okta' {SET ID 'x'}"); err != nil {
		t.Fatal(err)
	}
	if user, _ := server.lookupUser("ann"); verifyPassword(user, "password2") || user.PasswordChangeRequired {
		t.Error("a user without native auth still has the password")
	}
}

func TestUserCommandForms(t *testing.T) {
	server, _ := roleServer(t)
	params := cypher.Params{"name": "my user", "home": "neo4j", "new": "renamed"}
	admin := &connState{principal: "neo4j", roles: []string{"admin"}}
	for _, query := range []string{
		"CREATE USER carl // the new one\nSET HOME DATABASE $home\nSET PASSWORD 'password1';",
		"ALTER USER carl /* now */ SET STATUS SUSPENDED REMOVE HOME DATABASE",
		"ALTER USERS carl, $missing IF EXISTS ADD TAG 'a'",
		"RENAME USER carl TO $new",
		"DROP USER carl IF EXISTS",
	} {
		params["missing"] = "nobody"
		if _, _, err := server.executeAdminQueryWithParams(admin, query, params); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	user, ok := server.lookupUser("renamed")
	if got := fmt.Sprint(user.Suspended, user.HomeDatabase, user.Tags); !ok || got != "true[a]" {
		t.Errorf("user %v %s", ok, got)
	}
}
