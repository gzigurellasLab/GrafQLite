package cypher

import (
	crand "crypto/rand"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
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

func fnRangeCtx(c *EvalCtx, args []any) (any, error) {
	numbers, err := newIntegerRange(args)
	if err != nil || numbers.left == 0 {
		return []any(nil), err
	}
	const size = 24 // the value and its number
	if err := memlimit.Reserve(min(numbers.left, math.MaxUint64/size) * size); err != nil {
		return nil, err
	}
	out := make([]any, 0, numbers.left)
	for numbers.left != 0 {
		if err := c.checkCancelled(); err != nil {
			return nil, err
		}
		out = append(out, numbers.take(1024)...)
	}
	return out, nil
}

// integerRange is the list of range(), with the values that were not taken yet.
type integerRange struct {
	next, step int64
	left       uint64 // at most 2^64 - 1
}

func newIntegerRange(args []any) (numbers integerRange, err error) {
	if len(args) < 2 || len(args) > 3 {
		return numbers, fmt.Errorf("cypher: range() takes two or three arguments")
	}
	numbers.step = 1
	if len(args) == 3 {
		if numbers.step, err = numberArgument("step", args[2]); err != nil {
			return numbers, err
		}
	}
	if numbers.step == 0 {
		return numbers, &describedError{argumentError("Step argument to 'range()' cannot be zero"),
			gqlstatus.New("22N38", "range").Because("22N03", "step", "INTEGER", 1, int64(math.MaxInt64), 0)}
	}
	if numbers.next, err = numberArgument("start", args[0]); err != nil {
		return numbers, err
	}
	end, err := numberArgument("end", args[1])
	if err != nil {
		return numbers, err
	}
	numbers.left = rangeCount(numbers.next, end, numbers.step)
	return numbers, nil
}

// take returns the next values, at most as many as count.
func (n *integerRange) take(count int) []any {
	values := make([]any, min(uint64(count), n.left))
	for i := range values {
		values[i] = n.next
		n.next += n.step // can overflow only after the last value
	}
	n.left -= uint64(len(values))
	return values
}

// rangeCount is the number of values from start to end, at most 2^64 - 1.
func rangeCount(start, end, step int64) uint64 {
	var distance, stride uint64
	switch {
	case step > 0 && start <= end:
		distance, stride = uint64(end)-uint64(start), uint64(step)
	case step < 0 && start >= end:
		distance, stride = uint64(start)-uint64(end), -uint64(step)
	default:
		return 0
	}
	return max(distance/stride, distance/stride+1)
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
	return nil, needsOther(args[0], "a List, Map, or String", listOfAny+", MAP or STRING")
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
		return nil, needsText(args[0])
	}
	return fn(s), nil
}

func fnSubstring(args []any) (any, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, fmt.Errorf("cypher: substring() takes two or three arguments")
	}
	if slices.Contains(args, nil) {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, needsText(args[0])
	}
	runes := []rune(s)
	bounds := [2]int64{0, int64(len(runes))}
	names := [2]string{"start", "length"}
	for i, arg := range args[1:] {
		var err error
		if bounds[i], err = numberArgument(names[i], arg); err != nil {
			return nil, err
		}
	}
	for i, bound := range bounds {
		if bound < 0 {
			return nil, argumentOutsideRange(names[i], bound, math.MaxInt32)
		}
	}
	start, length := bounds[0], bounds[1]
	runes = runes[min(start, int64(len(runes))):]
	return string(runes[:min(length, int64(len(runes)))]), nil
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
		return nil, needsText(args[0])
	}
	if s == "" { // no delimiter is looked for
		return []any{""}, nil
	}
	var parts []string
	switch delimiters := args[1].(type) {
	case string:
		parts = splitText(s, []string{delimiters})
	case []any:
		values := make([]string, len(delimiters))
		for index, delimiter := range delimiters {
			value, ok := delimiter.(string)
			if !ok {
				return nil, needsText(delimiter)
			}
			values[index] = value
		}
		parts = splitText(s, values)
	case []string:
		parts = splitText(s, delimiters)
	default:
		return nil, needsText(args[1])
	}
	out := make([]any, len(parts))
	for i := range parts {
		out[i] = parts[i]
	}
	return out, nil
}

