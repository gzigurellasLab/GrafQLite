package db

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

func TestSingleFileCDCProceduresCaptureCommitAndSelectors(t *testing.T) {
	path := t.TempDir() + "/cdc.gqlite"
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	if _, err := database.Query(`CALL db.cdc.current()`); err == nil {
		t.Fatal("CDC current cursor succeeded while capture was disabled")
	}
	if err := database.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	baseline, err := database.Query(`CALL db.cdc.current() YIELD id, txCommitTime RETURN id, txCommitTime`)
	if err != nil || len(baseline.Rows) != 1 {
		t.Fatalf("current CDC cursor = %#v, err=%v", baseline, err)
	}
	cursor := baseline.Rows[0][0].(string)
	shortCursor, err := database.Query(`CALL cdc.current() YIELD id RETURN id`)
	if err != nil || len(shortCursor.Rows) != 1 || shortCursor.Rows[0][0] != cursor {
		t.Fatalf("short CDC current alias = %#v, err=%v", shortCursor, err)
	}
	translated, err := database.QueryParams(`CALL db.cdc.translateId($from) YIELD id RETURN id`, map[string]any{"from": cursor})
	if err != nil || len(translated.Rows) != 1 || translated.Rows[0][0] != cursor {
		t.Fatalf("translate current CDC cursor = %#v, err=%v", translated, err)
	}
	if _, err := database.Query(`CREATE (a:CDCNode {name: 'Ada'}), (b:CDCNode {name: 'Lin'}) CREATE (a)-[:CDC_KNOWS {since: 2020}]->(b)`); err != nil {
		t.Fatalf("create captured graph: %v", err)
	}
	current, err := database.Query(`CALL db.cdc.current() YIELD txCommitTime RETURN txCommitTime`)
	if err != nil || len(current.Rows) != 1 || current.Rows[0][0] == nil {
		t.Fatalf("current CDC commit time = %#v, err=%v", current, err)
	}
	changes, err := database.QueryParams(`CALL db.cdc.query($cursor) YIELD id, txId, seq, metadata, event RETURN id, txId, seq, metadata, event`, map[string]any{"cursor": cursor})
	if err != nil {
		t.Fatalf("query captured changes: %v", err)
	}
	if len(changes.Rows) != 3 {
		t.Fatalf("captured create events = %#v, want two nodes and one relationship", changes.Rows)
	}
	shortChanges, err := database.QueryParams(`CALL cdc.query($cursor) YIELD event RETURN event`, map[string]any{"cursor": cursor})
	if err != nil || len(shortChanges.Rows) != len(changes.Rows) {
		t.Fatalf("short CDC query alias = %#v, err=%v", shortChanges, err)
	}
	earliest, err := database.Query(`CALL cdc.earliest() YIELD id RETURN id`)
	if err != nil || len(earliest.Rows) != 1 {
		t.Fatalf("short CDC earliest alias = %#v, err=%v", earliest, err)
	}
	for index, row := range changes.Rows {
		if row[1] != int64(1) || row[2] != int64(index) {
			t.Fatalf("event cursor/order row[%d] = %#v", index, row)
		}
	}
	nodeEvent, ok := changes.Rows[0][4].(map[string]any)
	if !ok || nodeEvent["eventType"] != "n" || nodeEvent["operation"] != "c" {
		t.Fatalf("first create event = %#v", changes.Rows[0][4])
	}
	state, _ := nodeEvent["state"].(map[string]any)
	if state["before"] != nil {
		t.Fatalf("node creation before-state = %#v", state["before"])
	}
	metadata, _ := changes.Rows[0][3].(map[string]any)
	if metadata["captureMode"] != "FULL" || metadata["databaseName"] == "" {
		t.Fatalf("CDC transaction metadata = %#v", metadata)
	}

	selected, err := database.QueryParams(`CALL db.cdc.query($cursor, $selectors) YIELD event RETURN event`, map[string]any{
		"cursor":    cursor,
		"selectors": []any{map[string]any{"select": "r", "type": "CDC_KNOWS", "operation": "c"}},
	})
	if err != nil || len(selected.Rows) != 1 {
		t.Fatalf("relationship CDC selector = %#v, err=%v", selected, err)
	}
	relEvent, _ := selected.Rows[0][0].(map[string]any)
	if relEvent["eventType"] != "r" || relEvent["type"] != "CDC_KNOWS" {
		t.Fatalf("selected relationship event = %#v", relEvent)
	}
	if _, err := database.QueryParams(`CALL db.cdc.query($cursor, $selectors)`, map[string]any{"cursor": cursor, "selectors": []any{map[string]any{"unknown": true}}}); err == nil {
		t.Fatal("unknown CDC selector field was accepted")
	}
}

