package cypher

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// temporalFields are the entries of the map in a call such as date({year: 2020}).
// The keys are in lower case, because Neo4j ignores the case of the names.
type temporalFields map[string]any

var (
	calendarFields  = []string{"month", "day"}
	weekFields      = []string{"week", "dayOfWeek"}
	quarterFields   = []string{"quarter", "dayOfQuarter"}
	ordinalFields   = []string{"ordinalDay"}
	dateFields      = slices.Concat([]string{"year"}, calendarFields, weekFields, quarterFields, ordinalFields)
	subsecondFields = []string{"millisecond", "microsecond", "nanosecond"}
	timeFields      = append([]string{"hour", "minute", "second"}, subsecondFields...)
	epochFields     = []string{"epochSeconds", "epochMillis"}
)

// temporalFieldNames has the name of each field by its lower case form.
var temporalFieldNames = func() map[string]string {
	names := map[string]string{}
	for _, name := range slices.Concat(dateFields, timeFields, epochFields, []string{"date", "time", "datetime", "timezone"}) {
		names[strings.ToLower(name)] = name
	}
	return names
}()

func (f temporalFields) has(names ...string) bool { return f.first(names) != "" }

// first returns the first of the names that the map has.
func (f temporalFields) first(names []string) string {
	for _, name := range names {
		if _, ok := f[strings.ToLower(name)]; ok {
			return name
		}
	}
	return ""
}

func (f temporalFields) get(name string) any { return f[strings.ToLower(name)] }

// number returns the value of a field in its range, the smallest one for null,
// and the fallback when the map does not have the field.
func (f temporalFields) number(name string, fallback, low, high int64, description string) (int, error) {
	value, ok := f[strings.ToLower(name)]
	if !ok {
		return int(fallback), nil
	}
	if value == nil {
		return int(max(low, 0)), nil
	}
	number, ok := value.(int64)
	if !ok {
		return 0, typeError("%s must be an integer value, but was %s", name, typeName(value))
	}
	if number < low || number > high {
		return 0, argumentError("Invalid value for %s (valid values %d - %d): %d", description, low, high, number)
	}
	return int(number), nil
}

// newTemporalFields checks the names of the fields for one of the functions.
func newTemporalFields(function string, m map[string]any) (temporalFields, error) {
	fields := make(temporalFields, len(m))
	for key, value := range m {
		name, known := temporalFieldNames[strings.ToLower(key)]
		if !known {
			return nil, argumentError("No such field: %s", key)
		}
		if fields.has(name) {
			return nil, argumentError("cannot re-assign %s", name)
		}
		fields[strings.ToLower(name)] = value
	}
	unsupported := map[string][]string{
		"date":          slices.Concat(timeFields, epochFields, []string{"time", "datetime"}),
		"time":          slices.Concat(dateFields, epochFields, []string{"date", "datetime"}),
		"localdatetime": epochFields,
	}
	unsupported["localtime"] = unsupported["time"]
	if name := fields.first(unsupported[function]); name != "" {
		return nil, typeError("Not supported: %s", name)
	}
	zoned := function == "datetime" || function == "time"
	if fields.has("timezone") && !zoned && len(fields) > 1 {
		return nil, typeError("Cannot assign time zone if also assigning other fields.")
	}
	return fields, fields.checkSelection()
}

// checkSelection rejects fields that give the date or the time twice.
func (f temporalFields) checkSelection() error {
	if f.has("datetime") && f.has("date", "time") {
		return argumentError("datetime cannot be selected together with date or time.")
	}
	if epoch := f.first(epochFields); epoch != "" {
		if f.has("epochSeconds") && f.has("epochMillis") {
			return argumentError("epochMillis cannot be selected together with epochSeconds.")
		}
		if other := f.first([]string{"datetime", "date", "time"}); other != "" {
			return argumentError("%s cannot be selected together with %s.", epoch, other)
		}
	}
	groups := []struct {
		name   string
		fields []string
	}{{"calendar", calendarFields}, {"week", weekFields}, {"quarter", quarterFields}, {"ordinal", ordinalFields}}
	used := ""
	for _, group := range groups {
		switch name := f.first(group.fields); {
		case name == "":
		case used != "":
			return typeError("Cannot assign %s to %s date.", name, used)
		default:
			used = group.name
		}
	}
	return nil
}

