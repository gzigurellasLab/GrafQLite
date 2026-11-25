package cypher

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func parseClockString(s string, zoned bool) (time.Time, bool) {
	layouts := []string{
		"15:04:05.999999999Z07:00",
		"15:04:05Z07:00",
		"15:04Z07:00",
		"15:04Z0700",
		"15:04:05.999999999Z0700",
		"15:04:05Z0700",
		"15:04:05.999999999",
		"15:04:05",
		"15:04",
	}
	if !zoned {
		layouts = []string{
			"15:04:05.999999999",
			"15:04:05",
			"15:04",
		}
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	// Compact forms: 214032.142, 214032, 2140, 21 (with optional offset).
	if t, ok := parseCompactClock(s, zoned); ok {
		return t, true
	}
	return time.Time{}, false
}

// parseCompactClock parses digit-only clock times and offsets.
func parseCompactClock(s string, zoned bool) (time.Time, bool) {
	if s == "" || s[0] < '0' || s[0] > '9' {
		return time.Time{}, false
	}
	tp := s
	loc := time.UTC
	for _, suf := range []string{"Z", "z"} {
		if strings.HasSuffix(tp, suf) {
			tp = tp[:len(tp)-1]
			break
		}
	}
	if i := strings.IndexAny(tp, "+-"); i > 0 {
		off := tp[i:]
		tp = tp[:i]
		if o, ok := parseOffset(off); ok {
			loc = time.FixedZone("", o)
		}
	}
	// Fractional seconds.
	nanos := 0
	if i := strings.IndexByte(tp, '.'); i >= 0 {
		frac := tp[i+1:]
		digits := 0
		for digits < len(frac) && frac[digits] >= '0' && frac[digits] <= '9' {
			digits++
		}
		frac = frac[:digits]
		tp = tp[:i] + tp[i+1+digits:]
		fv, _ := strconv.Atoi(frac)
		for k := len(frac); k < 9; k++ {
			fv *= 10
		}
		nanos = fv
	}
	digits := ""
	for _, c := range tp {
		if c >= '0' && c <= '9' {
			digits += string(c)
		}
	}
	hour, minute, second := 0, 0, 0
	switch len(digits) {
	case 1, 2:
		hour, _ = strconv.Atoi(digits)
	case 3, 4:
		hour, _ = strconv.Atoi(digits[:2])
		minute, _ = strconv.Atoi(digits[2:])
	case 5, 6:
		hour, _ = strconv.Atoi(digits[:2])
		minute, _ = strconv.Atoi(digits[2:4])
		second, _ = strconv.Atoi(digits[4:])
	default:
		return time.Time{}, false
	}
	return time.Date(0, 1, 1, hour, minute, second, nanos, loc), true
}

// formatClockTime renders the canonical Cypher clock time, including seconds
// even when zero; fractions are included only when non-zero.
func formatClockTime(t time.Time) string {
	base := t.Format("15:04:05")
	if t.Nanosecond() != 0 {
		frac := fmt.Sprintf("%09d", t.Nanosecond())
		frac = strings.TrimRight(frac, "0")
		base += "." + frac
	}
	return base
}

// TemporalString makes temporal values storable as graph properties.
func (d DateValue) TemporalString() string          { return d.String() }
func (d DateTimeValue) TemporalString() string      { return d.String() }
func (d LocalDateTimeValue) TemporalString() string { return d.String() }
func (d TimeValue) TemporalString() string          { return d.String() }
func (d LocalTimeValue) TemporalString() string     { return d.String() }
func (d DurationValue) TemporalString() string      { return d.String() }
func (p PointValue) TemporalString() string         { return p.String() }

// String renders an ISO-8601 duration.
func (d DurationValue) String() string {
	var sb strings.Builder
	sb.WriteString("P")
	months := d.Months
	years := months / 12
	months = months % 12
	if years != 0 {
		fmt.Fprintf(&sb, "%dY", years)
	}
	if months != 0 {
		fmt.Fprintf(&sb, "%dM", months)
	}
	if d.Days != 0 {
		fmt.Fprintf(&sb, "%dD", d.Days)
	}
	if d.Seconds != 0 || d.Nanos != 0 {
		sb.WriteString("T")
		// Match Neo4j's DurationValue.prettyPrint: decompose the (possibly huge)
		// seconds field with integer division and keep nanos separate, so values
		// beyond a few hundred years do not overflow an int64 nanosecond total.
		// The whole value is negative when the combined (seconds, nanos) pair is;
		// test it without forming an overflowing int64 nanosecond total.
		// Render the (seconds, nanos) pair. For a positive value nanos is in [0, 1e9);
		// for a negative one the whole-second magnitude is reduced when a fractional
		// residual is present (|total| = S*1e9 - R), matching Neo4j's PT-0.001S form.
		neg := d.Seconds < 0 || (d.Seconds == 0 && d.Nanos < 0)
		sv := absUint64(d.Seconds)
		nv := absUint64(d.Nanos)
		if sv > 0 && nv != 0 && (d.Seconds < 0) != (d.Nanos < 0) {
			// Opposite signs: the fractional part reduces the whole-second magnitude.
			sv--
			nv = 1000000000 - nv
		}
		hours, minutes, secs := uint64(0), uint64(0), uint64(0)
		if sv > 0 {
			hours = sv / 3600
			mr := sv % 3600
			minutes = mr / 60
			secs = mr % 60
		}
		frac := ""
		if nv != 0 {
			f := fmt.Sprintf("%09d", nv)
			frac = "." + strings.TrimRight(f, "0")
		}
		sign := func(v uint64) string {
			if v == 0 || !neg {
				return ""
			}
			return "-"
		}
		if hours != 0 {
			fmt.Fprintf(&sb, "%s%dH", sign(hours), hours)
		}
		if minutes != 0 {
			fmt.Fprintf(&sb, "%s%dM", sign(minutes), minutes)
		}
		if secs != 0 || frac != "" {
			prefix := "-"
			if !neg || (secs == 0 && frac == "") {
				prefix = ""
			}
			fmt.Fprintf(&sb, "%s%d%sS", prefix, secs, frac)
		}
	}
	if sb.Len() == 1 {
		sb.WriteString("T0S")
	}
	return sb.String()
}

// String renders a point in Neo4j form.
func (p PointValue) String() string {
	if p.HasZ {
		return fmt.Sprintf("point({x: %g, y: %g, z: %g})", p.X, p.Y, p.Z)
	}
	return fmt.Sprintf("point({x: %g, y: %g})", p.X, p.Y)
}

// absInt returns the absolute value of n.
func absUint64(n int64) uint64 {
	if n < 0 {
		return uint64(-(n + 1)) + 1
	}
	return uint64(n)
}

func parseDateTimeString(s string) (time.Time, error) {
	// Extract a trailing [ZoneName] suffix.
	zoneName := ""
	if i := strings.IndexByte(s, '['); i >= 0 {
		if j := strings.IndexByte(s, ']'); j > i {
			zoneName = s[i+1 : j]
			s = s[:i] + s[j+1:]
		}
	}
	// Go's RFC3339 layouts accept only four-digit years. Decode wide-year values
	// before those layouts so persisted extended dates keep their temporal type.
	if isWideYearString(s) {
		wide, explicitOffset, err := parseWideDateTimeString(s)
		if err != nil {
			return time.Time{}, err
		}
		zoned, zoneErr := withZoneName(wide, zoneName, explicitOffset)
		if zoneErr != nil {
			return time.Time{}, zoneErr
		}
		return zoned, nil
	}
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05",
		"20060102T15:04:05.999999999Z0700",
		"20060102T150405.999999999Z0700",
		"20060102T150405Z0700",
		"2006-01-02T150405.999999999Z0700",
		"20060102T15:04Z0700",
		"20060102T15:04:05Z07:00",
	}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			zoned, zoneErr := withZoneName(t, zoneName, datetimeHasExplicitOffset(s))
			if zoneErr != nil {
				return time.Time{}, zoneErr
			}
			return zoned, nil
		}
	}
	// Fall back to a manual ISO parser for week/ordinal/compact formats.
	if t, ok := parseISODateTime(s); ok {
		zoned, zoneErr := withZoneName(t, zoneName, datetimeHasExplicitOffset(s))
		if zoneErr != nil {
			return time.Time{}, zoneErr
		}
		return zoned, nil
	}
	return time.Time{}, fmt.Errorf("invalid datetime %q", s)
}

