package cypher

import (
	"fmt"
	"maps"
	"math"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The built-in coordinate reference systems, by SRID.
const (
	sridCartesian   = 7203
	sridCartesian3D = 9157
	sridWGS84       = 4326
	sridWGS843D     = 4979
)

var pointCRSNames = map[string]int64{
	"cartesian": sridCartesian, "cartesian-3d": sridCartesian3D,
	"wgs-84": sridWGS84, "wgs-84-3d": sridWGS843D,
	"wgs84": sridWGS84, "wgs84-3d": sridWGS843D, // extensions of GrafQLite
}

func isPointCRS(name string) bool { return pointCRSNames[strings.ToLower(name)] != 0 }

var crsNames = map[int64]string{
	sridCartesian: "cartesian", sridCartesian3D: "cartesian-3d",
	sridWGS84: "wgs-84", sridWGS843D: "wgs-84-3d",
}

// fnPoint builds a point from a map, or from the properties of a node or
// relationship. As in Neo4j, names are not case-sensitive, other fields are
// ignored, and any null field makes the result null.
func fnPoint(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: point() takes one argument")
	}
	var source map[string]any
	switch value := args[0].(type) {
	case nil:
		return nil, nil
	case map[string]any:
		source = value
	case *graph.Node:
		source = value.Props
	case *graph.Relationship:
		source = value.Props
	default:
		return nil, wrongArgument(value, "MAP", "Invalid input for function '%s()': Expected a map but got %s")
	}

	// As an extension, {cartesian: {x: 1, y: 2}} names the system first.
	if len(source) == 1 {
		for name, value := range source {
			if nested, ok := value.(map[string]any); ok && isPointCRS(name) {
				source = maps.Clone(nested)
				source["crs"] = name
			}
		}
	}

	fields := make(map[string]any, len(source))
	for name, value := range source {
		if value == nil {
			return nil, nil
		}
		fields[strings.ToLower(name)] = value
	}

	crs, hasCRS := fields["crs"]
	crsName, ok := crs.(string)
	if hasCRS && !ok {
		return nil, wrongPointField("crs", crs, "STRING")
	}
	coordinates := make(map[string]float64, len(fields))
	for _, name := range []string{"x", "y", "z", "latitude", "longitude", "height"} {
		if value, ok := fields[name]; ok {
			if coordinates[name], ok = toFloat(value); !ok {
				return nil, wrongPointField(name, value, "FLOAT or INTEGER")
			}
		}
	}
	code, hasSRID := fields["srid"]
	srid, ok := code.(int64)
	switch {
	case hasSRID && !ok:
		return nil, wrongPointField("srid", code, "INTEGER")
	case hasSRID && hasCRS:
		return nil, wrongPoint("22N22", nil, "Cannot specify both CRS and SRID")
	case hasSRID && crsNames[srid] == "":
		return nil, unknownCRS(fmt.Sprintf("code=%d", srid))
	case hasCRS:
		if srid = pointCRSNames[strings.ToLower(crsName)]; srid == 0 {
			return nil, unknownCRS(crsName)
		}
	}
	return pointFromCoordinates(coordinates, srid)
}

// PointFromMap is the function point() for programs.
func PointFromMap(fields map[string]any) (PointValue, error) {
	value, err := fnPoint([]any{fields})
	point, _ := value.(PointValue)
	return point, err
}

// wrongPoint is the error for a point that cannot exist. The code and its
// arguments are those of the cause.
func wrongPoint(code string, causeArgs []any, format string, args ...any) error {
	return describeError(argumentError(format, args...), "22000", code, causeArgs...)
}

func wrongPointField(name string, value any, expected string) error {
	return describeError(argumentError("Cannot assign %s to field %s", ValueText(value), name),
		"22G03", "22N27", literalText(value), "coordinate "+name, expected)
}

func unknownCRS(name string) error {
	return wrongPoint("22N21", []any{name}, "Unknown coordinate reference system: %s", name)
}

// pointFromCoordinates builds a point from numbers with lower-case names. An
// SRID of 0 selects the reference system that fits the coordinates.
func pointFromCoordinates(coordinates map[string]float64, srid int64) (any, error) {
	x, hasX := coordinates["x"]
	y, hasY := coordinates["y"]
	z, hasZ := coordinates["z"]
	defaultSRID, defaultSRID3D := int64(sridCartesian), int64(sridCartesian3D)
	if !hasX || !hasY {
		var hasLongitude, hasLatitude bool
		x, hasLongitude = coordinates["longitude"]
		y, hasLatitude = coordinates["latitude"]
		if !hasLongitude || !hasLatitude {
			return nil, wrongPoint("22N19", nil, "A point must contain either 'x' and 'y' or 'latitude' and 'longitude'")
		}
		if srid == sridCartesian || srid == sridCartesian3D {
			return nil, wrongPoint("22N21", []any{crsNames[srid]}, "Geographic points does not support coordinate reference system: %s."+
				"This is set either in the csv header or the actual data column", crsNames[srid])
		}
		if !hasZ {
			z, hasZ = coordinates["height"]
		}
		defaultSRID, defaultSRID3D = sridWGS84, sridWGS843D
	}
	if srid == 0 {
		if srid = defaultSRID; hasZ {
			srid = defaultSRID3D
		}
	}
	values := []any{x, y}
	if hasZ {
		values = append(values, z)
	}
	if dimensions := crsDimensions(srid); dimensions != len(values) {
		return nil, wrongPoint("22N20", []any{dimensions, len(values), len(values)}, "Cannot create point with %dD coordinate reference system and %d coordinates. "+
			"Please consider using equivalent %dD coordinate reference system", dimensions, len(values), len(values))
	}
	shown := OptionValueText(values)
	for _, coordinate := range []float64{x, y, z} {
		if math.IsNaN(coordinate) || math.IsInf(coordinate, 0) {
			return nil, wrongPoint("22N24", []any{shown}, "Cannot create a point with non-finite coordinate values: %s", shown)
		}
	}
	if srid == sridWGS84 || srid == sridWGS843D {
		if y < -90 || y > 90 {
			return nil, wrongPoint("22N23", []any{shown}, "Cannot create WGS84 point with invalid coordinate: %s. Valid range for Y coordinate is [-90, 90].", shown)
		}
		x = normalizeWGS84Longitude(x)
	}
	if hasZ {
		return NewPoint3DValue(x, y, z, srid), nil
	}
	return NewPointValueWithSRID(x, y, srid), nil
}

// PointFromSRID builds a point of a coordinate reference system from its x, y
// and, in three dimensions, z.
func PointFromSRID(srid int64, coordinates ...float64) (PointValue, error) {
	if crsNames[srid] == "" {
		return PointValue{}, unknownCRS(fmt.Sprintf("code=%d", srid))
	}
	named := make(map[string]float64, len(coordinates))
	for i, coordinate := range coordinates {
		named[string("xyz"[i])] = coordinate
	}
	point, err := pointFromCoordinates(named, srid)
	if err != nil {
		return PointValue{}, err
	}
	return point.(PointValue), nil
}

func normalizeWGS84Longitude(longitude float64) float64 {
	if longitude >= -180 && longitude <= 180 {
		return longitude
	}
	longitude = math.Mod(longitude, 360)
	if longitude > 180 {
		longitude -= 360
	} else if longitude < -180 {
		longitude += 360
	}
	return longitude
}

// crsDimensions returns the number of coordinates of a known SRID.
func crsDimensions(srid int64) int {
	if srid == sridCartesian3D || srid == sridWGS843D {
		return 3
	}
	return 2
}
