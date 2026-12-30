package cypher

import (
	"fmt"
	"strings"
	"time"
)

func isTemporalClockFunction(name string) bool {
	base := strings.SplitN(name, ".", 2)[0]
	switch base {
	case "date", "datetime", "localdatetime", "localtime", "time":
	default:
		return false
	}
	for _, clock := range []string{".transaction", ".statement", ".realtime"} {
		if strings.HasSuffix(name, clock) {
			return true
		}
	}
	return false
}

func fnTemporalClock(ctx *EvalCtx, name string, args []any) (any, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("cypher: %s() takes zero or one timezone argument", name)
	}
	now := ctx.now
	switch {
	case strings.HasSuffix(name, ".transaction"):
		now = ctx.txNow
	case strings.HasSuffix(name, ".realtime"):
		now = time.Now().UTC()
	}
	if len(args) == 1 {
		if args[0] == nil {
			return nil, nil
		}
		location, ok := timezoneFromValue(args[0])
		if !ok {
			return nil, fmt.Errorf("cypher: %s() timezone must be a valid timezone string", name)
		}
		now = now.In(location)
	}
	clockContext := *ctx
	clockContext.now = now
	base := strings.SplitN(name, ".", 2)[0]
	switch base {
	case "date":
		return fnDate(&clockContext, nil)
	case "datetime":
		return fnDateTime(&clockContext, nil)
	case "localdatetime":
		return fnLocalDateTime(&clockContext, nil)
	case "localtime":
		return fnLocalTime(&clockContext, nil)
	case "time":
		return fnTime(&clockContext, nil)
	default:
		return nil, fmt.Errorf("cypher: unsupported temporal clock function %q", name)
	}
}

func timezoneFromValue(value any) (*time.Location, bool) {
	name, ok := value.(string)
	if !ok {
		return nil, false
	}
	if name == "Z" || strings.EqualFold(name, "UTC") {
		return time.UTC, true
	}
	if len(name) > 0 && (name[0] == '+' || name[0] == '-') {
		if offset, ok := parseOffset(name); ok {
			return time.FixedZone("", offset), true
		}
	}
	location, err := time.LoadLocation(name)
	return location, err == nil
}

func fnDate(c *EvalCtx, args []any) (any, error) {
	if len(args) > 0 && args[0] == nil || len(args) > 1 && args[1] == nil {
		return nil, nil
	}
	if len(args) > 2 {
		return nil, fmt.Errorf("cypher: date() takes zero, one, or two arguments")
	}
	if len(args) == 0 {
		return dateValue(c.now), nil
	}
	if len(args) == 2 {
		if !isCypher25Language(c) {
			return nil, fmt.Errorf("cypher: date(input, pattern) requires Cypher 25")
		}
		input, inputOK := args[0].(string)
		pattern, patternOK := args[1].(string)
		if !inputOK || !patternOK {
			return nil, fmt.Errorf("cypher: date() with a pattern requires string input and pattern")
		}
		return parseDateWithPattern(input, pattern)
	}
	switch input := args[0].(type) {
	case string:
		return parseDate(input)
	case map[string]any:
		return temporalFromMap(c, "date", input)
	}
	return temporalFrom("date", args[0])
}

func fnDateTime(c *EvalCtx, args []any) (any, error) {
	if len(args) > 0 && args[0] == nil || len(args) > 1 && args[1] == nil {
		return nil, nil
	}
	if len(args) > 2 {
		return nil, fmt.Errorf("cypher: datetime() takes zero, one, or two arguments")
	}
	if len(args) == 2 {
		if !isCypher25Language(c) {
			return nil, fmt.Errorf("cypher: datetime(input, pattern) requires Cypher 25")
		}
		input, inputOK := args[0].(string)
		pattern, patternOK := args[1].(string)
		if !inputOK || !patternOK {
			return nil, fmt.Errorf("cypher: datetime() with a pattern requires string input and pattern")
		}
		return parseDateTimeWithPattern(input, pattern, false)
	}
	if len(args) == 0 {
		return DateTimeValue{t: c.now}, nil
	}
	if s, ok := args[0].(string); ok {
		if t, err := parseDateTimeString(s); err == nil {
			return DateTimeValue{t: t}, nil
		} else {
			return nil, err
		}
	}
	if m, ok := args[0].(map[string]any); ok {
		return temporalFromMap(c, "datetime", m)
	}
	return temporalFrom("datetime", args[0])
}

