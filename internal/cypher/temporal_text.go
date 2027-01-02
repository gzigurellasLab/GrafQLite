package cypher

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// The forms of ISO 8601 that Neo4j reads. A year with a sign has one to nine
// digits, and then the other parts need their dashes.
const (
	dateForm = `(?:(?P<year>\d{4})(?:W(?P<week>\d{2})(?P<dayOfWeek>\d)|Q(?P<quarter>\d)(?P<dayOfQuarter>\d{2}))|` +
		`(?P<year>\d{4}|[+-]\d{1,9})(?:` +
		`-(?P<month>\d{1,2})-(?P<day>\d{1,2})|-(?P<month>\d{2})|(?P<month>\d{2})(?P<day>\d{2})?|` +
		`-?W(?P<week>\d{1,2})(?:-(?P<dayOfWeek>\d))?|` +
		`-?Q(?P<quarter>\d)(?:-(?P<dayOfQuarter>\d{1,2}))?|` +
		`-?(?P<ordinalDay>\d{3}))?)`
	clockForm = `(?:(?P<hour>\d{1,2})(?::(?P<minute>\d{1,2})(?::(?P<second>\d{1,2})(?:[.,](?P<fraction>\d{1,9}))?)?)?|` +
		`(?P<hour>\d{2})(?P<minute>\d{2})(?:(?P<second>\d{2})(?:[.,](?P<fraction>\d{1,9}))?)?)`
	zoneForm = `(?P<offset>Z|[+-]\d{2}(?::?\d{2}(?::?\d{2})?)?)?(?:\[(?P<zone>[^\[\]]+)\])?`
)

var temporalTextForms = map[string]*regexp.Regexp{
	"date":          regexp.MustCompile(`^` + dateForm + `$`),
	"datetime":      regexp.MustCompile(`(?i)^` + dateForm + `(?:T` + clockForm + zoneForm + `)?$`),
	"localdatetime": regexp.MustCompile(`(?i)^` + dateForm + `(?:T` + clockForm + `)?$`),
	"time":          regexp.MustCompile(`(?i)^T?` + clockForm + zoneForm + `$`),
	"localtime":     regexp.MustCompile(`^T?` + clockForm + `$`),
}

// yearWithDigit is the start of a date such as 2020-1.
var yearWithDigit = regexp.MustCompile(`^((?:\d{4}|[+-]\d{1,9})-)(\d(?:T.*)?)$`)

// temporalText is a text that has the form of a temporal value.
type temporalText struct {
	text         string
	fields       temporalFields
	offset, zone string
}

func readTemporalText(function, text string) (temporalText, error) {
	form := temporalTextForms[function]
	match := form.FindStringSubmatch(text)
	if match == nil {
		if parts := yearWithDigit.FindStringSubmatch(text); parts != nil && form.MatchString(parts[1]+"0"+parts[2]) {
			return temporalText{}, shortMonth(text)
		}
		return temporalText{}, unreadableTemporal(function, text)
	}
	read := temporalText{text: text, fields: temporalFields{}}
	for i, name := range form.SubexpNames() {
		switch value := match[i]; {
		case name == "" || value == "":
		case name == "offset":
			read.offset = value
		case name == "zone":
			read.zone = value
		case name == "fraction":
			read.fields["nanosecond"] = decimalNumber((value + "00000000")[:9])
		default:
			read.fields[strings.ToLower(name)] = decimalNumber(value)
		}
	}
	return read, nil
}

// decimalNumber reads at most nine digits with a sign, checked by the caller.
func decimalNumber(text string) int64 {
	number := int64(0)
	for _, digit := range strings.TrimLeft(text, "+-") {
		number = number*10 + int64(digit-'0')
	}
	if text[0] == '-' {
		return -number
	}
	return number
}

// wallTime returns the date and the time of the text, in UTC.
func (t temporalText) wallTime() (time.Time, error) {
	year, month, day := 0, time.January, 1
	if t.fields.has("year") {
		if err := t.checkLongYear(); err != nil {
			return time.Time{}, err
		}
		date, err := t.fields.date(nil, false)
		if err != nil {
			return time.Time{}, t.rangeError(err)
		}
		year, month, day = date.Date()
	}
	var hour, minute, second, nanosecond int
	if t.fields.has("hour") {
		var err error
		if hour, minute, second, nanosecond, err = t.fields.clock(nil); err != nil {
			return time.Time{}, t.rangeError(err)
		}
	}
	return time.Date(year, month, day, hour, minute, second, nanosecond, time.UTC), nil
}

