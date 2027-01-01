package boltserver

import (
	"fmt"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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

// Every event tells who changed the element, when, and from where.
func TestMetadataOfCapturedChanges(t *testing.T) {
	database, err := db.OpenSingleFile(filepath.Join(t.TempDir(), "changes.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.SetChangeCaptureMode("DIFF"); err != nil {
		t.Fatal(err)
	}
	connect := serveUsers(t, NewServerWithUsers(database, "test", map[string]User{
		"neo4j": {Password: "password", Roles: []string{"admin"}},
		"bob":   {Password: "password", Roles: []string{"editor", "publisher"}},
	}))
	driver := connect("neo4j")
	from := runQuery(t, driver, `CALL db.cdc.current() YIELD id RETURN id`, nil)[0].Values[0]
	before := time.Now()

	day := neo4j.DateOf(time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC))
	metadata := map[string]any{"app": "people", "client": int64(42), "day": day, "list": []any{1.0, nil}}
	session := driver.NewSession(neo4j.SessionConfig{ImpersonatedUser: "bob"})
	defer session.Close()
	if result, err := session.Run(`CREATE (:Implicit)`, nil, neo4j.WithTxMetadata(metadata)); err != nil {
		t.Fatal(err)
	} else if _, err := result.Consume(); err != nil {
		t.Fatal(err)
	}
	explicit, err := connect("bob").NewSession(neo4j.SessionConfig{}).BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`CREATE (:Explicit)`, `CALL tx.setMetaData({app: 'late'})`, `RETURN 1`} {
		if _, err := explicit.Run(query, nil); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(20 * time.Millisecond)
	if err := explicit.Commit(); err != nil {
		t.Fatal(err)
	}
	runQuery(t, driver, `UNWIND [1, 2] AS i CALL (i) { CREATE (:Batch {i: i}) } IN TRANSACTIONS OF 1 ROW`, nil)
	after := time.Now()

	var got []map[string]any
	for _, record := range runQuery(t, driver, `CALL db.cdc.query($from) YIELD metadata RETURN metadata`, map[string]any{"from": from}) {
		got = append(got, record.Values[0].(map[string]any))
	}
	if len(got) != 4 {
		t.Fatalf("%d events, want 4", len(got))
	}
	for i, want := range []map[string]any{
		{"authenticatedUser": "neo4j", "executingUser": "bob", "txMetadata": metadata},
		{"authenticatedUser": "bob", "executingUser": "bob", "txMetadata": map[string]any{"app": "late"}},
		{"authenticatedUser": "neo4j", "executingUser": "neo4j", "txMetadata": map[string]any{}},
		{"authenticatedUser": "neo4j", "executingUser": "neo4j", "txMetadata": map[string]any{}},
	} {
		want["captureMode"], want["connectionType"] = "DIFF", "bolt"
		want["databaseId"], want["databaseName"] = database.Info().ID, "neo4j"
		started, _ := got[i]["txStartTime"].(time.Time)
		committed, _ := got[i]["txCommitTime"].(time.Time)
		if started.Before(before.Truncate(time.Microsecond)) || committed.Before(started) || committed.After(after) {
			t.Errorf("event %d: from %v to %v, want between %v and %v", i, got[i]["txStartTime"], got[i]["txCommitTime"], before, after)
		}
		if i == 1 && committed.Sub(started) < 20*time.Millisecond {
			t.Errorf("the transaction took %v", committed.Sub(started))
		}
		for _, name := range []string{"connectionClient", "connectionServer"} {
			if address, _ := got[i][name].(string); !strings.HasPrefix(address, "127.0.0.1:") {
				t.Errorf("event %d: %s = %v", i, name, got[i][name])
			}
			delete(got[i], name)
		}
		if _, exists := got[i]["serverId"]; !exists {
			t.Errorf("event %d has no serverId", i)
		}
		for _, name := range []string{"txStartTime", "txCommitTime", "serverId"} {
			delete(got[i], name)
		}
		if !reflect.DeepEqual(got[i], want) {
			t.Errorf("event %d: %v\nwant %v", i, got[i], want)
		}
	}

	for selector, want := range map[string]int{
		`{select: 'e', executingUser: 'bob'}`:                             2,
		`{select: 'n', executingUser: 'bob', authenticatedUser: 'neo4j'}`: 1,
		`{select: 'r', executingUser: 'bob'}`:                             0,
		`{select: 'e', txMetadata: {app: 'people'}}`:                      1,
		`{select: 'e', txMetadata: {app: 'people', client: 42}}`:          1,
		`{select: 'e', txMetadata: {app: 'people', client: 43}}`:          0,
		`{select: 'e', txMetadata: {day: date('2026-05-04')}}`:            1,
		`{select: 'n', labels: ['Batch'], authenticatedUser: 'neo4j'}`:    2,
	} {
		records := runQuery(t, driver, `CALL db.cdc.query($from, [`+selector+`]) YIELD seq RETURN seq`, map[string]any{"from": from})
		if len(records) != want {
			t.Errorf("%s: %d events, want %d", selector, len(records), want)
		}
	}
}