func TestCDCTranslateIDRebindsCursorToTargetFile(t *testing.T) {
	source, err := OpenSingleFile(t.TempDir() + "/source.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close() //nolint:errcheck
	target, err := OpenSingleFile(t.TempDir() + "/target.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close() //nolint:errcheck
	if err := source.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	if err := target.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	foreignCursor, err := source.CDCCurrentID()
	if err != nil {
		t.Fatal(err)
	}
	targetBaseline, err := target.CDCCurrentID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Query(`CREATE (:CDCSource {value: 1})`); err != nil {
		t.Fatal(err)
	}
	if _, err := target.Query(`CREATE (:CDCTarget {value: 1})`); err != nil {
		t.Fatal(err)
	}
	translated, err := target.CDCTranslateID(foreignCursor)
	if err != nil {
		t.Fatalf("translate foreign CDC cursor: %v", err)
	}
	if translated != targetBaseline {
		t.Fatalf("translated cursor = %q, target baseline = %q", translated, targetBaseline)
	}
	rows, err := target.CDCQuery(translated, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("query translated target cursor = %#v, err=%v", rows, err)
	}
	if _, err := target.CDCTranslateID("malformed"); err == nil {
		t.Fatal("malformed foreign cursor was translated")
	}
	futureCursor := changeCursor{"source-id", "source-epoch", ^uint64(0), wholeTransaction}.String()
	if _, err := target.CDCTranslateID(futureCursor); err == nil {
		t.Fatal("future foreign cursor was translated")
	}
	if err := target.SetChangeCaptureMode("OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := target.CDCTranslateID(foreignCursor); err == nil {
		t.Fatal("cursor translated while CDC capture was disabled")
	}
}

func TestSingleFileCDCDiffModeReopensAndInvalidatesDisabledCursor(t *testing.T) {
	path := t.TempDir() + "/cdc-diff.gqlite"
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetChangeCaptureMode("DIFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (n:CDCUpdate {name: 'before', city: 'Rome'})`); err != nil {
		t.Fatal(err)
	}
	baseline, err := database.CDCCurrentID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`MATCH (n:CDCUpdate) SET n.city = 'Turin'`); err != nil {
		t.Fatal(err)
	}
	if err := database.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := database.CDCQuery(baseline, nil)
	if err != nil || len(changes) != 1 {
		t.Fatalf("reopened DIFF changes = %#v, err=%v", changes, err)
	}
	event, _ := changes[0][4].(map[string]any)
	state, _ := event["state"].(map[string]any)
	before, _ := state["before"].(map[string]any)
	after, _ := state["after"].(map[string]any)
	if !reflect.DeepEqual(before["properties"], map[string]any{"city": "Rome"}) || !reflect.DeepEqual(after["properties"], map[string]any{"city": "Turin"}) {
		t.Fatalf("DIFF property states before=%#v after=%#v", before, after)
	}
	oldCursor := baseline
	if err := database.SetChangeCaptureMode("OFF"); err != nil {
		t.Fatal(err)
	}
	if err := database.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CDCQuery(oldCursor, nil); err == nil {
		t.Fatal("cursor from the disabled CDC epoch was accepted")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestChangeCursors(t *testing.T) {
	for _, cursor := range []changeCursor{{"db-id", "epoch", 42, wholeTransaction}, {"db-id", "epoch", 42, 3}} {
		if got, err := parseChangeCursor(cursor.String()); err != nil || got != cursor {
			t.Errorf("cursor %v became %v, %v", cursor, got, err)
		}
	}
	for _, text := range []string{"db-id:epoch", ":epoch:42", "db-id:epoch:not-a-number", "db-id:epoch:42:-2", "db-id:epoch:42:x", "db-id:epoch:42:1:1"} {
		if got, err := parseChangeCursor(base64.RawURLEncoding.EncodeToString([]byte(text))); err == nil {
			t.Errorf("%s was read as %v", text, got)
		}
	}
	if got, err := parseChangeCursor("not base64!"); err == nil {
		t.Errorf("read as %v", got)
	}
}

func TestCDCConstraintSnapshot(t *testing.T) {
	database, err := OpenSingleFile(t.TempDir() + "/cdc-constraint-snapshot.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	database.constraintsMu.Lock()
	database.constraints = []uniqueConstraint{
		{Kind: "NODE_KEY", EntityType: "NODE", Label: "Zed", Properties: []string{"last", "first"}},
		{Kind: "NODE_KEY", EntityType: "NODE", Label: "Alpha", Property: "id"},
		{Kind: "RELATIONSHIP_KEY", EntityType: "RELATIONSHIP", Label: "LINK", Properties: []string{"code"}},
		{Kind: "NODE_UNIQUENESS", EntityType: "NODE", Label: "Ignored", Property: "id"},
		{Kind: "NODE_KEY", EntityType: "NODE", Label: "Empty"},
	}
	database.constraintsMu.Unlock()
	constraints := database.cdcKeyConstraints()
	if len(constraints) != 3 || constraints[0].Label != "Alpha" || constraints[0].Properties[0] != "id" || constraints[1].Label != "Zed" || !reflect.DeepEqual(constraints[1].Properties, []string{"first", "last"}) || constraints[2].Label != "LINK" {
		t.Fatalf("key constraint snapshot = %#v", constraints)
	}
}

func TestCDCEarliestIDAndDisabledStore(t *testing.T) {
	database, err := OpenSingleFile(t.TempDir() + "/earliest.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	if _, err := database.CDCEarliestID(); err == nil {
		t.Fatal("earliest cursor succeeded while capture is disabled")
	}
	if _, err := database.Query(`CREATE (n:CDCOff {value: 0})`); err != nil {
		t.Fatalf("commit with capture disabled: %v", err)
	}
	if err := database.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	if database.ChangeCaptureMode() != "FULL" {
		t.Fatalf("native capture mode = %q", database.ChangeCaptureMode())
	}
	if err := database.SetChangeCaptureMode("INVALID"); err == nil {
		t.Fatal("invalid mode accepted")
	}
	early, err := database.CDCEarliestID()
	if err != nil {
		t.Fatal(err)
	}
	current, err := database.CDCCurrentID()
	if err != nil || early != current {
		t.Fatalf("empty earliest/current cursor = %q/%q, err=%v", early, current, err)
	}
	if _, err := database.Query(`CREATE (n:CDCFirst {value: 1})`); err != nil {
		t.Fatal(err)
	}
	early, err = database.CDCEarliestID()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.CDCQuery(early, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("earliest cursor should return the first retained event: %#v, %v", rows, err)
	}
	if _, err := database.CDCQuery("invalid", nil); err == nil {
		t.Fatal("malformed CDC cursor accepted")
	}
	if _, err := database.CDCQuery(changeCursor{"wrong-database", "epoch", 1, wholeTransaction}.String(), nil); err == nil {
		t.Fatal("cursor belonging to another database accepted")
	}
	store, ok := database.ds.(*storage.SingleFileStore)
	if !ok {
		t.Fatal("single-file store unavailable")
	}
	if _, err := database.CDCQuery(database.cursorAfter(store, ^uint64(0)), nil); err == nil {
		t.Fatal("future CDC cursor accepted")
	}
}

func TestCDCReadOnlyAndLegacyStoreErrors(t *testing.T) {
	database, err := OpenSingleFile(t.TempDir() + "/readonly.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err := database.SetChangeCaptureMode("FULL"); err == nil {
		t.Fatal("CDC mode change succeeded on a read-only database")
	}
	if err := database.SetReadOnly(false); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	legacy, err := Open(t.TempDir() + "/legacy")
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close() //nolint:errcheck
	if legacy.ChangeCaptureMode() != "OFF" {
		t.Fatalf("legacy store capture mode = %q, want OFF", legacy.ChangeCaptureMode())
	}
	if err := legacy.SetChangeCaptureMode("FULL"); err == nil {
		t.Fatal("legacy store accepted native-file CDC configuration")
	}
	if _, err := legacy.CDCCurrentID(); err == nil {
		t.Fatal("legacy store returned CDC cursor")
	}
	if _, err := legacy.Query(`CREATE (n:LegacyCDC {value: 1})`); err != nil {
		t.Fatalf("legacy store commit without CDC: %v", err)
	}
}

func TestCDCQueryRejectsCorruptStoredBatches(t *testing.T) {
	for name, payload := range map[string][]byte{
		"invalid-json": []byte("{"),
		"invalid-before": func() []byte {
			encoded, _ := json.Marshal(storedCDCChange{Before: []byte("not a graph"), After: storage.MarshalBytes(graph.New())})
			return encoded
		}(),
		"invalid-after": func() []byte {
			encoded, _ := json.Marshal(storedCDCChange{Before: storage.MarshalBytes(graph.New()), After: []byte("not a graph")})
			return encoded
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			database, err := OpenSingleFile(t.TempDir() + "/corrupt.gqlite")
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close() //nolint:errcheck
			if err := database.SetChangeCaptureMode("FULL"); err != nil {
				t.Fatal(err)
			}
			cursor, err := database.CDCCurrentID()
			if err != nil {
				t.Fatal(err)
			}
			store := database.ds.(*storage.SingleFileStore)
			lsn, before := store.Snapshot()
			after := graph.Clone(before)
			if _, err := after.AddNode([]string{"CDCInvalid"}, map[string]any{"value": int64(1)}); err != nil {
				t.Fatal(err)
			}
			if err := store.CommitTxWithChanges(lsn, storage.DiffGraphs(before, after), payload); err != nil {
				t.Fatal(err)
			}
			if _, err := database.CDCQuery(cursor, nil); err == nil {
				t.Fatal("corrupt CDC batch was accepted")
			}
		})
	}
}

// Only Cypher 25 has the commit time without asking for it.
func TestCurrentChangeIdentifierInBothVersionsOfCypher(t *testing.T) {
	d := capturing(t, "DIFF")
	before := time.Now()
	mustQuery(t, d, `CREATE ()`)
	for query, want := range map[string]string{
		`CALL db.cdc.current()`:                    "[id]",
		`CYPHER 5 CALL db.cdc.current() YIELD *`:   "[id]",
		`CYPHER 25 CALL db.cdc.current()`:          "[id txCommitTime]",
		`CYPHER 25 CALL db.cdc.current() YIELD *`:  "[id txCommitTime]",
		`CALL db.cdc.current() YIELD txCommitTime`: "[txCommitTime]", // an extension
		`CYPHER 25 CALL db.cdc.current() YIELD id`: "[id]",
		`CYPHER 5 EXPLAIN CALL db.cdc.current()`:   "[id]",
	} {
		result, err := d.Query(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Columns); got != want {
			t.Errorf("%s returns %s, want %s", query, got, want)
		}
	}
	for version, want := range map[string]string{
		"5": "db.cdc.current() :: (id :: STRING)", "25": "db.cdc.current() :: (id :: STRING, txCommitTime :: ZONED DATETIME)",
	} {
		rows := rowsOf(t, d, `CYPHER `+version+` SHOW PROCEDURES YIELD name, signature WHERE name = 'db.cdc.current' RETURN signature`)
		if got := fmt.Sprint(rows); got != "[["+want+"]]" {
			t.Errorf("signature in Cypher %s: %s", version, got)
		}
	}
	committed, known, err := d.CDCCurrentCommitTime()
	if err != nil || !known || committed.Before(before) {
		t.Errorf("committed at %v, %v, %v", committed, known, err)
	}
}
