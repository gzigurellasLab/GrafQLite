package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"math"
)

func fnNullIf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: nullIf() takes two arguments")
	}
	if valuesEqual(args[0], args[1]) {
		return nil, nil
	}
	return args[0], nil
}

func fnElementID(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: elementId() takes one argument")
	}
	switch t := args[0].(type) {
	case *graph.Node:
		return fmt.Sprintf("%d", t.ID), nil
	case *graph.Relationship:
		return fmt.Sprintf("%d", t.ID), nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("cypher: elementId() requires a node or relationship")
}

func fnEndNode(c *EvalCtx, args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: endNode() takes one argument")
	}
	rel, ok := args[0].(*graph.Relationship)
	if !ok {
		if args[0] == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("cypher: endNode() requires a relationship")
	}
	return c.g.Node(rel.End), nil
}

func fnStartNode(c *EvalCtx, args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: startNode() takes one argument")
	}
	rel, ok := args[0].(*graph.Relationship)
	if !ok {
		if args[0] == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("cypher: startNode() requires a relationship")
	}
	return c.g.Node(rel.Start), nil
}

func fnValueType(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: valueType() takes one argument")
	}
	return valueTypeName(args[0]), nil
}

func valueTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NULL"
	case bool:
		return "BOOLEAN"
	case int64:
		return "INTEGER"
	case float64:
		return "FLOAT"
	case string:
		return "STRING"
	case []any:
		return "LIST OF ANY?"
	case map[string]any:
		return "MAP"
	case *graph.Node:
		return "NODE"
	case *graph.Relationship:
		return "RELATIONSHIP"
	case PathValue:
		return "PATH"
	case DateValue:
		return "DATE"
	case DateTimeValue, LocalDateTimeValue:
		return "DATETIME"
	case TimeValue, LocalTimeValue:
		return "TIME"
	case DurationValue:
		return "DURATION"
	case PointValue:
		return "POINT"
	}
	return "ANY?"
}

func fnDistance(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: distance() takes two arguments")
	}
	p1, ok1 := args[0].(PointValue)
	p2, ok2 := args[1].(PointValue)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: distance() requires two points")
	}
	if p1.SRID != p2.SRID || p1.HasZ != p2.HasZ {
		return nil, nil
	}
	if p1.SRID == 4326 || p1.SRID == 4979 {
		if p1.SRID == 4979 {
			return wgs84Distance3D(p1, p2), nil
		}
		return wgs84Distance(p1, p2), nil
	}
	dx, dy := p1.X-p2.X, p1.Y-p2.Y
	distance := dx*dx + dy*dy
	if p1.HasZ {
		dz := p1.Z - p2.Z
		distance += dz * dz
	}
	return math.Sqrt(distance), nil
}

// wgs84Distance follows Neo4j's spherical WGS-84 distance contract. Neo4j
// uses the WGS-84 semi-major radius for its great-circle calculation rather
// than treating longitude/latitude as Cartesian coordinates.
func wgs84Distance(a, b PointValue) float64 {
	const earthRadius = 6378140.0
	return wgs84ArcDistance(a, b, earthRadius)
}

func wgs84Distance3D(a, b PointValue) float64 {
	const earthRadius = 6378140.0
	surface := wgs84ArcDistance(a, b, earthRadius+(a.Z+b.Z)/2)
	return math.Hypot(surface, a.Z-b.Z)
}

func wgs84ArcDistance(a, b PointValue, radius float64) float64 {
	lat1, lat2 := a.Y*math.Pi/180, b.Y*math.Pi/180
	dLat := (b.Y - a.Y) * math.Pi / 180
	dLon := (b.X - a.X) * math.Pi / 180
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return radius * 2 * math.Asin(math.Sqrt(h))
}

func fnWithinBBox(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: withinBBox() takes three arguments")
	}
	pt, ok := args[0].(PointValue)
	ll, ok1 := args[1].(PointValue)
	ur, ok2 := args[2].(PointValue)
	if !ok || !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: withinBBox() requires three points")
	}
	return pt.X >= ll.X && pt.X <= ur.X && pt.Y >= ll.Y && pt.Y <= ur.Y, nil
}

// absoluteDays returns the proleptic Gregorian day number (days since 0001-01-01) for
// a calendar date, valid across the full supported year range without overflow.
// absoluteDays returns the proleptic Gregorian day number for a calendar date using the
// standard civil-days algorithm, valid across the full supported year range. Only
// differences of two results are meaningful.
