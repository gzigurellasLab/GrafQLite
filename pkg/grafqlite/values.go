package grafqlite

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Node is a node in a result.
type Node struct {
	ID         uint64         `json:"id"`
	Labels     []string       `json:"labels"`
	Properties map[string]any `json:"properties"`
}

// Relationship is a relationship in a result.
type Relationship struct {
	ID         uint64         `json:"id"`
	Type       string         `json:"type"`
	StartID    uint64         `json:"start"`
	EndID      uint64         `json:"end"`
	Properties map[string]any `json:"properties"`
}

// Path is a path in a result. Relationships[i] connects Nodes[i] and
// Nodes[i+1], in either direction.
type Path struct {
	Nodes         []Node
	Relationships []Relationship
}

// MarshalJSON writes the nodes and the relationships in the order of the path.
func (p Path) MarshalJSON() ([]byte, error) {
	elements := make([]any, 0, len(p.Nodes)+len(p.Relationships))
	for i, node := range p.Nodes {
		elements = append(elements, node)
		if i < len(p.Relationships) {
			elements = append(elements, p.Relationships[i])
		}
	}
	return json.Marshal(elements)
}

// The temporal types of Cypher that Go has no type for. Each uses only its
// part of the time: a Date has no clock, and a LocalTime no date and no zone.
// A ZONED DATETIME is a time.Time.
type (
	Date          time.Time
	Time          time.Time // a clock with an offset
	LocalTime     time.Time
	LocalDateTime time.Time
)

// DateOf returns a date.
func DateOf(year int, month time.Month, day int) Date {
	return Date(time.Date(year, month, day, 0, 0, 0, 0, time.UTC))
}

// Duration is a DURATION. Its months and days have no fixed length. A
// time.Duration as a parameter is a Duration without them.
type Duration struct {
	Months, Days, Seconds int64
	Nanos                 int // from 0 to 999,999,999
}

// Point is a POINT with two or three coordinates. The SRID is 7203 (Cartesian),
// 9157 (Cartesian 3D), 4326 (WGS 84: longitude, latitude) or 4979 (WGS 84 3D).
type Point struct {
	SRID        int
	Coordinates []float64
}

// Vector is a VECTOR. Type is the type of its coordinates, such as FLOAT32.
type Vector struct {
	Type        string    `json:"type"`
	Coordinates []float64 `json:"coordinates"`
}

func (d Date) engineValue() cypher.DateValue {
	year, month, day := time.Time(d).Date()
	return cypher.NewDateValue(time.Date(year, month, day, 0, 0, 0, 0, time.UTC))
}

func (t Time) engineValue() cypher.TimeValue {
	_, offset := time.Time(t).Zone()
	return cypher.NewTimeValue(clockOf(time.Time(t), time.FixedZone("", offset)))
}

func (t LocalTime) engineValue() cypher.LocalTimeValue {
	return cypher.NewLocalTimeValue(clockOf(time.Time(t), time.UTC))
}

func (t LocalDateTime) engineValue() cypher.LocalDateTimeValue {
	v := time.Time(t)
	year, month, day := v.Date()
	return cypher.NewLocalDateTimeValue(time.Date(year, month, day, v.Hour(), v.Minute(), v.Second(), v.Nanosecond(), time.UTC))
}

func (d Duration) engineValue() cypher.DurationValue {
	return cypher.NewDurationValue(d.Months, d.Days, d.Seconds, int64(d.Nanos))
}

func (p Point) engineValue() (cypher.PointValue, error) {
	switch len(p.Coordinates) {
	case 2:
		return cypher.NewPointValueWithSRID(p.Coordinates[0], p.Coordinates[1], int64(p.SRID)), nil
	case 3:
		return cypher.NewPoint3DValue(p.Coordinates[0], p.Coordinates[1], p.Coordinates[2], int64(p.SRID)), nil
	}
	return cypher.PointValue{}, fmt.Errorf("a point has 2 or 3 coordinates, not %d", len(p.Coordinates))
}

