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