func parseWideDateTimeString(s string) (time.Time, bool, error) {
	dateTimeSeparator := strings.IndexByte(s, 'T')
	if dateTimeSeparator < 0 {
		return time.Time{}, false, fmt.Errorf("invalid extended-year datetime %q", s)
	}
	clockStart := dateTimeSeparator + 1
	wallText := s
	offsetSeconds := 0
	explicitOffset := false
	clock := s[clockStart:]
	if strings.HasSuffix(clock, "Z") || strings.HasSuffix(clock, "z") {
		wallText = s[:len(s)-1]
		explicitOffset = true
	} else if offsetStart := strings.IndexAny(clock, "+-"); offsetStart >= 0 {
		offsetText := clock[offsetStart:]
		parsedOffset, ok := parseOffset(offsetText)
		if !ok {
			return time.Time{}, false, fmt.Errorf("invalid datetime offset %q", offsetText)
		}
		offsetSeconds = parsedOffset
		wallText = s[:clockStart+offsetStart]
		explicitOffset = true
	}
	wall := parseWideTemporal(wallText)
	if wall == nil {
		return time.Time{}, false, fmt.Errorf("invalid extended-year datetime %q", s)
	}
	year, month, day := wall.Date()
	hour, minute, second := wall.Clock()
	location := time.UTC
	if explicitOffset && offsetSeconds != 0 {
		location = time.FixedZone("", offsetSeconds)
	}
	return time.Date(year, month, day, hour, minute, second, wall.Nanosecond(), location), explicitOffset, nil
}