// zonedDateTime keeps the name of a time zone if Cypher knows it with the same
// offset. Go also has zones such as Local, which mean something else elsewhere.
func zonedDateTime(t time.Time) cypher.DateTimeValue {
	if name := cypher.ZoneName(t); name != "" {
		_, offset := t.Zone()
		known, ok := cypher.ZoneByID(name)
		if ok {
			_, usual := t.In(known).Zone()
			ok = offset == usual
		}
		if !ok {
			t = t.In(time.FixedZone("", offset))
		}
	}
	return cypher.NewDateTimeValue(t)
}

func clockOf(t time.Time, zone *time.Location) time.Time {
	return time.Date(1970, 1, 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), zone)
}

// String returns the text that toString() gives in Cypher.
func (d Date) String() string          { return d.engineValue().String() }
func (t Time) String() string          { return t.engineValue().String() }
func (t LocalTime) String() string     { return t.engineValue().String() }
func (t LocalDateTime) String() string { return t.engineValue().String() }
func (d Duration) String() string      { return d.engineValue().String() }
func (p Point) String() string {
	value, err := p.engineValue()
	if err != nil {
		return err.Error()
	}
	return value.String()
}

// MarshalText returns the text of String, also for JSON.
func (d Date) MarshalText() ([]byte, error)          { return []byte(d.String()), nil }
func (t Time) MarshalText() ([]byte, error)          { return []byte(t.String()), nil }
func (t LocalTime) MarshalText() ([]byte, error)     { return []byte(t.String()), nil }
func (t LocalDateTime) MarshalText() ([]byte, error) { return []byte(t.String()), nil }
func (d Duration) MarshalText() ([]byte, error)      { return []byte(d.String()), nil }
func (p Point) MarshalText() ([]byte, error)         { return []byte(p.String()), nil }

// fromEngine returns a value of the engine with the types of this package.
func fromEngine(value any) any {
	switch v := value.(type) {
	case *graph.Node:
		return nodeOf(v)
	case *graph.Relationship:
		return relationshipOf(v)
	case cypher.PathValue:
		var path Path
		for _, element := range v {
			switch element := element.(type) {
			case *graph.Node:
				path.Nodes = append(path.Nodes, nodeOf(element))
			case *graph.Relationship:
				path.Relationships = append(path.Relationships, relationshipOf(element))
			}
		}
		return path
	case cypher.DateValue:
		return Date(v.Time())
	case cypher.TimeValue:
		return Time(v.Time())
	case cypher.LocalTimeValue:
		return LocalTime(v.Time())
	case cypher.LocalDateTimeValue:
		return LocalDateTime(v.Time())
	case cypher.DateTimeValue:
		return v.Time()
	case cypher.DurationValue:
		return Duration{v.Months, v.Days, v.Seconds, int(v.Nanos)}
	case cypher.PointValue:
		point := Point{int(v.SRID), []float64{v.X, v.Y}}
		if v.HasZ {
			point.Coordinates = append(point.Coordinates, v.Z)
		}
		return point
	case graph.Vector:
		coordinates := make([]float64, 0, len(v.Coordinates()))
		for _, coordinate := range v.Coordinates() {
			coordinates = append(coordinates, reflect.ValueOf(coordinate).Convert(reflect.TypeFor[float64]()).Float())
		}
		return Vector{v.CoordinateType(), coordinates}
	case map[string]any:
		return propertiesOf(v)
	case []any:
		return listOf(v)
	case []string:
		return listOf(v)
	case []int64:
		return listOf(v)
	case []float64:
		return listOf(v)
	case graph.ByteArray:
		return append([]byte{}, v...)
	case graph.Float32List:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = float64(item)
		}
		return out
	}
	return value
}

func nodeOf(n *graph.Node) Node {
	return Node{n.ID, append([]string{}, n.Labels...), propertiesOf(n.Props)}
}

func relationshipOf(r *graph.Relationship) Relationship {
	return Relationship{r.ID, r.Type, r.Start, r.End, propertiesOf(r.Props)}
}

func propertiesOf(properties map[string]any) map[string]any {
	if properties == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(properties))
	for key, value := range properties {
		out[key] = fromEngine(value)
	}
	return out
}

func listOf[T any](items []T) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = fromEngine(item)
	}
	return out
}

