package cypher

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	gointl "github.com/agentable/go-intl"
)

const (
	maxTemporalPatternLength                 = 4096
	maxTemporalPatternVariants               = 64
	localizedOffsetPattern                   = `GMT(?:[+-]\d{1,2}(?::\d{2}(?::\d{2})?)?)?`
	temporalPatternNarrowWeekdayMarker  byte = 1
	temporalPatternNumericWeekdayMarker byte = 2
)

var temporalPatternEnglishWeekdays = map[string]time.Weekday{
	"mon": time.Monday, "monday": time.Monday,
	"tue": time.Tuesday, "tuesday": time.Tuesday,
	"wed": time.Wednesday, "wednesday": time.Wednesday,
	"thu": time.Thursday, "thursday": time.Thursday,
	"fri": time.Friday, "friday": time.Friday,
	"sat": time.Saturday, "saturday": time.Saturday,
	"sun": time.Sunday, "sunday": time.Sunday,
}

var temporalPatternEnglishNarrowWeekdays = map[time.Weekday]byte{
	time.Monday: 'M', time.Tuesday: 'T', time.Wednesday: 'W',
	time.Thursday: 'T', time.Friday: 'F', time.Saturday: 'S', time.Sunday: 'S',
}

// Java's English narrow weekday parser resolves ambiguous glyphs to the later
// matching weekday: T means Thursday, and S means Sunday. Formatting remains
// ambiguous (both weekdays format to the same glyph), but parsing is strict.
var temporalPatternCanonicalNarrowWeekdays = map[byte]time.Weekday{
	'M': time.Monday, 'T': time.Thursday, 'W': time.Wednesday,
	'F': time.Friday, 'S': time.Sunday,
}

type temporalPatternVariant struct {
	pattern               string
	sourcePattern         string
	layout                string
	fields                map[byte]bool
	modifiedJulianDayDate *time.Time
}

// parseDateWithPattern parses the date-focused subset of Neo4j's temporal
// pattern syntax. The accepted fields include common calendar forms (year
// y/u, month M/L, day-of-month d, and day-of-year DDD) and Java locale-based
// week-date forms (week-year Y, week w, and weekday), with Java-style literals.
func parseDateWithPattern(input, pattern string) (any, error) {
	if normalizedInput, normalizedPattern, changed, err := normalizeTemporalPatternWeekDate(input, pattern); err != nil {
		return nil, fmt.Errorf("cypher: cannot parse date %q with pattern %q: %w", input, pattern, err)
	} else if changed {
		return parseDateWithPattern(normalizedInput, normalizedPattern)
	}
	variants, err := temporalPatternLayouts(pattern, "date")
	if err != nil {
		return nil, err
	}
	if err := rejectQuarterConstructorFields(variants, "date"); err != nil {
		return nil, err
	}
	var parsed time.Time
	var parseErr error
	matchedPattern := false
	mjdNormalizationFailed := false
	for _, variant := range variants {
		parseInput := input
		if variant.fields['g'] {
			parseInput, variant, parseErr = normalizeTemporalPatternModifiedJulianDay(parseInput, variant, "date")
			if parseErr != nil {
				mjdNormalizationFailed = true
				continue
			}
		}
		if !variant.fields['y'] || !((variant.fields['M'] && variant.fields['d']) || variant.fields['D'] || variant.fields['Q'] || variant.fields['q']) {
			continue
		}
		matchedPattern = true
		parseInput, padErr := normalizeTemporalPatternPadding(parseInput, variant.pattern)
		if padErr != nil {
			parseErr = padErr
			continue
		}
		validationInput := parseInput
		if variant.fields['D'] {
			parseInput, parseErr = normalizeTemporalPatternOrdinalDay(parseInput, variant)
			if parseErr != nil {
				continue
			}
		}
		parseInput, variant, parseErr = normalizeTemporalPatternNarrowMonth(parseInput, variant)
		if parseErr != nil {
			continue
		}
		parseInput, variant, parseErr = normalizeTemporalPatternSupplementalFields(parseInput, variant, "date")
		if parseErr != nil {
			continue
		}
		parseInput, parseErr = normalizeTemporalPatternWeekdayToken(parseInput, variant)
		if parseErr != nil {
			continue
		}
		if variant.modifiedJulianDayDate != nil {
			parsed = *variant.modifiedJulianDayDate
			parseErr = nil
		} else if isWideYearString(parseInput) {
			wide := parseWideTemporal(parseInput)
			if wide != nil {
				parsed, parseErr = *wide, nil
			} else {
				wide, parseErr = parseWideTemporalUsingLayout(parseInput, variant)
				if parseErr == nil {
					parsed = *wide
				} else {
					parseErr = fmt.Errorf("cypher: cannot parse extended-year date %q: %w", parseInput, parseErr)
				}
			}
		} else {
			parsed, parseErr = time.ParseInLocation(variant.layout, parseInput, time.UTC)
		}
		if parseErr == nil {
			if datePatternHasTwoDigitYear(pattern) && parsed.Year() < 2000 {
				parsed = parsed.AddDate(100, 0, 0)
			}
			parsed, parseErr = validateTemporalPatternSupplementalFields(validationInput, variant, parsed)
			if parseErr == nil {
				parseErr = validateTemporalPatternWeekday(validationInput, variant, parsed)
			}
		}
		if parseErr == nil {
			break
		}
	}
	if !matchedPattern {
		if mjdNormalizationFailed {
			return nil, fmt.Errorf("cypher: cannot parse date %q with pattern %q: %w", input, pattern, parseErr)
		}
		return nil, fmt.Errorf("cypher: date() pattern must specify year and month/day or day-of-year")
	}
	if parseErr != nil {
		return nil, fmt.Errorf("cypher: cannot parse date %q with pattern %q: %w", input, pattern, parseErr)
	}
	return DateValue{t: time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 0, 0, 0, 0, time.UTC)}, nil
}

// parseWideTemporalUsingLayout parses an extended signed year through a
// pattern whose remaining fields are supported by Go's time parser. Parsing a
// four-digit placeholder preserves the layout's literals and zone handling;
// the actual year is then reconstructed without truncating sub-day fields.
func parseWideTemporalUsingLayout(input string, variant temporalPatternVariant) (*time.Time, error) {
	if !variant.fields['u'] {
		return nil, fmt.Errorf("temporal pattern has no proleptic year field")
	}
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, 'u')
	if err != nil {
		return nil, err
	}
	yearText := strings.TrimSpace(input[start:end])
	year, err := strconv.Atoi(yearText)
	if err != nil || year < -999999999 || year > 999999999 {
		return nil, fmt.Errorf("year %q is outside the supported range", yearText)
	}
	placeholder := input[:start] + "2000" + input[end:]
	parsed, err := time.ParseInLocation(variant.layout, placeholder, time.UTC)
	if err != nil {
		return nil, err
	}
	rebuilt := time.Date(year, parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), parsed.Nanosecond(), parsed.Location())
	return &rebuilt, nil
}

func parseDateTimeWithPattern(input, pattern string, local bool) (any, error) {
	if normalizedInput, normalizedPattern, changed, err := normalizeTemporalPatternWeekDate(input, pattern); err != nil {
		kind := "datetime"
		if local {
			kind = "localdatetime"
		}
		return nil, fmt.Errorf("cypher: cannot parse %s %q with pattern %q: %w", kind, input, pattern, err)
	} else if changed {
		return parseDateTimeWithPattern(normalizedInput, normalizedPattern, local)
	}
	kind := "datetime"
	if local {
		kind = "localdatetime"
	}
	variants, err := temporalPatternLayouts(pattern, kind)
	if err != nil {
		return nil, err
	}
	if err := rejectQuarterConstructorFields(variants, kind); err != nil {
		return nil, err
	}
	var parsed time.Time
	var parseErr error
	matchedPattern := false
	mjdNormalizationFailed := false
	for _, variant := range variants {
		parseInput := input
		if variant.fields['g'] {
			parseInput, variant, parseErr = normalizeTemporalPatternModifiedJulianDay(parseInput, variant, kind)
			if parseErr != nil {
				mjdNormalizationFailed = true
				continue
			}
		}
		if !variant.fields['y'] || !temporalPatternHasHour(variant.fields) || !((variant.fields['M'] && variant.fields['d']) || variant.fields['D'] || variant.fields['Q'] || variant.fields['q']) {
			continue
		}
		matchedPattern = true
		parseInput, padErr := normalizeTemporalPatternPadding(parseInput, variant.pattern)
		if padErr != nil {
			parseErr = padErr
			continue
		}
		validationInput := parseInput
		if err := validateTemporalPatternFraction(parseInput, variant.pattern, kind); err != nil {
			parseErr = err
			continue
		}
		parseInput, variant, parseErr = normalizeTemporalPatternNarrowMonth(parseInput, variant)
		if parseErr != nil {
			continue
		}
		parseInput, variant, parseErr = normalizeTemporalPatternSupplementalFields(parseInput, variant, kind)
		if parseErr != nil {
			continue
		}
		parsed, parseErr = parseDateTimePatternVariant(parseInput, variant, local)
		if parseErr == nil {
			if datePatternHasTwoDigitYear(pattern) && parsed.Year() < 2000 {
				parsed = parsed.AddDate(100, 0, 0)
			}
			parsed, parseErr = validateTemporalPatternSupplementalFields(validationInput, variant, parsed)
			if parseErr == nil {
				parseErr = validateTemporalPatternWeekday(validationInput, variant, parsed)
			}
		}
		if parseErr == nil {
			break
		}
	}
	if !matchedPattern {
		if mjdNormalizationFailed {
			return nil, fmt.Errorf("cypher: cannot parse %s %q with pattern %q: %w", kind, input, pattern, parseErr)
		}
		return nil, fmt.Errorf("cypher: %s() pattern must specify year and month/day or day-of-year, plus hour", kind)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("cypher: cannot parse %s %q with pattern %q: %w", kind, input, pattern, parseErr)
	}
	if local {
		parsed = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), parsed.Nanosecond(), time.UTC)
		return LocalDateTimeValue{t: parsed}, nil
	}
	return DateTimeValue{t: parsed}, nil
}

// Quarter fields are valid for format(), but Neo4j's temporal constructors do
// not accept Q/q in their input patterns. Keep this validation on the parsing
// path so the shared Java-pattern formatter can still render quarter values.
func rejectQuarterConstructorFields(variants []temporalPatternVariant, kind string) error {
	for _, variant := range variants {
		for _, field := range []byte{'Q', 'q'} {
			if !variant.fields[field] {
				continue
			}
			width := temporalPatternFieldWidth(variant.pattern, field)
			return fmt.Errorf("cypher: cannot parse %s with pattern: unsupported %s() pattern field %q", kind, kind, strings.Repeat(string(field), width))
		}
	}
	return nil
}

func normalizeTemporalPatternNarrowMonth(input string, variant temporalPatternVariant) (string, temporalPatternVariant, error) {
	field := byte(0)
	for _, candidate := range []byte{'M', 'L'} {
		if variant.fields['M'] && temporalPatternFieldWidth(variant.pattern, candidate) == 5 {
			field = candidate
			break
		}
	}
	if field == 0 {
		return input, variant, nil
	}
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, field)
	if err != nil {
		return "", variant, err
	}
	month := temporalPatternNarrowMonth(input[start:end])
	if month == 0 {
		return "", variant, fmt.Errorf("cypher: invalid narrow month %q", input[start:end])
	}
	input = input[:start] + time.Month(month).String()[:3] + input[end:]
	originalPattern := variant.pattern
	variant.pattern, err = temporalPatternReplaceField(originalPattern, field, strings.Repeat(string(field), 3))
	if err != nil {
		return "", variant, err
	}
	if variant.sourcePattern == "" {
		variant.sourcePattern = originalPattern
	}
	return input, variant, nil
}

func temporalPatternNarrowMonth(value string) time.Month {
	// Match Java's English narrow month symbols. Some are ambiguous (for
	// example J is shared by January, June, and July); DateTimeFormatter's
	// text lookup resolves those duplicate keys to the last calendar month.
	for month := time.December; month >= time.January; month-- {
		if strings.EqualFold(value, time.Month(month).String()[:1]) {
			return month
		}
	}
	return 0
}

