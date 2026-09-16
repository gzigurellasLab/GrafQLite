package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/boltserver"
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

func TestSplitQueryArgs(t *testing.T) {
	q, p, err := splitQueryArgs([]string{"x.db", `MATCH (n) WHERE n.age >= $min RETURN n`})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if q != `MATCH (n) WHERE n.age >= $min RETURN n` {
		t.Errorf("query = %q", q)
	}
	if p != "" {
		t.Errorf("paramsJSON = %q, want empty", p)
	}

	q, p, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--params", `{"min":18}`})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if q != `RETURN 1` || p != `{"min":18}` {
		t.Errorf("query=%q params=%q", q, p)
	}

	// --params-file reads the JSON from disk
	tmp := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(tmp, []byte(`{"a":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	q, p, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--params-file", tmp})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p != `{"a":2}` {
		t.Errorf("paramsJSON = %q, want file contents", p)
	}

	if _, _, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--params"}); err == nil {
		t.Error("expected error for dangling --params flag")
	}
	if _, _, err = splitQueryArgs([]string{"x.db"}); err == nil {
		t.Error("expected error for missing cypher argument")
	}
	if _, _, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--bogus"}); err == nil {
		t.Error("expected error for unknown flag")
	}
	if _, _, err = splitQueryArgs([]string{"x.db", "RETURN", "1"}); err == nil {
		t.Error("expected error for multiple cypher arguments")
	}
}

func TestParseWebOptions(t *testing.T) {
	enabled, port, listen, err := parseWebOptions([]string{"--port", "7687", "--web", "--web-port", "9090", "--web-listen", "127.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	if !enabled || port != "9090" || listen != "127.0.0.2" {
		t.Fatalf("web options = enabled=%v port=%q listen=%q", enabled, port, listen)
	}

	enabled, port, listen, err = parseWebOptions(nil)
	if err != nil || enabled || port != "8080" || listen != "127.0.0.1" {
		t.Fatalf("web defaults = enabled=%v port=%q listen=%q err=%v", enabled, port, listen, err)
	}
	if _, _, _, err = parseWebOptions([]string{"--web-port"}); err == nil {
		t.Fatal("expected an error for a dangling --web-port flag")
	}
	boltPort, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--web", "--web-port", "9090", "--port", "9999"})
	if err != nil {
		t.Fatal(err)
	}
	if boltPort != "9999" {
		t.Fatalf("Bolt port after web flags = %q, want 9999", boltPort)
	}
	for _, listen := range []string{"localhost", "127.0.0.2", "::1"} {
		if err := validateWebSecurity(listen); err != nil {
			t.Errorf("loopback web bind %q rejected: %v", listen, err)
		}
	}
	if err := validateWebSecurity("0.0.0.0"); err == nil {
		t.Error("expected non-loopback web bind to be rejected")
	}

	if _, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--unknown"}); err == nil {
		t.Error("expected unknown serve flag to be rejected")
	}
	if _, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--port"}); err == nil {
		t.Error("expected dangling serve flag to be rejected")
	}
	if _, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--port", "70000"}); err == nil {
		t.Error("expected out-of-range port to be rejected")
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