// withZoneName reinterprets a parsed time in a named zone if provided.
func datetimeHasExplicitOffset(s string) bool {
	upper := strings.ToUpper(strings.TrimSpace(s))
	if strings.HasSuffix(upper, "Z") {
		return true
	}
	if marker := strings.IndexAny(upper, "T "); marker >= 0 {
		clock := upper[marker+1:]
		return strings.ContainsAny(clock, "+-")
	}
	return false
}

func withZoneName(t time.Time, name string, explicitOffset bool) (time.Time, error) {
	if name == "" {
		if explicitOffset {
			_, offset := t.Zone()
			// An explicit numeric offset is not the host's named local timezone,
			// even when Go recognizes that offset as time.Local. Preserve it as a
			// fixed-offset zone so format() does not invent a regional name.
			if offset == 0 {
				return t.UTC(), nil
			}
			return t.In(time.FixedZone("", offset)), nil
		}
		return t, nil
	}
	loc, err := loadTemporalPatternLocation(name)
	if err != nil {
		return time.Time{}, fmt.Errorf("cypher: unknown timezone %q", name)
	}
	y, m, d := t.Date()
	hh, mi, ss := t.Clock()
	wall := neo4jWallClockDate(y, m, d, hh, mi, ss, t.Nanosecond(), loc)
	if explicitOffset {
		_, supplied := t.Zone()
		_, actual := wall.Zone()
		if supplied != actual {
			return time.Time{}, fmt.Errorf("cypher: timezone and offset do not match: %s[%s]", t.Format(time.RFC3339Nano), name)
		}
	}
	return wall, nil
}

// neo4jWallClockDate chooses the earlier instant when a named timezone has an
// autumn DST overlap. Go's time.Date may choose the later offset (for example
// +01:00 for Europe/Rome 02:30), while Neo4j resolves the same wall clock to
// the earlier +02:00 occurrence. The scan also handles 30-minute transitions.
func neo4jWallClockDate(year int, month time.Month, day, hour, minute, second, nanos int, loc *time.Location) time.Time {
	chosen := time.Date(year, month, day, hour, minute, second, nanos, loc)
	_, chosenOffset := chosen.Zone()
	foundWallTime := false
	for delta := -3 * time.Hour; delta <= 3*time.Hour; delta += time.Minute {
		candidate := chosen.Add(delta)
		cy, cm, cd := candidate.Date()
		ch, cmin, cs := candidate.Clock()
		if cy != year || cm != month || cd != day || ch != hour || cmin != minute || cs != second || candidate.Nanosecond() != nanos {
			continue
		}
		foundWallTime = true
		_, offset := candidate.Zone()
		if offset > chosenOffset {
			chosen, chosenOffset = candidate, offset
		}
	}
	if foundWallTime {
		return chosen
	}
	if adjusted, ok := neo4jDSTGapWallClockDate(year, month, day, hour, minute, second, nanos, loc); ok {
		return adjusted
	}
	return chosen
}

