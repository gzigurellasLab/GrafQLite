package cypher

import (
	"fmt"
	"math"
	"regexp"
	"strings"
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
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("cypher: round() takes one or two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	f, ok := toFloat(args[0])
	if !ok {
		return nil, fmt.Errorf("cypher: round() requires a number")
	}
	if len(args) == 2 {
		prec, ok := args[1].(int64)
		if !ok {
			return nil, fmt.Errorf("cypher: round() precision must be an integer")
		}
		scale := math.Pow(10, float64(prec))
		r := math.Round(f*scale) / scale
		return r, nil
	}
	r := math.Round(f)
	if _, isInt := args[0].(int64); isInt {
		return int64(r), nil
	}
	return r, nil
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
	if len(args) < 1 {
		return nil, fmt.Errorf("cypher: format() takes at least one argument")
	}
	fs, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: format() format must be a string")
	}
	if len(args) == 1 {
		return fs, nil
	}
	// Java String.format is close to Go's for %s/%d/%f/%b.
	gof := strings.ReplaceAll(fs, "%d", "%d")
	return fmt.Sprintf(gof, args[1:]...), nil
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
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, fmt.Errorf("cypher: invalid regex %q", pat)
	}
	return re.ReplaceAllString(s, rep), nil
}
