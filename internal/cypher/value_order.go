package cypher

import (
	"cmp"
	"maps"
	"math"
	"slices"
)

// averageMonthSeconds is the length of a month that Neo4j uses to order
// durations: a year of 365.2425 days divided by twelve.
const averageMonthSeconds = 2_629_746

// compareDurations orders by average length, then by months and days, so that
// PT24H comes before P1D.
func compareDurations(a, b DurationValue) int {
	aSeconds, aNanos := averageDuration(a)
	bSeconds, bNanos := averageDuration(b)
	return cmp.Or(
		cmp.Compare(aSeconds, bSeconds),
		cmp.Compare(aNanos, bNanos),
		cmp.Compare(a.Months, b.Months),
		cmp.Compare(a.Days, b.Days),
	)
}

// averageDuration returns the average length in seconds, and nanoseconds from
// 0 to 999,999,999.
func averageDuration(d DurationValue) (seconds, nanos int64) {
	const nanosPerSecond = 1_000_000_000
	seconds = d.Months*averageMonthSeconds + d.Days*24*60*60 + d.Seconds + d.Nanos/nanosPerSecond
	if nanos = d.Nanos % nanosPerSecond; nanos < 0 {
		return seconds - 1, nanos + nanosPerSecond
	}
	return seconds, nanos
}

// comparePoints orders by the SRID of the reference system, then by x, y and z.
func comparePoints(a, b PointValue) int {
	return cmp.Or(
		cmp.Compare(a.SRID, b.SRID),
		compareCoordinates(a.X, b.X),
		compareCoordinates(a.Y, b.Y),
		compareCoordinates(a.Z, b.Z),
	)
}

// compareCoordinates puts -0.0 before 0.0.
func compareCoordinates(a, b float64) int {
	if a == 0 && b == 0 {
		return cmp.Compare(math.Copysign(1, a), math.Copysign(1, b))
	}
	return cmp.Compare(a, b)
}

// compareMaps orders by size, then by all keys, then by values in the order of
// the keys. It stops at the first pair of values that compareValues reports as
// different or, with false, as not comparable.
func compareMaps(a, b map[string]any, compareValues func(a, b any) (int, bool)) (int, bool) {
	keys, otherKeys := slices.Sorted(maps.Keys(a)), slices.Sorted(maps.Keys(b))
	if order := cmp.Or(cmp.Compare(len(keys), len(otherKeys)), slices.Compare(keys, otherKeys)); order != 0 {
		return order, true
	}
	for _, key := range keys {
		if order, ok := compareValues(a[key], b[key]); order != 0 || !ok {
			return order, ok
		}
	}
	return 0, true
}
