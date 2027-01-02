package cypher

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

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

func temporalPatternFieldName(field byte) string {
	if field == 'W' {
		return "week-of-month"
	}
	return "day-of-week-in-month"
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

// time.LoadLocation("UTC") returns the same singleton as an unzoned UTC
// instant. Keep an explicitly parsed VV zone distinguishable so Neo4j-style
// rendering can retain the named zone ([UTC]) instead of collapsing it to Z.
func loadTemporalPatternLocation(name string) (*time.Location, error) {
	if name == "UTC" {
		return time.FixedZone("UTC", 0), nil
	}
	if zone, known := loadedZones.Load(name); known {
		return zone.(*time.Location), nil
	}
	zone, err := time.LoadLocation(name) // which reads a file
	if err == nil && zoneNames[strings.ToLower(name)] == name {
		loadedZones.Store(name, zone)
	}
	return zone, err
}

var loadedZones sync.Map // from the name of a time zone to its *time.Location