// normalizeTemporalPatternWeekDate converts a week-based date into an
// equivalent calendar-date input before the shared calendar parser runs.
// Numeric e/c weekdays follow this formatter's Sunday=1 convention. A weekday
// is required: a week-based year and week number alone do not resolve to one
// date in Neo4j's temporal pattern parser.
func normalizeTemporalPatternWeekDate(input, pattern string) (string, string, bool, error) {
	patterns, err := expandTemporalOptionalSections(pattern)
	if err != nil {
		return "", "", false, err
	}
	var conversionErr error
	for _, candidate := range patterns {
		_, fields, layoutErr := temporalPatternLayoutRequired(candidate, "datetime")
		if layoutErr != nil {
			conversionErr = layoutErr
			continue
		}
		if !fields['Y'] && !fields['w'] {
			continue
		}
		convertedInput, convertedPattern, changed, err := normalizeTemporalPatternWeekDateVariant(input, candidate, fields)
		if err != nil {
			conversionErr = err
			continue
		}
		if changed {
			return convertedInput, convertedPattern, true, nil
		}
	}
	if conversionErr != nil {
		return "", "", false, conversionErr
	}
	return input, pattern, false, nil
}

func normalizeTemporalPatternWeekDateVariant(input, pattern string, fields map[byte]bool) (string, string, bool, error) {
	if fields['y'] || fields['u'] || fields['M'] || fields['d'] || fields['D'] || fields['Q'] || fields['q'] || fields['g'] {
		// When a calendar date is already supplied, Y/w are redundant fields:
		// leave them for supplemental validation after the calendar parse.
		return input, pattern, false, nil
	}
	if !fields['Y'] || !fields['w'] {
		return "", "", false, fmt.Errorf("cypher: week-date patterns must include both Y and w")
	}
	yearStart, yearEnd, err := temporalPatternFieldSpan(input, pattern, 'Y')
	if err != nil {
		return "", "", false, err
	}
	weekStart, weekEnd, err := temporalPatternFieldSpan(input, pattern, 'w')
	if err != nil {
		return "", "", false, err
	}
	yearWidth := temporalPatternFieldWidth(pattern, 'Y')
	weekYear, parseErr := parseTemporalWeekYear(input[yearStart:yearEnd], yearWidth)
	if parseErr != nil {
		return "", "", false, fmt.Errorf("cypher: invalid week-based year %q", input[yearStart:yearEnd])
	}
	week, parseErr := strconv.Atoi(strings.TrimSpace(input[weekStart:weekEnd]))
	if parseErr != nil || week < 1 || week > 53 {
		return "", "", false, fmt.Errorf("cypher: invalid week-of-week-based-year %q", input[weekStart:weekEnd])
	}
	dayOfWeek := 1 // Java's English locale uses Sunday=1 for numeric e/c.
	weekdayField := temporalPatternWeekdayField(temporalPatternVariant{pattern: pattern, fields: fields})
	if weekdayField == 0 {
		return "", "", false, fmt.Errorf("cypher: week-date patterns must include a day-of-week")
	}
	weekdayStart, weekdayEnd := -1, -1
	weekdayStart, weekdayEnd, err = temporalPatternFieldSpan(input, pattern, weekdayField)
	if err != nil {
		return "", "", false, err
	}
	value := strings.TrimSpace(input[weekdayStart:weekdayEnd])
	if fields[temporalPatternNumericWeekdayMarker] {
		numeric, convErr := strconv.Atoi(value)
		if convErr != nil || numeric < 1 || numeric > 7 {
			return "", "", false, fmt.Errorf("cypher: invalid day-of-week %q", value)
		}
		dayOfWeek = numeric
	} else if fields[temporalPatternNarrowWeekdayMarker] {
		weekday, ok := temporalPatternCanonicalNarrowWeekdays[strings.ToUpper(value)[0]]
		if !ok {
			return "", "", false, fmt.Errorf("cypher: invalid narrow day-of-week %q", value)
		}
		dayOfWeek = int(weekday) + 1
	} else {
		weekday, ok := temporalPatternEnglishWeekdays[strings.ToLower(value)]
		if !ok {
			return "", "", false, fmt.Errorf("cypher: invalid day-of-week %q", value)
		}
		dayOfWeek = int(weekday) + 1
	}
	date, err := temporalPatternWeekDate(weekYear, week, dayOfWeek)
	if err != nil {
		return "", "", false, err
	}
	actualYear, actualWeek := temporalPatternWeekYearAndNumber(date)
	if actualYear != weekYear || actualWeek != week {
		return "", "", false, fmt.Errorf("cypher: week %d does not exist in week-based year %d", week, weekYear)
	}
	inputReplacements := []struct {
		start, end int
		value      string
	}{
		{yearStart, yearEnd, formatCalendarYear(date.Year())},
		{weekStart, weekEnd, fmt.Sprintf("%02d", int(date.Month()))},
	}
	updatedPattern := temporalPatternReplaceFieldKnown(pattern, 'Y', "uuuu")
	updatedPattern = temporalPatternReplaceFieldKnown(updatedPattern, 'w', "MM")
	updatedPattern = temporalPatternReplaceFieldKnown(updatedPattern, weekdayField, "dd")
	inputReplacements = append(inputReplacements, struct {
		start, end int
		value      string
	}{weekdayStart, weekdayEnd, fmt.Sprintf("%02d", date.Day())})
	sort.Slice(inputReplacements, func(i, j int) bool { return inputReplacements[i].start > inputReplacements[j].start })
	for _, replacement := range inputReplacements {
		input = input[:replacement.start] + replacement.value + input[replacement.end:]
	}
	return input, updatedPattern, true, nil
}

// parseTemporalWeekYear follows DateTimeFormatter's numeric Y field widths.
// A two-letter field is a reduced year based at 2000; fields of width four or
// more require the declared minimum width and an explicit sign when a
// positive value exceeds that width.
func parseTemporalWeekYear(value string, width int) (int, error) {
	if width < 1 || width > 19 {
		return 0, fmt.Errorf("invalid week-year width %d", width)
	}
	value = strings.TrimSpace(value)
	if width == 2 {
		if len(value) != 2 || value[0] < '0' || value[0] > '9' || value[1] < '0' || value[1] > '9' {
			return 0, fmt.Errorf("invalid reduced week-year")
		}
		short := int(value[0]-'0')*10 + int(value[1]-'0')
		return 2000 + short, nil
	}
	negative := strings.HasPrefix(value, "-")
	positiveSign := strings.HasPrefix(value, "+")
	digits := value
	if negative || positiveSign {
		digits = value[1:]
	}
	if digits == "" {
		return 0, fmt.Errorf("week-year is outside the supported range")
	}
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return 0, fmt.Errorf("week-year is not numeric")
		}
	}
	if width < 4 && positiveSign {
		return 0, fmt.Errorf("positive sign is not valid at this width")
	}
	if width >= 4 {
		if len(digits) < width || positiveSign && len(digits) == width || !negative && !positiveSign && len(digits) > width {
			return 0, fmt.Errorf("week-year sign or padding does not match field width")
		}
	}
	significantDigits := strings.TrimLeft(digits, "0")
	if significantDigits == "" {
		significantDigits = "0"
	}
	if len(significantDigits) > 9 {
		return 0, fmt.Errorf("week-year is outside the supported range")
	}
	parsed, _ := strconv.Atoi(significantDigits) // At most nine validated decimal digits remain.
	if parsed > 999999999 {
		return 0, fmt.Errorf("week-year is outside the supported range")
	}
	if negative {
		parsed = -parsed
	}
	return parsed, nil
}

func formatCalendarYear(year int) string {
	if year < 0 {
		// Force the wide-year parser for signed values; Go's time.Parse does
		// not accept a sign in its four-digit 2006 layout.
		return fmt.Sprintf("-%05d", -year)
	}
	return fmt.Sprintf("%04d", year)
}

func formatTemporalWeekYear(year, width int) string {
	if width == 2 {
		if year < 0 {
			year = -year
		}
		year %= 100
		return fmt.Sprintf("%02d", year)
	}
	negative := year < 0
	digits := strconv.Itoa(year)
	if negative {
		digits = digits[1:]
	}
	if len(digits) < width {
		digits = strings.Repeat("0", width-len(digits)) + digits
	}
	if negative {
		return "-" + digits
	}
	if width >= 4 && len(digits) > width {
		return "+" + digits
	}
	return digits
}

// temporalPatternReplaceFieldKnown replaces a field already validated by
// temporalPatternLayoutRequired and temporalPatternFieldSpan.
func temporalPatternReplaceFieldKnown(pattern string, field byte, replacement string) string {
	quoted := false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			if index+1 < len(pattern) && pattern[index+1] == '\'' {
				index += 2
				continue
			}
			quoted = !quoted
			index++
			continue
		}
		if !quoted && pattern[index] == field {
			end := index + 1
			for end < len(pattern) && pattern[end] == field {
				end++
			}
			return pattern[:index] + replacement + pattern[end:]
		}
		index++
	}
	return pattern
}

// normalizeTemporalPatternSupplementalFields turns Java temporal fields which
// Go's time parser cannot resolve (era, week-of-month, and aligned day-of-week
// in month) into exact literals for parsing. Their values are validated
// against the resolved calendar date afterward, preserving the original field
// semantics instead of allowing these fields to overwrite a date component.
func normalizeTemporalPatternSupplementalFields(input string, variant temporalPatternVariant, kind string) (string, temporalPatternVariant, error) {
	originalPattern := variant.pattern
	pattern := originalPattern
	fields := map[byte]bool{}
	type fieldReplacement struct {
		start, end int
		token      string
	}
	var inputReplacements []fieldReplacement
	quarterMonth := 0
	for _, field := range []byte{'G', 'W', 'F', 'Q', 'q', 'Y', 'w'} {
		if !variant.fields[field] {
			continue
		}
		start, end, err := temporalPatternFieldSpan(input, originalPattern, field)
		if err != nil {
			return "", variant, err
		}
		token := map[byte]string{'G': "~", 'W': "^", 'F': "@", 'Q': "!", 'q': "%", 'Y': "?", 'w': "&"}[field]
		if field == 'Q' || field == 'q' {
			quarter, ok := temporalPatternQuarter(input[start:end], temporalPatternFieldWidth(originalPattern, field))
			if !ok {
				return "", variant, fmt.Errorf("cypher: invalid quarter %q", input[start:end])
			}
			if !variant.fields['M'] && !variant.fields['L'] && !variant.fields['D'] {
				if variant.fields['W'] || variant.fields['F'] {
					return "", variant, fmt.Errorf("cypher: quarter cannot be combined with W/F without an explicit date")
				}
				quarterMonth = 1 + (quarter-1)*3
			}
		}
		literal := "'" + token + "'"
		inputValue := token
		if (field == 'Q' || field == 'q') && quarterMonth > 0 {
			literal = "MM-dd"
			inputValue = fmt.Sprintf("%02d-01", quarterMonth)
		}
		// FieldSpan already verified that exactly one valid instance is present,
		// so replacing that same field cannot fail here.
		pattern, _ = temporalPatternReplaceField(pattern, field, literal)
		inputReplacements = append(inputReplacements, fieldReplacement{start: start, end: end, token: inputValue})
		fields[field] = true
	}
	if len(fields) == 0 {
		return input, variant, nil
	}
	layout, parsedFields, err := temporalPatternLayoutRequired(pattern, kind)
	if err != nil {
		return "", variant, err
	}
	for field := range fields {
		parsedFields[field] = true
	}
	if variant.fields['Q'] {
		parsedFields['Q'] = true
	}
	if variant.fields['q'] {
		parsedFields['q'] = true
	}
	sort.Slice(inputReplacements, func(i, j int) bool { return inputReplacements[i].start > inputReplacements[j].start })
	for _, replacement := range inputReplacements {
		input = input[:replacement.start] + replacement.token + input[replacement.end:]
	}
	variant.pattern = pattern
	if variant.sourcePattern == "" {
		variant.sourcePattern = originalPattern
	}
	variant.layout = layout
	variant.fields = parsedFields
	return input, variant, nil
}

