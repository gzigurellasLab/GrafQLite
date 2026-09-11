package cypher

import (
	crand "crypto/rand"
	"fmt"
	"golang.org/x/text/unicode/norm"
	"math"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"graphdb/internal/graph"
)

// PathValue is a concrete graph path: alternating *graph.Node and
// *graph.Relationship values.
type PathValue []any

// aggFunctions are aggregate functions handled at the projection level.
var aggFunctions = map[string]bool{
	"count": true, "sum": true, "avg": true, "min": true, "max": true, "collect": true,
	"stddev": true, "stddevp": true, "stdev": true, "stdevp": true,
	"percentilecont": true, "percentiledisc": true, "collectlist": true,
}

// scalarFns maps context-free scalar function names to implementations for O(1) dispatch in evalCall. Parametrized helpers
// (str1, num1, fnToXList, fnDurationInUnits) are wrapped via small factories so the table stays flat and readable.
var scalarFns = map[string]func([]any) (any, error){
	"id": fnID, "type": fnType, "labels": fnLabels, "keys": fnKeys, "properties": fnProperties,
	"nodes": fnNodes, "relationships": fnRelationships, "length": fnLength, "size": fnSize,
	"head": fnHead, "last": fnLast, "tail": fnTail, "reverse": fnReverse, "range": fnRange,
	"coalesce": fnCoalesce, "celldistinct": fnCollDistinct, "celldistinctalias": fnCollDistinct,
	"collflatten": fnCollFlatten, "collindexof": fnCollIndexOf, "collinsert": fnCollInsert,
	"collmax": fnCollMax, "collmin": fnCollMin, "collremove": fnCollRemove, "collsort": fnCollSort,
	"nullif": fnNullIf, "elementid": fnElementID, "valuetype": fnValueType, "distance": fnDistance,
	"withinbbox": fnWithinBBox, "isempty": fnIsEmpty, "btrim": fnBTrim,
	"stringindexof": fnStringIndexOf, "stringjoin": fnStringJoin, "stringregexreplace": fnStringRegexReplace,
	"substring": fnSubstring, "split": fnSplit, "replace": fnReplace, "tostring": fnToString,
	"tostringornull": fnToStringOrNull, "tointeger": fnToInteger, "tointegerornull": fnToIntegerOrNull,
	"tofloat": fnToFloat, "tofloatornull": fnToFloatOrNull, "toboolean": fnToBoolean,
	"tobooleanornull": fnToBooleanOrNull, "char_length": fnCharLength, "normalize": fnNormalize,
	"durationbetween": fnDurationBetween, "duration.between": fnDurationBetween, "point": fnPoint,
	"atan2": fnAtan2, "sign": fnSign, "round": fnRound, "isnan": fnIsNaN, "format": fnFormat,
	"datetime.fromepoch": fnDateTimeFromEpoch, "datetime.fromepochmillis": fnDateTimeFromEpochMillis,
	// String transforms via str1.
	"toupper": s1(strings.ToUpper), "upper": s1(strings.ToUpper), "tolower": s1(strings.ToLower),
	"lower": s1(strings.ToLower), "trim": s1(strings.TrimSpace),
	"ltrim": s1(func(x string) string { return strings.TrimLeft(x, " \t\n") }),
	"rtrim": s1(func(x string) string { return strings.TrimRight(x, " \t\n") }),
	// Typed list builders.
	"tobooleanlist": xlist("boolean"), "tofloatlist": xlist("float"), "tointegerlist": xlist("integer"),
	"tostringlist": xlist("string"),
	// Left/right string windowing.
	"left":  func(a []any) (any, error) { return fnLeftRight(a, true) },
	"right": func(a []any) (any, error) { return fnLeftRight(a, false) },
	// Duration unit conversions.
	"duration.inseconds": durIn("seconds"), "duration.inmilliseconds": durIn("milliseconds"),
	"duration.inmicroseconds": durIn("microseconds"), "duration.innanoseconds": durIn("nanoseconds"),
	"duration.indays": durIn("days"), "duration.inhours": durIn("hours"), "duration.inminutes": durIn("minutes"),
	"duration.inmonths": durIn("months"), "duration.inquarters": durIn("quarters"), "duration.inweeks": durIn("weeks"),
	"duration.inyears": durIn("years"),
	// Single-argument numeric functions via num1.
	"abs": n1(math.Abs, false), "ceil": n1(math.Ceil, false), "floor": n1(math.Floor, false),
	"sqrt": n1(math.Sqrt, true), "exp": n1(math.Exp, true), "log": n1(math.Log, true),
	"log10": n1(math.Log10, true), "sin": n1(math.Sin, true), "cos": n1(math.Cos, true),
	"tan": n1(math.Tan, true), "acos": n1(math.Acos, true), "asin": n1(math.Asin, true),
	"atan": n1(math.Atan, true), "cosh": n1(math.Cosh, true), "sinh": n1(math.Sinh, true),
	"tanh": n1(math.Tanh, true), "ln": n1(math.Log, true),
	"cot":      n1(func(f float64) float64 { return 1 / math.Tan(f) }, true),
	"coth":     n1(func(f float64) float64 { return 1 / math.Tanh(f) }, true),
	"haversin": n1(func(f float64) float64 { return (1 - math.Cos(f)) / 2 }, true),
	"degrees":  n1(func(f float64) float64 { return f * 180 / math.Pi }, true),
	"radians":  n1(func(f float64) float64 { return f * math.Pi / 180 }, true),
	// Zero-argument constants and generators.
	"randomuuid": func([]any) (any, error) { return randomUUID(), nil },
	"rand":       func([]any) (any, error) { return rand.Float64(), nil },
	"pi":         func([]any) (any, error) { return math.Pi, nil },
	"e":          func([]any) (any, error) { return math.E, nil },
}

