package cypher

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func fnLeftRight(args []any, name string) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: %s() takes two arguments", name)
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	s, ok1 := args[0].(string)
	n, ok2 := args[1].(int64)
	if !ok1 || !ok2 {
		return nil, typeError("%s() requires a string and integer", name)
	}
	if n < 0 {
		return nil, argumentOutOfRange(name)
	}
	runes := []rune(s)
	length := int64(len(runes))
	n = min(n, length)
	if name == "left" {
		return string(runes[:n]), nil
	}
	return string(runes[length-n:]), nil
}

func num1(args []any, fn func(float64) float64) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: function takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	f, ok := toFloat(args[0])
	if !ok {
		return nil, typeError("function requires a number, got %s", describe(args[0]))
	}
	return fn(f), nil
}

func fnAbs(args []any) (any, error) {
	if len(args) == 1 {
		if n, isInt := args[0].(int64); isInt {
			if n == math.MinInt64 {
				return nil, &describedError{&ArithmeticError{"numeric value out of range"}, gqlstatus.New("22003", n).Because("22N28", "abs()")}
			}
			return max(n, -n), nil
		}
	}
	return num1(args, math.Abs)
}

func fnSign(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: sign() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	f, ok := toFloat(args[0])
	if !ok {
		return nil, typeError("sign() requires a number")
	}
	switch {
	case f > 0:
		return int64(1), nil
	case f < 0:
		return int64(-1), nil
	default:
		return int64(0), nil
	}
}

func fnRound(args []any) (any, error) {
	if len(args) < 1 || len(args) > 3 {
		return nil, fmt.Errorf("cypher: round() takes one, two, or three arguments")
	}
	for _, arg := range args {
		if arg == nil {
			return nil, nil
		}
	}
	f, ok := toFloat(args[0])
	if !ok {
		return nil, typeError("round() requires a number")
	}
	precision := 0
	if len(args) > 1 {
		value, ok := toFloat(args[1])
		switch {
		case !ok:
			return nil, typeError("round() precision must be a number, got %s", describe(args[1]))
		case math.IsInf(value, 0):
			return nil, fmt.Errorf("cypher: round() precision must be a finite number")
		case !math.IsNaN(value):
			precision = int(max(-maxPrecision, min(value, maxPrecision)))
		}
	}
	if len(args) < 3 && precision == 0 {
		// The nearest integer, with ties toward positive infinity.
		whole := math.Floor(f)
		if f-whole >= 0.5 {
			whole++
		}
		return whole + 0, nil // no negative zero
	}
	// Ties go away from zero here, unless the third argument says otherwise.
	mode := "HALF_UP"
	if len(args) == 3 {
		modeValue, ok := args[2].(string)
		if !ok {
			return nil, fmt.Errorf("cypher: round() mode must be a string")
		}
		mode = strings.ToUpper(strings.TrimSpace(modeValue))
	}
	return roundDigits(f, precision, mode)
}

// maxPrecision is more than the decimal places of each number.
const maxPrecision = 400

