package cypher

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func absoluteDays(year int, mo time.Month, day int) int64 {
	y := int64(year)
	m := int64(mo)
	d := int64(day)
	if m <= 2 {
		y--
	}
	era := floorDivInt64(y, 400)
	yoe := y - era*400 // year of era, in [0, 399]
	var moff int64
	if mo > 2 {
		moff = m - 3
	} else {
		moff = m + 9
	}
	doy := (153*moff+2)/5 + d - 1 // day of year, in [0, 365]
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe
}

// clockSeconds returns the whole seconds since midnight for a time value.
func clockSeconds(t *time.Time) int64 {
	h, mi, se := t.Clock()
	return int64(h)*3600 + int64(mi)*60 + int64(se)
}

// floorDivInt64 returns the floored quotient of a/b (b nonzero).
func floorDivInt64(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// fnDurationInUnits computes a duration between two temporal values. Neo4j
// does not expose a one-argument duration conversion overload.
func fnDurationInUnits(args []any, unit string) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: duration.in%s() takes exactly two arguments", unit)
	}
	// duration.inXxx(a, b) with two temporal values computes the duration
	// between them and represents it in the given unit (as a duration, not
	// a numeric count).
	a := temporalTime(args[0])
	b := temporalTime(args[1])
	if args[0] == nil || args[1] == nil {
		return nil, nil // null propagates for the two-argument form
	}
	if a == nil || b == nil {
		return nil, fmt.Errorf("cypher: duration.in%s() requires temporal values", unit)
	}
	a, b = alignTimeDates(args[0], args[1], a, b)
	a, b = alignZones(args, a, b)
	// Total elapsed whole seconds computed via absolute day counts so spans far
	// beyond time.Duration's range (e.g. +/-999999999 years) do not overflow. Read
	// the components in UTC: after alignment both instants are comparable and a
	// location-relative Date()/Clock() would miscount across zone/DST boundaries.
	au, bu := a.UTC(), b.UTC()
	ay, amo, ad := au.Date()
	by, bmo, bd := bu.Date()
	dayDelta := absoluteDays(by, bmo, bd) - absoluteDays(ay, amo, ad)
	clka := clockSeconds(&au)
	clkb := clockSeconds(&bu)
	totalSecs := dayDelta*86400 + (clkb - clka)
	fracNanos := int64(bu.Nanosecond()) - int64(au.Nanosecond())
	// Times have no date component, so calendar units are zero for them.
	hasDate := hasDateComponents(args[0]) && hasDateComponents(args[1])
	switch unit {
	case "months":
		if !hasDate {
			return DurationValue{}, nil
		}
		// Months between, reusing duration.between's alignment and sign handling.
		dv, err := fnDurationBetween(args)
		if err != nil {
			return nil, err
		}
		if d, okk := dv.(DurationValue); okk {
			return DurationValue{Months: d.Months}, nil
		}
		return DurationValue{}, nil
	case "days":
		if !hasDate {
			return DurationValue{}, nil
		}
		// Whole days between (calendar-aware); truncate toward zero to match Neo4j.
		days := totalSecs / 86400
		return DurationValue{Days: days}, nil
	default: // seconds and sub-units (large-safe)
		dv := DurationValue{Seconds: totalSecs, Nanos: fracNanos}
		if dv.Nanos < 0 {
			dv.Nanos += 1_000_000_000
			dv.Seconds--
		}
		return dv, nil
	}
}

// alignTimeDates aligns a bare-time operand's date to the other operand's
// date so duration.between(date, localtime) yields a time-of-day difference.
func alignTimeDates(aArg, bArg any, a, b *time.Time) (*time.Time, *time.Time) {
	switch aArg.(type) {
	case TimeValue, LocalTimeValue:
		if bt := temporalTime(bArg); bt != nil {
			y, m, d := bt.Date()
			na := time.Date(y, m, d, a.Hour(), a.Minute(), a.Second(), a.Nanosecond(), a.Location())
			return &na, b
		}
	case DateValue, DateTimeValue, LocalDateTimeValue:
		if bt := temporalTime(bArg); bt != nil {
			switch bArg.(type) {
			case TimeValue, LocalTimeValue:
				y, m, d := a.Date()
				nb := time.Date(y, m, d, bt.Hour(), bt.Minute(), bt.Second(), bt.Nanosecond(), bt.Location())
				return a, &nb
			}
		}
	}
	return a, b
}

