package bolt

import (
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestNormalizeTemporalAndSpatialParameters(t *testing.T) {
	values := []struct {
		name string
		in   *PackStruct
		want any
	}{
		{"date", &PackStruct{Tag: tagDate, Fields: []any{int64(1)}}, cypher.NewDateValue(time.Unix(86400, 0).UTC())},
		{"time", &PackStruct{Tag: tagTime, Fields: []any{int64(3723000000000), int64(3600)}}, cypher.NewTimeValue(time.Unix(0, 3723000000000).UTC().In(time.FixedZone("", 3600)))},
		{"local time", &PackStruct{Tag: tagLocalTime, Fields: []any{int64(3723000000000)}}, cypher.NewLocalTimeValue(time.Unix(0, 3723000000000).UTC())},
		{"local datetime", &PackStruct{Tag: tagLocalDateTime, Fields: []any{int64(86400), int64(123)}}, cypher.NewLocalDateTimeValue(time.Unix(86400, 123).UTC())},
		{"datetime", &PackStruct{Tag: tagZonedDateTime, Fields: []any{int64(86400), int64(123)}}, cypher.NewDateTimeValue(time.Unix(86400, 123).UTC())},
		{"datetime zone", &PackStruct{Tag: tagZonedDateTimeZone, Fields: []any{int64(86400), int64(123), "UTC"}}, cypher.NewDateTimeValue(time.Unix(86400, 123).UTC())},
		{"UTC datetime", &PackStruct{Tag: tagUTCDateTime, Fields: []any{int64(86400), int64(123), int64(0)}}, cypher.NewDateTimeValue(time.Unix(86400, 123).UTC())},
		{"UTC datetime zone", &PackStruct{Tag: tagUTCDateTimeZone, Fields: []any{int64(86400), int64(123), "UTC"}}, cypher.NewDateTimeValue(time.Unix(86400, 123).UTC())},
		{"duration", &PackStruct{Tag: tagDuration, Fields: []any{int64(2), int64(3), int64(4), int64(5)}}, cypher.NewDurationValue(2, 3, 4, 5)},
		{"point", &PackStruct{Tag: tagPoint2D, Fields: []any{int64(1), []any{float64(1.5), float64(2.5)}, int64(4326)}}, cypher.NewPointValueWithSRID(1.5, 2.5, 4326)},
		{"neo4j point", &PackStruct{Tag: tagPoint2D, Fields: []any{int64(4326), float64(1.5), float64(2.5)}}, cypher.NewPointValueWithSRID(1.5, 2.5, 4326)},
		{"neo4j 3d point", &PackStruct{Tag: tagPoint3D, Fields: []any{int64(9157), float64(1.5), float64(2.5), float64(3.5)}}, cypher.NewPoint3DValue(1.5, 2.5, 3.5, 9157)},
	}
	for _, test := range values {
		t.Run(test.name, func(t *testing.T) {
			got := NormalizeValue(test.in)
			if got != test.want {
				t.Fatalf("got %#v (%T), want %#v (%T)", got, got, test.want, test.want)
			}
		})
	}
}

func TestNormalizeNestedValues(t *testing.T) {
	got := NormalizeValue(map[string]any{
		"when":  &PackStruct{Tag: tagDate, Fields: []any{int64(0)}},
		"items": []any{&PackStruct{Tag: tagDuration, Fields: []any{int64(0), int64(1), int64(0), int64(0)}}},
	})
	m := got.(map[string]any)
	if _, ok := m["when"].(cypher.DateValue); !ok {
		t.Fatalf("date was not normalized: %#v", m["when"])
	}
	if _, ok := m["items"].([]any)[0].(cypher.DurationValue); !ok {
		t.Fatalf("nested duration was not normalized: %#v", m["items"])
	}
}

func TestNormalizeMalformedPointDoesNotPanic(t *testing.T) {
	for _, point := range []*PackStruct{
		{Tag: tagPoint2D, Fields: []any{"not-an-srid", float64(1), float64(2)}},
		{Tag: tagPoint2D, Fields: []any{int64(4326), "not-a-number", float64(2)}},
	} {
		if got := NormalizeValue(point); got != point {
			t.Fatalf("malformed point was unexpectedly normalized: %#v", got)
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
		EncodeValueForVersion(p, value, 5)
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
		EncodeValueForVersion(p, value, 5)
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
			EncodeValueForVersion(packer, test.item, 5)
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
	EncodeValueForVersion(packer, value, 5)
	decoded, err := NewUnpacker(packer.Bytes()).ReadValue()
	if err != nil {
		t.Fatal(err)
	}
	if decoded != value.String() {
		t.Fatalf("Bolt UUID value = %#v, want canonical string %q", decoded, value.String())
	}
}
