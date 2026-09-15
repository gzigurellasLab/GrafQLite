package cypher

import (
	"fmt"
	"math"

	"github.com/gzigurella/GrafQLite/internal/graph"
	"strconv"
	"strings"
	"time"
)

const (
	avgNanosPerMonth = 2_629_746 * 1_000_000_000 // Neo4j DurationValue.AVG_NANOS_PER_MONTH
	avgSecsPerMonth  = 2_629_746                 // same, in whole seconds (exact)
	secsPerHour      = 3_600                     // whole seconds in an hour (exact)
	secsPerDay       = 86_400                    // whole seconds in a day (exact)
	secsPerWeek      = 7 * secsPerDay            // whole seconds in a week (exact)
)

// DateValue is a calendar date (year, month, day).
type DateValue struct {
	t time.Time
}

// DateTimeValue is an instant with date+time.
type DateTimeValue struct {
	t time.Time
}

// LocalDateTimeValue is date+time without a timezone.
type LocalDateTimeValue struct {
	t time.Time
}

// TimeValue is a time of day with timezone.
type TimeValue struct {
	t time.Time
}

// LocalTimeValue is a time of day without timezone.
type LocalTimeValue struct {
	t time.Time
}

// DurationValue is a temporal duration (months, days, seconds).
type DurationValue struct {
	Months  int64
	Days    int64
	Seconds int64
	Nanos   int64
}

// PointValue is a spatial point. Z is used when HasZ is true; SRID identifies
// the coordinate reference system (7203 is Neo4j's default Cartesian 2D SRID).
type PointValue struct {
	X, Y float64
	Z    float64
	SRID int64
	HasZ bool
}

// String renders a temporal value in its canonical (Neo4j) form.
func (d DateValue) String() string { return d.t.Format("2006-01-02") }
func (d DateTimeValue) String() string {
	date := d.t.Format("2006-01-02")
	_, off := d.t.Zone()
	rendered := date + "T" + formatClockTime(d.t) + formatOffset(off)
	// Append the IANA zone name when it is a named zone (loaded via
	// LoadLocation); fixed offsets and UTC have no bracket name.
	loc := d.t.Location()
	if loc != time.UTC {
		if name := loc.String(); name != "" && name != "UTC" {
			rendered += "[" + name + "]"
		}
	}
	return rendered
}

func formatOffset(off int) string {
	if off == 0 {
		return "Z"
	}
	sign := "+"
	if off < 0 {
		sign = "-"
		off = -off
	}
	h := off / 3600
	m := (off % 3600) / 60
	ssec := off % 60
	if ssec != 0 {
		return fmt.Sprintf("%s%02d:%02d:%02d", sign, h, m, ssec)
	}
	return fmt.Sprintf("%s%02d:%02d", sign, h, m)
}
func (d LocalDateTimeValue) String() string {
	date := d.t.Format("2006-01-02")
	return date + "T" + formatClockTime(d.t)
}
func (d TimeValue) String() string {
	s := formatClockTime(d.t)
	// Append the zone offset (with second precision when present), e.g. +00:00 or -02:05:07.
	_, off := d.t.Zone()
	return s + formatOffset(off)
}
func (d LocalTimeValue) String() string { return formatClockTime(d.t) }

// Time exposes the underlying wall-clock instant for these temporal values so
// other packages (e.g. the Bolt encoder) can read it without reaching into the
// unexported field. The returned time.Time is the value's stored zone; callers
// that need a different representation must convert explicitly.
func (d DateValue) Time() time.Time          { return d.t }
func (d DateTimeValue) Time() time.Time      { return d.t }
func (d LocalDateTimeValue) Time() time.Time { return d.t }
func (d TimeValue) Time() time.Time          { return d.t }
func (d LocalTimeValue) Time() time.Time     { return d.t }

// NewDateValue and the related constructors are used by protocol adapters
// when they decode Neo4j's typed Bolt temporal values. Keeping construction in
// this package preserves the engine's temporal types without making their
// internal representation part of the wire layer.
func NewDateValue(t time.Time) DateValue                   { return DateValue{t: t} }
func NewDateTimeValue(t time.Time) DateTimeValue           { return DateTimeValue{t: t} }
func NewLocalDateTimeValue(t time.Time) LocalDateTimeValue { return LocalDateTimeValue{t: t} }
func NewTimeValue(t time.Time) TimeValue                   { return TimeValue{t: t} }
func NewLocalTimeValue(t time.Time) LocalTimeValue         { return LocalTimeValue{t: t} }
func NewDurationValue(months, days, seconds, nanos int64) DurationValue {
	return DurationValue{Months: months, Days: days, Seconds: seconds, Nanos: nanos}
}
func NewPointValue(x, y float64) PointValue { return PointValue{X: x, Y: y, SRID: 7203} }
func NewPointValueWithSRID(x, y float64, srid int64) PointValue {
	return PointValue{X: x, Y: y, SRID: srid}
}
func NewPoint3DValue(x, y, z float64, srid int64) PointValue {
	return PointValue{X: x, Y: y, Z: z, SRID: srid, HasZ: true}
}

// parseClockString parses a clock-time string with optional fraction and
// (for zoned values) an offset, e.g. "12:31:14", "12:31:14.645", "+01:00".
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

// formatClockTime renders a clock time, omitting the seconds (and fraction)
// when they are zero: 10:35 instead of 10:35:00.
func formatClockTime(t time.Time) string {
	if t.Second() == 0 && t.Nanosecond() == 0 {
		return t.Format("15:04")
	}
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
		sv := absInt(d.Seconds)
		nv := absInt(d.Nanos)
		if sv > 0 && nv != 0 && (d.Seconds < 0) != (d.Nanos < 0) {
			// Opposite signs: the fractional part reduces the whole-second magnitude.
			sv--
			nv = 1000000000 - nv
		}
		hours, minutes, secs := int64(0), int64(0), int64(0)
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
		sign := func(v int64) string {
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
func absInt(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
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
		return t, nil
	}
	loc, err := time.LoadLocation(name)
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
	for delta := -3 * time.Hour; delta <= 3*time.Hour; delta += time.Minute {
		candidate := chosen.Add(delta)
		cy, cm, cd := candidate.Date()
		ch, cmin, cs := candidate.Clock()
		if cy != year || cm != month || cd != day || ch != hour || cmin != minute || cs != second || candidate.Nanosecond() != nanos {
			continue
		}
		_, offset := candidate.Zone()
		if offset > chosenOffset {
			chosen, chosenOffset = candidate, offset
		}
	}
	return chosen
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

func parseDate(s string) (DateValue, error) {
	layouts := []string{"2006-01-02", "20060102", "2006-01", "200601"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return DateValue{t: t}, nil
		}
	}
	// Week dates (2015-W30-2, 2015-W30) and compact forms (2015W302).
	if t, ok := parseISODateTime(s); ok {
		return DateValue{t: t}, nil
	}
	// Signed / wide years that time.Parse cannot handle.
	if wt := parseWideTemporal(s); wt != nil {
		return DateValue{t: *wt}, nil
	}
	return DateValue{}, fmt.Errorf("cypher: invalid date %q", s)
}

func parseLocalDateTime(s string) (LocalDateTimeValue, error) {
	// Wide years (>4 digits or signed) must bypass time.Parse, which truncates the
	// clock at extreme years in Go's wall-clock encoding; construct them directly.
	if isWideYearString(s) {
		if wt := parseWideTemporal(s); wt != nil {
			return LocalDateTimeValue{t: *wt}, nil
		}
		return LocalDateTimeValue{}, fmt.Errorf("cypher: invalid local datetime %q", s)
	}
	layouts := []string{"2006-01-02T15:04:05", "2006-01-02T15:04:05.999999999", "2006-01-02T15:04"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return LocalDateTimeValue{t: t}, nil
		}
	}
	if wt := parseWideTemporal(s); wt != nil {
		return LocalDateTimeValue{t: *wt}, nil
	}
	return LocalDateTimeValue{}, fmt.Errorf("cypher: invalid local datetime %q", s)
}

