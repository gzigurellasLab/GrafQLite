package cypher

import "time"

// dateValue, localDateTimeValue and localTimeValue keep what a time shows in
// its own zone. Local values are anchored to UTC.
func dateValue(t time.Time) DateValue {
	year, month, day := t.Date()
	return DateValue{t: time.Date(year, month, day, 0, 0, 0, 0, time.UTC)}
}

func localDateTimeValue(t time.Time) LocalDateTimeValue {
	return LocalDateTimeValue{t: atUTC(t)}
}

func localTimeValue(t time.Time) LocalTimeValue { return LocalTimeValue{t: atUTC(t)} }

// timeValue returns the time of day with the offset at that moment. A time has
// no date, so it cannot keep the name of a zone whose offset changes.
func timeValue(t time.Time) TimeValue {
	_, offset := t.Zone()
	return TimeValue{t: t.In(fixedZone(offset))}
}

func atUTC(t time.Time) time.Time { return atOffset(t, time.UTC) }

// atOffset returns the same local time in a zone that always has one offset.
func atOffset(t time.Time, zone *time.Location) time.Time {
	year, month, day := t.Date()
	hour, minute, second := t.Clock()
	return time.Date(year, month, day, hour, minute, second, t.Nanosecond(), zone)
}

// temporalFrom converts a temporal value to the type that a function such as
// localdatetime() returns. Like in Neo4j it keeps the local date and time, and
// fails when the value does not have a part that the result needs.
func temporalFrom(function string, value any) (any, error) {
	source := temporalTime(value)
	if source == nil {
		return nil, errWrongCall
	}
	_, isDate := value.(DateValue)
	if function == "datetime" && (isDate || !hasDateComponents(value)) {
		return nil, unavailable("ZONED DATETIME", value, "Cannot select datetime from: %v", value)
	}
	needsDate := function != "time" && function != "localtime"
	if needsDate && !hasDateComponents(value) {
		return nil, noDate(value)
	}
	if isDate && function != "date" {
		return nil, noTime(function, value)
	}
	if zoned := function == "datetime" || function == "time"; zoned && !isZonedTemporal(value) {
		here := reinterpretWallClock(*source, defaultZone(function))
		source = &here
	}
	switch function {
	case "date":
		return dateValue(*source), nil
	case "datetime":
		return DateTimeValue{t: *source}, nil
	case "localdatetime":
		return localDateTimeValue(*source), nil
	case "time":
		return timeValue(*source), nil
	default:
		return localTimeValue(*source), nil
	}
}
