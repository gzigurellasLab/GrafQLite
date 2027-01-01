package db

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"testing"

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
	futureCursor := encodeCDCCursor("source-id", "source-epoch", ^uint64(0))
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

func TestCDCCursorAndSelectorValidation(t *testing.T) {
	cursor := encodeCDCCursor("db-id", "epoch", 42)
	if lsn, err := decodeCDCCursor(cursor, "db-id", "epoch"); err != nil || lsn != 42 {
		t.Fatalf("decode cursor = %d, %v", lsn, err)
	}
	for _, tc := range []struct {
		cursor, databaseID, epoch string
	}{
		{"not base64!", "db-id", "epoch"},
		{encodeCDCCursor("other", "epoch", 42), "db-id", "epoch"},
		{encodeCDCCursor("db-id", "old-epoch", 42), "db-id", "epoch"},
		{base64.RawURLEncoding.EncodeToString([]byte("db-id:epoch:not-a-number")), "db-id", "epoch"},
	} {
		if _, err := decodeCDCCursor(tc.cursor, tc.databaseID, tc.epoch); err == nil {
			t.Errorf("decode cursor %q unexpectedly succeeded", tc.cursor)
		}
	}

	for name, selectors := range map[string][]any{
		"non-map":           {"node"},
		"invalid-select":    {map[string]any{"select": "x"}},
		"invalid-operation": {map[string]any{"operation": "merge"}},
		"unknown-field":     {map[string]any{"database": "x"}},
	} {
		if _, err := parseCDCSelectors(selectors); err == nil {
			t.Errorf("parse %s selector unexpectedly succeeded", name)
		}
	}
	if _, err := parseCDCSelectors([]any{map[string]any{"select": "n", "operation": "u", "labels": []any{"Person"}, "changesTo": []string{"name"}}}); err != nil {
		t.Fatalf("parse valid selector: %v", err)
	}
}

