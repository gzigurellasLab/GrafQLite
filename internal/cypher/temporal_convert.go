package cypher

import (
	"fmt"
	"time"
)

// CallError marks a call with an argument of a type that the function does not
// take, found while the query runs.
type CallError struct{ message string }

func (e *CallError) Error() string { return "cypher: " + e.message }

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
		return nil, &CallError{fmt.Sprintf("Invalid call signature for %s(): the argument was %s", function, typeName(value))}
	}
	needsDate := function != "time" && function != "localtime"
	if needsDate && !hasDateComponents(value) {
		return nil, typeError("Cannot get the date of: %v", value)
	}
	if _, isDate := value.(DateValue); isDate && function != "date" {
		return nil, typeError("Cannot get the time of: %v", value)
	}
	switch function {
	case "date":
		return dateValue(*source), nil
	case "datetime":
		return DateTimeValue{t: *source}, nil
	case "localdatetime":
		return localDateTimeValue(*source), nil
	case "time":
		return TimeValue{t: *source}, nil
	default:
		return localTimeValue(*source), nil
	}
}
