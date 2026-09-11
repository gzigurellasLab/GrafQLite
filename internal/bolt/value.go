package bolt

import (
	"time"

	"graphdb/internal/cypher"
	"graphdb/internal/graph"
)

// encodeValue writes a single graphdb/Cypher value into p as the corresponding
// PackStream structure, so that neo4j drivers decode it back to the matching type
// (scalar, list, map, node, relationship, path, temporal or point).
// EncodeValue is the exported entry point used by the Bolt server package to serialize a single value.
func EncodeValue(p *Packer, v any) { encodeValue(p, v) }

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

// encodeRelationship emits STRUCT('R') [id:int, startNode:int, endNode:int, type:string, props:map].
func encodeRelationship(p *Packer, r *graph.Relationship) {
	p.PackStructStart(tagRelationship, 5)
	p.PackInt(int64(r.ID))
	p.PackInt(int64(r.Start))
	p.PackInt(int64(r.End))
	p.PackString(r.Type)
	encodeProps(p, r.Props)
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
	nanosOfDay := int64(t.Hour()*3600+t.Minute()*60+t.Second())*int64(time.Nanosecond) + int64(t.Nanosecond())
	_, off := t.Zone()
	p.PackStructStart(tagTime, 2)
	p.PackInt(nanosOfDay)
	p.PackInt(int64(off))
}

func encodeLocalTime(p *Packer, t time.Time) {
	nanosOfDay := int64(t.Hour()*3600+t.Minute()*60+t.Second())*int64(time.Nanosecond) + int64(t.Nanosecond())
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
	sec := int64(t.UnixNano() / int64(time.Second))
	nano := int64(t.Nanosecond())
	p.PackStructStart(tagZonedDateTime, 2)
	p.PackInt(sec)
	p.PackInt(nano)
}

// encodePoint emits STRUCT('X') [pointType:int, coords:list[float], srid:int].
// pointType: 0 = Cartesian (Cartesian-2D), 1 = WGS84. graphdb's PointValue is a
// plain 2D point; we emit it as WGS84-2D (type 1) with SRID 4326, the common
// default for geographic coordinates.
func encodePoint(p *Packer, pt cypher.PointValue) {
	p.PackStructStart(tagPoint2D, 3)
	p.PackInt(1) // WGS84
	p.PackListStart(2)
	p.PackFloat(pt.X)
	p.PackFloat(pt.Y)
	p.PackInt(4326) // SRID for WGS-84
}
