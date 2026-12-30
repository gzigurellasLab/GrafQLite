package cypher

import (
	"fmt"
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
		return durationFromMap(m)
	}
	return nil, &CallError{"Invalid call signature for duration(): the argument was " + typeName(args[0])}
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
