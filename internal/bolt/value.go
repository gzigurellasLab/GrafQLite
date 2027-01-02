package bolt

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Dialect is the layout of values that a connection negotiated.
type Dialect struct {
	// ElementIDs adds the element ids to nodes and relationships, from Bolt 5.
	ElementIDs bool
	// UTCDateTimes counts the seconds of a DATETIME in UTC, from Bolt 5 and in
	// Bolt 4 with the patch "utc". Otherwise they are those of the local clock.
	UTCDateTimes bool
	// Vectors writes a VECTOR as a structure, from Bolt 6, and not as a list.
	Vectors bool
	// UUIDs writes a UUID as a type of its own, from Bolt 6.1, and not as a text.
	UUIDs bool
	// Deletions writes an element without its properties if it is deleted.
	// Drivers cannot read that.
	Deletions bool
	// Database is where the elements are. It is part of their element ids.
	Database string
	Foreign  *cypher.ForeignElements // from other databases
}

// DialectFor returns the layout of a version of Bolt without patches.
func DialectFor(major, minor byte) Dialect {
	return Dialect{ElementIDs: major >= 5, UTCDateTimes: major >= 5, Vectors: major >= 6, UUIDs: major > 6 || major == 6 && minor >= 1}
}

// EncodeValue writes a value whose layout is the same in every version.
func EncodeValue(p *Packer, v any) { DialectFor(5, 0).Encode(p, v) }

// Encode writes a Cypher value as the PackStream value that drivers read back
// as the matching type.
func (d Dialect) Encode(p *Packer, v any) {
	switch x := v.(type) {
	case nil:
		p.PackNull()
	case bool:
		p.PackBool(x)
	case int64:
		p.PackInt(x)
	case int:
		p.PackInt(int64(x))
	case int32:
		p.PackInt(int64(x))
	case int16:
		p.PackInt(int64(x))
	case int8:
		p.PackInt(int64(x))
	case float64:
		p.PackFloat(x)
	case float32:
		p.PackFloat(float64(x))
	case string:
		p.PackString(x)
	case cypher.UUIDValue:
		if d.UUIDs {
			p.PackUUID(x)
		} else {
			p.PackString(x.String())
		}
	case []byte:
		p.PackBytes(x)
	case []any:
		encodeList(d, p, x)
	case []string:
		encodeList(d, p, x)
	case []int64:
		encodeList(d, p, x)
	case []float64:
		encodeList(d, p, x)
	case graph.Float32List:
		encodeList(d, p, x)
	case graph.ByteArray:
		p.PackBytes(x)
	case graph.Vector:
		if d.Vectors {
			encodeVector(p, x)
		} else {
			encodeList(d, p, x.Coordinates())
		}
	case map[string]any:
		d.encodeMap(p, x)
	case *graph.Node:
		d.encodeNode(p, x)
	case *graph.Relationship:
		d.encodeRelationship(p, x)
	case cypher.PathValue:
		d.encodePath(p, x)
	case cypher.DateValue:
		p.PackStructStart(tagDate, 1)
		p.PackInt(floorDiv(x.Time().UTC().Unix(), secondsPerDay))
	case cypher.TimeValue:
		_, offset := x.Time().Zone()
		p.PackStructStart(tagTime, 2)
		p.PackInt(nanoOfDay(x.Time()))
		p.PackInt(int64(offset))
	case cypher.LocalTimeValue:
		p.PackStructStart(tagLocalTime, 1)
		p.PackInt(nanoOfDay(x.Time()))
	case cypher.LocalDateTimeValue:
		p.PackStructStart(tagLocalDateTime, 2) // the clock is stored as UTC
		p.PackInt(x.Time().Unix())
		p.PackInt(int64(x.Time().Nanosecond()))
	case cypher.DateTimeValue:
		d.encodeDateTime(p, x.Time())
	case cypher.DurationValue:
		p.PackStructStart(tagDuration, 4)
		p.PackInt(x.Months)
		p.PackInt(x.Days)
		p.PackInt(x.Seconds)
		p.PackInt(x.Nanos)
	case cypher.PointValue:
		encodePoint(p, x)
	default:
		p.PackString(fmt.Sprint(v))
	}
}

