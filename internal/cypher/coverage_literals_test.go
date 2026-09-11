package cypher

import (
	"reflect"
	"strings"
	"testing"

	"graphdb/internal/graph"
)

func TestHexOctalLiterals(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN 0x1`, int64(1)},
		{`RETURN 0xff`, int64(255)},
		{`RETURN 0XAB`, int64(171)},
		{`RETURN -0x10`, int64(-16)},
		{`RETURN 0x7fffffffffffffff`, int64(0x7fffffffffffffff)},
		{`RETURN 0o17`, int64(15)},
		{`RETURN 0O7`, int64(7)},
		{`RETURN -0o10`, int64(-8)},
		{`RETURN 0o777`, int64(511)},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
	// Invalid hex/octal literals must error.
	for _, q := range []string{`RETURN 0x`, `RETURN 0o`, `RETURN 0xG`} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected literal error for %q", q)
		}
	}
}

func TestFloatLiteralVariants(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN .1`, 0.1},
		{`RETURN -.5`, -0.5},
		{`RETURN 1e3`, 1000.0},
		{`RETURN 1.5e-3`, 0.0015},
		{`RETURN .5e2`, 50.0},
		{`RETURN -0.0`, -0.0},
		{`RETURN 2E4`, 20000.0},
		{`RETURN 1.2E-2`, 0.012},
		{`RETURN 123.456`, 123.456},
		{`RETURN 0.5`, 0.5},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		got := col(res, 0)
		if len(got) != 1 || got[0] == nil {
			t.Fatalf("%q: no result", c.q)
		}
		f, ok := got[0].(float64)
		if !ok {
			t.Fatalf("%q: got %T want float64", c.q, got[0])
		}
		want, _ := c.want.(float64)
		if f != want {
			t.Fatalf("%q: got %v want %v", c.q, f, want)
		}
	}
}

func TestComparisonChain(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `MATCH (n:Person) WHERE 10 < n.age < 50 RETURN n.name ORDER BY n.name`)
	if got := col(res, 0); len(got) == 0 {
		t.Fatal("expected chained comparison results")
	}
	// Mixed-type chain yields null and filters rows (no error).
	res = run(t, g, `MATCH (n:Person) WHERE 1 < n.age < 'x' RETURN n`)
	_ = res
}

func TestNestedPathRender(t *testing.T) {
	g := fixture(t)
	// A list containing nodes and a collected list of nodes must render nested values as
	// maps, not pointers. "WITH n" makes n a grouping column so the list item is legal.
	res := run(t, g, `MATCH (n:Person)-[r]->(m) WITH n, collect(m) AS ms RETURN [n, ms]`)
	rows := res.Rows
	if len(rows) == 0 {
		t.Fatal("no rows")
	}
	// The outer is a list; its elements should be rendered (nodes as maps).
	switch rows[0][0].(type) {
	case []any:
	default:
		t.Fatalf("expected list, got %T", rows[0][0])
	}
}

func TestNamedPatternComp(t *testing.T) {
	g := fixture(t)
	// Named-path pattern comprehension: [p = (n)-->(m) | p].
	res := run(t, g, `MATCH (n:Person)-[r:KNOWS]->(m) RETURN [p = (n)-->(m) | p] AS list LIMIT 1`)
	if res.RowCount() != 1 {
		t.Fatalf("rows: %d", res.RowCount())
	}
	// ORDER BY over a pattern comprehension result.
	res = run(t, g, `MATCH (n:Person) RETURN [(n)-->(m) | m.name] AS xs ORDER BY size(xs) LIMIT 1`)
	if res.RowCount() != 1 {
		t.Fatalf("orderby rows: %d", res.RowCount())
	}
	// Pattern comp with WHERE and result.
	res = run(t, g, `MATCH (n:Person) RETURN [(n)-->(m) WHERE m.age > 20 | m] AS xs LIMIT 1`)
	if res.RowCount() != 1 {
		t.Fatalf("where rows: %d", res.RowCount())
	}
}

func TestSetMergeProps(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{}, map[string]any{"a": int64(1)})
	// += merges, overwriting and ignoring nulls.
	res := run(t, g, `MATCH (n) SET n += {a: 2, b: null, c: 3} RETURN n.a, n.b, n.c`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("a: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("b: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("c: %v", got)
	}
	// SET n += non-map errors.
	if err := runErr(t, g, `MATCH (n) SET n += 5`); err == nil {
		t.Fatal("expected error for += non-map")
	}
	// SET rel += merges.
	g2 := graph.New()
	fa, _ := g2.AddNode(nil, nil)
	ch, _ := g2.AddNode(nil, nil)
	rid, _ := g2.AddRel("T", fa, ch, map[string]any{"x": int64(1)})
	_ = rid
	res = run(t, g2, `MATCH ()-[r:T]->() SET r += {y: 5} RETURN r.x, r.y`)
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(5)}) {
		t.Fatalf("rel y: %v", got)
	}
}