// toEngine returns a value of a program as the engine uses it.
func toEngine(value any) (any, error) { return converter{}.toEngine(value) }

// converter finds the entities that a value names, if tx is not nil.
type converter struct{ tx *cypher.Tx }

func (c converter) toEngine(value any) (any, error) {
	switch v := value.(type) {
	case nil, bool, string, int64, float64,
		cypher.UserFunctionEntity:
		return v, nil
	case []byte:
		if v == nil {
			return nil, nil
		}
		return graph.ByteArray(append([]byte{}, v...)), nil
	case Date:
		return v.engineValue(), nil
	case Time:
		return v.engineValue(), nil
	case LocalTime:
		return v.engineValue(), nil
	case LocalDateTime:
		return v.engineValue(), nil
	case time.Time:
		return zonedDateTime(v), nil
	case time.Duration:
		return cypher.NewDurationValue(0, 0, int64(v.Truncate(time.Second)/time.Second), int64(v%time.Second)), nil
	case Duration:
		return v.engineValue(), nil
	case Point:
		return v.engineValue()
	case Vector:
		coordinates := make([]any, len(v.Coordinates))
		for i, coordinate := range v.Coordinates {
			coordinates[i] = coordinate
		}
		return graph.NewVector(v.Type, coordinates), nil
	case Node:
		if c.tx != nil {
			return c.node(v.ID)
		}
	case Relationship:
		if c.tx != nil {
			return c.relationship(v.ID)
		}
	case Path:
		if c.tx != nil {
			return c.path(v)
		}
	}
	switch value.(type) {
	case Node, Relationship, Path:
		return nil, fmt.Errorf("a value of the type %T cannot be sent to a query", value)
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Bool:
		return v.Bool(), nil
	case reflect.String:
		return v.String(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if v.Uint() > math.MaxInt64 {
			return nil, fmt.Errorf("%d is larger than the largest INTEGER", v.Uint())
		}
		return int64(v.Uint()), nil
	case reflect.Float32, reflect.Float64:
		return v.Float(), nil
	case reflect.Pointer:
		if v.IsNil() {
			return nil, nil
		}
		return c.toEngine(v.Elem().Interface())
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return nil, nil
		}
		out := make([]any, v.Len())
		for i := range out {
			item, err := c.toEngine(v.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = item
		}
		return out, nil
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			break
		}
		if v.IsNil() {
			return nil, nil
		}
		out := make(map[string]any, v.Len())
		for entries := v.MapRange(); entries.Next(); {
			item, err := c.toEngine(entries.Value().Interface())
			if err != nil {
				return nil, err
			}
			out[entries.Key().String()] = item
		}
		return out, nil
	}
	return nil, fmt.Errorf("a value of the type %T cannot be sent to a query", value)
}

func (c converter) node(id uint64) (any, error) {
	if node := c.tx.Node(id); node != nil {
		return node, nil
	}
	return nil, fmt.Errorf("there is no node with the ID %d", id)
}

func (c converter) relationship(id uint64) (any, error) {
	if relationship := c.tx.Rel(id); relationship != nil {
		return relationship, nil
	}
	return nil, fmt.Errorf("there is no relationship with the ID %d", id)
}

func (c converter) path(p Path) (any, error) {
	if len(p.Nodes) != len(p.Relationships)+1 {
		return nil, fmt.Errorf("a path has %d nodes and %d relationships", len(p.Nodes), len(p.Relationships))
	}
	var out cypher.PathValue
	for i, node := range p.Nodes {
		if i != 0 {
			relationship, err := c.relationship(p.Relationships[i-1].ID)
			if err != nil {
				return nil, err
			}
			out = append(out, relationship)
		}
		found, err := c.node(node.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, found)
	}
	return out, nil
}

func engineParams(params Params) (cypher.Params, error) {
	out := make(cypher.Params, len(params))
	for name, value := range params {
		converted, err := toEngine(value)
		if err != nil {
			return nil, &Error{Code: "Neo.ClientError.Statement.TypeError", GQLStatus: "22N01", Message: fmt.Sprintf("parameter $%s: %v", name, err), cause: err}
		}
		out[name] = converted
	}
	return out, nil
}
