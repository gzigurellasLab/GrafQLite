package cypher

import (
	"encoding/base64"
	"fmt"
	"math"
	"sort"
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
	case UUIDValue:
		return "UUID"
	}
	return "ANY?"
}

func valueTypeNameCypher25(value any) string {
	if value == nil {
		return "NULL"
	}
	if values, ok := value.([]any); ok {
		if len(values) == 0 {
			return "LIST<NOTHING NOT NULL> NOT NULL"
		}
		types := make([]string, 0, len(values))
		hasNull := false
		for _, item := range values {
			if item == nil {
				hasNull = true
				continue
			}
			typ := valueTypeNameCypher25(item)
			typ = strings.TrimSuffix(typ, " NOT NULL")
			if !containsString(types, typ) {
				types = append(types, typ)
			}
		}
		if len(types) == 0 {
			types = append(types, "NULL")
		}
		sort.SliceStable(types, func(i, j int) bool {
			return compareCypher25ValueTypes(types[i], types[j]) < 0
		})
		for i := range types {
			if hasNull {
				types[i] = strings.TrimSuffix(types[i], " NOT NULL")
			} else if !strings.HasSuffix(types[i], " NOT NULL") {
				types[i] += " NOT NULL"
			}
		}
		return "LIST<" + strings.Join(types, " | ") + "> NOT NULL"
	}

	if vector, ok := value.(graph.Vector); ok {
		return "VECTOR<" + vector.CoordinateType() + ">(" + strconv.Itoa(len(vector.Coordinates())) + ") NOT NULL"
	}
	if _, ok := value.(graph.Float32List); ok {
		return "LIST<FLOAT NOT NULL> NOT NULL"
	}

	typ := "ANY"
	switch value.(type) {
	case bool:
		typ = "BOOLEAN"
	case int64:
		typ = "INTEGER"
	case float64:
		typ = "FLOAT"
	case string:
		typ = "STRING"
	case map[string]any:
		typ = "MAP"
	case *graph.Node:
		typ = "NODE"
	case *graph.Relationship:
		typ = "RELATIONSHIP"
	case PathValue:
		typ = "PATH"
	case DateValue:
		typ = "DATE"
	case DateTimeValue:
		typ = "ZONED DATETIME"
	case LocalDateTimeValue:
		typ = "LOCAL DATETIME"
	case TimeValue:
		typ = "ZONED TIME"
	case LocalTimeValue:
		typ = "LOCAL TIME"
	case DurationValue:
		typ = "DURATION"
	case PointValue:
		typ = "POINT"
	case UUIDValue:
		typ = "UUID"
	}
	return typ + " NOT NULL"
}

