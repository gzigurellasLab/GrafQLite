package cypher

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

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
	return n > 4 && i < len(s) && s[i] == '-'
}

// durationUnits has the part of a duration that each unit belongs to, and how
// many of the unit of that part it has: months, days, seconds, nanoseconds.
var durationUnits = []struct {
	name   string
	part   int
	factor int64
}{
	{"years", 0, 12}, {"months", 0, 1},
	{"weeks", 1, 7}, {"days", 1, 1},
	{"hours", 2, 3600}, {"minutes", 2, 60}, {"seconds", 2, 1},
	{"milliseconds", 3, 1_000_000}, {"microseconds", 3, 1_000}, {"nanoseconds", 3, 1},
}

// durationFromUnits adds the amounts of the units. INTEGER amounts give an
// exact result. With a FLOAT amount, the fraction of a month or a day goes to
// the smaller parts.
func durationFromUnits(amounts map[string]any) (DurationValue, error) {
	exact, fits := true, true
	var whole [4]int64
	var approximate [4]float64
	add := func(part int, amount, factor int64) {
		product, first := multiplyIntegers(amount, factor)
		sum, second := addIntegers(whole[part], product)
		whole[part], fits = sum, fits && first && second
	}
	for _, unit := range durationUnits {
		switch amount := amounts[unit.name].(type) {
		case int64:
			approximate[unit.part] += float64(amount) * float64(unit.factor)
			if unit.part == 3 {
				perSecond := 1_000_000_000 / unit.factor
				add(2, amount/perSecond, 1)
				add(3, amount%perSecond, unit.factor)
			} else {
				add(unit.part, amount, unit.factor)
			}
		case float64:
			approximate[unit.part] += amount * float64(unit.factor)
			exact = false
		}
	}
	switch {
	case !exact:
		return durationApproximate(approximate[0], approximate[1], approximate[2], approximate[3])
	case !fits:
		return DurationValue{}, argumentError("Invalid value for duration, will cause overflow.")
	}
	return checkedDuration(whole[0], whole[1], whole[2], whole[3])
}

// durationApproximate moves the fraction of each part to the next one, with
// the average length of a month.
func durationApproximate(months, days, seconds, nanos float64) (DurationValue, error) {
	const (
		nanosPerSecond   = 1e9
		nanosPerDay      = secsPerDay * nanosPerSecond
		avgNanosPerMonth = avgSecsPerMonth * nanosPerSecond
	)
	parts := [4]float64{months, days, seconds, nanos}
	var whole [4]int64
	for i := range parts {
		value := parts[i]
		if math.Abs(value) >= math.MaxInt64 {
			return DurationValue{}, errIntegerOverflow
		}
		// NaN gives zero in this part and in all smaller parts, like in Neo4j.
		if !math.IsNaN(value) {
			whole[i] = int64(value)
		}
		fraction := value - math.Trunc(value)
		switch i {
		case 0:
			parts[1] += avgNanosPerMonth * fraction / nanosPerDay
		case 1:
			parts[2] += nanosPerDay * fraction / nanosPerSecond
		case 2:
			parts[3] += nanosPerSecond * fraction
		}
	}
	return checkedDuration(whole[0], whole[1], whole[2], whole[3])
}

// checkedDuration rejects a duration whose approximate length in seconds does
// not fit an INTEGER, like Neo4j.
func checkedDuration(months, days, seconds, nanos int64) (DurationValue, error) {
	const safe = 1 << 40
	for _, part := range []int64{months, days, seconds, nanos} {
		if part < -safe || part > safe {
			return durationFromBigParts(big.NewInt(months), big.NewInt(days), big.NewInt(seconds), big.NewInt(nanos))
		}
	}
	duration := DurationValue{Months: months, Days: days, Seconds: seconds, Nanos: nanos}
	duration.normalize()
	return duration, nil
}

// normalize carries nanosecond overflow into seconds so Nanos stays within
// (-1e9, 1e9).
func (d *DurationValue) normalize() {
	d.Seconds += d.Nanos / 1e9
	d.Nanos = d.Nanos % 1e9
}

const durationNumber = `([+-]?\d+(?:[.,]\d+)?)`