func validateTemporalPatternSupplementalFields(input string, variant temporalPatternVariant, parsed time.Time) (time.Time, error) {
	pattern := variant.sourcePattern
	if pattern == "" {
		return parsed, nil
	}
	for _, field := range []byte{'G', 'W', 'F', 'Q', 'q', 'Y', 'w'} {
		if !variant.fields[field] {
			continue
		}
		start, end, err := temporalPatternFieldSpan(input, pattern, field)
		if err != nil {
			return parsed, err
		}
		value := strings.TrimSpace(input[start:end])
		switch field {
		case 'G':
			era, ok := temporalPatternEra(value, temporalPatternFieldWidth(pattern, field))
			if !ok {
				return parsed, fmt.Errorf("cypher: invalid era %q", value)
			}
			if variant.fields['u'] {
				if era == 0 && parsed.Year() > 0 || era == 1 && parsed.Year() <= 0 {
					return parsed, fmt.Errorf("cypher: era %q does not match the parsed year", value)
				}
			} else if variant.fields['y'] {
				if parsed.Year() <= 0 {
					return parsed, fmt.Errorf("cypher: year-of-era must be positive")
				}
				if era == 0 {
					year := 1 - parsed.Year()
					parsed = time.Date(year, parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), parsed.Nanosecond(), parsed.Location())
				}
			}
		case 'W', 'F':
			actual, _ := strconv.Atoi(value) // The field-span regexp guarantees one or two ASCII digits.
			want := temporalPatternWeekOfMonth(parsed)
			if field == 'F' {
				want = temporalPatternDayOfWeekInMonth(parsed.Day())
			}
			if actual != want {
				return parsed, fmt.Errorf("cypher: %s %d does not match the parsed date (%s; want %d)", temporalPatternFieldName(field), actual, parsed.Format("2006-01-02"), want)
			}
		case 'Q', 'q':
			quarter, _ := temporalPatternQuarter(value, temporalPatternFieldWidth(pattern, field))
			actual := (int(parsed.Month())-1)/3 + 1
			if quarter != actual {
				return parsed, fmt.Errorf("cypher: quarter %d does not match the parsed date %s", quarter, parsed.Format("2006-01-02"))
			}
		case 'Y':
			weekYear, err := strconv.Atoi(value)
			if err != nil {
				return parsed, fmt.Errorf("cypher: invalid week-based year %q", value)
			}
			if temporalPatternFieldWidth(pattern, field) == 2 {
				weekYear += 2000
			}
			actualYear, _ := temporalPatternWeekYearAndNumber(parsed)
			if weekYear != actualYear {
				return parsed, fmt.Errorf("cypher: week-based year %d does not match the parsed date %s (want %d)", weekYear, parsed.Format("2006-01-02"), actualYear)
			}
		case 'w':
			week, _ := strconv.Atoi(value) // Field-span validation guarantees one or two digits.
			_, actualWeek := temporalPatternWeekYearAndNumber(parsed)
			if week != actualWeek {
				return parsed, fmt.Errorf("cypher: week %d does not match the parsed date %s (want %d)", week, parsed.Format("2006-01-02"), actualWeek)
			}
		}
	}
	return parsed, nil
}

func temporalPatternQuarter(value string, width int) (int, bool) {
	value = strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
	switch width {
	case 1, 2, 5:
		quarter, err := strconv.Atoi(value)
		return quarter, err == nil && quarter >= 1 && quarter <= 4
	case 3:
		if len(value) == 2 && value[0] == 'q' && value[1] >= '1' && value[1] <= '4' {
			return int(value[1] - '0'), true
		}
	case 4:
		for quarter := 1; quarter <= 4; quarter++ {
			if value == fmt.Sprintf("%d%s quarter", quarter, ordinalSuffix(quarter)) {
				return quarter, true
			}
		}
	}
	return 0, false
}

func temporalPatternFieldWidth(pattern string, field byte) int {
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			index++
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			continue
		}
		if pattern[index] == 'p' {
			for index < len(pattern) && pattern[index] == 'p' {
				index++
			}
			if index >= len(pattern) {
				return 0
			}
		}
		if pattern[index] != field {
			index++
			continue
		}
		fieldStart := index
		for index < len(pattern) && pattern[index] == field {
			index++
		}
		return index - fieldStart
	}
	return 0
}

func temporalPatternEra(value string, width int) (int, bool) {
	value = strings.ToLower(strings.Join(strings.Fields(value), " "))
	switch width {
	case 1, 2, 3:
		switch value {
		case "bc":
			return 0, true
		case "ad":
			return 1, true
		}
	case 4:
		switch value {
		case "before christ":
			return 0, true
		case "anno domini":
			return 1, true
		}
	case 5:
		switch value {
		case "b":
			return 0, true
		case "a":
			return 1, true
		}
	}
	return 0, false
}

func temporalPatternFieldName(field byte) string {
	if field == 'W' {
		return "week-of-month"
	}
	return "day-of-week-in-month"
}

func temporalPatternWeekdayField(variant temporalPatternVariant) byte {
	for _, field := range []byte{'E', 'e', 'c'} {
		if variant.fields[field] {
			return field
		}
	}
	return 0
}

// temporalPatternWeekYearStart follows Java DateTimeFormatter's English
// locale week fields: weeks start on Sunday and week 1 contains January 1.
func temporalPatternWeekYearStart(year int, location *time.Location) time.Time {
	if location == nil {
		location = time.UTC
	}
	jan1 := time.Date(year, time.January, 1, 0, 0, 0, 0, location)
	return jan1.AddDate(0, 0, -int(jan1.Weekday()))
}

func temporalPatternWeekOfMonth(date time.Time) int {
	monthStart := time.Date(date.Year(), date.Month(), 1, 0, 0, 0, 0, date.Location())
	return (date.Day()-1+int(monthStart.Weekday()))/7 + 1
}

func temporalPatternDayOfWeekInMonth(day int) int {
	return (day-1)/7 + 1
}

func temporalPatternWeekDate(year, week, dayOfWeek int) (time.Time, error) {
	start := temporalPatternWeekYearStart(year, time.UTC)
	next := temporalPatternWeekYearStart(year+1, time.UTC)
	weeksInYear := int(next.Sub(start) / (7 * 24 * time.Hour))
	if week < 1 || week > weeksInYear {
		return time.Time{}, fmt.Errorf("cypher: week %d does not exist in week-based year %d", week, year)
	}
	return start.AddDate(0, 0, (week-1)*7+dayOfWeek-1), nil
}

func temporalPatternWeekYearAndNumber(date time.Time) (int, int) {
	year := date.Year()
	start := temporalPatternWeekYearStart(year, date.Location())
	if next := temporalPatternWeekYearStart(year+1, date.Location()); !date.Before(next) {
		year++
		start = next
	}
	week := int(date.Sub(start)/(7*24*time.Hour)) + 1
	return year, week
}

func validateTemporalPatternWeekday(input string, variant temporalPatternVariant, parsed time.Time) error {
	field := temporalPatternWeekdayField(variant)
	if field == 0 {
		return nil
	}
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, field)
	if err != nil {
		return err
	}
	if variant.fields[temporalPatternNarrowWeekdayMarker] {
		glyph := strings.ToUpper(input[start:end])
		var weekday time.Weekday
		var ok bool
		if len(glyph) == 1 {
			weekday, ok = temporalPatternCanonicalNarrowWeekdays[glyph[0]]
		}
		if !ok || weekday != parsed.Weekday() {
			return fmt.Errorf("cypher: day-of-week %q does not match the parsed date", input[start:end])
		}
		return nil
	}
	if variant.fields[temporalPatternNumericWeekdayMarker] {
		weekday, err := strconv.Atoi(input[start:end])
		if err != nil || weekday != int(parsed.Weekday())+1 {
			return fmt.Errorf("cypher: day-of-week %q does not match the parsed date", input[start:end])
		}
		return nil
	}
	weekday, ok := temporalPatternEnglishWeekdays[strings.ToLower(input[start:end])]
	if !ok {
		return fmt.Errorf("cypher: invalid day-of-week %q", input[start:end])
	}
	if weekday != parsed.Weekday() {
		return fmt.Errorf("cypher: day-of-week %q does not match the parsed date", input[start:end])
	}
	return nil
}

func normalizeTemporalPatternWeekdayToken(input string, variant temporalPatternVariant) (string, error) {
	field := temporalPatternWeekdayField(variant)
	if field == 0 || !variant.fields[temporalPatternNarrowWeekdayMarker] && !variant.fields[temporalPatternNumericWeekdayMarker] {
		return input, nil
	}
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, field)
	if err != nil {
		return "", err
	}
	if variant.fields[temporalPatternNumericWeekdayMarker] {
		return input[:start] + "Mon" + input[end:], nil
	}
	glyph := strings.ToUpper(input[start:end])
	var weekday time.Weekday
	var ok bool
	if len(glyph) == 1 {
		weekday, ok = temporalPatternCanonicalNarrowWeekdays[glyph[0]]
	}
	if !ok {
		return "", fmt.Errorf("cypher: invalid narrow day-of-week %q", input[start:end])
	}
	return input[:start] + weekday.String()[:3] + input[end:], nil
}

// parseDateTimePatternVariant handles Java DateTimeFormatter's VV zone-ID
// field, which Go's time layouts cannot represent. Its span is extracted from
// the pattern (for example, "2024-06-01 in Europe/Rome at 12:00").
func parseDateTimePatternVariant(input string, variant temporalPatternVariant, local bool) (time.Time, error) {
	if zoneField, zoneWidth, ok := temporalPatternLocalizedZoneField(variant.pattern); ok {
		return parseDateTimePatternLocalizedZone(input, variant, local, zoneField, zoneWidth)
	}
	if !variant.fields['V'] {
		return parseTemporalPatternTime(input, variant.layout, variant, "datetime", time.UTC)
	}
	if local {
		return time.Time{}, fmt.Errorf("cypher: localdatetime() pattern does not accept timezone IDs")
	}
	parseVariant := variant
	if variant.fields['D'] {
		var err error
		input, err = normalizeTemporalPatternOrdinalDay(input, variant)
		if err != nil {
			return time.Time{}, err
		}
		parseVariant.fields = make(map[byte]bool, len(variant.fields))
		for field, present := range variant.fields {
			parseVariant.fields[field] = present
		}
		parseVariant.fields['D'] = false
	}
	zoneStart, zoneEnd, zoneName, err := temporalPatternZoneSpan(input, variant.pattern)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := loadTemporalPatternLocation(zoneName)
	if err != nil {
		return time.Time{}, fmt.Errorf("cypher: unknown timezone %q", zoneName)
	}
	baseInput := input[:zoneStart] + input[zoneEnd:]
	basePattern, err := temporalPatternWithoutField(variant.pattern, 'V')
	if err != nil {
		return time.Time{}, err
	}
	parseVariant.pattern = basePattern
	baseLayout := variant.layout
	if zoneEnd == len(input) {
		baseInput = strings.TrimRight(baseInput, " \t")
		baseLayout = strings.TrimRight(baseLayout, " \t")
		parseVariant.pattern = strings.TrimRight(parseVariant.pattern, " \t")
	}
	if datetimeHasExplicitOffset(baseInput) {
		parsed, err := parseTemporalPatternTime(baseInput, baseLayout, parseVariant, "datetime", time.UTC)
		if err != nil {
			return time.Time{}, err
		}
		return withZoneName(parsed, zoneName, true)
	}
	wall, err := parseTemporalPatternTime(baseInput, baseLayout, parseVariant, "datetime", time.UTC)
	if err != nil {
		return time.Time{}, err
	}
	year, month, day := wall.Date()
	hour, minute, second := wall.Clock()
	return neo4jWallClockDate(year, month, day, hour, minute, second, wall.Nanosecond(), loc), nil
}

func parseDateTimePatternLocalizedZone(input string, variant temporalPatternVariant, local bool, field byte, width int) (time.Time, error) {
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, field)
	if err != nil {
		return time.Time{}, err
	}
	zoneName := input[start:end]
	baseInput := input[:start] + input[end:]
	// FieldSpan has already validated one complete occurrence of this field in
	// the entire pattern, so removing that same occurrence cannot fail.
	basePattern, _ := temporalPatternWithoutField(variant.pattern, field)
	if end == len(input) {
		baseInput = strings.TrimRight(baseInput, " \t")
		basePattern = strings.TrimRight(basePattern, " \t")
	}
	baseLayout, baseFields, err := temporalPatternLayoutRequired(basePattern, "datetime")
	if err != nil {
		return time.Time{}, err
	}
	wall, err := parseTemporalPatternTime(baseInput, baseLayout, temporalPatternVariant{
		pattern: basePattern,
		layout:  baseLayout,
		fields:  baseFields,
	}, "datetime", time.UTC)
	if err != nil {
		return time.Time{}, err
	}
	location, err := resolveTemporalPatternZoneName(zoneName, field, width, wall)
	if err != nil {
		return time.Time{}, err
	}
	if local {
		return wall, nil
	}
	// As above, FieldSpan guarantees that replacement sees exactly one field.
	pattern, _ := temporalPatternReplaceField(variant.pattern, field, "VV")
	input = input[:start] + location.String() + input[end:]
	layout, fields, err := temporalPatternLayoutRequired(pattern, "datetime")
	if err != nil {
		return time.Time{}, err
	}
	variant.pattern, variant.layout, variant.fields = pattern, layout, fields
	return parseDateTimePatternVariant(input, variant, false)
}

