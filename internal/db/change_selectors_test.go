package db

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// selected runs a selector of Cypher text and lists the elements that it
// finds: their operation with the property i, or the type of a relationship.
func selected(t *testing.T, d *DB, from, selectors string) []any {
	t.Helper()
	result, err := d.QueryParams(`CALL db.cdc.query($from, `+selectors+`) YIELD event AS e
		RETURN e.operation + coalesce(e.type, e.labels[0], '')`, map[string]any{"from": from})
	if err != nil {
		t.Errorf("%s: %v", selectors, err)
		return nil
	}
	names := []any{}
	for _, row := range result.Rows {
		names = append(names, row[0])
	}
	return names
}

func TestSelectorsOfChanges(t *testing.T) {
	for _, mode := range []string{"FULL", "DIFF"} {
		d := capturing(t, mode)
		mustQuery(t, d, `CREATE CONSTRAINT FOR (n:P) REQUIRE (n.first, n.last) IS NODE KEY`)
		mustQuery(t, d, `CREATE CONSTRAINT FOR ()-[r:R]-() REQUIRE r.id IS RELATIONSHIP KEY`)
		mustQuery(t, d, `CREATE (:P {first: 'a', last: 'b', x: 1, y: 1})-[:R {id: 7}]->(:Q:Old {x: 1})-[:S]->(:T)`)
		from, err := d.CDCCurrentID()
		must(t, err)
		mustQuery(t, d, `MATCH (p:P)-[r]->(q:Q)-[s]->(t) SET p.x = 2, p.z = 1, r.w = 1, q.x = 2 REMOVE q:Old SET q:New DELETE s, t`)
		mustQuery(t, d, `CREATE (:P {first: 'c', last: 'd', x: 1})`)
		all := []any{"uP", "uQ", "uR", "dT", "dS", "cP"}
		id := rowsOf(t, d, `MATCH (p:P {first: 'a'}) RETURN elementId(p)`)[0][0].(string)
		for _, test := range []struct {
			selectors string
			want      []any
		}{
			{`[]`, all},
			{`[{select: 'e'}]`, all},
			{`[{select: 'n'}]`, []any{"uP", "uQ", "dT", "cP"}},
			{`[{select: 'r'}]`, []any{"uR", "dS"}},
			{`[{select: 'e', operation: 'd'}]`, []any{"dT", "dS"}},
			{`[{select: 'n', operation: 'c'}, {select: 'r', operation: 'd'}]`, []any{"dS", "cP"}},
			// Only properties that really changed count, in every mode.
			{`[{select: 'e', changesTo: ['y']}]`, []any{}},
			{`[{select: 'e', changesTo: ['x']}]`, []any{"uP", "uQ", "cP"}},
			{`[{select: 'e', changesTo: ['x', 'z']}]`, []any{"uP"}},
			{`[{select: 'r', changesTo: ['w']}]`, []any{"uR"}},
			{`[{select: 'n', elementId: '` + id + `'}]`, []any{"uP"}},
			{`[{select: 'n', elementId: 'x'}]`, []any{}},
			// All labels must be there before the change, or all after it.
			{`[{select: 'n', labels: ['Q', 'Old']}]`, []any{"uQ"}},
			{`[{select: 'n', labels: ['New', 'Q']}]`, []any{"uQ"}},
			{`[{select: 'n', labels: ['New', 'Old']}]`, []any{}},
			{`[{select: 'n', labels: []}]`, []any{"uP", "uQ", "dT", "cP"}},
			{`[{select: 'r', type: 'S'}]`, []any{"dS"}},
			// A key must be complete.
			{`[{select: 'n', key: {first: 'a', last: 'b'}}]`, []any{"uP"}},
			{`[{select: 'n', key: {first: 'a'}}]`, []any{}},
			{`[{select: 'n', key: {first: 'a', last: 'b', x: 1}}]`, []any{}},
			{`[{select: 'n', key: {x: 2}}]`, []any{}},
			{`[{select: 'r', key: {id: 7}}]`, []any{"uR"}},
			{`[{select: 'r', key: {id: 8}}]`, []any{}},
			{`[{select: 'r', start: {labels: ['P']}}]`, []any{"uR"}},
			{`[{select: 'r', start: {select: 'n', key: {first: 'a', last: 'b'}}, end: {labels: ['New']}}]`, []any{"uR"}},
			{`[{select: 'r', start: {key: {first: 'a'}}}]`, []any{}},
			{`[{select: 'r', start: {elementId: '` + id + `'}}]`, []any{"uR"}},
			{`[{select: 'r', end: {labels: ['Old']}}]`, []any{"uR"}},
			{`[{select: 'r', end: {labels: ['T']}}]`, []any{"dS"}},
			{`[{operation: 'u', labels: ['P']}]`, []any{"uP"}}, // ours: without select
		} {
			if got := selected(t, d, from, test.selectors); !reflect.DeepEqual(got, test.want) {
				t.Errorf("%s %s: %v, want %v", mode, test.selectors, got, test.want)
			}
		}
	}
}

func TestWrongSelectorsOfChanges(t *testing.T) {
	d := capturing(t, "FULL")
	for _, test := range []struct{ selector, problem string }{
		{`{select: 'x'}`, "select"},
		{`{select: 1}`, "select"},
		{`{select: 'n', operation: 'merge'}`, "operation"},
		{`{select: 'n', database: 'x'}`, "database"},
		{`{select: 'n', changesTo: 'x'}`, "changesTo"},
		{`{select: 'n', changesTo: [1]}`, "changesTo"},
		{`{select: 'n', labels: 'A'}`, "labels"},
		{`{select: 'n', elementId: 1}`, "elementId"},
		{`{select: 'n', key: [1]}`, "key"},
		{`{select: 'r', type: ['R']}`, "type"},
		{`{select: 'r', start: 'A'}`, "start"},
		{`{select: 'r', start: {operation: 'c'}}`, "start.operation"},
		{`{select: 'r', end: {changesTo: ['x']}}`, "end.changesTo"},
		{`{select: 'r', end: {labels: [1]}}`, "end.labels"},
		{`{select: 'r', end: {select: 'r'}}`, "Unexpected CDC selector `r` at `end`, expected selector to be a `n` selector."},
	} {
		_, err := d.Query(`CALL db.cdc.query('', [` + test.selector + `])`)
		if err == nil || !strings.Contains(err.Error(), test.problem) {
			t.Errorf("%s: %v, want %s", test.selector, err, test.problem)
			continue
		}
		var failure *CommandError
		if !errors.As(err, &failure) || failure.Code != "Neo.ClientError.Procedure.ProcedureCallFailed" {
			t.Errorf("%s: code of %v", test.selector, err)
		}
		if status := gqlstatus.Of(err); strings.HasPrefix(test.problem, "Unexpected") && (status == nil || status.Code != "51N67") {
			t.Errorf("%s: status %v", test.selector, status)
		}
	}
}
