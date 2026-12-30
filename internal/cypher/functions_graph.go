package cypher

import (
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func fnGraphReferenceUseOnly(_ *EvalCtx, args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: graph reference function requires exactly one argument")
	}
	return nil, fmt.Errorf("cypher: graph reference functions are only supported in a USE clause")
}

func fnGraphNames(ctx *EvalCtx, args []any) (any, error) {
	if len(args) != 0 {
		return nil, fmt.Errorf("cypher: graph.names() takes no arguments")
	}
	return append([]any(nil), ctx.graphNames...), nil
}

func fnGraphPropertiesByName(ctx *EvalCtx, args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: graph.propertiesByName() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	name, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: graph.propertiesByName() requires a string")
	}
	for _, visible := range ctx.graphNames {
		if visibleName, ok := visible.(string); ok && strings.EqualFold(visibleName, name) {
			if properties, exists := ctx.graphProperties[visibleName]; exists {
				return properties, nil
			}
			return map[string]any{}, nil
		}
	}
	return nil, nil
}

func fnPropertyExists(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: PROPERTY_EXISTS() takes an element and a property name")
	}
	if args[0] == nil {
		return nil, nil
	}
	property, ok := args[1].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: PROPERTY_EXISTS() property name must be an identifier")
	}
	var properties graph.Properties
	switch element := args[0].(type) {
	case *graph.Node:
		properties = element.Props
	case *graph.Relationship:
		properties = element.Props
	default:
		return nil, fmt.Errorf("cypher: PROPERTY_EXISTS() requires a node or relationship, got %s", describe(args[0]))
	}
	value, exists := properties[property]
	return exists && value != nil, nil
}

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
		return fmt.Sprintf("%d", int64(t.ID)), nil
	case *graph.Relationship:
		return fmt.Sprintf("%d", int64(t.ID)), nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("cypher: elementId() requires a node or relationship")
}

func fnElementIDWithContext(ctx *EvalCtx, args []any) (any, error) {
	value, err := fnElementID(args)
	if err != nil || value == nil {
		return value, err
	}
	database, _ := ctx.params[ResolvedDatabaseParam].(string)
	if database == "" {
		return value, nil
	}
	return "gql1:" + base64.RawURLEncoding.EncodeToString([]byte(database)) + ":" + value.(string), nil
}

func fnDatabaseNameFromElementID(ctx *EvalCtx, args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: db.nameFromElementId() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	elementID, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: db.nameFromElementId() requires a string")
	}
	database, ok := databaseFromElementID(elementID)
	if !ok {
		return nil, nil
	}
	// Do not reveal names of databases outside the current graph scope. The
	// authenticated Bolt layer can impose its broader ACCESS/DBMS policy via
	// DatabaseNameVisibility.
	current, _ := ctx.params[ResolvedDatabaseParam].(string)
	if strings.EqualFold(current, database) {
		return database, nil
	}
	if visibility, ok := ctx.params[DatabaseNameVisibilityParam].(DatabaseNameVisibility); ok {
		if !visibility(database) {
			return nil, nil
		}
		return database, nil
	}
	for _, name := range ctx.graphNames {
		if graphName, ok := name.(string); ok && strings.EqualFold(graphName, database) {
			return database, nil
		}
	}
	return nil, nil
}

func databaseFromElementID(elementID string) (string, bool) {
	parts := strings.Split(elementID, ":")
	if len(parts) != 3 || parts[0] != "gql1" {
		return "", false
	}
	nameBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(nameBytes) == 0 {
		return "", false
	}
	if _, err := strconv.ParseInt(parts[2], 10, 64); err != nil {
		return "", false
	}
	return string(nameBytes), true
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
	if rel.VirtualEnd != nil {
		return rel.VirtualEnd, nil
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
	if rel.VirtualStart != nil {
		return rel.VirtualStart, nil
	}
	return c.g.Node(rel.Start), nil
}

func fnValueType(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: valueType() takes one argument")
	}
	return valueTypeName(args[0]), nil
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
	if args[0] == nil || args[1] == nil || args[2] == nil {
		return nil, nil
	}
	pt, ok := args[0].(PointValue)
	ll, ok1 := args[1].(PointValue)
	ur, ok2 := args[2].(PointValue)
	if !ok || !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: withinBBox() requires three points")
	}
	if pt.SRID != ll.SRID || pt.SRID != ur.SRID || pt.HasZ != ll.HasZ || pt.HasZ != ur.HasZ {
		return nil, nil
	}
	if ll.Y > ur.Y || pt.Y < ll.Y || pt.Y > ur.Y {
		return false, nil
	}
	insideLongitude := pt.X >= ll.X && pt.X <= ur.X
	if (pt.SRID == 4326 || pt.SRID == 4979) && ll.X > ur.X {
		insideLongitude = pt.X >= ll.X || pt.X <= ur.X
	}
	if !insideLongitude {
		return false, nil
	}
	if pt.HasZ && (pt.Z < ll.Z || pt.Z > ur.Z) {
		return false, nil
	}
	return true, nil
}

// absoluteDays returns the proleptic Gregorian day number (days since 0001-01-01) for
// a calendar date, valid across the full supported year range without overflow.
// absoluteDays returns the proleptic Gregorian day number for a calendar date using the
// standard civil-days algorithm, valid across the full supported year range. Only
// differences of two results are meaningful.