func resolveTemporalPatternZoneName(name string, field byte, width int, wall time.Time) (*time.Location, error) {
	if name == "UTC" || name == "GMT" {
		return time.FixedZone(name, 0), nil
	}
	if strings.Contains(name, "/") {
		if location, err := time.LoadLocation(name); err == nil {
			return location, nil
		}
	}
	year, _, _ := wall.Date()
	hour, minute, second := wall.Clock()
	matches := func(location *time.Location) bool {
		for _, candidateDate := range []time.Time{
			wall,
			time.Date(year, time.January, 15, hour, minute, second, wall.Nanosecond(), location),
			time.Date(year, time.July, 15, hour, minute, second, wall.Nanosecond(), location),
		} {
			candidate := neo4jWallClockDate(candidateDate.Year(), candidateDate.Month(), candidateDate.Day(), hour, minute, second, wall.Nanosecond(), location)
			if strings.EqualFold(formatTemporalZoneName(candidate, field, width), name) {
				return true
			}
		}
		return false
	}
	for _, preferred := range temporalPreferredZoneIDs(name) {
		location, err := time.LoadLocation(preferred)
		if err == nil && matches(location) {
			return location, nil
		}
	}
	zones := gointl.SupportedTimeZones()
	sort.Strings(zones)
	for _, zone := range zones {
		location, err := time.LoadLocation(zone)
		if err == nil && matches(location) {
			return location, nil
		}
	}
	return nil, fmt.Errorf("cypher: unknown timezone name %q", name)
}

func temporalPreferredZoneIDs(name string) []string {
	switch strings.ToLower(name) {
	case "pst", "pdt", "pt", "pacific standard time", "pacific daylight time", "pacific time":
		return []string{"America/Los_Angeles"}
	case "cet", "cest", "central european time", "central european standard time", "central european summer time":
		return []string{"Europe/Paris"}
	case "india standard time":
		return []string{"Asia/Kolkata"}
	case "kolkata time":
		return []string{"Asia/Kolkata"}
	default:
		return nil
	}
}

func temporalPatternLocalizedZoneField(pattern string) (byte, int, bool) {
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			index++
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			continue
		}
		if pattern[index] != 'z' && pattern[index] != 'v' {
			index++
			continue
		}
		field := pattern[index]
		end := index + 1
		for end < len(pattern) && pattern[end] == field {
			end++
		}
		return field, end - index, true
	}
	return 0, 0, false
}

func temporalPatternReplaceField(pattern string, field byte, replacement string) (string, error) {
	var result strings.Builder
	replaced := false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			start := index
			index++
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			result.WriteString(pattern[start:index])
			continue
		}
		if pattern[index] != field {
			result.WriteByte(pattern[index])
			index++
			continue
		}
		end := index + 1
		for end < len(pattern) && pattern[end] == field {
			end++
		}
		if replaced {
			return "", fmt.Errorf("cypher: temporal pattern may contain only one %c field", field)
		}
		replaced = true
		result.WriteString(replacement)
		index = end
	}
	if !replaced {
		return "", fmt.Errorf("cypher: temporal pattern does not contain %c", field)
	}
	return result.String(), nil
}

// time.LoadLocation("UTC") returns the same singleton as an unzoned UTC
// instant. Keep an explicitly parsed VV zone distinguishable so Neo4j-style
// rendering can retain the named zone ([UTC]) instead of collapsing it to Z.
func loadTemporalPatternLocation(name string) (*time.Location, error) {
	if name == "UTC" {
		return time.FixedZone("UTC", 0), nil
	}
	return time.LoadLocation(name)
}

func parseTemporalPatternTime(input, layout string, variant temporalPatternVariant, kind string, location *time.Location) (time.Time, error) {
	if temporalPatternHasTwelveHourField(variant.fields) || variant.fields['k'] || variant.fields['B'] {
		var err error
		input, variant, err = normalizeTemporalPatternHourFields(input, variant, kind)
		if err != nil {
			return time.Time{}, err
		}
		layout = variant.layout
	}
	if variant.fields['D'] {
		var err error
		input, err = normalizeTemporalPatternOrdinalDay(input, variant)
		if err != nil {
			return time.Time{}, err
		}
	}
	input, err := normalizeTemporalPatternWeekdayToken(input, variant)
	if err != nil {
		return time.Time{}, err
	}
	input, dayNanos, subsecond, err := normalizeTemporalPatternDayTimeFields(input, variant)
	if err != nil {
		return time.Time{}, err
	}
	var offsetSeconds int
	var hasOffset bool
	if variant.modifiedJulianDayDate != nil {
		offsetSeconds, hasOffset, err = temporalPatternOffsetSeconds(input, variant.pattern)
		if err != nil {
			return time.Time{}, err
		}
	}
	input, err = normalizeTemporalPatternOffsets(input, variant.pattern)
	if err != nil {
		return time.Time{}, err
	}
	if variant.modifiedJulianDayDate != nil {
		parsed, err := parseTemporalPatternModifiedJulianDateTime(input, variant, location, offsetSeconds, hasOffset)
		if err != nil {
			return time.Time{}, err
		}
		return applyTemporalPatternDayTime(parsed, dayNanos, subsecond, variant.fields)
	}
	parsed, err := time.ParseInLocation(layout, input, location)
	if err == nil {
		return applyTemporalPatternDayTime(parsed, dayNanos, subsecond, variant.fields)
	}
	fallbackPattern, changed := temporalPatternOptionalOffsetSeconds(variant.pattern)
	if !changed {
		return time.Time{}, err
	}
	fallbackLayout, _, _ := temporalPatternLayoutRequired(fallbackPattern, kind)
	if layout != variant.layout {
		fallbackLayout = strings.TrimRight(fallbackLayout, " \t")
	}
	if parsed, fallbackErr := time.ParseInLocation(fallbackLayout, input, location); fallbackErr == nil {
		return applyTemporalPatternDayTime(parsed, dayNanos, subsecond, variant.fields)
	}
	return time.Time{}, err
}

func parseTemporalPatternModifiedJulianDateTime(input string, variant temporalPatternVariant, location *time.Location, offsetSeconds int, hasOffset bool) (time.Time, error) {
	date := variant.modifiedJulianDayDate
	if date == nil {
		return time.Time{}, fmt.Errorf("cypher: missing modified-Julian-day date")
	}
	read := func(field byte) (int, error) {
		if !variant.fields[field] {
			return 0, nil
		}
		start, end, err := temporalPatternFieldSpan(input, variant.pattern, field)
		if err != nil {
			return 0, err
		}
		value, err := strconv.Atoi(input[start:end])
		if err != nil {
			return 0, fmt.Errorf("cypher: invalid temporal field %q", input[start:end])
		}
		return value, nil
	}
	hour, err := read('H')
	if err != nil {
		return time.Time{}, err
	}
	minute, err := read('m')
	if err != nil {
		return time.Time{}, err
	}
	second, err := read('s')
	if err != nil {
		return time.Time{}, err
	}
	nanosecond := 0
	if variant.fields['S'] {
		start, end, err := temporalPatternFieldSpan(input, variant.pattern, 'S')
		if err != nil {
			return time.Time{}, err
		}
		fraction := input[start:end]
		nanosecond, err = strconv.Atoi(fraction)
		if err != nil {
			return time.Time{}, fmt.Errorf("cypher: invalid temporal fraction %q", fraction)
		}
		for len(fraction) < 9 {
			nanosecond *= 10
			fraction += "0"
		}
	}
	if hour > 23 || minute > 59 || second > 59 || nanosecond < 0 || nanosecond >= 1_000_000_000 {
		return time.Time{}, fmt.Errorf("cypher: time field is outside its valid range")
	}
	if hasOffset {
		location = time.FixedZone("", offsetSeconds)
	} else if location == nil {
		location = time.UTC
	}
	year, month, day := date.Date()
	parsed := time.Date(year, month, day, hour, minute, second, nanosecond, location)
	py, pm, pd := parsed.Date()
	if py != year || pm != month || pd != day || parsed.Hour() != hour || parsed.Minute() != minute || parsed.Second() != second {
		return time.Time{}, fmt.Errorf("cypher: temporal fields are outside their valid range")
	}
	return parsed, nil
}

func temporalPatternOffsetSeconds(input, pattern string) (int, bool, error) {
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			index++
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			continue
		}
		field := pattern[index]
		if field == 'p' {
			for index < len(pattern) && pattern[index] == 'p' {
				index++
			}
			if index >= len(pattern) {
				return 0, false, fmt.Errorf("cypher: temporal pad modifier must precede a field")
			}
			field = pattern[index]
		}
		if !strings.ContainsRune("XxZO", rune(field)) {
			index++
			continue
		}
		end := index + 1
		for end < len(pattern) && pattern[end] == field {
			end++
		}
		start, stop, err := temporalPatternFieldSpan(input, pattern, field)
		if err != nil {
			return 0, false, err
		}
		value := input[start:stop]
		if field == 'O' || field == 'Z' && end-index == 4 {
			value, err = normalizeLocalizedOffset(value)
		} else if field == 'Z' && end-index == 5 {
			value, err = normalizeExtendedOffset(value)
		}
		if err != nil {
			return 0, false, err
		}
		if value == "Z" {
			return 0, true, nil
		}
		if !temporalPatternOffsetComponentsValid(value) {
			return 0, false, fmt.Errorf("cypher: invalid timezone offset %q", value)
		}
		seconds, ok := parseOffset(value)
		if !ok {
			return 0, false, fmt.Errorf("cypher: invalid timezone offset %q", value)
		}
		if seconds < -18*60*60 || seconds > 18*60*60 {
			return 0, false, fmt.Errorf("cypher: timezone offset %q is outside the supported range", value)
		}
		return seconds, true, nil
	}
	return 0, false, nil
}

func temporalPatternOffsetComponentsValid(value string) bool {
	if len(value) < 2 || value[0] != '+' && value[0] != '-' {
		return false
	}
	digits := strings.ReplaceAll(value[1:], ":", "")
	if len(digits) != 2 && len(digits) != 4 && len(digits) != 6 {
		return false
	}
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	hour, _ := strconv.Atoi(digits[:2])
	minute, second := 0, 0
	if len(digits) >= 4 {
		minute, _ = strconv.Atoi(digits[2:4])
	}
	if len(digits) == 6 {
		second, _ = strconv.Atoi(digits[4:6])
	}
	return hour <= 18 && minute < 60 && second < 60 && (hour < 18 || minute == 0 && second == 0)
}