// isWideYearString reports whether the leading year field of a temporal string has
// more than four digits or an explicit sign, indicating Go's time.Parse would lose clock precision.
func isWideYearString(s string) bool {
	i := 0
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		i = 1
	}
	n := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		n++
		i++
	}
	return n > 4
}

// addCalendarTime adds a fractional-calendar-unit remainder (in nanoseconds, < one day when called per-component) to the
// duration, carrying any whole days it represents into the day field. This mirrors Neo4j: a fraction of a month/day/week is
// converted to time and its integer-day part joins D, whereas explicit H/M/S components are never carried (see addTime).
func addCalendarTime(d *DurationValue, ns int64) {
	d.Days += ns / 86_400_000_000_000
	addTime(d, ns%86_400_000_000_000)
}

// normalize carries nanosecond overflow into seconds so Nanos stays within
// (-1e9, 1e9), matching how map/approximate constructors canonicalize values.
func (d *DurationValue) normalize() {
	d.Seconds += d.Nanos / 1e9
	d.Nanos = d.Nanos % 1e9
}

// decToNanos parses a signed decimal string (e.g. "1.999", "-2", "+3") into an
// exact nanosecond count without going through float64, so sub-second precision
// is preserved for round-tripping against integer-constructed durations.
func decToNanos(num string) (int64, bool) {
	neg := false
	if len(num) > 0 && (num[0] == '-' || num[0] == '+') {
		neg = num[0] == '-'
		num = num[1:]
	}
	intPart, fracPart := num, ""
	if i := strings.IndexByte(num, '.'); i >= 0 {
		intPart, fracPart = num[:i], num[i+1:]
	}
	var iv int64
	for _, r := range intPart {
		if r < '0' || r > '9' {
			return 0, false
		}
		iv = iv*10 + int64(r-'0')
	}
	var fv int64
	digits := 0
	for _, r := range fracPart {
		if r < '0' || r > '9' {
			return 0, false
		}
		if digits < 9 {
			fv = fv*10 + int64(r-'0')
			digits++
		}
	}
	for digits < 9 { // right-pad the fraction to full nanosecond precision
		fv *= 10
		digits++
	}
	nanos := iv*1_000_000_000 + fv
	if neg {
		nanos = -nanos
	}
	return nanos, true
}

// addTime accumulates an exact nanosecond amount into d's time part, carrying
// whole days into the Days component (Neo4j keeps |time| < one day).
func addTime(d *DurationValue, ns int64) {
	// The time part is kept whole in the (seconds, nanos) field and never carried into days: Neo4j's DurationValue
	// stores a raw seconds total that may exceed a day, so e.g. 'PT50H' stays 50 hours rather than becoming P2DT2H.
	d.Seconds += ns / 1_000_000_000
	d.Nanos += ns % 1_000_000_000
	d.normalize()
}

// durationParser is the stateful scanner for an ISO 8601 duration (P[nY][nM]...[T[nH][nM][nS]]). It accumulates each component's exact
// nanosecond amount and folds fractional date components into a running month count, so parseDuration can drive it as a thin character loop.
type durationParser struct {
	src     string // original input, for error messages
	d       DurationValue
	num     strings.Builder
	inTime  bool
	datePos int // pre-T component position (Y, M, D) for '-'-separated form
	timePos int // post-T component position (H, M, S) for ':'-separated form

	pendingMonthsNanos int64 // fractional month count across date components, in ns-of-a-month (1e9 = one whole month)
}

// flushMonthFraction folds any accumulated fractional months into d.Months; the leftover fraction of a month becomes time at the average
// month length.
func (p *durationParser) flushMonthFraction() {
	if p.pendingMonthsNanos == 0 {
		return
	}
	p.d.Months += p.pendingMonthsNanos / 1_000_000_000
	rem := p.pendingMonthsNanos % 1_000_000_000
	if rem != 0 { // a fraction of a month becomes time at the average month length; whole days join D.
		addCalendarTime(&p.d, rem*avgSecsPerMonth)
	}
	p.pendingMonthsNanos = 0
}