// isZoned reports whether a temporal value carries a zone offset.
func isZoned(v any) bool {
	switch v.(type) {
	case TimeValue, DateTimeValue:
		return true
	}
	return false
}

// wallClock rebuilds a time as if its wall-clock components were in UTC
// (ignoring any zone offset).
// hasDateComponents reports whether a temporal value carries a date part
// (as opposed to a bare time-of-day).
func hasDateComponents(v any) bool {
	switch v.(type) {
	case TimeValue, LocalTimeValue:
		return false
	}
	return true
}

// alignZones normalizes the two operands of a duration computation so that
// .Sub() yields Neo4j's elapsed time: two zoned values compare by absolute
// instant; exactly one zoned interprets the naive operand in the zoned
// operand's location (capturing any DST shift); otherwise wall clocks.
func alignZones(args []any, a, b *time.Time) (*time.Time, *time.Time) {
	if isZoned(args[0]) && isZoned(args[1]) {
		na, nb := a.UTC(), b.UTC()
		return &na, &nb
	}
	if isZoned(args[0]) != isZoned(args[1]) {
		var loc *time.Location
		if isZoned(args[0]) {
			loc = a.Location()
		} else {
			loc = b.Location()
		}
		if isZoned(args[1]) {
			na := reinterpretWallClock(*a, loc)
			return &na, b
		}
		nb := reinterpretWallClock(*b, loc)
		return a, &nb
	}
	// Neither operand is zoned: the wall clocks are already comparable.
	return a, b
}

// fnDateTimeFromEpoch builds a UTC zoned date-time from epoch seconds and nanoseconds:
// datetime.fromepoch(seconds, nanos).
func fnDateTimeFromEpoch(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: fromepoch() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	seconds, ok := toFloat(args[0])
	if !ok {
		return nil, fmt.Errorf("cypher: datetime.fromEpoch() seconds must be a number, got %s", describe(args[0]))
	}
	nanoseconds, ok := toFloat(args[1])
	if !ok {
		return nil, fmt.Errorf("cypher: datetime.fromEpoch() nanoseconds must be a number, got %s", describe(args[1]))
	}
	sec, nsec, err := splitEpochUnits(seconds, 1)
	if err != nil {
		return nil, fmt.Errorf("cypher: datetime.fromEpoch() seconds: %w", err)
	}
	adjustmentSeconds, adjustmentNanos, err := splitEpochUnits(nanoseconds, 1e9)
	if err != nil {
		return nil, fmt.Errorf("cypher: datetime.fromEpoch() nanoseconds: %w", err)
	}
	sec, ok = addInt64Checked(sec, adjustmentSeconds)
	if !ok {
		return nil, fmt.Errorf("cypher: datetime.fromEpoch() value is outside the supported range")
	}
	return DateTimeValue{t: time.Unix(sec, nsec+adjustmentNanos).UTC()}, nil
}

// fnDateTimeFromEpochMillis builds a UTC zoned date-time from epoch milliseconds:
// datetime.fromepochmillis(millis).
func fnDateTimeFromEpochMillis(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: fromepochmillis() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	millis, ok := toFloat(args[0])
	if !ok {
		return nil, fmt.Errorf("cypher: datetime.fromEpochMillis() milliseconds must be a number, got %s", describe(args[0]))
	}
	sec, nsec, err := splitEpochUnits(millis, 1e3)
	if err != nil {
		return nil, fmt.Errorf("cypher: datetime.fromEpochMillis(): %w", err)
	}
	return DateTimeValue{t: time.Unix(sec, nsec).UTC()}, nil
}