func encodeList[T any](d Dialect, p *Packer, items []T) {
	p.PackListStart(len(items))
	for _, item := range items {
		d.Encode(p, item)
	}
}

// encodeMap writes the entries in the order of their keys, so that a result is
// the same each time.
func (d Dialect) encodeMap(p *Packer, m map[string]any) {
	p.PackMapStart(len(m))
	var few [16]string
	keys := few[:0]
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		p.PackString(key)
		d.Encode(p, m[key])
	}
}

func (d Dialect) encodeProperties(p *Packer, properties map[string]any, deleted bool) {
	if deleted && d.Deletions {
		p.PackNull()
	} else {
		d.encodeMap(p, properties)
	}
}

func (d Dialect) encodeNode(p *Packer, n *graph.Node) {
	fields := 3
	if d.ElementIDs {
		fields = 4
	}
	p.PackStructStart(tagNode, fields)
	p.PackInt(int64(n.ID))
	encodeList(d, p, n.Labels)
	d.encodeProperties(p, n.Props, n.Deleted)
	if d.ElementIDs {
		p.PackString(d.Foreign.IDsIn(d.Database, n).Element)
	}
}

func (d Dialect) encodeRelationship(p *Packer, r *graph.Relationship) {
	fields := 5
	if d.ElementIDs {
		fields = 8
	}
	p.PackStructStart(tagRelationship, fields)
	p.PackInt(int64(r.ID))
	p.PackInt(int64(r.Start))
	p.PackInt(int64(r.End))
	p.PackString(r.Type)
	d.encodeProperties(p, r.Props, r.Deleted)
	if d.ElementIDs {
		ids := d.Foreign.IDsIn(d.Database, r)
		p.PackString(ids.Element)
		p.PackString(ids.Start)
		p.PackString(ids.End)
	}
}

// encodePath writes the nodes and the relationships of a path once each, and
// its steps. A step is the number of a relationship, which counts from 1 and
// is negative against its direction, and the index of the node it leads to.
func (d Dialect) encodePath(p *Packer, path cypher.PathValue) {
	var nodes []*graph.Node
	var relationships []*graph.Relationship
	nodeIndex, relationshipIndex := map[uint64]int{}, map[uint64]int{}
	steps := []int64{}
	current := uint64(0)
	for _, element := range path {
		switch element := element.(type) {
		case *graph.Node:
			if _, seen := nodeIndex[element.ID]; !seen {
				nodeIndex[element.ID] = len(nodes)
				nodes = append(nodes, element)
			}
			if len(steps) != 0 {
				steps = append(steps, int64(nodeIndex[element.ID]))
			}
			current = element.ID
		case *graph.Relationship:
			if _, seen := relationshipIndex[element.ID]; !seen {
				relationshipIndex[element.ID] = len(relationships)
				relationships = append(relationships, element)
			}
			step := int64(relationshipIndex[element.ID]) + 1
			if element.Start != current {
				step = -step
			}
			steps = append(steps, step)
		}
	}
	p.PackStructStart(tagPath, 3)
	encodeList(d, p, nodes)
	p.PackListStart(len(relationships))
	for _, r := range relationships {
		fields := 3
		if d.ElementIDs {
			fields = 4
		}
		p.PackStructStart(tagUnboundRelationship, fields)
		p.PackInt(int64(r.ID))
		p.PackString(r.Type)
		d.encodeProperties(p, r.Props, r.Deleted)
		if d.ElementIDs {
			p.PackString(d.Foreign.IDsIn(d.Database, r).Element)
		}
	}
	encodeList(d, p, steps)
}

const (
	secondsPerDay = 86400
	nanosPerDay   = secondsPerDay * int64(time.Second)
	maxOffset     = 18 * 3600
	// The dates of Neo4j have years from -999999999 to 999999999.
	minEpochDay, maxEpochDay = -365243219162, 365241780471
)

func floorDiv(a, b int64) int64 {
	quotient := a / b
	if a%b < 0 {
		quotient--
	}
	return quotient
}

