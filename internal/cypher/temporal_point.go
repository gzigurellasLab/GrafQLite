package cypher

import (
	"fmt"
	"math"
	"strings"
)

func fnPoint(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: point() takes one argument")
	}
	m, ok := args[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("cypher: point() requires a map")
	}
	// Neo4j also accepts a named CRS map, e.g. {cartesian: {x, y}} or
	// {wgs-84-3d: {longitude, latitude, height}}. Flatten its coordinates into
	// the same representation used by the numeric-SRID form.
	coordinateCRS := int64(0)
	coordinates := m
	for name, srid := range map[string]int64{"cartesian": 7203, "cartesian-3d": 9157, "wgs-84": 4326, "wgs-84-3d": 4979} {
		if nested, nestedOK := m[name].(map[string]any); nestedOK {
			coordinates = make(map[string]any, len(m)+len(nested))
			for key, value := range m {
				coordinates[key] = value
			}
			for key, value := range nested {
				if key == "height" {
					key = "z"
				}
				if _, exists := coordinates[key]; !exists {
					coordinates[key] = value
				}
			}
			coordinateCRS = srid
			break
		}
	}
	if coordinateCRS == 0 {
		if raw, ok := m["crs"].(string); ok {
			switch strings.ToLower(raw) {
			case "cartesian":
				coordinateCRS = 7203
			case "cartesian-3d":
				coordinateCRS = 9157
			case "wgs-84", "wgs84":
				coordinateCRS = 4326
			case "wgs-84-3d", "wgs84-3d":
				coordinateCRS = 4979
			default:
				return nil, fmt.Errorf("cypher: unknown coordinate reference system %q", raw)
			}
		}
	}
	if _, hasZ := coordinates["z"]; !hasZ {
		if height, ok := coordinates["height"]; ok {
			coordinates["z"] = height
		}
	}
	readNumber := func(key string) (float64, bool) {
		switch n := coordinates[key].(type) {
		case float64:
			return n, true
		case int64:
			return float64(n), true
		default:
			return 0, false
		}
	}
	x, xok := readNumber("x")
	y, yok := readNumber("y")
	if !xok {
		x, xok = readNumber("longitude")
	}
	if !yok {
		y, yok = readNumber("latitude")
	}
	if !xok || !yok {
		return nil, fmt.Errorf("cypher: point() requires x and y")
	}
	srid := int64(7203)
	if coordinateCRS != 0 {
		srid = coordinateCRS
	} else if _, hasGeo := coordinates["longitude"]; hasGeo {
		srid = 4326
		if _, hasZ := coordinates["z"]; hasZ {
			srid = 4979
		}
	}
	if raw, ok := coordinates["srid"]; ok {
		switch n := raw.(type) {
		case int64:
			srid = n
		case float64:
			srid = int64(n)
		default:
			return nil, fmt.Errorf("cypher: point() srid must be an integer")
		}
	}
	if srid == 4326 || srid == 4979 {
		if y < -90 || y > 90 {
			return nil, fmt.Errorf("cypher: WGS-84 latitude %v is outside [-90, 90]", y)
		}
		x = normalizeWGS84Longitude(x)
	}
	if z, ok := readNumber("z"); ok {
		if !pointCRSSupportsDimension(srid, true) {
			return nil, fmt.Errorf("cypher: SRID %d does not support 3D points", srid)
		}
		return NewPoint3DValue(x, y, z, srid), nil
	}
	if !pointCRSSupportsDimension(srid, false) {
		return nil, fmt.Errorf("cypher: SRID %d does not support 2D points", srid)
	}
	return NewPointValueWithSRID(x, y, srid), nil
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
	case 7203, 4326:
		return !threeD
	case 9157, 4979:
		return threeD
	default:
		return false
	}
}
