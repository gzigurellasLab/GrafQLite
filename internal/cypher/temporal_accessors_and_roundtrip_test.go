package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"

	"reflect"
	"strings"
	"testing"
)

func TestListProperties(t *testing.T) {
	g := graph.New()
	run(t, g, `CREATE (n:L {tags: ["a", "b"], nums: [1, 2, 3]})`)
	res := run(t, g, `MATCH (n) RETURN n.tags, size(n.nums)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{"a", "b"}}) {
		t.Fatalf("list prop: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(3)}) {
		t.Fatalf("size list prop: %v", got)
	}
	// list property persists through clone/storage semantics.
	g2 := graph.Clone(g)
	if got := g2.Node(0).Props["tags"]; !reflect.DeepEqual(got, []any{"a", "b"}) {
		t.Fatalf("cloned list prop: %v", got)
	}
}

func TestTemporalMapArgs(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		q    string
		want any
	}{
		{`RETURN toString(datetime({year: 1984, month: 10, day: 11}))`, "1984-10-11T00:00:00Z"},
		{`RETURN toString(datetime({year: 2024, month: 10, day: 27, hour: 2, minute: 30, timezone: 'Europe/Stockholm'}))`, "2024-10-27T02:30:00+02:00[Europe/Stockholm]"},
		{`RETURN toString(date({year: 2020, month: 5, day: 6}))`, "2020-05-06"},
		{`RETURN toString(time({hour: 10, minute: 30}))`, "10:30:00Z"},
		{`RETURN toString(localtime({hour: 10, minute: 30}))`, "10:30:00"},
		{`RETURN toString(localdatetime({year: 2020, month: 1, day: 2, hour: 3}))`, "2020-01-02T03:00:00"},
		{`RETURN toString(duration({days: 2, hours: 3}))`, "P2DT3H"},
		{`RETURN toString(duration({months: 1, days: 2}))`, "P1M2D"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{c.want}) {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
}

func TestTemporalEpochMapConstructors(t *testing.T) {
	g := fixture(t)
	cases := []struct {
		query string
		want  string
	}{
		{`RETURN toString(datetime({epochSeconds: 0}))`, "1970-01-01T00:00:00Z"},
		{`RETURN toString(datetime({epochMillis: 1, timezone: '+02:00'}))`, "1970-01-01T02:00:00.001+02:00"},
		{`RETURN toString(datetime({epochMillis: 1234567890123}))`, "2009-02-13T23:31:30.123Z"},
		{`RETURN toString(datetime({epochSeconds: 1.25}))`, "1970-01-01T00:00:01.25Z"},
	}
	for _, tc := range cases {
		res := run(t, g, tc.query)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{tc.want}) {
			t.Fatalf("%q: got %v want %v", tc.query, got, tc.want)
		}
	}
	if err := runErr(t, g, `RETURN datetime({epochSeconds: 1, epochMillis: 1})`); err == nil {
		t.Fatal("mixed epoch units should fail")
	}
	if err := runErr(t, g, `RETURN localdatetime({epochMillis: 1000})`); err == nil {
		t.Fatal("localdatetime epoch units should be rejected")
	}
	if err := runErr(t, g, `RETURN date('2020-02-30')`); err == nil {
		t.Fatal("invalid calendar date should be rejected")
	}
	if err := runErr(t, g, `RETURN datetime('2024-01-15T12:34:56+02:00[Europe/Rome]')`); err == nil {
		t.Fatal("timezone/offset mismatch should be rejected")
	}
	if got := col(run(t, g, `RETURN toString(datetime({epochSeconds: 0, nanosecond: 12}))`), 0); !reflect.DeepEqual(got, []any{"1970-01-01T00:00:00.000000012Z"}) {
		t.Fatalf("epoch nanosecond override: got %v", got)
	}
	if err := runErr(t, g, `RETURN localtime({hour: 12, seconds: 14})`); err == nil {
		t.Fatal("unknown localtime map field should be rejected")
	}
}

func TestTemporalDSTOverlapUsesEarlierOffset(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN toString(datetime("2024-10-27T02:30:00+02:00[Europe/Rome]"))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"2024-10-27T02:30:00+02:00[Europe/Rome]"}) {
		t.Fatalf("DST overlap: got %v", got)
	}
}

func TestTemporalDSTGapsAdvanceByTheOffsetChange(t *testing.T) {
	g := fixture(t)
	for _, test := range []struct {
		name, query, want string
	}{
		{
			name:  "one-hour gap from zoned string",
			query: `RETURN toString(datetime("2024-03-31T02:30:00.123[Europe/Rome]"))`,
			want:  "2024-03-31T03:30:00.123+02:00[Europe/Rome]",
		},
		{
			name:  "one-hour gap from components",
			query: `RETURN toString(datetime({year: 2024, month: 3, day: 31, hour: 2, minute: 30, timezone: "Europe/Rome"}))`,
			want:  "2024-03-31T03:30:00+02:00[Europe/Rome]",
		},
		{
			name:  "one-hour gap from Cypher 25 zone-ID pattern",
			query: `CYPHER 25 RETURN toString(datetime("2024-03-31 02:30:00 Europe/Rome", "yyyy-MM-dd HH:mm:ss VV"))`,
			want:  "2024-03-31T03:30:00+02:00[Europe/Rome]",
		},
		{
			name:  "half-hour gap",
			query: `RETURN toString(datetime("2024-10-06T02:15:00[Australia/Lord_Howe]"))`,
			want:  "2024-10-06T02:45:00+11:00[Australia/Lord_Howe]",
		},
		{
			name:  "whole-day date-line gap",
			query: `RETURN toString(datetime("2011-12-30T12:00:00[Pacific/Apia]"))`,
			want:  "2011-12-31T12:00:00+14:00[Pacific/Apia]",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := run(t, g, test.query)
			if got := col(result, 0); !reflect.DeepEqual(got, []any{test.want}) {
				t.Fatalf("DST-gap resolution = %#v, want %q", got, test.want)
			}
		})
	}
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := neo4jDSTGapWallClockDate(2024, time.January, 1, 2, 30, 0, 0, time.UTC); ok {
		t.Fatal("UTC unexpectedly reported a daylight-saving gap")
	}
	if _, ok := neo4jDSTGapWallClockDate(2024, time.March, 30, 2, 30, 0, 0, rome); ok {
		t.Fatal("ordinary Rome wall time unexpectedly reported a daylight-saving gap")
	}
	transition := time.Date(2024, time.March, 31, 1, 0, 0, 0, time.UTC).Unix()
	if got := firstZoneOffsetChange(transition-3600, transition+3600, 3600, rome); got != transition {
		t.Fatalf("Rome DST transition = %d, want %d", got, transition)
	}
	goNormalized := time.Date(2024, time.January, 1, 25, 0, 0, 0, rome)
	if got := neo4jWallClockDate(2024, time.January, 1, 25, 0, 0, 0, rome); !got.Equal(goNormalized) {
		t.Fatalf("nonexistent non-gap wall time fallback = %v, want %v", got, goNormalized)
	}
}

func TestTemporalRejectsUnknownTimezone(t *testing.T) {
	g := fixture(t)
	if err := runErr(t, g, `RETURN datetime("2024-01-01T00:00:00+01:00[Not/AZone]")`); err == nil {
		t.Fatal("unknown timezone was accepted")
	}
}

func TestTemporalAccessors(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN date("1984-10-11").year, date("1984-10-11").month, date("1984-10-11").day`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1984)}) {
		t.Fatalf("year: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(10)}) {
		t.Fatalf("month: %v", got)
	}
	// quarter, weekDay/dayOfWeek, ordinalDay, dayOfQuarter
	res = run(t, g, `RETURN date("1984-10-11").quarter, date("1984-10-11").weekDay, date("1984-10-11").dayOfWeek, date("1984-10-11").ordinalDay, date("1984-10-11").dayOfQuarter`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(4)}) {
		t.Fatalf("quarter: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(4)}) {
		t.Fatalf("weekDay (Thu): %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{int64(4)}) {
		t.Fatalf("dayOfWeek (Thu): %v", got)
	}
	// datetime components
	res = run(t, g, `RETURN datetime("1984-10-11T12:31:14Z").hour, datetime("1984-10-11T12:31:14Z").minute, datetime("1984-10-11T12:31:14Z").second`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(12)}) {
		t.Fatalf("hour: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{int64(14)}) {
		t.Fatalf("second: %v", got)
	}
	// duration components
	res = run(t, g, `RETURN duration({days: 5, hours: 26}).days, duration({days: 5, hours: 26}).hours`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(5)}) {
		t.Fatalf("duration days: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(26)}) {
		t.Fatalf("duration hours: %v", got)
	}
	// point accessors
	res = run(t, g, `RETURN point({x: 1.5, y: 2.5}).x`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{float64(1.5)}) {
		t.Fatalf("point x: %v", got)
	}
}

func TestTemporalAsProperty(t *testing.T) {
	g := graph.New()
	// Temporal values stored as node properties and read back (in-memory).
	run(t, g, `CREATE (n:V {d: date("1984-10-11"), t: time("12:31:14"), dur: duration({days: 1})})`)
	res := run(t, g, `MATCH (n:V) RETURN toString(n.d), n.d.year, n.t.hour, n.dur.days`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1984-10-11"}) {
		t.Fatalf("temporal prop toString: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1984)}) {
		t.Fatalf("temporal prop year: %v", got)
	}
	if got := col(res, 2); !reflect.DeepEqual(got, []any{int64(12)}) {
		t.Fatalf("temporal prop hour: %v", got)
	}
	if got := col(res, 3); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("temporal prop days: %v", got)
	}
}

func TestTemporalComponentFunctions(t *testing.T) {
	g := fixture(t)
	// week and weekYear via ISO.
	res := run(t, g, `RETURN date("1984-10-11").week, date("1984-10-11").weekYear`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(41)}) {
		t.Fatalf("week: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1984)}) {
		t.Fatalf("weekYear: %v", got)
	}
	// nanosecond components.
	res = run(t, g, `RETURN datetime("1984-10-11T12:31:14.123Z").millisecond`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(123)}) {
		t.Fatalf("millisecond: %v", got)
	}
}