func nanoOfDay(t time.Time) int64 {
	hour, minute, second := t.Clock()
	return int64(hour*3600+minute*60+second)*int64(time.Second) + int64(t.Nanosecond())
}

func (d Dialect) encodeDateTime(p *Packer, t time.Time) {
	zone, offset := t.Zone()
	seconds, offsetTag, zoneTag := t.Unix(), tagUTCDateTime, tagUTCDateTimeZone
	if !d.UTCDateTimes {
		seconds, offsetTag, zoneTag = seconds+int64(offset), tagZonedDateTime, tagZonedDateTimeZone
	}
	name := t.Location().String()
	named := t.Location() != time.UTC && name != "" && zone != "UTC"
	tag := offsetTag
	if named {
		tag = zoneTag
	}
	p.PackStructStart(tag, 3)
	p.PackInt(seconds)
	p.PackInt(int64(t.Nanosecond()))
	if named {
		p.PackString(name)
	} else {
		p.PackInt(int64(offset))
	}
}

func encodePoint(p *Packer, point cypher.PointValue) {
	srid := point.SRID
	if srid == 0 {
		srid = 7203
	}
	coordinates := []float64{point.X, point.Y}
	tag := tagPoint2D
	if point.HasZ {
		tag, coordinates = tagPoint3D, append(coordinates, point.Z)
	}
	p.PackStructStart(tag, 1+len(coordinates))
	p.PackInt(srid)
	for _, coordinate := range coordinates {
		p.PackFloat(coordinate)
	}
}

// Decode turns the structures in a value that a client sent into Cypher
// values. The errors have the text of Neo4j.
func (d Dialect) Decode(v any) (any, error) {
	switch x := v.(type) {
	case *PackStruct:
		return d.decodeStruct(x)
	case []byte:
		return graph.ByteArray(x), nil
	case cypher.UUIDValue:
		if !d.UUIDs {
			return nil, fmt.Errorf("a UUID needs Bolt 6.1")
		}
		return x, nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			value, err := d.Decode(item)
			if err != nil {
				return nil, err
			}
			out[i] = value
		}
		return out, nil
	case map[string]any:
		out := maps.Clone(x)
		for key, item := range x {
			value, err := d.Decode(item)
			if err != nil {
				return nil, err
			}
			out[key] = value
		}
		return out, nil
	default:
		return v, nil
	}
}

// structFields reads the fields of a structure in order. It keeps the first
// error, after which the fields are zero.
type structFields struct {
	fields []any
	err    error
}

func (s *structFields) next(want string) any {
	if s.err != nil {
		return nil
	}
	field := s.fields[0]
	s.fields = s.fields[1:]
	if got := packStreamType(field); got != want {
		s.err = fmt.Errorf("Unexpected type: Expected %s but got %s", want, got)
		return nil
	}
	return field
}

func (s *structFields) integer() int64 { n, _ := s.next("INT").(int64); return n }
func (s *structFields) float() float64 { f, _ := s.next("FLOAT").(float64); return f }
func (s *structFields) text() string   { t, _ := s.next("STRING").(string); return t }
func (s *structFields) bytes() []byte  { b, _ := s.next("BYTES").([]byte); return b }

// check records an error if a value is outside its limits.
func (s *structFields) check(name string, value, low, high int64) {
	if s.err == nil && (value < low || value > high) {
		s.err = fmt.Errorf("Invalid value for %s (valid values %d - %d): %d", name, low, high, value)
	}
}

func packStreamType(v any) string {
	switch v.(type) {
	case nil:
		return "NONE"
	case bool:
		return "BOOLEAN"
	case int64:
		return "INT"
	case float64:
		return "FLOAT"
	case string:
		return "STRING"
	case []byte:
		return "BYTES"
	case []any:
		return "LIST"
	case map[string]any:
		return "MAP"
	default:
		return "STRUCT"
	}
}