// compareCypher25ValueTypes implements the stable ordering used by type
// normalization for valueType(): concrete types precede their nullable forms,
// constructed types compare by their components, and vectors compare by
// coordinate type and dimension.
func compareCypher25ValueTypes(left, right string) int {
	left, right = strings.TrimSpace(left), strings.TrimSpace(right)
	leftNotNull := strings.HasSuffix(left, " NOT NULL")
	rightNotNull := strings.HasSuffix(right, " NOT NULL")
	left = strings.TrimSpace(strings.TrimSuffix(left, " NOT NULL"))
	right = strings.TrimSpace(strings.TrimSuffix(right, " NOT NULL"))
	if left == right {
		if leftNotNull == rightNotNull {
			return 0
		}
		if leftNotNull {
			return -1
		}
		return 1
	}
	leftUnion, rightUnion := splitCypher25ValueTypeUnion(left), splitCypher25ValueTypeUnion(right)
	if len(leftUnion) > 1 || len(rightUnion) > 1 {
		if len(leftUnion) != len(rightUnion) {
			if len(leftUnion) < len(rightUnion) {
				return -1
			}
			return 1
		}
		for index := range leftUnion {
			if comparison := compareCypher25ValueTypes(leftUnion[index], rightUnion[index]); comparison != 0 {
				return comparison
			}
		}
		return 0
	}
	leftRank, rightRank := cypher25ValueTypeRank(left), cypher25ValueTypeRank(right)
	if leftRank != rightRank {
		if leftRank < rightRank {
			return -1
		}
		return 1
	}
	if strings.HasPrefix(left, "LIST<") && strings.HasSuffix(left, ">") && strings.HasPrefix(right, "LIST<") && strings.HasSuffix(right, ">") {
		return compareCypher25ValueTypes(left[len("LIST<"):len(left)-1], right[len("LIST<"):len(right)-1])
	}
	if strings.HasPrefix(left, "VECTOR<") && strings.HasPrefix(right, "VECTOR<") {
		leftCoordinate, leftDimension := cypher25VectorTypeParts(left)
		rightCoordinate, rightDimension := cypher25VectorTypeParts(right)
		if leftCoordinate != rightCoordinate {
			if cypher25VectorCoordinateRank(leftCoordinate) < cypher25VectorCoordinateRank(rightCoordinate) {
				return -1
			}
			if cypher25VectorCoordinateRank(leftCoordinate) > cypher25VectorCoordinateRank(rightCoordinate) {
				return 1
			}
		}
		if leftDimension < rightDimension {
			return -1
		}
		if leftDimension > rightDimension {
			return 1
		}
	}
	if left < right {
		return -1
	}
	return 1
}

func splitCypher25ValueTypeUnion(typ string) []string {
	var members []string
	depth, start := 0, 0
	for index, char := range typ {
		switch char {
		case '<':
			depth++
		case '>':
			depth--
		case '|':
			if depth == 0 {
				members = append(members, strings.TrimSpace(typ[start:index]))
				start = index + 1
			}
		}
	}
	if start != 0 {
		members = append(members, strings.TrimSpace(typ[start:]))
	}
	return members
}

func cypher25ValueTypeRank(typ string) int {
	if strings.HasPrefix(typ, "VECTOR<") {
		return 20
	}
	if strings.HasPrefix(typ, "LIST<") {
		return 22
	}
	if strings.Contains(typ, "|") {
		return 24
	}
	order := map[string]int{
		"NOTHING": 0, "NULL": 1, "BOOLEAN": 2, "STRING": 3, "UUID": 4,
		"INTEGER8": 5, "INTEGER16": 6, "INTEGER32": 7, "INTEGER": 8,
		"FLOAT32": 9, "FLOAT": 10, "DATE": 11, "LOCAL TIME": 12,
		"ZONED TIME": 13, "LOCAL DATETIME": 14, "ZONED DATETIME": 15,
		"DURATION": 16, "POINT": 17, "NODE": 18, "RELATIONSHIP": 19,
		"MAP": 21, "PATH": 23, "ANY": 25,
	}
	if rank, exists := order[typ]; exists {
		return rank
	}
	return 26
}

func cypher25VectorCoordinateRank(coordinate string) int {
	switch coordinate {
	case "INTEGER8":
		return 0
	case "INTEGER16":
		return 1
	case "INTEGER32":
		return 2
	case "INTEGER64":
		return 3
	case "FLOAT32":
		return 4
	case "FLOAT64":
		return 5
	default:
		return 6
	}
}

func cypher25VectorTypeParts(typ string) (string, int) {
	close := strings.IndexByte(typ, '>')
	if close < 0 {
		return typ, 0
	}
	openDimension := strings.IndexByte(typ[close+1:], '(')
	if openDimension < 0 {
		return typ[:close+1], 0
	}
	openDimension += close + 1
	endDimension := strings.IndexByte(typ[openDimension+1:], ')')
	if endDimension < 0 {
		return typ[:close+1], 0
	}
	endDimension += openDimension + 1
	dimension, _ := strconv.Atoi(typ[openDimension+1 : endDimension])
	return typ[len("VECTOR<"):close], dimension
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
