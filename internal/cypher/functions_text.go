package cypher

import (
	crand "crypto/rand"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"golang.org/x/text/unicode/norm"
)

func cypher25CompositeStringification(ctx *EvalCtx) bool {
	return isCypher25Language(ctx)
}

func isCypher25Language(ctx *EvalCtx) bool {
	return ctx != nil && strings.HasPrefix(strings.TrimSpace(ctx.cypherVersion), "25")
}

func isCompositeStringValue(value any) bool {
	switch value.(type) {
	case []any, map[string]any, PathValue, *graph.Node, *graph.Relationship:
		return true
	default:
		return false
	}
}

func toStringListTypeMismatch(typ string) error {
	actual := typ
	if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
		element := strings.TrimSuffix(strings.TrimPrefix(typ, "LIST<"), ">")
		actual = "List<" + titleCypherType(element) + ">"
	}
	return fmt.Errorf("cypher: Type mismatch: expected Boolean, Float, Integer, Point, String, UUID, Duration, Date, Time, LocalTime, LocalDateTime, DateTime, Vector, List<Any>, Map, Node, Relationship or Path but was %s", actual)
}

func fnRangeCtx(c *EvalCtx, args []any) (any, error) {
	return fnRangeWithCancel(args, c.checkCancelled)
}

func fnRangeWithCancel(args []any, cancelled func() error) (any, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, fmt.Errorf("cypher: range() takes two or three arguments")
	}
	start, ok1 := args[0].(int64)
	end, ok2 := args[1].(int64)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: range() bounds must be integers")
	}
	step := int64(1)
	if len(args) == 3 {
		s, ok := args[2].(int64)
		if !ok {
			return nil, fmt.Errorf("cypher: range() step must be an integer")
		}
		step = s
		if step == 0 {
			return nil, fmt.Errorf("cypher: range() step cannot be zero")
		}
	}
	var out []any
	if step > 0 {
		for i := start; i <= end; i += step {
			if cancelled != nil && len(out)%1024 == 0 {
				if err := cancelled(); err != nil {
					return nil, err
				}
			}
			out = append(out, i)
		}
	} else {
		for i := start; i >= end; i += step {
			if cancelled != nil && len(out)%1024 == 0 {
				if err := cancelled(); err != nil {
					return nil, err
				}
			}
			out = append(out, i)
		}
	}
	return out, nil
}

func fnCoalesce(args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("cypher: coalesce() takes at least one argument")
	}
	for _, a := range args {
		if a != nil {
			return a, nil
		}
	}
	return nil, nil
}

func fnIsEmpty(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: isEmpty() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case string:
		return v == "", nil
	case []any:
		return len(v) == 0, nil
	case map[string]any:
		return len(v) == 0, nil
	}
	return nil, fmt.Errorf("cypher: isEmpty() requires a string, list, or map, got %s", describe(args[0]))
}

func str1(args []any, fn func(string) string) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: function takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: function requires a string, got %s", describe(args[0]))
	}
	return fn(s), nil
}

func fnSubstring(args []any) (any, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, fmt.Errorf("cypher: substring() takes two or three arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: substring() requires a string, got %s", describe(args[0]))
	}
	start, ok1 := args[1].(int64)
	if !ok1 {
		return nil, fmt.Errorf("cypher: substring() start must be an integer")
	}
	runes := []rune(s)
	if start < 0 {
		start = int64(len(runes)) + start
	}
	if start < 0 {
		start = 0
	}
	if start >= int64(len(runes)) {
		return "", nil
	}
	end := int64(len(runes))
	if len(args) == 3 {
		n, ok2 := args[2].(int64)
		if !ok2 {
			return nil, fmt.Errorf("cypher: substring() length must be an integer")
		}
		end = start + n
		if end > int64(len(runes)) {
			end = int64(len(runes))
		}
	}
	return string(runes[start:end]), nil
}

func fnSplit(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: split() takes two arguments")
	}
	if args[0] == nil || args[1] == nil {
		return nil, nil
	}
	s, ok1 := args[0].(string)
	if !ok1 {
		return nil, fmt.Errorf("cypher: split() requires the original value to be a string")
	}
	var parts []string
	switch delimiters := args[1].(type) {
	case string:
		parts = strings.Split(s, delimiters)
	case []any:
		values := make([]string, len(delimiters))
		for index, delimiter := range delimiters {
			value, ok := delimiter.(string)
			if !ok {
				return nil, fmt.Errorf("cypher: split() delimiters must contain only strings")
			}
			values[index] = value
		}
		parts = splitStringByAny(s, values)
	case []string:
		parts = splitStringByAny(s, delimiters)
	default:
		return nil, fmt.Errorf("cypher: split() delimiter must be a string or a list of strings")
	}
	out := make([]any, len(parts))
	for i := range parts {
		out[i] = parts[i]
	}
	return out, nil
}

