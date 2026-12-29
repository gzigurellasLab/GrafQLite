package cypher

import (
	"reflect"
	"testing"
)

func TestNewNumericFunctions(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN acos(1)`, float64(0)},
		{`RETURN asin(0)`, float64(0)},
		{`RETURN atan(0)`, float64(0)},
		{`CYPHER 25 RETURN cosh(0)`, float64(1)},
		{`CYPHER 25 RETURN sinh(0)`, float64(0)},
		{`CYPHER 25 RETURN tanh(0)`, float64(0)},
		{`CYPHER 25 RETURN ln(e())`, float64(1)},
		{`RETURN haversin(0)`, float64(0)},
		{`RETURN isnan(5)`, false},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
	res := run(t, g, `RETURN atan2(1,1)`)
	if v := res.Rows[0][0].(float64); v < 0.78 || v > 0.79 {
		t.Fatalf("atan2: %v", v)
	}
	// cot/coth of nonzero angles are finite.
	res = run(t, g, `CYPHER 25 RETURN cot(pi()/4), coth(1)`)
	if v := res.Rows[0][0].(float64); v < 0.9 || v > 1.1 {
		t.Fatalf("cot(pi/4): %v", v)
	}
}

func TestNewNumericFunctionErrors(t *testing.T) {
	g := fixture(t)
	for _, src := range []string{
		`RETURN isnan()`, `RETURN isnan(1,2)`,
		`RETURN btrim()`, `RETURN btrim(5)`, `RETURN btrim("a", 5)`,
		`RETURN stringindexof()`, `RETURN stringindexof(1,2)`,
		`RETURN stringjoin("a","-")`, `RETURN stringjoin([1], 5)`,
		`RETURN stringregexreplace("a","[", "x")`,
	} {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestNewStringAndListFunctions(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN btrim("  hi  ")`, "hi"},
		{`RETURN btrim("xxhixx", "x")`, "hi"},
		{`RETURN upper("abc")`, "ABC"},
		{`RETURN lower("ABC")`, "abc"},
		{`RETURN stringindexof("hello", "llo")`, int64(3)},
		{`RETURN stringjoin(["a","b"], ",")`, "a,b"},
		{`RETURN stringregexreplace("a1b2", "\\d", "-")`, "a-b-"},
		{`RETURN celldistinct([1,1,2,2,3])`, []any{int64(1), int64(2), int64(3)}},
		{`RETURN collflatten([[1,2],[3,4]])`, []any{int64(1), int64(2), int64(3), int64(4)}},
		{`RETURN collindexof([10,20,30], 30)`, int64(3)},
		{`RETURN collinsert([1,3], 1, 2)`, []any{int64(1), int64(2), int64(3)}},
		{`RETURN collremove([1,2,3], 0)`, []any{int64(2), int64(3)}},
		{`RETURN collsort([3,1,2])`, []any{int64(1), int64(2), int64(3)}},
		{`RETURN collmax([1,5,3])`, int64(5)},
		{`RETURN collmin([4,2,9])`, int64(2)},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestNewStringAndListErrors(t *testing.T) {
	g := fixture(t)
	for _, src := range []string{
		`RETURN celldistinct(5)`, `RETURN collflatten(5)`,
		`RETURN collindexof(5, 1)`, `RETURN collinsert(5, 1, 2)`,
		`RETURN collremove(5, 1)`, `RETURN collsort(5)`, `RETURN collmax(5)`, `RETURN collmin(5)`,
		`RETURN nullif()`, `RETURN nullif(1)`,
		`RETURN elementid(5)`, `RETURN endnode(5)`, `RETURN startnode(5)`,
		`RETURN valuetype()`, `RETURN valuetype(1,2)`,
		`RETURN distance(point({x:1,y:1}), 5)`,
		`RETURN withinbbox(5, point({x:0,y:0}), point({x:1,y:1}))`,
		`RETURN durationbetween(5, 5)`,
		`RETURN tobooleanlist(5)`, `RETURN tofloatlist("x")`,
	} {
		if err := runErr(t, g, src); err == nil {
			t.Fatalf("expected error for %q", src)
		}
	}
}