// splitEpochUnits converts a finite count of units into whole seconds and a
// sub-second nanosecond adjustment. Fractional values are truncated at the
// nanosecond boundary, matching the precision of temporal instants.
func splitEpochUnits(value, unitsPerSecond float64) (int64, int64, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, 0, fmt.Errorf("value must be finite")
	}
	seconds := math.Trunc(value / unitsPerSecond)
	// float64(math.MaxInt64) rounds up to 2^63, so use explicit power-of-two bounds.
	if seconds < -math.Ldexp(1, 63) || seconds >= math.Ldexp(1, 63) {
		return 0, 0, fmt.Errorf("value is outside the supported range")
	}
	remainder := value - seconds*unitsPerSecond
	nanos := math.Trunc(remainder * (1e9 / unitsPerSecond))
	return int64(seconds), int64(nanos), nil
}

func addInt64Checked(a, b int64) (int64, bool) {
	if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
		return 0, false
	}
	return a + b, true
}

func fnDurationBetween(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: duration.between() requires two arguments")
	}
	for _, v := range args {
		if v != nil && temporalTime(v) == nil {
			return nil, fmt.Errorf("cypher: duration.between() requires two temporal values, got %s and %s", describe(args[0]), describe(args[1]))
		}
	}
	a := temporalTime(args[0])
	b := temporalTime(args[1])
	if a == nil || b == nil {
		return nil, nil // at least one operand is null -> propagate null
	}
	// Use calendar units (years/months/days) for all between computations, but
	// keep a pure sub-second difference fractional (e.g. PT-0.001S), and a pure
	// time difference when both operands share the same calendar date.
	a, b = alignTimeDates(args[0], args[1], a, b)
	a, b = alignZones(args, a, b)
	d := b.Sub(*a)
	neg := d < 0
	if neg {
		d = -d
	}
	if d < time.Second {
		totalNanos := d.Nanoseconds()
		sec := totalNanos / 1e9
		nanos := totalNanos % 1e9
		if neg {
			sec = -sec
			nanos = -nanos
		}
		return DurationValue{Seconds: sec, Nanos: nanos}, nil
	}
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	if ay == by && am == bm && ad == bd {
		// Same date: represent as pure seconds (no day/month borrowing).
		sec := int64(d / time.Second)
		nanos := int64(d % time.Second)
		if neg {
			sec = -sec
			nanos = -nanos
		}
		return DurationValue{Seconds: sec, Nanos: nanos}, nil
	}
	// Normalize the positive difference, then negate all components when the
	// direction is reversed (Neo4j keeps the positive shape and flips signs).
	pa, pb := *a, *b
	if neg {
		pa, pb = pb, pa
	}
	c := calendarDuration(pa, pb)
	if neg {
		c.Months = -c.Months
		c.Days = -c.Days
		c.Seconds = -c.Seconds
		c.Nanos = -c.Nanos
		// Keep the fractional part in [0, 1e9): -86399.9s -> -86400s + 0.1s.
		for c.Nanos < 0 {
			c.Nanos += 1000000000
			c.Seconds--
		}
	}
	return c, nil
}

// calendarDuration computes the duration between two instants in calendar
// units (years, months, days, then clock components), like Neo4j.
func calendarDuration(a, b time.Time) DurationValue {
	y1, m1, d1 := a.Date()
	y2, m2, d2 := b.Date()
	years := y2 - y1
	months := int(m2) - int(m1)
	days := int(d2 - d1)
	// Normalize days into months (borrowing from the previous month).
	for days < 0 {
		months--
		days += daysInMonth(y1+years+1, m1)
	}
	for months < 0 {
		months += 12
		years--
	}
	h1, mi1, s1 := a.Clock()
	h2, mi2, s2 := b.Clock()
	secs := (h2-h1)*3600 + (mi2-mi1)*60 + (s2 - s1)
	nanos := b.Nanosecond() - a.Nanosecond()
	for nanos < 0 {
		nanos += 1000000000
		secs--
	}
	for secs < 0 {
		secs += 86400
		days--
	}
	// Re-normalize days after clock borrows.
	for days < 0 {
		months--
		days += daysInMonth(y1+years+1, m1)
	}
	for months < 0 {
		months += 12
		years--
	}
	return DurationValue{Months: int64(years*12 + months), Days: int64(days), Seconds: int64(secs), Nanos: int64(nanos)}
}

