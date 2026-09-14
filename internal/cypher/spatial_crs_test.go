package cypher

import "testing"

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
}
