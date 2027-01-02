package bolt

import (
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func wireValue(t *testing.T, value any, major byte) any {
	t.Helper()
	packer := NewPacker()
	DialectFor(major, 0).Encode(packer, value)
	decoded, err := NewUnpacker(packer.Bytes()).ReadValue()
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

func requireStruct(t *testing.T, got any, tag byte, fields ...any) {
	t.Helper()
	s, ok := got.(*PackStruct)
	if !ok || s.Tag != tag || !reflect.DeepEqual(s.Fields, fields) {
		t.Fatalf("got %#v, want %c %v", got, tag, fields)
	}
}

func romeZone(t *testing.T) *time.Location {
	t.Helper()
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	return rome
}

func TestDateTimeWireFormat(t *testing.T) {
	plusTwo := time.FixedZone("", 7200)
	rome := romeZone(t)
	tests := []struct {
		name   string
		value  time.Time
		major  byte
		tag    byte
		fields []any
	}{
		{"UTC seconds from Bolt 5", time.Date(1970, 1, 1, 10, 0, 1, 0, plusTwo), 5, tagUTCDateTime, []any{int64(28801), int64(0), int64(7200)}},
		{"UTC seconds and zone from Bolt 5", time.Date(1970, 1, 1, 10, 0, 1, 0, rome), 5, tagUTCDateTimeZone, []any{int64(32401), int64(0), "Europe/Rome"}},
		{"a name for UTC", time.Date(1970, 1, 1, 10, 0, 1, 0, time.FixedZone("UTC", 0)), 5, tagUTCDateTimeZone, []any{int64(36001), int64(0), "UTC"}},
		{"another name for UTC", time.Date(1970, 1, 1, 10, 0, 1, 0, time.FixedZone("Etc/UTC", 0)), 5, tagUTCDateTimeZone, []any{int64(36001), int64(0), "Etc/UTC"}},
		{"local seconds before Bolt 5", time.Date(1970, 1, 1, 10, 0, 1, 0, plusTwo), 4, tagZonedDateTime, []any{int64(36001), int64(0), int64(7200)}},
		{"local seconds and zone before Bolt 5", time.Date(1970, 1, 1, 10, 0, 1, 0, rome), 4, tagZonedDateTimeZone, []any{int64(36001), int64(0), "Europe/Rome"}},
		{"year 9999", time.Date(9999, 12, 31, 10, 0, 0, 0, time.UTC), 5, tagUTCDateTime, []any{int64(253402250400), int64(0), int64(0)}},
		{"year 1", time.Date(1, 1, 1, 10, 0, 0, 0, time.UTC), 5, tagUTCDateTime, []any{int64(-62135560800), int64(0), int64(0)}},
		{"fraction before 1970", time.Date(1969, 12, 31, 23, 59, 58, 500_000_000, time.UTC), 5, tagUTCDateTime, []any{int64(-2), int64(500_000_000), int64(0)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := cypher.NewDateTimeValue(test.value)
			requireStruct(t, wireValue(t, value, test.major), test.tag, test.fields...)

			decoded, err := DialectFor(test.major, 0).Decode(&PackStruct{Tag: test.tag, Fields: test.fields})
			back, ok := decoded.(cypher.DateTimeValue)
			if err != nil || !ok || back.TemporalString() != value.TemporalString() {
				t.Fatalf("decoded %v, want %v", back.TemporalString(), value.TemporalString())
			}
		})
	}
}

// Drivers reject the pre-5 layout in a Bolt 5 connection, so a DATETIME stored
// on an entity needs the same layout as one returned directly.
func TestDateTimePropertiesUseTheNegotiatedLayout(t *testing.T) {
	when := cypher.NewDateTimeValue(time.Date(1970, 1, 1, 10, 0, 1, 0, time.FixedZone("", 7200)))
	props := graph.Properties{"d": when}
	node := &graph.Node{ID: 1, Props: props}
	other := &graph.Node{ID: 2, Props: graph.Properties{}}
	relationship := &graph.Relationship{ID: 1, Type: "R", Start: 1, End: 2, Props: props}

	nodeProps := func(value any) any { return value.(*PackStruct).Fields[2].(map[string]any)["d"] }
	relationshipProps := func(value any) any { return value.(*PackStruct).Fields[4].(map[string]any)["d"] }
	tests := []struct {
		name  string
		value any
		read  func(any) any
	}{
		{"node", node, nodeProps},
		{"relationship", relationship, relationshipProps},
		{"node in a list", []any{node}, func(v any) any { return nodeProps(v.([]any)[0]) }},
		{"list in a map", map[string]any{"a": []any{when}}, func(v any) any { return v.(map[string]any)["a"].([]any)[0] }},
		{"node in a path", cypher.PathValue{node, relationship, other}, func(v any) any {
			return nodeProps(v.(*PackStruct).Fields[0].([]any)[0])
		}},
		{"relationship in a path", cypher.PathValue{node, relationship, other}, func(v any) any {
			return nodeProps(v.(*PackStruct).Fields[1].([]any)[0])
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			requireStruct(t, test.read(wireValue(t, test.value, 5)), tagUTCDateTime, int64(28801), int64(0), int64(7200))
			requireStruct(t, test.read(wireValue(t, test.value, 4)), tagZonedDateTime, int64(36001), int64(0), int64(7200))
		})
	}
}

func TestTimeParameterKeepsItsClock(t *testing.T) {
	for _, offset := range []int64{0, 7200, -18000} {
		in := &PackStruct{Tag: tagTime, Fields: []any{int64(10 * time.Hour), offset}}
		decoded, err := DialectFor(5, 0).Decode(in)
		got, ok := decoded.(cypher.TimeValue)
		if err != nil || !ok || got.Time().Format("15:04:05") != "10:00:00" {
			t.Fatalf("offset %d: got %v, want 10:00:00", offset, got.TemporalString())
		}
		requireStruct(t, wireValue(t, got, 5), tagTime, in.Fields...)
	}
}