// s1 wraps a string transform as a scalar function (one argument).
func s1(fn func(string) string) func([]any) (any, error) {
	return func(a []any) (any, error) { return str1(a, fn) }
}

// n1 wraps a numeric transform as a scalar function (one argument), honoring the floatOnly flag.
func n1(fn func(float64) float64, floatOnly bool) func([]any) (any, error) {
	return func(a []any) (any, error) { return num1(a, fn, floatOnly) }
}

// xlist wraps a typed-list builder as a scalar function.
func xlist(kind string) func([]any) (any, error) {
	return func(a []any) (any, error) { return fnToXList(a, kind) }
}

// durIn wraps a duration-unit conversion as a scalar function.
func durIn(unit string) func([]any) (any, error) {
	return func(a []any) (any, error) { return fnDurationInUnits(a, unit) }
}

// ctxFns maps functions that require the evaluation context (temporal constructors and path endpoints).
var ctxFns = map[string]func(*EvalCtx, []any) (any, error){
	"date": fnDate, "date.transaction": fnDate, "date.statement": fnDate, "date.realtime": fnDate, "date.fromclock": fnDate,
	"datetime": fnDateTime, "zoneddatetime": fnDateTime, "datetime.transaction": fnDateTime, "datetime.statement": fnDateTime,
	"datetime.realtime": fnDateTime, "datetime.fromclock": fnDateTime,
	"localdatetime": fnLocalDateTime, "localdatetime.transaction": fnLocalDateTime, "localdatetime.statement": fnLocalDateTime,
	"localdatetime.realtime": fnLocalDateTime, "localdatetime.fromclock": fnLocalDateTime,
	"time": fnTime, "zonedtime": fnTime, "time.transaction": fnTime, "time.statement": fnTime,
	"time.realtime": fnTime, "time.fromclock": fnTime,
	"localtime": fnLocalTime, "localtime.transaction": fnLocalTime, "localtime.statement": fnLocalTime,
	"localtime.realtime": fnLocalTime, "localtime.fromclock": fnLocalTime,
	"duration": fnDuration, "duration.transaction": fnDuration, "duration.statement": fnDuration,
	"endnode": fnEndNode, "startnode": fnStartNode,
}

// evalCall evaluates a scalar (non-aggregate) function call.
func evalCall(r row, c *EvalCtx, call CallExpr) (any, error) {
	name := call.Name
	if aggFunctions[name] {
		if c.aggResolver != nil {
			return c.aggResolver(call)
		}
		return nil, fmt.Errorf("cypher: aggregate function %s() is only valid in RETURN/WITH", name)
	}
	if call.Star || call.Distinct {
		return nil, fmt.Errorf("cypher: %s() does not accept * or DISTINCT", name)
	}
	if name == "exists" {
		if len(call.Args) != 1 {
			return nil, fmt.Errorf("cypher: exists() takes exactly one argument")
		}
		return evalExists(r, c, ExistsExpr{Arg: call.Args[0]})
	}
	// Reuse a per-depth argument buffer instead of allocating a fresh slice on every call evaluation (hot path). Nested calls use
	// deeper slots, so this cannot alias another live frame's arguments.
	depth := c.callDepth
	c.callDepth++
	args := c.argBuf(depth, len(call.Args))
	defer func() { c.callDepth = depth }()
	for i := range call.Args {
		v, err := evalExpr(r, c, call.Args[i])
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	switch name {
	case "timestamp":
		return c.now.UnixMilli(), nil
	case "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate":
		return fnTruncate(args, name)
	case "all", "any", "none", "single":
		return nil, fmt.Errorf("cypher: %s() requires the IN ... WHERE form", name)
	}
	if f, ok := ctxFns[name]; ok {
		return f(c, args)
	}
	if f, ok := scalarFns[name]; ok {
		return f(args)
	}
	return nil, fmt.Errorf("cypher: unknown function %q()", name)
}

// evalListComp evaluates a list comprehension.
func evalListComp(r row, c *EvalCtx, lc ListCompExpr) (any, error) {
	list, err := evalExpr(r, c, lc.In)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	lv, ok := list.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: IN operand of comprehension is not a list: %s", describe(list))
	}
	out := make([]any, 0, len(lv))
	for _, item := range lv {
		sub := cloneRow(r)
		sub[lc.Var] = item
		if lc.Where != nil {
			w, err := evalExpr(sub, c, lc.Where)
			if err != nil {
				return nil, err
			}
			b, err := boolVal(w)
			if err != nil {
				return nil, err
			}
			if !b {
				continue
			}
		}
		var val any = item
		if lc.Result != nil {
			val, err = evalExpr(sub, c, lc.Result)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, val)
	}
	return out, nil
}

