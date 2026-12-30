package bolt

import (
	"fmt"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// NormalizeValue converts PackStream structs received as query parameters
// into the engine's typed values. Neo4j drivers encode temporal and spatial
// properties as Bolt structs; leaving them opaque would make an otherwise
// valid SET/CREATE fail graph.ValidateValue.
func NormalizeValue(v any) any {
	switch x := v.(type) {
	case *PackStruct:
		return normalizeStruct(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = NormalizeValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for key, item := range x {
			out[key] = NormalizeValue(item)
		}
		return out
	default:
		return v
	}
}

func structInt(fields []any, index int) (int64, bool) {
	if index < 0 || index >= len(fields) {
		return 0, false
	}
	v, ok := fields[index].(int64)
	return v, ok
}

func normalizeStruct(s *PackStruct) any {
	if s == nil {
		return nil
	}
	for i, field := range s.Fields {
		s.Fields[i] = NormalizeValue(field)
	}
	switch s.Tag {
	case tagDate:
		if days, ok := structInt(s.Fields, 0); ok {
			return cypher.NewDateValue(time.Unix(days*86400, 0).UTC())
		}
	case tagTime:
		if nanos, ok := structInt(s.Fields, 0); ok {
			offset, _ := structInt(s.Fields, 1)
			clock := time.Unix(0, nanos).UTC()
			return cypher.NewTimeValue(cypher.WallClockIn(clock, time.FixedZone("", int(offset))))
		}
	case tagLocalTime:
		if nanos, ok := structInt(s.Fields, 0); ok {
			return cypher.NewLocalTimeValue(time.Unix(0, nanos).UTC())
		}
	case tagLocalDateTime:
		if seconds, ok := structInt(s.Fields, 0); ok {
			nanos, _ := structInt(s.Fields, 1)
			return cypher.NewLocalDateTimeValue(time.Unix(seconds, nanos).UTC())
		}
	case tagZonedDateTime, tagUTCDateTime:
		if seconds, ok := structInt(s.Fields, 0); ok {
			nanos, _ := structInt(s.Fields, 1)
			if offset, ok := structInt(s.Fields, 2); ok {
				location := time.UTC
				if offset != 0 {
					location = time.FixedZone("", int(offset))
				}
				if s.Tag == tagZonedDateTime {
					seconds -= offset
				}
				return cypher.NewDateTimeValue(time.Unix(seconds, nanos).In(location))
			}
			return cypher.NewDateTimeValue(time.Unix(seconds, nanos).UTC())
		}
	case tagZonedDateTimeZone, tagUTCDateTimeZone:
		if len(s.Fields) >= 3 {
			seconds, ok := structInt(s.Fields, 0)
			if !ok {
				break
			}
			nanos, _ := structInt(s.Fields, 1)
			zone, _ := s.Fields[2].(string)
			location, err := time.LoadLocation(zone)
			if err != nil {
				location = time.UTC
			}
			if s.Tag == tagZonedDateTimeZone {
				return cypher.NewDateTimeValue(cypher.WallClockIn(time.Unix(seconds, nanos).UTC(), location))
			}
			return cypher.NewDateTimeValue(time.Unix(seconds, nanos).In(location))
		}
	case tagDuration:
		months, mok := structInt(s.Fields, 0)
		days, dok := structInt(s.Fields, 1)
		seconds, sok := structInt(s.Fields, 2)
		nanos, nok := structInt(s.Fields, 3)
		if mok && dok && sok && nok {
			return cypher.NewDurationValue(months, days, seconds, nanos)
		}
	case tagPoint2D:
		if len(s.Fields) >= 2 {
			// Neo4j's POINT2D wire layout is [srid, x, y]. The local
			// encoder historically emits [pointType, [x, y], srid], so
			// accept both layouts at the protocol boundary.
			if len(s.Fields) >= 3 {
				x, xok := numberFloat(s.Fields[1])
				y, yok := numberFloat(s.Fields[2])
				srid, sok := structInt(s.Fields, 0)
				if xok && yok && sok {
					return cypher.NewPointValueWithSRID(x, y, srid)
				}
			}
			if coords, ok := s.Fields[1].([]any); ok && len(coords) >= 2 {
				x, xok := numberFloat(coords[0])
				y, yok := numberFloat(coords[1])
				if xok && yok {
					srid, _ := structInt(s.Fields, 2)
					return cypher.NewPointValueWithSRID(x, y, srid)
				}
			}
		}
	case tagPoint3D:
		if len(s.Fields) >= 4 {
			srid, sok := structInt(s.Fields, 0)
			x, xok := numberFloat(s.Fields[1])
			y, yok := numberFloat(s.Fields[2])
			z, zok := numberFloat(s.Fields[3])
			if sok && xok && yok && zok {
				return cypher.NewPoint3DValue(x, y, z, srid)
			}
		}
	}
	return s
}

func numberFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

// encodeValue writes a single graphdb/Cypher value into p as the corresponding
// PackStream structure, so that neo4j drivers decode it back to the matching type
// (scalar, list, map, node, relationship, path, temporal or point).
// EncodeValue is the exported entry point used by the Bolt server package to serialize a single value.
func EncodeValue(p *Packer, v any) { encodeValue(p, v) }

// EncodeValueForVersion uses the entity layout required by Bolt 4/5. Bolt 3
// has three node fields and five relationship fields; newer versions append
// the stable element id to each standalone entity.
func EncodeValueForVersion(p *Packer, v any, major byte) {
	p.utcDateTimes = major >= 5
	if major < 4 {
		encodeValue(p, v)
		return
	}
	encodeValueVersion(p, v, major)
}

func encodeValueVersion(p *Packer, v any, major byte) {
	switch x := v.(type) {
	case *graph.Node:
		encodeNodeVersion(p, x)
	case *graph.Relationship:
		encodeRelationshipVersion(p, x, major)
	case cypher.PathValue:
		encodePathVersion(p, x, major)
	case []any:
		p.PackListStart(len(x))
		for _, item := range x {
			encodeValueVersion(p, item, major)
		}
	case []string:
		p.PackListStart(len(x))
		for _, item := range x {
			p.PackString(item)
		}
	case []int64:
		p.PackListStart(len(x))
		for _, item := range x {
			p.PackInt(item)
		}
	case []float64:
		p.PackListStart(len(x))
		for _, item := range x {
			p.PackFloat(item)
		}
	case graph.Float32List:
		p.PackListStart(len(x))
		for _, item := range x {
			p.PackFloat(float64(item))
		}
	case graph.Vector:
		coordinates := x.Coordinates()
		p.PackListStart(len(coordinates))
		for _, item := range coordinates {
			encodeValueVersion(p, item, major)
		}
	case map[string]any:
		p.PackMapStart(len(x))
		for key, item := range x {
			p.PackString(key)
			encodeValueVersion(p, item, major)
		}
	default:
		encodeValue(p, v)
	}
}

func encodeValue(p *Packer, v any) {
	switch x := v.(type) {
	case nil:
		p.PackNull()
	case bool:
		p.PackBool(x)
	case int64:
		p.PackInt(x)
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
		// Bolt/PackStream currently has no standardized UUID structure, so expose
		// the canonical 8-4-4-4-12 representation at the protocol boundary.
		p.PackString(x.String())
	case []byte:
		p.PackBytes(x)
	case *graph.Node:
		encodeNode(p, x)
	case *graph.Relationship:
		encodeRelationship(p, x)
	case cypher.PathValue:
		encodePath(p, x)
	case []any:
		if encodeGraphValue(p, x) { // rendered path (or nested graph value) takes precedence over a plain list
			return
		}
		p.PackListStart(len(x))
		for _, el := range x {
			encodeValue(p, el)
		}
	case []string:
		p.PackListStart(len(x))
		for _, el := range x {
			p.PackString(el)
		}
	case []int64:
		p.PackListStart(len(x))
		for _, el := range x {
			p.PackInt(el)
		}
	case []float64:
		p.PackListStart(len(x))
		for _, el := range x {
			p.PackFloat(el)
		}
	case graph.Float32List:
		p.PackListStart(len(x))
		for _, el := range x {
			p.PackFloat(float64(el))
		}
	case graph.Vector:
		coordinates := x.Coordinates()
		p.PackListStart(len(coordinates))
		for _, el := range coordinates {
			encodeValue(p, el)
		}
	case map[string]any:
		if encodeGraphValue(p, x) { // rendered node/relationship takes precedence over a plain map
			return
		}
		p.PackMapStart(len(x))
		// Keys are packed in insertion order if possible; maps have no stable
		// order in Go, but Neo4j only requires key/value pairs, not ordering.
		for k, val := range x {
			p.PackString(k)
			encodeValue(p, val)
		}
	case cypher.DateValue:
		encodeDate(p, x.Time())
	case cypher.TimeValue:
		encodeTime(p, x.Time())
	case cypher.LocalTimeValue:
		encodeLocalTime(p, x.Time())
	case cypher.LocalDateTimeValue:
		encodeLocalDateTime(p, x.Time())
	case cypher.DateTimeValue:
		encodeZonedDateTime(p, x.Time())
	case cypher.DurationValue:
		p.PackStructStart(tagDuration, 4)
		p.PackInt(x.Months)
		p.PackInt(x.Days)
		p.PackInt(x.Seconds)
		p.PackInt(x.Nanos)
	case cypher.PointValue:
		encodePoint(p, x)
	default:
		// Last-resort fallback: render as its canonical string so a value is never
		// silently dropped. Known graphdb scalars are all handled above; this only
		// guards against unexpected dynamic types.
		p.PackString(toString(v))
	}
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	switch s := v.(type) {
	case string:
		return s
	default:
		return "<" + typeName(v) + ">"
	}
}

func typeName(v any) string {
	type namer interface{ String() string }
	if _, ok := v.(error); ok {
		return "error"
	}
	if nm, ok := v.(namer); ok {
		return nm.String()
	}
	switch v.(type) {
	case int64:
		return "int"
	default:
		return "value"
	}
}

// encodeNode emits STRUCT('N') [id:int, labels:list[string], props:map].
func encodeNode(p *Packer, n *graph.Node) {
	p.PackStructStart(tagNode, 3)
	p.PackInt(int64(n.ID))
	p.PackListStart(len(n.Labels))
	for _, l := range n.Labels {
		p.PackString(l)
	}
	encodeProps(p, n.Props)
}

func encodeNodeVersion(p *Packer, n *graph.Node) {
	p.PackStructStart(tagNode, 4)
	p.PackInt(int64(n.ID))
	p.PackListStart(len(n.Labels))
	for _, l := range n.Labels {
		p.PackString(l)
	}
	encodeProps(p, n.Props)
	p.PackString(entityElementID(n.ID))
}

// encodeRelationship emits STRUCT('R') [id:int, startNode:int, endNode:int, type:string, props:map].
func encodeRelationship(p *Packer, r *graph.Relationship) {
	p.PackStructStart(tagRelationship, 5)
	p.PackInt(int64(r.ID))
	p.PackInt(int64(r.Start))
	p.PackInt(int64(r.End))
	p.PackString(r.Type)
	encodeProps(p, r.Props)
}

func encodeRelationshipVersion(p *Packer, r *graph.Relationship, major byte) {
	fields := 6
	if major >= 5 {
		fields = 8
	}
	p.PackStructStart(tagRelationship, fields)
	p.PackInt(int64(r.ID))
	p.PackInt(int64(r.Start))
	p.PackInt(int64(r.End))
	p.PackString(r.Type)
	encodeProps(p, r.Props)
	p.PackString(entityElementID(r.ID))
	if major >= 5 {
		p.PackString(entityElementID(r.Start))
		p.PackString(entityElementID(r.End))
	}
}

func entityElementID(id uint64) string { return fmt.Sprintf("%d", int64(id)) }

// encodePathVersion keeps the compact relationship entries required by the
// Bolt PATH structure while using the negotiated standalone node layout.
func encodePathVersion(p *Packer, path cypher.PathValue, major byte) {
	if major < 4 {
		encodePath(p, path)
		return
	}
	var nodes []*graph.Node
	var rels []*graph.Relationship
	for _, el := range path {
		switch value := el.(type) {
		case *graph.Node:
			nodes = append(nodes, value)
		case *graph.Relationship:
			rels = append(rels, value)
		}
	}
	nodeIdx := make(map[uint64]int, len(nodes))
	for i, n := range nodes {
		if _, ok := nodeIdx[n.ID]; !ok {
			nodeIdx[n.ID] = i
		}
	}
	relIdx := make(map[uint64]int, len(rels))
	for i, r := range rels {
		if _, ok := relIdx[r.ID]; !ok {
			relIdx[r.ID] = i
		}
	}
	p.PackStructStart(tagPath, 3)
	p.PackListStart(len(nodes))
	for _, n := range nodes {
		encodeNodeVersion(p, n)
	}
	p.PackListStart(len(rels))
	for _, r := range rels {
		if major >= 5 {
			p.PackStructStart('r', 4)
			p.PackInt(int64(r.ID))
			p.PackString(r.Type)
			encodeProps(p, r.Props)
			p.PackString(fmt.Sprintf("%d", r.ID))
		} else {
			encodeRelNode(p, map[string]any{"id": int64(r.ID), "type": r.Type, "properties": r.Props})
		}
	}
	steps := make([]int64, 0, len(rels)*2)
	for i, r := range rels {
		if i+1 >= len(nodes) {
			break
		}
		idx := int64(relIdx[r.ID]) + 1
		if r.Start != nodes[i].ID || r.End != nodes[i+1].ID {
			idx = -idx
		}
		steps = append(steps, idx, int64(nodeIdx[nodes[i+1].ID]))
	}
	p.PackListStart(len(steps))
	for _, step := range steps {
		p.PackInt(step)
	}
}

// encodePath emits STRUCT('P') [nodes:list[node], rels:list[relationship], indexes:list<int]].
// graphdb stores a path as an alternating list of nodes and relationships. The Bolt
// form deduplicates nodes/relationships by identity and encodes the traversal with
// signed relationship indices (positive = natural start->end direction).
func encodePath(p *Packer, path cypher.PathValue) {
	// Separate into ordered nodes and relationships: [n0, r0, n1, r1, ...].
	var nodes []*graph.Node
	var rels []*graph.Relationship
	for i := 0; i < len(path); i++ {
		switch el := path[i].(type) {
		case *graph.Node:
			nodes = append(nodes, el)
		case *graph.Relationship:
			rels = append(rels, el)
		}
	}

	nodeIdx := make(map[uint64]int, len(nodes))
	for i, n := range nodes {
		if _, ok := nodeIdx[n.ID]; !ok {
			nodeIdx[n.ID] = i
		}
	}
	relIdx := make(map[uint64]int, len(rels))
	for i, r := range rels {
		if _, ok := relIdx[r.ID]; !ok {
			relIdx[r.ID] = i
		}
	}

	p.PackStructStart(tagPath, 3)
	// nodes
	p.PackListStart(len(nodes))
	for _, n := range nodes {
		encodeNode(p, n)
	}
	// rels
	p.PackListStart(len(rels))
	for _, r := range rels {
		encodeRelationship(p, r)
	}
	// indexes: pairs [relni, nextNodeIndex] for each relationship in order.
	if len(nodes) == 0 || len(rels) == 0 {
		p.PackListStart(0) // a single node (or empty) path has no traversal steps
		return
	}
	steps := make([]int64, 0, len(rels)*2)
	for i, r := range rels {
		cur := nodes[i].ID
		next := nodes[i+1].ID
		idx := int64(relIdx[r.ID]) + 1 // 1-based index into the rel list
		if r.Start == cur && r.End == next {
			steps = append(steps, idx) // natural direction: start->end
		} else if r.End == cur && r.Start == next {
			steps = append(steps, -idx) // reversed: end->start
		} else {
			// Defensive: fall back to natural direction.
			steps = append(steps, idx)
		}
		steps = append(steps, int64(nodeIdx[next]))
	}
	p.PackListStart(len(steps))
	for _, s := range steps {
		p.PackInt(s)
	}
}

// encodeProps emits a property map. Node/relationship props are graph.Properties
// (map[string]any); values may themselves be temporals/lists, so recurse via
// encodeValue.
func encodeProps(p *Packer, props graph.Properties) {
	m := make(map[string]any, len(props))
	for k, v := range props {
		m[k] = v
	}
	p.PackMapStart(len(m))
	for k, v := range m {
		p.PackString(k)
		encodeValue(p, v)
	}
}

// --- Temporal encoders -------------------------------------------------------

func encodeDate(p *Packer, t time.Time) {
	days := int64(t.UTC().Unix()) / 86400
	p.PackStructStart(tagDate, 1)
	p.PackInt(days)
}

func encodeTime(p *Packer, t time.Time) {
	nanosOfDay := int64(t.Hour()*3600+t.Minute()*60+t.Second())*int64(time.Second) + int64(t.Nanosecond())
	_, off := t.Zone()
	p.PackStructStart(tagTime, 2)
	p.PackInt(nanosOfDay)
	p.PackInt(int64(off))
}

func encodeLocalTime(p *Packer, t time.Time) {
	nanosOfDay := int64(t.Hour()*3600+t.Minute()*60+t.Second())*int64(time.Second) + int64(t.Nanosecond())
	p.PackStructStart(tagLocalTime, 1)
	p.PackInt(nanosOfDay)
}

func encodeLocalDateTime(p *Packer, t time.Time) {
	// graphdb stores localdatetimes anchored to UTC representing the wall clock.
	sec := int64(t.UTC().Unix())
	nano := int64(t.Nanosecond())
	p.PackStructStart(tagLocalDateTime, 2)
	p.PackInt(sec)
	p.PackInt(nano)
}

func encodeZonedDateTime(p *Packer, t time.Time) {
	zone, offset := t.Zone()
	seconds, offsetTag, zoneTag := t.Unix(), tagUTCDateTime, tagUTCDateTimeZone
	if !p.utcDateTimes {
		seconds, offsetTag, zoneTag = seconds+int64(offset), tagZonedDateTime, tagZonedDateTimeZone
	}
	location := t.Location()
	if location != time.UTC && location.String() != "" && zone != "UTC" {
		p.PackStructStart(zoneTag, 3)
		p.PackInt(seconds)
		p.PackInt(int64(t.Nanosecond()))
		p.PackString(location.String())
		return
	}
	p.PackStructStart(offsetTag, 3)
	p.PackInt(seconds)
	p.PackInt(int64(t.Nanosecond()))
	p.PackInt(int64(offset))
}

// encodePoint emits the official Bolt spatial layout: [srid, x, y] for 2D
// (STRUCT X) and [srid, x, y, z] for 3D (STRUCT Y).
func encodePoint(p *Packer, pt cypher.PointValue) {
	srid := pt.SRID
	if srid == 0 {
		srid = 7203
	}
	if pt.HasZ {
		p.PackStructStart(tagPoint3D, 4)
		p.PackInt(srid)
		p.PackFloat(pt.X)
		p.PackFloat(pt.Y)
		p.PackFloat(pt.Z)
		return
	}
	p.PackStructStart(tagPoint2D, 3)
	p.PackInt(srid)
	p.PackFloat(pt.X)
	p.PackFloat(pt.Y)
}
