package grafqlite_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func rowOf(t *testing.T, database *grafqlite.DB, query string, params grafqlite.Params) []any {
	t.Helper()
	result, err := database.QueryParams(query, params)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if len(result.Rows) != 1 {
		t.Fatalf("%s: %d rows", query, len(result.Rows))
	}
	return result.Rows[0]
}

func TestValuesHaveTheirTypes(t *testing.T) {
	database := open(t)
	row := rowOf(t, database, `CREATE p = (a:A:B {k: 1, on: date('2024-02-03')})-[r:R {w: 2.5}]->(b) RETURN a, r, p, [a, 1], {x: r}`, nil)
	a := grafqlite.Node{ID: 0, Labels: []string{"A", "B"}, Properties: map[string]any{"k": int64(1), "on": grafqlite.DateOf(2024, 2, 3)}}
	b := grafqlite.Node{ID: 1, Labels: []string{}, Properties: map[string]any{}}
	r := grafqlite.Relationship{ID: 0, Type: "R", StartID: 0, EndID: 1, Properties: map[string]any{"w": 2.5}}
	want := []any{a, r, grafqlite.Path{Nodes: []grafqlite.Node{a, b}, Relationships: []grafqlite.Relationship{r}}, []any{a, int64(1)}, map[string]any{"x": r}}
	if !reflect.DeepEqual(row, want) {
		t.Errorf("entities:\n%#v\n%#v", row, want)
	}
	text, err := json.Marshal(row[2])
	if want := `[{"id":0,"labels":["A","B"],"properties":{"k":1,"on":"2024-02-03"}},{"id":0,"type":"R","start":0,"end":1,"properties":{"w":2.5}},{"id":1,"labels":[],"properties":{}}]`; err != nil || string(text) != want {
		t.Errorf("JSON of a path: %s %v", text, err)
	}
}

func TestValuesAsParametersAndResults(t *testing.T) {
	database := open(t)
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Skip(err)
	}
	clock := time.Date(2024, 2, 3, 10, 20, 30, 400, time.FixedZone("", 3600))
	for _, test := range []struct {
		value     any
		kind, str string
		want      any // nil: the value itself
	}{
		{grafqlite.DateOf(2024, 2, 3), "DATE NOT NULL", "2024-02-03", nil},
		{grafqlite.Time(clock), "ZONED TIME NOT NULL", "10:20:30.0000004+01:00", nil},
		{grafqlite.LocalTime(clock), "LOCAL TIME NOT NULL", "10:20:30.0000004", nil},
		{grafqlite.LocalDateTime(clock), "LOCAL DATETIME NOT NULL", "2024-02-03T10:20:30.0000004", nil},
		{time.Date(2024, 2, 3, 10, 0, 0, 0, time.UTC), "ZONED DATETIME NOT NULL", "2024-02-03T10:00:00Z", nil},
		{time.Date(2024, 2, 3, 10, 0, 0, 0, rome), "ZONED DATETIME NOT NULL", "2024-02-03T10:00:00+01:00[Europe/Rome]", nil},
		{grafqlite.Duration{Months: 14, Days: 3, Seconds: 5, Nanos: 6}, "DURATION NOT NULL", "P1Y2M3DT5.000000006S", nil},
		{90 * time.Second, "DURATION NOT NULL", "PT1M30S", grafqlite.Duration{Seconds: 90}},
		{grafqlite.Point{SRID: 7203, Coordinates: []float64{1, 2}}, "POINT NOT NULL", "point({x: 1.0, y: 2.0, crs: 'cartesian'})", nil},
		{grafqlite.Point{SRID: 4979, Coordinates: []float64{1, 2, 3}}, "POINT NOT NULL", "point({x: 1.0, y: 2.0, z: 3.0, crs: 'wgs-84-3d'})", nil},
		{7, "INTEGER NOT NULL", "7", int64(7)},
		{uint8(7), "INTEGER NOT NULL", "7", int64(7)},
		{float32(0.5), "FLOAT NOT NULL", "0.5", 0.5},
		{"a", "STRING NOT NULL", "a", nil},
		{true, "BOOLEAN NOT NULL", "true", nil},
		{[]int{1, 2}, "LIST<INTEGER NOT NULL> NOT NULL", "", []any{int64(1), int64(2)}},
		{[]byte{1, 255}, "LIST<INTEGER NOT NULL> NOT NULL", "", nil},
		{[]string{"a"}, "LIST<STRING NOT NULL> NOT NULL", "", []any{"a"}},
		{map[string]int{"a": 1}, "MAP NOT NULL", "", map[string]any{"a": int64(1)}},
		{(*int)(nil), "NULL", "", nil},
	} {
		row := rowOf(t, database, "RETURN $v AS v, valueType($v) AS kind", grafqlite.Params{"v": test.value})
		want := test.want
		if want == nil && test.kind != "NULL" {
			want = test.value
		}
		if test.str != "" {
			if text := rowOf(t, database, "RETURN toString($v)", grafqlite.Params{"v": test.value})[0]; text != test.str {
				t.Errorf("%T: text %q, want %q", test.value, text, test.str)
			}
		}
		if row[1] != test.kind {
			t.Errorf("%T: type %v, want %v", test.value, row[1], test.kind)
		}
		got := row[0]
		if when, ok := want.(time.Time); ok {
			if other, ok := got.(time.Time); !ok || !when.Equal(other) || when.Location().String() != other.Location().String() {
				t.Errorf("%T: %#v, want %v", test.value, got, when)
			}
			continue
		}
		if text, ok := want.(interface{ String() string }); ok { // values with a clock differ in the date that they ignore
			if reflect.TypeOf(got) != reflect.TypeOf(want) || got.(interface{ String() string }).String() != text.String() {
				t.Errorf("%T: %v, want %v", test.value, got, want)
			}
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%T: %#v, want %#v", test.value, got, want)
		}
	}
	for _, value := range []any{struct{}{}, make(chan int), ^uint64(0), map[int]int{1: 1}, grafqlite.Node{}} {
		if _, err := database.QueryParams("RETURN $v", grafqlite.Params{"v": value}); err == nil {
			t.Errorf("%T is accepted as a parameter", value)
		}
	}
}

func TestVectorValues(t *testing.T) {
	database := open(t)
	got := rowOf(t, database, "CYPHER 25 RETURN vector([1, 2], 2, FLOAT32)", nil)[0]
	want := grafqlite.Vector{Type: "FLOAT32", Coordinates: []float64{1, 2}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%#v", got)
	}
	if kind := rowOf(t, database, "CYPHER 25 RETURN valueType($v)", grafqlite.Params{"v": want})[0]; kind != "VECTOR<FLOAT32 NOT NULL>(2) NOT NULL" {
		t.Errorf("type %v", kind)
	}
}

func TestUserFunctionsGetAndReturnTypedValues(t *testing.T) {
	database := open(t)
	if err := grafqlite.RegisterUserFunction(grafqlite.UserFunction{Name: "public.nextDay", MinArgs: 1, MaxArgs: 1}, func(args []any) (any, error) {
		return grafqlite.Date(time.Time(args[0].(grafqlite.Date)).AddDate(0, 0, 1)), nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { grafqlite.UnregisterUserFunction("public.nextDay") })
	if got := rowOf(t, database, "RETURN public.nextDay(date('2024-02-29')).day", nil)[0]; got != int64(1) {
		t.Errorf("%#v", got)
	}
}
