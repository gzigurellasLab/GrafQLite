package cypher

import (
	"math"
	"time"
)

// temporalField is a field that a letter of a pattern stands for.
type temporalField int

const (
	_ temporalField = iota
	fieldYearOfEra
	fieldYear
	fieldEra
	fieldQuarter
	fieldMonth
	fieldDay
	fieldDayOfYear
	fieldModifiedJulianDay
	fieldWeekYear
	fieldWeekOfYear
	fieldWeekOfMonth
	fieldAlignedWeek // of the month; its first week starts on the first day
	fieldDayOfWeek   // Monday is 1
	fieldLocalDayOfWeek
	fieldHalfDay
	fieldDayPeriod
	fieldHour
	fieldClockHour // 1 to 24
	fieldHourOfHalfDay
	fieldClockHourOfHalfDay // 1 to 12
	fieldMinute
	fieldSecond
	fieldNanosecond
	fieldMillisecondOfDay
	fieldNanosecondOfDay
)

// temporalFieldRanges are the values that a field can have. Year numbers have
// the range of a DATE.
var temporalFieldRanges = map[temporalField][2]int64{
	fieldYearOfEra: {1, maxTemporalYear}, fieldYear: {-maxTemporalYear, maxTemporalYear}, fieldWeekYear: {-maxTemporalYear, maxTemporalYear},
	fieldQuarter: {1, 4}, fieldMonth: {1, 12}, fieldDay: {1, 31}, fieldDayOfYear: {1, 366},
	fieldModifiedJulianDay: {-400_000_000_000, 400_000_000_000},
	fieldWeekOfYear:        {1, 54}, fieldWeekOfMonth: {0, 6}, fieldAlignedWeek: {1, 5}, fieldDayOfWeek: {1, 7}, fieldLocalDayOfWeek: {1, 7},
	fieldHour: {0, 24}, fieldClockHour: {0, 24}, fieldHourOfHalfDay: {0, 11}, fieldClockHourOfHalfDay: {0, 12},
	fieldMinute: {0, 59}, fieldSecond: {0, 59}, fieldNanosecond: {0, 999_999_999},
	fieldMillisecondOfDay: {0, 86_400_000 - 1}, fieldNanosecondOfDay: {0, 86_400_000_000_000 - 1},
}

// temporalFieldValues are the values that a text gives.
type temporalFieldValues struct {
	numbers map[temporalField]int64
	offset  *int
	zone    *time.Location
}

// temporalMoment is what the fields say. A date is midnight in UTC, and the
// time of day counts the nanoseconds from midnight.
type temporalMoment struct {
	date    time.Time
	hasDate bool
	time    int64
	hasTime bool
	offset  *int
	zone    *time.Location
}

// set stores a value. It returns false if the field has another one.
func (values *temporalFieldValues) set(field temporalField, value int64) bool {
	if before, found := values.numbers[field]; found && before != value {
		return false
	}
	values.numbers[field] = value
	return true
}

func (values *temporalFieldValues) setOffset(offset, next int) int {
	if values.offset != nil && *values.offset != offset || offset < -maxOffset || offset > maxOffset {
		return -1
	}
	values.offset = &offset
	return next
}

func (values *temporalFieldValues) setZone(zone *time.Location, next int) int {
	if values.zone != nil && values.zone.String() != zone.String() {
		return -1
	}
	values.zone = zone
	return next
}

// take removes a field and returns its value.
func (values *temporalFieldValues) take(field temporalField) int64 {
	value := values.numbers[field]
	delete(values.numbers, field)
	return value
}

func (values *temporalFieldValues) has(fields ...temporalField) bool {
	for _, field := range fields {
		if _, found := values.numbers[field]; !found {
			return false
		}
	}
	return true
}

// resolve calculates the date and the time. The fields that they do not need
// must agree with them.
func (values *temporalFieldValues) resolve() (temporalMoment, error) {
	moment := temporalMoment{offset: values.offset, zone: values.zone}
	if !values.simplify() || !values.resolveDate(&moment) || !values.resolveTime(&moment) || !values.agree(moment) {
		return temporalMoment{}, errTemporalPattern
	}
	if moment.time == nanosecondsPerDay {
		moment.time = 0
		if moment.hasDate {
			moment.date = moment.date.AddDate(0, 0, 1)
		}
	}
	return moment, nil
}

