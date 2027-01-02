package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestSetInitialPassword(t *testing.T) {
	for _, command := range []string{"serve-root", "serve"} {
		server := newTestProcesses(t, 1)[0]
		path := filepath.Join(server.root, "new")
		if command == "serve" {
			path += ".gqlite"
		}
		set := func(input string, arguments ...string) (string, error) {
			c := gqlCommand(append([]string{"set-initial-password", path}, arguments...)...)
			c.Stdin = strings.NewReader(input)
			output, err := c.CombinedOutput()
			return string(output), err
		}
		for _, test := range []struct{ input, password, want string }{
			{"", "short", "at least 8 characters"},
			{"", "", "no password"},
			{"", "neo4j", "at least 8 characters"},
		} {
			arguments := []string{test.password}
			if test.password == "" {
				arguments = nil
			}
			if output, err := set(test.input, arguments...); err == nil || !strings.Contains(output, test.want) {
				t.Errorf("%q: got %q, %v, want %q", test.password, output, err, test.want)
			}
		}
		if output, err := set("secret-of-all\n"); err != nil || output != "The user neo4j has this password at the first start.\n" {
			t.Fatalf("got %q, %v", output, err)
		}
		if output, err := set("", "secret-of-all", "--require-password-change"); err != nil {
			t.Fatalf("got %q, %v", output, err) // nobody has used it yet
		}
		server.args = []string{command, path, "--port", server.ports[0], "--listen", "0.0.0.0", "--setting", "server.http.enabled=false"}
		server.start()
		login := neo4j.BasicAuth("neo4j", "secret-of-all", "")
		server.answers(login, "RETURN 1", "Neo.ClientError.Security.CredentialsExpired")
		server.answers(neo4j.BasicAuth("neo4j", "another", ""), "RETURN 1", "Neo.ClientError.Security.Unauthorized")
		driver := connect(t, server, "neo4j", "secret-of-all")
		if _, err := neo4j.ExecuteQuery(t.Context(), driver, "ALTER CURRENT USER SET PASSWORD FROM 'secret-of-all' TO 'secret-of-one'", nil, neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase("system")); err != nil {
			t.Fatal(err)
		}
		server.answers(neo4j.BasicAuth("neo4j", "secret-of-one", ""), "RETURN 1", "[1]")
		server.kill()
		if output, err := set("", "secret-of-all"); err == nil || !strings.Contains(output, "there are users already") {
			t.Errorf("got %q, %v", output, err)
		}
	}
}

func TestInitialPasswordIsSecret(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	if output, err := gqlCommand("set-initial-password", root, "secret-of-all").CombinedOutput(); err != nil {
		t.Fatalf("got %q, %v", output, err)
	}
	file := filepath.Join(root, "auth.json")
	content, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(content), "secret") {
		t.Errorf("the file has %s, %v", content, err)
	}
	if information, err := os.Stat(file); err != nil || information.Mode().Perm() != 0o600 {
		t.Errorf("the file has the mode %v, %v", information.Mode(), err)
	}
}
