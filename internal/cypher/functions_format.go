package cypher

import (
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/agentable/go-intl/datetimeformat"
	"github.com/agentable/go-intl/locale"
)

var temporalZoneNameFormatters sync.Map
var temporalDayPeriodFormatters sync.Map
var temporalDayPeriodLabelSets sync.Map

func fnCypherFormat(args []any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("cypher: format() takes one or two arguments")
	}
	if args[0] == nil || len(args) == 2 && args[1] == nil {
		return nil, nil
	}
	var pattern string
	if len(args) == 2 {
		var ok bool
		pattern, ok = args[1].(string)
		if !ok {
			return nil, fmt.Errorf("cypher: format() pattern must be a string")
		}
	}
	_, _, _, _, isInstant := formatInstant(args[0])
	_, isDuration := args[0].(DurationValue)
	if !isInstant && !isDuration {
		return nil, fmt.Errorf("cypher: format() requires a temporal instant or duration, got %s", describe(args[0]))
	}
	if len(args) == 1 {
		return neo4jStringify(args[0]), nil
	}
	if pattern == "" {
		return "", nil
	}
	if duration, ok := args[0].(DurationValue); ok {
		formatted, err := formatDurationPattern(duration, pattern)
		if err != nil {
			return nil, err
		}
		return formatted, nil
	}
	value, hasDate, hasTime, hasZone, _ := formatInstant(args[0])
	formatted, err := formatInstantPattern(value, pattern, hasDate, hasTime, hasZone)
	if err != nil {
		return nil, err
	}
	return formatted, nil
}

func formatInstant(value any) (time.Time, bool, bool, bool, bool) {
	switch temporal := value.(type) {
	case DateValue:
		return temporal.t, true, false, false, true
	case LocalTimeValue:
		return temporal.t, false, true, false, true
	case TimeValue:
		return temporal.t, false, true, true, true
	case LocalDateTimeValue:
		return temporal.t, true, true, false, true
	case DateTimeValue:
		return temporal.t, true, true, true, true
	default:
		return time.Time{}, false, false, false, false
	}
}

func formatInstantPattern(value time.Time, pattern string, hasDate, hasTime, hasZone bool) (string, error) {
	// Compile/validate the complete pattern with every temporal component
	// available before rendering against the actual value. Otherwise an absent
	// field early in an optional section could suppress a malformed field later
	// in that section (for example, [XXXQ6] on a DATE).
	validationValue := time.Date(2000, time.January, 2, 12, 34, 56, 123456789, time.UTC)
	if _, err := formatInstantPatternValue(validationValue, pattern, true, true, true); err != nil {
		return "", err
	}
	return formatInstantPatternValue(value, pattern, hasDate, hasTime, hasZone)
}

func formatInstantPatternValue(value time.Time, pattern string, hasDate, hasTime, hasZone bool) (string, error) {
	var output strings.Builder
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' || char == '"' {
			next, err := writeFormatQuotedLiteral(&output, pattern, index, char)
			if err != nil {
				return "", err
			}
			index = next
			continue
		}
		if char == '[' {
			end, err := formatOptionalSectionEnd(pattern, index)
			if err != nil {
				return "", err
			}
			section, err := formatInstantPatternValue(value, pattern[index+1:end], hasDate, hasTime, hasZone)
			if err != nil && !formatFieldUnavailableInValue(err) {
				return "", err
			}
			if err == nil {
				output.WriteString(section)
			}
			index = end + 1
			continue
		}
		if char == ']' {
			return "", fmt.Errorf("cypher: format() pattern has an unmatched optional-section end")
		}
		if char == '{' || char == '}' || char == '#' {
			return "", fmt.Errorf("cypher: format() pattern contains unquoted reserved character %q", char)
		}
		if !isASCIIAlpha(char) {
			output.WriteByte(char)
			index++
			continue
		}
		if char == 'p' {
			padEnd := index + 1
			for padEnd < len(pattern) && pattern[padEnd] == 'p' {
				padEnd++
			}
			if padEnd == len(pattern) || !isASCIIAlpha(pattern[padEnd]) {
				return "", fmt.Errorf("cypher: format() pad modifier must precede a field")
			}
			fieldEnd := padEnd + 1
			for fieldEnd < len(pattern) && pattern[fieldEnd] == pattern[padEnd] {
				fieldEnd++
			}
			padWidth := padEnd - index
			formatted, err := formatPaddedInstantField(value, pattern[padEnd], fieldEnd-padEnd, padWidth, hasDate, hasTime, hasZone)
			if err != nil {
				return "", err
			}
			output.WriteString(formatted)
			index = fieldEnd
			continue
		}
		end := index + 1
		for end < len(pattern) && pattern[end] == char {
			end++
		}
		formatted, err := formatInstantField(value, char, end-index, hasDate, hasTime, hasZone)
		if err != nil {
			return "", err
		}
		output.WriteString(formatted)
		index = end
	}
	return output.String(), nil
}

