package main

import (
	"context"
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j/config"
)

// TestClientsWithTLS starts a server with each level of encryption.
func TestClientsWithTLS(t *testing.T) {
	authority := newTestAuthority(t)
	directory := authority.directory(1, "localhost")
	certificate, err := tls.LoadX509KeyPair(filepath.Join(directory, "public.crt"), filepath.Join(directory, "private.key"))
	if err != nil {
		t.Fatal(err)
	}
	withoutTrusted := authority.directory(2, "localhost")
	if err := os.RemoveAll(filepath.Join(withoutTrusted, "trusted")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		level, directory, clients string
		plain, encrypted, known   bool // who gets an answer
	}{
		{"DISABLED", directory, "OPTIONAL", true, false, false},
		{"OPTIONAL", withoutTrusted, "OPTIONAL", true, true, true},
		{"REQUIRED", directory, "OPTIONAL", false, true, true},
		{"REQUIRED", directory, "REQUIRE", false, false, true},
	} {
		server := newTestProcesses(t, 1)[0]
		server.args = []string{"serve-root", server.root, "--port", server.ports[0], "--user", "neo4j", "--password", "secret-of-all"}
		for _, setting := range []string{"server.bolt.tls_level=" + c.level, "dbms.ssl.policy.bolt.enabled=true",
			"dbms.ssl.policy.bolt.base_directory=" + c.directory, "dbms.ssl.policy.bolt.client_auth=" + c.clients} {
			server.args = append(server.args, "--setting", setting)
		}
		server.start()
		answers := func(scheme string, certificates ...tls.Certificate) bool {
			driver, err := neo4j.NewDriverWithContext(scheme+"://localhost:"+server.ports[0], neo4j.BasicAuth("neo4j", "secret-of-all", ""), func(c *config.Config) {
				if len(certificates) != 0 {
					c.TlsConfig = &tls.Config{Certificates: certificates, MinVersion: tls.VersionTLS12}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			defer driver.Close(context.Background()) //nolint:errcheck
			return driver.VerifyConnectivity(context.Background()) == nil
		}
		for !answers("bolt") && !answers("bolt+ssc", certificate) {
		}
		if plain, encrypted, known := answers("bolt"), answers("bolt+ssc"), answers("bolt+ssc", certificate); plain != c.plain || encrypted != c.encrypted || known != c.known {
			t.Errorf("%s with client_auth %s: %t %t %t", c.level, c.clients, plain, encrypted, known)
		}
		server.kill()
	}
	for want, options := range map[string][]string{
		"dbms.ssl.policy.bolt.enabled=true": {"--setting", "server.bolt.tls_level=REQUIRED"},
		"--tls-cert":                        {"--setting", "server.bolt.tls_level=OPTIONAL", "--setting", "dbms.ssl.policy.bolt.enabled=true", "--tls-cert", "a", "--tls-key", "b"},
	} {
		output, err := gqlCommand(append([]string{"serve", filepath.Join(t.TempDir(), "a.gqlite"), "--port", "0"}, options...)...).CombinedOutput()
		if err == nil || !strings.Contains(string(output), want) {
			t.Errorf("%q: %v, %s", options, err, output)
		}
	}
}
