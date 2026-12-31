package cypher

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const durationPatternNumber = `([+-]?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+))`
const maxDurationPatternLength = 4096

// durationPatternFraction are the digits of a second after the point.
const durationPatternFraction = `([+-]?[0-9]+)`

func parseDurationWithPattern(input, pattern string) (DurationValue, error) {
	mismatch := syntaxError(&patternError{input, pattern, "DURATION"})
	matcher, fields, err := compileDurationPattern(pattern)
	if err != nil {
		return DurationValue{}, mismatch
	}
	parts := matcher.FindStringSubmatch(input)
	if parts == nil {
		return DurationValue{}, mismatch
	}
	if value, exact, err := parseIntegralDurationPattern(fields, parts[1:]); exact || err != nil {
		return value, err
	}
	var months, days, seconds, nanos float64
	for index, field := range fields {
		value, err := strconv.ParseFloat(parts[index+1], 64)
		if err != nil {
			return DurationValue{}, durationTextOverflow(parts[index+1])
		}
		switch field {
		case 'y', 'Y', 'u':
			months += value * 12
		case 'q', 'Q':
			months += value * 3
		case 'M', 'L':
			months += value
		case 'w', 'W':
			days += value * 7
		case 'd', 'D':
			days += value
		case 'h', 'H', 'k', 'K':
			seconds += value * 3600
		case 'm':
			seconds += value * 60
		case 's':
			seconds += value
		case 'n', 'S':
			fraction, _ := strconv.ParseFloat(fractionNanoseconds(parts[index+1]), 64)
			nanos += fraction
		case 'N':
			nanos += value
		case 'A':
			nanos += value * 1_000_000
		}
	}
	return durationApproximate("duration()", months, days, seconds, nanos)
}

// parseIntegralDurationPattern keeps whole-valued duration components exact.
// Converting through float64 loses low bits above 2^53 even though Neo4j's
// duration fields are signed 64-bit integers.
func parseIntegralDurationPattern(fields []byte, values []string) (DurationValue, bool, error) {
	months, days, seconds, nanos := new(big.Int), new(big.Int), new(big.Int), new(big.Int)
	for index, field := range fields {
		text := values[index]
		if field == 'n' || field == 'S' {
			text = fractionNanoseconds(text)
		}
		value, ok := new(big.Rat).SetString(text)
		if !ok {
			return DurationValue{}, false, durationTextOverflow(text)
		}
		if !value.IsInt() {
			return DurationValue{}, false, nil
		}
		component := new(big.Int).Set(value.Num())
		var target *big.Int
		switch field {
		case 'y', 'Y', 'u':
			target = months
			component.Mul(component, big.NewInt(12))
		case 'q', 'Q':
			target = months
			component.Mul(component, big.NewInt(3))
		case 'M', 'L':
			target = months
		case 'w', 'W':
			target = days
			component.Mul(component, big.NewInt(7))
		case 'd', 'D':
			target = days
		case 'h', 'H', 'k', 'K':
			target = seconds
			component.Mul(component, big.NewInt(3600))
		case 'm':
			target = seconds
			component.Mul(component, big.NewInt(60))
		case 's':
			target = seconds
		case 'N', 'n', 'S':
			target = nanos
		case 'A':
			target = nanos
			component.Mul(component, big.NewInt(1_000_000))
		default:
			return DurationValue{}, false, nil
		}
		target.Add(target, component)
	}
	duration, err := durationFromBigParts(months, days, seconds, nanos)
	return duration, true, err
}

// durationFromBigParts returns an error if a part of the duration, or its
// approximate length in seconds, does not fit an INTEGER.
func durationFromBigParts(months, days, seconds, nanos *big.Int) (DurationValue, error) {
	secondsPerNano := big.NewInt(1_000_000_000)
	nanoSeconds, nanoRemainder := new(big.Int), new(big.Int)
	nanoSeconds.QuoRem(nanos, secondsPerNano, nanoRemainder)
	seconds.Add(seconds, nanoSeconds)
	for _, value := range []*big.Int{months, days, seconds, nanoRemainder} {
		if !value.IsInt64() {
			return DurationValue{}, durationOverflowError(months, days, seconds, nanoRemainder)
		}
	}
	// Neo4j rejects durations whose approximate second count overflows even
	// when each stored component independently fits in an int64.
	approximateSeconds := new(big.Int).Mul(months, big.NewInt(2_629_746))
	approximateSeconds.Add(approximateSeconds, new(big.Int).Mul(days, big.NewInt(86_400)))
	approximateSeconds.Add(approximateSeconds, seconds)
	if !approximateSeconds.IsInt64() {
		return DurationValue{}, durationOverflowError(months, days, seconds, nanoRemainder)
	}
	return DurationValue{
		Months: months.Int64(), Days: days.Int64(), Seconds: seconds.Int64(), Nanos: nanoRemainder.Int64(),
	}, nil
}

