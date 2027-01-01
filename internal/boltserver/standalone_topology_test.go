package boltserver

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestStandaloneTopologyCommandsFailClosedOverBolt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "standalone.gqlite")
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(database, "GrafQLite test")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	driver := newDriver(t, fmt.Sprintf("bolt://%s", listener.Addr()))
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})

	for _, query := range []string{
		`CREATE SERVER 'remote' ADDRESS 'localhost:7687'`,
		`ENABLE SERVER 'remote'`,
		`ALTER SERVER 'remote' SET OPTIONS {tags: ['zone-a']}`,
		`RENAME SERVER 'remote' TO 'renamed'`,
		`DROP SERVER 'remote'`,
		`REALLOCATE DATABASES`,
		`DEALLOCATE DATABASES FROM SERVER 'remote'`,
		`CREATE DATABASE analytics`,
		`START DATABASE analytics`,
		`STOP DATABASE neo4j`,
		`DROP DATABASE analytics IF EXISTS`,
		`ALTER DATABASE neo4j SET ACCESS READ ONLY`,
		`CREATE COMPOSITE DATABASE films`,
		`CREATE ALIAS a FOR DATABASE neo4j`,
		`ALTER ALIAS a SET DATABASE TARGET neo4j`,
		`DROP ALIAS a FOR DATABASE`,
		`SHOW ALIASES FOR DATABASE`,
		`DRYRUN REALLOCATE DATABASES`,
		`CALL dbms.cluster.cordonServer('x')`,
	} {
		result, runErr := session.Run(query, nil)
		if runErr == nil && result != nil {
			_, runErr = result.Consume()
		}
		if runErr == nil {
			t.Errorf("standalone accepted manager/cluster operation %q", query)
			continue
		}
		if codeOf(runErr) != "Neo.ClientError.Statement.UnsupportedAdministrationCommand" || !strings.Contains(runErr.Error(), "gql serve-root") {
			t.Errorf("%q failed without explaining standalone limitation: %v", query, runErr)
		}
	}

	if _, err := session.Run(`RETURN 1 AS value`, nil); err != nil {
		t.Fatalf("standalone file stopped serving after rejected topology commands: %v", err)
	}
	_ = session.Close()
	_ = driver.Close()
	_ = listener.Close()
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("rejected standalone operations created sidecar/catalog files: entries=%#v err=%v", entries, err)
	}
}