// A, N, and n are Java DateTimeFormatter's milli-of-day, nano-of-day, and
// nano-of-second fields. Go layouts have no corresponding tokens, so their
// pattern-matched input spans are extracted and their surrounding literals
// remain in the layout.
func normalizeTemporalPatternDayTimeFields(input string, variant temporalPatternVariant) (string, *int64, *int, error) {
	var totalNanos *int64
	var subsecond *int
	type span struct{ start, end int }
	var spans []span
	for _, field := range []byte{'A', 'N', 'n'} {
		if !variant.fields[field] {
			continue
		}
		start, end, err := temporalPatternFieldSpan(input, variant.pattern, field)
		if err != nil {
			return "", nil, nil, err
		}
		// DateTimeFormatter permits a minimum field width through 19 digits.
		// Parse and range-check before converting A to nanoseconds to avoid both
		// int64 overflow and accepting oversized values after wraparound.
		value, parseErr := strconv.ParseInt(input[start:end], 10, 64)
		if parseErr != nil {
			return "", nil, nil, fmt.Errorf("cypher: temporal %c field is outside its supported range", field)
		}
		if field == 'n' {
			if value < 0 || value >= int64(time.Second) {
				return "", nil, nil, fmt.Errorf("cypher: temporal n field is outside the range of one second")
			}
			valueCopy := int(value)
			subsecond = &valueCopy
			spans = append(spans, span{start: start, end: end})
			continue
		}
		if field == 'A' {
			if value < 0 || value >= 24*60*60*1000 {
				return "", nil, nil, fmt.Errorf("cypher: temporal A field is outside the range of one day")
			}
			value *= int64(time.Millisecond)
		} else if value < 0 || value >= int64(24*time.Hour) {
			return "", nil, nil, fmt.Errorf("cypher: temporal N field is outside the range of one day")
		}
		if totalNanos != nil && *totalNanos != value {
			return "", nil, nil, fmt.Errorf("cypher: temporal A and N fields describe different times")
		}
		valueCopy := value
		totalNanos = &valueCopy
		spans = append(spans, span{start: start, end: end})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	for _, fieldSpan := range spans {
		input = input[:fieldSpan.start] + input[fieldSpan.end:]
	}
	return input, totalNanos, subsecond, nil
}

func applyTemporalPatternDayTime(parsed time.Time, totalNanos *int64, subsecond *int, fields map[byte]bool) (time.Time, error) {
	if totalNanos == nil {
		if subsecond != nil {
			if fields['S'] && parsed.Nanosecond() != *subsecond {
				return time.Time{}, fmt.Errorf("cypher: temporal n field does not match the explicit fraction field")
			}
			return time.Date(parsed.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), *subsecond, parsed.Location()), nil
		}
		return parsed, nil
	}
	remaining := *totalNanos
	hour := int(remaining / int64(time.Hour))
	remaining %= int64(time.Hour)
	minute := int(remaining / int64(time.Minute))
	remaining %= int64(time.Minute)
	second := int(remaining / int64(time.Second))
	nanosecond := int(remaining % int64(time.Second))
	if subsecond != nil && nanosecond != *subsecond {
		return time.Time{}, fmt.Errorf("cypher: temporal n field does not match the A/N field")
	}
	if fields['H'] && parsed.Hour() != hour || fields['h'] && parsed.Hour()%12 != hour%12 || fields['K'] && parsed.Hour()%12 != hour%12 || fields['k'] && (parsed.Hour()-1)%24 != (hour-1)%24 || fields['m'] && parsed.Minute() != minute || fields['s'] && parsed.Second() != second || fields['S'] && parsed.Nanosecond() != nanosecond {
		return time.Time{}, fmt.Errorf("cypher: temporal A/N field does not match the other time fields")
	}
	return time.Date(parsed.Year(), parsed.Month(), parsed.Day(), hour, minute, second, nanosecond, parsed.Location()), nil
}

// normalizeTemporalPatternOffsets converts localized O/ZZZZ values and fills
// omitted seconds in Java's ZZZZZ offset form so Go's layouts can parse them.
// Replacements run right-to-left because a VV zone ID may be interleaved.
func normalizeTemporalPatternOffsets(input, pattern string) (string, error) {
	type replacement struct {
		start, end int
		value      string
	}
	replacements := make([]replacement, 0, 2)
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			index++
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			continue
		}
		field := pattern[index]
		if field != 'O' && field != 'Z' {
			index++
			continue
		}
		end := index + 1
		for end < len(pattern) && pattern[end] == field {
			end++
		}
		width := end - index
		localized := field == 'O' && (width == 1 || width == 4) || field == 'Z' && width == 4
		extended := field == 'Z' && width == 5
		if !localized && !extended {
			index = end
			continue
		}
		start, stop, err := temporalPatternFieldSpan(input, pattern, field)
		if err != nil {
			return "", err
		}
		value := input[start:stop]
		if localized {
			value, err = normalizeLocalizedOffset(value)
			if err != nil {
				return "", err
			}
		} else {
			value, err = normalizeExtendedOffset(value)
			if err != nil {
				return "", err
			}
		}
		replacements = append(replacements, replacement{start: start, end: stop, value: value})
		index = end
	}
	for left, right := 0, len(replacements)-1; left < right; left, right = left+1, right-1 {
		replacements[left], replacements[right] = replacements[right], replacements[left]
	}
	for _, item := range replacements {
		input = input[:item.start] + item.value + input[item.end:]
	}
	return input, nil
}

func normalizeLocalizedOffset(value string) (string, error) {
	match := localizedOffsetRE.FindStringSubmatch(value)
	if match == nil {
		return "", fmt.Errorf("cypher: invalid localized timezone offset %q", value)
	}
	if match[1] == "" {
		return "Z", nil
	}
	hours, _ := strconv.Atoi(match[2])
	minutes := 0
	if match[3] != "" {
		minutes, _ = strconv.Atoi(match[3])
	}
	seconds := 0
	if match[4] != "" {
		seconds, _ = strconv.Atoi(match[4])
	}
	if hours > 18 || minutes > 59 || seconds > 59 || hours == 18 && (minutes != 0 || seconds != 0) {
		return "", fmt.Errorf("cypher: localized timezone offset %q is outside the supported range", value)
	}
	return fmt.Sprintf("%s%02d:%02d:%02d", match[1], hours, minutes, seconds), nil
}

var localizedOffsetRE = regexp.MustCompile(`^GMT(?:([+-])(\d{1,2})(?::(\d{2})(?::(\d{2}))?)?)?$`)

func normalizeExtendedOffset(value string) (string, error) {
	if value == "Z" {
		return value, nil
	}
	match := extendedOffsetRE.FindStringSubmatch(value)
	if match == nil {
		return "", fmt.Errorf("cypher: invalid extended timezone offset %q", value)
	}
	hours, _ := strconv.Atoi(match[2])
	minutes, _ := strconv.Atoi(match[3])
	seconds := 0
	if match[4] != "" {
		seconds, _ = strconv.Atoi(match[4])
	}
	if hours > 18 || minutes > 59 || seconds > 59 || hours == 18 && (minutes != 0 || seconds != 0) {
		return "", fmt.Errorf("cypher: extended timezone offset %q is outside the supported range", value)
	}
	if match[4] == "" {
		return value + ":00", nil
	}
	return value, nil
}

var extendedOffsetRE = regexp.MustCompile(`^([+-])(\d{2}):(\d{2})(?::(\d{2}))?$`)

func temporalPatternWithoutField(pattern string, field byte) (string, error) {
	var result strings.Builder
	removed := false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			if index+1 < len(pattern) && pattern[index+1] == '\'' {
				result.WriteString("''")
				index += 2
				continue
			}
			start := index
			index++
			closed := false
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					closed = true
					break
				}
				index++
			}
			if !closed {
				return "", fmt.Errorf("cypher: temporal pattern has an unterminated quoted literal")
			}
			result.WriteString(pattern[start:index])
			continue
		}
		if pattern[index] == 'p' {
			padEnd := index + 1
			for padEnd < len(pattern) && pattern[padEnd] == 'p' {
				padEnd++
			}
			if padEnd >= len(pattern) || !isASCIIAlpha(pattern[padEnd]) || pattern[padEnd] == 'p' {
				return "", fmt.Errorf("cypher: temporal pad modifier must precede a field")
			}
			fieldEnd := padEnd + 1
			for fieldEnd < len(pattern) && pattern[fieldEnd] == pattern[padEnd] {
				fieldEnd++
			}
			if pattern[padEnd] == field {
				if removed {
					return "", fmt.Errorf("cypher: temporal pattern may contain only one %s field", string(field))
				}
				removed = true
			} else {
				result.WriteString(pattern[index:fieldEnd])
			}
			index = fieldEnd
			continue
		}
		if pattern[index] == field {
			if removed {
				return "", fmt.Errorf("cypher: temporal pattern may contain only one %s field", string(field))
			}
			removed = true
			for index < len(pattern) && pattern[index] == field {
				index++
			}
			continue
		}
		result.WriteByte(pattern[index])
		index++
	}
	if !removed {
		return "", fmt.Errorf("cypher: temporal pattern does not contain %s", string(field))
	}
	return result.String(), nil
}

func normalizeTemporalPatternOrdinalDay(input string, variant temporalPatternVariant) (string, error) {
	if !variant.fields['D'] {
		return input, nil
	}
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, 'D')
	if err != nil {
		return "", err
	}
	day, _ := strconv.Atoi(input[start:end]) // The field-span regex guarantees one to three digits.
	if day < 1 || day > 366 {
		return "", fmt.Errorf("cypher: day-of-year must be between 1 and 366")
	}
	return input[:start] + fmt.Sprintf("%03d", day) + input[end:], nil
}

func normalizeTemporalPatternModifiedJulianDay(input string, variant temporalPatternVariant, kind string) (string, temporalPatternVariant, error) {
	if !variant.fields['g'] {
		return input, variant, nil
	}
	input, err := normalizeTemporalPatternPadding(input, variant.pattern)
	if err != nil {
		return "", variant, err
	}
	pattern, err := temporalPatternSubstituteField(variant.pattern, 'g', "yyyy-MM-dd")
	if err != nil {
		return "", variant, err
	}
	if variant.fields['y'] || variant.fields['M'] || variant.fields['d'] || variant.fields['D'] {
		return "", variant, fmt.Errorf("cypher: modified-Julian-day field cannot be combined with calendar date fields")
	}
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, 'g')
	if err != nil {
		return "", variant, err
	}
	day, err := strconv.ParseInt(input[start:end], 10, 64)
	if err != nil {
		return "", variant, fmt.Errorf("cypher: invalid modified-Julian-day value %q", input[start:end])
	}
	epoch := time.Date(1858, time.November, 17, 0, 0, 0, 0, time.UTC)
	minDay := (time.Date(-999999999, time.January, 1, 0, 0, 0, 0, time.UTC).Unix() - epoch.Unix()) / 86400
	maxDay := (time.Date(999999999, time.December, 31, 0, 0, 0, 0, time.UTC).Unix() - epoch.Unix()) / 86400
	if day < minDay || day > maxDay {
		return "", variant, fmt.Errorf("cypher: modified-Julian-day value %d is outside the supported date range", day)
	}
	date := time.Unix(epoch.Unix()+day*86400, 0).UTC()
	dateText := formatTemporalDate(date)
	input = input[:start] + dateText + input[end:]
	layout, fields, err := temporalPatternLayoutRequired(pattern, kind)
	if err != nil {
		return "", variant, err
	}
	return input, temporalPatternVariant{pattern: pattern, layout: layout, fields: fields, modifiedJulianDayDate: &date}, nil
}

func temporalPatternSubstituteField(pattern string, field byte, replacement string) (string, error) {
	var result strings.Builder
	replaced := false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			start := index
			index++
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			result.WriteString(pattern[start:index])
			continue
		}
		start := index
		if pattern[index] == 'p' {
			for index < len(pattern) && pattern[index] == 'p' {
				index++
			}
			if index >= len(pattern) || !isASCIIAlpha(pattern[index]) || pattern[index] == 'p' {
				return "", fmt.Errorf("cypher: temporal pad modifier must precede a field")
			}
		}
		if pattern[index] != field {
			result.WriteByte(pattern[start])
			index = start + 1
			continue
		}
		for index < len(pattern) && pattern[index] == field {
			index++
		}
		if replaced {
			return "", fmt.Errorf("cypher: temporal pattern may contain only one %s field", string(field))
		}
		replaced = true
		result.WriteString(replacement)
	}
	if !replaced {
		return "", fmt.Errorf("cypher: temporal pattern does not contain %s", string(field))
	}
	return result.String(), nil
}

func temporalPatternOptionalOffsetSeconds(pattern string) (string, bool) {
	var fallback strings.Builder
	changed, quoted := false, false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			fallback.WriteByte(pattern[index])
			index++
			if index < len(pattern) && pattern[index] == '\'' {
				fallback.WriteByte(pattern[index])
				index++
				continue
			}
			quoted = !quoted
			continue
		}
		char := pattern[index]
		if !quoted && (char == 'X' || char == 'x') {
			end := index + 1
			for end < len(pattern) && pattern[end] == char {
				end++
			}
			width := end - index
			if width == 4 || width == 5 {
				width -= 2
				changed = true
			}
			fallback.WriteString(strings.Repeat(string(char), width))
			index = end
			continue
		}
		fallback.WriteByte(char)
		index++
	}
	return fallback.String(), changed
}

func temporalPatternZoneSpan(input, pattern string) (int, int, string, error) {
	start, end, err := temporalPatternFieldSpan(input, pattern, 'V')
	if err != nil {
		return 0, 0, "", err
	}
	return start, end, input[start:end], nil
}