func daysInMonth(year int, m time.Month) int {
	return time.Date(year, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func fnToXList(args []any, kind string) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: to%sList() takes one argument", kind)
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if vector, isVector := args[0].(graph.Vector); isVector {
		list = vector.Coordinates()
		for index, coordinate := range list {
			if value, isFloat32 := coordinate.(float32); isFloat32 {
				list[index] = float64(value)
			}
		}
		ok = true
	}
	if !ok {
		return nil, fmt.Errorf("cypher: to%sList() requires a list", kind)
	}
	out := make([]any, len(list))
	for i, v := range list {
		// Cypher's to*List() conversions are element-wise and null-tolerant:
		// existing nulls stay null, and values that cannot be converted become
		// null without aborting the query.
		if v == nil {
			continue
		}
		conv, err := convertValue(v, kind)
		if err != nil {
			continue
		}
		out[i] = conv
	}
	return out, nil
}

func convertValue(v any, kind string) (any, error) {
	switch kind {
	case "boolean":
		switch t := v.(type) {
		case bool:
			return t, nil
		case string:
			b, _ := fnToBoolean([]any{t})
			return b, nil
		case int64:
			if t == 0 {
				return false, nil
			}
			if t == 1 {
				return true, nil
			}
		}
		return nil, fmt.Errorf("cypher: cannot convert to boolean")
	case "float":
		return fnToFloat([]any{v})
	case "integer":
		switch t := v.(type) {
		case int64:
			return t, nil
		case float64:
			return int64(t), nil
		case string:
			i, _ := fnToInteger([]any{t})
			if i == nil {
				return nil, fmt.Errorf("cypher: cannot convert to integer")
			}
			return i, nil
		}
		return nil, fmt.Errorf("cypher: cannot convert to integer")
	case "string":
		return neo4jStringify(v), nil
	}
	return nil, fmt.Errorf("cypher: unknown conversion %q", kind)
}

func asListArg(args []any) ([]any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: function takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	l, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: expected a list, got %s", describe(args[0]))
	}
	return l, nil
}