// splitText splits the text at each delimiter. Where several match, the first
// in the list counts. An empty delimiter also splits the rest into characters
// and leaves out the empty parts between the other delimiters.
func splitText(input string, delimiters []string) []string {
	characters := slices.Contains(delimiters, "")
	if input == "" {
		return []string{""}
	}
	if characters && slices.Contains(delimiters, input) {
		return []string{"", ""}
	}
	var parts []string
	start := 0
	for at := 0; at < len(input); {
		found := slices.IndexFunc(delimiters, func(delimiter string) bool {
			return delimiter != "" && strings.HasPrefix(input[at:], delimiter)
		})
		_, size := utf8.DecodeRuneInString(input[at:])
		switch {
		case found >= 0:
			if !characters {
				parts = append(parts, input[start:at])
			}
			at += len(delimiters[found])
			start = at
		case characters:
			parts = append(parts, input[at:at+size])
			at += size
		default:
			at += size
		}
	}
	if !characters {
		parts = append(parts, input[start:])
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
	var texts [3]string
	for i, arg := range args[:3] {
		text, ok := arg.(string)
		if !ok {
			return nil, needsText(arg)
		}
		texts[i] = text
	}
	s, old, new := texts[0], texts[1], texts[2]
	if len(args) == 3 {
		return strings.ReplaceAll(s, old, new), nil
	}
	limit, err := integerArgument("limit", args[3], math.MaxInt64)
	if err != nil {
		return nil, err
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
		LocalDateTimeValue, TimeValue, LocalTimeValue, DurationValue, PointValue, UUIDValue, graph.Vector:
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
		return nil, needsOther(args[0], "a List", listOfAny)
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
		return nil, needsOther(args[0], "a Boolean, Integer or String", "BOOLEAN, INTEGER or STRING")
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
		if math.IsNaN(v) {
			return int64(0), nil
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
			return nil, tooLarge(text)
		}
		if strings.Trim(text, "0123456789+-.eE") == "" {
			rational, ok := new(big.Rat).SetString(text)
			if !ok {
				return nil, nil
			}
			minInteger := new(big.Rat).SetInt64(-1 << 63)
			maxInteger := new(big.Rat).SetInt64(1<<63 - 1)
			if rational.Cmp(minInteger) < 0 || rational.Cmp(maxInteger) > 0 {
				return nil, tooLarge(text)
			}
			integer := new(big.Int).Quo(rational.Num(), rational.Denom())
			return integer.Int64(), nil
		}
		if number, ok := literalInText(text); ok {
			return fnToInteger([]any{number})
		}
		return nil, nil
	default:
		return nil, needsOther(args[0], "a String, Float, Integer or Boolean", "STRING, FLOAT, INTEGER or BOOLEAN")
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
		if number, ok := parseFloat(v); ok {
			return number, nil
		}
		if number, ok := literalInText(v); ok {
			return fnToFloat([]any{number})
		}
		return nil, nil
	default:
		return nil, needsOther(args[0], "a String, Float or Integer", "STRING, FLOAT or INTEGER")
	}
}

// Text returns the text of a value, as toString() does.
func Text(value any) string { return neo4jStringify(value) }

func neo4jStringify(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return formatFloat(t)
	case bool:
		return strconv.FormatBool(t)
	case []any:
		parts := make([]string, len(t))
		for i := range t {
			parts[i] = neo4jStringify(t[i])
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case graph.Vector:
		return vectorText(t)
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
			parts[i] = neo4jQuoteIdentifier(k) + ": " + neo4jStringify(t[k])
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
	isPlain := identifier != ""
	for i, r := range identifier {
		isPlain = isPlain && (unicode.IsLetter(r) || r == '_' || i > 0 && unicode.IsDigit(r))
	}
	if isPlain {
		return identifier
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
		return nil, needsOther(args[0], "a String", "STRING")
	}
	return int64(utf8.RuneCountInString(s)), nil
}

func fnNormalize(args []any) (any, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("cypher: normalize() takes one or two arguments")
	}
	form := norm.NFC
	if len(args) == 2 {
		switch args[1] {
		case "NFD":
			form = norm.NFD
		case "NFKC":
			form = norm.NFKC
		case "NFKD":
			form = norm.NFKD
		}
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, needsText(args[0])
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