func (d Dialect) decodeStruct(s *PackStruct) (any, error) {
	size := map[byte]int{
		tagDate: 1, tagTime: 2, tagLocalTime: 1, tagLocalDateTime: 2, tagDuration: 4, tagPoint2D: 3, tagPoint3D: 4,
	}
	if d.UTCDateTimes {
		size[tagUTCDateTime], size[tagUTCDateTimeZone] = 3, 3
	} else {
		size[tagZonedDateTime], size[tagZonedDateTimeZone] = 3, 3
	}
	if d.Vectors {
		size[tagVector] = 2
	}
	want, known := size[s.Tag]
	if !known {
		return nil, fmt.Errorf("Unexpected struct tag: 0x%02X", s.Tag)
	}
	if len(s.Fields) != want {
		return nil, fmt.Errorf("Illegal struct size: Expected struct to be %d fields but got %d", want, len(s.Fields))
	}
	f := &structFields{fields: s.Fields}
	value, err := decodeFields(s.Tag, f)
	if f.err != nil {
		return nil, f.err
	}
	return value, err
}

func decodeFields(tag byte, f *structFields) (any, error) {
	switch tag {
	case tagDate:
		day := f.integer()
		f.check("EpochDay", day, minEpochDay, maxEpochDay)
		return cypher.NewDateValue(time.Unix(day*secondsPerDay, 0).UTC()), nil
	case tagTime:
		nanos, offset := f.integer(), f.integer()
		f.check("ZoneOffset", offset, -maxOffset, maxOffset)
		clock := time.Unix(0, nanos-floorDiv(nanos, nanosPerDay)*nanosPerDay).UTC()
		return cypher.NewTimeValue(cypher.WallClockIn(clock, offsetZone(offset))), nil
	case tagLocalTime:
		nanos := f.integer()
		f.check("NanoOfDay", nanos, 0, nanosPerDay-1)
		return cypher.NewLocalTimeValue(time.Unix(0, nanos).UTC()), nil
	case tagLocalDateTime:
		return cypher.NewLocalDateTimeValue(f.instant()), nil
	case tagUTCDateTime, tagZonedDateTime:
		t, offset := f.instant(), f.integer()
		f.check("ZoneOffset", offset, -maxOffset, maxOffset)
		if tag == tagZonedDateTime {
			return cypher.NewDateTimeValue(cypher.WallClockIn(t, offsetZone(offset))), nil
		}
		return cypher.NewDateTimeValue(t.In(offsetZone(offset))), nil
	case tagUTCDateTimeZone, tagZonedDateTimeZone:
		t, name := f.instant(), f.text()
		location, ok := cypher.ZoneByID(name)
		if f.err != nil {
			return nil, f.err
		}
		if !ok {
			return nil, fmt.Errorf("Illegal value for field \"tz_id\": Illegal zone identifier: %q", name)
		}
		if tag == tagZonedDateTimeZone {
			return cypher.NewDateTimeValue(cypher.WallClockIn(t, location)), nil
		}
		return cypher.NewDateTimeValue(t.In(location)), nil
	case tagVector:
		return decodeVector(f)
	case tagDuration:
		months, days, seconds, nanos := f.integer(), f.integer(), f.integer(), f.integer()
		carry := floorDiv(nanos, int64(time.Second))
		return cypher.NewDurationValue(months, days, seconds+carry, nanos-carry*int64(time.Second)), nil
	default:
		srid := f.integer()
		coordinates := make([]float64, len(f.fields))
		for i := range coordinates {
			coordinates[i] = f.float()
		}
		if f.err != nil {
			return nil, f.err
		}
		point, err := cypher.PointFromSRID(srid, coordinates...)
		if err != nil {
			return nil, fmt.Errorf("Illegal value for field \"coords\": %w", err)
		}
		return point, nil
	}
}

// instant reads seconds and nanoseconds since 1970.
func (s *structFields) instant() time.Time {
	seconds, nanos := s.integer(), s.integer()
	s.check("EpochDay", floorDiv(seconds, secondsPerDay), minEpochDay, maxEpochDay)
	return time.Unix(seconds, nanos).UTC()
}

func offsetZone(offset int64) *time.Location {
	if offset == 0 {
		return time.UTC
	}
	return time.FixedZone("", int(offset))
}
