package cypher

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

const durationPatternNumber = `([+-]?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+))`
const maxDurationPatternLength = 4096

type durationPatternField struct {
	kind  byte
	width int
}

func parseDurationWithPattern(input, pattern string) (DurationValue, error) {
	matcher, fields, err := compileDurationPattern(pattern)
	if err != nil {
		return DurationValue{}, err
	}
	parts := matcher.FindStringSubmatch(input)
	if parts == nil {
		return DurationValue{}, fmt.Errorf("cypher: duration pattern %q does not match input %q", pattern, input)
	}
	if value, exact, err := parseIntegralDurationPattern(fields, parts[1:]); exact || err != nil {
		return value, err
	}
	var months, days, seconds, nanos float64
	for index, field := range fields {
		value, err := strconv.ParseFloat(parts[index+1], 64)
		if err != nil {
			return DurationValue{}, fmt.Errorf("cypher: duration pattern field %q is outside the supported range", string(field.kind))
		}
		switch field.kind {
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
			seconds += value / math.Pow10(field.width)
		case 'N':
			nanos += value
		case 'A':
			nanos += value * 1_000_000
		}
	}
	return durationApproximate(months, days, seconds, nanos)
}

// parseIntegralDurationPattern keeps whole-valued duration components exact.
// Converting through float64 loses low bits above 2^53 even though Neo4j's
// duration fields are signed 64-bit integers.
func parseIntegralDurationPattern(fields []durationPatternField, values []string) (DurationValue, bool, error) {
	months, days, seconds, nanos := new(big.Int), new(big.Int), new(big.Int), new(big.Int)
	for index, field := range fields {
		if field.kind == 'n' || field.kind == 'S' {
			// These fields are fractional seconds; retain the established decimal
			// conversion path until their exact rounding contract is modeled.
			return DurationValue{}, false, nil
		}
		value, ok := new(big.Rat).SetString(values[index])
		if !ok {
			return DurationValue{}, false, fmt.Errorf("cypher: duration pattern field %q is outside the supported range", string(field.kind))
		}
		if !value.IsInt() {
			return DurationValue{}, false, nil
		}
		component := new(big.Int).Set(value.Num())
		var target *big.Int
		switch field.kind {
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
		case 'N':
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

func durationOverflowError(months, days, seconds, nanos *big.Int) error {
	return argumentError("Invalid value for duration, will cause overflow. Value was months=%s, days=%s, seconds=%s, nanos=%s", months, days, seconds, nanos)
}

func compileDurationPattern(pattern string) (*regexp.Regexp, []durationPatternField, error) {
	if pattern == "" {
		return nil, nil, fmt.Errorf("cypher: duration pattern must not be empty")
	}
	if len(pattern) > maxDurationPatternLength {
		return nil, nil, fmt.Errorf("cypher: duration pattern exceeds %d bytes", maxDurationPatternLength)
	}
	var expression strings.Builder
	fields := make([]durationPatternField, 0, len(pattern)/2)
	expression.WriteByte('^')
	for index := 0; index < len(pattern); {
		char := pattern[index]
		if char == '\'' {
			if index+1 < len(pattern) && pattern[index+1] == '\'' {
				expression.WriteString(regexp.QuoteMeta("'"))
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
		if !isASCIIAlpha(char) {
			expression.WriteString(regexp.QuoteMeta(string(char)))
			index++
			continue
		}
		if !strings.ContainsRune("yYuqQMLwWdDhHkKmsSnNA", rune(char)) {
			return nil, nil, fmt.Errorf("cypher: unsupported duration pattern field %q", string(char))
		}
		width := 1
		for index+1 < len(pattern) && pattern[index+1] == char {
			width++
			index++
		}
		fields = append(fields, durationPatternField{kind: char, width: width})
		expression.WriteString(durationPatternNumber)
		index++
	}
	if len(fields) == 0 {
		return nil, nil, fmt.Errorf("cypher: duration pattern must contain a duration field")
	}
	expression.WriteByte('$')
	// All variable literal text has been escaped and each field expands to the
	// fixed numeric fragment above, so the generated expression is valid.
	return regexp.MustCompile(expression.String()), fields, nil
}
