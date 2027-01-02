package cypher

import (
	"cmp"
	"fmt"
	"reflect"
	"strings"
	"time"
)

const (
	avgSecsPerMonth = 2_629_746 // of a month in the Gregorian calendar, on average
	secsPerDay      = 86_400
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

// The graph package uses these methods to build ordered property postings
// without importing Cypher's temporal value definitions.
func (DateValue) IndexOrderFamily() int          { return 10 }
func (DateTimeValue) IndexOrderFamily() int      { return 11 }
func (LocalDateTimeValue) IndexOrderFamily() int { return 12 }
func (TimeValue) IndexOrderFamily() int          { return 13 }
func (LocalTimeValue) IndexOrderFamily() int     { return 14 }
func (v DateValue) CompareIndexOrderValue(other any) (int, bool) {
	return compareTemporalOrder(v, other)
}
func (v DateTimeValue) CompareIndexOrderValue(other any) (int, bool) {
	return compareTemporalOrder(v, other)
}
func (v LocalDateTimeValue) CompareIndexOrderValue(other any) (int, bool) {
	return compareTemporalOrder(v, other)
}
func (v TimeValue) CompareIndexOrderValue(other any) (int, bool) {
	return compareTemporalOrder(v, other)
}
func (v LocalTimeValue) CompareIndexOrderValue(other any) (int, bool) {
	return compareTemporalOrder(v, other)
}

// compareTemporalOrder orders two temporal values of the same type. Values with
// a time zone are ordered by instant, then by offset, then by zone name, where
// an offset without a name is first. They are equal only if all three are.
func compareTemporalOrder(left, right any) (int, bool) {
	if reflect.TypeOf(left) != reflect.TypeOf(right) {
		return 0, false
	}
	l, lok := comparableTime(left)
	r, rok := comparableTime(right)
	if !lok || !rok {
		return 0, false
	}
	_, leftOffset := l.Zone()
	_, rightOffset := r.Zone()
	return cmp.Or(
		l.Compare(r),
		cmp.Compare(leftOffset, rightOffset),
		cmp.Compare(ZoneName(l), ZoneName(r)),
	), true
}

// temporalPredicate compares two temporal values of the same type. Of other
// values, none is before or after another, and no two are the same.
func temporalPredicate(operator string, left, right any) any {
	if left == nil || right == nil {
		return nil
	}
	operator, negated := strings.CutPrefix(strings.TrimPrefix(operator, "IS "), "NOT ")
	order, comparable := compareTemporalOrder(left, right)
	result := false
	switch operator {
	case "SAME REPRESENTATION":
		result = comparable && order == 0
	default:
		if !comparable && operator != "SAME INSTANT" {
			return nil
		}
		l, _ := comparableTime(left)
		r, _ := comparableTime(right)
		switch operator {
		case "BEFORE":
			result = l.Before(r)
		case "AFTER":
			result = l.After(r)
		case "SAME INSTANT":
			result = comparable && l.Equal(r)
		}
	}
	return result != negated
}

// comparableTime returns only what belongs to the value. The stored time can
// have more: localdatetime(x) keeps the zone of x, and time(x) keeps its date.
func comparableTime(value any) (time.Time, bool) {
	switch value := value.(type) {
	case DateTimeValue:
		return value.t, true
	case DateValue:
		year, month, day := value.t.Date()
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC), true
	case LocalDateTimeValue:
		if value.t.Location() == time.UTC {
			return value.t, true
		}
		year, month, day := value.t.Date()
		return clockTime(value.t, year, month, day, time.UTC), true
	case LocalTimeValue:
		return clockTime(value.t, 1970, 1, 1, time.UTC), true
	case TimeValue:
		_, offset := value.t.Zone()
		return clockTime(value.t, 1970, 1, 1, time.FixedZone("", offset)), true
	}
	return time.Time{}, false
}

func clockTime(t time.Time, year int, month time.Month, day int, zone *time.Location) time.Time {
	return time.Date(year, month, day, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), zone)
}

// ZoneName returns the name of a named time zone, and "" for an offset.
func ZoneName(t time.Time) string {
	if t.Location() == time.UTC {
		return ""
	}
	return t.Location().String()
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

// SpatialCoordinates exposes immutable point components to graph indexes
// without making the graph package depend on Cypher value types.
func (p PointValue) SpatialCoordinates() (x, y, z float64, srid int64, hasZ bool) {
	return p.X, p.Y, p.Z, p.SRID, p.HasZ
}

// String renders a temporal value in its canonical (Neo4j) form.
func (d DateValue) String() string { return formatTemporalDate(d.t) }
func (d DateTimeValue) String() string {
	date := formatTemporalDate(d.t)
	_, off := d.t.Zone()
	rendered := date + "T" + formatClockTime(d.t) + formatOffset(off)
	// Append the IANA zone name when it is a named zone (loaded via
	// LoadLocation); fixed offsets and UTC have no bracket name.
	if name := ZoneName(d.t); name != "" {
		rendered += "[" + name + "]"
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
	date := formatTemporalDate(d.t)
	return date + "T" + formatClockTime(d.t)
}

func formatTemporalDate(value time.Time) string {
	year, month, day := value.Date()
	switch {
	case year < 0:
		return fmt.Sprintf("-%04d-%02d-%02d", -year, month, day)
	case year > 9999:
		return fmt.Sprintf("+%d-%02d-%02d", year, month, day)
	default:
		return value.Format("2006-01-02")
	}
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