// evalPatternComp evaluates a pattern comprehension.
func evalPatternComp(r row, c *EvalCtx, pc PatternCompExpr) (any, error) {
	frames := matchPattern(c.g, c, []row{r}, pc.Pattern)
	var out []any
	for _, fr := range frames {
		if pc.Pattern.PathVar != "" {
			fr.r[pc.Pattern.PathVar] = PathValue(append([]any(nil), fr.path...))
		}
		if pc.Where != nil {
			w, err := evalExpr(fr.r, c, pc.Where)
			if err != nil {
				return nil, err
			}
			b, err := boolVal(w)
			if err != nil {
				return nil, err
			}
			if !b {
				continue
			}
		}
		if pc.Result != nil {
			v, err := evalExpr(fr.r, c, pc.Result)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		} else {
			out = append(out, PathValue(append([]any(nil), fr.path...)))
		}
	}
	return out, nil
}

// evalPredCall evaluates all/any/none/single(x IN list WHERE p).
func evalPredCall(r row, c *EvalCtx, pc PredCallExpr) (any, error) {
	list, err := evalExpr(r, c, pc.List)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	lv, ok := list.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: %s() IN operand is not a list", pc.Name)
	}
	// Evaluate every predicate to a tri-state (true / false / null) so the
	// quantifiers honour Cypher three-valued logic, e.g. all(x IN [null] WHERE x)
	// is null rather than true.
	trueCount, falseCount, nullCount := 0, 0, 0
	for _, item := range lv {
		sub := cloneRow(r)
		sub[pc.Var] = item
		if pc.Where == nil {
			trueCount++
			continue
		}
		w, err := evalExpr(sub, c, pc.Where)
		if err != nil {
			return nil, err
		}
		if w == nil {
			nullCount++
			continue
		}
		b, err := boolVal(w)
		if err != nil {
			return nil, err
		}
		if b {
			trueCount++
		} else {
			falseCount++
		}
	}
	switch pc.Name {
	case "all": // true iff no false; null iff some null and rest true
		if falseCount > 0 {
			return false, nil
		}
		if nullCount > 0 {
			return nil, nil
		}
		return true, nil
	case "any": // true iff any true; null iff no true but some null
		if trueCount > 0 {
			return true, nil
		}
		if nullCount > 0 {
			return nil, nil
		}
		return false, nil
	case "none": // true iff all false; null iff no true but some null
		if trueCount > 0 {
			return false, nil
		}
		if nullCount > 0 {
			return nil, nil
		}
		return true, nil
	case "single": // exactly one true with all others definitively false
		if trueCount >= 2 {
			return false, nil
		}
		if nullCount > 0 {
			return nil, nil
		}
		return trueCount == 1, nil
	}
	return nil, fmt.Errorf("cypher: unknown predicate %q()", pc.Name)
}

// ---- scalar function implementations ----

func fnID(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: id() takes exactly one argument")
	}
	switch el := args[0].(type) {
	case *graph.Node:
		return int64(el.ID), nil
	case *graph.Relationship:
		return int64(el.ID), nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("cypher: id() requires a node or relationship, got %s", describe(args[0]))
}

func fnType(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: type() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	rel, ok := args[0].(*graph.Relationship)
	if !ok {
		return nil, fmt.Errorf("cypher: type() requires a relationship, got %s", describe(args[0]))
	}
	// A relationship's type is immutable metadata and survives deletion.
	return rel.Type, nil
}

func fnLabels(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: labels() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	n, ok := args[0].(*graph.Node)
	if !ok {
		return nil, fmt.Errorf("cypher: labels() requires a node, got %s", describe(args[0]))
	}
	if n.Deleted {
		return nil, fmt.Errorf("cypher: labels() cannot be used on a deleted node")
	}
	out := make([]any, len(n.Labels))
	for i := range n.Labels {
		out[i] = n.Labels[i]
	}
	return out, nil
}

func fnKeys(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: keys() takes exactly one argument")
	}
	var keys []string
	switch v := args[0].(type) {
	case *graph.Node:
		for k := range v.Props {
			keys = append(keys, k)
		}
	case *graph.Relationship:
		for k := range v.Props {
			keys = append(keys, k)
		}
	case map[string]any:
		for k := range v {
			keys = append(keys, k)
		}
	case nil:
		return nil, nil
	default:
		return nil, fmt.Errorf("cypher: keys() requires a node, relationship, or map, got %s", describe(args[0]))
	}
	sort.Strings(keys)
	out := make([]any, len(keys))
	for i := range keys {
		out[i] = keys[i]
	}
	return out, nil
}

func fnProperties(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: properties() takes exactly one argument")
	}
	switch v := args[0].(type) {
	case *graph.Node:
		m := make(map[string]any, len(v.Props))
		for k, val := range v.Props {
			m[k] = val
		}
		return m, nil
	case *graph.Relationship:
		m := make(map[string]any, len(v.Props))
		for k, val := range v.Props {
			m[k] = val
		}
		return m, nil
	case map[string]any:
		return v, nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("cypher: properties() requires a node, relationship, or map, got %s", describe(args[0]))
}

func fnNodes(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: nodes() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	p, ok := args[0].(PathValue)
	if !ok {
		return nil, fmt.Errorf("cypher: nodes() requires a path, got %s", describe(args[0]))
	}
	out := make([]any, 0, len(p)/2)
	for i := 0; i < len(p); i += 2 {
		out = append(out, p[i])
	}
	return out, nil
}