func TestMergePathBinding(t *testing.T) {
	g := graph.New()
	// MERGE p = (a {num:1}) binds p to a single-node path (create branch).
	res := run(t, g, `MERGE p = (a {num: 1}) RETURN length(p), a.num`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Fatalf("merge path length: %v", got)
	}
	// MERGE p on an existing chain binds p (match branch).
	g2 := graph.New()
	fa, _ := g2.AddNode([]string{"A"}, map[string]any{"num": int64(1)})
	ch, _ := g2.AddNode([]string{"B"}, map[string]any{"num": int64(2)})
	g2.AddRel("R", fa, ch, nil)
	res = run(t, g2, `MERGE p = (a:A {num:1})-[r:R]->(b:B {num:2}) RETURN length(p)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("merge match path length: %v", got)
	}
}

func TestVarLengthRelAsList(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode([]string{"A"}, nil)
	b, _ := g.AddNode([]string{"B"}, nil)
	g.AddRel("R", a, b, nil)
	// r* binds to a list of relationships; last(r) works on it.
	res := run(t, g, `MATCH (a:A)-[r*1..1]->(b:B) RETURN size(r) AS n, type(last(r)) AS t`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("size(r): %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{"R"}) {
		t.Fatalf("type(last(r)): %v", got)
	}
	// r*0 matches zero-length (empty list).
	res = run(t, g, `MATCH (a:A)-[r*0..1]->(b) RETURN size(r) ORDER BY size(r) LIMIT 1`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(0)}) {
		t.Fatalf("r*0 size: %v", got)
	}
}

func TestOptionalMatchWhere(t *testing.T) {
	g := graph.New()
	s, _ := g.AddNode([]string{"Single"}, nil)
	a, _ := g.AddNode([]string{"A"}, map[string]any{"keep": true})
	g.AddRel("REL", s, a, nil)
	// OPTIONAL MATCH with WHERE: matches that satisfy are kept.
	res := run(t, g, `MATCH (n:Single) OPTIONAL MATCH (n)-[r]-(m) WHERE m:NonExistent RETURN r`)
	if res.RowCount() != 1 {
		t.Fatalf("expected 1 null row, got %d", res.RowCount())
	}
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("r: %v", got)
	}
	// Matches satisfying the WHERE are kept.
	res = run(t, g, `MATCH (n:Single) OPTIONAL MATCH (n)-[r]->(m) WHERE m:A RETURN m.A`)
	if res.RowCount() != 1 {
		t.Fatalf("expected 1 match row, got %d", res.RowCount())
	}
}

func TestTimezoneHandling(t *testing.T) {
	g := fixture(t)
	// time with +01:00 offset preserved.
	res := run(t, g, `RETURN toString(time({hour: 12, minute: 31, second: 14, timezone: '+01:00'}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"12:31:14+01:00"}) {
		t.Fatalf("time zone: %v", got)
	}
	// datetime with offset.
	res = run(t, g, `RETURN toString(datetime({year: 1984, month: 10, day: 11, hour: 12, minute: 31, timezone: '+02:00'}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1984-10-11T12:31+02:00"}) {
		t.Fatalf("datetime zone: %v", got)
	}
	// time with Z (UTC) and fraction round-trips through toString/time().
	res = run(t, g, `WITH time({hour: 12, minute: 31, second: 14, nanosecond: 645876123, timezone: '+01:00'}) AS d RETURN toString(d), time(toString(d)) = d`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"12:31:14.645876123+01:00"}) {
		t.Fatalf("tz roundtrip string: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("tz roundtrip bool: %v", got)
	}
	// A 12:31 time is 12:31 in +01:00, not shifted.
	res = run(t, g, `RETURN toString(time({hour: 12, minute: 31, timezone: '+01:00'})), time({hour: 12, minute: 31, timezone: '+01:00'}).hour`)
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(12)}) {
		t.Fatalf("hour in zone: %v", got)
	}
}

func TestInNullSemantics(t *testing.T) {
	g := fixture(t)
	// [null] IN [[null]] is null (nested null comparison).
	res := run(t, g, `RETURN [null] IN [[null]] AS r`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("[null] in [[null]]: %v", got)
	}
	// x IN [1,2] true.
	res = run(t, g, `RETURN 1 IN [1,2] AS r`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{true}) {
		t.Fatalf("1 in [1,2]: %v", got)
	}
	// null in list with null is null.
	res = run(t, g, `RETURN null IN [null] AS r`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null in [null]: %v", got)
	}
	// list equality with null element is null.
	res = run(t, g, `RETURN [1,null] = [1,null] AS r`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("[1,null]=[1,null]: %v", got)
	}
}

func TestMergeUndirectedOutgoing(t *testing.T) {
	g := graph.New()
	// MERGE with an undirected rel defaults to outgoing.
	res := run(t, g, `CREATE (a {id: 2}), (b {id: 1}) MERGE (a)-[r:KNOWS]-(b) RETURN startNode(r).id AS s, endNode(r).id AS e`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(2)}) {
		t.Fatalf("start: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("end: %v", got)
	}
}

func TestTemporalAccessors2(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN time({hour: 12, minute: 31, second: 14, nanosecond: 645876123, timezone: '+01:00'}).millisecond,
		time({hour: 12, timezone: '+01:00'}).microsecond,
		time({hour: 12, timezone: '+01:00'}).nanosecond,
		time({hour: 12, timezone: '+01:00'}).timezone,
		time({hour: 12, timezone: '+01:00'}).offset,
		time({hour: 12, timezone: '+01:00'}).offsetMinutes,
		time({hour: 12, timezone: '+01:00'}).offsetSeconds`)
	want := []any{int64(645), int64(0), int64(0), "+01:00", "+01:00", int64(60), int64(3600)}
	for i := range want {
		if !reflect.DeepEqual(res.Rows[0][i], want[i]) {
			t.Fatalf("accessor %d: got %v want %v", i, res.Rows[0][i], want[i])
		}
	}
}

func TestTemporalAccessorZones(t *testing.T) {
	g := fixture(t)
	// Negative offset and UTC offset branches.
	res := run(t, g, `RETURN time({hour: 12, timezone: '-05:00'}).offset, time({hour: 12, timezone: '-05:00'}).offsetMinutes, time({hour: 12, timezone: 'Z'}).offset`)
	want := []any{"-05:00", int64(-300), "+00:00"}
	for i := range want {
		if !reflect.DeepEqual(res.Rows[0][i], want[i]) {
			t.Fatalf("zone %d: got %v want %v", i, res.Rows[0][i], want[i])
		}
	}
}

func TestDurationInUnits(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want int64
	}{
		{`RETURN duration.inSeconds(duration({days: 1, hours: 1}))`, 90000},
		{`RETURN duration.inMinutes(duration({hours: 2}))`, 120},
		{`RETURN duration.inHours(duration({days: 1}))`, 24},
		{`RETURN duration.inDays(duration({hours: 48}))`, 2},
		{`RETURN duration.inMonths(duration({months: 12}))`, 12},
		{`RETURN duration.inYears(duration({years: 2}))`, 2},
		{`RETURN duration.inWeeks(duration({days: 14}))`, 2},
		{`RETURN duration.inQuarters(duration({months: 6}))`, 2},
		{`RETURN duration.inMilliseconds(duration({seconds: 1}))`, 1000},
		{`RETURN duration.inMicroseconds(duration({seconds: 1}))`, 1000000},
		{`RETURN duration.inNanoseconds(duration({seconds: 1}))`, 1000000000},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
	// Error cases.
	for _, q := range []string{
		`RETURN duration.inSeconds(5)`,
		`RETURN duration.inSeconds()`,
		`RETURN duration.inSeconds(duration({days: 1}), 2)`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
}

func TestDurationBetweenFraction(t *testing.T) {
	g := fixture(t)
	// Negative sub-second duration renders PT-0.001S.
	res := run(t, g, `RETURN toString(duration.between(localdatetime('2014-07-21T21:40:36.143'), localdatetime('2014-07-21T21:40:36.142')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"PT-0.001S"}) {
		t.Fatalf("negative fraction: %v", got)
	}
	// Positive whole-second duration.
	res = run(t, g, `RETURN toString(duration.between(datetime('2020-01-01T00:00:00Z'), datetime('2020-01-01T00:00:05Z')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"PT5S"}) {
		t.Fatalf("positive: %v", got)
	}
	// duration.inSeconds with two temporal values returns the duration.
	res = run(t, g, `RETURN toString(duration.inSeconds(localdatetime('2014-07-21T21:40:36.143'), localdatetime('2014-07-21T21:40:36.142')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"PT-0.001S"}) {
		t.Fatalf("inSeconds two-arg: %v", got)
	}
}

func TestTruncateOverridesAndUnits(t *testing.T) {
	g := fixture(t)
	// truncate with overrides map.
	res := run(t, g, `RETURN toString(date.truncate('year', date({year: 2017, month: 10, day: 11}), {day: 2}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2017-01-02"}) {
		t.Fatalf("truncate override: %v", got)
	}
	// Big units.
	res = run(t, g, `RETURN toString(date.truncate('millennium', date({year: 2017, month: 10, day: 11}))),
		toString(date.truncate('century', date({year: 1984, month: 10, day: 11}))),
		toString(date.truncate('decade', date({year: 1984, month: 10, day: 11})))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2000-01-01"}) {
		t.Fatalf("millennium: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{"1900-01-01"}) {
		t.Fatalf("century: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{"1980-01-01"}) {
		t.Fatalf("decade: %v", got)
	}
	// date.truncate of a datetime returns a date; datetime.truncate returns datetime.
	res = run(t, g, `RETURN toString(date.truncate('day', datetime('2020-01-15T10:30:45Z'))), toString(datetime.truncate('day', datetime('2020-01-15T10:30:45Z')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2020-01-15"}) {
		t.Fatalf("date.truncate datetime: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{"2020-01-15T00:00Z"}) {
		t.Fatalf("datetime.truncate datetime: %v", got)
	}
	// 3rd arg not a map errors.
	if err := runErr(t, g, `RETURN date.truncate('day', date('2020-01-01'), 5)`); err == nil {
		t.Fatal("expected error for non-map override")
	}
}

func TestDateComponentConstruction(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(date({year: 1984, week: 10, dayOfWeek: 3}))`, "1984-03-07"},
		{`RETURN toString(date({year: 1984, week: 10}))`, "1984-03-05"},
		{`RETURN toString(date({year: 1984}))`, "1984-01-01"},
		{`RETURN toString(date({year: 1984, ordinalDay: 202}))`, "1984-07-20"},
		{`RETURN toString(date({year: 1984, quarter: 3, dayOfQuarter: 45}))`, "1984-08-14"},
		{`RETURN toString(date({year: 1984, quarter: 3}))`, "1984-07-01"},
		{`RETURN toString(date({year: 1984, month: 10}))`, "1984-10-01"},
		{`RETURN toString(date({date: date('1816-12-30'), week: 2, dayOfWeek: 3}))`, "1817-01-08"},
		{`RETURN toString(date({date: date('1816-12-31'), week: 2}))`, "1817-01-07"},
		{`RETURN toString(localdatetime({year: 1816, week: 52}))`, "1816-12-23T00:00"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
	// Errors.
	for _, q := range []string{
		`RETURN date({month: 5})`,
		`RETURN date({week: 3})`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
}

func TestFractionalSecondConstruction(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toString(localtime({hour: 12, minute: 31, second: 14, nanosecond: 789, millisecond: 123, microsecond: 456}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"12:31:14.123456789"}) {
		t.Fatalf("fractional: %v", got)
	}
}

func TestNamedTimezone(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toString(datetime({year: 1984, month: 10, day: 11, hour: 12, minute: 31, timezone: 'Europe/Stockholm'}))`)
	got := col(res, 0)
	if len(got) == 0 {
		t.Fatal("no result")
	}
	// The rendered value should include the zone offset and name.
	if s, ok := got[0].(string); !ok || !strings.Contains(s, "+") || !strings.Contains(s, "[Europe/Stockholm]") {
		t.Fatalf("named zone: %v", got[0])
	}
	// Fixed offset renders without a bracket name.
	res = run(t, g, `RETURN toString(datetime({year: 1984, hour: 12, timezone: '+02:00'}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1984-01-01T12:00+02:00"}) {
		t.Fatalf("fixed offset: %v", got)
	}
}

func TestDateRelativeMonthDay(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toString(date({date: date('2020-05-06'), month: 3, day: 15})), toString(date({date: date('2020-05-06'), day: 20}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2020-03-15"}) {
		t.Fatalf("relative month/day: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{"2020-05-20"}) {
		t.Fatalf("relative day: %v", got)
	}
}

func TestCalendarDuration(t *testing.T) {
	g := fixture(t)
	// Date-to-date durations use calendar units.
	res := run(t, g, `RETURN toString(duration.between(date('2017-05-06'), date('2018-01-13')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"P8M7D"}) {
		t.Fatalf("calendar months/days: %v", got)
	}
	// Multi-year difference.
	res = run(t, g, `RETURN toString(duration.between(date('1984-10-11'), date('2015-06-24')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"P30Y8M13D"}) {
		t.Fatalf("calendar years: %v", got)
	}
	// Clock borrow across midnight.
	res = run(t, g, `RETURN toString(duration.between(localdatetime('2017-05-06T23:00:00'), localdatetime('2017-05-07T01:30:00')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"PT2H30M"}) {
		t.Fatalf("clock borrow: %v", got)
	}
	// DateTime duration keeps time components.
	res = run(t, g, `RETURN toString(duration.between(localdatetime('2017-05-06T00:00:00'), localdatetime('2017-05-06T00:00:05')))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"PT5S"}) {
		t.Fatalf("datetime seconds: %v", got)
	}
}

func TestDateExtraction(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(date(localdatetime({year: 1984, month: 11, day: 11, hour: 12})))`, "1984-11-11"},
		{`RETURN toString(date(datetime({year: 1984, month: 11, day: 11, hour: 12})))`, "1984-11-11"},
		{`RETURN toString(date(date({year: 1984, month: 11, day: 11})))`, "1984-11-11"},
		{`RETURN toString(date({date: date({year: 1984, month: 11, day: 11}), day: 28}))`, "1984-11-28"},
		{`RETURN toString(date({date: date({year: 1984, month: 11, day: 11}), ordinalDay: 28}))`, "1984-01-28"},
		{`RETURN toString(date({date: date({year: 1984, month: 11, day: 11}), quarter: 3}))`, "1984-08-11"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestTemporalExtraction(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(localtime(datetime({year: 1984, hour: 12, minute: 31})))`, "12:31"},
		{`RETURN toString(time(localdatetime({hour: 12, minute: 31, second: 14})))`, "12:31:14Z"},
		{`RETURN toString(localdatetime(date('2020-05-06')))`, "2020-05-06T00:00"},
		{`RETURN toString(datetime(date('2020-05-06')))`, "2020-05-06T00:00Z"},
		{`RETURN toString(datetime(localdatetime('2020-05-06T12:30:00')))`, "2020-05-06T12:30Z"},
		{`RETURN toString(date(localdatetime('2020-05-06T12:30:00')))`, "2020-05-06"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestListComparison(t *testing.T) {
	g := fixture(t)
	// Compare lists element-wise.
	res := run(t, g, `RETURN [1,2] < [1,3], [1,2] < [1,2,0], [1,2] = [1,2], [2] > [1]`)
	want := []any{true, true, true, true}
	for i := range want {
		if !reflect.DeepEqual(res.Rows[0][i], want[i]) {
			t.Fatalf("list cmp %d: got %v want %v", i, res.Rows[0][i], want[i])
		}
	}
	// ORDER BY a list expression is deterministic.
	res = run(t, g, `UNWIND [[2,5],[1,9],[1,2]] AS l WITH l ORDER BY l RETURN l`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1), int64(2)}, []any{int64(1), int64(9)}, []any{int64(2), int64(5)}}) {
		t.Fatalf("list order by: %v", got)
	}
}

func TestTemporalMapBases(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want, errSub string }{
		{`RETURN toString(localtime({time: localtime({hour: 12, minute: 31, second: 14}), second: 42}))`, "12:31:42", ""},
		{`RETURN toString(localdatetime({date: date('1984-10-11'), hour: 10, minute: 10, second: 10}))`, "1984-10-11T10:10:10", ""},
		{`RETURN toString(localdatetime({datetime: localdatetime('2020-05-06T12:30:00'), day: 20}))`, "2020-05-20T12:30", ""},
		{`RETURN toString(datetime({date: date('1984-10-11'), hour: 10}))`, "1984-10-11T10:00Z", ""},
		// A clock with no date base or explicit year must be rejected, matching Neo4j.
		{`RETURN toString(datetime({time: time({hour: 12, timezone: '+05:00'}), timezone: '+01:00'}))`, "", "year must be specified"},
	}
	for _, c := range cases {
		if c.errSub != "" {
			q, perr := Parse(c.q)
			if perr != nil {
				t.Fatalf("parse %q: %v", c.q, perr)
			}
			if _, eerr := ExecParams(g, q, nil); eerr == nil || !strings.Contains(eerr.Error(), c.errSub) {
				t.Fatalf("%q: want error containing %q, got err=%v", c.q, c.errSub, eerr)
			}
			continue
		}
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestTemporalMapBases2(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(localdatetime({date: date('1984-10-11'), month: 3, day: 5}))`, "1984-03-05T00:00"},
		{`RETURN toString(time({time: time({hour: 12, timezone: '-05:00'}), timezone: '+02:00'}))`, "19:00+02:00"},
		{`RETURN toString(datetime({year: 2020, timezone: '-07:00'}))`, "2020-01-01T00:00-07:00"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestWeekDateWithTime(t *testing.T) {
	g := fixture(t)
	// localdatetime with week + time components.
	res := run(t, g, `RETURN toString(localdatetime({year: 1984, week: 10, dayOfWeek: 3, hour: 12, minute: 31, second: 14, millisecond: 645}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1984-03-07T12:31:14.645"}) {
		t.Fatalf("week date time: %v", got)
	}
	// datetime with week + time.
	res = run(t, g, `RETURN toString(datetime({year: 1984, week: 10, dayOfWeek: 3, hour: 12, timezone: '+01:00'}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1984-03-07T12:00+01:00"}) {
		t.Fatalf("week datetime: %v", got)
	}
	// extract time from a week-based localdatetime.
	res = run(t, g, `RETURN toString(localtime({time: localdatetime({year: 1984, week: 10, hour: 12, minute: 31, second: 14})}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"12:31:14"}) {
		t.Fatalf("extract time from week datetime: %v", got)
	}
}

func TestCombinedDateTimeBases(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(localdatetime({date: date('1984-10-11'), time: localtime({hour: 12, minute: 31, second: 14})}))`, "1984-10-11T12:31:14"},
		{`RETURN toString(localdatetime({date: date('1984-10-11'), time: localtime({hour: 12}), day: 28, second: 42}))`, "1984-10-28T12:00:42"},
		{`RETURN toString(localdatetime({date: date('1984-10-11'), time: localtime({hour: 12}), month: 3, day: 5}))`, "1984-03-05T12:00"},
		{`RETURN toString(localdatetime({date: date('1984-10-11'), time: localtime({hour: 12}), year: 2000}))`, "2000-10-11T12:00"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestDurationRendering(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(duration.between(date('1984-10-11'), localdatetime('2016-07-21T21:45:22.142')))`, "P31Y9M10DT21H45M22.142S"},
		{`RETURN toString(duration.inMonths(date('1984-10-11'), date('2015-06-24')))`, "P30Y8M"},
		{`RETURN toString(duration.inDays(date('1984-10-11'), date('2015-06-24')))`, "P11213D"},
		{`RETURN toString(duration.inSeconds(localtime('14:30'), localtime('16:30')))`, "PT2H"},
		{`RETURN toString(duration.inMonths(localtime('14:30'), localtime('16:30')))`, "PT0S"},
		{`RETURN toString(duration.inSeconds(localtime('14:30'), time('16:30+0100')))`, "PT2H"},
		{`RETURN toString(duration.between(date('1984-10-11'), localdatetime('2016-07-21T21:40:32.142')))`, "P31Y9M10DT21H40M32.142S"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestBidirectionalRel(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode([]string{"A"}, nil)
	b, _ := g.AddNode([]string{"B"}, nil)
	g.AddRel("T1", a, b, nil)
	g.AddRel("T2", b, a, nil)
	// <--> matches either direction.
	res := run(t, g, `MATCH p=(n)<-->(k)<-->(n) RETURN length(p)`)
	if res.RowCount() == 0 {
		t.Fatal("expected bidirectional matches")
	}
	// <-[:T]-> with body.
	res = run(t, g, `MATCH p=(n)<-[:T1]->(k) RETURN length(p)`)
	if res.RowCount() == 0 {
		t.Fatal("expected bidirectional body match")
	}
}

func TestTruncateTimezoneOverride(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toString(datetime.truncate('millennium', date({year: 2017, month: 10, day: 11}), {timezone: 'Europe/Stockholm'}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2000-01-01T00:00+01:00[Europe/Stockholm]"}) {
		t.Fatalf("truncate tz: %v", got)
	}
	// Reinterpret wall-clock in override zone (not UTC conversion).
	res = run(t, g, `RETURN toString(datetime.truncate('millennium', datetime({year: 2017, month: 10, day: 11, timezone: '-01:00'}), {timezone: 'Europe/Stockholm'}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2000-01-01T00:00+01:00[Europe/Stockholm]"}) {
		t.Fatalf("truncate tz reinterpret: %v", got)
	}
}

func TestTruncateWeekOverrides(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(date.truncate('weekYear', date({year: 1984, month: 2, day: 1}), {day: 5}))`, "1984-01-05"},
		{`RETURN toString(date.truncate('weekYear', date({year: 1984, month: 2, day: 1}), {}))`, "1984-01-02"},
		{`RETURN toString(localdatetime.truncate('week', localdatetime({year: 1984, month: 10, day: 11}), {dayOfWeek: 2}))`, "1984-10-09T00:00"},
		{`RETURN toString(localdatetime.truncate('day', localdatetime({year: 1984, month: 10, day: 11}), {nanosecond: 2}))`, "1984-10-11T00:00:00.000000002"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestISOParse(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(datetime('2015-W30-2T214032.142Z'))`, "2015-07-21T21:40:32.142Z"},
		{`RETURN toString(datetime('2015-202T21:40:32+01:00'))`, "2015-07-21T21:40:32+01:00"},
		{`RETURN toString(datetime('2015T214032-0100'))`, "2015-01-01T21:40:32-01:00"},
		{`RETURN toString(datetime('20150721T21:40-01:30'))`, "2015-07-21T21:40-01:30"},
		{`RETURN toString(datetime('2015-W30T2140-00:00'))`, "2015-07-20T21:40Z"},
		{`RETURN toString(datetime('2015-W30T2140-02'))`, "2015-07-20T21:40-02:00"},
		{`RETURN toString(datetime('2015202T21+18:00'))`, "2015-07-21T21:00+18:00"},
		{`RETURN toString(datetime('2015-07-21T21:40:32.142+0845[Australia/Eucla]'))`, "2015-07-21T21:40:32.142+08:45[Australia/Eucla]"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestCompactTemporalParse(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(localtime('214032.142'))`, "21:40:32.142"},
		{`RETURN toString(localtime('214032'))`, "21:40:32"},
		{`RETURN toString(localtime('2140'))`, "21:40"},
		{`RETURN toString(localtime('21'))`, "21:00"},
		{`RETURN toString(date('2015W302'))`, "2015-07-21"},
		{`RETURN toString(date('2015-W30'))`, "2015-07-20"},
		{`RETURN toString(localdatetime('2015-W30-2T214032.142'))`, "2015-07-21T21:40:32.142"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestCompactZonedParse(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(time('214032.142Z'))`, "21:40:32.142Z"},
		{`RETURN toString(time('214032+01:00'))`, "21:40:32+01:00"},
		{`RETURN toString(time('21:40:32-02:00'))`, "21:40:32-02:00"},
		{`RETURN toString(datetime('2015W302T21:40:32.142Z'))`, "2015-07-21T21:40:32.142Z"},
		{`RETURN toString(localdatetime('2015-07-21T21:40:32.142'))`, "2015-07-21T21:40:32.142"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestDateTimeOrdinalQuarter(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(datetime({year: 1984, ordinalDay: 202, hour: 12}))`, "1984-07-20T12:00Z"},
		{`RETURN toString(datetime({year: 1984, quarter: 3, dayOfQuarter: 45}))`, "1984-08-14T00:00Z"},
		{`RETURN toString(localdatetime({year: 1984, ordinalDay: 202}))`, "1984-07-20T00:00"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestListScalarAdd(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN [1,2] + 5, 0 + [1,2]`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(1), int64(2), int64(5)}}) {
		t.Fatalf("append: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{[]any{int64(0), int64(1), int64(2)}}) {
		t.Fatalf("prepend: %v", got)
	}
}

func TestTemporalArithmetic(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(date('2020-01-01') + duration({days: 10}))`, "2020-01-11"},
		{`RETURN toString(date('2020-01-01') - duration({months: 1}))`, "2019-12-01"},
		{`RETURN toString(localdatetime('2020-01-01T00:00:00') + duration({hours: 5}))`, "2020-01-01T05:00"},
		{`RETURN toString(duration({days: 1}) + duration({days: 2}))`, "P3D"},
		{`RETURN toString(duration({days: 5}) - duration({days: 2}))`, "P3D"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestDurationScale(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(duration({days: 2}) * 3)`, "P6D"},
		{`RETURN toString(duration({days: 2, hours: 4}) * 2)`, "P4DT8H"},
		{`RETURN toString(duration({days: 6}) / 3)`, "P2D"},
		{`RETURN toString(duration({seconds: 100, nanoseconds: 4}) + duration({nanoseconds: 6}))`, "PT1M40.00000001S"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestDurationComponentAccessors(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `WITH duration.between(localdatetime('2018-01-01T12:00'), localdatetime('2018-01-02T10:00')) AS dur RETURN dur, dur.days, dur.seconds, dur.nanosecondsOfSecond`)
	want := []any{"PT22H", int64(0), int64(79200), int64(0)}
	for i := range want {
		if !reflect.DeepEqual(res.Rows[0][i], want[i]) {
			t.Fatalf("accessor %d: got %v want %v", i, res.Rows[0][i], want[i])
		}
	}
}

func TestBetweenTimeAlignment(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(duration.between(date('1984-10-11'), localtime('16:30')))`, "PT16H30M"},
		{`RETURN toString(duration.between(localtime('14:30'), date('2015-06-24')))`, "PT-14H-30M"},
		{`RETURN toString(duration.between(localtime('14:30'), localtime('16:30')))`, "PT2H"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestZonedBetweenAndDays(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(duration.between(datetime('2017-10-28T23:00+02:00[Europe/Stockholm]'), datetime('2017-10-29T04:00+01:00[Europe/Stockholm]')))`, "PT6H"},
		{`RETURN toString(duration.between(datetime('2017-10-29T04:00+01:00[Europe/Stockholm]'), datetime('2017-10-28T23:00+02:00[Europe/Stockholm]')))`, "PT-6H"},
		{`RETURN toString(duration.inDays(date('1984-10-11'), date('2015-06-24')))`, "P11213D"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestZonedBetweenMixes(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(duration.between(date('1984-10-11'), time('16:30+0100')))`, "PT16H30M"},
		{`RETURN toString(duration.between(time('14:30'), time('16:30+0100')))`, "PT1H"},
		{`RETURN toString(duration.between(localtime('14:30'), time('16:30+0100')))`, "PT2H"},
		{`RETURN toString(duration.between(localdatetime('2015-07-21T21:40:32.142'), datetime('2015-07-21T21:40:32.142+0100')))`, "PT0S"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestInUnitsNormalize(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(duration.inSeconds(localtime('14:30'), localtime('16:30')))`, "PT2H"},
		{`RETURN toString(duration.inSeconds(localtime('14:30'), time('16:30+0100')))`, "PT2H"},
		{`RETURN toString(duration.inDays(localtime('14:30'), datetime('2015-07-21T21:40:32.142+0100')))`, "PT0S"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestTimeZoneConversion(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(time({time: time('12:31:14.645876+01:00')}))`, "12:31:14.645876+01:00"},
		{`RETURN toString(time({time: time('12:31:14.645876+01:00'), timezone: '+05:00'}))`, "16:31:14.645876+05:00"},
		{`RETURN toString(time({time: localtime('12:31:14.645876'), timezone: '+05:00'}))`, "12:31:14.645876+05:00"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestCombinedZonedTime(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(datetime({date: date('1984-10-11'), time: time('12:31:14.645876+01:00'), timezone: '+05:00'}))`, "1984-10-11T16:31:14.645876+05:00"},
		{`RETURN toString(localdatetime({date: date('1984-10-11'), time: localtime('12:31:14.645876')}))`, "1984-10-11T12:31:14.645876"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestFractionalOverrideBranches(t *testing.T) {
	g := fixture(t)
	cases := []struct{ q, want string }{
		{`RETURN toString(time({time: time('12:00:00'), microsecond: 5}))`, "12:00:00.000005Z"},
		{`RETURN toString(time({time: time('12:00:00'), millisecond: 7}))`, "12:00:00.007Z"},
		{`RETURN toString(localdatetime({date: date('2020-01-01'), time: localtime('12:00'), hour: 10, minute: 30}))`, "2020-01-01T10:30"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestNullAndDottedTemporal(t *testing.T) {
	g := fixture(t)
	for _, q := range []string{
		`RETURN date(null)`, `RETURN time(null)`, `RETURN localtime(null)`,
		`RETURN datetime(null)`, `RETURN localdatetime(null)`, `RETURN duration(null)`,
		`RETURN date.transaction()`, `RETURN time.statement()`, `RETURN localdatetime.realtime()`,
	} {
		res := run(t, g, q)
		if res.RowCount() != 1 {
			t.Fatalf("%q: %d rows", q, res.RowCount())
		}
	}
	// null results are null.
	for _, q := range []string{`RETURN date(null)`, `RETURN duration(null)`} {
		if got := col(run(t, g, q), 0); !reflect.DeepEqual(got, []any{nil}) {
			t.Fatalf("%q: %v", q, got)
		}
	}
}

func TestMapEqualityAndNaN(t *testing.T) {
	g := fixture(t)
	// Map equality with null values.
	res := run(t, g, `RETURN {k: null} = {k: null} AS a, {k: 1} = {k: null} AS b, {k: null} = {} AS c`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("map null eq: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("map null val: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{false}) {
		t.Fatalf("map diff keys: %v", got)
	}
	// NaN equality.
	res = run(t, g, `RETURN 0.0/0.0 = 0.0/0.0 AS a, 0.0/0.0 <> 0.0/0.0 AS b`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{false}) {
		t.Fatalf("nan eq: %v", got)
	}
}

func TestPatternPredicateVarLength(t *testing.T) {
	g := graph.New()
	a, _ := g.AddNode([]string{"A"}, nil)
	b, _ := g.AddNode([]string{"B"}, nil)
	g.AddRel("R", a, b, nil)
	d, _ := g.AddNode([]string{"D"}, nil)
	g.AddRel("R", a, d, nil)
	// Undirected var-length predicate with bound endpoints finds 2-hop paths.
	res := run(t, g, `MATCH (x), (y) WHERE (x)-[:R*]-(y) RETURN count(*)`)
	if res.RowCount() != 1 {
		t.Fatalf("rows: %d", res.RowCount())
	}
	// A pattern predicate cannot introduce unbound variables.
	if err := runErr(t, g, `MATCH (n) WHERE (a) RETURN n`); err == nil {
		t.Fatal("expected unbound variable error")
	}
}
