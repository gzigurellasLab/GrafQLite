package bolt

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDecodeTemporalAndSpatialParameters(t *testing.T) {
	values := []struct {
		name string
		in   *PackStruct
		want any
	}{
		{"date", &PackStruct{Tag: tagDate, Fields: []any{int64(1)}}, cypher.NewDateValue(time.Unix(86400, 0).UTC())},
		{"time", &PackStruct{Tag: tagTime, Fields: []any{int64(3723000000000), int64(3600)}}, cypher.NewTimeValue(time.Date(1970, 1, 1, 1, 2, 3, 0, time.FixedZone("", 3600)))},
		{"local time", &PackStruct{Tag: tagLocalTime, Fields: []any{int64(3723000000000)}}, cypher.NewLocalTimeValue(time.Unix(0, 3723000000000).UTC())},
		{"local datetime", &PackStruct{Tag: tagLocalDateTime, Fields: []any{int64(86400), int64(123)}}, cypher.NewLocalDateTimeValue(time.Unix(86400, 123).UTC())},
		{"datetime", &PackStruct{Tag: tagZonedDateTime, Fields: []any{int64(86400), int64(123), int64(0)}}, cypher.NewDateTimeValue(time.Unix(86400, 123).UTC())},
		{"datetime zone", &PackStruct{Tag: tagZonedDateTimeZone, Fields: []any{int64(86400), int64(123), "UTC"}}, cypher.NewDateTimeValue(time.Unix(86400, 123).In(time.FixedZone("UTC", 0)))},
		{"UTC datetime", &PackStruct{Tag: tagUTCDateTime, Fields: []any{int64(86400), int64(123), int64(0)}}, cypher.NewDateTimeValue(time.Unix(86400, 123).UTC())},
		{"UTC datetime zone", &PackStruct{Tag: tagUTCDateTimeZone, Fields: []any{int64(86400), int64(123), "UTC"}}, cypher.NewDateTimeValue(time.Unix(86400, 123).In(time.FixedZone("UTC", 0)))},
		{"duration", &PackStruct{Tag: tagDuration, Fields: []any{int64(2), int64(3), int64(4), int64(5)}}, cypher.NewDurationValue(2, 3, 4, 5)},
		{"point", &PackStruct{Tag: tagPoint2D, Fields: []any{int64(4326), float64(1.5), float64(2.5)}}, cypher.NewPointValueWithSRID(1.5, 2.5, 4326)},
		{"3d point", &PackStruct{Tag: tagPoint3D, Fields: []any{int64(9157), float64(1.5), float64(2.5), float64(3.5)}}, cypher.NewPoint3DValue(1.5, 2.5, 3.5, 9157)},
	}
	for _, test := range values {
		t.Run(test.name, func(t *testing.T) {
			major := byte(5)
			if test.in.Tag == tagZonedDateTime || test.in.Tag == tagZonedDateTimeZone {
				major = 4
			}
			got, err := DialectFor(major, 0).Decode(test.in)
			if err != nil || fmt.Sprintf("%T %v", got, got) != fmt.Sprintf("%T %v", test.want, test.want) {
				t.Fatalf("got %#v (%T), want %#v (%T)", got, got, test.want, test.want)
			}
		})
	}
}