func splitStringByAny(input string, delimiters []string) []string {
	if len(delimiters) == 0 {
		return []string{input}
	}
	if len(delimiters) == 1 && delimiters[0] == "" {
		return strings.Split(input, "")
	}
	var parts []string
	start := 0
	for start <= len(input) {
		matchAt, matchDelimiter := len(input)+1, ""
		for _, delimiter := range delimiters {
			if delimiter == "" {
				continue
			}
			index := strings.Index(input[start:], delimiter)
			if index < 0 {
				continue
			}
			index += start
			if index < matchAt || index == matchAt && len(delimiter) > len(matchDelimiter) {
				matchAt, matchDelimiter = index, delimiter
			}
		}
		if matchAt > len(input) {
			return append(parts, input[start:])
		}
		parts = append(parts, input[start:matchAt])
		start = matchAt + len(matchDelimiter)
	}
	return parts
}

func fnReplace(args []any) (any, error) {
	if len(args) != 3 && len(args) != 4 {
		return nil, fmt.Errorf("cypher: replace() takes three or four arguments")
	}
	for _, arg := range args {
		if arg == nil {
			return nil, nil
		}
	}
	s, ok1 := args[0].(string)
	old, ok2 := args[1].(string)
	new, ok3 := args[2].(string)
	if !ok1 || !ok2 || !ok3 {
		return nil, fmt.Errorf("cypher: replace() requires string arguments")
	}
	if len(args) == 3 {
		return strings.ReplaceAll(s, old, new), nil
	}
	limit, ok := args[3].(int64)
	if !ok {
		return nil, fmt.Errorf("cypher: replace() limit must be an integer")
	}
	if limit < 0 {
		return nil, fmt.Errorf("cypher: replace() limit must not be negative")
	}
	if limit == 0 {
		return s, nil
	}
	return strings.Replace(s, old, new, int(limit)), nil
}

func fnToString(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toString() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	return neo4jStringify(args[0]), nil
}

// toStringOrNull mirrors toString for values with a Cypher string form and
// returns null for unsupported runtime values.
func fnToStringOrNull(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toStringOrNull() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch args[0].(type) {
	case string, int64, float64, bool, []any, PathValue, map[string]any,
		*graph.Node, *graph.Relationship, DateValue, DateTimeValue,
		LocalDateTimeValue, TimeValue, LocalTimeValue, DurationValue, PointValue, UUIDValue:
		return neo4jStringify(args[0]), nil
	}
	return nil, nil
}

func fnToStringList(args []any, allowComposite bool) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toStringList() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: toStringList() requires a list, got %s", describe(args[0]))
	}
	result := make([]any, len(list))
	for i, value := range list {
		if value == nil {
			if allowComposite {
				result[i] = "null"
			}
			continue
		}
		if isCompositeStringValue(value) && !allowComposite {
			continue // Cypher 5's toStringOrNull() maps unsupported values to null.
		}
		converted, err := fnToStringOrNull([]any{value})
		if err != nil {
			return nil, err
		}
		result[i] = converted
	}
	return result, nil
}

func fnToIntegerOrNull(args []any) (any, error) {
	if len(args) != 1 {
		return fnToInteger(args)
	}
	v, err := fnToInteger(args)
	if err != nil {
		return nil, nil
	}
	return v, nil
}

func fnToFloatOrNull(args []any) (any, error) {
	if len(args) != 1 {
		return fnToFloat(args)
	}
	v, err := fnToFloat(args)
	if err != nil {
		return nil, nil
	}
	return v, nil
}

func fnToBoolean(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toBoolean() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case bool:
		return v, nil
	case int64:
		// Neo4j treats any non-zero integer as true.
		if v != 0 {
			return true, nil
		}
		return false, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, nil
	default:
		// Neo4j's toBoolean accepts only Boolean, Integer and String; any
		// other type (float, list, map, node, relationship, path, temporal)
		// raises a runtime TypeError.
		return nil, fmt.Errorf("cypher: toBoolean() InvalidArgumentValue: expected Boolean, Integer or String but was %s", describe(args[0]))
	}
}

// ---- recovered functions ------------------------------------------
func fnToInteger(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toInteger() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case int64:
		return v, nil
	case float64:
		// Neo4j follows Java's floating-point-to-long conversion: values
		// outside INTEGER range saturate instead of wrapping.
		const int64Limit = 9223372036854775808.0
		if v >= int64Limit {
			return int64(1<<63 - 1), nil
		}
		if v < -int64Limit {
			return int64(-1 << 63), nil
		}
		return int64(v), nil
	case bool:
		if v {
			return int64(1), nil
		}
		return int64(0), nil
	case string:
		text := strings.TrimSpace(v)
		integer, err := strconv.ParseInt(text, 10, 64)
		if err == nil {
			return integer, nil
		}
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			return nil, fmt.Errorf("cypher: toInteger() InvalidArgumentValue: integer, %s, is too large", text)
		}
		if strings.Trim(text, "0123456789+-.eE") == "" {
			rational, ok := new(big.Rat).SetString(text)
			if !ok {
				return nil, nil
			}
			minInteger := new(big.Rat).SetInt64(-1 << 63)
			maxInteger := new(big.Rat).SetInt64(1<<63 - 1)
			if rational.Cmp(minInteger) < 0 || rational.Cmp(maxInteger) > 0 {
				return nil, fmt.Errorf("cypher: toInteger() InvalidArgumentValue: integer, %s, is too large", text)
			}
			integer := new(big.Int).Quo(rational.Num(), rational.Denom())
			return integer.Int64(), nil
		}
		// Only decimal integer/floating strings are valid here; ParseFloat also
		// accepts hexadecimal floats and non-finite names that Neo4j maps to null.
		return nil, nil
	default:
		return nil, fmt.Errorf("cypher: toInteger() InvalidArgumentValue: cannot convert %s", describe(args[0]))
	}
}

