package cypher

import (
	"fmt"
	"math/big"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

const secondsPerDay = 86400

var (
	firstTemporalDay = time.Date(-maxTemporalYear, 1, 1, 0, 0, 0, 0, time.UTC).Unix() / secondsPerDay
	lastTemporalDay  = time.Date(maxTemporalYear, 12, 31, 0, 0, 0, 0, time.UTC).Unix() / secondsPerDay
)

// addToTemporal adds the months first, then the days, and then the seconds. A
// date ignores the part of a day, and a time ignores months and days.
func addToTemporal(value any, d DurationValue) (any, error) {
	switch v := value.(type) {
	case DateValue:
		t, err := addMonthsAndDays(v.t, d.Months, d.Days)
		if err == nil {
			t, err = addMonthsAndDays(t, 0, d.Seconds/secondsPerDay)
		}
		return DateValue{t: t}, err
	case LocalDateTimeValue:
		t, err := addDuration(v.t, d)
		return LocalDateTimeValue{t: t}, err
	case DateTimeValue:
		t, err := addDuration(v.t, d)
		return DateTimeValue{t: t}, err
	case TimeValue:
		return TimeValue{t: turnClock(v.t, d)}, nil
	case LocalTimeValue:
		return LocalTimeValue{t: turnClock(v.t, d)}, nil
	}
	return nil, typeError("cannot add a duration to %s", describe(value))
}

func addDuration(t time.Time, d DurationValue) (time.Time, error) {
	if d.Months != 0 || d.Days != 0 {
		moved, err := addMonthsAndDays(t, d.Months, d.Days)
		if err != nil {
			return time.Time{}, err
		}
		t = moved
	}
	// The days are checked alone, because all seconds of an INTEGER could be
	// too much for the clock.
	if _, err := temporalDay(floorDivInt64(t.Unix(), secondsPerDay)+d.Seconds/secondsPerDay, d.Seconds, "Seconds"); err != nil {
		return time.Time{}, err
	}
	result := time.Unix(t.Unix()+d.Seconds, int64(t.Nanosecond())+d.Nanos).In(t.Location())
	_, err := temporalDay(floorDivInt64(atUTC(result).Unix(), secondsPerDay), d.Seconds, "Seconds")
	return result, err
}

// addMonthsAndDays moves the date and keeps the clock. The last day of a month
// replaces a day that the month does not have.
func addMonthsAndDays(t time.Time, months, days int64) (time.Time, error) {
	year, month, day := t.Date()
	if months != 0 {
		moved := months
		months, years := int64(month)-1+months%12, int64(year)+months/12
		years += floorDivInt64(months, 12)
		if years < -maxTemporalYear || years > maxTemporalYear {
			return time.Time{}, &unreachableDate{
				fmt.Sprintf("Invalid value for Year (valid values -999999999 - 999999999): %d", years), moved, "Months"}
		}
		year, month = int(years), time.Month(floorMod(months, 12))+1
		day = min(day, daysInMonth(year, month))
	}
	first := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Unix() / secondsPerDay
	last := first + days
	if (days > 0 && last < first) || (days < 0 && last > first) {
		last = days
	}
	last, err := temporalDay(last, days, "Days")
	if err != nil {
		return time.Time{}, err
	}
	year, month, day = time.Unix(last*secondsPerDay, 0).UTC().Date()
	if ZoneName(t) == "" {
		return clockTime(t, year, month, day, t.Location()), nil
	}
	// The offset stays the same where the clock shows this time twice.
	local := clockTime(t, year, month, day, time.UTC)
	offset := zoneSeconds(t)
	if same := local.Add(-time.Duration(offset) * time.Second).In(t.Location()); zoneSeconds(same) == offset {
		return same, nil
	}
	return neo4jWallClockDate(year, month, day, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location()), nil
}

// unreachableDate is the error for an amount that moves a date too far.
type unreachableDate struct {
	message string
	amount  int64
	unit    string
}

func (e *unreachableDate) Error() string { return "cypher: " + e.message }

// explained returns the error of the operator + or - with the first value.
func (e *unreachableDate) explained(value any, operator string) error {
	amount := big.NewInt(e.amount)
	if operator == "-" {
		amount.Neg(amount)
	}
	sum := fmt.Sprintf("%v %s %v %s", value, operator, amount, e.unit)
	return &describedError{&ArithmeticError{e.message}, gqlstatus.New("22003", sum).Because("22N28", operator)}
}

// temporalDay checks the day that a date has after an amount of the unit.
func temporalDay(day, amount int64, unit string) (int64, error) {
	if day < firstTemporalDay || day > lastTemporalDay {
		return 0, &unreachableDate{
			fmt.Sprintf("Invalid value for EpochDay (valid values %d - %d): %d", firstTemporalDay, lastTemporalDay, day), amount, unit}
	}
	return day, nil
}

// turnClock adds the seconds, and starts again after midnight.
func turnClock(t time.Time, d DurationValue) time.Time {
	hour, minute, second := t.Clock()
	seconds := int64(hour*3600+minute*60+second) + d.Seconds%secondsPerDay
	nanos := int64(t.Nanosecond()) + d.Nanos
	seconds = floorMod(seconds+floorDivInt64(nanos, 1_000_000_000), secondsPerDay)
	year, month, day := t.Date()
	return time.Date(year, month, day, 0, 0, int(seconds), int(floorMod(nanos, 1_000_000_000)), t.Location())
}

func floorMod(a, b int64) int64 { return a - floorDivInt64(a, b)*b }
