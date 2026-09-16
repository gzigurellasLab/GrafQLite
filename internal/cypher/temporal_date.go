package cypher

import (
	"fmt"
	"strings"
	"time"
)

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
