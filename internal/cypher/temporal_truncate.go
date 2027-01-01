package cypher

import (
	"maps"
	"slices"
	"strings"
	"time"
)

// truncationUnits are the units of truncate(), from the largest one.
var truncationUnits = []string{
	"millennium", "century", "decade", "year", "weekYear", "quarter", "month", "week", "day",
	"hour", "minute", "second", "millisecond", "microsecond",
}

// truncationUnitsInErrors are the names that errors give these units.
var truncationUnitsInErrors = []string{
	"Millennia", "Centuries", "Decades", "Years", "WeekBasedYears", "QuarterYears", "Months", "Weeks", "Days",
	"Hours", "Minutes", "Seconds", "Millis", "Micros",
}

// truncateTemporal is date.truncate(unit, value, fields) and the same function
// of the other types. The fields replace those of the truncated value.
func truncateTemporal(c *EvalCtx, function string, args []any) (any, error) {
	if len(args) == 1 {
		args = []any{args[0], temporalNow(function, c.now)}
	}
	if len(args) < 2 || len(args) > 3 {
		return nil, argumentError("%s.truncate() takes one to three arguments", function)
	}
	var fields map[string]any
	unit, isText := args[0].(string)
	isMap := len(args) < 3 || args[2] == nil
	if !isMap {
		var err error
		fields, err = copiedProperties(args[2])
		isMap = err == nil
	}
	if !isText && args[0] != nil {
		return nil, cannotCoerce(args[0], "String")
	}
	if !isMap {
		return nil, cannotCoerce(args[2], "Map")
	}
	source := temporalTime(args[1])
	if !isText || source == nil {
		return nil, errWrongCall
	}
	if !slices.Contains(truncationUnits, unit) {
		return nil, argumentError("Unsupported unit: %s", unit)
	}
	if err := checkTruncation(function, unit, args[1]); err != nil {
		return nil, err
	}

	truncated := truncateTime(atUTC(*source), unit)
	fields = maps.Clone(fields)
	if fields == nil {
		fields = map[string]any{}
	}
	// Fields smaller than a truncated millisecond or microsecond add to it.
	for key, value := range fields {
		var size time.Duration
		name := strings.ToLower(key)
		switch {
		case name == "nanosecond" && (unit == "millisecond" || unit == "microsecond"):
			size = time.Nanosecond
		case name == "microsecond" && unit == "millisecond":
			size = time.Microsecond
		default:
			continue
		}
		number, err := temporalFields{name: value}.number(name, 0, 0, 999, strings.ToUpper(name[:1])+name[1:])
		if err != nil {
			return nil, err
		}
		truncated = truncated.Add(time.Duration(number) * size)
		delete(fields, key)
	}

	zoned := isZonedTemporal(args[1])
	for key := range fields {
		// A given zone replaces that of the value: the local time stays.
		zoned = zoned && !strings.EqualFold(key, "timezone")
	}
	switch function {
	case "date":
		fields["date"] = DateValue{t: truncated}
	case "localdatetime":
		fields["datetime"] = LocalDateTimeValue{t: truncated}
	case "localtime":
		fields["time"] = LocalTimeValue{t: truncated}
	case "datetime":
		fields["datetime"] = LocalDateTimeValue{t: truncated}
		if zoned {
			fields["datetime"] = DateTimeValue{t: reinterpretWallClock(truncated, source.Location())}
		}
	case "time":
		fields["time"] = LocalTimeValue{t: truncated}
		if zoned {
			_, offset := source.Zone()
			fields["time"] = TimeValue{t: reinterpretWallClock(truncated, fixedZone(offset))}
		}
	}
	return temporalFromMap(c, function, fields)
}

// checkTruncation reports a unit or a value that does not fit the result.
func checkTruncation(function, unit string, value any) error {
	_, isDate := value.(DateValue)
	index := slices.Index(truncationUnits, unit)
	name := truncationUnitsInErrors[index]
	needsClock := index > slices.Index(truncationUnits, "day")
	if function == "time" || function == "localtime" {
		if isDate {
			return noTime(function, value)
		}
		if !needsClock && unit != "day" {
			return describeError(typeError("Unit is too large to be used for truncation"), "22000", "22N11", name)
		}
		return nil
	}
	if needsClock && function != "date" && (isDate || !hasDateComponents(value)) {
		names := temporalNamesOf[function]
		return unavailable(names.valueType, value, "Cannot truncate %v to %s with a time based unit.", value, names.words)
	}
	if !hasDateComponents(value) {
		return noDate(value)
	}
	if needsClock && function == "date" {
		return unavailable(name, value, "Unit too small for truncation: %s", name)
	}
	return nil
}

// truncateTime returns the start of the unit that has the UTC time t.
func truncateTime(t time.Time, unit string) time.Time {
	year, month, day := t.Date()
	start := func(year int, month time.Month, day int) time.Time {
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	}
	switch unit {
	case "millennium":
		return start(year/1000*1000, 1, 1)
	case "century":
		return start(year/100*100, 1, 1)
	case "decade":
		return start(year/10*10, 1, 1)
	case "year":
		return start(year, 1, 1)
	case "weekYear":
		return isoWeekDate(isoYear(t), 1, 1)
	case "quarter":
		return start(year, (month-1)/3*3+1, 1)
	case "month":
		return start(year, month, 1)
	case "week":
		return start(year, month, day+1-isoWeekday(t))
	case "day":
		return start(year, month, day)
	}
	hour, minute, second := t.Clock()
	nanosecond := t.Nanosecond()
	switch unit {
	case "hour":
		minute, second, nanosecond = 0, 0, 0
	case "minute":
		second, nanosecond = 0, 0
	case "second":
		nanosecond = 0
	case "millisecond":
		nanosecond -= nanosecond % 1_000_000
	case "microsecond":
		nanosecond -= nanosecond % 1000
	}
	return time.Date(year, month, day, hour, minute, second, nanosecond, time.UTC)
}
