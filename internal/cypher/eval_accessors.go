package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"time"
)

func clampIndex(i, n int) int {
	if i < 0 {
		i += n
	}
	if i < 0 {
		return 0
	}
	if i > n {
		return n
	}
	return i
}

func indexValue(target, idx any) (any, error) {
	if target == nil || idx == nil {
		return nil, nil
	}
	switch t := target.(type) {
	case []any:
		i, ok := toInt64(idx)
		if !ok {
			return nil, fmt.Errorf("cypher: index must be an integer when indexing a list")
		}
		n := int(i)
		if n < 0 {
			n += len(t)
		}
		if n < 0 || n >= len(t) {
			return nil, nil
		}
		return t[n], nil
	case map[string]any:
		key, ok := idx.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: map key must be a string")
		}
		return t[key], nil
	case *graph.Node, *graph.Relationship:
		// Dynamic property access: n['name'] looks up the named property. A missing
		// property yields null (Neo4j behavior); a non-string key is an error.
		key, ok := idx.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: cannot index a value of type %s", describe(target))
		}
		v, _ := propLookup(t, key)
		return v, nil
	case string:
		// Cypher does not allow element access on strings (Neo4j: "expected
		// List<T> but was String"); only lists and maps are indexable.
		return nil, fmt.Errorf("cypher: expected List<T> but was String")
	default:
		return nil, fmt.Errorf("cypher: cannot index a value of type %s", describe(target))
	}
}

// isDeletedEntity reports whether el is a node or relationship that has been
// removed from the graph (access after deletion is an error in Neo4j).
func isDeletedEntity(el any) bool {
	switch v := el.(type) {
	case *graph.Node:
		return v.Deleted
	case *graph.Relationship:
		return v.Deleted
	}
	return false
}

func propValue(el any, key string) (any, error) {
	if el == nil {
		return nil, nil
	}
	switch el.(type) {
	case *graph.Node, *graph.Relationship, map[string]any,
		DateValue, LocalDateTimeValue, DateTimeValue, TimeValue, LocalTimeValue,
		DurationValue, PointValue:
		v, _ := propLookup(el, key)
		return v, nil
	default:
		return nil, fmt.Errorf("cypher: property access on %s is not supported", describe(el))
	}
}

func propertyVisible(ctx *EvalCtx, entity any, key string) (bool, error) {
	if ctx == nil || ctx.entityPropertyAccessFilter == nil {
		return true, nil
	}
	switch entity.(type) {
	case *graph.Node:
		return ctx.entityPropertyAccessFilter("NODE", entity, key, ctx.g)
	case *graph.Relationship:
		return ctx.entityPropertyAccessFilter("RELATIONSHIP", entity, key, ctx.g)
	default:
		return true, nil
	}
}

func visibleEntityProperties(ctx *EvalCtx, entity any) (map[string]any, error) {
	props, ok := graphEntityProperties(entity)
	if !ok {
		return nil, nil
	}
	visible := make(map[string]any, len(props))
	for key, value := range props {
		allowed, err := propertyVisible(ctx, entity, key)
		if err != nil {
			return nil, err
		}
		if allowed {
			visible[key] = cloneUserFunctionValue(value)
		}
	}
	return visible, nil
}

func graphEntityProperties(entity any) (map[string]any, bool) {
	switch value := entity.(type) {
	case *graph.Node:
		return value.Props, true
	case *graph.Relationship:
		return value.Props, true
	default:
		return nil, false
	}
}

func propLookup(el any, key string) (any, bool) {
	switch v := el.(type) {
	case *graph.Node:
		val, ok := v.Props[key]
		return val, ok
	case *graph.Relationship:
		val, ok := v.Props[key]
		return val, ok
	case map[string]any:
		val, ok := v[key]
		return val, ok
	default:
		return temporalAccessor(el, key)
	}
}

// temporalAccessor returns a component of a temporal/spatial value, e.g.
// date.year, datetime.hour, duration.days, point.x.
func temporalAccessor(el any, key string) (any, bool) {
	switch v := el.(type) {
	case DateValue:
		return dateComponent(v.t, key)
	case LocalDateTimeValue:
		return datetimeComponent(v.t, key)
	case DateTimeValue:
		return datetimeComponent(v.t, key)
	case TimeValue:
		return timeComponent(v.t, key)
	case LocalTimeValue:
		return timeComponent(v.t, key)
	case DurationValue:
		return durationComponent(v, key)
	case PointValue:
		switch key {
		case "x":
			return v.X, true
		case "y":
			return v.Y, true
		case "longitude":
			if v.SRID == 4326 || v.SRID == 4979 {
				return v.X, true
			}
		case "latitude":
			if v.SRID == 4326 || v.SRID == 4979 {
				return v.Y, true
			}
		case "z":
			if v.HasZ {
				return v.Z, true
			}
		case "height":
			if v.HasZ && (v.SRID == 4979) {
				return v.Z, true
			}
		case "crs":
			switch v.SRID {
			case 7203:
				return "cartesian", true
			case 9157:
				return "cartesian-3d", true
			case 4326:
				return "wgs-84", true
			case 4979:
				return "wgs-84-3d", true
			}
		case "srid":
			return v.SRID, true
		}
	}
	return nil, false
}