func temporalPatternFieldSpan(input, pattern string, captureField byte) (int, int, error) {
	var expression strings.Builder
	group := 0
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' {
			index++
			var literal strings.Builder
			closed := false
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						literal.WriteByte('\'')
						index += 2
						continue
					}
					index++
					closed = true
					break
				}
				literal.WriteByte(pattern[index])
				index++
			}
			if !closed {
				return 0, 0, fmt.Errorf("cypher: temporal pattern has an unterminated quoted literal")
			}
			expression.WriteString(regexp.QuoteMeta(literal.String()))
			continue
		}
		if !isASCIIAlpha(char) {
			expression.WriteString(regexp.QuoteMeta(string(char)))
			index++
			continue
		}
		padWidth := 0
		if char == 'p' {
			padEnd := index + 1
			for padEnd < len(pattern) && pattern[padEnd] == 'p' {
				padEnd++
			}
			if padEnd >= len(pattern) || !isASCIIAlpha(pattern[padEnd]) || pattern[padEnd] == 'p' {
				return 0, 0, fmt.Errorf("cypher: temporal pad modifier must precede a field")
			}
			padWidth = padEnd - index
			index = padEnd
			char = pattern[index]
		}
		end := index + 1
		for end < len(pattern) && pattern[end] == char {
			end++
		}
		width := end - index
		fragment, err := temporalPatternFieldRegexp(char, width)
		if err != nil {
			return 0, 0, err
		}
		if padWidth > 0 {
			fragment = fmt.Sprintf(` {0,%d}%s`, padWidth-1, fragment)
		}
		if char == captureField {
			if group > 0 {
				return 0, 0, fmt.Errorf("cypher: temporal pattern may contain only one %s field", strings.Repeat(string(char), width))
			}
			group++
			expression.WriteString("(")
			expression.WriteString(fragment)
			expression.WriteString(")")
		} else {
			expression.WriteString("(?:")
			expression.WriteString(fragment)
			expression.WriteString(")")
		}
		index = end
	}
	compiled := regexp.MustCompile("^" + expression.String() + "$")
	indices := compiled.FindStringSubmatchIndex(input)
	if indices == nil || group == 0 || len(indices) < 4 || indices[2] < 0 {
		if captureField == 'V' {
			return 0, 0, fmt.Errorf("cypher: datetime() pattern with VV does not match its input")
		}
		return 0, 0, fmt.Errorf("cypher: temporal pattern field %q does not match its input", string(captureField))
	}
	return indices[2], indices[3], nil
}

func normalizeTemporalPatternPadding(input, pattern string) (string, error) {
	type replacement struct {
		start, end int
		value      string
	}
	var replacements []replacement
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' {
			index++
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			continue
		}
		if char != 'p' {
			index++
			continue
		}
		padEnd := index + 1
		for padEnd < len(pattern) && pattern[padEnd] == 'p' {
			padEnd++
		}
		if padEnd >= len(pattern) || !isASCIIAlpha(pattern[padEnd]) || pattern[padEnd] == 'p' {
			return "", fmt.Errorf("cypher: temporal pad modifier must precede a field")
		}
		padWidth := padEnd - index
		field := pattern[padEnd]
		fieldEnd := padEnd + 1
		for fieldEnd < len(pattern) && pattern[fieldEnd] == field {
			fieldEnd++
		}
		start, end, err := temporalPatternFieldSpan(input, pattern, field)
		if err != nil {
			return "", err
		}
		padded := input[start:end]
		value := strings.TrimLeft(padded, " ")
		if value == "" || len(padded) != padWidth {
			return "", fmt.Errorf("cypher: temporal field %q exceeds pad width %d", pattern[padEnd:fieldEnd], padWidth)
		}
		replacements = append(replacements, replacement{start: start, end: end, value: value})
		index = fieldEnd
	}
	sort.Slice(replacements, func(i, j int) bool { return replacements[i].start > replacements[j].start })
	for _, item := range replacements {
		input = input[:item.start] + item.value + input[item.end:]
	}
	return input, nil
}

func temporalPatternFieldRegexp(char byte, width int) (string, error) {
	digits := func(width int) string {
		if width == 1 {
			return `\d{1,2}`
		}
		return fmt.Sprintf(`\d{%d}`, width)
	}
	switch char {
	case 'Y':
		if width == 2 {
			return `\d{2}`, nil
		}
		if width >= 1 && width <= 3 {
			return `[+-]?\d{1,9}`, nil
		}
		if width >= 4 && width <= 19 {
			return fmt.Sprintf(`(?:-\d{%d,}|\+\d{%d,}|\d{%d})`, width, width+1, width), nil
		}
	case 'w':
		if width == 1 {
			return `\d{1,2}`, nil
		}
		if width == 2 {
			return `\d{2}`, nil
		}
	case 'V':
		if width != 2 {
			break
		}
		return `[A-Za-z_][A-Za-z0-9_+.-]*(?:/[A-Za-z0-9_+.-]+)*`, nil
	case 'z':
		if width >= 1 && width <= 4 {
			return `(?:[A-Za-z][A-Za-z ]*|GMT[+-]\d{1,2}(?::?\d{2})?)`, nil
		}
	case 'v':
		if width == 1 || width == 4 {
			return `(?:[A-Za-z][A-Za-z ]*|GMT[+-]\d{1,2}(?::?\d{2})?)`, nil
		}
	case 'g':
		if width == 1 {
			return `[+-]?\d+`, nil
		}
		return fmt.Sprintf(`[+-]?\d{%d,}`, width), nil
	case 'G':
		switch width {
		case 1, 2, 3:
			return `[A-Za-z]+`, nil
		case 4:
			return `[A-Za-z]+(?: [A-Za-z]+)?`, nil
		case 5:
			return `(?i:A|B)`, nil
		}
	case 'Q', 'q':
		switch width {
		case 1, 2:
			return `\d{1,2}`, nil
		case 3:
			return `(?i:Q[1-4])`, nil
		case 4:
			return `(?i:[1-4](?:st|nd|rd|th) quarter)`, nil
		case 5:
			return `[1-4]`, nil
		}
	case 'W', 'F':
		if width == 1 {
			return `\d{1,2}`, nil
		}
	case 'D':
		switch width {
		case 1:
			return `\d{1,3}`, nil
		case 2:
			return `\d{2,3}`, nil
		case 3:
			return `\d{3}`, nil
		}
	case 'y', 'u':
		if width < 1 || width > 19 {
			break
		}
		if width == 2 {
			return `\d{2}`, nil
		}
		return `[+-]?\d{1,}`, nil
	case 'M', 'L':
		switch width {
		case 1:
			return `\d{1,2}`, nil
		case 2:
			return `\d{2}`, nil
		case 3:
			return `[A-Za-z]{3}`, nil
		case 4:
			return `[A-Za-z]+`, nil
		case 5:
			return `[A-Za-z]`, nil
		}
	case 'E':
		switch width {
		case 1, 2, 3:
			return `[A-Za-z]{3}`, nil
		case 4:
			return `[A-Za-z]+`, nil
		case 5:
			return `[A-Za-z]`, nil
		}
	case 'e', 'c':
		switch width {
		case 1:
			return `\d{1,2}`, nil
		case 2:
			return `\d{2}`, nil
		case 3:
			return `[A-Za-z]{3}`, nil
		case 4:
			return `[A-Za-z]+`, nil
		case 5:
			return `[A-Za-z]`, nil
		}
	case 'd', 'H', 'm', 's':
		if width <= 2 {
			return digits(width), nil
		}
	case 'h', 'K', 'k':
		if width <= 2 {
			return digits(width), nil
		}
	case 'a':
		if width <= 5 {
			return `(?i:AM|PM)`, nil
		}
	case 'B':
		if width == 1 || width == 4 || width == 5 {
			labels, err := flexibleDayPeriodLabels(width)
			if err != nil {
				return "", err
			}
			quoted := make([]string, len(labels))
			for index, label := range labels {
				quoted[index] = regexp.QuoteMeta(label)
			}
			return `(?i:` + strings.Join(quoted, `|`) + `)`, nil
		}
	case 'S':
		if width <= 9 {
			return fmt.Sprintf(`\d{%d}`, width), nil
		}
	case 'A', 'N', 'n':
		if width >= 1 && width <= 19 {
			return fmt.Sprintf(`\d{%d,19}`, width), nil
		}
	case 'X', 'x':
		if width <= 5 {
			return `(?:Z|[+-]\d{2}(?::?\d{2})?(?::?\d{2})?)`, nil
		}
	case 'Z':
		switch width {
		case 1, 2, 3:
			return `(?:Z|[+-]\d{4})`, nil
		case 4:
			return localizedOffsetPattern, nil
		case 5:
			return `(?:Z|[+-]\d{2}:\d{2}(?::\d{2})?)`, nil
		}
	case 'O':
		if width == 1 || width == 4 {
			return localizedOffsetPattern, nil
		}
	}
	return "", fmt.Errorf("cypher: unsupported temporal pattern field %q around VV", strings.Repeat(string(char), width))
}

func parseTimeWithPattern(input, pattern string, local bool) (any, error) {
	kind := "time"
	if local {
		kind = "localtime"
	}
	variants, err := temporalPatternLayouts(pattern, kind)
	if err != nil {
		return nil, err
	}
	var parsed time.Time
	var parseErr error
	matchedPattern := false
	for _, variant := range variants {
		if !temporalPatternHasHour(variant.fields) {
			continue
		}
		matchedPattern = true
		parseInput, padErr := normalizeTemporalPatternPadding(input, variant.pattern)
		if padErr != nil {
			parseErr = padErr
			continue
		}
		if err := validateTemporalPatternFraction(parseInput, variant.pattern, kind); err != nil {
			parseErr = err
			continue
		}
		if field, width, ok := temporalPatternLocalizedZoneField(variant.pattern); ok {
			parsed, parseErr = parseTimePatternLocalizedZone(parseInput, variant, field, width, local)
			if parseErr == nil {
				break
			}
			continue
		}
		parsed, parseErr = parseTemporalPatternTime(parseInput, variant.layout, variant, kind, time.UTC)
		if parseErr == nil {
			break
		}
	}
	if !matchedPattern {
		return nil, fmt.Errorf("cypher: %s() pattern must specify hour", kind)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("cypher: cannot parse %s %q with pattern %q: %w", kind, input, pattern, parseErr)
	}
	if local {
		parsed = time.Date(0, 1, 1, parsed.Hour(), parsed.Minute(), parsed.Second(), parsed.Nanosecond(), time.UTC)
		return LocalTimeValue{t: parsed}, nil
	}
	return TimeValue{t: parsed}, nil
}

// parseLocalTimePatternLocalizedZone validates a localized zone-name field
// while retaining localtime's wall-clock semantics. As with localdatetime,
// the name is syntax/input validation only; a local temporal value has no
// timezone to apply.
func parseLocalTimePatternLocalizedZone(input string, variant temporalPatternVariant, field byte, width int) (time.Time, error) {
	return parseTimePatternLocalizedZone(input, variant, field, width, true)
}

func parseTimePatternLocalizedZone(input string, variant temporalPatternVariant, field byte, width int, local bool) (time.Time, error) {
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, field)
	if err != nil {
		return time.Time{}, err
	}
	zoneName := input[start:end]
	baseInput := input[:start] + input[end:]
	basePattern, err := temporalPatternWithoutField(variant.pattern, field)
	if err != nil {
		return time.Time{}, err
	}
	if end == len(input) {
		baseInput = strings.TrimRight(baseInput, " \t")
		basePattern = strings.TrimRight(basePattern, " \t")
	}
	kind := "time"
	if local {
		kind = "localtime"
	}
	layout, fields, err := temporalPatternLayoutRequired(basePattern, kind)
	if err != nil {
		return time.Time{}, err
	}
	wall, err := parseTemporalPatternTime(baseInput, layout, temporalPatternVariant{
		pattern: basePattern,
		layout:  layout,
		fields:  fields,
	}, kind, time.UTC)
	if err != nil {
		return time.Time{}, err
	}
	// Resolve the display name against the embedded English zone-name data.
	// Neo4j's pattern constructor accepts these names for TIME, but a zoned
	// TIME has no date with which to resolve the zone's seasonal offset, so it
	// normalizes the result to UTC. localtime likewise only validates the name
	// and preserves the wall clock because its value has no timezone.
	anchor := time.Date(1970, time.January, 1, wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), time.UTC)
	_, err = resolveTemporalPatternZoneName(zoneName, field, width, anchor)
	if err != nil {
		return time.Time{}, err
	}
	if local {
		return wall, nil
	}
	return time.Date(0, time.January, 1, wall.Hour(), wall.Minute(), wall.Second(), wall.Nanosecond(), time.UTC), nil
}