func TestTemporalStorageRoundTrip(t *testing.T) {
	g := graph.New()
	_, _ = g.AddNode([]string{"V"}, graph.Properties{
		"d":   DateValue{t: time.Date(1984, 10, 11, 0, 0, 0, 0, time.UTC)},
		"dt":  DateTimeValue{t: time.Date(1984, 10, 11, 12, 0, 0, 0, time.UTC)},
		"ldt": LocalDateTimeValue{t: time.Date(1984, 10, 11, 12, 0, 0, 0, time.UTC)},
		"tm":  TimeValue{t: time.Date(0, 1, 1, 12, 31, 14, 0, time.UTC)},
		"ltm": LocalTimeValue{t: time.Date(0, 1, 1, 12, 31, 14, 0, time.UTC)},
		"dur": DurationValue{Days: 2},
		"pt":  PointValue{X: 1.5, Y: 2.5},
	})
	// Marshal through the storage codec (covers the Temporal encoding path).
	buf := storage.MarshalBytes(g)
	re, err := storage.Unmarshal(buf)
	if err != nil {
		t.Fatal(err)
	}
	// Temporal values re-hydrate to their concrete type on decode (not a plain string), matching in-memory behavior.
	dv, ok := re.Node(0).Props["d"].(DateValue)
	if !ok {
		t.Fatalf("temporal not re-hydrated to DateValue: %T", re.Node(0).Props["d"])
	}
	if dv.String() != "1984-10-11" {
		t.Fatalf("temporal persisted: %v", dv)
	}
	// Validate rejects unknown types.
	if err := graph.ValidateValue(struct{}{}); err == nil {
		t.Fatal("expected unsupported type error")
	}
}