// timezoneFromMap reads the "timezone" key ("+01:00" or "Z") into a fixed
// zone, returning ok=false when absent or unparseable.
func timezoneFromMap(m map[string]any) (*time.Location, bool) {
	tz, ok := m["timezone"]
	if !ok {
		return nil, false
	}
	s, ok := tz.(string)
	if !ok {
		return nil, false
	}
	if s == "Z" || s == "z" {
		return time.UTC, true
	}
	// Fixed offset such as "+02:05" or "-02:05:07" (seconds optional).
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		if sec, ok := parseOffset(s); ok {
			return time.FixedZone("", sec), true
		}
	}
	// Named IANA zone, e.g. "Europe/Stockholm".
	if loc, err := time.LoadLocation(s); err == nil {
		return loc, true
	}
	return nil, false
}

func fnLocalDateTime(c *EvalCtx, args []any) (any, error) {
	if len(args) > 0 && args[0] == nil || len(args) > 1 && args[1] == nil {
		return nil, nil
	}
	if len(args) > 2 {
		return nil, fmt.Errorf("cypher: localdatetime() takes zero, one, or two arguments")
	}
	if len(args) == 2 {
		if !isCypher25Language(c) {
			return nil, fmt.Errorf("cypher: localdatetime(input, pattern) requires Cypher 25")
		}
		input, inputOK := args[0].(string)
		pattern, patternOK := args[1].(string)
		if !inputOK || !patternOK {
			return nil, fmt.Errorf("cypher: localdatetime() with a pattern requires string input and pattern")
		}
		return parseDateTimeWithPattern(input, pattern, true)
	}
	if len(args) == 0 {
		return localDateTimeValue(c.now), nil
	}
	if s, ok := args[0].(string); ok {
		if t, err := parseLocalDateTime(s); err == nil {
			return t, nil
		}
		if t, ok := parseISODateTime(s); ok {
			return LocalDateTimeValue{t: t}, nil
		}
		return nil, fmt.Errorf("cypher: invalid local datetime %q", s)
	}
	if m, ok := args[0].(map[string]any); ok {
		return temporalFromMap(c, "localdatetime", m)
	}
	return temporalFrom("localdatetime", args[0])
}

func fnTime(c *EvalCtx, args []any) (any, error) {
	if len(args) > 0 && args[0] == nil || len(args) > 1 && args[1] == nil {
		return nil, nil
	}
	if len(args) > 2 {
		return nil, fmt.Errorf("cypher: time() takes zero, one, or two arguments")
	}
	if len(args) == 2 {
		if !isCypher25Language(c) {
			return nil, fmt.Errorf("cypher: time(input, pattern) requires Cypher 25")
		}
		input, inputOK := args[0].(string)
		pattern, patternOK := args[1].(string)
		if !inputOK || !patternOK {
			return nil, fmt.Errorf("cypher: time() with a pattern requires string input and pattern")
		}
		return parseTimeWithPattern(input, pattern, false)
	}
	if len(args) == 0 {
		return TimeValue{t: c.now}, nil
	}
	if s, ok := args[0].(string); ok {
		if t, ok := parseClockString(s, true); ok {
			return TimeValue{t: t}, nil
		}
		return nil, fmt.Errorf("cypher: invalid time %q", s)
	}
	if m, ok := args[0].(map[string]any); ok {
		return temporalFromMap(c, "time", m)
	}
	return temporalFrom("time", args[0])
}

// isZonedTemporal reports whether a temporal value carries a timezone, so that
// re-zoning converts its instant (as opposed to a local value whose wall clock
// is reinterpreted). Mirrors Neo4j: time/datetime are zoned; date/localtime/
// localdatetime are not.
func isZonedTemporal(v any) bool {
	switch v.(type) {
	case TimeValue, DateTimeValue:
		return true
	default:
		return false
	}
}

func fnLocalTime(c *EvalCtx, args []any) (any, error) {
	if len(args) > 0 && args[0] == nil || len(args) > 1 && args[1] == nil {
		return nil, nil
	}
	if len(args) > 2 {
		return nil, fmt.Errorf("cypher: localtime() takes zero, one, or two arguments")
	}
	if len(args) == 2 {
		if !isCypher25Language(c) {
			return nil, fmt.Errorf("cypher: localtime(input, pattern) requires Cypher 25")
		}
		input, inputOK := args[0].(string)
		pattern, patternOK := args[1].(string)
		if !inputOK || !patternOK {
			return nil, fmt.Errorf("cypher: localtime() with a pattern requires string input and pattern")
		}
		return parseTimeWithPattern(input, pattern, true)
	}
	if len(args) == 0 {
		return localTimeValue(c.now), nil
	}
	if s, ok := args[0].(string); ok {
		if t, ok := parseClockString(s, false); ok {
			return LocalTimeValue{t: t}, nil
		}
		return nil, fmt.Errorf("cypher: invalid localtime %q", s)
	}
	if m, ok := args[0].(map[string]any); ok {
		return temporalFromMap(c, "localtime", m)
	}
	return temporalFrom("localtime", args[0])
}