func temporalPatternHasHour(fields map[byte]bool) bool {
	return fields['H'] || fields['h'] || fields['K'] || fields['k'] || fields['A'] || fields['N']
}

func temporalPatternHasTwelveHourField(fields map[byte]bool) bool {
	return fields['h'] || fields['K']
}

func normalizeTemporalPatternHourFields(input string, variant temporalPatternVariant, kind string) (string, temporalPatternVariant, error) {
	hourField := byte(0)
	for _, field := range []byte{'h', 'K', 'k'} {
		if variant.fields[field] {
			if hourField != 0 {
				return "", variant, fmt.Errorf("cypher: temporal pattern may contain only one hour field")
			}
			hourField = field
		}
	}
	if hourField == 0 {
		if variant.fields['B'] && variant.fields['H'] {
			start, end, spanErr := temporalPatternFieldSpan(input, variant.pattern, 'B')
			if spanErr != nil {
				return "", variant, spanErr
			}
			input = input[:start] + input[end:]
			pattern := temporalPatternReplaceFieldKnown(variant.pattern, 'B', "")
			layout, fields, layoutErr := temporalPatternLayoutRequired(pattern, kind)
			if layoutErr != nil {
				return "", variant, layoutErr
			}
			variant.pattern, variant.layout, variant.fields = pattern, layout, fields
		}
		return input, variant, nil
	}
	if variant.fields['a'] && variant.fields['B'] {
		return "", variant, fmt.Errorf("cypher: temporal pattern cannot combine AM/PM and flexible day-period fields")
	}
	if (hourField == 'h' || hourField == 'K') != (variant.fields['a'] || variant.fields['B']) {
		return "", variant, fmt.Errorf("cypher: temporal pattern hour field %q requires a matching AM/PM field", string(hourField))
	}
	if variant.fields['H'] || (variant.fields['a'] || variant.fields['B']) && hourField == 'k' {
		return "", variant, fmt.Errorf("cypher: temporal pattern mixes incompatible hour fields")
	}
	if variant.fields['B'] {
		periodStart, periodEnd, spanErr := temporalPatternFieldSpan(input, variant.pattern, 'B')
		if spanErr != nil {
			return "", variant, spanErr
		}
		minute, second, _ := temporalPatternClockComponents(input, variant.pattern)
		periodWidth := temporalPatternFieldWidth(variant.pattern, 'B')
		hourStart, hourEnd, spanErr := temporalPatternFieldSpan(input, variant.pattern, hourField)
		if spanErr != nil {
			return "", variant, spanErr
		}
		parsedHour, _ := strconv.Atoi(input[hourStart:hourEnd]) // The matched hour field contains only one or two ASCII digits.
		resolvedHour, resolveErr := resolveFlexibleDayPeriodHour(parsedHour, hourField, minute, second, periodWidth, input[periodStart:periodEnd])
		if resolveErr != nil {
			return "", variant, resolveErr
		}
		period := "AM"
		if resolvedHour >= 12 {
			period = "PM"
		}
		input = input[:periodStart] + period + input[periodEnd:]
		pattern := temporalPatternReplaceFieldKnown(variant.pattern, 'B', "a")
		fields := make(map[byte]bool, len(variant.fields)+1)
		for field, present := range variant.fields {
			if field != 'B' {
				fields[field] = present
			}
		}
		fields['a'] = true
		variant.pattern, variant.fields = pattern, fields
	}
	start, end, err := temporalPatternFieldSpan(input, variant.pattern, hourField)
	if err != nil {
		return "", variant, err
	}
	hour, _ := strconv.Atoi(input[start:end]) // The pattern field span accepts only one or two ASCII digits.
	hour24 := hour
	switch hourField {
	case 'h':
		if hour < 1 || hour > 12 {
			return "", variant, fmt.Errorf("cypher: hour value %d is outside the range 1 to 12", hour)
		}
		hour24 = hour % 12
	case 'K':
		if hour < 0 || hour > 11 {
			return "", variant, fmt.Errorf("cypher: hour value %d is outside the range 0 to 11", hour)
		}
	case 'k':
		if hour < 1 || hour > 24 {
			return "", variant, fmt.Errorf("cypher: hour value %d is outside the range 1 to 24", hour)
		}
		hour24 = hour % 24
	}
	replacements := []temporalPatternReplacement{{start: start, end: end, value: fmt.Sprintf("%02d", hour24)}}
	if variant.fields['a'] {
		amStart, amEnd, spanErr := temporalPatternFieldSpan(input, variant.pattern, 'a')
		if spanErr != nil {
			return "", variant, spanErr
		}
		marker := strings.ToUpper(input[amStart:amEnd])
		if marker == "PM" {
			hour24 = (hour24 + 12) % 24
		}
		replacements[0].value = fmt.Sprintf("%02d", hour24)
		replacements = append(replacements, temporalPatternReplacement{start: amStart, end: amEnd})
	}
	sort.Slice(replacements, func(i, j int) bool { return replacements[i].start > replacements[j].start })
	for _, replacement := range replacements {
		input = input[:replacement.start] + replacement.value + input[replacement.end:]
	}
	pattern, err := temporalPatternRewriteHourFields(variant.pattern, hourField)
	if err != nil {
		return "", variant, err
	}
	layout, fields, err := temporalPatternLayoutRequired(pattern, kind)
	if err != nil {
		return "", variant, err
	}
	variant.pattern, variant.layout, variant.fields = pattern, layout, fields
	return input, variant, nil
}

func temporalPatternClockComponents(input, pattern string) (int, int, error) {
	read := func(field byte) (int, error) {
		if temporalPatternFieldWidth(pattern, field) == 0 {
			return 0, nil
		}
		start, end, err := temporalPatternFieldSpan(input, pattern, field)
		if err != nil {
			return 0, err
		}
		value, _ := strconv.Atoi(input[start:end])
		// temporalPatternFieldSpan accepts only the numeric grammar for m/s.
		return value, nil
	}
	minute, err := read('m')
	if err != nil {
		return 0, 0, err
	}
	second, err := read('s')
	return minute, second, err
}

func resolveFlexibleDayPeriodHour(hour int, hourField byte, minute, second, width int, label string) (int, error) {
	if hourField == 'h' && (hour < 1 || hour > 12) || hourField == 'K' && (hour < 0 || hour > 11) {
		return 0, fmt.Errorf("cypher: hour value %d is outside its valid range", hour)
	}
	periodLabels := make(map[string]string)
	for _, sample := range []struct {
		hour int
		name string
	}{{0, "midnight"}, {1, "morning"}, {12, "noon"}, {13, "afternoon"}, {18, "evening"}, {21, "night"}} {
		formatted, err := formatFlexibleDayPeriod(time.Date(2000, time.January, 1, sample.hour, 0, 0, 0, time.UTC), width)
		if err != nil {
			return 0, err
		}
		periodLabels[strings.ToLower(formatted)] = sample.name
	}
	period := periodLabels[strings.ToLower(strings.TrimSpace(label))]
	baseHour := hour % 12
	if hourField == 'K' {
		baseHour = hour
	}
	if period == "midnight" {
		if baseHour == 0 {
			return 0, nil
		}
		return baseHour, nil
	}
	if period == "noon" {
		if baseHour == 0 {
			return 12, nil
		}
		return baseHour, nil
	}
	if period != "" {
		matches := func(candidate int) bool {
			secondOfDay := candidate*3600 + minute*60 + second
			switch period {
			case "morning":
				return secondOfDay < 12*3600
			case "afternoon":
				return secondOfDay >= 12*3600 && secondOfDay < 18*3600
			case "evening":
				return secondOfDay >= 18*3600 && secondOfDay < 21*3600
			case "night":
				return secondOfDay >= 21*3600 || secondOfDay < 7*3600
			}
			return false
		}
		am, pm := baseHour, baseHour+12
		amMatches, pmMatches := matches(am), matches(pm)
		if amMatches != pmMatches {
			if pmMatches {
				return pm, nil
			}
			return am, nil
		}
	}
	// Day periods are intentionally lenient: if their range cannot disambiguate
	// the 12-hour clock, Neo4j resolves it to the AM occurrence.
	return baseHour, nil
}

type temporalPatternReplacement struct {
	start, end int
	value      string
}

func temporalPatternRewriteHourFields(pattern string, hourField byte) (string, error) {
	var result strings.Builder
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' {
			start := index
			index++
			closed := false
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						index += 2
						continue
					}
					index++
					closed = true
					break
				}
				index++
			}
			if !closed {
				return "", fmt.Errorf("cypher: temporal pattern has an unterminated quoted literal")
			}
			result.WriteString(pattern[start:index])
			continue
		}
		if char == hourField {
			for index < len(pattern) && pattern[index] == hourField {
				index++
			}
			result.WriteString("HH")
			continue
		}
		if char == 'a' {
			for index < len(pattern) && pattern[index] == 'a' {
				index++
			}
			continue
		}
		result.WriteByte(char)
		index++
	}
	return result.String(), nil
}

func validateTemporalPatternFraction(input, pattern, kind string) error {
	type span struct{ start, end int }
	var spans []span
	for _, field := range []byte{'A', 'N', 'n'} {
		if !temporalPatternContainsField(pattern, field) {
			continue
		}
		start, end, err := temporalPatternFieldSpan(input, pattern, field)
		if err != nil {
			return err
		}
		spans = append(spans, span{start: start, end: end})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	for _, fieldSpan := range spans {
		input = input[:fieldSpan.start] + input[fieldSpan.end:]
	}
	input = strings.TrimSpace(input)
	wantWidth := 0
	quoted := false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			if index+1 < len(pattern) && pattern[index+1] == '\'' {
				index += 2
				continue
			}
			quoted = !quoted
			index++
			continue
		}
		if !quoted && pattern[index] == 'S' {
			end := index + 1
			for end < len(pattern) && pattern[end] == 'S' {
				end++
			}
			wantWidth = end - index
			index = end
			continue
		}
		index++
	}
	timeStart := 0
	if clockFieldEnd := strings.IndexByte(input, ':'); clockFieldEnd >= 0 {
		if index := strings.LastIndexAny(input[:clockFieldEnd], "T "); index >= 0 {
			timeStart = index + 1
		}
	} else if index := strings.IndexByte(input, 'T'); index >= 0 {
		timeStart = index + 1
	}
	gotWidth := 0
	for index := len(input) - 1; index >= timeStart; index-- {
		if input[index] != '.' && input[index] != ',' {
			continue
		}
		end := index + 1
		for end < len(input) && input[end] >= '0' && input[end] <= '9' {
			end++
		}
		if end > index+1 {
			gotWidth = end - index - 1
			break
		}
	}
	if wantWidth == gotWidth {
		return nil
	}
	return fmt.Errorf("cypher: %s() pattern fraction width mismatch: pattern has %d digits, input has %d", kind, wantWidth, gotWidth)
}

func temporalPatternContainsField(pattern string, field byte) bool {
	quoted := false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			if index+1 < len(pattern) && pattern[index+1] == '\'' {
				index += 2
				continue
			}
			quoted = !quoted
			index++
			continue
		}
		if !quoted && pattern[index] == field {
			return true
		}
		index++
	}
	return false
}

func datePatternHasTwoDigitYear(pattern string) bool {
	quoted := false
	for index := 0; index < len(pattern); {
		if pattern[index] == '\'' {
			if index+1 < len(pattern) && pattern[index+1] == '\'' {
				index += 2
				continue
			}
			quoted = !quoted
			index++
			continue
		}
		if !quoted && (pattern[index] == 'y' || pattern[index] == 'u') {
			end := index + 1
			for end < len(pattern) && pattern[end] == pattern[index] {
				end++
			}
			if end-index == 2 {
				return true
			}
			index = end
			continue
		}
		index++
	}
	return false
}

func temporalPatternLayout(pattern, kind string) (string, map[byte]bool, error) {
	variants, err := temporalPatternLayouts(pattern, kind)
	if err != nil {
		return "", nil, err
	}
	return variants[0].layout, variants[0].fields, nil
}

func temporalPatternLayouts(pattern, kind string) ([]temporalPatternVariant, error) {
	if pattern == "" {
		return nil, fmt.Errorf("cypher: %s() pattern must not be empty", kind)
	}
	if len(pattern) > maxTemporalPatternLength {
		return nil, fmt.Errorf("cypher: %s() pattern exceeds %d bytes", kind, maxTemporalPatternLength)
	}
	patterns, err := expandTemporalOptionalSections(pattern)
	if err != nil {
		return nil, err
	}
	variants := make([]temporalPatternVariant, 0, len(patterns))
	for _, candidate := range patterns {
		layout, fields, err := temporalPatternLayoutRequired(candidate, kind)
		if err != nil {
			return nil, err
		}
		variants = append(variants, temporalPatternVariant{pattern: candidate, layout: layout, fields: fields})
	}
	return variants, nil
}