func fnRelationships(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: relationships() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	p, ok := args[0].(PathValue)
	if !ok {
		return nil, fmt.Errorf("cypher: relationships() requires a path, got %s", describe(args[0]))
	}
	out := make([]any, 0, len(p)/2)
	for i := 1; i < len(p); i += 2 {
		out = append(out, p[i])
	}
	return out, nil
}

func fnLength(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: length() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case PathValue:
		return int64(len(v) / 2), nil
	case string:
		return int64(len(v)), nil
	}
	return nil, fmt.Errorf("cypher: length() requires a path or string, got %s", describe(args[0]))
}

func fnSize(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: size() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case []any:
		return int64(len(v)), nil
	case string:
		return int64(len(v)), nil
	case map[string]any:
		return int64(len(v)), nil
	}
	return nil, fmt.Errorf("cypher: size() requires a list, string, or map, got %s", describe(args[0]))
}

func fnHead(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: head() takes exactly one argument")
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list[0], nil
}

func fnLast(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: last() takes exactly one argument")
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list[len(list)-1], nil
}

func fnTail(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: tail() takes exactly one argument")
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	if len(list) <= 1 {
		return []any{}, nil
	}
	return list[1:], nil
}

func fnReverse(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: reverse() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	if s, ok := args[0].(string); ok {
		runes := []rune(s)
		for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
			runes[i], runes[j] = runes[j], runes[i]
		}
		return string(runes), nil
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	out := make([]any, len(list))
	for i := range list {
		out[len(list)-1-i] = list[i]
	}
	return out, nil
}

func fnRange(args []any) (any, error) {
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
			out = append(out, i)
		}
	} else {
		for i := start; i >= end; i += step {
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

func fnCollDistinct(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	seen := map[string]bool{}
	out := make([]any, 0, len(list))
	for _, v := range list {
		key := sortKeysString([]any{v})
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, v)
	}
	return out, nil
}

func fnCollFlatten(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	var out []any
	for _, v := range list {
		if sub, ok := v.([]any); ok {
			out = append(out, sub...)
		} else {
			out = append(out, v)
		}
	}
	return out, nil
}

func fnCollIndexOf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: collIndexOf() takes two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: collIndexOf() requires a list")
	}
	for i, v := range list {
		if valuesEqual(v, args[1]) {
			return int64(i + 1), nil
		}
	}
	return nil, nil
}

func fnCollInsert(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: collInsert() takes three arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: collInsert() requires a list")
	}
	idx, ok := args[1].(int64)
	if !ok {
		return nil, fmt.Errorf("cypher: collInsert() index must be an integer")
	}
	pos := int(idx)
	out := make([]any, 0, len(list)+1)
	if pos <= 0 {
		pos = 0
	} else if pos > len(list) {
		pos = len(list)
	}
	out = append(out, list[:pos]...)
	out = append(out, args[2])
	out = append(out, list[pos:]...)
	return out, nil
}

func fnCollRemove(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: collRemove() takes two arguments")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: collRemove() requires a list")
	}
	idx, ok := args[1].(int64)
	if !ok {
		return nil, fmt.Errorf("cypher: collRemove() index must be an integer")
	}
	pos := int(idx)
	if pos < 0 {
		pos += len(list)
	}
	if pos < 0 || pos >= len(list) {
		return list, nil
	}
	out := make([]any, 0, len(list)-1)
	out = append(out, list[:pos]...)
	out = append(out, list[pos+1:]...)
	return out, nil
}

func fnCollMax(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	return listMinMax(list, true)
}

func fnCollMin(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	return listMinMax(list, false)
}

func listMinMax(list []any, max bool) (any, error) {
	if len(list) == 0 {
		return nil, nil
	}
	best := list[0]
	for _, v := range list[1:] {
		cmp, err := compareTernary(v, best)
		if err != nil {
			return nil, err
		}
		if (max && cmp > 0) || (!max && cmp < 0) {
			best = v
		}
	}
	return best, nil
}

func fnCollSort(args []any) (any, error) {
	list, err := asListArg(args)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	out := append([]any(nil), list...)
	var sortErr error
	sort.SliceStable(out, func(i, j int) bool {
		if sortErr != nil {
			return false
		}
		cmp, err := compareTotal(out[i], out[j])
		if err != nil {
			sortErr = err
			return false
		}
		return cmp < 0
	})
	if sortErr != nil {
		return nil, sortErr
	}
	return out, nil
}

func fnNullIf(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: nullIf() takes two arguments")
	}
	if valuesEqual(args[0], args[1]) {
		return nil, nil
	}
	return args[0], nil
}

func fnElementID(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: elementId() takes one argument")
	}
	switch t := args[0].(type) {
	case *graph.Node:
		return fmt.Sprintf("%d", t.ID), nil
	case *graph.Relationship:
		return fmt.Sprintf("%d", t.ID), nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("cypher: elementId() requires a node or relationship")
}

func fnEndNode(c *EvalCtx, args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: endNode() takes one argument")
	}
	rel, ok := args[0].(*graph.Relationship)
	if !ok {
		if args[0] == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("cypher: endNode() requires a relationship")
	}
	return c.g.Node(rel.End), nil
}

func fnStartNode(c *EvalCtx, args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: startNode() takes one argument")
	}
	rel, ok := args[0].(*graph.Relationship)
	if !ok {
		if args[0] == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("cypher: startNode() requires a relationship")
	}
	return c.g.Node(rel.Start), nil
}