// flush applies the accumulated number (in p.num) to the field named by unit, carrying its fraction into finer units exactly. A zero unit
// signals a dangling number at 'T' and is an error.
func (p *durationParser) flush(unit byte) error {
	if p.num.Len() == 0 {
		return nil
	}
	text := p.num.String()
	p.num.Reset()
	nanos, ok := decToNanos(text) // exact nanosecond amount (sign included), for this component's unit
	if !ok {
		return fmt.Errorf("cypher: invalid duration %q", p.src)
	}
	iu := nanos / 1_000_000_000
	fracNanos := nanos - iu*1_000_000_000 // fractional part of this component, in nanoseconds (signed)
	switch unit {
	case 'Y': // year = 12 months; whole years and their fraction fold into the month count.
		p.pendingMonthsNanos += iu*12*1_000_000_000 + fracNanos*12
	case 'M': // calendar month (date part) or time minute.
		if p.inTime {
			addTime(&p.d, nanos*60)
		} else {
			p.pendingMonthsNanos += iu*1_000_000_000 + fracNanos
		}
	case 'D': // day: whole days stay in the field; a fractional day (always < one day) joins the time part.
		p.d.Days += iu
		addCalendarTime(&p.d, fracNanos*secsPerDay)
	case 'W': // week = 7 days; a fractional week's whole-day portion is carried into D (P2.5W -> P17DT12H).
		p.d.Days += 7 * iu
		addCalendarTime(&p.d, fracNanos*secsPerWeek)
	case 'H':
		addTime(&p.d, nanos*3600)
	case 'S':
		addTime(&p.d, nanos)
	default: // includes the flush(0) at 'T' with a dangling number
		return fmt.Errorf("cypher: invalid duration %q", p.src)
	}
	return nil
}
func parseDuration(s string) (DurationValue, error) {
	// ISO 8601 duration: P[nY][nM]...[T[nH][nM][nS]]. Components may carry a fraction or be '-'-separated
	// ('P2012-02-02T14:37:21.545'). Fractional values are carried into finer units exactly, matching Neo4j's
	// DurationValue.parse: fractional years/months first fold into a running month count (so P0.5Y is 6 months),
	// the leftover fraction of a month becomes time via the average month length, and whole days/weeks stay in the
	// day field while their fractions join the time part. The time part itself is never carried into days.
	// Neo4j accepts a sign before the complete ISO duration as well as signs
	// on individual components (for example -P2DT0.5S). Parse the unsigned
	// form through the normal state machine, then negate every bucket so the
	// canonical representation remains component-wise negative.
	if len(s) > 0 && (s[0] == '-' || s[0] == '+') {
		sign := s[0]
		d, err := parseDuration(s[1:])
		if err != nil {
			return DurationValue{}, fmt.Errorf("cypher: invalid duration %q", s)
		}
		if sign == '-' {
			d.Months, d.Days, d.Seconds, d.Nanos = -d.Months, -d.Days, -d.Seconds, -d.Nanos
			d.normalize()
		}
		return d, nil
	}
	if len(s) == 0 || s[0] != 'P' {
		return DurationValue{}, fmt.Errorf("cypher: invalid duration %q", s)
	}
	p := &durationParser{src: s, d: DurationValue{}}
	body := s[1:]
	for i := 0; i < len(body); i++ {
		ch := body[i]
		switch {
		case ch >= '0' && ch <= '9' || ch == '.' || ch == '+':
			p.num.WriteByte(ch)
		case ch == '-':
			if !p.inTime && p.num.Len() > 0 { // separator, not a sign
				u := byte('D')
				switch p.datePos {
				case 0:
					u = 'Y'
				case 1:
					u = 'M'
				}
				p.datePos++
				if err := p.flush(u); err != nil {
					return DurationValue{}, err
				}
			} else { // sign of a negative component
				p.num.WriteByte(ch)
			}
		case ch == 'T':
			p.flushMonthFraction()
			if !p.inTime && p.num.Len() > 0 { // trailing date component before T
				u := byte('D')
				switch p.datePos {
				case 0:
					u = 'Y'
				case 1:
					u = 'M'
				}
				p.datePos++
				if err := p.flush(u); err != nil {
					return DurationValue{}, err
				}
			} else if err := p.flush(0); err != nil {
				return DurationValue{}, err
			}
			p.inTime = true
			p.timePos = 0
		case ch == ':': // time separator with implicit H/M/S positions
			if p.inTime && p.num.Len() > 0 {
				u := byte('S')
				switch p.timePos {
				case 0:
					u = 'H'
				case 1:
					u = 'M'
				}
				p.timePos++
				if err := p.flush(u); err != nil {
					return DurationValue{}, err
				}
			} else if err := p.flush(ch); err != nil {
				return DurationValue{}, err
			}
		default:
			if err := p.flush(ch); err != nil {
				return DurationValue{}, err
			}
		}
	}
	p.flushMonthFraction() // date-only duration: fold any pending fractional months at the end.
	if p.num.Len() > 0 {   // trailing component without an explicit unit
		u := byte(0)
		switch {
		case !p.inTime:
			switch p.datePos {
			case 0:
				u = 'Y'
			case 1:
				u = 'M'
			default:
				u = 'D'
			}
		case p.timePos == 0:
			u = 'H'
		case p.timePos == 1:
			u = 'M'
		default:
			u = 'S'
		}
		if err := p.flush(u); err != nil {
			return DurationValue{}, err
		}
		p.flushMonthFraction()
		p.d.normalize()
		return p.d, nil
	}
	p.d.normalize()
	return p.d, nil
}
func fnDate(c *EvalCtx, args []any) (any, error) {
	if len(args) == 1 && args[0] == nil {
		return nil, nil
	}
	if len(args) > 1 {
		return nil, fmt.Errorf("cypher: date() takes zero or one argument")
	}
	if len(args) == 0 {
		return DateValue{t: c.now}, nil
	}
	if m, ok := args[0].(map[string]any); ok {
		if err := validateTemporalMap(m, "No such field", "year", "month", "day", "week", "dayOfWeek", "ordinalDay", "quarter", "dayOfQuarter", "date", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		for _, key := range []string{"epochSeconds", "epochMillis"} {
			if _, exists := m[key]; exists {
				return nil, fmt.Errorf("cypher: Not supported: %s", key)
			}
		}
	}
	return dateFromArg(args[0])
}

func fnDateTime(c *EvalCtx, args []any) (any, error) {
	if len(args) == 1 && args[0] == nil {
		return nil, nil
	}
	if len(args) > 1 {
		return nil, fmt.Errorf("cypher: datetime() takes zero or one argument")
	}
	if len(args) == 0 {
		return DateTimeValue{t: c.now}, nil
	}
	if s, ok := args[0].(string); ok {
		if t, err := parseDateTimeString(s); err == nil {
			return DateTimeValue{t: t}, nil
		} else {
			return nil, err
		}
	}
	if m, ok := args[0].(map[string]any); ok {
		if err := validateTemporalMap(m, "No such field", "year", "month", "day", "week", "dayOfWeek", "ordinalDay", "quarter", "dayOfQuarter", "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "timezone", "date", "datetime", "localdatetime", "time", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		loc := time.UTC
		if lz, okk := timezoneFromMap(m); okk {
			loc = lz
		}
		if t, okk, err := epochFromMap(m, loc); okk {
			if err != nil {
				return nil, err
			}
			return DateTimeValue{t: t}, nil
		}
		t, err := buildDateTimeFromMap(m, loc, true)
		if err != nil {
			return nil, err
		}
		return DateTimeValue{t: t}, nil
	}
	// Promote another temporal value.
	if tv := temporalTime(args[0]); tv != nil {
		return DateTimeValue{t: *tv}, nil
	}
	if d, ok := args[0].(DateValue); ok {
		return DateTimeValue{t: time.Date(d.t.Year(), d.t.Month(), d.t.Day(), 0, 0, 0, 0, time.UTC)}, nil
	}
	return nil, fmt.Errorf("cypher: datetime() requires a string or map")
}

// timezoneFromMap reads the "timezone" key ("+01:00" or "Z") into a fixed
// zone, returning ok=false when absent or unparseable.
func timezoneFromMap(m map[string]any) (*time.Location, bool) {
	tz, ok := m["timezone"]
	if !ok {
		return nil, false
	}
	s, ok := tz.(string)
	if !ok {
		return nil, false
	}
	if s == "Z" || s == "z" {
		return time.UTC, true
	}
	// Fixed offset such as "+02:05" or "-02:05:07" (seconds optional).
	if len(s) > 0 && (s[0] == '+' || s[0] == '-') {
		if sec, ok := parseOffset(s); ok {
			return time.FixedZone("", sec), true
		}
	}
	// Named IANA zone, e.g. "Europe/Stockholm".
	if loc, err := time.LoadLocation(s); err == nil {
		return loc, true
	}
	return nil, false
}

func fnLocalDateTime(c *EvalCtx, args []any) (any, error) {
	if len(args) == 1 && args[0] == nil {
		return nil, nil
	}
	if len(args) > 1 {
		return nil, fmt.Errorf("cypher: localdatetime() takes zero or one argument")
	}
	if len(args) == 0 {
		return LocalDateTimeValue{t: c.now}, nil
	}
	if s, ok := args[0].(string); ok {
		if t, err := parseLocalDateTime(s); err == nil {
			return t, nil
		}
		if t, ok := parseISODateTime(s); ok {
			return LocalDateTimeValue{t: t}, nil
		}
		return nil, fmt.Errorf("cypher: invalid local datetime %q", s)
	}
	if m, ok := args[0].(map[string]any); ok {
		if err := validateTemporalMap(m, "No such field", "year", "month", "day", "week", "dayOfWeek", "ordinalDay", "quarter", "dayOfQuarter", "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "date", "datetime", "localdatetime", "time", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		for _, key := range []string{"epochSeconds", "epochMillis"} {
			if _, exists := m[key]; exists {
				return nil, fmt.Errorf("cypher: Not supported: %s", key)
			}
		}
		if t, okk, err := epochFromMap(m, time.UTC); okk {
			if err != nil {
				return nil, err
			}
			return LocalDateTimeValue{t: t.UTC()}, nil
		}
		t, err := buildDateTimeFromMap(m, time.UTC, false)
		if err != nil {
			return nil, err
		}
		return LocalDateTimeValue{t: t}, nil
	}
	if tv := temporalTime(args[0]); tv != nil {
		return LocalDateTimeValue{t: *tv}, nil
	}
	return nil, fmt.Errorf("cypher: localdatetime() requires a string or map")
}

// epochFromMap implements the epoch-based map constructors accepted by
// Neo4j's datetime/localdatetime functions. It returns ok=false when the map
// has no epoch key, allowing ordinary component construction to continue.
func epochFromMap(m map[string]any, loc *time.Location) (t time.Time, ok bool, err error) {
	extraNanos := int64(0)
	if value, ok := mapInt(m, "millisecond"); ok {
		extraNanos += value * 1_000_000
	}
	if value, ok := mapInt(m, "microsecond"); ok {
		extraNanos += value * 1_000
	}
	if value, ok := mapInt(m, "nanosecond"); ok {
		extraNanos += value
	}
	key := ""
	for _, candidate := range []string{"epochSeconds", "epochMillis"} {
		if _, exists := m[candidate]; exists {
			if key != "" {
				return time.Time{}, true, fmt.Errorf("cypher: epochSeconds and epochMillis are mutually exclusive")
			}
			key = candidate
		}
	}
	if key == "" {
		return time.Time{}, false, nil
	}
	if integer, isInteger := m[key].(int64); isInteger {
		if key == "epochMillis" {
			seconds := integer / 1000
			remainder := integer % 1000
			if remainder < 0 {
				seconds--
				remainder += 1000
			}
			if loc == nil {
				loc = time.UTC
			}
			return time.Unix(seconds, remainder*1_000_000+extraNanos).In(loc), true, nil
		}
		if loc == nil {
			loc = time.UTC
		}
		return time.Unix(integer, extraNanos).In(loc), true, nil
	}
	if integer, isInteger := m[key].(int); isInteger {
		return epochFromMap(map[string]any{key: int64(integer)}, loc)
	}
	value, ok := floatVal(m[key])
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
		return time.Time{}, true, fmt.Errorf("cypher: %s must be numeric", key)
	}
	var seconds float64
	if key == "epochMillis" {
		seconds = value / 1000
	} else {
		seconds = value
	}
	whole := math.Floor(seconds)
	nanos := int64(math.Round((seconds - whole) * 1e9))
	if nanos >= 1_000_000_000 {
		whole++
		nanos -= 1_000_000_000
	}
	if whole < math.MinInt64 || whole > math.MaxInt64 {
		return time.Time{}, true, fmt.Errorf("cypher: epoch value is out of range")
	}
	if loc == nil {
		loc = time.UTC
	}
	return time.Unix(int64(whole), nanos+extraNanos).In(loc), true, nil
}

func fnTime(c *EvalCtx, args []any) (any, error) {
	if len(args) == 1 && args[0] == nil {
		return nil, nil
	}
	if len(args) > 1 {
		return nil, fmt.Errorf("cypher: time() takes zero or one argument")
	}
	if len(args) == 0 {
		return TimeValue{t: c.now}, nil
	}
	if s, ok := args[0].(string); ok {
		if t, ok := parseClockString(s, true); ok {
			return TimeValue{t: t}, nil
		}
		return nil, fmt.Errorf("cypher: invalid time %q", s)
	}
	if m, ok := args[0].(map[string]any); ok {
		if err := validateTemporalMap(m, "No such field", "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "timezone", "time", "epochSeconds", "epochMillis"); err != nil {
			return nil, err
		}
		for _, key := range []string{"epochSeconds", "epochMillis"} {
			if _, exists := m[key]; exists {
				return nil, fmt.Errorf("cypher: Not supported: %s", key)
			}
		}
		loc := time.UTC
		if lz, okk := timezoneFromMap(m); okk {
			loc = lz
		}
		t, err := timeFromComponentsLoc(m, loc)
		if err != nil {
			return nil, err
		}
		// {time: <temporal>} provides a base for overrides. A zoned base is
		// converted to a new timezone (instant conversion); a local base is
		// reinterpreted in the new timezone (wall clock).
		if base, okk := m["time"]; okk {
			if bt := temporalTime(base); bt != nil {
				t = applyTimeOverrides(m, *bt)
				if _, hasTZ := m["timezone"]; hasTZ {
					if isZonedTemporal(base) {
						t = t.In(loc)
					} else {
						t = reinterpretWallClock(t, loc)
					}
				} else {
					t = t.In(t.Location())
				}
			}
		}
		return TimeValue{t: t}, nil
	}
	if tv := temporalTime(args[0]); tv != nil {
		return TimeValue{t: *tv}, nil
	}
	return nil, fmt.Errorf("cypher: time() takes zero or one argument")
}

// isZonedTemporal reports whether a temporal value carries a timezone, so that
// re-zoning converts its instant (as opposed to a local value whose wall clock
// is reinterpreted). Mirrors Neo4j: time/datetime are zoned; date/localtime/
// localdatetime are not.
func isZonedTemporal(v any) bool {
	switch v.(type) {
	case TimeValue, DateTimeValue:
		return true
	default:
		return false
	}
}

func fnLocalTime(c *EvalCtx, args []any) (any, error) {
	if len(args) == 1 && args[0] == nil {
		return nil, nil
	}
	if len(args) > 1 {
		return nil, fmt.Errorf("cypher: localtime() takes zero or one argument")
	}
	if len(args) == 0 {
		return LocalTimeValue{t: c.now}, nil
	}
	if s, ok := args[0].(string); ok {
		if t, ok := parseClockString(s, false); ok {
			return LocalTimeValue{t: t}, nil
		}
		return nil, fmt.Errorf("cypher: invalid localtime %q", s)
	}
	if m, ok := args[0].(map[string]any); ok {
		for key := range m {
			switch key {
			case "hour", "minute", "second", "millisecond", "microsecond", "nanosecond", "time":
			default:
				return nil, fmt.Errorf("cypher: No such field: %s", key)
			}
		}
		t, err := timeFromComponents(m)
		if err != nil {
			return nil, err
		}
		// {time: <temporal>} provides a base for overrides.
		if base, okk := m["time"]; okk {
			if bt := temporalTime(base); bt != nil {
				t = applyTimeOverrides(m, *bt)
			}
		}
		return LocalTimeValue{t: t}, nil
	}
	if tv := temporalTime(args[0]); tv != nil {
		return LocalTimeValue{t: *tv}, nil
	}
	return nil, fmt.Errorf("cypher: localtime() requires a string or map")
}

func fnDuration(c *EvalCtx, args []any) (any, error) {
	if len(args) == 1 && args[0] == nil {
		return nil, nil
	}
	if len(args) > 1 {
		return nil, fmt.Errorf("cypher: duration() takes zero or one argument")
	}
	if len(args) == 0 {
		return DurationValue{}, nil
	}
	if s, ok := args[0].(string); ok {
		return parseDuration(s)
	}
	if m, ok := args[0].(map[string]any); ok {
		fields := []string{"years", "months", "weeks", "days", "hours", "minutes", "seconds", "milliseconds", "microseconds", "nanoseconds"}
		if err := validateTemporalMap(m, "Unknown field", fields...); err != nil {
			return nil, err
		}

		isInt := func(k string) bool {
			v, ok := m[k]
			if !ok {
				return true
			}
			switch t := v.(type) {
			case int64:
				return true
			case float64:
				return t == math.Trunc(t)
			}
			return false
		}
		allIntegral := true
		for _, f := range fields {
			if !isInt(f) {
				allIntegral = false
				break
			}
		}
		fl := func(k string) float64 {
			if v, ok := floatVal(m[k]); ok {
				return v
			}
			return 0
		}
		it := func(k string) int64 {
			if v, ok := intVal(m[k]); ok {
				return v
			}
			return 0
		}
		if allIntegral {
			d := DurationValue{
				Months:  it("years")*12 + it("months"),
				Days:    it("weeks")*7 + it("days"),
				Seconds: it("hours")*3600 + it("minutes")*60 + it("seconds"),
			}
			d.Nanos = it("milliseconds")*1_000_000 + it("microseconds")*1_000 + it("nanoseconds")
			d.Seconds += d.Nanos / 1e9
			d.Nanos = d.Nanos % 1e9
			return d, nil
		}
		// Neo4j's approximate(): fractional components are carried using the
		// average month length, not a fixed 30-day month.
		months := fl("years")*12 + fl("months")
		days := fl("weeks")*7 + fl("days")
		seconds := fl("hours")*3600 + fl("minutes")*60 + fl("seconds")
		nanos := fl("milliseconds")*1_000_000 + fl("microseconds")*1_000 + fl("nanoseconds")
		return durationApproximate(months, days, seconds, nanos), nil
	}
	return nil, fmt.Errorf("cypher: duration() requires a string or map")
}

// durationApproximate implements Neo4j's DurationValue.approximate: fractional
// months/days/seconds are carried into the next finer unit using the average
// month length (AVG_NANOS_PER_MONTH), not a fixed 30-day month.
func durationApproximate(months, days, seconds, nanos float64) DurationValue {
	const (
		nanosPerSecond = 1e9
		secondsPerDay  = 86400
		avgNanosMonth  = 2629746000000000.0 // AVG_NANOS_PER_MONTH
	)
	monthsAsLong := int64(math.Floor(months))
	monthDiff := avgNanosMonth * (months - float64(monthsAsLong))
	days += monthDiff / (nanosPerSecond * secondsPerDay)
	daysAsLong := int64(math.Floor(days))
	daysDiff := nanosPerSecond * secondsPerDay * (days - float64(daysAsLong))
	seconds += daysDiff / nanosPerSecond
	secondsAsLong := int64(math.Floor(seconds))
	secondsDiff := nanosPerSecond * (seconds - float64(secondsAsLong))
	nanos += secondsDiff
	nanosAsLong := int64(math.Floor(nanos))
	d := DurationValue{Months: monthsAsLong, Days: daysAsLong, Seconds: secondsAsLong, Nanos: nanosAsLong}
	d.Seconds += d.Nanos / nanosPerSecond
	d.Nanos = d.Nanos % nanosPerSecond
	return d
}

func floatVal(v any) (float64, bool) {
	switch t := v.(type) {
	case int64:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}

// timeFromComponents builds a time from a map of {year, month, day, hour,
// minute, second} components.
// reinterpretWallClock rebuilds a time in loc treating the current wall-clock
// components as being in loc (not an instant conversion).
func reinterpretWallClock(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := t.Date()
	hh, mi, ss := t.Clock()
	return neo4jWallClockDate(y, m, d, hh, mi, ss, t.Nanosecond(), loc)
}

// buildDateTimeFromMap builds a date-time from a map, combining an optional
// date base and optional time base with component overrides.
// zoned reports whether the result carries a timezone: true for datetime(),
// false for localdatetime(). Only a zoned result inherits and converts a base
// temporal's zone; a local result keeps the base wall-clock components verbatim.
func buildDateTimeFromMap(m map[string]any, loc *time.Location, zoned bool) (time.Time, error) {
	var dateBase, timeBase *time.Time
	var dateVal, timeVal any
	dateKey := ""
	for _, k := range []string{"date", "datetime", "localdatetime"} {
		if v, ok := m[k]; ok && v != nil {
			if t := temporalTime(v); t != nil {
				dateBase = t
				dateVal = v
				dateKey = k
				break
			}
		}
	}
	if v, ok := m["time"]; ok && v != nil {
		if t := temporalTime(v); t != nil {
			timeBase = t
			timeVal = v
		}
	}

	// A clock component without an hour is invalid even when no base temporal is present.
	hasTimeField := hasAnyKey(m, "hour", "minute", "second", "nanosecond", "microsecond", "millisecond") || timeBase != nil
	if dateBase == nil && timeBase == nil && hasTimeField && !hasAnyKey(m, "hour") {
		return time.Time{}, fmt.Errorf("cypher: hour must be specified")
	}

	// No base temporal: pure component construction (handles week/ordinalDay/etc.).
	if dateBase == nil && timeBase == nil {
		return timeFromComponentsLoc(m, loc)
	}

	// Resolve components from the bases. A date base contributes the calendar
	// day; a datetime/localdatetime base also contributes its time-of-day; a
	// time base contributes only the clock and (if zoned) its zone.
	y, mo, d := 1970, time.Month(1), 1
	hh, mi, ss, nanos := 0, 0, 0, 0
	var baseZonedLoc *time.Location
	if dateBase != nil {
		by, bmo, bd := dateBase.Date()
		y, mo, d = by, bmo, bd
		// A datetime/localdatetime slot also contributes its time-of-day; a bare
		// "date" slot never does. Its zone is inherited only for a zoned result.
		if (dateKey == "datetime" || dateKey == "localdatetime") && timeBase == nil {
			hh, mi, ss = dateBase.Clock()
			nanos = dateBase.Nanosecond()
		}
		// A bare "date" slot contributes no zone; only a whole
		// datetime/localdatetime slot inherits its base's zone.
		if zoned && isZonedTemporal(dateVal) && dateKey != "date" {
			baseZonedLoc = dateBase.Location()
		}
	}
	if timeBase != nil {
		bhh, bmi, bss := timeBase.Clock()
		hh, mi, ss, nanos = bhh, bmi, bss, timeBase.Nanosecond()
		if zoned && isZonedTemporal(timeVal) {
			baseZonedLoc = timeBase.Location()
		}
	}

	// Validate required date fields before defaulting. Year must come from an
	// explicit component or a base; month/day are only defaulted when no time-of-
	// day is present (a clock without a full date is an error, matching Neo4j).
	_, hasYear := mapInt(m, "year")
	if !hasYear && dateBase == nil {
		return time.Time{}, fmt.Errorf("cypher: year must be specified")
	}
	if dateBase == nil {
		if hasTimeField && timeBase == nil && !hasAnyKey(m, "hour") {
			return time.Time{}, fmt.Errorf("cypher: hour must be specified")
		}
		if _, ok := mapInt(m, "month"); !ok && hasTimeField {
			return time.Time{}, fmt.Errorf("cypher: month must be specified")
		}
		if _, ok := mapInt(m, "day"); !ok && hasTimeField {
			return time.Time{}, fmt.Errorf("cypher: day must be specified")
		}
	}

	// Resolve the final calendar day and clock in the base zone: overrides are
	// interpreted against the base wall clock before any zone conversion.
	refLoc := loc
	if baseZonedLoc != nil {
		refLoc = baseZonedLoc
	}
	preDate := time.Date(y, mo, d, 0, 0, 0, 0, refLoc)
	fd := dateFromComponents(m, preDate)
	fy, fmo, fday := fd.t.Date()
	ft := applyTimeOverrides(m, time.Date(fy, fmo, fday, hh, mi, ss, nanos, refLoc))
	fh, fm, fs := ft.Clock()

	// Target zone: explicit "timezone" > inherited zoned base > default.
	target := loc
	if tzv, hasTZ := m["timezone"]; hasTZ && tzv != nil {
		if l, okz := timezoneFromMap(m); okz {
			target = l
		}
	} else if baseZonedLoc != nil {
		target = baseZonedLoc
	}

	var t time.Time
	if baseZonedLoc != nil {
		base := neo4jWallClockDate(fy, fmo, fday, fh, fm, fs, ft.Nanosecond(), baseZonedLoc)
		t = base.In(target)
	} else {
		t = neo4jWallClockDate(fy, fmo, fday, fh, fm, fs, ft.Nanosecond(), target)
	}
	return t, nil
}

// applyTimeOverrides applies hour/minute/second/nanosecond (+milli/micro)
// overrides from m onto a base time, returning the adjusted time.
func applyTimeOverrides(m map[string]any, base time.Time) time.Time {
	y, mo, d := base.Date()
	hh, mi, ss := base.Clock()
	nanos := base.Nanosecond()
	if v, ok := mapInt(m, "hour"); ok {
		hh = int(v)
	}
	if v, ok := mapInt(m, "minute"); ok {
		mi = int(v)
	}
	if v, ok := mapInt(m, "second"); ok {
		ss = int(v)
	}
	if v, ok := mapInt(m, "nanosecond"); ok {
		nanos = int(v)
	}
	if v, ok := mapInt(m, "microsecond"); ok {
		nanos += int(v) * 1000
	}
	if v, ok := mapInt(m, "millisecond"); ok {
		nanos += int(v) * 1000000
	}
	return time.Date(y, mo, d, hh, mi, ss, nanos, base.Location())
}

func hasAnyKey(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func validateTemporalMap(m map[string]any, message string, allowed ...string) error {
	set := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		set[key] = struct{}{}
	}
	for key := range m {
		if _, ok := set[key]; !ok {
			return fmt.Errorf("cypher: %s: %s", message, key)
		}
	}
	return nil
}

func timeFromComponents(m map[string]any) (time.Time, error) {
	return timeFromComponentsLoc(m, time.UTC)
}

func timeFromComponentsLoc(m map[string]any, loc *time.Location) (time.Time, error) {
	year, month, day := 0, 1, 1
	hour, min, sec := 0, 0, 0
	var ok bool
	if v, okk := intVal(m["year"]); okk {
		year, ok = int(v), true
	}
	// ISO week date component.
	if v, okk := mapInt(m, "week"); okk {
		dow, _ := mapInt(m, "dayOfWeek")
		if dow < 1 || dow > 7 {
			dow = 1
		}
		t := isoWeekDate(int64(year), v, dow)
		yy, mm, dd := t.Date()
		hh, mi, ss := t.Clock()
		nanos := 0
		if n, okk := mapInt(m, "nanosecond"); okk {
			nanos += int(n)
		}
		if n, okk := mapInt(m, "microsecond"); okk {
			nanos += int(n) * 1000
		}
		if n, okk := mapInt(m, "millisecond"); okk {
			nanos += int(n) * 1000000
		}
		if v, okk := mapInt(m, "hour"); okk {
			hh = int(v)
		}
		if v, okk := mapInt(m, "minute"); okk {
			mi = int(v)
		}
		if v, okk := mapInt(m, "second"); okk {
			ss = int(v)
		}
		ok = true
		return neo4jWallClockDate(yy, mm, dd, hh, mi, ss, nanos, loc), nil
	}
	if od, okk := mapInt(m, "ordinalDay"); okk {
		t := time.Date(year, 1, 1, 0, 0, 0, 0, loc).AddDate(0, 0, int(od)-1)
		yy, mm, dd := t.Date()
		year, month, day = yy, int(mm), dd
		ok = true
	}
	if q, okk := mapInt(m, "quarter"); okk {
		doq, _ := mapInt(m, "dayOfQuarter")
		if doq < 1 {
			doq = 1
		}
		start := time.Date(year, time.Month((int(q)-1)*3+1), 1, 0, 0, 0, 0, loc)
		t := start.AddDate(0, 0, int(doq)-1)
		yy, mm, dd := t.Date()
		year, month, day = yy, int(mm), dd
		ok = true
	}
	if v, okk := intVal(m["month"]); okk {
		month = int(v)
	}
	if v, okk := intVal(m["day"]); okk {
		day = int(v)
	}
	if v, okk := intVal(m["hour"]); okk {
		hour = int(v)
	}
	if v, okk := intVal(m["minute"]); okk {
		min = int(v)
	}
	if v, okk := intVal(m["second"]); okk {
		sec = int(v)
	}
	nanos := 0
	if v, okk := intVal(m["nanosecond"]); okk {
		nanos += int(v)
	}
	if v, okk := intVal(m["microsecond"]); okk {
		nanos += int(v) * 1000
	}
	if v, okk := intVal(m["millisecond"]); okk {
		nanos += int(v) * 1000000
	}
	_ = ok
	return neo4jWallClockDate(year, time.Month(month), day, hour, min, sec, nanos, loc), nil
}

func fnPoint(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: point() takes one argument")
	}
	m, ok := args[0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("cypher: point() requires a map")
	}
	// Neo4j also accepts a named CRS map, e.g. {cartesian: {x, y}} or
	// {wgs-84-3d: {longitude, latitude, height}}. Flatten its coordinates into
	// the same representation used by the numeric-SRID form.
	coordinateCRS := int64(0)
	coordinates := m
	for name, srid := range map[string]int64{"cartesian": 7203, "cartesian-3d": 9157, "wgs-84": 4326, "wgs-84-3d": 4979} {
		if nested, nestedOK := m[name].(map[string]any); nestedOK {
			coordinates = make(map[string]any, len(m)+len(nested))
			for key, value := range m {
				coordinates[key] = value
			}
			for key, value := range nested {
				if key == "height" {
					key = "z"
				}
				if _, exists := coordinates[key]; !exists {
					coordinates[key] = value
				}
			}
			coordinateCRS = srid
			break
		}
	}
	if coordinateCRS == 0 {
		if raw, ok := m["crs"].(string); ok {
			switch strings.ToLower(raw) {
			case "cartesian":
				coordinateCRS = 7203
			case "cartesian-3d":
				coordinateCRS = 9157
			case "wgs-84", "wgs84":
				coordinateCRS = 4326
			case "wgs-84-3d", "wgs84-3d":
				coordinateCRS = 4979
			default:
				return nil, fmt.Errorf("cypher: unknown coordinate reference system %q", raw)
			}
		}
	}
	if _, hasZ := coordinates["z"]; !hasZ {
		if height, ok := coordinates["height"]; ok {
			coordinates["z"] = height
		}
	}
	readNumber := func(key string) (float64, bool) {
		switch n := coordinates[key].(type) {
		case float64:
			return n, true
		case int64:
			return float64(n), true
		default:
			return 0, false
		}
	}
	x, xok := readNumber("x")
	y, yok := readNumber("y")
	if !xok {
		x, xok = readNumber("longitude")
	}
	if !yok {
		y, yok = readNumber("latitude")
	}
	if !xok || !yok {
		return nil, fmt.Errorf("cypher: point() requires x and y")
	}
	srid := int64(7203)
	if coordinateCRS != 0 {
		srid = coordinateCRS
	} else if _, hasGeo := coordinates["longitude"]; hasGeo {
		srid = 4326
	}
	if raw, ok := coordinates["srid"]; ok {
		switch n := raw.(type) {
		case int64:
			srid = n
		case float64:
			srid = int64(n)
		default:
			return nil, fmt.Errorf("cypher: point() srid must be an integer")
		}
	}
	if z, ok := readNumber("z"); ok {
		if !pointCRSSupportsDimension(srid, true) {
			return nil, fmt.Errorf("cypher: SRID %d does not support 3D points", srid)
		}
		return NewPoint3DValue(x, y, z, srid), nil
	}
	if !pointCRSSupportsDimension(srid, false) {
		return nil, fmt.Errorf("cypher: SRID %d does not support 2D points", srid)
	}
	return NewPointValueWithSRID(x, y, srid), nil
}

// pointCRSSupportsDimension covers Neo4j's built-in Cartesian and WGS-84
// coordinate reference systems. Unknown SRIDs are rejected rather than
// silently creating values that cannot be compared or indexed consistently.
func pointCRSSupportsDimension(srid int64, threeD bool) bool {
	switch srid {
	case 7203, 4326:
		return !threeD
	case 9157, 4979:
		return threeD
	default:
		return false
	}
}

func dateFromArg(a any) (any, error) {
	if s, ok := a.(string); ok {
		return parseDate(s)
	}
	// Extract the date portion from another temporal value.
	if tv, ok := a.(interface{ timeOf() time.Time }); ok {
		_ = tv
	}
	switch v := a.(type) {
	case DateValue:
		return v, nil
	case LocalDateTimeValue:
		t := v.t
		return DateValue{t: time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)}, nil
	case DateTimeValue:
		t := v.t
		return DateValue{t: time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())}, nil
	}
	if m, ok := a.(map[string]any); ok {
		year, yok := intVal(m["year"])
		month, mok := intVal(m["month"])
		day, dok := intVal(m["day"])
		week, wok := mapInt(m, "week")
		// Relative construction from an existing temporal value.
		if dv, okk := m["date"]; okk {
			if t := temporalTime(dv); t != nil {
				return dateFromComponents(m, *t), nil
			}
		}
		if yok {
			if wok {
				// ISO week date: {year, week[, dayOfWeek]}.
				dow, _ := mapInt(m, "dayOfWeek")
				if dow < 1 || dow > 7 {
					dow = 1
				}
				return DateValue{t: isoWeekDate(year, week, dow)}, nil
			}
			if q, qok := mapInt(m, "quarter"); qok {
				// {year, quarter[, dayOfQuarter]}.
				doq, _ := mapInt(m, "dayOfQuarter")
				if doq < 1 {
					doq = 1
				}
				start := time.Date(int(year), time.Month((int(q)-1)*3+1), 1, 0, 0, 0, 0, time.UTC)
				return DateValue{t: start.AddDate(0, 0, int(doq)-1)}, nil
			}
			if od, ook := mapInt(m, "ordinalDay"); ook {
				start := time.Date(int(year), 1, 1, 0, 0, 0, 0, time.UTC)
				return DateValue{t: start.AddDate(0, 0, int(od)-1)}, nil
			}
			mo := time.Month(1)
			if mok {
				mo = time.Month(month)
			}
			d := 1
			if dok {
				d = int(day)
			}
			return DateValue{t: time.Date(int(year), mo, d, 0, 0, 0, 0, time.UTC)}, nil
		}
	}
	return nil, fmt.Errorf("cypher: invalid date argument")
}

