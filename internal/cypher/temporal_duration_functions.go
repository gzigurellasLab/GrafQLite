package cypher

import (
	"fmt"
	"math"
	"time"
)

func fnDuration(c *EvalCtx, args []any) (any, error) {
	if len(args) > 0 && args[0] == nil || len(args) > 1 && args[1] == nil {
		return nil, nil
	}
	if len(args) > 2 {
		return nil, fmt.Errorf("cypher: duration() takes zero, one, or two arguments")
	}
	if len(args) == 0 {
		return DurationValue{}, nil
	}
	if s, ok := args[0].(string); ok {
		if len(args) == 2 {
			pattern, ok := args[1].(string)
			if !ok {
				return nil, fmt.Errorf("cypher: duration() pattern must be a STRING")
			}
			return parseDurationWithPattern(s, pattern)
		}
		return parseDuration(s)
	}
	if len(args) == 2 {
		return nil, fmt.Errorf("cypher: duration() with a pattern requires string input")
	}
	if m, ok := args[0].(map[string]any); ok {
		fields := []string{"years", "months", "weeks", "days", "hours", "minutes", "seconds", "milliseconds", "microseconds", "nanoseconds"}
		if err := validateTemporalMap(m, "Unknown field", fields...); err != nil {
			return nil, err
		}

		isInt := func(k string) bool {
			v, ok := m[k]
			if !ok {
				return true
			}
			switch t := v.(type) {
			case int64:
				return true
			case float64:
				return t == math.Trunc(t)
			}
			return false
		}
		allIntegral := true
		for _, f := range fields {
			if !isInt(f) {
				allIntegral = false
				break
			}
		}
		fl := func(k string) float64 {
			if v, ok := floatVal(m[k]); ok {
				return v
			}
			return 0
		}
		it := func(k string) int64 {
			if v, ok := intVal(m[k]); ok {
				return v
			}
			return 0
		}
		if allIntegral {
			d := DurationValue{
				Months:  it("years")*12 + it("months"),
				Days:    it("weeks")*7 + it("days"),
				Seconds: it("hours")*3600 + it("minutes")*60 + it("seconds"),
			}
			d.Nanos = it("milliseconds")*1_000_000 + it("microseconds")*1_000 + it("nanoseconds")
			d.Seconds += d.Nanos / 1e9
			d.Nanos = d.Nanos % 1e9
			return d, nil
		}
		// Neo4j's approximate(): fractional components are carried using the
		// average month length, not a fixed 30-day month.
		months := fl("years")*12 + fl("months")
		days := fl("weeks")*7 + fl("days")
		seconds := fl("hours")*3600 + fl("minutes")*60 + fl("seconds")
		nanos := fl("milliseconds")*1_000_000 + fl("microseconds")*1_000 + fl("nanoseconds")
		return durationApproximate(months, days, seconds, nanos), nil
	}
	return nil, fmt.Errorf("cypher: duration() requires a string or map")
}

// durationApproximate implements Neo4j's DurationValue.approximate: fractional
// months/days/seconds are carried into the next finer unit using the average
// month length (AVG_NANOS_PER_MONTH), not a fixed 30-day month.
func durationApproximate(months, days, seconds, nanos float64) DurationValue {
	const (
		nanosPerSecond = 1e9
		secondsPerDay  = 86400
		avgNanosMonth  = 2629746000000000.0 // AVG_NANOS_PER_MONTH
	)
	monthsAsLong := int64(math.Floor(months))
	monthDiff := avgNanosMonth * (months - float64(monthsAsLong))
	days += monthDiff / (nanosPerSecond * secondsPerDay)
	daysAsLong := int64(math.Floor(days))
	daysDiff := nanosPerSecond * secondsPerDay * (days - float64(daysAsLong))
	seconds += daysDiff / nanosPerSecond
	secondsAsLong := int64(math.Floor(seconds))
	secondsDiff := nanosPerSecond * (seconds - float64(secondsAsLong))
	nanos += secondsDiff
	nanosAsLong := int64(math.Floor(nanos))
	d := DurationValue{Months: monthsAsLong, Days: daysAsLong, Seconds: secondsAsLong, Nanos: nanosAsLong}
	d.Seconds += d.Nanos / nanosPerSecond
	d.Nanos = d.Nanos % nanosPerSecond
	return d
}