// neo4jDSTGapWallClockDate resolves a nonexistent local wall time by moving it
// forward by the size of the zone-offset jump. This matches the zoned local
// date-time resolution used by Neo4j: for example, 02:30 in a one-hour spring
// gap becomes 03:30, while a 30-minute gap shifts by only 30 minutes.
func neo4jDSTGapWallClockDate(year int, month time.Month, day, hour, minute, second, nanos int, loc *time.Location) (time.Time, bool) {
	if loc == nil || loc == time.UTC {
		return time.Time{}, false
	}
	wall := time.Date(year, month, day, hour, minute, second, 0, time.UTC)
	start, end := wall.Add(-48*time.Hour), wall.Add(48*time.Hour)
	const step = 15 * time.Minute
	previous := start
	_, previousOffset := previous.In(loc).Zone()
	for sample := start.Add(step); !sample.After(end); sample = sample.Add(step) {
		_, sampleOffset := sample.In(loc).Zone()
		if sampleOffset > previousOffset {
			transition := firstZoneOffsetChange(previous.Unix(), sample.Unix(), previousOffset, loc)
			beforeLocal := transition + int64(previousOffset)
			afterLocal := transition + int64(sampleOffset)
			if wall.Unix() >= beforeLocal && wall.Unix() < afterLocal {
				adjusted := time.Unix(wall.Unix()-int64(previousOffset), int64(nanos)).In(loc)
				return adjusted, true
			}
		}
		previous, previousOffset = sample, sampleOffset
	}
	return time.Time{}, false
}

func firstZoneOffsetChange(before, after int64, beforeOffset int, loc *time.Location) int64 {
	low, high := before, after
	for high-low > 1 {
		middle := low + (high-low)/2
		_, offset := time.Unix(middle, 0).In(loc).Zone()
		if offset == beforeOffset {
			low = middle
		} else {
			high = middle
		}
	}
	return high
}

// parseISODateTime parses extended ISO formats: week dates (2015-W30-2),
// ordinal dates (2015-202), compact dates (20150721), and compact times
// (T214032.142Z, T21+18:00).
func parseISODateTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" || (s[0] < '0' || s[0] > '9') {
		return time.Time{}, false
	}
	// Split date and time at 'T'.
	datePart := s
	timePart := ""
	if i := strings.IndexAny(s, "Tt"); i >= 0 {
		datePart = s[:i]
		timePart = s[i+1:]
	}
	year, month, day, ok := parseISODatePart(datePart)
	if !ok {
		return time.Time{}, false
	}
	if month < 1 || month > 12 || day < 1 {
		return time.Time{}, false
	}
	calendar := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	cy, cm, cd := calendar.Date()
	if cy != year || int(cm) != month || cd != day {
		return time.Time{}, false
	}
	hour, minute, second, nanos, loc := parseISOTimePart(timePart)
	return time.Date(year, time.Month(month), day, hour, minute, second, nanos, loc), true
}

