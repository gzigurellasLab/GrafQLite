package cypher

import (
	"math"
	"reflect"
	"testing"
)

func TestAllNewFunctionErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		// trig/hyperbolic
		`RETURN acos()`, `RETURN acos(1,2)`, `RETURN asin()`, `RETURN atan()`,
		`RETURN cosh()`, `RETURN sinh()`, `RETURN tanh()`, `RETURN cot(1,2)`,
		`RETURN coth()`, `RETURN ln()`, `RETURN haversin(1,2)`, `RETURN isnan()`,
		`RETURN acos("x")`, `RETURN atan2("x", 1)`,
		// string
		`RETURN btrim(1)`, `RETURN btrim("a", 1)`,
		// scalar
		`RETURN nullif(1)`, `RETURN elementid()`, `RETURN elementid(1)`,
		`RETURN endnode()`, `RETURN startnode()`, `RETURN valuetype()`,
		// conversions
		`RETURN tobooleanlist()`,
		`RETURN tofloatlist("x")`, `RETURN tointegerlist("x")`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestNewFunctionNullAndEdgePaths(t *testing.T) {
	g := fixture(t)
	// null-returning paths.
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN atan2(null, 1)`, nil},
		{`RETURN isnan(null)`, nil},
		{`RETURN btrim(null)`, nil},
		{`RETURN elementid(null)`, nil},
		{`RETURN endnode(null)`, nil},
		{`RETURN startnode(null)`, nil},
		{`RETURN tobooleanlist(null)`, nil},
		{`RETURN tofloatlist(null)`, nil},
		{`RETURN tointegerlist(null)`, nil},
		{`RETURN tostringlist(null)`, nil},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestPointDistanceNamespace(t *testing.T) {
	g := fixture(t)
	if _, ok := scalarFns["point.distance"]; !ok {
		t.Fatal("point.distance is missing from scalar function registry")
	}
	res := run(t, g, `RETURN point.distance(point({x: 0.0, y: 0.0, z: 0.0, srid: 9157}), point({x: 3.0, y: 4.0, z: 0.0, srid: 9157}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{float64(5)}) {
		t.Fatalf("point.distance = %v", got)
	}
	res = run(t, g, `RETURN point.distance(point({longitude: 0.0, latitude: 0.0, crs: 'wgs-84'}), point({longitude: 1.0, latitude: 0.0, crs: 'wgs-84'}))`)
	if got := col(res, 0); len(got) != 1 || math.Abs(got[0].(float64)-111319.54315315113) > 1e-6 {
		t.Fatalf("point.distance WGS84 = %v", got)
	}
	res = run(t, g, `RETURN point.distance(point({longitude: 0.0, latitude: 0.0, height: 100.0, crs: 'wgs-84-3d'}), point({longitude: 1.0, latitude: 0.0, height: 100.0, crs: 'wgs-84-3d'}))`)
	if got := col(res, 0); len(got) != 1 || math.Abs(got[0].(float64)-111321.28848240312) > 1e-6 {
		t.Fatalf("point.distance WGS84 3D = %v", got)
	}
	res = run(t, g, `RETURN point.distance(point({x: 0.0, y: 0.0, crs: 'cartesian'}), point({longitude: 0.0, latitude: 0.0, crs: 'wgs-84'}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("point.distance CRS mismatch = %v", got)
	}
	res = run(t, g, `RETURN point.withinBBox(point({longitude: 180.0, latitude: 0.0}), point({longitude: 179.0, latitude: -1.0}), point({longitude: -179.0, latitude: 1.0}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("point.withinBBox dateline = %v", got)
	}
	res = run(t, g, `RETURN point.withinBBox(null, point({x: 0.0, y: 0.0}), point({x: 1.0, y: 1.0})), point.withinBBox(point({x: 0.5, y: 0.5}), point({x: 0.0, y: 0.0, z: 0.0, crs: 'cartesian-3d'}), point({x: 1.0, y: 1.0, z: 1.0, crs: 'cartesian-3d'}))`)
	if got, want := col(res, 0), []any{nil}; !reflect.DeepEqual(got, want) {
		t.Fatalf("point.withinBBox null or CRS mismatch = %v", got)
	}
	if got, want := col(res, 1), []any{nil}; !reflect.DeepEqual(got, want) {
		t.Fatalf("point.withinBBox dimensions mismatch = %v", got)
	}
}

func TestFormatAndConversions(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `CYPHER 25 RETURN format(date('1986-11-18'), 'yyyy-MM-dd')`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1986-11-18"}) {
		t.Fatalf("format: %v", got)
	}
	// float->integer list conversion.
	res = run(t, g, `RETURN tointegerlist([1.5, 2.0])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1), int64(2)}}) {
		t.Fatalf("toIntegerList float: %v", got)
	}
	// boolean list conversions.
	res = run(t, g, `RETURN tobooleanlist([true, "false"])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{true, false}}) {
		t.Fatalf("toBooleanList: %v", got)
	}
	res = run(t, g, `RETURN tofloatlist([1, 2.5])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{float64(1), float64(2.5)}}) {
		t.Fatalf("toFloatList: %v", got)
	}
}

func TestListConversionsPreserveNullAndNullOutInvalidValues(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN
		toIntegerList(["12", null, "not-an-integer", [1]]),
		toFloatList(["2.5", null, "not-a-float", [1]]),
		toBooleanList([true, null, "not-a-boolean", [1], 2])`)
	want := [][]any{{
		[]any{int64(12), nil, nil, nil},
		[]any{float64(2.5), nil, nil, nil},
		[]any{true, nil, nil, nil, true},
	}}
	if !reflect.DeepEqual(res.Rows, want) {
		t.Fatalf("list conversions = %#v; want %#v", res.Rows, want)
	}
}
