package cypher

import (
	crand "crypto/rand"
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"golang.org/x/text/unicode/norm"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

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
		return true, nil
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
	d, ok2 := args[1].(string)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: split() requires string arguments")
	}
	parts := strings.Split(s, d)
	out := make([]any, len(parts))
	for i := range parts {
		out[i] = parts[i]
	}
	return out, nil
}

func fnReplace(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: replace() takes three arguments")
	}
	if args[0] == nil || args[1] == nil || args[2] == nil {
		return nil, nil
	}
	s, ok1 := args[0].(string)
	old, ok2 := args[1].(string)
	new, ok3 := args[2].(string)
	if !ok1 || !ok2 || !ok3 {
		return nil, fmt.Errorf("cypher: replace() requires string arguments")
	}
	return strings.ReplaceAll(s, old, new), nil
}

func fnToString(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toString() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch args[0].(type) {
	case []any, PathValue, map[string]any, *graph.Node, *graph.Relationship:
		// Neo4j's toString rejects lists, maps, nodes, relationships and paths.
		return nil, fmt.Errorf("cypher: toString() InvalidArgumentValue: cannot convert %s", describe(args[0]))
	}
	// Neo4j's toString renders any other value in its Cypher literal string form.
	return neo4jStringify(args[0]), nil
}

// toStringOrNull behaves like toString but returns null for values that have
// no meaningful string form (nodes, relationships, lists, maps, null).
func fnToStringOrNull(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: toStringOrNull() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch args[0].(type) {
	case string, int64, float64, bool:
		return neo4jStringify(args[0]), nil
	}
	return nil, nil
}

func fnToIntegerOrNull(args []any) (any, error) {
	v, err := fnToInteger(args)
	if err != nil {
		return nil, err
	}
	return v, nil
}

func fnToFloatOrNull(args []any) (any, error) {
	v, err := fnToFloat(args)
	if err != nil {
		return nil, err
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
		return int64(v), nil
	case bool:
		if v {
			return int64(1), nil
		}
		return int64(0), nil
	case string:
		var i int64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &i); err == nil {
			return i, nil
		}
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
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%g", &f); err == nil {
			return f, nil
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("cypher: toFloat() InvalidArgumentValue: cannot convert %s", describe(args[0]))
	}
}

func neo4jStringify(v any) string {
	switch t := v.(type) {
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
		return fmt.Sprintf("(%d)", t.ID)
	case *graph.Relationship:
		return fmt.Sprintf("[:%s]", t.Type)
	case fmt.Stringer:
		return t.String()
	default:
		return fmt.Sprintf("%v", v)
	}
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
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: normalize() takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	s, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: normalize() requires a string, got %s", describe(args[0]))
	}
	return norm.NFC.String(s), nil
}

func fnToBooleanOrNull(args []any) (any, error) {
	v, err := fnToBoolean(args)
	if err != nil {
		return nil, err
	}
	return v, nil
}