// parseISODatePart parses the calendar date portion of an ISO datetime string into year/month/day. It accepts dotted
// (YYYY-MM-DD), week-date (YYYY-Www-D / YYYYWwwD) and compact (YYYYMMDD, ordinal YYYYDDD) forms. ok is false when the
// four-digit year cannot be read. Defaults to 0/1/1 when no form matches.
func parseISODatePart(datePart string) (year int, month int, day int, ok bool) {
	year, month, day = 0, 1, 1
	switch {
	case len(datePart) > 4 && datePart[4] == '-':
		// Could be YYYY-MM-DD, YYYY-Www-D, YYYY-DDD.
		if len(datePart) >= 7 && datePart[5] == 'W' {
			// Week date: YYYY-Www-D or YYYY-Www.
			y, err := strconv.Atoi(datePart[:4])
			if err != nil {
				return 0, 0, 0, false
			}
			var week, dow int
			rest := datePart[6:]
			if len(rest) >= 2 && isDigits(rest[:2]) {
				week, _ = strconv.Atoi(rest[:2])
			}
			if len(rest) >= 3 && rest[2] == '-' && len(rest) >= 4 {
				dow, _ = strconv.Atoi(rest[3:4])
			}
			if dow == 0 {
				dow = 1
			}
			t := isoWeekDate(int64(y), int64(week), int64(dow))
			yy, mm, dd := t.Date()
			return yy, int(mm), dd, true
		} else {
			y, err := strconv.Atoi(datePart[:4])
			if err != nil {
				return 0, 0, 0, false
			}
			year = y
			// Ordinal date YYYY-DDD.
			if len(datePart) == 8 && isDigits(datePart[5:8]) {
				ord, _ := strconv.Atoi(datePart[5:8])
				t := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, ord-1)
				yy, mm, dd := t.Date()
				return yy, int(mm), dd, true
			} else if len(datePart) >= 6 {
				mm, err1 := strconv.Atoi(datePart[5:7])
				if err1 == nil {
					month = mm
				}
				if len(datePart) >= 9 {
					dd, err2 := strconv.Atoi(datePart[8:10])
					if err2 == nil {
						day = dd
					}
				}
			}
		}
	case len(datePart) >= 6 && (datePart[4] == 'W' || datePart[4] == 'w'):
		// Compact week date: YYYYWwwD or YYYYWww.
		y, _ := strconv.Atoi(datePart[:4])
		rest := datePart[5:]
		week, _ := strconv.Atoi(rest[:2])
		dow := 1
		if len(rest) >= 3 {
			dow, _ = strconv.Atoi(rest[2:3])
		}
		t := isoWeekDate(int64(y), int64(week), int64(dow))
		yy, mm, dd := t.Date()
		return yy, int(mm), dd, true
	case len(datePart) >= 4:
		// Compact: YYYYMMDD or YYYYDDD (ordinal) or YYYY.
		y, err := strconv.Atoi(datePart[:4])
		if err != nil {
			return 0, 0, 0, false
		}
		year = y
		rest := datePart[4:]
		if len(rest) >= 4 {
			mm, err1 := strconv.Atoi(rest[:2])
			dd, err2 := strconv.Atoi(rest[2:4])
			if err1 == nil && err2 == nil {
				month, day = mm, dd
			}
		} else if len(rest) == 3 && isDigits(rest) {
			// Ordinal day: YYYYDDD.
			ord, _ := strconv.Atoi(rest)
			t := time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, ord-1)
			yy, mm, dd := t.Date()
			return yy, int(mm), dd, true
		}
	}
	return year, month, day, true
}

// parseISOTimePart parses the clock portion of an ISO datetime string (fractional seconds, HH[:MM[:SS]], and a timezone
// offset or Z suffix) into hour/minute/second/nanos plus the resulting location. An empty timePart yields midnight UTC.
func parseISOTimePart(timePart string) (hour, minute, second, nanos int, loc *time.Location) {
	loc = time.UTC
	if timePart == "" {
		return 0, 0, 0, 0, loc
	}
	tp := timePart
	// Fractional seconds.
	if i := strings.IndexByte(tp, '.'); i >= 0 {
		frac := tp[i+1:]
		digits := 0
		for digits < len(frac) && frac[digits] >= '0' && frac[digits] <= '9' {
			digits++
		}
		frac = frac[:digits]
		tp = tp[:i] + tp[i+1+digits:]
		fracDigits := 0
		for _, c := range frac {
			if c >= '0' && c <= '9' {
				fracDigits++
			} else {
				break
			}
		}
		if fracDigits > 0 {
			fv, _ := strconv.Atoi(frac[:fracDigits])
			for k := fracDigits; k < 9; k++ {
				fv *= 10
			}
			nanos = fv
		}
	}
	// Offset suffix.
	for _, suf := range []string{"Z", "z"} {
		if strings.HasSuffix(tp, suf) {
			tp = tp[:len(tp)-1]
			break
		}
	}
	if i := strings.IndexAny(tp, "+-"); i > 0 {
		off := tp[i:]
		tp = tp[:i]
		if off != "" && off[0] != 'Z' {
			if o, ok := parseOffset(off); ok {
				loc = time.FixedZone("", o)
			}
		}
	}
	// Time digits: remove colons.
	digits := ""
	for _, c := range tp {
		if c >= '0' && c <= '9' {
			digits += string(c)
		}
	}
	switch len(digits) {
	case 1, 2:
		hour, _ = strconv.Atoi(digits)
	case 3, 4:
		hour, _ = strconv.Atoi(digits[:2])
		minute, _ = strconv.Atoi(digits[2:])
	case 5, 6:
		hour, _ = strconv.Atoi(digits[:2])
		minute, _ = strconv.Atoi(digits[2:4])
		second, _ = strconv.Atoi(digits[4:])
	}
	return hour, minute, second, nanos, loc
}

