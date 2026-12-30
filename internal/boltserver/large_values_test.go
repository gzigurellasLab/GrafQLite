package boltserver

import (
	"reflect"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestLargeValuesOverWire(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{})
	defer session.Close()

	const size = 200_000
	text := strings.Repeat("ab", size/2)
	list := make([]any, size)
	for i := range list {
		list[i] = int64(i)
	}
	for name, test := range map[string]struct {
		query string
		value any
		want  []any
	}{
		"query":  {"RETURN size('" + text + "')", nil, []any{int64(size)}},
		"string": {"RETURN size($value), $value", text, []any{int64(size), text}},
		"list":   {"RETURN size($value), $value", list, []any{int64(size), list}},
	} {
		result, err := session.Run(test.query, map[string]any{"value": test.value})
		if err != nil {
			t.Errorf("%s: %.200v", name, err)
			continue
		}
		record, err := result.Single()
		if err != nil {
			t.Errorf("%s: %.200v", name, err)
		} else if !reflect.DeepEqual(record.Values, test.want) {
			t.Errorf("%s changed on the wire", name)
		}
	}
}
