package main

import (
	"strings"
	"testing"

	"graphdb/internal/boltserver"
)

func TestConfiguredUsers(t *testing.T) {
	users := configuredUsers("admin", "admin-pass", "reader", "reader-pass", "writer", "writer-pass")
	if len(users) != 3 {
		t.Fatalf("configured users = %d, want 3", len(users))
	}
	cases := map[string]struct {
		password string
		role     string
	}{
		"admin":  {password: "admin-pass", role: "admin"},
		"reader": {password: "reader-pass", role: "reader"},
		"writer": {password: "writer-pass", role: "writer"},
	}
	for name, want := range cases {
		got, ok := users[name]
		if !ok || got.Password != want.password || len(got.Roles) != 1 || got.Roles[0] != want.role {
			t.Errorf("user %q = %#v, want password=%q role=%q", name, got, want.password, want.role)
		}
	}
}

func TestConfiguredUsersComposeRolesForOnePrincipal(t *testing.T) {
	users := configuredUsers("service", "service-pass", "service", "service-pass", "service", "service-pass")
	got, ok := users["service"]
	if !ok {
		t.Fatal("composed principal is missing")
	}
	if got.Password != "service-pass" {
		t.Fatalf("password = %q, want service-pass", got.Password)
	}
	wantRoles := []string{"admin", "reader", "writer"}
	if len(got.Roles) != len(wantRoles) {
		t.Fatalf("roles = %#v, want %#v", got.Roles, wantRoles)
	}
	for i, want := range wantRoles {
		if got.Roles[i] != want {
			t.Errorf("role[%d] = %q, want %q", i, got.Roles[i], want)
		}
	}
}

func TestValidateServeSecurity(t *testing.T) {
	users := map[string]boltserver.User{"admin": {Password: "secret", Roles: []string{"admin"}}}
	for _, listen := range []string{"127.0.0.1", "::1", "localhost", "127.0.0.2"} {
		if err := validateServeSecurity(listen, nil); err != nil {
			t.Errorf("loopback bind %q rejected: %v", listen, err)
		}
	}
	for _, listen := range []string{"0.0.0.0", "::", "192.0.2.10"} {
		if err := validateServeSecurity(listen, nil); err == nil || !strings.Contains(err.Error(), "unauthenticated") {
			t.Errorf("unauthenticated bind %q error = %v", listen, err)
		}
		if err := validateServeSecurity(listen, users); err != nil {
			t.Errorf("authenticated bind %q rejected: %v", listen, err)
		}
	}
}