// fnTruncate truncates a temporal value to a unit: date.truncate('day', v)
// or date.truncate('year', v, {day: 2}) with component overrides.
func fnTruncate(args []any, fname string) (any, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, fmt.Errorf("cypher: truncate() takes two or three arguments")
	}
	unit, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: truncate() unit must be a string")
	}
	unit = strings.ToLower(unit)
	var overrides map[string]any
	if len(args) == 3 {
		m, ok := args[2].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("cypher: truncate() third argument must be a map")
		}
		overrides = m
	}
	var t time.Time
	switch v := args[1].(type) {
	case DateValue:
		t = v.t
	case LocalDateTimeValue:
		t = v.t
	case DateTimeValue:
		t = v.t
	case TimeValue:
		t = v.t
	case LocalTimeValue:
		t = v.t
	case nil:
		return nil, nil
	default:
		return nil, fmt.Errorf("cypher: truncate() requires a temporal value")
	}
	// A timezone override reinterprets the wall-clock components in the target
	// zone BEFORE truncation, so the result is midnight in that zone.
	if tz, ok := overrides["timezone"]; ok {
		if s, ok := tz.(string); ok {
			if loc, okk := timezoneFromMap(map[string]any{"timezone": s}); okk {
				y, m, d := t.Date()
				hh, mm, ss := t.Clock()
				t = time.Date(y, m, d, hh, mm, ss, t.Nanosecond(), loc)
			}
		}
	}
	tr := truncateTime(t, unit)
	if len(overrides) > 0 {
		y, m, d := tr.Date()
		hh, mm, ss := tr.Clock()
		if v, okk := intVal(overrides["year"]); okk {
			y = int(v)
		}
		if v, okk := intVal(overrides["month"]); okk {
			m = time.Month(int(v))
		}
		if v, okk := intVal(overrides["day"]); okk {
			d = int(v)
		}
		if v, okk := intVal(overrides["hour"]); okk {
			hh = int(v)
		}
		if v, okk := intVal(overrides["minute"]); okk {
			mm = int(v)
		}
		if v, okk := intVal(overrides["second"]); okk {
			ss = int(v)
		}
		nanos := tr.Nanosecond()
		if v, okk := intVal(overrides["nanosecond"]); okk {
			nanos += int(v)
		}
		if v, okk := intVal(overrides["microsecond"]); okk {
			nanos += int(v) * 1000
		}
		if v, okk := intVal(overrides["millisecond"]); okk {
			nanos += int(v) * 1000000
		}
		tr = time.Date(y, m, d, hh, mm, ss, nanos, tr.Location())
		if dow, okk := intVal(overrides["dayOfWeek"]); okk && dow >= 1 && dow <= 7 {
			// Move to the given ISO day-of-week within the truncated week.
			cur := (int(tr.Weekday())+6)%7 + 1
			tr = tr.AddDate(0, 0, int(dow)-cur)
		}
	}
	// The return type is determined by the function name, not the input:
	// date.truncate -> DateValue, datetime.truncate -> DateTimeValue, etc.
	switch fname {
	case "date.truncate":
		return DateValue{t: tr}, nil
	case "datetime.truncate":
		return DateTimeValue{t: tr}, nil
	case "localdatetime.truncate":
		return LocalDateTimeValue{t: tr}, nil
	case "time.truncate":
		return TimeValue{t: tr}, nil
	case "localtime.truncate":
		return LocalTimeValue{t: tr}, nil
	}
	return nil, nil
}

func truncateTime(t time.Time, unit string) time.Time {
	y, m, d := t.Date()
	switch unit {
	case "millennium":
		return time.Date((y/1000)*1000, 1, 1, 0, 0, 0, 0, t.Location())
	case "century":
		return time.Date((y/100)*100, 1, 1, 0, 0, 0, 0, t.Location())
	case "decade":
		return time.Date((y/10)*10, 1, 1, 0, 0, 0, 0, t.Location())
	case "weekyear", "weekYear":
		// Monday of ISO week 1 of the ISO week-numbering year, at midnight in
		// the value's own zone (not an instant conversion).
		w := isoWeekDate(isoYear(t), 1, 1)
		yy, mm, dd := w.Date()
		return time.Date(yy, mm, dd, 0, 0, 0, 0, t.Location())
	case "year":
		return time.Date(y, 1, 1, 0, 0, 0, 0, t.Location())
	case "quarter":
		q := ((int(m) - 1) / 3) * 3
		return time.Date(y, time.Month(q+1), 1, 0, 0, 0, 0, t.Location())
	case "month":
		return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
	case "week":
		// Monday of the ISO week.
		wd := int(t.Weekday())
		if wd == 0 {
			wd = 7
		}
		mon := t.AddDate(0, 0, -(wd - 1))
		yy, mm, dd := mon.Date()
		return time.Date(yy, mm, dd, 0, 0, 0, 0, t.Location())
	case "day":
		return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	case "hour":
		return time.Date(y, m, d, t.Hour(), 0, 0, 0, t.Location())
	case "minute":
		return time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, t.Location())
	case "second":
		return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), 0, t.Location())
	case "millisecond":
		return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), (t.Nanosecond()/1e6)*1e6, t.Location())
	case "microsecond":
		return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), (t.Nanosecond()/1e3)*1e3, t.Location())
	}
	return t
}

func asList(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: expected a list, got %s", describe(v))
	}
	return l, nil
}