// isoWeekDate returns the date for an ISO week-date (year, week, dayOfWeek),
// where week 1 contains January 4 and dayOfWeek 1 = Monday .. 7 = Sunday.
func isoWeekDate(year, week, dayOfWeek int64) time.Time {
	jan4 := time.Date(int(year), 1, 4, 0, 0, 0, 0, time.UTC)
	isoJan4 := (int(jan4.Weekday())+6)%7 + 1
	mondayW1 := jan4.AddDate(0, 0, -(isoJan4 - 1))
	return mondayW1.AddDate(0, 0, int((week-1)*7+(dayOfWeek-1)))
}

// isoYear returns the ISO-8601 week-numbering year of a date.
func isoYear(t time.Time) int64 {
	// The ISO year of a date is its calendar year unless the date is in the
	// first/last few days of January/December.
	_, isoWeek := t.ISOWeek()
	if t.Month() == 1 && isoWeek > 50 {
		return int64(t.Year() - 1)
	}
	if t.Month() == 12 && isoWeek == 1 {
		return int64(t.Year() + 1)
	}
	return int64(t.Year())
}

// dateFromComponents builds a date from a map plus a base date, applying
// year/month/day/week/dayOfWeek overrides.
func dateFromComponents(m map[string]any, base time.Time) DateValue {
	y := int64(base.Year())
	if v, ok := intVal(m["year"]); ok {
		y = v
	}
	if v, ok := mapInt(m, "week"); ok {
		week := v
		dow, hasDow := mapInt(m, "dayOfWeek")
		if !hasDow {
			// Relative construction keeps the base date's day-of-week.
			dow = int64((int(base.Weekday())+6)%7 + 1)
		}
		if dow < 1 || dow > 7 {
			dow = 1
		}
		// A week date is relative to the base date's ISO week-numbering year.
		wy := isoYear(base)
		if _, overridden := mapInt(m, "year"); overridden {
			wy = y
		}
		return DateValue{t: isoWeekDate(wy, week, dow)}
	}
	// ordinalDay overrides the day-of-year.
	if od, ok := mapInt(m, "ordinalDay"); ok {
		start := time.Date(int(y), 1, 1, 0, 0, 0, 0, time.UTC)
		return DateValue{t: start.AddDate(0, 0, int(od)-1)}
	}
	// quarter + dayOfQuarter (defaults to the base date's day-of-quarter).
	if q, ok := mapInt(m, "quarter"); ok {
		doq, hasDoq := mapInt(m, "dayOfQuarter")
		if !hasDoq {
			baseQ := (int(base.Month())-1)/3 + 1
			baseStart := time.Date(base.Year(), time.Month((baseQ-1)*3+1), 1, 0, 0, 0, 0, time.UTC)
			doq = int64(base.Sub(baseStart).Hours()/24) + 1
		}
		if doq < 1 {
			doq = 1
		}
		start := time.Date(int(y), time.Month((int(q)-1)*3+1), 1, 0, 0, 0, 0, time.UTC)
		return DateValue{t: start.AddDate(0, 0, int(doq)-1)}
	}
	mo := time.Month(base.Month())
	if v, ok := intVal(m["month"]); ok {
		mo = time.Month(v)
	}
	day := int64(base.Day())
	if v, ok := intVal(m["day"]); ok {
		day = v
	}
	return DateValue{t: time.Date(int(y), mo, int(day), 0, 0, 0, 0, time.UTC)}
}