// temporalFromMap makes the value of date({…}), datetime({…}) and so on: the
// date and the time that the map selects, changed by its other fields.
func temporalFromMap(c *EvalCtx, function string, m map[string]any) (any, error) {
	if len(m) == 0 {
		return nil, argumentError("At least one temporal unit must be specified.")
	}
	fields, err := newTemporalFields(function, m)
	if err != nil {
		return nil, err
	}
	var zone *time.Location
	if fields.has("timezone") {
		if zone, err = temporalZone(fields.get("timezone")); err != nil {
			return nil, err
		}
		if len(fields) == 1 {
			return temporalNow(function, c.now.In(zone)), nil
		}
		if function == "time" {
			// A TIME has an offset only, that of the zone on the current day.
			_, offset := c.now.In(zone).Zone()
			zone = fixedZone(offset)
		}
	}

	selectedDate, selectedTime, err := fields.selected(function, zone)
	if err != nil {
		return nil, err
	}
	needsTime := function != "date"
	hasTime := selectedTime != nil || fields.has(timeFields...)
	date := time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	if function != "time" && function != "localtime" {
		if date, err = fields.date(selectedDate, hasTime); err != nil {
			return nil, err
		}
	}
	var hour, minute, second, nanosecond int
	if needsTime && hasTime {
		if hour, minute, second, nanosecond, err = fields.clock(selectedTime); err != nil {
			return nil, err
		}
	} else if function == "time" || function == "localtime" {
		return nil, argumentError("hour must be specified")
	}

	// A selected value with an offset keeps it, unless the map has a zone. The
	// result is then the same instant in that zone.
	source := zone
	if selectedTime != nil && selectedTime.zone != nil {
		source = selectedTime.zone
	}
	if source == nil || function == "localdatetime" || function == "localtime" {
		source = time.UTC
	}
	year, month, day := date.Date()
	result := neo4jWallClockDate(year, month, day, hour, minute, second, nanosecond, source)
	if zone != nil {
		result = result.In(zone)
	}
	return temporalNow(function, result), nil
}

func fixedZone(offset int) *time.Location {
	if offset == 0 {
		return time.UTC
	}
	return time.FixedZone("", offset)
}

// temporalNow returns what the clock of one of the functions shows at a time.
func temporalNow(function string, t time.Time) any {
	switch function {
	case "date":
		return dateValue(t)
	case "datetime":
		return DateTimeValue{t: t}
	case "localdatetime":
		return localDateTimeValue(t)
	case "time":
		return TimeValue{t: t}
	default:
		return localTimeValue(t)
	}
}

// selectedClock is the time that a map selects; zone is nil for a local one.
type selectedClock struct {
	time.Time
	zone *time.Location
}

// selected returns the date and the time that date, time, datetime or an epoch
// field selects, or nil.
func (f temporalFields) selected(function string, zone *time.Location) (*time.Time, *selectedClock, error) {
	if epoch := f.first(epochFields); epoch != "" {
		number, ok := f.get(epoch).(int64)
		if !ok {
			return nil, nil, argumentError("Cannot construct date time from: %s", typeName(f.get(epoch)))
		}
		if zone == nil {
			zone = time.UTC
		}
		instant := time.UnixMilli(number)
		if epoch == "epochSeconds" {
			value, err := epochDateTime(number, 0)
			if err != nil {
				return nil, nil, err
			}
			instant = value.(DateTimeValue).t
		}
		instant = instant.In(zone)
		return &instant, &selectedClock{instant, zone}, nil
	}
	dateKey, timeKey := "date", "time"
	if f.has("datetime") {
		dateKey, timeKey = "datetime", "datetime"
	}
	var date *time.Time
	if f.has(dateKey) {
		value := f.get(dateKey)
		if date = temporalTime(value); date == nil {
			return nil, nil, argumentError("Cannot construct date from: %s", typeName(value))
		}
		if !hasDateComponents(value) {
			return nil, nil, typeError("Cannot get the date of: %v", value)
		}
	}
	if !f.has(timeKey) {
		return date, nil, nil
	}
	value := f.get(timeKey)
	clock := temporalTime(value)
	if clock == nil {
		return nil, nil, argumentError("Cannot construct time from: %s", typeName(value))
	}
	if _, isDate := value.(DateValue); isDate {
		return nil, nil, typeError("Cannot get the time of: %v", value)
	}
	selected := &selectedClock{Time: *clock}
	if isZonedTemporal(value) {
		selected.zone = clock.Location()
		if function == "time" { // it has an offset, not a zone
			_, offset := clock.Zone()
			selected.zone = fixedZone(offset)
		}
	}
	return date, selected, nil
}

