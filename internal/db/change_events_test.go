package db

import (
	"errors"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// capturing opens a database that captures its changes.
func capturing(t *testing.T, mode string) *DB {
	t.Helper()
	d, err := OpenSingleFile(t.TempDir() + "/changes.gqlite")
	must(t, err)
	t.Cleanup(func() { _ = d.Close() })
	must(t, d.SetChangeCaptureMode(mode))
	return d
}

// changesOf runs the statements and returns the events of the last one.
func changesOf(t *testing.T, d *DB, statements ...string) []map[string]any {
	t.Helper()
	for _, statement := range statements[:len(statements)-1] {
		mustQuery(t, d, statement)
	}
	from, err := d.CDCCurrentID()
	must(t, err)
	mustQuery(t, d, statements[len(statements)-1])
	rows, err := d.CDCQuery(from, nil)
	must(t, err)
	events := make([]map[string]any, len(rows))
	for i, row := range rows {
		events[i] = row[4].(map[string]any)
	}
	return events
}

func state(labels []any, properties map[string]any) map[string]any {
	return map[string]any{"labels": labels, "properties": properties}
}

func TestChangeEventsNameElementsLikeElementId(t *testing.T) {
	d := capturing(t, "FULL")
	events := changesOf(t, d, `CREATE (:A)-[:R]->(:B)`)
	ids := rowsOf(t, d, `MATCH (a:A)-[r]->(b) RETURN elementId(a), elementId(r), elementId(b)`)[0]
	if len(events) != 3 {
		t.Fatalf("events: %v", events)
	}
	relationship := events[2]
	got := []any{events[0]["elementId"], relationship["elementId"], events[1]["elementId"]}
	if !reflect.DeepEqual(got, []any(ids)) {
		t.Errorf("elements of the events: %v, want %v", got, ids)
	}
	if start := relationship["start"].(map[string]any)["elementId"]; start != ids[0] {
		t.Errorf("start %v, want %v", start, ids[0])
	}
	if end := relationship["end"].(map[string]any)["elementId"]; end != ids[2] {
		t.Errorf("end %v, want %v", end, ids[2])
	}
}

func TestQueriesUseLabelsOfChangeEvents(t *testing.T) {
	d := capturing(t, "FULL")
	from, err := d.CDCCurrentID()
	must(t, err)
	mustQuery(t, d, `CREATE (:A:B)`)
	result, err := d.QueryParams(`CALL db.cdc.query($from) YIELD event RETURN event.labels[1], 'A' IN event.state.after.labels`, map[string]any{"from": from})
	must(t, err)
	if got := result.Rows[0]; !reflect.DeepEqual([]any(got), []any{"B", true}) {
		t.Errorf("labels: %v", got)
	}
}

// The labels of an event are those before the change, in every mode; the
// states have all labels and properties, or in the mode DIFF the changed ones.
func TestStatesOfChangeEvents(t *testing.T) {
	const node = `CREATE (:Person:Old {name: 'Ada', city: 'Rome', gone: 1})`
	const change = `MATCH (n:Person) SET n:New, n.city = 'Turin', n.age = 36 REMOVE n:Old, n.gone`
	old, current := []any{"Person", "Old"}, []any{"Person", "New"}
	for _, test := range []struct {
		mode, statement string
		labels          []any
		before, after   any
	}{
		{"FULL", change, old,
			state(old, map[string]any{"name": "Ada", "city": "Rome", "gone": int64(1)}),
			state(current, map[string]any{"name": "Ada", "city": "Turin", "age": int64(36)})},
		{"DIFF", change, old,
			state([]any{"Old"}, map[string]any{"city": "Rome", "gone": int64(1)}),
			state([]any{"New"}, map[string]any{"city": "Turin", "age": int64(36)})},
		{"DIFF", `MATCH (n:Person) SET n.age = 36`, old,
			state([]any{}, map[string]any{}), state([]any{}, map[string]any{"age": int64(36)})},
		{"DIFF", `MATCH (n:Person) DELETE n`, old,
			state(old, map[string]any{"name": "Ada", "city": "Rome", "gone": int64(1)}), nil},
		{"DIFF", `CREATE ()`, []any{}, nil, state([]any{}, map[string]any{})},
	} {
		events := changesOf(t, capturing(t, test.mode), node, test.statement)
		if len(events) != 1 {
			t.Fatalf("%s %s: %v", test.mode, test.statement, events)
		}
		if got := events[0]["labels"]; !reflect.DeepEqual(got, test.labels) {
			t.Errorf("%s %s: labels %v, want %v", test.mode, test.statement, got, test.labels)
		}
		if got, want := events[0]["state"], any(map[string]any{"before": test.before, "after": test.after}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s: state\n%#v, want\n%#v", test.mode, test.statement, got, want)
		}
	}
}

// Every key constraint gives keys, and so do a uniqueness and an existence
// constraint on the same properties. A change has the keys from before it.
func TestKeysOfChangeEvents(t *testing.T) {
	d := capturing(t, "FULL")
	for _, statement := range []string{
		`CREATE CONSTRAINT FOR (n:Person) REQUIRE (n.first, n.last) IS NODE KEY`,
		`CREATE CONSTRAINT FOR (n:Person) REQUIRE n.ssn IS UNIQUE`,
		`CREATE CONSTRAINT FOR (n:Person) REQUIRE n.ssn IS NOT NULL`,
		`CREATE CONSTRAINT FOR (n:Person) REQUIRE n.optional IS UNIQUE`,
		`CREATE CONSTRAINT FOR ()-[r:MARRIED]-() REQUIRE r.id IS UNIQUE`,
		`CREATE CONSTRAINT FOR ()-[r:MARRIED]-() REQUIRE r.id IS NOT NULL`,
	} {
		mustQuery(t, d, statement)
	}
	keys := map[string]any{"Person": []any{map[string]any{"first": "john", "last": "doe"}, map[string]any{"ssn": "X1"}}}
	const person = `CREATE (p:Person {first: 'john', last: 'doe', ssn: 'X1', optional: 1})-[:MARRIED {id: 7}]->()`
	events := changesOf(t, d, person)
	if got := events[0]["keys"]; !reflect.DeepEqual(got, keys) {
		t.Errorf("keys of a new node: %v, want %v", got, keys)
	}
	if got, want := events[1]["keys"], any(map[string]any{}); !reflect.DeepEqual(got, want) {
		t.Errorf("keys of a node without label: %v", got)
	}
	if got, want := events[2]["keys"], any([]any{map[string]any{"id": int64(7)}}); !reflect.DeepEqual(got, want) {
		t.Errorf("keys of a relationship: %v, want %v", got, want)
	}
	if got := events[2]["start"].(map[string]any)["keys"]; !reflect.DeepEqual(got, keys) {
		t.Errorf("keys of a start node: %v, want %v", got, keys)
	}
	events = changesOf(t, d, `MATCH (p:Person) SET p.ssn = 'X2'`)
	if got := events[0]["keys"]; !reflect.DeepEqual(got, keys) {
		t.Errorf("keys of a changed node: %v, want %v", got, keys)
	}
	events = changesOf(t, d, `CREATE ()-[:OTHER]->()`)
	if got, want := events[2]["keys"], any([]any{}); !reflect.DeepEqual(got, want) {
		t.Errorf("keys of a relationship without constraint: %#v", got)
	}
}

// A program that reads some events of a transaction goes on with the next one.
func TestChangesResumeAfterEachEvent(t *testing.T) {
	d := capturing(t, "FULL")
	from, err := d.CDCCurrentID()
	must(t, err)
	mustQuery(t, d, `UNWIND range(1, 3) AS i CREATE (:A {i: i})`)
	mustQuery(t, d, `CREATE (:A {i: 4})`)
	const next = `CALL db.cdc.query($from) YIELD id, txId, seq, event RETURN id, event.state.after.properties.i, seq LIMIT 1`
	var got []any
	ids := map[any]bool{}
	for range 4 {
		result, err := d.QueryParams(next, map[string]any{"from": from})
		must(t, err)
		if len(result.Rows) != 1 {
			t.Fatalf("no event after %v", got)
		}
		from = result.Rows[0][0].(string)
		ids[from] = true
		got = append(got, result.Rows[0][1])
	}
	if want := []any{int64(1), int64(2), int64(3), int64(4)}; !reflect.DeepEqual(got, want) || len(ids) != 4 {
		t.Errorf("events %v with %d identifiers, want %v", got, len(ids), want)
	}
	rows, err := d.CDCQuery(from, nil)
	must(t, err)
	if len(rows) != 0 {
		t.Errorf("events after the last one: %v", rows)
	}
	translated, err := d.CDCTranslateID(from)
	must(t, err)
	if translated != from {
		t.Errorf("translated %s, want %s", translated, from)
	}
}

func TestErrorsOfChangeDataCapture(t *testing.T) {
	d := capturing(t, "FULL")
	mustQuery(t, d, `CREATE (:A), (:A)`)
	other := capturing(t, "FULL")
	disabled, legacy := capturing(t, "OFF"), openTestDB(t)
	current, err := d.CDCCurrentID()
	must(t, err)
	foreign, err := other.CDCCurrentID()
	must(t, err)
	cursor, err := parseChangeCursor(current)
	must(t, err)
	future, sequence, outdated := cursor, cursor, cursor
	future.lsn++
	sequence.sequence = 2
	outdated.epoch = "earlier"
	const query = `CALL db.cdc.query($id)`
	const invalid = "Neo.ClientError.ChangeDataCapture.InvalidIdentifier"
	const off = "Neo.DatabaseError.ChangeDataCapture.Disabled"
	for _, test := range []struct {
		d                        *DB
		query, id, code, message string
		status                   string
	}{
		{disabled, `CALL db.cdc.current()`, "", off, "Change Data Capture is not currently enabled for this database.", "51N68"},
		{disabled, `CALL db.cdc.earliest()`, "", off, "Change Data Capture is not currently enabled for this database.", "51N68"},
		{disabled, query, "", off, "Change Data Capture is not currently enabled for this database.", "51N68"},
		{legacy, query, "", off, "Change Data Capture is not currently enabled for this database.", "51N68"},
		{d, query, "nonsense", invalid, "`nonsense` is not a valid change identifier.", "52N26"},
		{d, `CALL db.cdc.translateId($id)`, "nonsense", invalid, "`nonsense` is not a valid change identifier.", "52N26"},
		{d, query, foreign, invalid, "Change identifier `" + foreign + "` does not belong to this database.", "52N31"},
		{d, query, outdated.String(), invalid, "Given ChangeIdentifier describes a transaction that occurred before any enrichment records exist.", "52N29"},
		{d, query, sequence.String(), invalid, "Change identifier `" + sequence.String() + "` has an invalid sequence number `2`.", "52N32"},
		{d, query, future.String(), "Neo.TransientError.ChangeDataCapture.FutureIdentifier", "Given ChangeIdentifier describes a transaction that hasn't yet occurred.", "52N30"},
		{d, `CALL db.cdc.translateId($id)`, future.String(), "Neo.TransientError.ChangeDataCapture.FutureIdentifier", "Given ChangeIdentifier describes a transaction that hasn't yet occurred.", "52N30"},
	} {
		_, err := test.d.QueryParams(test.query, map[string]any{"id": test.id})
		var failure *CommandError
		if !errors.As(err, &failure) {
			t.Errorf("%s with %s: %v", test.query, test.id, err)
			continue
		}
		if failure.Code != test.code || failure.Message != test.message {
			t.Errorf("%s with %s: %s %s, want %s %s", test.query, test.id, failure.Code, failure.Message, test.code, test.message)
		}
		if status := gqlstatus.Of(err); status == nil || status.Code != test.status {
			t.Errorf("%s with %s: status %v, want %s", test.query, test.id, status, test.status)
		}
	}
}
