package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func socketClient(t *testing.T, path, password string) neo4j.DriverWithContext {
	t.Helper()
	driver, err := neo4j.NewDriverWithContext("bolt+unix://"+path, neo4j.BasicAuth("neo4j", password, ""))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close(t.Context()) })
	return driver
}

func TestClientsOnAUnixSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bolt.sock")
	// A server that was killed leaves its file.
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: path})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	_ = old.Close()

	server := startAlone(t, "server.bolt.unix_socket_enabled=true", "server.bolt.unix_socket_path="+path,
		"server.bolt.unix_socket_delete=true", "server.bolt.unix_socket_permission_mask=rw-rw----")
	server.waitFor("neo4j", "RETURN 1 AS n", int64(1))
	if file, err := os.Stat(path); err != nil || file.Mode() != os.ModeSocket|0o660 {
		t.Errorf("the file: %v, %v", file.Mode(), err)
	}
	driver := socketClient(t, path, "secret-of-all")
	result, err := neo4j.ExecuteQuery(t.Context(), driver, "CREATE (n:Local) RETURN labels(n)[0] AS label", nil, neo4j.EagerResultTransformer)
	if err != nil || result.Records[0].Values[0] != "Local" {
		t.Errorf("a query: %v, %v", result, err)
	}
	if err := socketClient(t, path, "wrong").VerifyAuthentication(t.Context(), nil); err == nil {
		t.Error("a wrong password was accepted")
	}
	ends(t, server.stop(), 5*time.Second)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file is still there: %v", err)
	}
}

func TestForgottenPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bolt.sock")
	server := startAlone(t, "server.bolt.unix_socket_enabled=true", "server.bolt.unix_socket_path="+path, "server.bolt.unix_socket_auth=false")
	server.waitFor("neo4j", "RETURN 1 AS n", int64(1))
	if file, err := os.Stat(path); err != nil || file.Mode() != os.ModeSocket|0o711 {
		t.Errorf("the file: %v, %v", file.Mode(), err)
	}
	if _, err := neo4j.ExecuteQuery(t.Context(), socketClient(t, path, "forgotten"), "ALTER USER neo4j SET PASSWORD 'another-secret' CHANGE NOT REQUIRED", nil,
		neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase("system")); err != nil {
		t.Fatal(err)
	}
	if err := connect(t, server, "neo4j", "another-secret").VerifyAuthentication(t.Context(), nil); err != nil {
		t.Errorf("the new password: %v", err)
	}
	if err := connect(t, server, "neo4j", "forgotten").VerifyAuthentication(t.Context(), nil); err == nil {
		t.Error("other clients need no login either")
	}
}

func TestUnixSocketsThatCannotBeOpened(t *testing.T) {
	taken := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(taken, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ settings, want string }{
		{"", "server.bolt.unix_socket_enabled needs server.bolt.unix_socket_path"},
		{"server.bolt.unix_socket_path=bolt.sock", "server.bolt.unix_socket_path"},
		{"server.bolt.unix_socket_path=" + taken, "address already in use"},
		{"server.bolt.unix_socket_delete=true server.bolt.unix_socket_path=" + taken, "is not a socket"},
		{"server.bolt.unix_socket_permission_mask=660", "server.bolt.unix_socket_permission_mask"},
	} {
		arguments := []string{"serve", filepath.Join(t.TempDir(), "a.gqlite"), "--port", "0", "--setting", "server.bolt.unix_socket_enabled=true"}
		for _, setting := range strings.Fields(test.settings) {
			arguments = append(arguments, "--setting", setting)
		}
		output, err := gqlCommand(arguments...).CombinedOutput()
		if err == nil || !strings.Contains(string(output), test.want) {
			t.Errorf("%q: got %v, %s", test.settings, err, output)
		}
	}
	if text, err := os.ReadFile(taken); err != nil || string(text) != "keep me" {
		t.Errorf("the other file: %q, %v", text, err)
	}
}