const (
	nanosecondsPerDay = int64(24 * time.Hour)
	maxOffset         = 18 * 3600
)

// simplify replaces fields by others that say the same.
func (values *temporalFieldValues) simplify() bool {
	for field, value := range values.numbers {
		if limits, found := temporalFieldRanges[field]; found && (value < limits[0] || value > limits[1]) {
			return false
		}
	}
	same := true
	replace := func(field temporalField, value int64) { same = values.set(field, value) && same }
	if values.has(fieldLocalDayOfWeek) {
		replace(fieldDayOfWeek, (values.take(fieldLocalDayOfWeek)+5)%7+1)
	}
	if values.has(fieldYearOfEra) {
		year := values.take(fieldYearOfEra)
		if values.has(fieldEra) && values.take(fieldEra) == 0 {
			year = 1 - year
		}
		replace(fieldYear, year)
	}
	if values.has(fieldClockHour) {
		replace(fieldHour, values.take(fieldClockHour)%24)
	}
	if values.has(fieldClockHourOfHalfDay) {
		replace(fieldHourOfHalfDay, values.take(fieldClockHourOfHalfDay)%12)
	}
	if values.has(fieldHourOfHalfDay, fieldHalfDay) {
		replace(fieldHour, values.take(fieldHalfDay)*12+values.take(fieldHourOfHalfDay))
	}
	if values.has(fieldHourOfHalfDay, fieldDayPeriod) {
		hour := values.take(fieldHourOfHalfDay)
		if inDayPeriod(values.take(fieldDayPeriod), (hour+12)*60+values.numbers[fieldMinute]) {
			hour += 12
		}
		replace(fieldHour, hour)
	}
	nanoseconds := int64(-1)
	if values.has(fieldNanosecondOfDay) {
		nanoseconds = values.take(fieldNanosecondOfDay)
	}
	if values.has(fieldMillisecondOfDay) {
		milliseconds := values.take(fieldMillisecondOfDay)
		if nanoseconds < 0 {
			nanoseconds = milliseconds * 1e6
			if values.has(fieldNanosecond) { // the milliseconds say the first digits
				nanosecond := values.numbers[fieldNanosecond]
				same = same && nanosecond/1e6 == milliseconds%1000
				nanoseconds += nanosecond % 1e6
			}
		}
		same = same && nanoseconds/1e6 == milliseconds
	}
	if nanoseconds >= 0 {
		replace(fieldHour, nanoseconds/3600e9)
		replace(fieldMinute, nanoseconds/60e9%60)
		replace(fieldSecond, nanoseconds/1e9%60)
		replace(fieldNanosecond, nanoseconds%1e9)
	}
	return same
}

// resolveDate sets the date, if the fields have one.
func (values *temporalFieldValues) resolveDate(moment *temporalMoment) bool {
	day := func(year, month, day int64) time.Time {
		return time.Date(int(year), time.Month(month), int(day), 0, 0, 0, 0, time.UTC)
	}
	switch {
	case values.has(fieldModifiedJulianDay):
		moment.date = day(1858, 11, 17).AddDate(0, 0, int(values.take(fieldModifiedJulianDay)))
	case values.has(fieldYear, fieldMonth, fieldDay):
		year, month := values.take(fieldYear), values.take(fieldMonth)
		// The 30th of February is the last day of the month.
		moment.date = day(year, month, min(values.take(fieldDay), int64(daysInMonth(int(year), time.Month(month)))))
	case values.has(fieldYear, fieldDayOfYear):
		moment.date = day(values.numbers[fieldYear], 1, values.take(fieldDayOfYear))
	case values.has(fieldYear, fieldMonth, fieldWeekOfMonth, fieldDayOfWeek):
		first := day(values.take(fieldYear), values.take(fieldMonth), 1)
		moment.date = first.AddDate(0, 0, int((values.take(fieldWeekOfMonth)-1)*7+values.take(fieldDayOfWeek)%7)-int(first.Weekday()))
	case values.has(fieldYear, fieldMonth, fieldAlignedWeek, fieldDayOfWeek):
		start := day(values.take(fieldYear), values.take(fieldMonth), 1+7*(values.take(fieldAlignedWeek)-1))
		moment.date = start.AddDate(0, 0, (int(values.take(fieldDayOfWeek))-int(start.Weekday())+7)%7)
	case values.has(fieldWeekYear, fieldWeekOfYear, fieldDayOfWeek):
		date, err := temporalPatternWeekDate(int(values.take(fieldWeekYear)), int(values.take(fieldWeekOfYear)), int(values.take(fieldDayOfWeek))%7+1)
		if err != nil {
			return false
		}
		moment.date = date
	default:
		return true
	}
	moment.hasDate = true
	year := moment.date.Year()
	return year >= -maxTemporalYear && year <= maxTemporalYear
}