func formatOptionalSectionEnd(pattern string, start int) (int, error) {
	depth := 1
	var quote byte
	for index := start + 1; index < len(pattern); index++ {
		char := pattern[index]
		if quote != 0 {
			if char == quote {
				if index+1 < len(pattern) && pattern[index+1] == quote {
					index++
					continue
				}
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' {
			if index+1 < len(pattern) && pattern[index+1] == char {
				index++
				continue
			}
			quote = char
			continue
		}
		switch char {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return index, nil
			}
		}
	}
	return 0, fmt.Errorf("cypher: format() pattern has an unterminated optional section")
}

func formatFieldUnavailableInValue(err error) bool {
	message := err.Error()
	return strings.Contains(message, "is not available for this temporal value") ||
		strings.Contains(message, "requires a zoned temporal value")
}

func writeFormatQuotedLiteral(output *strings.Builder, pattern string, index int, quote byte) (int, error) {
	if index+1 < len(pattern) && pattern[index+1] == quote {
		output.WriteByte(quote)
		return index + 2, nil
	}
	for index++; index < len(pattern); {
		if pattern[index] == quote {
			if index+1 < len(pattern) && pattern[index+1] == quote {
				output.WriteByte(quote)
				index += 2
				continue
			}
			return index + 1, nil
		}
		output.WriteByte(pattern[index])
		index++
	}
	return 0, fmt.Errorf("cypher: format() pattern has an unterminated quoted literal")
}

func formatPaddedInstantField(value time.Time, field byte, fieldWidth, padWidth int, hasDate, hasTime, hasZone bool) (string, error) {
	formatted, err := formatInstantField(value, field, fieldWidth, hasDate, hasTime, hasZone)
	if err != nil {
		return "", err
	}
	if len(formatted) > padWidth {
		return "", fmt.Errorf("cypher: format() field %q exceeds pad width %d", strings.Repeat(string(field), fieldWidth), padWidth)
	}
	if len(formatted) < padWidth {
		formatted = strings.Repeat(" ", padWidth-len(formatted)) + formatted
	}
	return formatted, nil
}

func validateFormatWeekdayField(field byte, width int) error {
	if field == 'E' && width > 5 {
		return fmt.Errorf("cypher: unsupported format() day-of-week field %q", strings.Repeat("E", width))
	}
	if (field == 'c' && width == 2) || (field == 'e' || field == 'c') && width > 5 {
		return fmt.Errorf("cypher: unsupported format() localized day-of-week field %q", strings.Repeat(string(field), width))
	}
	return nil
}

func validateFormatCalendarField(field byte, width int) error {
	if field == 'G' && (width < 1 || width > 5) {
		return fmt.Errorf("cypher: unsupported format() era field %q", strings.Repeat("G", width))
	}
	if (field == 'W' || field == 'F') && width != 1 {
		return fmt.Errorf("cypher: unsupported format() %s field %q", temporalPatternFieldName(field), strings.Repeat(string(field), width))
	}
	if (field == 'Q' || field == 'q') && (width < 1 || width > 5) {
		return fmt.Errorf("cypher: unsupported format() quarter field %q", strings.Repeat(string(field), width))
	}
	return nil
}