func fnValueType(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: valueType() takes one argument")
	}
	return valueTypeName(args[0]), nil
}

func valueTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NULL"
	case bool:
		return "BOOLEAN"
	case int64:
		return "INTEGER"
	case float64:
		return "FLOAT"
	case string:
		return "STRING"
	case []any:
		return "LIST OF ANY?"
	case map[string]any:
		return "MAP"
	case *graph.Node:
		return "NODE"
	case *graph.Relationship:
		return "RELATIONSHIP"
	case PathValue:
		return "PATH"
	case DateValue:
		return "DATE"
	case DateTimeValue, LocalDateTimeValue:
		return "DATETIME"
	case TimeValue, LocalTimeValue:
		return "TIME"
	case DurationValue:
		return "DURATION"
	case PointValue:
		return "POINT"
	}
	return "ANY?"
}

func fnDistance(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: distance() takes two arguments")
	}
	p1, ok1 := args[0].(PointValue)
	p2, ok2 := args[1].(PointValue)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: distance() requires two points")
	}
	dx, dy := p1.X-p2.X, p1.Y-p2.Y
	return math.Sqrt(dx*dx + dy*dy), nil
}

func fnWithinBBox(args []any) (any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("cypher: withinBBox() takes three arguments")
	}
	pt, ok := args[0].(PointValue)
	ll, ok1 := args[1].(PointValue)
	ur, ok2 := args[2].(PointValue)
	if !ok || !ok1 || !ok2 {
		return nil, fmt.Errorf("cypher: withinBBox() requires three points")
	}
	return pt.X >= ll.X && pt.X <= ur.X && pt.Y >= ll.Y && pt.Y <= ur.Y, nil
}

// absoluteDays returns the proleptic Gregorian day number (days since 0001-01-01) for
// a calendar date, valid across the full supported year range without overflow.
// absoluteDays returns the proleptic Gregorian day number for a calendar date using the
// standard civil-days algorithm, valid across the full supported year range. Only
// differences of two results are meaningful.
func absoluteDays(year int, mo time.Month, day int) int64 {
	y := int64(year)
	m := int64(mo)
	d := int64(day)
	if m <= 2 {
		y--
	}
	era := floorDivInt64(y, 400)
	yoe := y - era*400 // year of era, in [0, 399]
	var moff int64
	if mo > 2 {
		moff = m - 3
	} else {
		moff = m + 9
	}
	doy := (153*moff+2)/5 + d - 1 // day of year, in [0, 365]
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe
}

// clockSeconds returns the whole seconds since midnight for a time value.
func clockSeconds(t *time.Time) int64 {
	h, mi, se := t.Clock()
	return int64(h)*3600 + int64(mi)*60 + int64(se)
}

// floorDivInt64 returns the floored quotient of a/b (b nonzero).
func floorDivInt64(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// fnDurationInUnits converts a duration to a total count in the given unit.
// It accepts one duration or two temporal values (computing the duration
// between them first).
func fnDurationInUnits(args []any, unit string) (any, error) {
	if len(args) == 2 {
		// duration.inXxx(a, b) with two temporal values computes the duration
		// between them and represents it in the given unit (as a duration, not
		// a numeric count).
		a := temporalTime(args[0])
		b := temporalTime(args[1])
		if args[0] == nil || args[1] == nil {
			return nil, nil // null propagates for the two-argument form
		}
		if a == nil || b == nil {
			return nil, fmt.Errorf("cypher: duration.in%s() requires temporal values", unit)
		}
		a, b = alignTimeDates(args[0], args[1], a, b)
		a, b = alignZones(args, a, b)
		// Total elapsed whole seconds computed via absolute day counts so spans far
		// beyond time.Duration's range (e.g. +/-999999999 years) do not overflow. Read
		// the components in UTC: after alignment both instants are comparable and a
		// location-relative Date()/Clock() would miscount across zone/DST boundaries.
		au, bu := a.UTC(), b.UTC()
		ay, amo, ad := au.Date()
		by, bmo, bd := bu.Date()
		dayDelta := absoluteDays(by, bmo, bd) - absoluteDays(ay, amo, ad)
		clka := clockSeconds(&au)
		clkb := clockSeconds(&bu)
		totalSecs := dayDelta*86400 + (clkb - clka)
		fracNanos := int64(bu.Nanosecond()) - int64(au.Nanosecond())
		// Times have no date component, so calendar units are zero for them.
		hasDate := hasDateComponents(args[0]) && hasDateComponents(args[1])
		switch unit {
		case "months":
			if !hasDate {
				return DurationValue{}, nil
			}
			// Months between, reusing duration.between's alignment and sign handling.
			dv, err := fnDurationBetween(args)
			if err != nil {
				return nil, err
			}
			if d, okk := dv.(DurationValue); okk {
				return DurationValue{Months: d.Months}, nil
			}
			return DurationValue{}, nil
		case "days":
			if !hasDate {
				return DurationValue{}, nil
			}
			// Whole days between (calendar-aware); truncate toward zero to match Neo4j.
			days := totalSecs / 86400
			return DurationValue{Days: days}, nil
		default: // seconds and sub-units (large-safe)
			dv := DurationValue{Seconds: totalSecs, Nanos: fracNanos}
			if dv.Nanos < 0 {
				dv.Nanos += 1_000_000_000
				dv.Seconds--
			}
			return dv, nil
		}
	}
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: duration.in%s() takes one or two arguments", unit)
	}
	if args[0] == nil {
		return nil, nil
	}
	d, ok := args[0].(DurationValue)
	if !ok {
		return nil, fmt.Errorf("cypher: duration.in%s() requires a duration, got %s", unit, describe(args[0]))
	}
	totalSeconds := d.Seconds
	if d.Nanos > 0 {
		totalSeconds += 1 // round fractional seconds up for inXxx units
	}
	switch unit {
	case "seconds":
		return d.Months*2629746 + d.Days*86400 + totalSeconds, nil
	case "milliseconds":
		return d.Months*2629746000 + d.Days*86400000 + totalSeconds*1000, nil
	case "microseconds":
		return d.Months*2629746000000 + d.Days*86400000000 + totalSeconds*1000000, nil
	case "nanoseconds":
		return d.Months*2629746000000000 + d.Days*86400000000000 + totalSeconds*1000000000 + d.Nanos, nil
	case "days":
		return d.Days + (d.Seconds / 86400) + (d.Months * 30), nil
	case "hours":
		return d.Months*730 + d.Days*24 + (d.Seconds / 3600), nil
	case "minutes":
		return d.Months*43829 + d.Days*1440 + (d.Seconds / 60), nil
	case "months":
		return d.Months + d.Days/30 + d.Seconds/2629746, nil
	case "quarters":
		return d.Months/3 + d.Days/90 + d.Seconds/7889238, nil
	case "weeks":
		return d.Days/7 + d.Months/4 + d.Seconds/604800, nil
	case "years":
		return d.Months/12 + d.Days/365 + d.Seconds/31556952, nil
	}
	return nil, fmt.Errorf("cypher: unknown duration unit %q", unit)
}

