package boltserver

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Without its users, a server would also lose what it denies to them, and
// storing its own users would destroy the rest of the file.
func TestServerRefusesDamagedUsers(t *testing.T) {
	for _, content := range []string{"", "{", `{"users": 5}`, `["neo4j"]`, `{"users": {}} {}`} {
		root := t.TempDir()
		manager, err := db.OpenManager(root)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = manager.Close() })
		path := filepath.Join(root, "auth.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		server := NewServerWithManagerAndAuth(manager, "test", "neo4j", "password")
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_ = listener.Close() // so that Serve returns in any case
		if err := server.Serve(listener); err == nil || err != server.loadError {
			t.Errorf("users %q: Serve returns %v", content, err)
		}
		if err := server.persistUsersLocked(); err == nil {
			t.Errorf("users %q: the server stores its own ones", content)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Errorf("users %q: the file is now %q, %v", content, got, err)
		}
	}
}

// The file can be there and not be readable.
func TestServerRefusesUnreadableUsers(t *testing.T) {
	root := t.TempDir()
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := os.Mkdir(filepath.Join(root, "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if server := NewServerWithManagerAndAuth(manager, "test", "neo4j", "password"); server.loadError == nil {
		t.Error("the server starts without the stored users")
	}
}