var (
	durationWithUnits = regexp.MustCompile(`(?i)^([+-]?)P(?:` + durationNumber + `Y)?(?:` + durationNumber + `M)?(?:` +
		durationNumber + `W)?(?:` + durationNumber + `D)?(?:T(?:` + durationNumber + `H)?(?:` + durationNumber + `M)?(?:` +
		durationNumber + `S)?)?$`)
	durationLikeDate = regexp.MustCompile(`(?i)^(?P<sign>[+-]?)P` +
		`(?:(?P<years>\d{4})-(?P<months>\d{2})-(?P<days>\d{2})|(?P<years>\d{4})(?P<months>\d{2})(?P<days>\d{2}))?` +
		`(?:T(?P<hours>\d{2})(?::(?P<minutes>\d{2})(?::(?P<seconds>\d{2}(?:[.,]\d{1,9})?))?|` +
		`(?P<minutes>\d{2})(?:(?P<seconds>\d{2}(?:[.,]\d{1,9})?))?)?)?$`)
)

// parseDuration reads the forms P1Y2M3DT4H5M6.7S and P2012-02-02T14:37:21.
func parseDuration(s string) (DurationValue, error) {
	invalid := syntaxError(fmt.Errorf("cypher: Text cannot be parsed to a Duration: %q", s))
	last := s[max(len(s)-1, 0):]
	if last == "" || strings.ContainsAny(last, "PpTt") {
		return DurationValue{}, invalid
	}
	amounts := map[string]any{}
	if match := durationWithUnits.FindStringSubmatch(s); match != nil {
		fraction := false
		for i, text := range match[2:] {
			if text == "" {
				continue
			}
			// Only the last amount can have a fraction.
			if fraction {
				return DurationValue{}, invalid
			}
			fraction = strings.ContainsAny(text, ".,")
			if err := addDurationAmount(amounts, durationUnits[i].name, match[1], text); err != nil {
				return DurationValue{}, err
			}
		}
		return durationFromUnits(amounts)
	}
	match := durationLikeDate.FindStringSubmatch(s)
	if match == nil {
		return DurationValue{}, invalid
	}
	limits := map[string]float64{"months": 12, "days": 31, "hours": 24, "minutes": 60, "seconds": 60}
	for i, name := range durationLikeDate.SubexpNames() {
		if i < 2 || match[i] == "" {
			continue
		}
		number, _ := strconv.ParseFloat(strings.Replace(match[i], ",", ".", 1), 64)
		if limit, ok := limits[name]; ok && math.Trunc(number) > limit {
			return DurationValue{}, argumentError("%s is out of range: %s", name, match[i])
		}
		if err := addDurationAmount(amounts, name, match[1], match[i]); err != nil {
			return DurationValue{}, err
		}
	}
	return durationFromUnits(amounts)
}

// addDurationAmount reads the amount of a unit. The decimals of the seconds are
// nanoseconds, so that they are exact.
func addDurationAmount(amounts map[string]any, unit, sign, text string) error {
	if sign == "-" {
		if rest, negative := strings.CutPrefix(text, "-"); negative {
			text = rest
		} else {
			text = "-" + strings.TrimPrefix(text, "+")
		}
	}
	whole, fraction, hasFraction := strings.Cut(strings.Replace(text, ",", ".", 1), ".")
	if hasFraction && unit != "seconds" {
		amount, err := strconv.ParseFloat(whole+"."+fraction, 64)
		if err != nil {
			return errIntegerOverflow
		}
		amounts[unit] = amount
		return nil
	}
	amount, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return argumentError("Invalid value for duration, will cause overflow. Value was %s=%s", unit, whole)
	}
	amounts[unit] = amount
	if hasFraction {
		if len(fraction) > 9 {
			return syntaxError(fmt.Errorf("cypher: Text cannot be parsed to a Duration: %q has more than nine decimals", text))
		}
		nanos := decimalNumber((fraction + "00000000")[:9])
		if whole[0] == '-' {
			nanos = -nanos
		}
		amounts["nanoseconds"] = nanos
	}
	return nil
}

// durationFromMap returns the value of duration({days: 1}).
func durationFromMap(m map[string]any) (any, error) {
	if len(m) == 0 {
		return nil, argumentError("At least one temporal unit must be specified.")
	}
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	// The names ignore the case. For {Days: 2, days: 1}, days is the last one.
	slices.Sort(keys)
	amounts := map[string]any{}
	for _, key := range keys {
		name := strings.ToLower(key)
		known := false
		for _, unit := range durationUnits {
			known = known || unit.name == name
		}
		if !known {
			return nil, fmt.Errorf("cypher: Unknown field: %s", key)
		}
		switch m[key].(type) {
		case int64, float64:
			amounts[name] = m[key]
		default:
			return nil, typeError("%s must be a number value, but was %s", name, typeName(m[key]))
		}
	}
	return durationFromUnits(amounts)
}