func expandTemporalOptionalSections(pattern string) ([]string, error) {
	index, groups := 0, 0
	var parseSequence func(bool) ([]string, error)
	appendProduct := func(left, right []string) []string {
		if len(left)*len(right) > maxTemporalPatternVariants {
			return nil
		}
		out := make([]string, 0, len(left)*len(right))
		for _, prefix := range left {
			for _, suffix := range right {
				out = append(out, prefix+suffix)
			}
		}
		return out
	}
	parseSequence = func(nested bool) ([]string, error) {
		variants := []string{""}
		for index < len(pattern) {
			char := pattern[index]
			if char == '\'' {
				start := index
				index++
				closed := false
				for index < len(pattern) {
					if pattern[index] == '\'' {
						if index+1 < len(pattern) && pattern[index+1] == '\'' {
							index += 2
							continue
						}
						index++
						closed = true
						break
					}
					index++
				}
				if !closed {
					return nil, fmt.Errorf("cypher: temporal pattern has an unterminated quoted literal")
				}
				variants = appendProduct(variants, []string{pattern[start:index]})
				continue
			}
			if char == ']' {
				if !nested {
					return nil, fmt.Errorf("cypher: temporal pattern has an unmatched closing optional section")
				}
				index++
				return variants, nil
			}
			if char == '[' {
				groups++
				if groups > 6 {
					return nil, fmt.Errorf("cypher: temporal pattern has too many optional sections")
				}
				index++
				inner, err := parseSequence(true)
				if err != nil {
					return nil, err
				}
				if len(inner) == 0 || len(inner) == 1 && inner[0] == "" {
					return nil, fmt.Errorf("cypher: temporal pattern optional section must not be empty")
				}
				optional := append(append([]string(nil), inner...), "")
				variants = appendProduct(variants, optional)
				if variants == nil {
					return nil, fmt.Errorf("cypher: temporal pattern expands to too many optional variants")
				}
				continue
			}
			index++
			variants = appendProduct(variants, []string{string(char)})
		}
		if nested {
			return nil, fmt.Errorf("cypher: temporal pattern has an unterminated optional section")
		}
		return variants, nil
	}
	return parseSequence(false)
}

func temporalPatternLayoutRequired(pattern, kind string) (string, map[byte]bool, error) {
	var layout strings.Builder
	fields := make(map[byte]bool)
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' {
			index++
			closed := false
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						layout.WriteByte('\'')
						index += 2
						continue
					}
					index++
					closed = true
					break
				}
				layout.WriteByte(pattern[index])
				index++
			}
			if !closed {
				return "", nil, fmt.Errorf("cypher: date() pattern has an unterminated quoted literal")
			}
			continue
		}
		if !isASCIIAlpha(char) {
			if char == '#' || char == '{' || char == '}' {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, string(char))
			}
			layout.WriteByte(char)
			index++
			continue
		}
		if char == 'p' {
			padEnd := index + 1
			for padEnd < len(pattern) && pattern[padEnd] == 'p' {
				padEnd++
			}
			if padEnd >= len(pattern) || !isASCIIAlpha(pattern[padEnd]) || pattern[padEnd] == 'p' {
				return "", nil, fmt.Errorf("cypher: %s() temporal pad modifier must precede a field", kind)
			}
			index = padEnd
			char = pattern[index]
		}
		end := index + 1
		for end < len(pattern) && pattern[end] == char {
			end++
		}
		width := end - index
		switch char {
		case 'Y':
			if kind == "time" || kind == "localtime" || width > 19 {
				return "", nil, fmt.Errorf("cypher: week-based year supports one to 19 letters")
			}
			fields['Y'] = true
			layout.WriteString("2006")
		case 'w':
			if kind == "time" || kind == "localtime" || width > 2 {
				return "", nil, fmt.Errorf("cypher: week field supports one or two letters")
			}
			fields['w'] = true
			layout.WriteString("01")
		case 'G':
			if kind == "time" || kind == "localtime" || width < 1 || width > 5 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['G'] = true
			layout.WriteString("AD")
		case 'W', 'F':
			if kind == "time" || kind == "localtime" || width != 1 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields[char] = true
			layout.WriteByte('1')
		case 'Q', 'q':
			if kind == "time" || kind == "localtime" || width < 1 || width > 5 || fields['Q'] || fields['q'] {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields[char] = true
			layout.WriteByte('1')
		case 'y', 'u':
			if kind == "time" || kind == "localtime" || width > 19 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['y'] = true
			fields[char] = true
			switch width {
			case 1:
				layout.WriteString("2006")
			case 2:
				layout.WriteString("06")
			default:
				layout.WriteString("2006")
			}
		case 'M', 'L':
			if kind == "time" || kind == "localtime" {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['M'] = true
			switch width {
			case 1:
				layout.WriteString("1")
			case 2:
				layout.WriteString("01")
			case 3:
				layout.WriteString("Jan")
			case 4:
				layout.WriteString("January")
			case 5:
				// Narrow month text is normalized to the three-letter form
				// after matching its one-character input.
				layout.WriteString("Jan")
			default:
				return "", nil, fmt.Errorf("cypher: date() pattern month field supports one to five letters")
			}
		case 'd':
			if kind == "time" || kind == "localtime" {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['d'] = true
			if width == 1 {
				layout.WriteString("2")
			} else if width == 2 {
				layout.WriteString("02")
			} else {
				return "", nil, fmt.Errorf("cypher: date() pattern day field supports one or two letters")
			}
		case 'D':
			if kind == "time" || kind == "localtime" || width > 3 {
				return "", nil, fmt.Errorf("cypher: %s() pattern day-of-year field supports one to three letters", kind)
			}
			fields['D'] = true
			layout.WriteString("002")
		case 'g':
			if kind == "time" || kind == "localtime" || width > 19 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['g'] = true
		case 'E':
			if kind == "time" || kind == "localtime" || width > 5 || fields['e'] || fields['c'] {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['E'] = true
			switch width {
			case 4:
				layout.WriteString("Monday")
			case 5:
				fields[temporalPatternNarrowWeekdayMarker] = true
				layout.WriteString("Mon")
			default:
				layout.WriteString("Mon")
			}
		case 'e', 'c':
			if kind == "time" || kind == "localtime" || width > 5 || char == 'c' && width == 2 || fields['E'] || fields['e'] || fields['c'] {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields[char] = true
			switch width {
			case 1, 2:
				fields[temporalPatternNumericWeekdayMarker] = true
				layout.WriteString("Mon")
			case 3:
				layout.WriteString("Mon")
			case 4:
				layout.WriteString("Monday")
			case 5:
				fields[temporalPatternNarrowWeekdayMarker] = true
				layout.WriteString("Mon")
			}
		case 'H':
			if kind == "date" {
				return "", nil, fmt.Errorf("cypher: unsupported date() pattern field %q", pattern[index:end])
			}
			if width > 2 {
				return "", nil, fmt.Errorf("cypher: %s() pattern hour field supports one or two letters", kind)
			}
			fields['H'] = true
			layout.WriteString("15")
		case 'h', 'K', 'k':
			if kind == "date" || width > 2 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields[char] = true
			if width == 1 {
				layout.WriteString("3")
			} else {
				layout.WriteString("03")
			}
		case 'a':
			if kind == "date" || width > 5 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['a'] = true
			layout.WriteString("PM")
		case 'B':
			if kind == "date" || width != 1 && width != 4 && width != 5 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['B'] = true
			layout.WriteString("PM")
		case 'm':
			if kind == "date" {
				return "", nil, fmt.Errorf("cypher: unsupported date() pattern field %q", pattern[index:end])
			}
			if width > 2 {
				return "", nil, fmt.Errorf("cypher: %s() pattern minute field supports one or two letters", kind)
			}
			fields['m'] = true
			if width == 1 {
				layout.WriteString("4")
			} else {
				layout.WriteString("04")
			}
		case 's':
			if kind == "date" {
				return "", nil, fmt.Errorf("cypher: unsupported date() pattern field %q", pattern[index:end])
			}
			if width > 2 {
				return "", nil, fmt.Errorf("cypher: %s() pattern second field supports one or two letters", kind)
			}
			fields['s'] = true
			if width == 1 {
				layout.WriteString("5")
			} else {
				layout.WriteString("05")
			}
		case 'S':
			if kind == "date" {
				return "", nil, fmt.Errorf("cypher: unsupported date() pattern field %q", pattern[index:end])
			}
			if width > 9 {
				return "", nil, fmt.Errorf("cypher: %s() pattern fraction supports at most nine digits", kind)
			}
			fields['S'] = true
			layout.WriteString(strings.Repeat("0", width))
		case 'A', 'N', 'n':
			if kind == "date" || width > 19 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			if char != 'n' && (fields['A'] || fields['N']) {
				return "", nil, fmt.Errorf("cypher: temporal pattern may contain only one A or N field")
			}
			fields[char] = true
		case 'X':
			if kind == "localdatetime" || kind == "localtime" {
				return "", nil, fmt.Errorf("cypher: %s() pattern does not accept timezone offsets", kind)
			}
			if width > 5 {
				return "", nil, fmt.Errorf("cypher: %s() pattern timezone offset supports one to five letters", kind)
			}
			fields['X'] = true
			switch width {
			case 1:
				layout.WriteString("Z07")
			case 2:
				layout.WriteString("Z0700")
			case 3:
				layout.WriteString("Z07:00")
			case 4:
				layout.WriteString("Z070000")
			case 5:
				layout.WriteString("Z07:00:00")
			}
		case 'x':
			if kind == "localdatetime" || kind == "localtime" {
				return "", nil, fmt.Errorf("cypher: %s() pattern does not accept timezone offsets", kind)
			}
			if width > 5 {
				return "", nil, fmt.Errorf("cypher: %s() pattern timezone offset supports one to five letters", kind)
			}
			fields['X'] = true
			switch width {
			case 1:
				layout.WriteString("-07")
			case 2:
				layout.WriteString("-0700")
			case 3:
				layout.WriteString("-07:00")
			case 4:
				layout.WriteString("-070000")
			case 5:
				layout.WriteString("-07:00:00")
			}
		case 'Z':
			if kind == "localdatetime" || kind == "localtime" || kind == "date" {
				return "", nil, fmt.Errorf("cypher: %s() pattern does not accept timezone offsets", kind)
			}
			fields['X'] = true
			switch width {
			case 1, 2:
				layout.WriteString("Z0700")
			case 3:
				layout.WriteString("Z0700")
			case 4:
				layout.WriteString("Z07:00:00")
			case 5:
				layout.WriteString("Z07:00:00")
			default:
				return "", nil, fmt.Errorf("cypher: %s() pattern timezone offset supports one to five Z letters", kind)
			}
		case 'O':
			if kind == "localdatetime" || kind == "localtime" || kind == "date" || (width != 1 && width != 4) {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			fields['X'] = true
			layout.WriteString("Z07:00:00")
		case 'V':
			if kind != "datetime" || width != 2 {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			if fields['z'] || fields['v'] {
				return "", nil, fmt.Errorf("cypher: temporal pattern may contain only one timezone-name field")
			}
			fields['V'] = true
		case 'z', 'v':
			validWidth := char == 'z' && width >= 1 && width <= 4 || char == 'v' && (width == 1 || width == 4)
			if kind != "datetime" && kind != "localdatetime" && kind != "time" && kind != "localtime" || !validWidth {
				return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
			}
			if fields['V'] || fields['z'] || fields['v'] {
				return "", nil, fmt.Errorf("cypher: temporal pattern may contain only one timezone-name field")
			}
			fields[char] = true
		default:
			return "", nil, fmt.Errorf("cypher: unsupported %s() pattern field %q", kind, pattern[index:end])
		}
		index = end
	}
	if pattern == "" {
		return "", nil, fmt.Errorf("cypher: %s() pattern must not be empty", kind)
	}
	if fields['H'] && (fields['h'] || fields['K'] || fields['k'] || fields['a']) || fields['a'] && fields['k'] {
		return "", nil, fmt.Errorf("cypher: temporal pattern mixes incompatible hour fields")
	}
	return layout.String(), fields, nil
}