func TestNewScalarFunctions(t *testing.T) {
	g := fixture(t)
	// nullif.
	res := run(t, g, `RETURN nullif(1,1), nullif(1,2)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("nullif eq: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("nullif neq: %v", got)
	}
	// valueType.
	for _, tc := range []struct{ q, want string }{
		{`RETURN valuetype(42)`, "INTEGER NOT NULL"},
		{`RETURN valuetype(1.5)`, "FLOAT NOT NULL"},
		{`RETURN valuetype("x")`, "STRING NOT NULL"},
		{`RETURN valuetype(true)`, "BOOLEAN NOT NULL"},
		{`RETURN valuetype(null)`, "NULL"},
		{`RETURN valuetype([1])`, "LIST<INTEGER NOT NULL> NOT NULL"},
		{`RETURN valuetype({a:1})`, "MAP NOT NULL"},
		{`RETURN valuetype(date("2020-01-01"))`, "DATE NOT NULL"},
		{`RETURN valuetype(datetime("2020-01-01T00:00:00Z"))`, "ZONED DATETIME NOT NULL"},
		{`RETURN valuetype(time("10:00:00"))`, "ZONED TIME NOT NULL"},
		{`RETURN valuetype(duration("P1D"))`, "DURATION NOT NULL"},
		{`RETURN valuetype(point({x:1,y:1}))`, "POINT NOT NULL"},
	} {
		res := run(t, g, tc.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{tc.want}) {
			t.Fatalf("%q: %v", tc.q, got)
		}
	}
	// node/relationship/path types.
	for _, q := range []string{
		`MATCH (n) RETURN valuetype(n) LIMIT 1`,
		`MATCH ()-[r]->() RETURN valuetype(r) LIMIT 1`,
		`MATCH p=()-->() RETURN valuetype(p) LIMIT 1`,
	} {
		res := run(t, g, q)
		if len(res.Rows) == 0 {
			t.Fatalf("valuetype %q: no rows", q)
		}
	}
	// elementId / startNode / endNode.
	res = run(t, g, `MATCH ()-[r]->() RETURN elementid(r), endnode(r).name, startnode(r).name LIMIT 1`)
	if len(res.Rows) != 1 {
		t.Fatalf("element funcs: %v", res.Rows)
	}
	// list conversions.
	res = run(t, g, `RETURN tointegerlist(["1","2"]), tostringlist([1,2])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1), int64(2)}}) {
		t.Fatalf("toIntegerList: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{[]any{"1", "2"}}) {
		t.Fatalf("toStringList: %v", got)
	}
}

func TestNewAggregates(t *testing.T) {
	g := fixture(t)
	// stdevp (population) of [30,25,35] mean 30: sqrt((0+25+25)/3)=4.08
	res := run(t, g, `MATCH (n:Person) RETURN stdevp(n.age)`)
	v := res.Rows[0][0].(float64)
	if v < 3.4 || v > 3.6 {
		t.Fatalf("stdevp: %v", v)
	}
	// percentilecont median.
	res = run(t, g, `MATCH (n:Person) RETURN percentilecont(n.age, 0.5), percentiledisc(n.age, 0.5)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{float64(30)}) {
		t.Fatalf("percentilecont: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(30)}) {
		t.Fatalf("percentiledisc: %v", got)
	}
	// Invalid percentile range errors.
	if err := runErr(t, g, `MATCH (n) RETURN percentilecont(n.age, 2.0)`); err == nil {
		t.Fatal("expected percentile range error")
	}
	// collectlist alias works via the aggregation path.
	res = run(t, g, `MATCH (n:Person) RETURN collectlist(n.age)`)
	got := res.Rows[0][0].([]any)
	if len(got) != 4 {
		t.Fatalf("collectlist: %v", got)
	}
}

func TestOrderByNullLastAndMixedTypes(t *testing.T) {
	g := fixture(t)
	// nulls sort last in ORDER BY.
	res := run(t, g, `UNWIND [3, null, 1] AS x RETURN x ORDER BY x`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1), int64(3), nil}) {
		t.Fatalf("nulls last: %v", got)
	}
	// mixed types order by group (text before number), null last.
	res = run(t, g, `UNWIND ["a", 1, null, "b"] AS v RETURN v ORDER BY v`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"a", "b", int64(1), nil}) {
		t.Fatalf("mixed order: %v", got)
	}
}
