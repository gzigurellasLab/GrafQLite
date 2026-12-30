package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The expected values come from Neo4j 5.26.
func TestPointChoosesReferenceSystemFromCoordinates(t *testing.T) {
	for source, want := range map[string]any{
		"{x: 1, y: 2}":                            PointValue{X: 1, Y: 2, SRID: 7203},
		"{x: 1, y: 2, z: 3}":                      PointValue{X: 1, Y: 2, Z: 3, HasZ: true, SRID: 9157},
		"{X: 1, Y: 2, Z: 3}":                      PointValue{X: 1, Y: 2, Z: 3, HasZ: true, SRID: 9157},
		"{x: 1, y: 2, height: 3}":                 PointValue{X: 1, Y: 2, SRID: 7203},
		"{x: 1, y: 2, other: 'a'}":                PointValue{X: 1, Y: 2, SRID: 7203},
		"{longitude: 1, latitude: 2}":             PointValue{X: 1, Y: 2, SRID: 4326},
		"{longitude: 1, latitude: 2, height: 3}":  PointValue{X: 1, Y: 2, Z: 3, HasZ: true, SRID: 4979},
		"{longitude: 1, latitude: 2, z: 3}":       PointValue{X: 1, Y: 2, Z: 3, HasZ: true, SRID: 4979},
		"{longitude: 1, latitude: 2, x: 5}":       PointValue{X: 1, Y: 2, SRID: 4326},
		"{longitude: 1, latitude: 2, x: 5, y: 6}": PointValue{X: 5, Y: 6, SRID: 7203},
		"{x: 1, y: 2, crs: 'WGS-84'}":             PointValue{X: 1, Y: 2, SRID: 4326},
		"{x: 1, y: 2, z: 3, srid: 9157}":          PointValue{X: 1, Y: 2, Z: 3, HasZ: true, SRID: 9157},
		"{x: 1, y: null}":                         nil,
		"{x: 1, y: 2, z: null}":                   nil,
		"{x: 1, y: 2, other: null}":               nil,
	} {
		result, err := Exec(graph.New(), mustParse(t, "WITH "+source+" AS m RETURN point(m)"))
		if err != nil {
			t.Errorf("point(%s): %v", source, err)
		} else if got := result.RawRows[0][0]; got != want {
			t.Errorf("point(%s) = %#v, want %#v", source, got, want)
		}
	}
}

func TestPointFromNodeAndRelationship(t *testing.T) {
	query := "CREATE (n {x: 1, y: 2})-[r:R {longitude: 3, latitude: 4}]->() RETURN point(n), point(r), point(null)"
	result, err := Exec(graph.New(), mustParse(t, query))
	if err != nil {
		t.Fatal(err)
	}
	want := []any{PointValue{X: 1, Y: 2, SRID: 7203}, PointValue{X: 3, Y: 4, SRID: 4326}, nil}
	for i, got := range result.RawRows[0] {
		if got != want[i] {
			t.Errorf("column %d = %#v, want %#v", i, got, want[i])
		}
	}
}

func TestPointRejectsInvalidCoordinates(t *testing.T) {
	for source, want := range map[string]string{
		"{}":                         "must contain either",
		"{x: 1}":                     "must contain either",
		"{x: 1, latitude: 2}":        "must contain either",
		"{cartesian: {x: 1}}":        "must contain either",
		"{x: 'a', y: 2}":             "point field x",
		"{x: 1, y: 2, z: true}":      "point field z",
		"{x: 1, y: 2, crs: 3}":       "point field crs",
		"{x: 1, y: 2, srid: 7203.0}": "point field srid",
		"{x: 1, y: 2, crs: 'wgs85'}": "unknown coordinate reference system",
		"{x: 1, y: 2, srid: 1}":      "unknown coordinate reference system",
		"{x: 1, y: 2, crs: 'cartesian', srid: 7203}": "both crs and srid",
		"{x: 1, y: 2, z: 3, crs: 'cartesian'}":       "cannot create point",
		"{x: 1, y: 2, srid: 9157}":                   "cannot create point",
		"{longitude: 1, latitude: 2, srid: 7203}":    "geographic point",
		"{x: 0.0 / 0.0, y: 1}":                       "non-finite",
		"{x: 1.0 / 0.0, y: 1}":                       "non-finite",
		"{longitude: 1, latitude: 91}":               "[-90, 90]",
	} {
		_, err := Exec(graph.New(), mustParse(t, "WITH "+source+" AS m RETURN point(m)"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("point(%s): error %v, want %q", source, err, want)
		}
	}
}

// Neo4j rejects these forms, or ignores the name of the system.
func TestPointExtensions(t *testing.T) {
	g := fixture(t)
	for source, want := range map[string]string{
		"{cartesian: {x: 1, y: 2}}":                             "{x: 1, y: 2}",
		"{`cartesian-3d`: {x: 1, y: 2, z: 3}}":                  "{x: 1, y: 2, z: 3}",
		"{`wgs-84`: {longitude: 1, latitude: 2}}":               "{longitude: 1, latitude: 2}",
		"{`wgs-84-3d`: {longitude: 1, latitude: 2, height: 3}}": "{longitude: 1, latitude: 2, height: 3}",
		"{x: 1, y: 2, crs: 'WGS84'}":                            "{x: 1, y: 2, crs: 'wgs-84'}",
		"{x: 1, y: 2, z: 3, crs: 'wgs84-3d'}":                   "{x: 1, y: 2, z: 3, crs: 'wgs-84-3d'}",
		"{x: 1, y: 2, cartesian: {x: 5, y: 6}}":                 "{x: 1, y: 2}", // as in Neo4j
	} {
		if got := run(t, g, "RETURN point("+source+") = point("+want+")").Rows[0][0]; got != true {
			t.Errorf("point(%s) is not point(%s)", source, want)
		}
	}
}