func TestIntValFloatAndConvertBranches(t *testing.T) {
	g := fixture(t)
	// intVal float64 branch via fractional numeric components.
	res := run(t, g, `RETURN toString(time({hour: 10.0, minute: 30.0}))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"10:30:00Z"}) {
		t.Fatalf("float comp: %v", got)
	}
	// convertValue integer branches.
	res = run(t, g, `RETURN tointegerlist([2.5, "7"])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{int64(2), int64(7)}}) {
		t.Fatalf("int convert: %v", got)
	}
	// boolean conversion branches (int 0/1, string).
	res = run(t, g, `RETURN tobooleanlist([0, 1, "true"])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{false, true, true}}) {
		t.Fatalf("bool convert: %v", got)
	}
	// float conversion.
	res = run(t, g, `RETURN tofloatlist([1, 2.5])`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{[]any{float64(1), float64(2.5)}}) {
		t.Fatalf("float convert: %v", got)
	}
}

func TestTemporalCrossComponentNil(t *testing.T) {
	g := fixture(t)
	// Accessing a component a type doesn't have yields null.
	for _, q := range []string{
		`RETURN date("2020-01-01").hour`,
		`RETURN date("2020-01-01").minute`,
		`RETURN time("10:00:00").day`,
		`RETURN time("10:00:00").year`,
		`RETURN duration({days:1}).year`,
		`RETURN point({x:1,y:1}).z`,
	} {
		res := run(t, g, q)
		if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
			t.Fatalf("%q: got %v want null", q, got)
		}
	}
	if got := col(run(t, g, `RETURN point({x:1,y:1}).srid`), 0); !reflect.DeepEqual(got, []any{int64(7203)}) {
		t.Fatalf("point srid: got %v want 7203", got)
	}
}

func TestDottedAndTruncate(t *testing.T) {
	g := fixture(t)
	// duration.between via dotted syntax.
	res := run(t, g, `RETURN tostring(duration.between(date("2020-01-01"), date("2020-01-02")))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"P1D"}) {
		t.Fatalf("duration.between: %v", got)
	}
	// date.truncate units.
	for _, q := range []string{
		`RETURN tostring(date.truncate("day", datetime("2020-01-15T10:30:45Z")))`,
		`RETURN tostring(date.truncate("month", date("2020-06-15")))`,
		`RETURN tostring(date.truncate("quarter", date("2020-08-15")))`,
		`RETURN tostring(date.truncate("week", date("2020-01-15")))`,
		`RETURN tostring(date.truncate("hour", datetime("2020-01-15T10:30:45Z")))`,
		`RETURN tostring(date.truncate("minute", datetime("2020-01-15T10:30:45Z")))`,
		`RETURN tostring(date.truncate("second", datetime("2020-01-15T10:30:45Z")))`,
		`RETURN date.truncate("day", null)`,
	} {
		res := run(t, g, q)
		if res.RowCount() != 1 {
			t.Fatalf("%q: %d rows", q, res.RowCount())
		}
	}
	// truncate errors.
	for _, q := range []string{
		`RETURN date.truncate(5, date("2020-01-01"))`,
		`RETURN date.truncate("day", 5)`,
		`RETURN date.truncate("day")`,
		`RETURN date.truncate("day", date("2020-01-01"), date("2020-01-02"))`,
	} {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
}