func fnToFloat(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toFloat() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case float64:
		return v, nil
	case int64:
		return float64(v), nil
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err == nil {
			return number, nil
		}
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			// ParseFloat returns the correctly signed infinity on overflow and
			// signed zero on underflow; Neo4j exposes those IEEE-754 results.
			return number, nil
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("cypher: toFloat() InvalidArgumentValue: cannot convert %s", describe(args[0]))
	}
}

func neo4jStringify(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		s := strconv.FormatFloat(t, 'g', -1, 64)
		// Neo4j always prints a decimal for whole floats (1.0, not 1).
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	case bool:
		return strconv.FormatBool(t)
	case []any:
		parts := make([]string, len(t))
		for i := range t {
			parts[i] = neo4jStringify(t[i])
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case PathValue:
		return neo4jStringifyPath(t)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + ": " + neo4jStringify(t[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case *graph.Node:
		if t == nil {
			return "null"
		}
		labels := append([]string(nil), t.Labels...)
		sort.Strings(labels)
		for i := range labels {
			labels[i] = neo4jQuoteIdentifier(labels[i])
		}
		if len(labels) == 0 {
			return "()"
		}
		return "(:" + strings.Join(labels, ":") + ")"
	case *graph.Relationship:
		if t == nil {
			return "null"
		}
		return "[:" + neo4jQuoteIdentifier(t.Type) + "]"
	case fmt.Stringer:
		return t.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}

func neo4jQuoteIdentifier(identifier string) string {
	if identifier != "" {
		valid := true
		for i, r := range identifier {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || (i > 0 && r >= '0' && r <= '9') {
				continue
			}
			valid = false
			break
		}
		if valid {
			return identifier
		}
	}
	return "`" + strings.ReplaceAll(identifier, "`", "``") + "`"
}

func neo4jStringifyPath(path PathValue) string {
	if len(path) == 0 {
		return ""
	}
	first, ok := path[0].(*graph.Node)
	if !ok || first == nil {
		return fmt.Sprint(path)
	}
	var result strings.Builder
	result.WriteString(neo4jStringify(first))
	for i := 1; i+1 < len(path); i += 2 {
		relationship, relOK := path[i].(*graph.Relationship)
		node, nodeOK := path[i+1].(*graph.Node)
		if !relOK || relationship == nil || !nodeOK || node == nil {
			return fmt.Sprint(path)
		}
		if relationship.Start == first.ID && relationship.End == node.ID {
			result.WriteString("-" + neo4jStringify(relationship) + "->")
		} else if relationship.End == first.ID && relationship.Start == node.ID {
			result.WriteString("<-" + neo4jStringify(relationship) + "-")
		} else {
			// Virtual graph-type relationships may carry endpoint objects whose
			// IDs are synthetic; use those references to preserve path direction.
			if relationship.VirtualStart == first && relationship.VirtualEnd == node {
				result.WriteString("-" + neo4jStringify(relationship) + "->")
			} else if relationship.VirtualEnd == first && relationship.VirtualStart == node {
				result.WriteString("<-" + neo4jStringify(relationship) + "-")
			} else {
				return fmt.Sprint(path)
			}
		}
		result.WriteString(neo4jStringify(node))
		first = node
	}
	return result.String()
}

func randomUUID() string {
	var b [16]byte
	if _, err := crand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func fnCharLength(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: char_length() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: char_length() requires a string, got %s", describe(args[0]))
	}
	return int64(utf8.RuneCountInString(s)), nil
}

func fnNormalize(args []any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("cypher: normalize() takes one or two arguments")
	}
	form := norm.NFC
	if len(args) == 2 {
		if args[1] == nil {
			return nil, fmt.Errorf("cypher: normalize() form must be NFC, NFD, NFKC, or NFKD")
		}
		name, ok := args[1].(string)
		if !ok {
			return nil, fmt.Errorf("cypher: normalize() form must be a normalization keyword, got %s", describe(args[1]))
		}
		switch strings.ToUpper(name) {
		case "NFC":
			form = norm.NFC
		case "NFD":
			form = norm.NFD
		case "NFKC":
			form = norm.NFKC
		case "NFKD":
			form = norm.NFKD
		default:
			return nil, fmt.Errorf("cypher: normalize() form must be NFC, NFD, NFKC, or NFKD, got %q", name)
		}
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: normalize() requires a string, got %s", describe(args[0]))
	}
	return form.String(s), nil
}

func fnToBooleanOrNull(args []any) (any, error) {
	if len(args) != 1 {
		return fnToBoolean(args)
	}
	v, err := fnToBoolean(args)
	if err != nil {
		return nil, nil
	}
	return v, nil
}
