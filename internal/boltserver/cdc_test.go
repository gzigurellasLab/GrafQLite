package boltserver

import (
	"fmt"
	"net"
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestSingleFileCDCTranslateIDOverBolt(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "cdc-translate.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetChangeCaptureMode("FULL"); err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	server := NewServer(database, "graphdb 1.0")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(func() {
		_ = listener.Close()
		_ = database.Close()
	})
	driver := newDriver(t, fmt.Sprintf("bolt://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port))
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()

	baselineResult, err := session.Run("CALL db.cdc.current() YIELD id RETURN id", nil)
	if err != nil {
		t.Fatalf("get CDC baseline over Bolt: %v", err)
	}
	baselineRecord, err := baselineResult.Single()
	if err != nil {
		t.Fatal(err)
	}
	baseline, ok := baselineRecord.Values[0].(string)
	if !ok {
		t.Fatalf("baseline cursor type = %T, value=%#v", baselineRecord.Values[0], baselineRecord.Values[0])
	}
	if _, err := session.Run("CREATE (:BoltCDCTranslate {value: 1})", nil); err != nil {
		t.Fatalf("create captured mutation over Bolt: %v", err)
	}
	translatedResult, err := session.Run("CALL db.cdc.translateId($from) YIELD id RETURN id", map[string]any{"from": baseline})
	if err != nil {
		t.Fatalf("translate CDC cursor over Bolt: %v", err)
	}
	translatedRecord, err := translatedResult.Single()
	if err != nil || translatedRecord.Values[0] != baseline {
		t.Fatalf("translated CDC cursor = %#v, err=%v; want %q", translatedRecord, err, baseline)
	}
	changesResult, err := session.Run("CALL db.cdc.query($from) YIELD event RETURN event", map[string]any{"from": translatedRecord.Values[0]})
	if err != nil {
		t.Fatalf("query from translated CDC cursor over Bolt: %v", err)
	}
	changes, err := changesResult.Collect()
	if err != nil || len(changes) != 1 {
		t.Fatalf("CDC query from translated cursor = %#v, err=%v", changes, err)
	}
}
