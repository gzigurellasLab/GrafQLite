package cypher

import (
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// component returns a field of a temporal value or a point, such as date.year,
// duration.days or point.x. The names ignore the case.
func component(value any, name string) (any, error) {
	switch v := value.(type) {
	case DurationValue:
		if read, ok := durationComponents[strings.ToLower(name)]; ok {
			// The nanoseconds are never negative: -0.5 seconds are -1 second and
			// 500,000,000 nanoseconds.
			if v.Nanos < 0 {
				v.Seconds--
				v.Nanos += 1_000_000_000
			}
			return read(v), nil
		}
	case PointValue:
		return pointComponent(v, name)
	default:
		return dateOrTimeComponent(value, name)
	}
	return nil, noSuchComponent("DURATION", name)
}

var (
	dateComponents = map[string]func(time.Time) int{
		"year":         time.Time.Year,
		"quarter":      func(t time.Time) int { return (int(t.Month())-1)/3 + 1 },
		"month":        func(t time.Time) int { return int(t.Month()) },
		"week":         func(t time.Time) int { _, week := t.ISOWeek(); return week },
		"weekyear":     func(t time.Time) int { year, _ := t.ISOWeek(); return year },
		"dayofquarter": dayOfQuarter,
		"quarterday":   dayOfQuarter,
		"day":          time.Time.Day,
		"ordinalday":   time.Time.YearDay,
		"dayofweek":    neo4jWeekDay,
		"weekday":      neo4jWeekDay,
	}
	timeComponents = map[string]func(time.Time) int{
		"hour":        time.Time.Hour,
		"minute":      time.Time.Minute,
		"second":      time.Time.Second,
		"millisecond": func(t time.Time) int { return t.Nanosecond() / 1_000_000 },
		"microsecond": func(t time.Time) int { return t.Nanosecond() / 1_000 },
		"nanosecond":  time.Time.Nanosecond,
	}
	zoneComponents = map[string]func(time.Time) any{
		"timezone": func(t time.Time) any {
			if name := ZoneName(t); name != "" {
				return name
			}
			return formatOffset(zoneSeconds(t))
		},
		"offset":        func(t time.Time) any { return formatOffset(zoneSeconds(t)) },
		"offsetminutes": func(t time.Time) any { return int64(zoneSeconds(t) / 60) },
		"offsetseconds": func(t time.Time) any { return int64(zoneSeconds(t)) },
	}
	epochComponents = map[string]func(time.Time) any{
		// Neo4j drops the milliseconds of epochMillis, also before 1970.
		"epochseconds": func(t time.Time) any { return t.UnixMilli() / 1000 },
		"epochmillis":  func(t time.Time) any { return t.UnixMilli() },
	}
	// Months, days, and seconds are separate parts of a duration. Names with
	// "Of" give the rest within the larger unit.
	durationComponents = map[string]func(DurationValue) int64{
		"years":                func(d DurationValue) int64 { return d.Months / 12 },
		"quarters":             func(d DurationValue) int64 { return d.Months / 3 },
		"months":               func(d DurationValue) int64 { return d.Months },
		"weeks":                func(d DurationValue) int64 { return d.Days / 7 },
		"days":                 func(d DurationValue) int64 { return d.Days },
		"hours":                func(d DurationValue) int64 { return d.Seconds / 3600 },
		"minutes":              func(d DurationValue) int64 { return d.Seconds / 60 },
		"seconds":              func(d DurationValue) int64 { return d.Seconds },
		"milliseconds":         func(d DurationValue) int64 { return d.Seconds*1_000 + d.Nanos/1_000_000 },
		"microseconds":         func(d DurationValue) int64 { return d.Seconds*1_000_000 + d.Nanos/1_000 },
		"nanoseconds":          func(d DurationValue) int64 { return d.Seconds*1_000_000_000 + d.Nanos },
		"quartersofyear":       func(d DurationValue) int64 { return d.Months % 12 / 3 },
		"monthsofquarter":      func(d DurationValue) int64 { return d.Months % 3 },
		"monthsofyear":         func(d DurationValue) int64 { return d.Months % 12 },
		"daysofweek":           func(d DurationValue) int64 { return d.Days % 7 },
		"minutesofhour":        func(d DurationValue) int64 { return d.Seconds / 60 % 60 },
		"secondsofminute":      func(d DurationValue) int64 { return d.Seconds % 60 },
		"millisecondsofsecond": func(d DurationValue) int64 { return d.Nanos / 1_000_000 },
		"microsecondsofsecond": func(d DurationValue) int64 { return d.Nanos / 1_000 },
		"nanosecondsofsecond":  func(d DurationValue) int64 { return d.Nanos },
	}
)

// componentsInErrors are the names that errors give the components of a date or
// a time.
var componentsInErrors = map[string]string{
	"year": "Year", "quarter": "QuarterOfYear", "month": "MonthOfYear", "week": "WeekOfWeekBasedYear", "weekyear": "WeekBasedYear",
	"dayofquarter": "DayOfQuarter", "quarterday": "DayOfQuarter", "day": "DayOfMonth", "ordinalday": "DayOfYear",
	"dayofweek": "DayOfWeek", "weekday": "DayOfWeek", "hour": "HourOfDay", "minute": "MinuteOfHour", "second": "SecondOfMinute",
	"millisecond": "MilliOfSecond", "microsecond": "MicroOfSecond", "nanosecond": "NanoOfSecond",
}

func unsupportedComponent(key string) error {
	name := componentsInErrors[key]
	return describeError(typeError("Unsupported field: %s", name), "22000", "22N11", name)
}

func noSuchComponent(kind, name string) error {
	return describeError(typeError("No such field: %s", name), "22G05", "22N15", name, kind)
}

func dayOfQuarter(t time.Time) int {
	first := time.Date(t.Year(), (t.Month()-1)/3*3+1, 1, 0, 0, 0, 0, time.UTC)
	return t.YearDay() - first.YearDay() + 1
}

// zoneSeconds returns the offset from UTC.
func zoneSeconds(t time.Time) int {
	_, offset := t.Zone()
	return offset
}

func dateOrTimeComponent(value any, name string) (any, error) {
	var hasDate, hasTime, hasZone bool
	var t time.Time
	switch v := value.(type) {
	case DateValue:
		t, hasDate = v.t, true
	case LocalDateTimeValue:
		t, hasDate, hasTime = v.t, true, true
	case DateTimeValue:
		t, hasDate, hasTime, hasZone = v.t, true, true, true
	case TimeValue:
		t, hasTime, hasZone = v.t, true, true
	case LocalTimeValue:
		t, hasTime = v.t, true
	}
	key := strings.ToLower(name)
	if read, ok := dateComponents[key]; ok {
		if !hasDate {
			return nil, unsupportedComponent(key)
		}
		return int64(read(t)), nil
	}
	if read, ok := timeComponents[key]; ok {
		if !hasTime {
			return nil, unsupportedComponent(key)
		}
		return int64(read(t)), nil
	}
	if read, ok := zoneComponents[key]; ok {
		if !hasZone {
			what := "offset"
			if key == "timezone" && !hasTime {
				what = "time zone"
			}
			return nil, unavailable("ZONED TIME/ZONED DATETIME", value, "Cannot get the %s of: %v", what, value)
		}
		return read(t), nil
	}
	if read, ok := epochComponents[key]; ok {
		if !hasDate || !hasZone {
			return nil, unavailable(name, value, "Epoch not supported.")
		}
		return read(t), nil
	}
	return nil, noSuchComponent("temporal", name)
}

// pointComponent has argument errors, where temporal values have type errors.
func pointComponent(p PointValue, name string) (any, error) {
	geographic := p.SRID == 4326 || p.SRID == 4979
	key := strings.ToLower(name)
	available := true
	var value any
	switch key {
	case "x", "longitude":
		value, available = p.X, key == "x" || geographic
	case "y", "latitude":
		value, available = p.Y, key == "y" || geographic
	case "z", "height":
		value, available = p.Z, p.HasZ && (key == "z" || geographic)
	case "crs":
		value = crsNames[p.SRID]
	case "srid":
		value = p.SRID
	default:
		return nil, &describedError{argumentError("No such field: %s", name), gqlstatus.New("22N11", name).
			Because("22N04", name, "coordinate", "'x', 'y', 'z', 'longitude', 'latitude', 'height', 'crs' or 'srid'")}
	}
	if !available {
		kind := "point"
		if !geographic && key != "z" {
			kind = "cartesian point"
		}
		return nil, wrongPoint("22N58", []any{key, "POINT"}, "Field: %s is not available on %s: %s", key, kind, neo4jStringify(p))
	}
	return value, nil
}
