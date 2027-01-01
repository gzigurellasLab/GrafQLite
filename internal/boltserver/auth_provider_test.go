package boltserver

import "testing"

func TestUndefinedAuthProvider(t *testing.T) {
	server, _ := roleServer(t)
	server.oidcProviders = map[string]configuredOIDCProvider{"okta": {}}
	run := outcomes(server, nil)
	note := func(name string) string {
		return "00N72 The auth provider is not defined. The auth provider `" + name + "` is not defined in the configuration. " +
			"Verify that the spelling is correct or define `" + name + "` in the configuration."
	}
	for _, test := range []struct{ query, want string }{
		{"CREATE USER eve SET AUTH 'unknown' {SET ID 'a'}", note("unknown")},
		{"CREATE USER max SET AUTH 'oidc-okta' {SET ID 'a'} SET AUTH 'oidc-other' {SET ID 'a'}", note("oidc-other")},
		{"ALTER USER max SET AUTH 'x' {SET ID 'b'} SET AUTH 'y' {SET ID 'b'}", note("x") + "; " + note("y")},
		{"ALTER USER max SET AUTH 'native' {SET PASSWORD 'password'} REMOVE AUTH 'x'", ""},
	} {
		if got := run(test.query); got != test.want {
			t.Errorf("%s:\n got %s\nwant %s", test.query, got, test.want)
		}
	}
}