func intVal(v any) (int64, bool) {
	switch t := v.(type) {
	case int64:
		return t, true
	case float64:
		return int64(t), true
	}
	return 0, false
}

// mapInt reads a component key case-insensitively (dayOfWeek vs dayofweek).
func mapInt(m map[string]any, key string) (int64, bool) {
	if v, ok := m[key]; ok {
		return intVal(v)
	}
	if v, ok := m[strings.ToLower(key)]; ok {
		return intVal(v)
	}
	return 0, false
}

// RehydrateTemporal reconstructs a typed temporal value from its canonical string form (the output of TemporalString()),
// inverting the lossy codec round-trip that otherwise collapses stored temporals to plain strings. Disk backends use this so
// properties holding date/time/duration values retain their type for arithmetic, comparison, and component access. It reuses
// the same parsers the engine uses when it first reads these strings, guaranteeing byte-identical results to in-memory values.
func RehydrateTemporal(s string) (any, error) {
	if len(s) == 0 {
		return nil, fmt.Errorf("cypher: cannot rehydrate empty temporal")
	}
	// Duration: ISO 8601, always begins with 'P'.
	if s[0] == 'P' {
		return parseDuration(s)
	}
	if strings.ContainsRune(s, 'T') {
		// Datetime family: zoned when a zone follows the clock, otherwise local.
		if hasTemporalZone(s) {
			t, err := parseDateTimeString(s)
			if err != nil {
				return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
			}
			return DateTimeValue{t}, nil
		}
		l, err := parseLocalDateTime(s)
		if err != nil {
			return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
		}
		return l, nil
	}
	if strings.ContainsRune(s, ':') {
		// Time family: zoned when a numeric offset (or bracketed zone) follows the clock.
		if hasTemporalZone(s) {
			t, ok := parseClockString(s, true)
			if !ok {
				return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
			}
			return TimeValue{t}, nil
		}
		t, ok := parseClockString(s, false)
		if !ok {
			return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
		}
		return LocalTimeValue{t}, nil
	}
	d, err := parseDate(s)
	if err != nil {
		return nil, fmt.Errorf("cypher: cannot rehydrate temporal %q", s)
	}
	return d, nil
}