// rangeError reports a value out of range in a text, a syntax error in Neo4j.
func (t temporalText) rangeError(err error) error {
	var argument *ArgumentError
	if errors.As(err, &argument) {
		return describeError(syntaxError(errors.New(argument.Error())), "22000", "22N11", t.text)
	}
	return err
}

// checkLongYear rejects a week 53 and days of a quarter that the year does not
// have. The functions with a map accept them, and return a later date.
func (t temporalText) checkLongYear() error {
	year, _ := t.fields.get("year").(int64)
	if t.fields.get("week") == int64(53) && isoYear(isoWeekDate(year, 53, 1)) != year {
		return outOfRange(fmt.Sprintf("week of year %d", year), 1, 52, 53, "Year %d does not contain 53 weeks.", year)
	}
	quarter, _ := t.fields.get("quarter").(int64)
	day, _ := t.fields.get("dayOfQuarter").(int64)
	if quarter < 1 || quarter > 4 || day < 1 || day > 92 {
		return nil
	}
	start := time.Date(int(year), time.Month(quarter*3-2), 1, 0, 0, 0, 0, time.UTC)
	if last := int64(start.AddDate(0, 3, -1).YearDay() - start.YearDay() + 1); day > last {
		return outOfRange(fmt.Sprintf("Day of Quarter %d of year %d", quarter, year), 1, last, day,
			"Quarter %d of %d only has %d days.", quarter, year, last)
	}
	return nil
}

// offsetZone returns the zone of the offset, or nil without one.
func (t temporalText) offsetZone() (*time.Location, error) {
	switch {
	case t.offset == "":
		return nil, nil
	case t.offset == "Z" || t.offset == "z":
		return time.UTC, nil
	}
	digits := strings.ReplaceAll(t.offset[1:], ":", "") + "0000"
	hours, minutes, seconds := decimalNumber(digits[:2]), decimalNumber(digits[2:4]), decimalNumber(digits[4:6])
	sign := int64(1)
	if t.offset[0] == '-' {
		sign = -1
	}
	for _, part := range []struct {
		name         string
		value, limit int64
	}{{"hours", hours, 18}, {"minutes", minutes, 59}, {"seconds", seconds, 59}} {
		if part.value > part.limit {
			return nil, wrongFieldValue("timezone", "Zone offset %s not in valid range: value %d is not in the range -%[3]d to %[3]d",
				part.name, sign*part.value, part.limit)
		}
	}
	offset := hours*3600 + minutes*60 + seconds
	if offset > 18*3600 {
		return nil, wrongFieldValue("timezone", "Zone offset not in valid range: -18:00 to +18:00")
	}
	return fixedZone(int(sign * offset)), nil
}

// parseTemporalText returns the value of a function such as date('2020-01-01').
func parseTemporalText(function, text string) (any, error) {
	read, err := readTemporalText(function, text)
	if err != nil {
		return nil, err
	}
	if strings.Contains(read.zone, ":") {
		return nil, unreadableTemporal(function, text)
	}
	if function == "time" && read.zone != "" {
		return nil, describeError(argumentError("Using a named time zone e.g. [UTC] is not valid for a time without a date. "+
			"Instead, use a specific time zone string e.g. +00:00."), "22007", "22N13")
	}
	wall, err := read.wallTime()
	if err != nil {
		return nil, err
	}
	zone, err := read.offsetZone()
	if err != nil {
		return nil, err
	}
	if read.zone != "" {
		named, err := temporalZone(read.zone)
		if err != nil {
			return nil, err
		}
		if zone == nil {
			return DateTimeValue{t: reinterpretWallClock(wall, named)}, nil
		}
		// In the hour that the end of summer time repeats, the offset selects
		// the first or the second one.
		instant := atOffset(wall, zone).In(named)
		if !atUTC(instant).Equal(wall) {
			status := gqlstatus.New("22003", read.offset).Because("22N04", read.offset, strings.TrimSuffix(fmt.Sprint(LocalDateTimeValue{t: wall}), ":00")+"["+read.zone+"]",
				"'"+formatOffset(zoneSeconds(instant))+"'")
			return nil, &describedError{argumentError("Timezone and offset do not match: %s", text), status}
		}
		return DateTimeValue{t: instant}, nil
	}
	if zone == nil {
		zone = defaultZone(function)
	}
	return temporalNow(function, atOffset(wall, zone)), nil
}

// TemporalFromText returns the value of a temporal function, such as duration,
// for a text.
func TemporalFromText(function, text string) (any, error) {
	if function == "duration" {
		return parseDuration(text)
	}
	return parseTemporalText(function, text)
}
