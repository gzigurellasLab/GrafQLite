package cypher

import (
	"fmt"
	"math"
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
		return DateValue{t: c.now}, nil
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
	if m, ok := args[0].(map[string]any); ok {
		if err := validateTemporalMap(m, "No such field", "year", "month", "day", "week", "dayOfWeek", "ordinalDay", "quarter", "dayOfQuarter", "date", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		for _, key := range []string{"epochSeconds", "epochMillis"} {
			if _, exists := m[key]; exists {
				return nil, fmt.Errorf("cypher: Not supported: %s", key)
			}
		}
	}
	return dateFromArg(args[0])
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
		if err := validateTemporalMap(m, "No such field", "year", "month", "day", "week", "dayOfWeek", "ordinalDay", "quarter", "dayOfQuarter", "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "timezone", "date", "datetime", "localdatetime", "time", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		loc := time.UTC
		if lz, okk := timezoneFromMap(m); okk {
			loc = lz
		}
		if t, okk, err := epochFromMap(m, loc); okk {
			if err != nil {
				return nil, err
			}
			return DateTimeValue{t: t}, nil
		}
		t, err := buildDateTimeFromMap(m, loc, true)
		if err != nil {
			return nil, err
		}
		return DateTimeValue{t: t}, nil
	}
	// Promote another temporal value.
	if tv := temporalTime(args[0]); tv != nil {
		return DateTimeValue{t: *tv}, nil
	}
	if d, ok := args[0].(DateValue); ok {
		return DateTimeValue{t: time.Date(d.t.Year(), d.t.Month(), d.t.Day(), 0, 0, 0, 0, time.UTC)}, nil
	}
	return nil, fmt.Errorf("cypher: datetime() requires a string or map")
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
		return LocalDateTimeValue{t: c.now}, nil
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
		if err := validateTemporalMap(m, "No such field", "year", "month", "day", "week", "dayOfWeek", "ordinalDay", "quarter", "dayOfQuarter", "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "date", "datetime", "localdatetime", "time", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		for _, key := range []string{"epochSeconds", "epochMillis"} {
			if _, exists := m[key]; exists {
				return nil, fmt.Errorf("cypher: Not supported: %s", key)
			}
		}
		if t, okk, err := epochFromMap(m, time.UTC); okk {
			if err != nil {
				return nil, err
			}
			return LocalDateTimeValue{t: t.UTC()}, nil
		}
		t, err := buildDateTimeFromMap(m, time.UTC, false)
		if err != nil {
			return nil, err
		}
		return LocalDateTimeValue{t: t}, nil
	}
	if tv := temporalTime(args[0]); tv != nil {
		return LocalDateTimeValue{t: *tv}, nil
	}
	return nil, fmt.Errorf("cypher: localdatetime() requires a string or map")
}