// alignTimeDates aligns a bare-time operand's date to the other operand's
// date so duration.between(date, localtime) yields a time-of-day difference.
func alignTimeDates(aArg, bArg any, a, b *time.Time) (*time.Time, *time.Time) {
	switch aArg.(type) {
	case TimeValue, LocalTimeValue:
		if bt := temporalTime(bArg); bt != nil {
			y, m, d := bt.Date()
			na := time.Date(y, m, d, a.Hour(), a.Minute(), a.Second(), a.Nanosecond(), a.Location())
			return &na, b
		}
	case DateValue, DateTimeValue, LocalDateTimeValue:
		if bt := temporalTime(bArg); bt != nil {
			switch bArg.(type) {
			case TimeValue, LocalTimeValue:
				y, m, d := a.Date()
				nb := time.Date(y, m, d, bt.Hour(), bt.Minute(), bt.Second(), bt.Nanosecond(), bt.Location())
				return a, &nb
			}
		}
	}
	return a, b
}

// isZoned reports whether a temporal value carries a zone offset.
func isZoned(v any) bool {
	switch v.(type) {
	case TimeValue, DateTimeValue:
		return true
	}
	return false
}

// wallClock rebuilds a time as if its wall-clock components were in UTC
// (ignoring any zone offset).
// hasDateComponents reports whether a temporal value carries a date part
// (as opposed to a bare time-of-day).
func hasDateComponents(v any) bool {
	switch v.(type) {
	case TimeValue, LocalTimeValue:
		return false
	}
	return true
}

// alignZones normalizes the two operands of a duration computation so that
// .Sub() yields Neo4j's elapsed time: two zoned values compare by absolute
// instant; exactly one zoned interprets the naive operand in the zoned
// operand's location (capturing any DST shift); otherwise wall clocks.
func alignZones(args []any, a, b *time.Time) (*time.Time, *time.Time) {
	if isZoned(args[0]) && isZoned(args[1]) {
		na, nb := a.UTC(), b.UTC()
		return &na, &nb
	}
	if isZoned(args[0]) != isZoned(args[1]) {
		var loc *time.Location
		if isZoned(args[0]) {
			loc = a.Location()
		} else {
			loc = b.Location()
		}
		if isZoned(args[1]) {
			na := reinterpretWallClock(*a, loc)
			return &na, b
		}
		nb := reinterpretWallClock(*b, loc)
		return a, &nb
	}
	// Neither operand is zoned: the wall clocks are already comparable.
	return a, b
}

// fnDateTimeFromEpoch builds a UTC zoned date-time from epoch seconds and nanoseconds:
// datetime.fromepoch(seconds, nanos).
func fnDateTimeFromEpoch(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: fromepoch() takes two arguments")
	}
	sec := toInt64OrFloat0(args[0])
	nsec := toInt64OrFloat0(args[1])
	return DateTimeValue{t: time.Unix(sec, nsec).UTC()}, nil
}

// fnDateTimeFromEpochMillis builds a UTC zoned date-time from epoch milliseconds:
// datetime.fromepochmillis(millis).
func fnDateTimeFromEpochMillis(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: fromepochmillis() takes one argument")
	}
	millis := toInt64OrFloat0(args[0])
	sec, nsec := millis/1e3, (millis%1e3)*1e6
	if nsec < 0 {
		nsec += 1e9
		sec--
	}
	return DateTimeValue{t: time.Unix(sec, nsec).UTC()}, nil
}

// toInt64OrFloat0 coerces an integer or integral float argument to int64.
func toInt64OrFloat0(v any) int64 {
	if iv, ok := v.(int64); ok {
		return iv
	}
	if fv, ok := v.(float64); ok {
		return int64(fv)
	}
	return 0
}

