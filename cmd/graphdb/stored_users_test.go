package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// answers waits until the server tells a client whether it may log in.
func (p *testProcess) answers(client neo4j.AuthToken, query, want string) {
	p.t.Helper()
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		values, err := p.runAs(client, query)
		if got = fmt.Sprint(values); err != nil {
			got = codeOf(err)
		}
		if got == want {
			return
		}
	}
	p.t.Errorf("%s: got %s, want %s", query, got, want)
}

func TestStoredUsersStayNecessary(t *testing.T) {
	for _, command := range []string{"serve-root", "serve"} {
		server := newTestProcesses(t, 1)[0]
		path := server.root
		if command == "serve" {
			path = filepath.Join(path, "one.gqlite")
		}
		start := func(arguments ...string) {
			t.Helper()
			server.kill()
			server.args = append([]string{command, path, "--port", server.ports[0], "--setting", "server.http.enabled=false"}, arguments...)
			server.start()
		}
		const enabled = `SHOW SETTINGS 'dbms.security.auth_enabled' YIELD value`
		nobody, neo := neo4j.NoAuth(), neo4j.BasicAuth("neo4j", "secret-of-all", "")
		start()
		server.answers(nobody, enabled, "[false]")
		start("--user", "neo4j", "--password", "secret-of-all")
		server.answers(nobody, enabled, "Neo.ClientError.Security.Unauthorized")
		server.answers(neo, enabled, "[true]")

		// The same users are there without the options.
		start()
		server.answers(nobody, enabled, "Neo.ClientError.Security.Unauthorized")
		server.answers(neo, enabled, "[true]")
		start("--listen", "0.0.0.0")
		server.answers(neo, enabled, "[true]")
		start("--setting", "dbms.security.auth_enabled=false")
		server.answers(nobody, enabled, "[false]")
	}
}

func TestLoginWithoutUsers(t *testing.T) {
	server := newTestProcesses(t, 1)[0]
	server.args = []string{"serve-root", server.root, "--port", server.ports[0], "--setting", "server.http.enabled=false", "--setting", "dbms.security.auth_enabled=true"}
	server.start()
	first := neo4j.BasicAuth("neo4j", "neo4j", "")
	server.answers(neo4j.NoAuth(), "RETURN 1", "Neo.ClientError.Security.Unauthorized")
	server.answers(first, "RETURN 1", "Neo.ClientError.Security.CredentialsExpired")
	driver := connect(t, server, "neo4j", "neo4j")
	if _, err := neo4j.ExecuteQuery(t.Context(), driver, "ALTER CURRENT USER SET PASSWORD FROM 'neo4j' TO 'secret-of-all'", nil, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase("system")); err != nil {
		t.Fatal(err)
	}
	server.answers(neo4j.BasicAuth("neo4j", "secret-of-all", ""), "RETURN 1", "[1]")
	if want := "user neo4j with the password neo4j"; !strings.Contains(server.output.String(), want) {
		t.Errorf("the output has no %q", want)
	}
	// The password is not the first one again.
	server.kill()
	server.start()
	server.answers(neo4j.BasicAuth("neo4j", "secret-of-all", ""), "RETURN 1", "[1]")
}

func TestUsersWithoutLogin(t *testing.T) {
	output, err := gqlCommand("serve-root", t.TempDir(), "--user", "neo4j", "--password", "secret-of-all", "--setting", "dbms.security.auth_enabled=false").CombinedOutput()
	if want := "dbms.security.auth_enabled=false excludes --user"; err == nil || !strings.Contains(string(output), want) {
		t.Errorf("got %q, %v, want %q", output, err, want)
	}
}
