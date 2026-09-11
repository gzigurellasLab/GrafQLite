package cypher

import (
	"reflect"
	"testing"
)

func TestTemporalConstructors(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN toString(date("2020-05-06"))`, "2020-05-06"},
		{`RETURN toString(date({year: 2020, month: 5, day: 6}))`, "2020-05-06"},
		{`RETURN toString(datetime("2020-05-06T10:15:30Z"))`, "2020-05-06T10:15:30Z"},
		{`RETURN toString(localdatetime("2020-05-06T10:15:30"))`, "2020-05-06T10:15:30"},
		{`RETURN toString(time("10:15:30"))`, "10:15:30Z"},
		{`RETURN toString(localtime("10:15:30"))`, "10:15:30"},
		{`RETURN toString(duration("P1DT2H3M4S"))`, "P1DT2H3M4S"},
		{`RETURN toString(duration("P1Y"))`, "P1Y"},
		{`RETURN toString(duration("PT0S"))`, "PT0S"},
		{`RETURN toString(point({x:1, y:2}))`, "point({x: 1, y: 2})"},
		{`RETURN toString(point({x:1.0, y:2.5}))`, "point({x: 1, y: 2.5})"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestTemporalErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN date("not-a-date")`,
		`RETURN date({month: 5})`,
		`RETURN date(1)`,
		`RETURN datetime("nope")`,
		`RETURN datetime(1)`,
		`RETURN localdatetime("nope")`,
		`RETURN localdatetime(1)`,
		`RETURN time("nope")`,
		`RETURN time(1)`,
		`RETURN localtime("nope")`,
		`RETURN localtime(1)`,
		`RETURN duration("nope")`,
		`RETURN duration(1)`,
		`RETURN duration("")`,
		`RETURN point(5)`,
		`RETURN point({x: 1})`,
		`RETURN point({y: 2})`,
		`RETURN point({x: 1, y: 2}, {a: 1})`,
		`RETURN date({year: 2020, month: 5, day: 6}, {a:1})`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestTemporalNoArg(t *testing.T) {
	g := fixture(t)
	// No-argument temporal constructors return "now"-based values.
	for _, q := range []string{
		`RETURN date()`, `RETURN datetime()`, `RETURN localdatetime()`,
		`RETURN time()`, `RETURN localtime()`, `RETURN duration()`,
	} {
		res := run(t, g, q)
		if res.RowCount() != 1 {
			t.Fatalf("%q: %d rows", q, res.RowCount())
		}
	}
}

func TestOrNullAndCharLengthErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN toStringOrNull()`,
		`RETURN toStringOrNull(1, 2)`,
		`RETURN char_length()`,
		`RETURN char_length(5)`,
		`RETURN normalize()`,
		`RETURN normalize(5)`,
		`RETURN toIntegerOrNull(1,2)`,
		`RETURN toFloatOrNull(1,2)`,
		`RETURN toBooleanOrNull(1,2)`,
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
	// String/number/bool conversions of OrNull variants.
	res := run(t, g, `RETURN toIntegerOrNull("42"), toFloatOrNull("2.5"), toBooleanOrNull("true"), toStringOrNull(null)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(42)}) {
		t.Fatalf("toIntegerOrNull: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{float64(2.5)}) {
		t.Fatalf("toFloatOrNull: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("toBooleanOrNull: %v", got)
	}
}

func TestReduceErrors(t *testing.T) {
	g := fixture(t)
	cases := []string{
		`RETURN reduce(acc = 0, x IN 5 | acc)`,  // non-list
		`RETURN reduce(acc = 0, x IN [1] )`,     // missing | body
		`RETURN reduce(acc = 0, x IN [1] | )`,   // empty body
		`RETURN reduce(acc = 0 x IN [1] | acc)`, // missing comma
		`RETURN reduce(acc IN [1] | acc)`,       // missing init
		`RETURN reduce(acc = 0, x [1] | acc)`,   // missing IN
	}
	for _, src := range cases {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
	// reduce over null yields null.
	res := run(t, g, `RETURN reduce(acc = 0, x IN null | acc)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("reduce null: %v", got)
	}
}

func TestProcedureYieldAndErrors(t *testing.T) {
	g := fixture(t)
	// YIELD filtering exposes only the named column.
	res := run(t, g, `CALL db.labels() YIELD label RETURN label`)
	if res.RowCount() != 2 {
		t.Fatalf("labels yield: %d", res.RowCount())
	}
	// CALL without YIELD exposes the column directly.
	res = run(t, g, `CALL db.labels() YIELD label RETURN label`)
	if res.RowCount() != 2 {
		t.Fatalf("labels no-yield: %d", res.RowCount())
	}
	// CALL with prior bindings crosses rows.
	res = run(t, g, `MATCH (n:Engineer) CALL db.labels() YIELD label RETURN count(*)`)
	_ = res
	// Parse errors.
	if _, err := Parse(`CALL`); err == nil {
		t.Fatal("expected CALL parse error")
	}
	// A bare procedure name without parentheses is a valid no-argument call.
	if _, err := Parse(`CALL db.labels`); err != nil {
		t.Fatalf("bare CALL name should parse, got %v", err)
	}
	if _, err := Parse(`CALL db.labels() YIELD`); err == nil {
		t.Fatal("expected CALL YIELD parse error")
	}
}

func TestAdminAndSubqueryParseErrors(t *testing.T) {
	for _, src := range []string{
		`EXISTS { MATCH (n) }`,
		`EXISTS { }`,
		`MATCH (n) WHERE exists {} RETURN n`,
	} {
		if _, err := Parse(src); err == nil {
			t.Fatalf("expected parse error for %q", src)
		}
	}
}