// roundDigits rounds the shortest decimal text of a number, as Neo4j does.
// Arithmetic with powers of ten gives other results: 0.07 * 100 is more than 7.
func roundDigits(value float64, precision int, mode string) (float64, error) {
	negative := value < 0
	var up func(rest int, odd bool) bool // rest compares the omitted digits with a half
	switch mode {
	case "UP":
		up = func(int, bool) bool { return true }
	case "DOWN":
		up = func(int, bool) bool { return false }
	case "CEILING":
		up = func(int, bool) bool { return !negative }
	case "FLOOR":
		up = func(int, bool) bool { return negative }
	case "HALF_UP":
		up = func(rest int, _ bool) bool { return rest >= 0 }
	case "HALF_DOWN":
		up = func(rest int, _ bool) bool { return rest > 0 }
	case "HALF_EVEN":
		up = func(rest int, odd bool) bool { return rest > 0 || rest == 0 && odd }
	default:
		return 0, fmt.Errorf("cypher: round() mode must be UP, DOWN, CEILING, FLOOR, HALF_UP, HALF_DOWN, or HALF_EVEN")
	}
	if value == 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return value + 0, nil
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(math.Abs(value), 'e', -1, 64), "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	power, _ := strconv.Atoi(exponent)
	count := power + 1 + precision // of the digits that stay
	if count >= len(digits) {
		return value, nil
	}
	rest := -1
	if count >= 0 {
		rest = strings.Compare(digits[count:], "5")
	}
	kept := new(big.Int)
	kept.SetString("0"+digits[:max(count, 0)], 10)
	if up(rest, kept.Bit(0) == 1) {
		kept.Add(kept, big.NewInt(1))
	}
	rounded, err := strconv.ParseFloat(kept.String()+"e"+strconv.Itoa(-precision), 64)
	if negative && rounded != 0 {
		rounded = -rounded
	}
	return rounded, err
}

func fnAtan2(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: atan2() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	y, yok := toFloat(args[0])
	x, xok := toFloat(args[1])
	if !yok || !xok {
		return nil, typeError("atan2() requires numeric arguments")
	}
	return math.Atan2(y, x), nil
}

func fnIsNaN(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: isNaN() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	f, ok := toFloat(args[0])
	if !ok {
		return nil, typeError("isNaN() requires a number, got %s", describe(args[0]))
	}
	return math.IsNaN(f), nil
}

func fnFormat(args []any) (any, error) {
	return fnCypherFormat(args)
}

func fnBTrim(args []any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("cypher: btrim() takes one or two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, typeError("btrim() requires a string, got %s", describe(args[0]))
	}
	if len(args) == 1 {
		return strings.TrimSpace(s), nil
	}
	cut, ok := args[1].(string)
	if !ok {
		return nil, typeError("btrim() trim characters must be a string")
	}
	return strings.Trim(s, cut), nil
}

// fnCypherStringIndexOf implements the Cypher 25 namespaced function. Unlike
// the legacy compatibility helper above, its result is zero-based and -1 when
// the value is absent; indexes count Unicode code points, not UTF-8 bytes.
func fnCypherStringIndexOf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: string.indexOf() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	input, inputOK := args[0].(string)
	value, valueOK := args[1].(string)
	if !inputOK || !valueOK {
		return nil, typeError("string.indexOf() requires strings")
	}
	index := strings.Index(input, value)
	if index < 0 {
		return int64(-1), nil
	}
	return int64(utf8.RuneCountInString(input[:index])), nil
}

func fnCypherStringJoin(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: string.join() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	items, ok := args[0].([]any)
	if !ok {
		return nil, typeError("string.join() requires a list of strings")
	}
	delimiter, ok := args[1].(string)
	if !ok {
		return nil, typeError("string.join() delimiter must be a string")
	}
	parts := make([]string, len(items))
	for i, item := range items {
		part, ok := item.(string)
		if !ok {
			return nil, typeError("string.join() list items must be strings")
		}
		parts[i] = part
	}
	return strings.Join(parts, delimiter), nil
}

func fnStringRegexReplace(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: stringregexreplace() takes three arguments")
	}
	if args[0] == nil || args[1] == nil || args[2] == nil {
		return nil, nil
	}
	s, ok1 := args[0].(string)
	pat, ok2 := args[1].(string)
	rep, ok3 := args[2].(string)
	if !ok1 || !ok2 || !ok3 {
		return nil, typeError("stringregexreplace() requires strings")
	}
	re, err := compileCypherRegex(pat)
	if err != nil {
		return nil, fmt.Errorf("cypher: invalid regex %q", pat)
	}
	result, err := re.Replace(s, rep)
	if err != nil {
		return nil, fmt.Errorf("cypher: regex replacement failed: %w", err)
	}
	return result, nil
}
