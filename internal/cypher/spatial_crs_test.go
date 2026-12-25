package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestPointCRSAndDimensions(t *testing.T) {
	valid := []map[string]any{
		{"x": float64(1), "y": float64(2), "srid": int64(7203)},
		{"x": float64(1), "y": float64(2), "z": float64(3), "srid": int64(9157)},
		{"longitude": float64(1), "latitude": float64(2), "srid": int64(4326)},
		{"longitude": float64(1), "latitude": float64(2), "z": float64(3), "srid": int64(4979)},
	}
	for _, value := range valid {
		if _, err := fnPoint([]any{value}); err != nil {
			t.Fatalf("valid CRS rejected (%v): %v", value, err)
		}
	}
	invalid := []map[string]any{
		{"x": float64(1), "y": float64(2), "z": float64(3), "srid": int64(7203)},
		{"longitude": float64(1), "latitude": float64(2), "srid": int64(9157)},
		{"x": float64(1), "y": float64(2), "srid": int64(999999)},
	}
	for _, value := range invalid {
		if _, err := fnPoint([]any{value}); err == nil {
			t.Fatalf("invalid CRS/dimension accepted: %v", value)
		}
	}
}

func TestNamedPointCRSMaps(t *testing.T) {
	cases := []map[string]any{
		{"cartesian": map[string]any{"x": float64(1), "y": float64(2)}},
		{"cartesian-3d": map[string]any{"x": float64(1), "y": float64(2), "z": float64(3)}},
		{"wgs-84": map[string]any{"longitude": float64(1), "latitude": float64(2)}},
		{"wgs-84-3d": map[string]any{"longitude": float64(1), "latitude": float64(2), "height": float64(3)}},
	}
	want := []struct {
		srid int64
		z    bool
	}{{7203, false}, {9157, true}, {4326, false}, {4979, true}}
	for i, value := range cases {
		before := make(map[string]any, len(value))
		for key, field := range value {
			before[key] = field
		}
		got, err := fnPoint([]any{value})
		if err != nil {
			t.Fatalf("named CRS %v rejected: %v", value, err)
		}
		point := got.(PointValue)
		if point.SRID != want[i].srid || point.HasZ != want[i].z {
			t.Fatalf("named CRS %v = SRID %d/3D %v, want %d/%v", value, point.SRID, point.HasZ, want[i].srid, want[i].z)
		}
		if len(value) != len(before) {
			t.Fatalf("named CRS input was mutated: before=%v after=%v", before, value)
		}
	}
	if _, err := fnPoint([]any{map[string]any{"x": float64(1), "y": float64(2), "crs": "mars-2000"}}); err == nil {
		t.Fatal("unknown named CRS was accepted")
	}
}

func TestWGS84PointLongitudeWrappingAndLatitudeRange(t *testing.T) {
	for _, test := range []struct {
		name string
		mapv map[string]any
		want float64
	}{
		{name: "longitude above range wraps", mapv: map[string]any{"longitude": float64(181), "latitude": float64(45)}, want: -179},
		{name: "longitude below range wraps", mapv: map[string]any{"longitude": float64(-181), "latitude": float64(-45)}, want: 179},
		{name: "multiple turns wrap", mapv: map[string]any{"longitude": float64(540), "latitude": float64(0)}, want: 180},
		{name: "east boundary remains positive", mapv: map[string]any{"longitude": float64(180), "latitude": float64(0)}, want: 180},
		{name: "west boundary remains negative", mapv: map[string]any{"longitude": float64(-180), "latitude": float64(0)}, want: -180},
	} {
		t.Run(test.name, func(t *testing.T) {
			value, err := fnPoint([]any{test.mapv})
			if err != nil {
				t.Fatalf("point(%v): %v", test.mapv, err)
			}
			point := value.(PointValue)
			if point.X != test.want {
				t.Fatalf("longitude = %v, want %v", point.X, test.want)
			}
		})
	}

	for _, test := range []struct {
		name string
		mapv map[string]any
	}{
		{name: "2D north latitude", mapv: map[string]any{"longitude": float64(0), "latitude": float64(90.0001)}},
		{name: "2D south latitude", mapv: map[string]any{"longitude": float64(0), "latitude": float64(-90.0001)}},
		{name: "3D north latitude", mapv: map[string]any{"longitude": float64(0), "latitude": float64(91), "height": float64(1)}},
		{name: "numeric WGS-84 SRID", mapv: map[string]any{"x": float64(0), "y": float64(91), "srid": int64(4326)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := fnPoint([]any{test.mapv}); err == nil {
				t.Fatalf("point(%v) accepted latitude outside [-90, 90]", test.mapv)
			}
		})
	}
	if _, err := fnPoint([]any{map[string]any{"x": float64(1), "y": float64(91)}}); err != nil {
		t.Fatalf("Cartesian y should not use the WGS-84 latitude range: %v", err)
	}

	query, err := Parse(`RETURN point({longitude: 181.0, latitude: 45.0}).longitude, point({x: -181.0, y: -45.0, srid: 4326}).x`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Exec(graph.New(), query)
	want := [][]any{{float64(-179), float64(179)}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("Cypher point coordinates = %#v, want %#v; err=%v", result.Rows, want, err)
	}

	query, err = Parse(`RETURN point({longitude: 181.0, latitude: 45.0}).longitude, point({longitude: 181.0, latitude: 45.0}).latitude, point({longitude: 1.0, latitude: 2.0, height: 3.0}).height, point({longitude: 1.0, latitude: 2.0, height: 3.0}).crs, point({x: 1.0, y: 2.0}).crs`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = Exec(graph.New(), query)
	want = [][]any{{float64(-179), float64(45), float64(3), "wgs-84-3d", "cartesian"}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("Cypher inferred WGS-84 accessors = %#v, want %#v; err=%v", result.Rows, want, err)
	}
	query, err = Parse(`RETURN point({x: 1.0, y: 2.0, z: 3.0, srid: 9157}).crs, point({x: 1.0, y: 2.0, z: 3.0, srid: 9157}).z, point({x: 1.0, y: 2.0, z: 3.0, srid: 9157}).y, point({longitude: 1.0, latitude: 2.0}).crs, point({x: 1.0, y: 2.0}).longitude, point({longitude: 1.0, latitude: 2.0}).height`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = Exec(graph.New(), query)
	want = [][]any{{"cartesian-3d", float64(3), float64(2), "wgs-84", nil, nil}}
	if err != nil || !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("CRS-specific point accessors = %#v, want %#v; err=%v", result.Rows, want, err)
	}

	for _, coordinates := range []map[string]any{
		{"longitude": float64(1), "latitude": float64(2), "height": float64(3)},
		{"longitude": float64(1), "latitude": float64(2), "z": float64(3)},
	} {
		value, err := fnPoint([]any{coordinates})
		if err != nil {
			t.Fatalf("infer WGS-84 3D from %v: %v", coordinates, err)
		}
		point := value.(PointValue)
		if point.SRID != 4979 || !point.HasZ || point.Z != 3 {
			t.Fatalf("inferred point = %#v, want WGS-84 3D", point)
		}
	}
}