func durationOverflow(operation, format string, args ...any) error {
	return describeError(argumentError(format, args...), "22015", "22N28", operation)
}

func durationTextOverflow(text string) error {
	return durationOverflow("duration()", "Invalid value for duration, will cause overflow. Value was %s", text)
}

// fractionNanoseconds turns the digits after the point of a second into
// nanoseconds.
func fractionNanoseconds(digits string) string {
	missing := 9 - len(strings.TrimLeft(digits, "+-"))
	return digits + strings.Repeat("0", max(0, missing))
}

func durationOverflowError(months, days, seconds, nanos *big.Int) error {
	return durationOverflow("duration()", "Invalid value for duration, will cause overflow. Value was months=%s, days=%s, seconds=%s, nanos=%s", months, days, seconds, nanos)
}

// durationPatternUnit returns all letters with the unit of letter, or an empty
// text if letter has no unit.
func durationPatternUnit(letter byte) string {
	for _, unit := range []string{"yYu", "qQ", "ML", "wW", "dD", "hHkK", "m", "s", "nS", "N", "A"} {
		if strings.IndexByte(unit, letter) >= 0 {
			return unit
		}
	}
	return ""
}

// compileDurationPattern returns an expression with a group for each field, and
// the letters of the fields.
func compileDurationPattern(pattern string) (*regexp.Regexp, []byte, error) {
	if len(pattern) > maxDurationPatternLength {
		return nil, nil, fmt.Errorf("cypher: duration pattern exceeds %d bytes", maxDurationPatternLength)
	}
	var expression strings.Builder
	fields := make([]byte, 0, len(pattern)/2)
	expression.WriteByte('^')
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' {
			if index+1 < len(pattern) && pattern[index+1] == '\'' {
				expression.WriteByte('\'')
				if index == 0 {
					// Neo4j does not need the quote at the start.
					expression.WriteByte('?')
				}
				index += 2
				continue
			}
			index++
			var literal strings.Builder
			closed := false
			for index < len(pattern) {
				if pattern[index] == '\'' {
					if index+1 < len(pattern) && pattern[index+1] == '\'' {
						literal.WriteByte('\'')
						index += 2
						continue
					}
					index++
					closed = true
					break
				}
				literal.WriteByte(pattern[index])
				index++
			}
			if !closed {
				return nil, nil, fmt.Errorf("cypher: duration pattern has an unterminated quoted literal")
			}
			if literal.Len() > 0 {
				// Neo4j's duration parser treats quoted pieces as component
				// separators, not as text that must match byte-for-byte (for
				// example, h 'minutes' can still read "1 hour").
				expression.WriteString(`[^0-9+-]+?`)
			}
			continue
		}
		unit := durationPatternUnit(char)
		if unit == "" {
			_, size := utf8.DecodeRuneInString(pattern[index:])
			expression.WriteString(regexp.QuoteMeta(pattern[index : index+size]))
			index += size
			continue
		}
		// All letters of a unit, such as dD, are one field.
		for index < len(pattern) && strings.IndexByte(unit, pattern[index]) >= 0 {
			index++
		}
		fields = append(fields, char)
		if char == 'S' || char == 'n' {
			expression.WriteString(durationPatternFraction)
		} else {
			expression.WriteString(durationPatternNumber)
		}
	}
	// Neo4j ignores one more character at the end.
	if len(fields) == 0 {
		expression.WriteString(`(?s:.?)$`)
	} else {
		expression.WriteString(`(?s:[^0-9]?)$`)
	}
	// All variable literal text has been escaped and each field expands to the
	// fixed numeric fragment above, so the generated expression is valid.
	return regexp.MustCompile(expression.String()), fields, nil
}
