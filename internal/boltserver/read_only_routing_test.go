package boltserver

import (
	"net"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Sessions of a driver write unless they say otherwise, so that a read-only
// database needs an address for writers too.
func TestReadOnlyDatabaseCanBeReachedByRouting(t *testing.T) {
	single, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { single.Close() })
	if err := single.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	if err := manager.SetAccess("neo4j", true); err != nil {
		t.Fatal(err)
	}
	for name, server := range map[string]*Server{"one database": NewServer(single, "test"), "catalog": NewServerWithManager(manager, "test")} {
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close() })
			go server.Serve(listener)
			newDriver(t, "neo4j://"+listener.Addr().String()).Close() // it runs a query
		})
	}
}