func TestTemporalComponentBranches(t *testing.T) {
	g := fixture(t)
	dt := `datetime("1984-10-11T12:31:14.123456Z")`
	du := `duration({days: 2, hours: 3, minutes: 4, seconds: 5})`
	cases := []struct{ q, want string }{
		{`RETURN toString(` + dt + `.week), toString(` + dt + `.weekYear)`, "41, 1984"},
		{`RETURN toString(` + dt + `.millisecond), toString(` + dt + `.microsecond), toString(` + dt + `.nanosecond)`, "123, 123456, 123456000"},
		// .minutes is a cumulative total within the sub-day bucket (Neo4j).
		{`RETURN toString(` + du + `.hours), toString(` + du + `.minutes), toString(` + du + `.seconds)`, "3, 184, 11045"},
		{`RETURN toString(` + du + `.milliseconds), toString(` + du + `.microseconds), toString(` + du + `.nanoseconds)`, "11045000, 11045000000, 11045000000000"},
	}
	for _, c := range cases {
		res := run(t, g, c.q)
		parts := make([]string, len(res.Rows[0]))
		for i := range res.Rows[0] {
			parts[i] = fmt.Sprintf("%v", res.Rows[0][i])
		}
		got := strings.Join(parts, ", ")
		if got != c.want {
			t.Fatalf("%q: got %v want %v", c.q, got, c.want)
		}
	}
	// date.weekDay and dayOfQuarter.
	res := run(t, g, `RETURN date("2024-01-01").weekDay, date("2024-04-01").dayOfQuarter`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("weekDay: %v", got)
	}
	if got := col(res, 1); !reflect.DeepEqual(got, []any{int64(1)}) {
		t.Fatalf("dayOfQuarter: %v", got)
	}
}