// hasTemporalZone reports whether a date/time canonical string carries an explicit zone — a bracketed IANA name, a numeric offset
// (+HH[-MM[:SS]]), or a trailing 'Z'. For datetimes the marker must appear after the 'T' separator so dashes in the date part are
// ignored; for bare times there is no date part, so any such marker (or trailing Z) is an offset.
// init registers the engine's temporal rehydrator with the graph codec so that every persistence backend restores concrete
// temporal types when decoding stored values, keeping disk round-trips identical to in-memory values.
func init() {
	graph.TemporalDecoder = RehydrateTemporal
}

func hasTemporalZone(s string) bool {
	if strings.ContainsRune(s, '[') {
		return true
	}
	probe := s
	if i := strings.IndexByte(s, 'T'); i >= 0 {
		probe = s[i+1:] // ignore the date portion entirely
	}
	for i := 0; i < len(probe); i++ {
		switch c := probe[i]; c {
		case '+', '-':
			if i+2 < len(probe) && isDigitRune(rune(probe[i+1])) && isDigitRune(rune(probe[i+2])) {
				return true
			}
		case 'Z':
			if i == len(probe)-1 || !isDigitRune(rune(probe[i-1])) {
				return true
			}
		}
	}
	return false
}

func isDigitRune(r rune) bool { return r >= '0' && r <= '9' }
