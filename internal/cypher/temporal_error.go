package cypher

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// describedError adds the status of GQL to an error.
type describedError struct {
	err    error
	status *gqlstatus.Status
}

func (e *describedError) Error() string                { return e.err.Error() }
func (e *describedError) Unwrap() error                { return e.err }
func (e *describedError) GQLStatus() *gqlstatus.Status { return e.status }

// describeError adds the status with this code to an error. The cause tells more.
func describeError(err error, code, cause string, args ...any) error {
	return &describedError{err, gqlstatus.New(code).Because(cause, args...)}
}

// temporalNames are the names that errors give a temporal type.
type temporalNames struct{ words, title, valueType string }

var temporalNamesOf = map[string]temporalNames{
	"date":          {"date", "Date", "DATE"},
	"datetime":      {"date time", "DateTime", "ZONED DATETIME"},
	"localdatetime": {"local date time", "LocalDateTime", "LOCAL DATETIME"},
	"time":          {"time", "Time", "ZONED TIME"},
	"localtime":     {"local time", "LocalTime", "LOCAL TIME"},
	"duration":      {"duration", "Duration", "DURATION"},
}

// unreadableTemporal is the error for a text without the form of the type.
func unreadableTemporal(function, text string) error {
	title := temporalNamesOf[function].title
	return describeError(syntaxError(fmt.Errorf("cypher: Text cannot be parsed to a %s\n\"%s\"\n ^", title, text)),
		"22007", "22N36", text, title)
}

// shortMonth is the error for a date such as 2020-1, which could be a month or
// a day of the year.
func shortMonth(text string) error {
	return describeError(syntaxError(fmt.Errorf("cypher: Text cannot be parsed to a Date. Hint, year+month needs to have two digits for month "+
		"(e.g. 2015-02) and ordinal dates three digits (e.g. 2015-032).\n\"%s\"\n ^", text)), "22007", "22N35", text)
}

// unknownZone is the error for a name without a time zone. It shows where the
// longest part at the start ends that is a zone.
func unknownZone(name string) error {
	text, known := strings.ReplaceAll(name, " ", "_"), 0
	for end := len(text) - 1; end > 0 && known == 0; end-- {
		if knownZone(text[:end]) != nil {
			known = end
		}
	}
	problem := " at index 0"
	if known != 0 {
		problem = fmt.Sprintf(", unparsed text found at index %d", known)
	}
	return describeError(syntaxError(fmt.Errorf("cypher: Invalid value for TimeZone: Text '%s' could not be parsed%s\n\"%s\"\n%s^",
		text, problem, text, strings.Repeat(" ", utf8.RuneCountInString(text[:known])+1))), "22000", "22N11", name)
}

// missingField is the error for a map without a field that the others need.
func missingField(field, format string, args ...any) error {
	return describeError(argumentError(format, args...), "22007", "22N12", field)
}

func missingTemporalUnit() error {
	return describeError(argumentError("At least one temporal unit must be specified."), "22007", "22N30")
}

// wrongFieldValue is the error for a field with a value that it cannot have.
func wrongFieldValue(field, format string, args ...any) error {
	return describeError(argumentError(format, args...), "22007", "22N11", field)
}

// outOfRange is the error for a number outside the range that it can have.
func outOfRange(what string, low, high, value int64, format string, args ...any) error {
	return describeError(argumentError(format, args...), "22007", "22N03", what, "INTEGER", low, high, value)
}

// wrongFieldType is the error for a field with a value of another type.
func wrongFieldType(field string, value any) error {
	valueType := strings.ReplaceAll(valueTypeName(value), " NOT NULL", "")
	return describeError(typeError("Cannot assign %s of a %s.", field, valueType), "22G06", "22N40", field, valueType)
}

// unassignable is the error for a field that the value does not have.
func unassignable(field, target, format string, args ...any) error {
	return describeError(typeError(format, args...), "22G05", "22N40", field, target)
}

// selectedTogether is the error for fields that give the same part twice.
func selectedTogether(field, others string) error {
	return describeError(argumentError("%s cannot be selected together with %s.", field, others), "22007", "22N14", field, others)
}

// unselectable is the error for a value that is not of a temporal type.
func unselectable(function string, value any) error {
	names, text := temporalNamesOf[function], ValueText(value)
	shown := text
	switch value := value.(type) {
	case string:
		shown = "'" + value + "'"
	case bool, int64, float64:
		shown = OptionValueText(value)
	}
	return describeError(argumentError("Cannot construct %s from: %s", names.words, text), "22007", "22N25", names.valueType, shown)
}

// unavailable is the error for a value without the date or the time.
func unavailable(component string, value any, format string, args ...any) error {
	return describeError(typeError(format, args...), "22G05", "22N15", component, fmt.Sprint(value))
}

func noDate(value any) error {
	return unavailable("DATE", value, "Cannot get the date of: %v", value)
}

// noTime is the error of a function that needs the time.
func noTime(function string, value any) error {
	component := "ZONED TIME"
	if strings.HasPrefix(function, "local") {
		component = "LOCAL TIME"
	}
	return unavailable(component, value, "Cannot get the time of: %v", value)
}
