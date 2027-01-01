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
	if len(args) == 2 {
		input, pattern, err := patternArguments(args)
		if _, isMap := args[0].(map[string]any); err == errPatternNeedsText && !isMap {
			err = errWrongCall
		}
		if err != nil {
			return nil, err
		}
		return parseDurationWithPattern(input, pattern)
	}
	if s, ok := args[0].(string); ok {
		return parseDuration(s)
	}
	if m, ok := args[0].(map[string]any); ok {
		return durationFromMap(m)
	}
	return nil, errWrongCall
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