// epochFromMap implements the epoch-based map constructors accepted by
// Neo4j's datetime/localdatetime functions. It returns ok=false when the map
// has no epoch key, allowing ordinary component construction to continue.
func epochFromMap(m map[string]any, loc *time.Location) (t time.Time, ok bool, err error) {
	extraNanos := int64(0)
	if value, ok := mapInt(m, "millisecond"); ok {
		extraNanos += value * 1_000_000
	}
	if value, ok := mapInt(m, "microsecond"); ok {
		extraNanos += value * 1_000
	}
	if value, ok := mapInt(m, "nanosecond"); ok {
		extraNanos += value
	}
	key := ""
	for _, candidate := range []string{"epochSeconds", "epochMillis"} {
		if _, exists := m[candidate]; exists {
			if key != "" {
				return time.Time{}, true, fmt.Errorf("cypher: epochSeconds and epochMillis are mutually exclusive")
			}
			key = candidate
		}
	}
	if key == "" {
		return time.Time{}, false, nil
	}
	if integer, isInteger := m[key].(int64); isInteger {
		if key == "epochMillis" {
			seconds := integer / 1000
			remainder := integer % 1000
			if remainder < 0 {
				seconds--
				remainder += 1000
			}
			if loc == nil {
				loc = time.UTC
			}
			return time.Unix(seconds, remainder*1_000_000+extraNanos).In(loc), true, nil
		}
		if loc == nil {
			loc = time.UTC
		}
		return time.Unix(integer, extraNanos).In(loc), true, nil
	}
	if integer, isInteger := m[key].(int); isInteger {
		return epochFromMap(map[string]any{key: int64(integer)}, loc)
	}
	value, ok := floatVal(m[key])
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
		return time.Time{}, true, fmt.Errorf("cypher: %s must be numeric", key)
	}
	var seconds float64
	if key == "epochMillis" {
		seconds = value / 1000
	} else {
		seconds = value
	}
	whole := math.Floor(seconds)
	nanos := int64(math.Round((seconds - whole) * 1e9))
	if nanos >= 1_000_000_000 {
		whole++
		nanos -= 1_000_000_000
	}
	if whole < math.MinInt64 || whole > math.MaxInt64 {
		return time.Time{}, true, fmt.Errorf("cypher: epoch value is out of range")
	}
	if loc == nil {
		loc = time.UTC
	}
	return time.Unix(int64(whole), nanos+extraNanos).In(loc), true, nil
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
		if err := validateTemporalMap(m, "No such field", "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "timezone", "time", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		for _, key := range []string{"epochSeconds", "epochMillis"} {
			if _, exists := m[key]; exists {
				return nil, fmt.Errorf("cypher: Not supported: %s", key)
			}
		}
		loc := time.UTC
		if lz, okk := timezoneFromMap(m); okk {
			loc = lz
		}
		loc = timeLocationOnStatementDate(m, loc, c.now)
		t, err := timeFromComponentsLoc(m, loc)
		if err != nil {
			return nil, err
		}
		// {time: <temporal>} provides a base for overrides. A zoned base is
		// converted to a new timezone (instant conversion); a local base is
		// reinterpreted in the new timezone (wall clock).
		if base, okk := m["time"]; okk {
			if bt := temporalTime(base); bt != nil {
				t = applyTimeOverrides(m, *bt)
				if _, hasTZ := m["timezone"]; hasTZ {
					if isZonedTemporal(base) {
						t = t.In(loc)
					} else {
						t = reinterpretWallClock(t, loc)
					}
				} else {
					t = t.In(t.Location())
				}
			}
		}
		return TimeValue{t: t}, nil
	}
	if tv := temporalTime(args[0]); tv != nil {
		return TimeValue{t: *tv}, nil
	}
	return nil, fmt.Errorf("cypher: time() takes zero or one argument")
}

func timeLocationOnStatementDate(components map[string]any, location *time.Location, statementNow time.Time) *time.Location {
	if _, hasTimezone := components["timezone"]; !hasTimezone {
		return location
	}
	if location == nil {
		location = time.UTC
	}
	// A zoned TIME has no date component, but an IANA timezone's offset is
	// date-dependent. Resolve the offset against today's date in that zone, then
	// keep only that fixed offset because a TIME value itself has no date.
	localNow := statementNow.In(location)
	_, offset := localNow.Zone()
	return time.FixedZone("", offset)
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
		return LocalTimeValue{t: c.now}, nil
	}
	if s, ok := args[0].(string); ok {
		if t, ok := parseClockString(s, false); ok {
			return LocalTimeValue{t: t}, nil
		}
		return nil, fmt.Errorf("cypher: invalid localtime %q", s)
	}
	if m, ok := args[0].(map[string]any); ok {
		for key := range m {
			switch key {
			case "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "time":
			default:
				return nil, fmt.Errorf("cypher: No such field: %s", key)
			}
		}
		t, err := timeFromComponents(m)
		if err != nil {
			return nil, err
		}
		// {time: <temporal>} provides a base for overrides.
		if base, okk := m["time"]; okk {
			if bt := temporalTime(base); bt != nil {
				t = applyTimeOverrides(m, *bt)
			}
		}
		return LocalTimeValue{t: t}, nil
	}
	if tv := temporalTime(args[0]); tv != nil {
		return LocalTimeValue{t: *tv}, nil
	}
	return nil, fmt.Errorf("cypher: localtime() requires a string or map")
}
