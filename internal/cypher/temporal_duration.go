package cypher

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

type durationUnit struct {
	name   string
	part   int
	factor int64
}

// durationUnits has the part of a duration that each unit belongs to, and how
// many of the unit of that part it has: months, days, seconds, nanoseconds.
var durationUnits = []durationUnit{
	{"years", 0, 12}, {"months", 0, 1},
	{"weeks", 1, 7}, {"days", 1, 1},
	{"hours", 2, 3600}, {"minutes", 2, 60}, {"seconds", 2, 1},
	{"milliseconds", 3, 1_000_000}, {"microseconds", 3, 1_000}, {"nanoseconds", 3, 1},
}

// durationFromUnits adds the amounts of the units. INTEGER amounts give an
// exact result. With a FLOAT amount, the fraction of a month or a day goes to
// the smaller parts.
func durationFromUnits(amounts map[string]any) (DurationValue, error) {
	exact, overflow := true, ""
	var whole [4]int64
	var approximate [4]float64
	add := func(part int, amount, factor int64) {
		product, first := multiplyIntegers(amount, factor)
		sum, second := addIntegers(whole[part], product)
		whole[part] = sum
		if overflow == "" && !(first && second) {
			overflow = amountsOfPart(amounts, part)
		}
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
		return durationApproximate("duration()", approximate[0], approximate[1], approximate[2], approximate[3])
	case overflow != "":
		return DurationValue{}, durationTextOverflow(overflow)
	}
	return checkedDuration(whole[0], whole[1], whole[2], whole[3])
}

// amountsOfPart lists the units of a part, such as weeks=1, days=0.
func amountsOfPart(amounts map[string]any, part int) string {
	var list []string
	for _, unit := range durationUnits {
		if unit.part == part {
			amount, _ := amounts[unit.name].(int64)
			list = append(list, fmt.Sprintf("%s=%d", unit.name, amount))
		}
	}
	return strings.Join(list, ", ")
}

// durationApproximate moves the fraction of each part to the next one, with
// the average length of a month. The operation is for the error.
func durationApproximate(operation string, months, days, seconds, nanos float64) (DurationValue, error) {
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
			return DurationValue{}, durationOverflow(operation, "Invalid value for duration, will cause overflow. Value was %s", formatFloat(value))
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
	invalid := unreadableTemporal("duration", s)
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
			whole, decimals, _ := strings.Cut(strings.Replace(text, ",", ".", 1), ".")
			fraction = whole != text
			if len(decimals) > 9 && durationUnits[i].name == "seconds" {
				return DurationValue{}, invalid
			}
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
	limits := map[string]int64{"months": 12, "days": 31, "hours": 24, "minutes": 60, "seconds": 60}
	for i, name := range durationLikeDate.SubexpNames() {
		if i < 2 || match[i] == "" {
			continue
		}
		number := decimalNumber(match[i][:2])
		if limit, ok := limits[name]; ok && number > limit {
			if name == "months" || name == "days" {
				return DurationValue{}, outOfRange(strings.TrimSuffix(name, "s"), 1, limit, number, "%s is out of range: %d", name, number)
			}
			return DurationValue{}, outOfRange(name, 0, limit, number, "%s out of range: %d", name, number)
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
	written := text
	if sign == "-" {
		if rest, negative := strings.CutPrefix(text, "-"); negative {
			text = rest
		} else {
			text = "-" + strings.TrimPrefix(text, "+")
		}
	}
	whole, fraction, hasFraction := strings.Cut(strings.Replace(text, ",", ".", 1), ".")
	if hasFraction && unit != "seconds" {
		amount, _ := strconv.ParseFloat(whole+"."+fraction, 64)
		amounts[unit] = amount // infinite if it is too large
		return nil
	}
	amount, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		written, _, _ = strings.Cut(strings.Replace(written, ",", ".", 1), ".")
		return durationTextOverflow(written)
	}
	amounts[unit] = amount
	if hasFraction {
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
	keys := make([]string, 0, len(m))
	for key, amount := range m {
		if amount != nil {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, missingTemporalUnit()
	}
	// The names ignore the case. For {Days: 2, days: 1}, days is the last one.
	slices.Sort(keys)
	amounts := map[string]any{}
	for _, key := range keys {
		known := slices.ContainsFunc(durationUnits, func(unit durationUnit) bool { return strings.EqualFold(unit.name, key) })
		if !known {
			return nil, &describedError{argumentError("Unknown field: %s", key), gqlstatus.New("22G0I", key)}
		}
	}
	for _, key := range keys {
		name := strings.ToLower(key)
		switch m[key].(type) {
		case int64, float64:
			amounts[name] = m[key]
		default:
			valueType := strings.ReplaceAll(valueTypeName(m[key]), " NOT NULL", "")
			return nil, describeError(typeError("Cannot assign %s of a %s.", name, valueType), "22G08", "22N40", name, valueType)
		}
	}
	return durationFromUnits(amounts)
}
