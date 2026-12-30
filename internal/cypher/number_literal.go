package cypher

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Digits can be grouped by single underscores. A decimal integer has no leading
// zeros.
var (
	decimalLiteral = regexp.MustCompile(`^(0|[1-9][0-9]*(_[0-9]+)*)$`)
	hexLiteral     = regexp.MustCompile(`^0x(_?[0-9a-fA-F]+)+$`)
	octalLiteral   = regexp.MustCompile(`^0o(_?[0-7]+)+$`)
	floatLiteral   = regexp.MustCompile(`^([0-9]+(_[0-9]+)*)?(\.[0-9]+(_[0-9]+)*)?([eE][+-]?[0-9]+(_[0-9]+)*)?[fFdD]?$`)
	oldHexLiteral  = regexp.MustCompile(`^0X[0-9a-fA-F]+$`)
	oldOctal       = regexp.MustCompile(`^0[0-7]+$`)
)

// numberLiteral returns the value of a number in a query. The magnitude 2^63
// is int64OverflowMag, because it is valid after a minus sign.
func numberLiteral(text string) (any, error) {
	digits := strings.ReplaceAll(text, "_", "")
	switch {
	case decimalLiteral.MatchString(text):
		return integerLiteral(text, digits, 10)
	case hexLiteral.MatchString(text):
		return integerLiteral(text, digits[2:], 16)
	case octalLiteral.MatchString(text):
		return integerLiteral(text, digits[2:], 8)
	case strings.ContainsAny(text, ".eE") && floatLiteral.MatchString(text):
		value, _ := strconv.ParseFloat(strings.TrimRight(digits, "fFdD"), 64)
		if math.IsInf(value, 0) {
			return nil, fmt.Errorf("cypher: floating point number is too large: %s", text)
		}
		return value, nil
	case oldHexLiteral.MatchString(text):
		return nil, fmt.Errorf("cypher: The hex integer literal syntax `%s` is no longer supported, please use `0x%s` instead", text, text[2:])
	case oldOctal.MatchString(text):
		return nil, fmt.Errorf("cypher: The octal integer literal syntax `%s` is no longer supported, please use `0o%s` instead", text, text[1:])
	}
	return nil, fmt.Errorf("cypher: invalid literal number: %s", text)
}

func integerLiteral(text, digits string, base int) (any, error) {
	value, err := strconv.ParseUint(digits, base, 64)
	switch {
	case err != nil || value > 1<<63:
		return nil, fmt.Errorf("cypher: integer literal %s is too large", text)
	case value == 1<<63:
		return int64OverflowMag, nil
	}
	return int64(value), nil
}

// namedNumber returns the value of INF, INFINITY and NaN, in any case.
func namedNumber(name string) (float64, bool) {
	switch strings.ToUpper(name) {
	case "INF", "INFINITY":
		return math.Inf(1), true
	case "NAN":
		return math.NaN(), true
	}
	return 0, false
}
