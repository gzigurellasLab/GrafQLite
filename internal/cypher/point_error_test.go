package cypher

import (
	"testing"
)

// The expected errors are those of Neo4j 2026.11.
func TestWrongPointsAreExplained(t *testing.T) {
	const (
		argument = "argument"
		calls    = "CYPHER 25 WITH "
	)
	testExplainedErrors(t, []explainedError{
		{calls + "{x: 'a', y: 1} AS m RETURN point(m)", argument, `Cannot assign String("a") to field x`, "22G03", "22N27 Invalid input ''a'' for coordinate x. Expected to be FLOAT or INTEGER."},
		{calls + "{srid: 1.0, crs: 1, x: 'a'} AS m RETURN point(m)", argument, "Cannot assign Long(1) to field crs", "22G03", "22N27 Invalid input '1' for coordinate crs. Expected to be STRING."},
		{calls + "{x: 1, y: 1, srid: 7203.0} AS m RETURN point(m)", argument, "Cannot assign Double(7.203000e+03) to field srid", "22G03", "22N27 Invalid input '7203.0' for coordinate srid. Expected to be INTEGER."},
		{calls + "{crs: 'foo', srid: 1} AS m RETURN point(m)", argument, "Cannot specify both CRS and SRID", "22000", "22N22 Cannot specify both coordinate reference system (CRS) and spatial reference identifier (SRID)."},
		{calls + "{crs: 'foo'} AS m RETURN point(m)", argument, "Unknown coordinate reference system: foo", "22000", "22N21 Unsupported coordinate reference system (CRS): foo."},
		{calls + "{x: 1, y: 2, srid: 5} AS m RETURN point(m)", argument, "Unknown coordinate reference system: code=5", "22000", "22N21 Unsupported coordinate reference system (CRS): code=5."},
		{calls + "{x: 1, latitude: 2} AS m RETURN point(m)", argument, "A point must contain either 'x' and 'y' or 'latitude' and 'longitude'", "22000", "22N19 A POINT must contain either 'x' and 'y', or 'latitude' and 'longitude'."},
		{calls + "{longitude: 1, latitude: 2, srid: 7203} AS m RETURN point(m)", argument, "Geographic points does not support coordinate reference system: cartesian.This is set either in the csv header or the actual data column", "22000", "22N21 Unsupported coordinate reference system (CRS): cartesian."},
		{calls + "{x: 1, y: 2, srid: 9157} AS m RETURN point(m)", argument, "Cannot create point with 3D coordinate reference system and 2 coordinates. Please consider using equivalent 2D coordinate reference system", "22000", "22N20 Cannot create POINT with 3D coordinate reference system (CRS) and 2 coordinates. Use the equivalent 2D coordinate reference system instead."},
		{calls + "{x: 1, y: 2, z: 0.0/0.0, crs: 'cartesian'} AS m RETURN point(m)", argument, "Cannot create point with 2D coordinate reference system and 3 coordinates. Please consider using equivalent 3D coordinate reference system", "22000", "22N20 "},
		{calls + "{x: 1, y: 1.0/0.0} AS m RETURN point(m)", argument, "Cannot create a point with non-finite coordinate values: [1.0, Infinity]", "22000", "22N24 Cannot construct a point from [1.0, Infinity]."},
		{calls + "{longitude: 200, latitude: 1e8, height: 3} AS m RETURN point(m)", argument, "Cannot create WGS84 point with invalid coordinate: [200.0, 1.0E8, 3.0]. Valid range for Y coordinate is [-90, 90].", "22000", "22N23 Cannot create WGS84 POINT with invalid coordinate: [200.0, 1.0E8, 3.0]. The valid range for the latitude coordinate is [-90, 90]."},
		{"CYPHER 25 UNWIND [1, 'a'] AS m RETURN point(m)", "type", "Invalid input for function 'point()': Expected a map but got Long(1)", "22N38", "22N01 Expected the value 1 to be of type MAP, but was of type INTEGER NOT NULL."},
		{"point({x: 1})", "syntax", "A map with keys 'x' is not describing a valid point, a point is described either by using cartesian coordinates e.g. {x: 2.3, y: 4.5, crs: 'cartesian'} or using geographic coordinates e.g. {latitude: 12.78, longitude: 56.7, crs: 'WGS-84'}.", "42001", "42I16 Map with keys 'x' is not a valid POINT. Use either Cartesian or geographic coordinates."},

		{"point({x: 1, y: 2}).foo", argument, "No such field: foo", "22N11", "22N04 Invalid input 'foo' for coordinate. Expected 'x', 'y', 'z', 'longitude', 'latitude', 'height', 'crs' or 'srid'."},
		{"point({x: 1, y: 2}).z", argument, "Field: z is not available on point: point({x: 1.0, y: 2.0, crs: 'cartesian'})", "22000", "22N58 Cannot read the specified 'z' component from POINT."},
		{"point({x: 1, y: 2}).latitude", argument, "Field: latitude is not available on cartesian point: point({x: 1.0, y: 2.0, crs: 'cartesian'})", "22000", "22N58 "},
	})
}

func TestPointComponentByIndex(t *testing.T) {
	g := fixture(t)
	const point = "UNWIND [{p: point({x: 1, y: 2})}] AS m RETURN "
	row := run(t, g, point+"m.p['x'] AS x, m.p['crs'] AS crs").Rows[0]
	if row[0] != 1.0 || row[1] != "cartesian" {
		t.Errorf("m.p['x'] and m.p['crs'] = %v, want 1.0 and cartesian", row)
	}
	testExplainedErrors(t, []explainedError{
		{"CYPHER 25 " + point + "m.p['z']", "argument", "Field: z is not available on point: point({x: 1.0, y: 2.0, crs: 'cartesian'})", "22000", "22N58 Cannot read the specified 'z' component from POINT."},
	})
}
