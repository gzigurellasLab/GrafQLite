package boltserver

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestStandaloneSingleFileShowServers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "standalone.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	serverID := standaloneServerID(database.Info().ID)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServer(database, "GrafQLite 1.0")
	go func() { _ = server.Serve(listener) }()
	driver := newDriver(t, fmt.Sprintf("bolt://%s", listener.Addr()))
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})

	rows, err := session.Run("SHOW SERVERS", nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS: %v", err)
	}
	defaultRows, err := rows.Collect()
	wantDefault := [][]any{{serverID, listener.Addr().String(), "Enabled", "Available", []any{"neo4j"}}}
	if err != nil || len(defaultRows) != 1 || !reflect.DeepEqual(defaultRows[0].Values, wantDefault[0]) {
		t.Fatalf("SHOW SERVERS rows=%#v err=%v; want %#v", defaultRows, err, wantDefault)
	}
	defaultColumns, err := rows.Keys()
	if err != nil || !reflect.DeepEqual(defaultColumns, []string{"name", "address", "state", "health", "hosting"}) {
		t.Fatalf("SHOW SERVERS columns=%#v err=%v", defaultColumns, err)
	}

	details, err := session.Run("SHOW SERVERS YIELD *", nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS YIELD *: %v", err)
	}
	detailRows, err := details.Collect()
	if err != nil || len(detailRows) != 1 {
		t.Fatalf("SHOW SERVERS YIELD * rows=%#v err=%v", detailRows, err)
	}
	detailColumns, err := details.Keys()
	if err != nil || !reflect.DeepEqual(detailColumns, []string{"serverId", "name", "address", "httpAddress", "httpsAddress", "state", "health", "hosting", "requestedHosting", "tags", "allowedDatabases", "deniedDatabases", "modeConstraint", "version"}) {
		t.Fatalf("SHOW SERVERS YIELD * columns=%#v err=%v", detailColumns, err)
	}
	if got := detailRows[0].Values; got[0] != serverID || got[1] != serverID || got[2] != listener.Addr().String() ||
		got[5] != "Enabled" || got[6] != "Available" || !reflect.DeepEqual(got[7], []any{"neo4j"}) ||
		!reflect.DeepEqual(got[8], []any{"neo4j"}) || got[12] != "NONE" {
		t.Fatalf("SHOW SERVERS YIELD * row=%#v", got)
	}

	filtered, err := session.Run("SHOW SERVERS YIELD serverId, name, state WHERE state = 'Enabled' RETURN serverId, name", nil)
	if err != nil {
		t.Fatalf("filtered SHOW SERVERS: %v", err)
	}
	filteredRows, err := filtered.Collect()
	if err != nil || len(filteredRows) != 1 || !reflect.DeepEqual(filteredRows[0].Values, []any{serverID, serverID}) {
		t.Fatalf("filtered SHOW SERVERS rows=%#v err=%v", filteredRows, err)
	}
	whereFiltered, err := session.Run("SHOW SERVERS WHERE state = 'Enabled'", nil)
	if err != nil {
		t.Fatalf("SHOW SERVERS WHERE: %v", err)
	}
	whereRows, err := whereFiltered.Collect()
	if err != nil || len(whereRows) != 1 || !reflect.DeepEqual(whereRows[0].Values, wantDefault[0]) {
		t.Fatalf("SHOW SERVERS WHERE rows=%#v err=%v", whereRows, err)
	}

	session.Close()
	driver.Close()
	_ = listener.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("standalone SHOW SERVERS created sidecar/catalog files: entries=%#v err=%v", entries, err)
	}

	reopened, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := standaloneServerID(reopened.Info().ID); got != serverID {
		t.Fatalf("standalone server identity after reopen = %q, want %q", got, serverID)
	}
}