func TestDurationScaleAndApproximate(t *testing.T) {
	g := fixture(t)
	// Integral multiply doubles each component exactly.
	res := run(t, g, `RETURN duration({years: 12, months: 5, days: 14, hours: 16, minutes: 12, seconds: 70, nanoseconds: 1}) * 2`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"P24Y10M28DT32H26M20.000000002S"}) {
		t.Fatalf("mul2: %v", got)
	}
	// Float division carries fractional months into days via the average month.
	res = run(t, g, `RETURN duration({years: 12, months: 5, days: 14, hours: 16, minutes: 12, seconds: 70, nanoseconds: 1}) / 2`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"P6Y2M22DT13H21M8S"}) {
		t.Fatalf("div2: %v", got)
	}
	// Date arithmetic uses totalDays = days + seconds/86400, dropping sub-day.
	res = run(t, g, `RETURN date('1984-10-11') + duration({years: 12.5, months: 5.5, days: 14.5, hours: 16.5, minutes: 12.5, seconds: 70.5, nanoseconds: 3})`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"1997-10-11"}) {
		t.Fatalf("date+frac: %v", got)
	}
}

func TestDurationBetweenNulls(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN duration.between(null, datetime('2020-01-01T00:00'))`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null first: %v", got)
	}
	res = run(t, g, `RETURN duration.between(datetime('2020-01-01T00:00'), null)`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{nil}) {
		t.Fatalf("null second: %v", got)
	}
}

func TestTimeZonedConversion(t *testing.T) {
	g := fixture(t)
	// Base: 12:00+01:00. Result should be 16:00+05:00.
	res := run(t, g, `RETURN time({time: time({hour: 12, timezone: '+01:00'}), timezone: '+05:00'})`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"16:00:00+05:00"}) {
		t.Fatalf("zoned conversion: expected 16:00+05:00, got %v", got)
	}
}

func TestDurationBetweenNow(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `RETURN duration.between(localtime(), localtime())`)
	if got := col(res, 0); !reflect.DeepEqual(got, []any{"PT0S"}) {
		t.Fatalf("duration.between(now, now): expected PT0S, got %v", got)
	}
}

func TestDateTimeNamedZonePreservesCompactOffset(t *testing.T) {
	value, err := parseDateTimeString("2015-07-21T21:40:32.142-04[America/New_York]")
	if err != nil {
		t.Fatalf("parse compact offset: %v", err)
	}
	name, offset := value.Zone()
	if value.Location().String() != "America/New_York" || offset != -4*60*60 {
		t.Fatalf("location=%q zone=%q offset=%d, want America/New_York/-14400", value.Location(), name, offset)
	}
}

func TestProtocolTemporalAndPointConstructors(t *testing.T) {
	instant := time.Date(2024, time.March, 1, 12, 34, 56, 789, time.UTC)
	if got := NewDateValue(instant).Time(); !got.Equal(instant) {
		t.Fatalf("date constructor lost instant: %v", got)
	}
	if got := NewDateTimeValue(instant).Time(); !got.Equal(instant) {
		t.Fatalf("datetime constructor lost instant: %v", got)
	}
	if got := NewLocalDateTimeValue(instant).Time(); !got.Equal(instant) {
		t.Fatalf("localdatetime constructor lost instant: %v", got)
	}
	if got := NewTimeValue(instant).Time(); !got.Equal(instant) {
		t.Fatalf("time constructor lost instant: %v", got)
	}
	if got := NewLocalTimeValue(instant).Time(); !got.Equal(instant) {
		t.Fatalf("localtime constructor lost instant: %v", got)
	}
	if got := NewDurationValue(1, 2, 3, 4); got.Months != 1 || got.Days != 2 || got.Seconds != 3 || got.Nanos != 4 {
		t.Fatalf("duration constructor = %#v", got)
	}
	if got := NewPointValue(1, 2); got.X != 1 || got.Y != 2 || got.SRID != 7203 || got.HasZ {
		t.Fatalf("2D point constructor = %#v", got)
	}
	if got := NewPointValueWithSRID(1, 2, 4979); got.SRID != 4979 || got.HasZ {
		t.Fatalf("SRID point constructor = %#v", got)
	}
	if got := NewPoint3DValue(1, 2, 3, 4979); got.Z != 3 || got.SRID != 4979 || !got.HasZ {
		t.Fatalf("3D point constructor = %#v", got)
	}
}
