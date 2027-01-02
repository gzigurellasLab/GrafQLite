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

// wrongNumber is the value of a token that starts as a number but is not one,
// or is out of range.
type wrongNumber struct {
	message string
	// format is the kind of number that the text looks like. It is empty if the
	// number is out of range.
	format string
}

// numberLiteral returns the value of a number in a query, or a wrongNumber.
// The magnitude 2^63 is int64OverflowMag, because it is valid after a minus
// sign.
func numberLiteral(text string) any {
	digits := strings.ReplaceAll(text, "_", "")
	switch {
	case decimalLiteral.MatchString(text):
		return integerLiteral(digits, 10)
	case hexLiteral.MatchString(text):
		return integerLiteral(digits[2:], 16)
	case octalLiteral.MatchString(text):
		return integerLiteral(digits[2:], 8)
	case strings.ContainsAny(text, ".eE") && floatLiteral.MatchString(text):
		value, _ := strconv.ParseFloat(strings.TrimRight(digits, "fFdD"), 64)
		if math.IsInf(value, 0) {
			return wrongNumber{message: "floating point number is too large"}
		}
		return value
	case oldHexLiteral.MatchString(text):
		return wrongNumber{fmt.Sprintf("The hex integer literal syntax `%s` is no longer supported, please use `0x%s` instead", text, text[2:]), "hex integer"}
	case oldOctal.MatchString(text):
		if tooLarge, ok := integerLiteral(digits, 8).(wrongNumber); ok {
			return tooLarge
		}
		return wrongNumber{fmt.Sprintf("The octal integer literal syntax `%s` is no longer supported, please use `0o%s` instead", text, text[1:]), "octal integer"}
	}
	format := "decimal integer"
	switch {
	case strings.HasPrefix(text, "0x"):
		format = "hex integer"
	case strings.Contains(text, "."):
		format = "decimal double"
	case strings.HasPrefix(text, "0"):
		format = "octal integer"
	}
	return wrongNumber{"invalid literal number", format}
}

// literalInText returns the number of a text that has it as in a query, such as
// 0x1F or - 1_000.
func literalInText(text string) (any, bool) {
	text = strings.TrimSpace(text)
	unsigned := strings.TrimPrefix(text, "-")
	negative := unsigned != text
	switch number := numberLiteral(strings.TrimSpace(unsigned)).(type) {
	case int64:
		if negative {
			number = -number
		}
		return number, true
	case float64:
		if negative {
			number = -number
		}
		return number, true
	default:
		return int64(math.MinInt64), negative && number == int64OverflowMag
	}
}

func integerLiteral(digits string, base int) any {
	value, err := strconv.ParseUint(digits, base, 64)
	switch {
	case err != nil || value > 1<<63:
		return wrongNumber{message: "integer is too large"}
	case value == 1<<63:
		return int64OverflowMag
	}
	return int64(value)
}

// checkNumber checks the number that is the next token. The expected words are
// for the error of Cypher 25, where a token such as 07 or 0XFF is not a number.
func (p *parser) checkNumber(expected ...string) error {
	number := p.peek()
	wrong, isWrong := number.val.(wrongNumber)
	if number.val == int64OverflowMag {
		wrong, isWrong = wrongNumber{message: "integer is too large"}, true
	}
	if !isWrong {
		return nil
	}
	text, at := number.text, number.start
	if p.cypherVersion == "25" && len(text) > 1 && text[0] == '0' && !strings.ContainsAny(text[1:2], "xo.eE") {
		return p.wrongInput(expected...)
	}
	if p.pos > 0 && p.negated == p.pos {
		text, at = "-"+text, p.toks[p.pos-1].start
		wrong.message = strings.ReplaceAll(wrong.message, " `", " `-")
	}
	err := &placedError{place: place{text: p.src, offset: at}, message: wrong.message, status: "22003", args: []any{text}}
	if wrong.format != "" {
		err.status, err.code, err.args = "", "42I07", []any{wrong.format, text}
	}
	return err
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