func fnDurationBetween(args []any) (any, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("cypher: duration.between() requires two arguments")
	}
	for _, v := range args {
		if v != nil && temporalTime(v) == nil {
			return nil, fmt.Errorf("cypher: duration.between() requires two temporal values, got %s and %s", describe(args[0]), describe(args[1]))
		}
	}
	a := temporalTime(args[0])
	b := temporalTime(args[1])
	if a == nil || b == nil {
		return nil, nil // at least one operand is null -> propagate null
	}
	// Use calendar units (years/months/days) for all between computations, but
	// keep a pure sub-second difference fractional (e.g. PT-0.001S), and a pure
	// time difference when both operands share the same calendar date.
	a, b = alignTimeDates(args[0], args[1], a, b)
	a, b = alignZones(args, a, b)
	d := b.Sub(*a)
	neg := d < 0
	if neg {
		d = -d
	}
	if d < time.Second {
		totalNanos := d.Nanoseconds()
		sec := totalNanos / 1e9
		nanos := totalNanos % 1e9
		if neg {
			sec = -sec
			nanos = -nanos
		}
		return DurationValue{Seconds: sec, Nanos: nanos}, nil
	}
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	if ay == by && am == bm && ad == bd {
		// Same date: represent as pure seconds (no day/month borrowing).
		sec := int64(d / time.Second)
		nanos := int64(d % time.Second)
		if neg {
			sec = -sec
			nanos = -nanos
		}
		return DurationValue{Seconds: sec, Nanos: nanos}, nil
	}
	// Normalize the positive difference, then negate all components when the
	// direction is reversed (Neo4j keeps the positive shape and flips signs).
	pa, pb := *a, *b
	if neg {
		pa, pb = pb, pa
	}
	c := calendarDuration(pa, pb)
	if neg {
		c.Months = -c.Months
		c.Days = -c.Days
		c.Seconds = -c.Seconds
		c.Nanos = -c.Nanos
		// Keep the fractional part in [0, 1e9): -86399.9s -> -86400s + 0.1s.
		for c.Nanos < 0 {
			c.Nanos += 1000000000
			c.Seconds--
		}
	}
	return c, nil
}

// calendarDuration computes the duration between two instants in calendar
// units (years, months, days, then clock components), like Neo4j.
func calendarDuration(a, b time.Time) DurationValue {
	y1, m1, d1 := a.Date()
	y2, m2, d2 := b.Date()
	years := y2 - y1
	months := int(m2) - int(m1)
	days := int(d2 - d1)
	// Normalize days into months (borrowing from the previous month).
	for days < 0 {
		months--
		days += daysInMonth(y1+years+1, m1)
	}
	for months < 0 {
		months += 12
		years--
	}
	h1, mi1, s1 := a.Clock()
	h2, mi2, s2 := b.Clock()
	secs := (h2-h1)*3600 + (mi2-mi1)*60 + (s2 - s1)
	nanos := b.Nanosecond() - a.Nanosecond()
	for nanos < 0 {
		nanos += 1000000000
		secs--
	}
	for secs < 0 {
		secs += 86400
		days--
	}
	// Re-normalize days after clock borrows.
	for days < 0 {
		months--
		days += daysInMonth(y1+years+1, m1)
	}
	for months < 0 {
		months += 12
		years--
	}
	return DurationValue{Months: int64(years*12 + months), Days: int64(days), Seconds: int64(secs), Nanos: int64(nanos)}
}

func daysInMonth(year int, m time.Month) int {
	return time.Date(year, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func fnToXList(args []any, kind string) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: to%sList() takes one argument", kind)
	}
	if args[0] == nil {
		return nil, nil
	}
	list, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: to%sList() requires a list", kind)
	}
	out := make([]any, len(list))
	for i, v := range list {
		conv, err := convertValue(v, kind)
		if err != nil {
			return nil, err
		}
		out[i] = conv
	}
	return out, nil
}

func convertValue(v any, kind string) (any, error) {
	switch kind {
	case "boolean":
		switch t := v.(type) {
		case bool:
			return t, nil
		case string:
			b, _ := fnToBoolean([]any{t})
			return b, nil
		case int64:
			if t == 0 {
				return false, nil
			}
			if t == 1 {
				return true, nil
			}
		}
		return nil, fmt.Errorf("cypher: cannot convert to boolean")
	case "float":
		f, ok := toFloat(v)
		if !ok {
			return nil, fmt.Errorf("cypher: cannot convert to float")
		}
		return f, nil
	case "integer":
		switch t := v.(type) {
		case int64:
			return t, nil
		case float64:
			return int64(t), nil
		case string:
			i, _ := fnToInteger([]any{t})
			if i == nil {
				return nil, fmt.Errorf("cypher: cannot convert to integer")
			}
			return i, nil
		}
		return nil, fmt.Errorf("cypher: cannot convert to integer")
	case "string":
		return neo4jStringify(v), nil
	}
	return nil, fmt.Errorf("cypher: unknown conversion %q", kind)
}