// resolveTime sets the time, if the fields have one.
func (values *temporalFieldValues) resolveTime(moment *temporalMoment) bool {
	clock := []temporalField{fieldHour, fieldMinute, fieldSecond, fieldNanosecond}
	hour, minute, second, nanosecond := values.has(fieldHour), values.has(fieldMinute), values.has(fieldSecond), values.has(fieldNanosecond)
	switch {
	case hour:
		if !minute && (second || nanosecond) || !second && nanosecond {
			return true
		}
		for index, field := range clock {
			moment.time += values.take(field) * []int64{3600e9, 60e9, 1e9, 1}[index]
		}
		if moment.time > nanosecondsPerDay {
			return false
		}
		if values.has(fieldDayPeriod) && !inDayPeriod(values.take(fieldDayPeriod), moment.time/60e9) {
			return false
		}
	case minute || second || nanosecond || values.has(fieldHourOfHalfDay):
		return true
	case values.has(fieldDayPeriod): // the middle of it
		period := dayPeriods[values.take(fieldDayPeriod)]
		moment.time = (period[0] + period[1]) / 2 * 60e9
	case values.has(fieldHalfDay):
		moment.time = (6 + 12*values.take(fieldHalfDay)) * 3600e9
	default:
		return true
	}
	moment.hasTime = true
	return true
}

func inDayPeriod(period, minute int64) bool {
	limits := dayPeriods[period]
	return minute >= limits[0] && (minute < limits[1] || limits[0] == limits[1] && minute == limits[0])
}

// agree reports whether the fields that are left say the same as the date and
// the time.
func (values *temporalFieldValues) agree(moment temporalMoment) bool {
	date := moment.date
	for field, value := range values.numbers {
		actual := int64(math.MinInt64)
		if moment.hasDate {
			switch field {
			case fieldYear:
				actual = int64(date.Year())
			case fieldEra:
				actual = 0
				if date.Year() > 0 {
					actual = 1
				}
			case fieldQuarter:
				actual = int64(date.Month()+2) / 3
			case fieldMonth:
				actual = int64(date.Month())
			case fieldDay:
				actual = int64(date.Day())
			case fieldDayOfYear:
				actual = int64(date.YearDay())
			case fieldDayOfWeek:
				actual = int64(date.Weekday()+6)%7 + 1
			case fieldWeekOfMonth:
				actual = int64(temporalPatternWeekOfMonth(date))
			case fieldAlignedWeek:
				actual = int64(temporalPatternDayOfWeekInMonth(date.Day()))
			case fieldWeekYear, fieldWeekOfYear:
				year, week := temporalPatternWeekYearAndNumber(date)
				actual = int64(week)
				if field == fieldWeekYear {
					actual = int64(year)
				}
			}
		}
		if moment.hasTime {
			hour := moment.time / 3600e9 % 24
			switch field {
			case fieldHalfDay:
				actual = hour / 12
			case fieldHourOfHalfDay:
				actual = hour % 12
			}
		}
		if actual != math.MinInt64 && actual != value {
			return false
		}
	}
	return true
}
