package cypher

import (
	"fmt"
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
		return nil, &CallError{fmt.Sprintf("Invalid call signature for duration.in%s(): the arguments were %s, %s", unit, typeName(args[0]), typeName(args[1]))}
	}
	from, to := comparableTimes(args, *a, *b)
	switch unit {
	case "months":
		months, _ := monthsBetween(from, to)
		return DurationValue{Months: months}, nil
	case "days":
		if !hasDateComponents(args[0]) && !hasDateComponents(args[1]) {
			return DurationValue{}, nil
		}
		days, _ := daysBetween(from, to)
		return DurationValue{Days: days}, nil
	default:
		return elapsed(from, to), nil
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
		return a, b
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
	numbers, err := epochNumbers("datetime.fromepoch", args)
	if err != nil {
		return nil, err
	}
	seconds, nanoseconds := numbers[0], numbers[1]
	if nanoseconds < 0 || nanoseconds > 999_999_999 {
		return nil, argumentError("Invalid nanosecond: %d", nanoseconds)
	}
	return epochDateTime(seconds, nanoseconds)
}

// fnDateTimeFromEpochMillis builds a UTC zoned date-time from epoch milliseconds:
// datetime.fromepochmillis(millis).
func fnDateTimeFromEpochMillis(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: fromepochmillis() takes one argument")
	}
	numbers, err := epochNumbers("datetime.fromepochmillis", args)
	if err != nil {
		return nil, err
	}
	return DateTimeValue{t: time.UnixMilli(numbers[0]).UTC()}, nil
}

// epochNumbers returns the arguments, which must be INTEGER values. A FLOAT and
// null have the error of a wrong call, and other types have a type error.
func epochNumbers(function string, args []any) ([]int64, error) {
	numbers := make([]int64, len(args))
	for i, arg := range args {
		switch arg := arg.(type) {
		case int64:
			numbers[i] = arg
		case nil, float64:
			return nil, &CallError{fmt.Sprintf("Invalid call signature for %s(): the argument was %s", function, typeName(arg))}
		default:
			return nil, typeError("Can't coerce `%s` to Number", typeName(arg))
		}
	}
	return numbers, nil
}

// epochDateTime returns an instant in UTC, if its year is one that a DATETIME
// can have.
func epochDateTime(seconds, nanoseconds int64) (any, error) {
	first := time.Date(-maxTemporalYear, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	last := time.Date(maxTemporalYear, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
	if seconds < first || seconds > last {
		return nil, wrongFieldValue("epochSeconds", "Instant exceeds minimum or maximum instant")
	}
	return DateTimeValue{t: time.Unix(seconds, nanoseconds).UTC()}, nil
}

func fnDurationBetween(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: duration.between() requires two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	for _, v := range args {
		if temporalTime(v) == nil {
			return nil, &CallError{fmt.Sprintf("Invalid call signature for duration.between(): the arguments were %s, %s", typeName(args[0]), typeName(args[1]))}
		}
	}
	a := temporalTime(args[0])
	b := temporalTime(args[1])
	from, to := comparableTimes(args, *a, *b)
	if !hasDateComponents(args[0]) || !hasDateComponents(args[1]) {
		return elapsed(from, to), nil
	}
	months, from := monthsBetween(from, to)
	days, from := daysBetween(from, to)
	between := elapsed(from, to)
	between.Months, between.Days = months, days
	return between, nil
}

// comparableTimes gives the two values of a duration function a common date
// and time zone.
func comparableTimes(args []any, a, b time.Time) (time.Time, time.Time) {
	from, to := alignTimeDates(args[0], args[1], &a, &b)
	from, to = alignZones(args, from, to)
	return *from, to.In(from.Location())
}

// monthsBetween returns the whole months from one time to the other, and the
// first time moved by them.
func monthsBetween(from, to time.Time) (int64, time.Time) {
	start, end := wallClock(from), wallClock(to)
	year, month, day := lastWholeDay(start, end).Date()
	firstYear, firstMonth, firstDay := start.Date()
	months := (int64(year)-int64(firstYear))*12 + int64(month) - int64(firstMonth)
	switch {
	case months > 0 && day < firstDay:
		months--
	case months < 0 && day > firstDay:
		months++
	}
	if months == 0 {
		return 0, from
	}
	first := time.Date(firstYear, firstMonth+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
	firstDay = min(firstDay, daysInMonth(first.Year(), first.Month()))
	hour, minute, second := start.Clock()
	return months, moveWallClock(from, time.Date(first.Year(), first.Month(), firstDay, hour, minute, second, start.Nanosecond(), time.UTC))
}

// daysBetween returns the whole days of the calendar from one time to the
// other, and the first time moved by them.
func daysBetween(from, to time.Time) (int64, time.Time) {
	start, end := wallClock(from), wallClock(to)
	last := lastWholeDay(start, end)
	days := absoluteDays(last.Date()) - absoluteDays(start.Date())
	if days == 0 {
		return 0, from
	}
	return days, moveWallClock(from, start.AddDate(0, 0, int(days)))
}

// lastWholeDay moves the end by a day toward the start, if the time of day
// says that the last day between them is not complete.
func lastWholeDay(start, end time.Time) time.Time {
	timeOfDay := func(t time.Time) int64 { return clockSeconds(&t)*1e9 + int64(t.Nanosecond()) }
	startDay, endDay := absoluteDays(start.Date()), absoluteDays(end.Date())
	switch {
	case endDay > startDay && timeOfDay(end) < timeOfDay(start):
		return end.AddDate(0, 0, -1)
	case endDay < startDay && timeOfDay(end) > timeOfDay(start):
		return end.AddDate(0, 0, 1)
	}
	return end
}

// wallClock returns what the clock and the calendar show, as a time in UTC.
func wallClock(t time.Time) time.Time {
	year, month, day := t.Date()
	hour, minute, second := t.Clock()
	return time.Date(year, month, day, hour, minute, second, t.Nanosecond(), time.UTC)
}

// moveWallClock sets what the clock and the calendar show. The offset stays the
// same if the time zone has it then.
func moveWallClock(t, wall time.Time) time.Time {
	_, offset := t.Zone()
	moved := wall.Add(-time.Duration(offset) * time.Second).In(t.Location())
	if wallClock(moved).Equal(wall) {
		return moved
	}
	return reinterpretWallClock(wall, t.Location())
}

// elapsed returns the exact time from one instant to the other.
func elapsed(from, to time.Time) DurationValue {
	duration := DurationValue{Seconds: to.Unix() - from.Unix(), Nanos: int64(to.Nanosecond() - from.Nanosecond())}
	if duration.Nanos < 0 {
		duration.Nanos += 1e9
		duration.Seconds--
	}
	return duration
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
		return nil, typeError("to%sList() requires a list", kind)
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
		return fnToBoolean([]any{v})
	case "float":
		return fnToFloat([]any{v})
	case "integer":
		return fnToInteger([]any{v})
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
		return nil, typeError("expected a list, got %s", describe(args[0]))
	}
	return l, nil
}

func asList(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, typeError("expected a list, got %s", describe(v))
	}
	return l, nil
}