const maxTemporalYear = 999_999_999

// date returns the date of the fields. A selected date gives the parts that the
// map does not have. Without one, a date with a time must be complete.
func (f temporalFields) date(selected *time.Time, complete bool) (time.Time, error) {
	fail := func(err error) (time.Time, error) { return time.Time{}, err }
	if selected == nil {
		if !f.has("year") {
			return fail(argumentError("year must be specified"))
		}
		for _, pair := range [][]string{calendarFields, weekFields, quarterFields} {
			if f.has(pair[1]) && !f.has(pair[0]) {
				return fail(argumentError("%s cannot be specified without %s", pair[1], pair[0]))
			}
			if complete && f.has(pair[0]) && !f.has(pair[1]) {
				return fail(argumentError("%s must be specified", pair[1]))
			}
		}
		if complete && !f.has("month", "week", "quarter", "ordinalDay") {
			return fail(argumentError("month must be specified"))
		}
	}
	base := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)
	weekday := 1
	if selected != nil {
		base = dateValue(*selected).t
		weekday = isoWeekday(base)
	}
	year, err := f.number("year", int64(base.Year()), -maxTemporalYear, maxTemporalYear, "Year")
	if err != nil {
		return fail(err)
	}
	switch {
	case f.has("week"):
		if !f.has("year") {
			year = int(isoYear(base))
		}
		week, err := f.number("week", 0, 1, 53, "WeekOfWeekBasedYear")
		if err != nil {
			return fail(err)
		}
		weekday, err = f.number("dayOfWeek", int64(weekday), 1, 7, "DayOfWeek")
		return isoWeekDate(int64(year), int64(week), int64(weekday)), err
	case f.has("ordinalDay"):
		day, err := f.number("ordinalDay", 0, 1, 366, "DayOfYear")
		date := time.Date(year, 1, day, 0, 0, 0, 0, time.UTC)
		if err == nil && date.Year() != year {
			err = argumentError("Invalid date 'DayOfYear 366' as '%d' is not a leap year", year)
		}
		return date, err
	}
	base = clampedDate(year, base.Month(), base.Day())
	switch {
	case f.has("dayOfWeek"):
		weekday, err = f.number("dayOfWeek", 0, 1, 7, "DayOfWeek")
		return base.AddDate(0, 0, weekday-isoWeekday(base)), err
	case f.has("quarter", "dayOfQuarter"):
		quarter, err := f.number("quarter", int64(base.Month()-1)/3+1, 1, 4, "QuarterOfYear")
		if err != nil {
			return fail(err)
		}
		if !f.has("dayOfQuarter") {
			return clampedDate(year, time.Month(quarter*3-2+int(base.Month()-1)%3), base.Day()), nil
		}
		day, err := f.number("dayOfQuarter", 0, 1, 92, "DayOfQuarter")
		return time.Date(year, time.Month(quarter*3-2), day, 0, 0, 0, 0, time.UTC), err
	}
	month, err := f.number("month", int64(base.Month()), 1, 12, "MonthOfYear")
	if err != nil {
		return fail(err)
	}
	if !f.has("day") {
		return clampedDate(year, time.Month(month), base.Day()), nil
	}
	day, err := f.number("day", 0, 1, 31, "DayOfMonth")
	if err == nil && day > daysInMonth(year, time.Month(month)) {
		err = argumentError("Invalid date '%s %d'", strings.ToUpper(time.Month(month).String()), day)
	}
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC), err
}

// clampedDate returns the last day of the month for a day after it.
func clampedDate(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, min(day, daysInMonth(year, month)), 0, 0, 0, 0, time.UTC)
}