func dateComponent(t time.Time, key string) (any, bool) {
	switch key {
	case "year":
		return int64(t.Year()), true
	case "quarter":
		return int64((int(t.Month())-1)/3 + 1), true
	case "month":
		return int64(t.Month()), true
	case "week":
		_, w := t.ISOWeek()
		return int64(w), true
	case "weekYear":
		y, _ := t.ISOWeek()
		return int64(y), true
	case "day":
		return int64(t.Day()), true
	case "ordinalDay":
		return int64(t.YearDay()), true
	case "weekDay", "dayOfWeek", "dayofweek":
		return int64(neo4jWeekDay(t)), true
	case "dayOfQuarter":
		qStart := time.Date(t.Year(), time.Month(((int(t.Month())-1)/3)*3+1), 1, 0, 0, 0, 0, t.Location())
		return int64(t.YearDay() - qStart.YearDay() + 1), true
	}
	return nil, false
}

func datetimeComponent(t time.Time, key string) (any, bool) {
	if v, ok := dateComponent(t, key); ok {
		return v, true
	}
	return timeComponent(t, key)
}

func timeComponent(t time.Time, key string) (any, bool) {
	switch key {
	case "hour":
		return int64(t.Hour()), true
	case "minute":
		return int64(t.Minute()), true
	case "second":
		return int64(t.Second()), true
	case "millisecond":
		return int64(t.Nanosecond() / 1e6), true
	case "microsecond":
		return int64(t.Nanosecond() / 1e3), true
	case "nanosecond":
		return int64(t.Nanosecond()), true
	case "timezone":
		// Named IANA zone -> its id; otherwise the fixed offset ("Z" for zero).
		if loc := t.Location(); loc != nil && loc != time.UTC {
			if id := loc.String(); id != "" && id != "Local" {
				return id, true
			}
		}
		_, off := t.Zone()
		if off == 0 {
			return "Z", true
		}
		sign := "+"
		if off < 0 {
			sign = "-"
			off = -off
		}
		return fmt.Sprintf("%s%02d:%02d", sign, off/3600, (off%3600)/60), true
	case "offset":
		_, off := t.Zone()
		if off == 0 {
			return "+00:00", true
		}
		sign := "+"
		if off < 0 {
			sign = "-"
			off = -off
		}
		return fmt.Sprintf("%s%02d:%02d", sign, off/3600, (off%3600)/60), true
	case "offsetminutes", "offsetMinutes":
		_, off := t.Zone()
		return int64(off / 60), true
	case "offsetseconds", "offsetSeconds":
		_, off := t.Zone()
		return int64(off), true
	case "epochseconds", "epochSeconds":
		return t.Unix(), true
	case "epochmillis", "epochMillis":
		return t.UnixNano() / 1e6, true
	}
	return nil, false
}

func durationComponent(d DurationValue, key string) (any, bool) {
	// Neo4j durations keep three independent buckets: months, days and a
	// sub-day time bucket. The plain accessors are cumulative totals within
	// their bucket; the "...Of..." accessors are the residual within the next
	// larger unit.
	switch key {
	case "years":
		return d.Months / 12, true
	case "quarters":
		return d.Months / 3, true
	case "months":
		return d.Months, true
	case "weeks":
		return d.Days / 7, true
	case "days":
		return d.Days, true
	case "hours":
		return d.Seconds / 3600, true
	case "minutes":
		return d.Seconds / 60, true
	case "seconds":
		return d.Seconds, true
	case "milliseconds":
		return d.Seconds*1000 + d.Nanos/1e6, true
	case "microseconds":
		return d.Seconds*1e6 + d.Nanos/1e3, true
	case "nanoseconds":
		return d.Seconds*1e9 + d.Nanos, true
	case "quartersofyear", "quartersOfYear":
		return (d.Months % 12) / 3, true
	case "monthsofquarter", "monthsOfQuarter":
		return (d.Months % 12) % 3, true
	case "monthsofyear", "monthsOfYear":
		return d.Months % 12, true
	case "daysofweek", "daysOfWeek":
		return d.Days % 7, true
	case "minutesofhour", "minutesOfHour":
		return (d.Seconds / 60) % 60, true
	case "secondsofminute", "secondsOfMinute":
		return d.Seconds % 60, true
	case "millisecondsofsecond", "millisecondsOfSecond":
		return d.Nanos / 1e6, true
	case "microsecondsofsecond", "microsecondsOfSecond":
		return d.Nanos / 1e3, true
	case "nanosecondsofsecond", "nanosecondsOfSecond":
		return d.Nanos, true
	}
	return nil, false
}

// neo4jWeekDay maps a Go weekday to Neo4j's: Monday=1 ... Sunday=7.
func neo4jWeekDay(t time.Time) int {
	d := int(t.Weekday()) // 0=Sunday
	if d == 0 {
		return 7
	}
	return d
}