func TestDecodeNestedValues(t *testing.T) {
	got, err := DialectFor(5, 0).Decode(map[string]any{
		"when":  &PackStruct{Tag: tagDate, Fields: []any{int64(0)}},
		"items": []any{&PackStruct{Tag: tagDuration, Fields: []any{int64(0), int64(1), int64(0), int64(0)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if _, ok := m["when"].(cypher.DateValue); !ok {
		t.Fatalf("date was not normalized: %#v", m["when"])
	}
	if _, ok := m["items"].([]any)[0].(cypher.DurationValue); !ok {
		t.Fatalf("nested duration was not normalized: %#v", m["items"])
	}
}

// The texts are those of Neo4j 5.26.31.
func TestDecodeRejectsInvalidStructures(t *testing.T) {
	for _, test := range []struct {
		value PackStruct
		want  string
	}{
		{PackStruct{Tag: tagNode, Fields: []any{int64(1), []any{"A"}, map[string]any{}}}, `Unexpected struct tag: 0x4E`},
		{PackStruct{Tag: tagZonedDateTime, Fields: []any{int64(0), int64(0), int64(0)}}, `Unexpected struct tag: 0x46`},
		{PackStruct{Tag: tagDate, Fields: []any{"a"}}, `Unexpected type: Expected INT but got STRING`},
		{PackStruct{Tag: tagDate, Fields: []any{int64(1), int64(2)}}, `Illegal struct size: Expected struct to be 1 fields but got 2`},
		{PackStruct{Tag: tagDate, Fields: []any{int64(99999999999999)}}, `Invalid value for EpochDay (valid values -365243219162 - 365241780471): 99999999999999`},
		{PackStruct{Tag: tagLocalTime, Fields: []any{int64(86400000000000)}}, `Invalid value for NanoOfDay (valid values 0 - 86399999999999): 86400000000000`},
		{PackStruct{Tag: tagTime, Fields: []any{int64(1), int64(99999999)}}, `Invalid value for ZoneOffset (valid values -64800 - 64800): 99999999`},
		{PackStruct{Tag: tagUTCDateTimeZone, Fields: []any{int64(0), int64(0), "Nope/Zone"}}, `Illegal value for field "tz_id": Illegal zone identifier: "Nope/Zone"`},
		{PackStruct{Tag: tagUTCDateTimeZone, Fields: []any{int64(0), int64(0), "europe/rome"}}, `Illegal value for field "tz_id": Illegal zone identifier: "europe/rome"`},
		{PackStruct{Tag: tagPoint2D, Fields: []any{int64(7203), int64(1), int64(2)}}, `Unexpected type: Expected FLOAT but got INT`},
	} {
		value, err := DialectFor(5, 0).Decode([]any{map[string]any{"a": &test.value}})
		if err == nil || err.Error() != test.want {
			t.Errorf("%c %v: %v, %v; want %s", test.value.Tag, test.value.Fields, value, err, test.want)
		}
	}
	for _, point := range []*PackStruct{
		{Tag: tagPoint2D, Fields: []any{int64(99), 1.0, 2.0}},
		{Tag: tagPoint2D, Fields: []any{int64(0), 1.0, 2.0}},
		{Tag: tagPoint2D, Fields: []any{int64(4326), 1.0, 200.0}},
		{Tag: tagPoint3D, Fields: []any{int64(7203), 1.0, 2.0, 3.0}},
	} {
		if value, err := DialectFor(5, 0).Decode(point); err == nil {
			t.Errorf("%v: got %v, want an error", point.Fields, value)
		}
	}
}

// The layouts are those of Neo4j 5.26.31.
func TestEntityLayouts(t *testing.T) {
	a := &graph.Node{ID: 1, Labels: []string{"A"}, Props: graph.Properties{}}
	b := &graph.Node{ID: 2, Props: graph.Properties{}}
	r := &graph.Relationship{ID: 7, Type: "R", Start: 1, End: 2, Props: graph.Properties{}}
	s := &graph.Relationship{ID: 8, Type: "S", Start: 2, End: 1, Props: graph.Properties{}}
	none := map[string]any{}
	node := func(id int64, labels []any, extra ...any) *PackStruct {
		return &PackStruct{Tag: tagNode, Fields: append([]any{id, labels, none}, extra...)}
	}
	step := func(id int64, name string, extra ...any) *PackStruct {
		return &PackStruct{Tag: tagUnboundRelationship, Fields: append([]any{id, name, none}, extra...)}
	}
	for _, test := range []struct {
		value any
		major byte
		want  *PackStruct
	}{
		{a, 4, node(1, []any{"A"})},
		{a, 5, node(1, []any{"A"}, "1")},
		{r, 4, &PackStruct{Tag: tagRelationship, Fields: []any{int64(7), int64(1), int64(2), "R", none}}},
		{r, 5, &PackStruct{Tag: tagRelationship, Fields: []any{int64(7), int64(1), int64(2), "R", none, "7", "1", "2"}}},
		{cypher.PathValue{a}, 4, &PackStruct{Tag: tagPath, Fields: []any{[]any{node(1, []any{"A"})}, []any{}, []any{}}}},
		{cypher.PathValue{a, r, b, s, a}, 4, &PackStruct{Tag: tagPath, Fields: []any{
			[]any{node(1, []any{"A"}), node(2, []any{})}, []any{step(7, "R"), step(8, "S")}, []any{int64(1), int64(1), int64(2), int64(0)}}}},
		{cypher.PathValue{a, s, b}, 5, &PackStruct{Tag: tagPath, Fields: []any{
			[]any{node(1, []any{"A"}, "1"), node(2, []any{}, "2")}, []any{step(8, "S", "8")}, []any{int64(-1), int64(1)}}}},
	} {
		if got := wireValue(t, test.value, test.major); !reflect.DeepEqual(got, any(test.want)) {
			t.Errorf("Bolt %d, %T:\n got %#v\nwant %#v", test.major, test.value, got, test.want)
		}
	}
}

func TestEncodeTemporalValuesForBolt5(t *testing.T) {
	values := []any{
		cypher.NewTimeValue(time.Date(0, 1, 1, 21, 40, 32, 142000000, time.UTC)),
		cypher.NewDateTimeValue(time.Date(2015, 7, 21, 21, 40, 32, 142000000, time.FixedZone("", 31500))),
	}
	for _, value := range values {
		p := NewPacker()
		EncodeValue(p, value)
		got, err := NewUnpacker(p.Bytes()).ReadValue()
		if err != nil {
			t.Fatal(err)
		}
		ps, ok := got.(*PackStruct)
		if !ok {
			t.Fatalf("encoded %T as %#v", value, got)
		}
		if tv, ok := value.(cypher.TimeValue); ok {
			if ps.Tag != tagTime || ps.Fields[0] != int64((21*3600+40*60+32))*int64(time.Second)+142000000 {
				t.Fatalf("time encoded incorrectly: tag=%q fields=%#v", ps.Tag, ps.Fields)
			}
			_ = tv
		}
	}
}

func TestEncodePrimitiveSlices(t *testing.T) {
	values := []any{[]string{"NODE", "RELATIONSHIP"}, []int64{1, 2}, []float64{1.5, 2.5}}
	for _, value := range values {
		p := NewPacker()
		EncodeValue(p, value)
		got, err := NewUnpacker(p.Bytes()).ReadValue()
		if err != nil {
			t.Fatal(err)
		}
		items, ok := got.([]any)
		if !ok || len(items) != 2 {
			t.Fatalf("encoded %T as %#v, want two-item list", value, got)
		}
	}
}

func TestBolt5VirtualEntityIDsRemainNegative(t *testing.T) {
	node := &graph.Node{ID: ^uint64(1), Labels: []string{"NodeElementType"}, Props: graph.Properties{"label": "Person"}}
	rel := &graph.Relationship{ID: ^uint64(2), Start: ^uint64(1), End: ^uint64(3), Type: "IMPLIES"}
	for _, test := range []struct {
		name string
		item any
		id   int64
		elem string
	}{
		{name: "node", item: node, id: -2, elem: "-2"},
		{name: "relationship", item: rel, id: -3, elem: "-3"},
	} {
		t.Run(test.name, func(t *testing.T) {
			packer := NewPacker()
			EncodeValue(packer, test.item)
			value, err := NewUnpacker(packer.Bytes()).ReadValue()
			if err != nil {
				t.Fatal(err)
			}
			encoded, ok := value.(*PackStruct)
			if !ok || encoded.Fields[0] != test.id {
				t.Fatalf("encoded virtual entity = %#v", value)
			}
			elementIndex := 3
			if test.name == "relationship" {
				elementIndex = 5
			}
			if encoded.Fields[elementIndex] != test.elem {
				t.Fatalf("virtual entity element ID = %#v, want %q", encoded.Fields[elementIndex], test.elem)
			}
			if test.name == "relationship" && (encoded.Fields[1] != int64(-2) || encoded.Fields[2] != int64(-4) || encoded.Fields[6] != "-2" || encoded.Fields[7] != "-4") {
				t.Fatalf("virtual relationship endpoint IDs = %#v", encoded.Fields)
			}
		})
	}
}

func TestUUIDBoltEncodingUsesCanonicalString(t *testing.T) {
	value := cypher.UUIDValue{0x55, 0x0e, 0x84, 0x00, 0xe2, 0x9b, 0x41, 0xd4, 0xa7, 0x16, 0x44, 0x66, 0x55, 0x44, 0x00, 0x00}
	packer := NewPacker()
	EncodeValue(packer, value)
	decoded, err := NewUnpacker(packer.Bytes()).ReadValue()
	if err != nil {
		t.Fatal(err)
	}
	if decoded != value.String() {
		t.Fatalf("Bolt UUID value = %#v, want canonical string %q", decoded, value.String())
	}
}