func validateFormatNumericFieldWidth(field byte, width int) error {
	maxWidth := 0
	switch field {
	case 'M', 'L':
		maxWidth = 5
	case 'y', 'u', 'Y', 'g', 'w', 'n', 'A', 'N':
		// DateTimeFormatterBuilder.appendValue accepts numeric widths up to 19.
		maxWidth = 19
	case 'S':
		maxWidth = 9
	case 'd', 'H', 'h', 'K', 'k', 'm', 's':
		maxWidth = 2
	case 'D':
		maxWidth = 3
	default:
		return nil
	}
	if width < 1 || width > maxWidth {
		return fmt.Errorf("cypher: unsupported format() field %q", strings.Repeat(string(field), max(0, width)))
	}
	return nil
}

func formatInstantField(value time.Time, field byte, width int, hasDate, hasTime, hasZone bool) (string, error) {
	needDate := func() error {
		if !hasDate {
			return fmt.Errorf("cypher: format() pattern field %q is not available for this temporal value", string(field))
		}
		return nil
	}
	needTime := func() error {
		if !hasTime {
			return fmt.Errorf("cypher: format() pattern field %q is not available for this temporal value", string(field))
		}
		return nil
	}
	formatNumber := func(number int, minWidth int) string {
		if width > minWidth {
			minWidth = width
		}
		return fmt.Sprintf("%0*d", minWidth, number)
	}
	switch field {
	case 'y', 'u':
		if err := needDate(); err != nil {
			return "", err
		}
		return formatInstantYear(value.Year(), field, width)
	case 'G':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatCalendarField(field, width); err != nil {
			return "", err
		}
		era := "AD"
		if value.Year() <= 0 {
			era = "BC"
		}
		switch width {
		case 4:
			if era == "AD" {
				return "Anno Domini", nil
			}
			return "Before Christ", nil
		case 5:
			return era[:1], nil
		default:
			return era, nil
		}
	case 'M', 'L':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		month := int(value.Month())
		switch width {
		case 1:
			return fmt.Sprintf("%d", month), nil
		case 2:
			return fmt.Sprintf("%02d", month), nil
		case 3:
			return value.Format("Jan"), nil
		case 5:
			return value.Format("January")[:1], nil
		default:
			return value.Format("January"), nil
		}
	case 'd':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		return formatNumber(value.Day(), 1), nil
	case 'D':
		if err := needDate(); err != nil {
			return "", err
		}
		return formatInstantDayOfYear(value, width)
	case 'g':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		return formatModifiedJulianDay(value, width), nil
	case 'Y':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		weekYear, _ := temporalPatternWeekYearAndNumber(value)
		return formatTemporalWeekYear(weekYear, width), nil
	case 'W':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatCalendarField(field, width); err != nil {
			return "", err
		}
		return formatNumber(temporalPatternWeekOfMonth(value), 1), nil
	case 'F':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatCalendarField(field, width); err != nil {
			return "", err
		}
		return formatNumber(temporalPatternDayOfWeekInMonth(value.Day()), 1), nil
	case 'E':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatWeekdayField(field, width); err != nil {
			return "", err
		}
		if width == 5 {
			return value.Format("Monday")[:1], nil
		}
		if width >= 4 {
			return value.Format("Monday"), nil
		}
		return value.Format("Mon"), nil
	case 'e', 'c':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatWeekdayField(field, width); err != nil {
			return "", err
		}
		if width >= 3 {
			if width == 5 {
				return value.Format("Monday")[:1], nil
			}
			if width >= 4 {
				return value.Format("Monday"), nil
			}
			return value.Format("Mon"), nil
		}
		// Cypher's default locale uses Sunday as day one for localized c/e.
		weekday := int(value.Weekday()) + 1
		return fmt.Sprintf("%0*d", width, weekday), nil
	case 'Q', 'q':
		if err := needDate(); err != nil {
			return "", err
		}
		return formatQuarterField(value, field, width)
	case 'w':
		if err := needDate(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		_, week := temporalPatternWeekYearAndNumber(value)
		return fmt.Sprintf("%0*d", width, week), nil
	case 'H', 'k', 'h', 'K':
		if err := needTime(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		hour := value.Hour()
		switch field {
		case 'k':
			if hour == 0 {
				hour = 24
			}
		case 'h':
			hour %= 12
			if hour == 0 {
				hour = 12
			}
		case 'K':
			hour %= 12
		}
		return formatNumber(hour, 1), nil
	case 'm':
		if err := needTime(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		return formatNumber(value.Minute(), 1), nil
	case 's':
		if err := needTime(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		return formatNumber(value.Second(), 1), nil
	case 'S':
		if err := needTime(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		fraction := fmt.Sprintf("%09d", value.Nanosecond())
		return fraction[:width], nil
	case 'n':
		if err := needTime(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		return fmt.Sprintf("%0*d", width, value.Nanosecond()), nil
	case 'A':
		if err := needTime(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		milliOfDay := ((value.Hour()*60+value.Minute())*60+value.Second())*1000 + value.Nanosecond()/1e6
		return fmt.Sprintf("%0*d", width, milliOfDay), nil
	case 'N':
		if err := needTime(); err != nil {
			return "", err
		}
		if err := validateFormatNumericFieldWidth(field, width); err != nil {
			return "", err
		}
		nanoOfDay := int64(value.Hour())*int64(time.Hour) + int64(value.Minute())*int64(time.Minute) + int64(value.Second())*int64(time.Second) + int64(value.Nanosecond())
		return fmt.Sprintf("%0*d", width, nanoOfDay), nil
	case 'a':
		if err := needTime(); err != nil {
			return "", err
		}
		if value.Hour() < 12 {
			return "AM", nil
		}
		return "PM", nil
	case 'B':
		if err := needTime(); err != nil {
			return "", err
		}
		return formatFlexibleDayPeriod(value, width)
	case 'X', 'x', 'Z', 'O', 'z', 'V', 'v':
		if err := validateFormatZoneFieldWidth(field, width); err != nil {
			return "", err
		}
		if !hasZone {
			return "", fmt.Errorf("cypher: format() pattern field %q requires a zoned temporal value", string(field))
		}
		_, offset := value.Zone()
		if field == 'z' || field == 'v' {
			return formatTemporalZoneName(value, field, width), nil
		}
		if field == 'V' {
			return formatTemporalZoneID(value), nil
		}
		if field == 'O' {
			if offset == 0 {
				return "GMT", nil
			}
			if width == 1 {
				sign := "+"
				if offset < 0 {
					sign, offset = "-", -offset
				}
				if offset%3600 == 0 {
					return fmt.Sprintf("GMT%s%d", sign, offset/3600), nil
				}
				return fmt.Sprintf("GMT%s%d:%02d", sign, offset/3600, offset%3600/60), nil
			}
			return "GMT" + formatOffset(offset), nil
		}
		if field == 'Z' && width == 4 {
			if offset == 0 {
				return "GMT", nil
			}
			return "GMT" + formatOffset(offset), nil
		}
		if field == 'Z' && offset == 0 {
			if width == 5 {
				return "Z", nil
			}
			return "+0000", nil
		}
		if field == 'Z' && width >= 5 && offset != 0 {
			// ISO-like extended offset for the five-letter form.
			return formatOffset(offset), nil
		}
		if offset == 0 && field != 'x' {
			return "Z", nil
		}
		sign := "+"
		if offset < 0 {
			sign = "-"
			offset = -offset
		}
		hours, minutes := offset/3600, offset%3600/60
		seconds := offset % 60
		if seconds != 0 && width != 1 {
			return fmt.Sprintf("%s%02d:%02d:%02d", sign, hours, minutes, seconds), nil
		}
		switch {
		case field == 'X' && width == 1:
			if minutes == 0 {
				return fmt.Sprintf("%s%02d", sign, hours), nil
			}
			return fmt.Sprintf("%s%02d%02d", sign, hours, minutes), nil
		case width == 1 && field == 'x':
			if minutes == 0 {
				return fmt.Sprintf("%s%02d", sign, hours), nil
			}
			return fmt.Sprintf("%s%02d%02d", sign, hours, minutes), nil
		case width == 2 || field == 'Z' && width <= 3 || (field == 'X' || field == 'x') && width == 4:
			return fmt.Sprintf("%s%02d%02d", sign, hours, minutes), nil
		default:
			return fmt.Sprintf("%s%02d:%02d", sign, hours, minutes), nil
		}
	default:
		return "", fmt.Errorf("cypher: format() pattern contains unsupported field %q", string(field))
	}
}

func formatInstantDayOfYear(value time.Time, width int) (string, error) {
	if err := validateFormatNumericFieldWidth('D', width); err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", width, value.YearDay()), nil
}

func formatInstantYear(year int, field byte, width int) (string, error) {
	if field != 'y' && field != 'u' {
		return "", fmt.Errorf("cypher: unsupported format() year field %q", string(field))
	}
	if err := validateFormatNumericFieldWidth(field, width); err != nil {
		return "", err
	}
	if field == 'y' && year <= 0 {
		year = 1 - year
	}
	if width == 2 {
		if year < 0 {
			year = -year
		}
		return fmt.Sprintf("%02d", year%100), nil
	}
	negative := year < 0
	if negative {
		year = -year
	}
	digits := fmt.Sprintf("%0*d", width, year)
	if negative {
		return "-" + digits, nil
	}
	if width >= 4 && len(digits) > width {
		return "+" + digits, nil
	}
	return digits, nil
}

func formatFlexibleDayPeriod(value time.Time, width int) (string, error) {
	return formatFlexibleDayPeriodWithFactory(value, width, newFlexibleDayPeriodFormatter)
}

func flexibleDayPeriodLabels(width int) ([]string, error) {
	if cached, ok := temporalDayPeriodLabelSets.Load(width); ok {
		return cached.([]string), nil
	}
	labels := make(map[string]struct{})
	for hour := 0; hour < 24; hour++ {
		label, err := formatFlexibleDayPeriod(time.Date(2000, time.January, 1, hour, 0, 0, 0, time.UTC), width)
		if err != nil {
			return nil, err
		}
		labels[label] = struct{}{}
	}
	ordered := make([]string, 0, len(labels))
	for label := range labels {
		ordered = append(ordered, label)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if len(ordered[i]) != len(ordered[j]) {
			return len(ordered[i]) > len(ordered[j])
		}
		return ordered[i] < ordered[j]
	})
	actual, _ := temporalDayPeriodLabelSets.LoadOrStore(width, ordered)
	return actual.([]string), nil
}

func formatFlexibleDayPeriodWithFactory(value time.Time, width int, formatterFactory func(int, string) (*datetimeformat.DateTimeFormat, error)) (string, error) {
	if width != 1 && width != 4 && width != 5 {
		return "", fmt.Errorf("cypher: format() period-of-day field supports one, four, or five letters")
	}
	// Neo4j formats the temporal value's own wall-clock fields. The locale
	// formatter otherwise converts through the host's default timezone.
	wallClock := time.Date(value.Year(), value.Month(), value.Day(), value.Hour(), value.Minute(), value.Second(), value.Nanosecond(), time.UTC)
	if cached, ok := temporalDayPeriodFormatters.Load(width); ok {
		return flexibleDayPeriodPart(cached.(*datetimeformat.DateTimeFormat), wallClock)
	}
	formatter, err := formatterFactory(width, "UTC")
	if err != nil {
		return "", err
	}
	actual, _ := temporalDayPeriodFormatters.LoadOrStore(width, formatter)
	return flexibleDayPeriodPart(actual.(*datetimeformat.DateTimeFormat), wallClock)
}

func newFlexibleDayPeriodFormatter(width int, timeZone string) (*datetimeformat.DateTimeFormat, error) {
	style := datetimeformat.ShortFieldStyle
	if width == 4 {
		style = datetimeformat.LongFieldStyle
	} else if width == 5 {
		style = datetimeformat.NarrowFieldStyle
	}
	hour12 := true
	return datetimeformat.New(locale.List{locale.MustParse("en-US")}, datetimeformat.Options{
		TimeZone: timeZone, Hour: datetimeformat.NumericFieldStyle, DayPeriod: style, Hour12: &hour12,
	})
}

func flexibleDayPeriodPart(formatter *datetimeformat.DateTimeFormat, value time.Time) (string, error) {
	for _, part := range formatter.FormatToParts(value) {
		if part.Type == datetimeformat.PartDayPeriod {
			return part.Value, nil
		}
	}
	return "", fmt.Errorf("cypher: format() could not resolve the period-of-day field")
}

func formatQuarterField(value time.Time, field byte, width int) (string, error) {
	if field != 'Q' && field != 'q' {
		return "", fmt.Errorf("cypher: unsupported format() quarter field %q", string(field))
	}
	if err := validateFormatCalendarField(field, width); err != nil {
		return "", err
	}
	quarter := (int(value.Month())-1)/3 + 1
	switch width {
	case 3:
		return fmt.Sprintf("Q%d", quarter), nil
	case 4:
		return fmt.Sprintf("%d%s quarter", quarter, ordinalSuffix(quarter)), nil
	case 5:
		return fmt.Sprintf("%d", quarter), nil
	default:
		return fmt.Sprintf("%0*d", width, quarter), nil
	}
}

func formatTemporalZoneName(value time.Time, field byte, width int) string {
	name, offset := value.Zone()
	zoneID := value.Location().String()
	// Neo4j renders its UTC zone as the ISO designator for both specific and
	// generic name fields. Numeric-offset values likewise retain their offset
	// form; they do not acquire a regional or localized display name.
	if zoneID == "UTC" {
		return "Z"
	}
	if zoneID == "" {
		return formatOffset(offset)
	}
	// The short specific form is the zone abbreviation at this instant. Go's
	// tzdata provides the same standard/daylight-aware value used by the engine.
	if field == 'z' && width <= 3 {
		return temporalZoneNameFallback(name, offset)
	}
	// Java's narrow specific form falls back to the zone ID when no narrow
	// display name exists; Go's abbreviation is not that fallback.
	if field == 'z' && width == 5 {
		return formatTemporalZoneID(value)
	}

	if zoneID == "Local" {
		zoneID = formatOffset(offset)
	}
	// The pinned CLDR bundle stores India's metazone under the legacy
	// Asia/Calcutta ID, while its timezone-link table canonicalizes that ID to
	// Asia/Kolkata before lookup. Preserve CLDR's specific and generic long name
	// for the canonical IANA ID instead of falling back to a numeric offset.
	if zoneID == "Asia/Kolkata" && width == 4 {
		if field == 'z' {
			return "India Standard Time"
		}
		if field == 'v' {
			return "Kolkata Time"
		}
	}
	style := datetimeformat.ShortGenericTimeZoneName
	if field == 'z' {
		style = datetimeformat.LongTimeZoneName
	} else if width == 4 {
		style = datetimeformat.LongGenericTimeZoneName
	}
	key := zoneID + "\x00" + string(style)
	formatter, ok := temporalZoneNameFormatters.Load(key)
	if !ok {
		created, err := datetimeformat.New(locale.List{locale.MustParse("en-US")}, datetimeformat.Options{
			TimeZone:     zoneID,
			Hour:         datetimeformat.NumericFieldStyle,
			TimeZoneName: style,
		})
		if err != nil {
			return temporalZoneNameFallback(name, offset)
		}
		formatter, _ = temporalZoneNameFormatters.LoadOrStore(key, created)
	}
	formatted := temporalZoneNameFromParts(formatter.(*datetimeformat.DateTimeFormat).FormatToParts(value), name, offset)
	if field == 'v' && width <= 3 && strings.HasPrefix(formatted, "GMT") && name != "" {
		// Neo4j's short generic form falls back to the region's short zone
		// abbreviation when CLDR has no generic display name for that region.
		return name
	}
	return formatted
}

func temporalZoneNameFromParts(parts []datetimeformat.Part, name string, offset int) string {
	for _, part := range parts {
		if part.Type == datetimeformat.PartTimeZoneName {
			return part.Value
		}
	}
	return temporalZoneNameFallback(name, offset)
}

func temporalZoneNameFallback(name string, offset int) string {
	if name != "" {
		return name
	}
	return formatOffset(offset)
}

func validateFormatZoneFieldWidth(field byte, width int) error {
	valid := false
	switch field {
	case 'V':
		valid = width == 2
	case 'O':
		valid = width == 1 || width == 4
	case 'v':
		valid = width == 1 || width == 4
	case 'z':
		valid = width >= 1 && width <= 4
	case 'X', 'x', 'Z':
		valid = width >= 1 && width <= 5
	default:
		return fmt.Errorf("cypher: format() pattern field %q is not a zone field", string(field))
	}
	if !valid {
		return fmt.Errorf("cypher: format() pattern field %q has invalid width %d", strings.Repeat(string(field), max(width, 1)), width)
	}
	return nil
}

func formatTemporalZoneID(value time.Time) string {
	location := value.Location()
	if location == time.UTC {
		return "Z"
	}
	_, offset := value.Zone()
	name := location.String()
	if name != "" && name != "Local" {
		_, isOffset := parseOffset(name)
		if !strings.HasPrefix(name, "+") && !strings.HasPrefix(name, "-") || !isOffset {
			return name
		}
	}
	return formatOffset(offset)
}

func formatModifiedJulianDay(value time.Time, width int) string {
	civilDate := time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
	epoch := time.Date(1858, time.November, 17, 0, 0, 0, 0, time.UTC)
	modifiedJulianDay := (civilDate.Unix() - epoch.Unix()) / 86400
	return fmt.Sprintf("%0*d", width, modifiedJulianDay)
}

func formatDurationPattern(value DurationValue, pattern string) (string, error) {
	var output strings.Builder
	months, days, seconds := value.Months, value.Days, value.Seconds
	hasYears := formatPatternHasAny(pattern, "yYu")
	hasQuarters := formatPatternHasAny(pattern, "qQ")
	hasWeeks := formatPatternHasAny(pattern, "wW")
	hasHours := formatPatternHasAny(pattern, "hHkK")
	hasMinutes := formatPatternHasAny(pattern, "m")
	hasSeconds := formatPatternHasAny(pattern, "s")
	hasMillis := formatPatternHasAny(pattern, "A")
	remainingSeconds := value.Seconds
	if hasHours {
		remainingSeconds %= 3600
	}
	if hasMinutes {
		remainingSeconds %= 60
	}
	if hasSeconds {
		remainingSeconds = 0
	}
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' || char == '"' {
			next, err := writeFormatQuotedLiteral(&output, pattern, index, char)
			if err != nil {
				return "", err
			}
			index = next
			continue
		}
		if !isASCIIAlpha(char) {
			if char == '#' || char == '{' || char == '}' {
				return "", fmt.Errorf("cypher: format() duration pattern contains unquoted reserved character %q", char)
			}
			output.WriteByte(char)
			index++
			continue
		}
		padWidth := 0
		if char == 'p' {
			padEnd := index + 1
			for padEnd < len(pattern) && pattern[padEnd] == 'p' {
				padEnd++
			}
			if padEnd == len(pattern) || !isASCIIAlpha(pattern[padEnd]) || pattern[padEnd] == 'p' {
				return "", fmt.Errorf("cypher: format() duration pad modifier must precede a field")
			}
			padWidth = padEnd - index
			index = padEnd
			char = pattern[index]
		}
		end := index + 1
		for end < len(pattern) && pattern[end] == char {
			end++
		}
		if padWidth > 0 && end-index > padWidth {
			return "", fmt.Errorf("cypher: duration field %q exceeds pad width %d", pattern[index:end], padWidth)
		}
		if err := validateFormatNumericFieldWidth(char, end-index); err != nil {
			return "", err
		}
		if err := validateFormatCalendarField(char, end-index); err != nil {
			return "", err
		}
		var number int64
		var largeNumber *big.Int
		switch char {
		case 'y', 'Y', 'u':
			number = months / 12
		case 'q', 'Q':
			if hasYears {
				number = (months % 12) / 3
			} else {
				number = months / 3
			}
		case 'M', 'L':
			if hasQuarters {
				number = months % 3
			} else if hasYears {
				number = months % 12
			} else {
				number = months
			}
		case 'w', 'W':
			number = days / 7
		case 'd', 'D':
			if hasWeeks {
				number = days % 7
			} else {
				number = days
			}
		case 'h', 'H', 'k', 'K':
			number = seconds / 3600
		case 'm':
			if hasHours {
				number = seconds % 3600 / 60
			} else {
				number = seconds / 60
			}
		case 's':
			if hasHours || hasMinutes {
				if hasMinutes {
					number = seconds % 60
				} else {
					number = seconds % 3600
				}
			} else {
				number = seconds
			}
		case 'N':
			if hasMillis {
				number = value.Nanos % 1_000_000
			} else {
				secondsForNanos := seconds
				if hasHours || hasMinutes || hasSeconds {
					secondsForNanos = remainingSeconds
				}
				largeNumber = new(big.Int).Mul(big.NewInt(secondsForNanos), big.NewInt(1_000_000_000))
				largeNumber.Add(largeNumber, big.NewInt(value.Nanos))
			}
		case 'n':
			width := end - index
			if width > 9 {
				return "", fmt.Errorf("cypher: unsupported format() duration nanosecond field %q", pattern[index:end])
			}
			number = value.Nanos % 1_000_000_000
			if number < 0 {
				number += 1_000_000_000
			}
			for digits := width; digits < 9; digits++ {
				number /= 10
			}
		case 'A':
			largeNumber = new(big.Int).Mul(big.NewInt(remainingSeconds), big.NewInt(1_000))
			largeNumber.Add(largeNumber, big.NewInt(value.Nanos/1_000_000))
		case 'S':
			scale := int64(1)
			for digits := end - index; digits < 9; digits++ {
				scale *= 10
			}
			number = value.Nanos / scale
		default:
			return "", fmt.Errorf("cypher: format() duration pattern contains unsupported field %q", string(char))
		}
		var formatted strings.Builder
		if largeNumber == nil {
			formatted.WriteString(formatPaddedInteger(fmt.Sprintf("%d", number), end-index))
		} else {
			writeFormatBigInteger(&formatted, largeNumber, end-index)
		}
		fieldValue := formatted.String()
		if padWidth > len(fieldValue) {
			output.WriteString(strings.Repeat(" ", padWidth-len(fieldValue)))
		}
		output.WriteString(fieldValue)
		index = end
	}
	return output.String(), nil
}

func writeFormatBigInteger(output *strings.Builder, value *big.Int, width int) {
	output.WriteString(formatPaddedInteger(value.String(), width))
}

func formatPaddedInteger(text string, width int) string {
	if len(text) < width {
		text = strings.Repeat("0", width-len(text)) + text
	}
	return text
}

func formatPatternHasAny(pattern, fields string) bool {
	var quote byte
	for index := 0; index < len(pattern); index++ {
		char := pattern[index]
		if quote != 0 {
			if char == quote {
				if index+1 < len(pattern) && pattern[index+1] == quote {
					index++
					continue
				}
				quote = 0
			}
			continue
		}
		if char == '\'' || char == '"' {
			if index+1 < len(pattern) && pattern[index+1] == char {
				index++
				continue
			}
			quote = char
			continue
		}
		if strings.IndexByte(fields, char) >= 0 {
			return true
		}
	}
	return false
}

func isASCIIAlpha(value byte) bool {
	return value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z'
}

func ordinalSuffix(value int) string {
	if value%100 >= 11 && value%100 <= 13 {
		return "th"
	}
	switch value % 10 {
	case 1:
		return "st"
	case 2:
		return "nd"
	case 3:
		return "rd"
	default:
		return "th"
	}
}
