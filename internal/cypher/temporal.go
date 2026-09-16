package cypher

import (
	"fmt"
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
