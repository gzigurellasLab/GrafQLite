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
		return nil, typeError("point() requires a map")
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

	coordinates := make(map[string]float64, len(source))
	var crs, srid int64
	for name, value := range source {
		if value == nil {
			return nil, nil
		}
		name = strings.ToLower(name)
		valid := true
		switch name {
		case "x", "y", "z", "longitude", "latitude", "height":
			coordinates[name], valid = toFloat(value)
		case "crs":
			var crsName string
			crsName, valid = value.(string)
			if crs = pointCRSNames[strings.ToLower(crsName)]; valid && crs == 0 {
				return nil, argumentError("unknown coordinate reference system: %s", crsName)
			}
		case "srid":
			if srid, valid = value.(int64); valid && !pointCRSSupportsDimension(srid, false) && !pointCRSSupportsDimension(srid, true) {
				return nil, argumentError("unknown coordinate reference system: %d", srid)
			}
		}
		if !valid {
			return nil, fmt.Errorf("cypher: cannot assign %s to point field %s", describe(value), name)
		}
	}
	if crs != 0 && srid != 0 {
		return nil, argumentError("cannot create point with both crs and srid")
	}
	return pointFromCoordinates(coordinates, crs+srid)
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
			return nil, argumentError("a point must contain either 'x' and 'y' or 'latitude' and 'longitude'")
		}
		if srid == sridCartesian || srid == sridCartesian3D {
			return nil, argumentError("cannot create point: a geographic point does not support SRID %d", srid)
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
	if !pointCRSSupportsDimension(srid, hasZ) {
		return nil, argumentError("cannot create point: SRID %d has another number of coordinates", srid)
	}
	for _, coordinate := range []float64{x, y, z} {
		if math.IsNaN(coordinate) || math.IsInf(coordinate, 0) {
			return nil, argumentError("cannot create point with non-finite coordinate values")
		}
	}
	if srid == sridWGS84 || srid == sridWGS843D {
		if y < -90 || y > 90 {
			return nil, argumentError("cannot create point: latitude %v is outside [-90, 90]", y)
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
		return PointValue{}, argumentError("unknown coordinate reference system: %d", srid)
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

// pointCRSSupportsDimension covers Neo4j's built-in Cartesian and WGS-84
// coordinate reference systems. Unknown SRIDs are rejected rather than
// silently creating values that cannot be compared or indexed consistently.
func pointCRSSupportsDimension(srid int64, threeD bool) bool {
	switch srid {
	case sridCartesian, sridWGS84:
		return !threeD
	case sridCartesian3D, sridWGS843D:
		return threeD
	default:
		return false
	}
}