func parseOffset(off string) (int, bool) {
	digits := ""
	for _, c := range off[1:] {
		if c >= '0' && c <= '9' {
			digits += string(c)
		}
	}
	var v int
	switch len(digits) {
	case 1, 2:
		h, _ := strconv.Atoi(digits)
		v = h * 3600
	case 3, 4:
		h, _ := strconv.Atoi(digits[:2])
		m, _ := strconv.Atoi(digits[2:])
		v = h*3600 + m*60
	case 5, 6:
		h, _ := strconv.Atoi(digits[:2])
		m, _ := strconv.Atoi(digits[2:4])
		s, _ := strconv.Atoi(digits[4:6])
		v = h*3600 + m*60 + s
	default:
		return 0, false
	}
	if off[0] == '-' {
		v = -v
	}
	return v, true
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// parseWideTemporal manually parses a date or local-datetime string whose year may be
// signed and wider than four digits, which time.Parse cannot handle. Returns nil when s
// does not match the expected shape so callers can fall back to their other parsers.
func parseWideTemporal(s string) *time.Time {
	i := 0
	neg := false
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		i = 1
	}
	j := i
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j == i || (j-i) > 9 {
		return nil
	}
	year, err := strconv.Atoi(s[i:j])
	if err != nil {
		return nil
	}
	if neg {
		year = -year
	}
	rest := s[j:]
	if len(rest) < 6 || rest[0] != '-' || rest[3] != '-' {
		return nil
	}
	mo, err1 := strconv.Atoi(rest[1:3])
	day, err2 := strconv.Atoi(rest[4:6])
	if err1 != nil || err2 != nil || mo < 1 || mo > 12 || day < 1 || day > 31 {
		return nil
	}
	hh, mi, sec, nano := 0, 0, 0, 0
	if len(rest) >= 8 && rest[6] == 'T' {
		var ok bool
		hh, mi, sec, nano, ok = parseClock(rest[7:])
		if !ok {
			return nil
		}
	} else if len(rest) > 7 {
		return nil // trailing characters we do not understand
	}
	// Construct directly with all components: adding a clock duration to a large
	// base time truncates the seconds at extreme years in Go's wall-clock encoding.
	t := time.Date(year, time.Month(mo), day, hh, mi, sec, nano, time.UTC)
	if t.Year() != year || t.Month() != time.Month(mo) || t.Day() != day {
		return nil
	}
	return &t
}

// parseClock parses a "HH:MM", "HH:MM:SS" or "HH:MM:SS.frac" clock string.
func parseClock(s string) (h, m, sec, nano int, ok bool) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) < 2 || len(parts[1]) < 2 {
		return 0, 0, 0, 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1][:2])
	if err1 != nil || err2 != nil || h > 23 || m > 59 {
		return 0, 0, 0, 0, false
	}
	if len(parts) >= 3 {
		tail := parts[2]
		if len(tail) >= 2 {
			var err3 error
			if sec, err3 = strconv.Atoi(tail[:2]); err3 != nil || sec > 59 {
				return 0, 0, 0, 0, false
			}
			if i := strings.IndexByte(tail, '.'); i >= 0 && len(tail) > i+1 {
				digits := tail[i+1:]
				nano = 0
				for k := 0; k < 9 && k < len(digits); k++ {
					if digits[k] < '0' || digits[k] > '9' {
						break
					}
					nano = nano*10 + int(digits[k]-'0')
				}
				for k := 0; k < 9-len(strings.TrimRight(digits, "0")) && len(digits) <= 9; k++ {
					// pad trailing zeros up to full nanosecond precision
					if len(digits)+k >= 10 {
						break
					}
					nano *= 10
				}
			}
		}
	}
	return h, m, sec, nano, true
}