func floatVal(v any) (float64, bool) {
	switch t := v.(type) {
	case int64:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}

// WallClockIn returns the time that shows the same date and clock as t in loc.
func WallClockIn(t time.Time, loc *time.Location) time.Time {
	return reinterpretWallClock(t, loc)
}

// reinterpretWallClock rebuilds a time in loc treating the current wall-clock
// components as being in loc (not an instant conversion).
func reinterpretWallClock(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := t.Date()
	hh, mi, ss := t.Clock()
	return neo4jWallClockDate(y, m, d, hh, mi, ss, t.Nanosecond(), loc)
}

// buildDateTimeFromMap builds a date-time from a map, combining an optional
// date base and optional time base with component overrides.
// zoned reports whether the result carries a timezone: true for datetime(),
// false for localdatetime(). Only a zoned result inherits and converts a base
// temporal's zone; a local result keeps the base wall-clock components verbatim.
func buildDateTimeFromMap(m map[string]any, loc *time.Location, zoned bool) (time.Time, error) {
	var dateBase, timeBase *time.Time
	var dateVal, timeVal any
	dateKey := ""
	for _, k := range []string{"date", "datetime", "localdatetime"} {
		if v, ok := m[k]; ok && v != nil {
			if t := temporalTime(v); t != nil {
				dateBase = t
				dateVal = v
				dateKey = k
				break
			}
		}
	}
	if v, ok := m["time"]; ok && v != nil {
		if t := temporalTime(v); t != nil {
			timeBase = t
			timeVal = v
		}
	}

	// A clock component without an hour is invalid even when no base temporal is present.
	hasTimeField := hasAnyKey(m, "hour", "minute", "second", "nanosecond", "microsecond", "millisecond") || timeBase != nil
	if dateBase == nil && timeBase == nil && hasTimeField && !hasAnyKey(m, "hour") {
		return time.Time{}, fmt.Errorf("cypher: hour must be specified")
	}

	// No base temporal: pure component construction (handles week/ordinalDay/etc.).
	if dateBase == nil && timeBase == nil {
		return timeFromComponentsLoc(m, loc)
	}

	// Resolve components from the bases. A date base contributes the calendar
	// day; a datetime/localdatetime base also contributes its time-of-day; a
	// time base contributes only the clock and (if zoned) its zone.
	y, mo, d := 1970, time.Month(1), 1
	hh, mi, ss, nanos := 0, 0, 0, 0
	var baseZonedLoc *time.Location
	if dateBase != nil {
		by, bmo, bd := dateBase.Date()
		y, mo, d = by, bmo, bd
		// A datetime/localdatetime slot also contributes its time-of-day; a bare
		// "date" slot never does. Its zone is inherited only for a zoned result.
		if (dateKey == "datetime" || dateKey == "localdatetime") && timeBase == nil {
			hh, mi, ss = dateBase.Clock()
			nanos = dateBase.Nanosecond()
		}
		// A bare "date" slot contributes no zone; only a whole
		// datetime/localdatetime slot inherits its base's zone.
		if zoned && isZonedTemporal(dateVal) && dateKey != "date" {
			baseZonedLoc = dateBase.Location()
		}
	}
	if timeBase != nil {
		bhh, bmi, bss := timeBase.Clock()
		hh, mi, ss, nanos = bhh, bmi, bss, timeBase.Nanosecond()
		if zoned && isZonedTemporal(timeVal) {
			baseZonedLoc = timeBase.Location()
		}
	}

	// Validate required date fields before defaulting. Year must come from an
	// explicit component or a base; month/day are only defaulted when no time-of-
	// day is present (a clock without a full date is an error, matching Neo4j).
	_, hasYear := mapInt(m, "year")
	if !hasYear && dateBase == nil {
		return time.Time{}, fmt.Errorf("cypher: year must be specified")
	}
	if dateBase == nil {
		if hasTimeField && timeBase == nil && !hasAnyKey(m, "hour") {
			return time.Time{}, fmt.Errorf("cypher: hour must be specified")
		}
		if _, ok := mapInt(m, "month"); !ok && hasTimeField {
			return time.Time{}, fmt.Errorf("cypher: month must be specified")
		}
		if _, ok := mapInt(m, "day"); !ok && hasTimeField {
			return time.Time{}, fmt.Errorf("cypher: day must be specified")
		}
	}

	// Resolve the final calendar day and clock in the base zone: overrides are
	// interpreted against the base wall clock before any zone conversion.
	refLoc := loc
	if baseZonedLoc != nil {
		refLoc = baseZonedLoc
	}
	preDate := time.Date(y, mo, d, 0, 0, 0, 0, refLoc)
	fd := dateFromComponents(m, preDate)
	fy, fmo, fday := fd.t.Date()
	ft := applyTimeOverrides(m, time.Date(fy, fmo, fday, hh, mi, ss, nanos, refLoc))
	fh, fm, fs := ft.Clock()

	// Target zone: explicit "timezone" > inherited zoned base > default.
	target := loc
	if tzv, hasTZ := m["timezone"]; hasTZ && tzv != nil {
		if l, okz := timezoneFromMap(m); okz {
			target = l
		}
	} else if baseZonedLoc != nil {
		target = baseZonedLoc
	}

	var t time.Time
	if baseZonedLoc != nil {
		base := neo4jWallClockDate(fy, fmo, fday, fh, fm, fs, ft.Nanosecond(), baseZonedLoc)
		t = base.In(target)
	} else {
		t = neo4jWallClockDate(fy, fmo, fday, fh, fm, fs, ft.Nanosecond(), target)
	}
	return t, nil
}

// applyTimeOverrides applies hour/minute/second/nanosecond (+milli/micro)
// overrides from m onto a base time, returning the adjusted time.
func applyTimeOverrides(m map[string]any, base time.Time) time.Time {
	y, mo, d := base.Date()
	hh, mi, ss := base.Clock()
	nanos := base.Nanosecond()
	if v, ok := mapInt(m, "hour"); ok {
		hh = int(v)
	}
	if v, ok := mapInt(m, "minute"); ok {
		mi = int(v)
	}
	if v, ok := mapInt(m, "second"); ok {
		ss = int(v)
	}
	if v, ok := mapInt(m, "nanosecond"); ok {
		nanos = int(v)
	}
	if v, ok := mapInt(m, "microsecond"); ok {
		nanos += int(v) * 1000
	}
	if v, ok := mapInt(m, "millisecond"); ok {
		nanos += int(v) * 1000000
	}
	return time.Date(y, mo, d, hh, mi, ss, nanos, base.Location())
}

func hasAnyKey(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func validateTemporalMap(m map[string]any, message string, allowed ...string) error {
	set := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		set[key] = struct{}{}
	}
	for key := range m {
		if _, ok := set[key]; !ok {
			return fmt.Errorf("cypher: %s: %s", message, key)
		}
	}
	return nil
}

func timeFromComponents(m map[string]any) (time.Time, error) {
	return timeFromComponentsLoc(m, time.UTC)
}

func timeFromComponentsLoc(m map[string]any, loc *time.Location) (time.Time, error) {
	year, month, day := 0, 1, 1
	hour, min, sec := 0, 0, 0
	var ok bool
	if v, okk := intVal(m["year"]); okk {
		year, ok = int(v), true
	}
	// ISO week date component.
	if v, okk := mapInt(m, "week"); okk {
		dow, _ := mapInt(m, "dayOfWeek")
		if dow < 1 || dow > 7 {
			dow = 1
		}
		t := isoWeekDate(int64(year), v, dow)
		yy, mm, dd := t.Date()
		hh, mi, ss := t.Clock()
		nanos := 0
		if n, okk := mapInt(m, "nanosecond"); okk {
			nanos += int(n)
		}
		if n, okk := mapInt(m, "microsecond"); okk {
			nanos += int(n) * 1000
		}
		if n, okk := mapInt(m, "millisecond"); okk {
			nanos += int(n) * 1000000
		}
		if v, okk := mapInt(m, "hour"); okk {
			hh = int(v)
		}
		if v, okk := mapInt(m, "minute"); okk {
			mi = int(v)
		}
		if v, okk := mapInt(m, "second"); okk {
			ss = int(v)
		}
		ok = true
		return neo4jWallClockDate(yy, mm, dd, hh, mi, ss, nanos, loc), nil
	}
	if od, okk := mapInt(m, "ordinalDay"); okk {
		t := time.Date(year, 1, 1, 0, 0, 0, 0, loc).AddDate(0, 0, int(od)-1)
		yy, mm, dd := t.Date()
		year, month, day = yy, int(mm), dd
		ok = true
	}
	if q, okk := mapInt(m, "quarter"); okk {
		doq, _ := mapInt(m, "dayOfQuarter")
		if doq < 1 {
			doq = 1
		}
		start := time.Date(year, time.Month((int(q)-1)*3+1), 1, 0, 0, 0, 0, loc)
		t := start.AddDate(0, 0, int(doq)-1)
		yy, mm, dd := t.Date()
		year, month, day = yy, int(mm), dd
		ok = true
	}
	if v, okk := intVal(m["month"]); okk {
		month = int(v)
	}
	if v, okk := intVal(m["day"]); okk {
		day = int(v)
	}
	if v, okk := intVal(m["hour"]); okk {
		hour = int(v)
	}
	if v, okk := intVal(m["minute"]); okk {
		min = int(v)
	}
	if v, okk := intVal(m["second"]); okk {
		sec = int(v)
	}
	nanos := 0
	if v, okk := intVal(m["nanosecond"]); okk {
		nanos += int(v)
	}
	if v, okk := intVal(m["microsecond"]); okk {
		nanos += int(v) * 1000
	}
	if v, okk := intVal(m["millisecond"]); okk {
		nanos += int(v) * 1000000
	}
	_ = ok
	return neo4jWallClockDate(year, time.Month(month), day, hour, min, sec, nanos, loc), nil
}