func asListArg(args []any) ([]any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: function takes one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	l, ok := args[0].([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: expected a list, got %s", describe(args[0]))
	}
	return l, nil
}

// fnTruncate truncates a temporal value to a unit: date.truncate('day', v)
// or date.truncate('year', v, {day: 2}) with component overrides.
func fnTruncate(args []any, fname string) (any, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, fmt.Errorf("cypher: truncate() takes two or three arguments")
	}
	unit, ok := args[0].(string)
	if !ok {
		return nil, fmt.Errorf("cypher: truncate() unit must be a string")
	}
	unit = strings.ToLower(unit)
	var overrides map[string]any
	if len(args) == 3 {
		m, ok := args[2].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("cypher: truncate() third argument must be a map")
		}
		overrides = m
	}
	var t time.Time
	switch v := args[1].(type) {
	case DateValue:
		t = v.t
	case LocalDateTimeValue:
		t = v.t
	case DateTimeValue:
		t = v.t
	case TimeValue:
		t = v.t
	case LocalTimeValue:
		t = v.t
	case nil:
		return nil, nil
	default:
		return nil, fmt.Errorf("cypher: truncate() requires a temporal value")
	}
	// A timezone override reinterprets the wall-clock components in the target
	// zone BEFORE truncation, so the result is midnight in that zone.
	if tz, ok := overrides["timezone"]; ok {
		if s, ok := tz.(string); ok {
			if loc, okk := timezoneFromMap(map[string]any{"timezone": s}); okk {
				y, m, d := t.Date()
				hh, mm, ss := t.Clock()
				t = time.Date(y, m, d, hh, mm, ss, t.Nanosecond(), loc)
			}
		}
	}
	tr := truncateTime(t, unit)
	if len(overrides) > 0 {
		y, m, d := tr.Date()
		hh, mm, ss := tr.Clock()
		if v, okk := intVal(overrides["year"]); okk {
			y = int(v)
		}
		if v, okk := intVal(overrides["month"]); okk {
			m = time.Month(int(v))
		}
		if v, okk := intVal(overrides["day"]); okk {
			d = int(v)
		}
		if v, okk := intVal(overrides["hour"]); okk {
			hh = int(v)
		}
		if v, okk := intVal(overrides["minute"]); okk {
			mm = int(v)
		}
		if v, okk := intVal(overrides["second"]); okk {
			ss = int(v)
		}
		nanos := tr.Nanosecond()
		if v, okk := intVal(overrides["nanosecond"]); okk {
			nanos += int(v)
		}
		if v, okk := intVal(overrides["microsecond"]); okk {
			nanos += int(v) * 1000
		}
		if v, okk := intVal(overrides["millisecond"]); okk {
			nanos += int(v) * 1000000
		}
		tr = time.Date(y, m, d, hh, mm, ss, nanos, tr.Location())
		if dow, okk := intVal(overrides["dayOfWeek"]); okk && dow >= 1 && dow <= 7 {
			// Move to the given ISO day-of-week within the truncated week.
			cur := (int(tr.Weekday())+6)%7 + 1
			tr = tr.AddDate(0, 0, int(dow)-cur)
		}
	}
	// The return type is determined by the function name, not the input:
	// date.truncate -> DateValue, datetime.truncate -> DateTimeValue, etc.
	switch fname {
	case "date.truncate":
		return DateValue{t: tr}, nil
	case "datetime.truncate":
		return DateTimeValue{t: tr}, nil
	case "localdatetime.truncate":
		return LocalDateTimeValue{t: tr}, nil
	case "time.truncate":
		return TimeValue{t: tr}, nil
	case "localtime.truncate":
		return LocalTimeValue{t: tr}, nil
	}
	return nil, nil
}

func truncateTime(t time.Time, unit string) time.Time {
	y, m, d := t.Date()
	switch unit {
	case "millennium":
		return time.Date((y/1000)*1000, 1, 1, 0, 0, 0, 0, t.Location())
	case "century":
		return time.Date((y/100)*100, 1, 1, 0, 0, 0, 0, t.Location())
	case "decade":
		return time.Date((y/10)*10, 1, 1, 0, 0, 0, 0, t.Location())
	case "weekyear", "weekYear":
		// Monday of ISO week 1 of the ISO week-numbering year, at midnight in
		// the value's own zone (not an instant conversion).
		w := isoWeekDate(isoYear(t), 1, 1)
		yy, mm, dd := w.Date()
		return time.Date(yy, mm, dd, 0, 0, 0, 0, t.Location())
	case "year":
		return time.Date(y, 1, 1, 0, 0, 0, 0, t.Location())
	case "quarter":
		q := ((int(m) - 1) / 3) * 3
		return time.Date(y, time.Month(q+1), 1, 0, 0, 0, 0, t.Location())
	case "month":
		return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
	case "week":
		// Monday of the ISO week.
		wd := int(t.Weekday())
		if wd == 0 {
			wd = 7
		}
		mon := t.AddDate(0, 0, -(wd - 1))
		yy, mm, dd := mon.Date()
		return time.Date(yy, mm, dd, 0, 0, 0, 0, t.Location())
	case "day":
		return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	case "hour":
		return time.Date(y, m, d, t.Hour(), 0, 0, 0, t.Location())
	case "minute":
		return time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, t.Location())
	case "second":
		return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), 0, t.Location())
	case "millisecond":
		return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), (t.Nanosecond()/1e6)*1e6, t.Location())
	case "microsecond":
		return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), (t.Nanosecond()/1e3)*1e3, t.Location())
	}
	return t
}

func asList(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: expected a list, got %s", describe(v))
	}
	return l, nil
}
