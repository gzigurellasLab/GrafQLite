package cypher

import (
	"time"
)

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

func intVal(v any) (int64, bool) {
	switch t := v.(type) {
	case int64:
		return t, true
	case float64:
		return int64(t), true
	}
	return 0, false
}