func isoWeekday(t time.Time) int { return (int(t.Weekday())+6)%7 + 1 }

// clock returns the time of the fields. A selected time gives the parts that
// the map does not have. Without one, each unit needs the larger ones.
func (f temporalFields) clock(selected *selectedClock) (hour, minute, second, nanosecond int, err error) {
	if selected == nil {
		subsecond := f.has(subsecondFields...)
		switch {
		case !f.has("hour"):
			err = argumentError("hour must be specified")
		case f.has("second") && !f.has("minute"):
			err = argumentError("second cannot be specified without minute")
		case subsecond && !f.has("second"):
			err = argumentError("subsecond cannot be specified without second")
		}
		if err != nil {
			return 0, 0, 0, 0, err
		}
		selected = &selectedClock{}
	}
	if hour, err = f.number("hour", int64(selected.Hour()), 0, 23, "HourOfDay"); err != nil {
		return
	}
	if minute, err = f.number("minute", int64(selected.Minute()), 0, 59, "MinuteOfHour"); err != nil {
		return
	}
	if second, err = f.number("second", int64(selected.Second()), 0, 59, "SecondOfMinute"); err != nil {
		return
	}
	nanosecond, err = f.subsecond(selected.Nanosecond())
	return
}

// subsecond adds millisecond, microsecond and nanosecond. Each is a part of the
// next larger one that the map has.
func (f temporalFields) subsecond(selected int) (int, error) {
	if !f.has(subsecondFields...) {
		return selected, nil
	}
	total, limit := 0, int64(1_000_000_000)
	for _, unit := range []struct {
		name, description string
		nanoseconds       int64
	}{{"millisecond", "Millisecond", 1_000_000}, {"microsecond", "Microsecond", 1000}, {"nanosecond", "Nanosecond", 1}} {
		if !f.has(unit.name) {
			continue
		}
		value, err := f.number(unit.name, 0, 0, limit/unit.nanoseconds-1, unit.description)
		if err != nil {
			return 0, err
		}
		total += value * int(unit.nanoseconds)
		limit = unit.nanoseconds
	}
	return total, nil
}

// temporalZone returns the zone of an offset such as +01:00 or of a name.
func temporalZone(value any) (*time.Location, error) {
	name, ok := value.(string)
	if !ok {
		return nil, typeError("timezone must be a string value, but was %s", typeName(value))
	}
	if name == "Z" || name == "z" {
		return time.UTC, nil
	}
	if offset, ok := zoneOffset(name); ok {
		return fixedZone(offset), nil
	}
	for _, prefix := range []string{"UTC", "GMT", "UT"} {
		rest, ok := strings.CutPrefix(strings.ToUpper(name), prefix)
		if offset, valid := zoneOffset(rest); ok && (valid || rest == "" && prefix == "UT") {
			return time.FixedZone(prefix+rest, offset), nil
		}
	}
	if canonical, ok := zoneNames[strings.ToLower(name)]; ok {
		return loadTemporalPatternLocation(canonical)
	}
	return nil, syntaxError(fmt.Errorf("cypher: Invalid value for TimeZone: Text '%s' could not be parsed", name))
}

// ZoneByID returns the zone of an offset or of a name with the exact spelling
// of the time zone database.
func ZoneByID(name string) (*time.Location, bool) {
	location, err := temporalZone(name)
	if err != nil {
		return nil, false
	}
	canonical, listed := zoneNames[strings.ToLower(name)]
	return location, !listed || canonical == name
}

// zoneOffset parses ±hh:mm and ±hh:mm:ss, up to 18 hours.
func zoneOffset(text string) (int, bool) {
	if text == "" || text[0] != '+' && text[0] != '-' {
		return 0, false
	}
	layout := "15:04"
	if len(text) == len("+01:00:00") {
		layout = "15:04:05"
	}
	clock, err := time.Parse(layout, text[1:])
	offset := clock.Hour()*3600 + clock.Minute()*60 + clock.Second()
	if err != nil || len(text) != len(layout)+1 || offset > 18*3600 {
		return 0, false
	}
	if text[0] == '-' {
		offset = -offset
	}
	return offset, true
}

func typeName(value any) string {
	if value == nil {
		return "null"
	}
	return labelPredicateValueType(value)
}
