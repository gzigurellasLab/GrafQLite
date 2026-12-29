package cypher

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

func fnLeftRight(args []any, left bool) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: function takes two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok1 := args[0].(string)
	n, ok2 := args[1].(int64)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: function requires a string and integer")
	}
	runes := []rune(s)
	if n < 0 {
		n = 0
	}
	if n > int64(len(runes)) {
		n = int64(len(runes))
	}
	if left {
		return string(runes[:n]), nil
	}
	return string(runes[int64(len(runes))-n:]), nil
}

func num1(args []any, fn func(float64) float64, floatOnly bool) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: function takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	f, ok := toFloat(args[0])
	if !ok {
		return nil, fmt.Errorf("cypher: function requires a number, got %s", describe(args[0]))
	}
	r := fn(f)
	if floatOnly {
		return r, nil
	}
	// Preserve integer-ness for abs/ceil/floor/sign where natural.
	if _, isInt := args[0].(int64); isInt && r == math.Trunc(r) {
		return int64(r), nil
	}
	return r, nil
}

func fnAbs(args []any) (any, error) {
	if len(args) == 1 {
		if n, isInt := args[0].(int64); isInt {
			return max(n, -n), nil
		}
	}
	return num1(args, math.Abs, false)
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
		return nil, fmt.Errorf("cypher: sign() requires a number")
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
		return nil, fmt.Errorf("cypher: round() requires a number")
	}
	if len(args) == 1 {
		// round(value) follows the JVM Math.round contract used by Neo4j:
		// nearest integer, with ties toward positive infinity.
		return math.Floor(f + 0.5), nil
	}
	precisionValue, ok := toFloat(args[1])
	if !ok || math.IsNaN(precisionValue) || math.IsInf(precisionValue, 0) {
		return nil, fmt.Errorf("cypher: round() precision must be a finite number")
	}
	precision := math.Trunc(precisionValue)
	if precision < -308 || precision > 308 {
		return nil, fmt.Errorf("cypher: round() precision is out of range")
	}
	// Neo4j's two-argument form rounds to the nearest value (ties away from
	// zero); UP remains available when explicitly requested as the third arg.
	mode := "HALF_UP"
	if len(args) == 3 {
		modeValue, ok := args[2].(string)
		if !ok {
			return nil, fmt.Errorf("cypher: round() mode must be a string")
		}
		mode = strings.ToUpper(strings.TrimSpace(modeValue))
	}
	scale := math.Pow(10, precision)
	return roundToMode(f, scale, mode)
}

func roundToMode(value, scale float64, mode string) (float64, error) {
	scaled := value * scale
	var rounded float64
	switch mode {
	case "UP":
		rounded = math.Copysign(math.Ceil(math.Abs(scaled)), scaled)
	case "DOWN":
		rounded = math.Trunc(scaled)
	case "CEILING":
		rounded = math.Ceil(scaled)
	case "FLOOR":
		rounded = math.Floor(scaled)
	case "HALF_UP":
		rounded = math.Round(scaled)
	case "HALF_DOWN":
		absolute := math.Abs(scaled)
		whole, fraction := math.Modf(absolute)
		if fraction > 0.5 {
			whole++
		}
		rounded = math.Copysign(whole, scaled)
	case "HALF_EVEN":
		rounded = math.RoundToEven(scaled)
	default:
		return 0, fmt.Errorf("cypher: round() mode must be UP, DOWN, CEILING, FLOOR, HALF_UP, HALF_DOWN, or HALF_EVEN")
	}
	return rounded / scale, nil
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
		return nil, fmt.Errorf("cypher: atan2() requires numeric arguments")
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
		return false, nil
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
		return nil, fmt.Errorf("cypher: btrim() requires a string, got %s", describe(args[0]))
	}
	if len(args) == 1 {
		return strings.TrimSpace(s), nil
	}
	cut, ok := args[1].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: btrim() trim characters must be a string")
	}
	return strings.Trim(s, cut), nil
}

func fnStringIndexOf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: stringindexof() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	s, ok1 := args[0].(string)
	sub, ok2 := args[1].(string)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: stringindexof() requires strings")
	}
	idx := strings.Index(s, sub)
	if idx < 0 {
		return nil, nil
	}
	return int64(idx + 1), nil // 1-based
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
		return nil, fmt.Errorf("cypher: string.indexOf() requires strings")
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
		return nil, fmt.Errorf("cypher: string.join() requires a list of strings")
	}
	delimiter, ok := args[1].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: string.join() delimiter must be a string")
	}
	parts := make([]string, len(items))
	for i, item := range items {
		part, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: string.join() list items must be strings")
		}
		parts[i] = part
	}
	return strings.Join(parts, delimiter), nil
}

func fnStringJoin(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: stringjoin() takes two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: stringjoin() requires a list")
	}
	delim, ok := args[1].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: stringjoin() delimiter must be a string")
	}
	parts := make([]string, len(list))
	for i := range list {
		parts[i] = neo4jStringify(list[i])
	}
	return strings.Join(parts, delim), nil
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
		return nil, fmt.Errorf("cypher: stringregexreplace() requires strings")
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
