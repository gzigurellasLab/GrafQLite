package cypher

import (
	"reflect"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestTypePredicateRuntimeTypeMatrix(t *testing.T) {
	instant := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	node := &graph.Node{}
	relationship := &graph.Relationship{}
	floatVector := graph.NewVector("FLOAT64", []any{float64(1), float32(2)})
	integerVector := graph.NewVector("INTEGER16", []any{int64(1)})
	propertyCases := []struct {
		name  string
		value any
		typ   string
		want  bool
	}{
		{"nothing rejects null", nil, "NOTHING", false},
		{"nullable scalar accepts null", nil, "INTEGER", true},
		{"non-null scalar rejects null", nil, "INTEGER NOT NULL", false},
		{"boolean", true, "BOOL", true},
		{"UUID", UUIDValue{}, "UUID", true},
		{"homogeneous integer property list", []any{int64(1), int64(2)}, "PROPERTY VALUE", true},
		{"homogeneous numeric property list", []any{int64(1), float64(2)}, "PROPERTY VALUE", true},
		{"empty property list", []any{}, "PROPERTY VALUE", true},
		{"heterogeneous property list", []any{int64(1), "two"}, "PROPERTY VALUE", false},
		{"property list with null", []any{int64(1), nil}, "PROPERTY VALUE", false},
		{"nested property list", []any{[]any{int64(1)}}, "PROPERTY VALUE", false},
		{"vector in property list", []any{graph.NewVector("FLOAT32", []any{float32(1)})}, "PROPERTY VALUE", false},
		{"vector property value", graph.NewVector("FLOAT32", []any{float32(1)}), "PROPERTY VALUE", true},
		{"property value rejects map", map[string]any{}, "PROPERTY VALUE", false},
		{"nested list values", []any{int64(1), nil, int64(2)}, "LIST<INTEGER>", true},
		{"nested list null rejection", []any{int64(1), nil}, "LIST<INTEGER NOT NULL>", false},
		{"nested list bang null rejection", []any{int64(1), nil}, "LIST<INTEGER!>", false},
		{"nested list type rejection", []any{int64(1), "x"}, "LIST<INTEGER>", false},
		{"nested non-null list rejection", []any{[]any{int64(1)}, nil}, "LIST<LIST<INTEGER!>!>", false},
		{"nested item bang null rejection", []any{[]any{nil}}, "LIST<LIST<INTEGER!>!>", false},
		{"node aliases", node, "ANY NODE", true},
		{"vertex alias", node, "VERTEX", true},
		{"edge aliases", relationship, "ANY EDGE", true},
		{"date", DateValue{t: instant}, "DATE", true},
		{"local datetime", LocalDateTimeValue{t: instant}, "TIMESTAMP WITHOUT TIME ZONE", true},
		{"zoned datetime", DateTimeValue{t: instant}, "DATETIME", true},
		{"local time", LocalTimeValue{t: instant}, "TIME WITHOUT TIMEZONE", true},
		{"zoned time", TimeValue{t: instant}, "TIME WITH TIME ZONE", true},
		{"duration", DurationValue{}, "DURATION", true},
		{"point", PointValue{}, "POINT", true},
		{"map mismatch", map[string]any{}, "PATH", false},
		{"unknown runtime value", struct{}{}, "ANY", true},
		{"closed union", "x", "INTEGER | STRING", true},
		{"closed union miss", true, "INTEGER | STRING", false},
		{"typed float vector", floatVector, "VECTOR<FLOAT64>(2)", true},
		{"typed vector mixed float coordinates", floatVector, "VECTOR<FLOAT64>(2)", true},
		{"typed integer vector", integerVector, "VECTOR(1, INTEGER16)", true},
		{"vector coordinate mismatch", integerVector, "VECTOR<FLOAT64>", false},
		{"vector dimension mismatch", integerVector, "VECTOR<INTEGER16>(2)", false},
		{"ordinary list is not a vector", []any{float64(1)}, "VECTOR", false},
	}
	for _, test := range propertyCases {
		t.Run(test.name, func(t *testing.T) {
			if got := matchesCypherType(test.value, test.typ); got != test.want {
				t.Fatalf("matchesCypherType(%T, %q) = %v, want %v", test.value, test.typ, got, test.want)
			}
		})
	}
}

func TestCypherTypePredicateBangNullabilityAppliesToListItems(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN
		[1, null] IS :: LIST<INTEGER!>,
		[1, null] IS :: LIST<INTEGER NOT NULL>,
		[1, 2] IS :: LIST<INTEGER!>,
		[[1], null] IS :: LIST<LIST<INTEGER!>!>`))
	if err != nil {
		t.Fatal(err)
	}
	want := [][]any{{false, false, true, false}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("bang nullability list predicates = %#v, want %#v", result.Rows, want)
	}
}

func TestCypherTypePredicateAcceptsTypedGoParameterLists(t *testing.T) {
	tests := []struct {
		name  string
		value any
		typ   string
		want  bool
	}{
		{name: "int slice", value: []int{1, 2}, typ: "LIST<INTEGER NOT NULL>", want: true},
		{name: "int64 slice", value: []int64{1, 2}, typ: "LIST<INTEGER NOT NULL>", want: true},
		{name: "float32 slice", value: []float32{1, 2}, typ: "LIST<FLOAT NOT NULL>", want: true},
		{name: "float64 slice", value: []float64{1, 2}, typ: "LIST<FLOAT NOT NULL>", want: true},
		{name: "string slice", value: []string{"a", "b"}, typ: "LIST<STRING NOT NULL>", want: true},
		{name: "nested typed slices", value: [][]int{{1}, {2}}, typ: "LIST<LIST<INTEGER NOT NULL> NOT NULL>", want: true},
		{name: "empty typed slice", value: []int64{}, typ: "LIST<NOTHING NOT NULL>", want: true},
		{name: "byte array is not a list", value: []byte{1, 2}, typ: "LIST<INTEGER>", want: false},
		{name: "heterogeneous interface slice", value: []any{int64(1), "two"}, typ: "LIST<INTEGER>", want: false},
		{name: "scalar is not a list", value: int64(1), typ: "LIST<INTEGER>", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			query := mustParse(t, `CYPHER 25 RETURN $value IS :: `+test.typ)
			result, err := ExecParams(graph.New(), query, Params{"value": test.value})
			if err != nil {
				t.Fatal(err)
			}
			if got := result.Rows[0][0]; got != test.want {
				t.Fatalf("type predicate on %#v = %#v, want %t", test.value, got, test.want)
			}
		})
	}
}

func TestCypherTypePredicateAcceptsGoIntegerWidths(t *testing.T) {
	for _, test := range []struct {
		name  string
		value any
		want  bool
	}{
		{name: "int", value: int(1), want: true},
		{name: "int8", value: int8(1), want: true},
		{name: "int16", value: int16(1), want: true},
		{name: "int32", value: int32(1), want: true},
		{name: "int64", value: int64(1), want: true},
		{name: "uint", value: uint(1), want: true},
		{name: "uint8", value: uint8(1), want: true},
		{name: "uint16", value: uint16(1), want: true},
		{name: "uint32", value: uint32(1), want: true},
		{name: "uint64", value: uint64(1), want: true},
		{name: "uint64 above Cypher integer range", value: ^uint64(0), want: false},
		{name: "float is not integer", value: float64(1), want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := ExecParams(graph.New(), mustParse(t, `RETURN $value IS :: INTEGER`), Params{"value": test.value})
			if err != nil {
				t.Fatal(err)
			}
			if got := result.Rows[0][0]; got != test.want {
				t.Fatalf("INTEGER predicate for %T(%v) = %#v, want %t", test.value, test.value, got, test.want)
			}
		})
	}
}

func TestTypePredicateNormalizationAndValidationMatrix(t *testing.T) {
	for source, want := range map[string]string{
		" BOOL ":                        "BOOLEAN",
		"SIGNED   INTEGER":              "INTEGER",
		"VARCHAR":                       "STRING",
		"ANY VALUE":                     "ANY",
		"ANY PROPERTY VALUE":            "PROPERTY VALUE",
		"ANY<INTEGER | STRING>":         "INTEGER | STRING",
		"INTEGER ARRAY":                 "LIST<INTEGER>",
		"STRING LIST":                   "LIST<STRING>",
		"ARRAY<INTEGER NOT NULL>":       "LIST<INTEGER NOT NULL>",
		"TIMESTAMP WITH TIME ZONE":      "ZONED DATETIME",
		"TIME WITHOUT TIME ZONE":        "LOCAL TIME",
		"ANY<VARCHAR | SIGNED INTEGER>": "STRING | INTEGER",
	} {
		if got := normalizeCypherPredicateType(source); got != want {
			t.Errorf("normalizeCypherPredicateType(%q) = %q, want %q", source, got, want)
		}
	}
	for _, source := range []string{
		"", "LIST<>", "VECTOR<STRING>", "VECTOR<FLOAT32>(1,2)", "VECTOR<FLOAT32>(x)",
		"VECTOR(0)", "VECTOR(4097)", "VECTOR(2, STRING)", "INTEGER NOT NULL | FLOAT",
		"INTEGER | FLOAT NOT NULL", "UNKNOWN", "LIST<UNKNOWN>", "VECTOR<FLOAT32> nonsense",
	} {
		if err := validateCypherPredicateType(source); err == nil {
			t.Errorf("validateCypherPredicateType(%q) unexpectedly succeeded", source)
		}
	}
	for _, source := range []string{
		"ANY", "NOTHING", "NULL", "PROPERTY VALUE", "BOOLEAN", "UUID", "NODE", "VERTEX",
		"ANY VERTEX", "EDGE", "ANY EDGE", "RELATIONSHIP", "PATH", "LIST<INTEGER>",
		"VECTOR", "VECTOR<FLOAT32>", "VECTOR<INTEGER16>(4096)", "VECTOR(1, FLOAT64)",
		"INTEGER | FLOAT", "ANY<STRING | UUID>",
	} {
		if err := validateCypherPredicateType(source); err != nil {
			t.Errorf("validateCypherPredicateType(%q): %v", source, err)
		}
	}
}

func TestVectorTypePredicateMalformedAndLegacyValues(t *testing.T) {
	floatList := graph.Float32List{1, 2}
	float32Vector := graph.NewVector("FLOAT32", []any{float32(1)})
	integerVector := graph.NewVector("INTEGER8", []any{int64(1)})
	tests := []struct {
		name  string
		value any
		typ   string
		want  bool
	}{
		{"empty legacy vector", graph.Float32List{}, "VECTOR", false},
		{"legacy float32 dimension", floatList, "VECTOR<FLOAT32>(2)", true},
		{"legacy vector coordinate mismatch", floatList, "VECTOR<FLOAT64>", false},
		{"untyped vector", graph.NewVector("", []any{float64(1)}), "VECTOR", true},
		{"unterminated coordinate type", float32Vector, "VECTOR<FLOAT32", false},
		{"invalid typed-vector suffix", float32Vector, "VECTOR<FLOAT32>junk", false},
		{"invalid typed-vector dimension", float32Vector, "VECTOR<FLOAT32>(x)", false},
		{"zero typed-vector dimension", float32Vector, "VECTOR<FLOAT32>(0)", false},
		{"invalid untyped-vector dimension", float32Vector, "VECTOR(x)", false},
		{"too many untyped-vector fields", float32Vector, "VECTOR(1,FLOAT32,EXTRA)", false},
		{"bad untyped-vector dimension", float32Vector, "VECTOR(0)", false},
		{"bad untyped-vector coordinate", float32Vector, "VECTOR(1,BOOLEAN)", false},
		{"integer vector coordinate mismatch", integerVector, "VECTOR<INTEGER8>", true},
		{"integer vector bad runtime coordinate", graph.NewVector("INTEGER8", []any{float64(1)}), "VECTOR<INTEGER8>", false},
		{"float vector bad runtime coordinate", graph.NewVector("FLOAT32", []any{"1"}), "VECTOR<FLOAT32>", false},
		{"unsupported vector coordinate", graph.NewVector("BOOLEAN", []any{true}), "VECTOR<BOOLEAN>", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := matchesCypherVectorType(test.value, test.typ); got != test.want {
				t.Fatalf("matchesCypherVectorType(%T, %q) = %v, want %v", test.value, test.typ, got, test.want)
			}
		})
	}
}