func TestCDCSelectorPredicates(t *testing.T) {
	event := map[string]any{
		"eventType": "n", "operation": "u", "elementId": "7", "type": "",
		"state": map[string]any{
			"before": map[string]any{"labels": []any{"Person", "Old"}, "properties": map[string]any{"name": "Ada"}},
			"after":  map[string]any{"labels": []any{"Person", "New"}, "properties": map[string]any{"name": "Ada", "city": "Rome"}},
		},
	}
	selectors, err := parseCDCSelectors([]any{
		map[string]any{"select": "n", "operation": "u", "elementId": "7", "labels": []any{"Person", "New"}, "changesTo": []any{"name", "city"}},
		map[string]any{"select": "r"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cdcEventMatchesAny(event, selectors) {
		t.Fatal("matching selector did not accept event")
	}
	for _, selector := range []cdcSelector{
		{"select": "r"},
		{"operation": "c"},
		{"elementId": "8"},
		{"type": "KNOWS"},
		{"labels": []any{"Person", "Missing"}},
		{"labels": 7},
		{"changesTo": []any{"unknown"}},
		{"changesTo": 7},
	} {
		if cdcEventMatches(event, selector) {
			t.Errorf("non-matching selector %#v accepted event", selector)
		}
	}
	if got, ok := cdcStringList([]string{"a", "b"}); !ok || !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("string-list conversion = %#v, %v", got, ok)
	}
	if got, ok := cdcStringList([]any{"a", 1}); ok || got != nil {
		t.Fatalf("invalid string-list conversion = %#v, %v", got, ok)
	}
	if got := cdcEndpoint(nil, nil); got["elementId"] != "" || !reflect.DeepEqual(got["labels"], []string{}) {
		t.Fatalf("nil endpoint = %#v", got)
	}
}

func TestSingleFileCDCKeyAndRelationshipEndpointSelectors(t *testing.T) {
	database, err := OpenSingleFile(t.TempDir() + "/cdc-keys.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	if err := database.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE CONSTRAINT cdc_key_person FOR (n:CDCKeyPerson) REQUIRE (n.tenant, n.id) IS NODE KEY`,
		`CREATE CONSTRAINT cdc_key_link FOR ()-[r:CDCKeyLink]-() REQUIRE r.code IS RELATIONSHIP KEY`,
	} {
		if _, err := database.Query(statement); err != nil {
			t.Fatalf("create key constraint %q: %v", statement, err)
		}
	}
	cursor, err := database.CDCCurrentID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CREATE (a:CDCKeyPerson {tenant: 'acme', id: 7}), (b:CDCKeyPerson {tenant: 'acme', id: 8}) CREATE (a)-[:CDCKeyLink {code: 'follows'}]->(b)`); err != nil {
		t.Fatalf("create key-constrained graph: %v", err)
	}
	rows, err := database.CDCQuery(cursor, nil)
	if err != nil || len(rows) != 3 {
		t.Fatalf("captured key events = %#v, err=%v", rows, err)
	}
	for _, row := range rows {
		event, ok := row[4].(map[string]any)
		if !ok {
			t.Fatalf("event = %#v", row[4])
		}
		switch event["eventType"] {
		case "n":
			keys, ok := event["keys"].(map[string]any)
			if !ok || !cdcKeyMatches(keys, map[string]any{"tenant": "acme"}) {
				t.Errorf("node key event = %#v", event)
			}
		case "r":
			if !cdcKeyMatches(event["keys"], map[string]any{"code": "follows"}) {
				t.Errorf("relationship key event = %#v", event)
			}
			if !cdcEndpointMatches(event["start"], cdcSelector{"labels": []any{"CDCKeyPerson"}, "key": map[string]any{"id": int64(7)}}) {
				t.Errorf("relationship start endpoint = %#v", event["start"])
			}
			if !cdcEndpointMatches(event["end"], cdcSelector{"labels": []any{"CDCKeyPerson"}, "key": map[string]any{"tenant": "acme", "id": int64(8)}}) {
				t.Errorf("relationship end endpoint = %#v", event["end"])
			}
		default:
			t.Errorf("unexpected event type: %#v", event["eventType"])
		}
	}
	selected, err := database.CDCQuery(cursor, []any{map[string]any{
		"select": "r", "key": map[string]any{"code": "follows"},
		"start": map[string]any{"labels": []any{"CDCKeyPerson"}, "key": map[string]any{"id": int64(7)}},
		"end":   map[string]any{"labels": []any{"CDCKeyPerson"}, "key": map[string]any{"id": int64(8)}},
	}})
	if err != nil || len(selected) != 1 {
		t.Fatalf("relationship key/endpoint selector = %#v, err=%v", selected, err)
	}
	for _, invalid := range []map[string]any{
		{"select": "r", "key": []any{"bad"}},
		{"select": "r", "start": map[string]any{"operation": "c"}},
		{"select": "r", "end": map[string]any{"labels": []any{"valid", 1}}},
	} {
		if _, err := database.CDCQuery(cursor, []any{invalid}); err == nil {
			t.Errorf("invalid CDC selector %#v was accepted", invalid)
		}
	}
}

func TestCDCKeySelectorValidationAndConstraintSnapshot(t *testing.T) {
	for _, invalid := range []any{
		"not-a-map",
		map[string]any{"unexpected": true},
		map[string]any{"select": 1},
		map[string]any{"select": "r"},
		map[string]any{"key": []any{"id"}},
		map[string]any{"labels": "Person"},
	} {
		if _, err := parseCDCNodeSelector(invalid, 0, "start"); err == nil {
			t.Errorf("invalid nested selector %#v was accepted", invalid)
		}
	}
	if _, err := parseCDCNodeSelector(map[string]any{"select": "n", "key": map[string]any{"id": 1}, "labels": []any{"Person"}}, 0, "start"); err != nil {
		t.Fatalf("valid nested selector rejected: %v", err)
	}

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
	if got := cdcConstraintKeyValues(nil, []string{"id"}); got != nil {
		t.Fatalf("missing key value = %#v", got)
	}
	if !cdcKeyMatches(map[string]any{"Person": []any{map[string]any{"id": int64(4)}}}, map[string]any{"id": int64(4)}) || cdcKeyMatches(map[string]any{"Person": []any{map[string]any{"id": int64(4)}}}, map[string]any{"id": int64(5)}) || cdcKeyMatches("invalid", map[string]any{"id": int64(4)}) {
		t.Fatal("node key selector matching did not distinguish valid, mismatched, and malformed key data")
	}
	if !cdcKeyMapMatches([]any{"invalid", map[string]any{"id": int64(4)}}, map[string]any{"id": int64(4)}) || cdcKeyMapMatches([]any{"invalid"}, map[string]any{"id": int64(4)}) || cdcKeyMapMatches(42, map[string]any{"id": int64(4)}) {
		t.Fatal("key map matching did not handle malformed candidates")
	}
	if cdcEndpointMatches("invalid", cdcSelector{}) || cdcEndpointMatches(map[string]any{"elementId": "1", "labels": []any{"Person"}}, cdcSelector{"elementId": "2"}) || cdcEndpointMatches(map[string]any{"elementId": "1", "labels": []any{"Person"}}, cdcSelector{"labels": []any{"Missing"}}) || cdcEndpointMatches(map[string]any{"elementId": "1", "labels": []any{"Person"}}, cdcSelector{"key": map[string]any{"id": 4}}) {
		t.Fatal("relationship endpoint selector accepted malformed or mismatching endpoint data")
	}
	if cdcEndpointMatches(map[string]any{"elementId": "1", "labels": []any{"Person"}}, cdcSelector{"labels": "Person"}) {
		t.Fatal("endpoint selector accepted labels with a non-list value")
	}
	if got := cdcNodeKeys(nil, constraints); len(got) != 0 {
		t.Fatalf("nil node keys = %#v", got)
	}
	if got := cdcNodeKeys(&graph.Node{Labels: []string{"Person"}, Props: map[string]any{"id": int64(4)}}, constraints); len(got) != 0 {
		t.Fatalf("node without a matching key constraint = %#v", got)
	}
	if got := cdcRelationshipKeys(nil, constraints); len(got) != 0 {
		t.Fatalf("nil relationship keys = %#v", got)
	}
	if got := cdcRelationshipKeys(&graph.Relationship{Type: "OTHER", Props: map[string]any{"code": "x"}}, constraints); len(got) != 0 {
		t.Fatalf("relationship without matching key constraint = %#v", got)
	}
}

func TestCDCEventsCreateUpdateDeleteAndDiffStates(t *testing.T) {
	before, after := graph.New(), graph.New()
	if err := before.AdoptNode(1, []string{"Person", "Old"}, map[string]any{"name": "Ada", "city": "Rome"}); err != nil {
		t.Fatal(err)
	}
	if err := before.AdoptNode(2, []string{"Person"}, map[string]any{"name": "Lin"}); err != nil {
		t.Fatal(err)
	}
	if err := before.AdoptRel(10, "KNOWS", 1, 2, map[string]any{"since": int64(2020)}); err != nil {
		t.Fatal(err)
	}
	if err := before.AdoptRel(12, "LIKES", 1, 2, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := after.AdoptNode(1, []string{"Person", "New"}, map[string]any{"name": "Ada", "city": "Turin"}); err != nil {
		t.Fatal(err)
	}
	if err := after.AdoptNode(3, []string{"Person"}, map[string]any{"name": "Sam"}); err != nil {
		t.Fatal(err)
	}
	if err := after.AdoptRel(10, "KNOWS", 1, 2, map[string]any{"since": int64(2021)}); err != nil {
		t.Fatal(err)
	}
	if err := after.AdoptRel(11, "KNOWS", 1, 3, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"FULL", "DIFF"} {
		events := cdcEvents(before, after, mode)
		if len(events) != 6 {
			t.Fatalf("%s events = %#v, want create node+relationship, update node+relationship, and delete node+relationship", mode, events)
		}
		want := []string{"c", "c", "u", "u", "d", "d"}
		for index, operation := range want {
			if events[index]["operation"] != operation {
				t.Errorf("%s event[%d] operation = %#v", mode, index, events[index]["operation"])
			}
		}
		updateNode := events[2]
		state := updateNode["state"].(map[string]any)
		beforeState, afterState := state["before"].(map[string]any), state["after"].(map[string]any)
		if mode == "DIFF" {
			if !reflect.DeepEqual(beforeState["properties"], map[string]any{"city": "Rome"}) || !reflect.DeepEqual(afterState["properties"], map[string]any{"city": "Turin"}) {
				t.Errorf("DIFF update property state before=%#v after=%#v", beforeState, afterState)
			}
			if !reflect.DeepEqual(updateNode["labels"], []string{"New", "Old"}) {
				t.Errorf("DIFF changed labels = %#v", updateNode["labels"])
			}
		} else if !reflect.DeepEqual(afterState["properties"], map[string]any{"name": "Ada", "city": "Turin"}) {
			t.Errorf("FULL update state = %#v", afterState)
		}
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
	if _, err := database.CDCQuery(encodeCDCCursor("wrong-database", "epoch", 1), nil); err == nil {
		t.Fatal("cursor belonging to another database accepted")
	}
	store, ok := database.ds.(*storage.SingleFileStore)
	if !ok {
		t.Fatal("single-file store unavailable")
	}
	if _, err := database.CDCQuery(encodeCDCCursor(database.Info().ID, store.ChangeCaptureEpoch(), ^uint64(0)), nil); err == nil {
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

func TestCDCHelperEdgeCases(t *testing.T) {
	if cloneCDCProperties(nil) != nil {
		t.Fatal("nil properties should remain nil")
	}
	if got := cdcChangedPropertyValues(map[string]any{"same": "x"}, map[string]any{"same": "x", "removed": "y"}); !reflect.DeepEqual(got, map[string]any{"removed": nil}) {
		t.Fatalf("removed-property diff = %#v", got)
	}
	if got := cdcEvents(graph.New(), graph.New(), "FULL"); len(got) != 0 {
		t.Fatalf("empty graph diff produced events: %#v", got)
	}
	database, err := OpenSingleFile(t.TempDir() + "/invalid-selector.gqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	if err := database.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CDCQuery("", []any{"not-a-map"}); err == nil {
		t.Fatal("non-map selector accepted")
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
