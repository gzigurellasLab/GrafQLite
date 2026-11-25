package cypher

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
)

// PathValue is a concrete graph path: alternating *graph.Node and
// *graph.Relationship values.
type PathValue []any

// aggFunctions are aggregate functions handled at the projection level.
var aggFunctions = map[string]bool{
	"count": true, "sum": true, "avg": true, "min": true, "max": true, "collect": true,
	"stddev": true, "stddevp": true, "stdev": true, "stdevp": true,
	"stdev_samp": true, "stdev_pop": true,
	"percentilecont": true, "percentiledisc": true, "percentile_cont": true, "percentile_disc": true,
	"collectlist": true, "collect_list": true,
}

// scalarFns maps context-free scalar function names to implementations for O(1) dispatch in evalCall. Parametrized helpers
// (str1, num1, fnToXList, fnDurationInUnits) are wrapped via small factories so the table stays flat and readable.
var scalarFns = map[string]func([]any) (any, error){
	"id": fnID, "type": fnType, "labels": fnLabels, "keys": fnKeys, "properties": fnProperties,
	"property_exists": fnPropertyExists,
	"nodes":           fnNodes, "relationships": fnRelationships, "length": fnLength, "size": fnSize,
	"vector.similarity.cosine": fnVectorSimilarityCosine, "vector.similarity.euclidean": fnVectorSimilarityEuclidean,
	"path_length":            fnPathLength,
	"cardinality":            fnCardinality,
	"vector":                 fnVector,
	"vector_dimension_count": fnVectorDimensionCount, "vector_distance": fnVectorDistance, "vector_norm": fnVectorNorm,
	"head": fnHead, "last": fnLast, "tail": fnTail, "reverse": fnReverse,
	"coalesce": fnCoalesce, "celldistinct": fnCollDistinct, "celldistinctalias": fnCollDistinct, "coll.distinct": fnCollDistinct,
	"collflatten": fnCollFlatten, "coll.flatten": fnCollFlatten,
	"collindexof": fnCollIndexOf, "coll.indexof": fnCypherCollIndexOf,
	"collinsert": fnCollInsert, "coll.insert": fnCypherCollInsert,
	"collmax": fnCollMax, "coll.max": fnCypherCollMax, "collmin": fnCollMin, "coll.min": fnCypherCollMin,
	"collremove": fnCollRemove, "coll.remove": fnCypherCollRemove,
	"collsort": fnCollSort, "coll.sort": fnCollSort,
	"nullif": fnNullIf, "valuetype": fnValueType, "distance": fnDistance, "point.distance": fnDistance,
	"withinbbox": fnWithinBBox, "point.withinbbox": fnWithinBBox, "isempty": fnIsEmpty, "btrim": fnBTrim,
	"stringindexof": fnStringIndexOf, "stringjoin": fnStringJoin, "stringregexreplace": fnStringRegexReplace,
	"string.indexof": fnCypherStringIndexOf, "string.join": fnCypherStringJoin, "string.regexreplace": fnStringRegexReplace,
	"substring": fnSubstring, "split": fnSplit, "replace": fnReplace, "tostring": fnToString,
	"tostringornull": fnToStringOrNull, "tointeger": fnToInteger, "tointegerornull": fnToIntegerOrNull,
	"tofloat": fnToFloat, "tofloatornull": fnToFloatOrNull, "toboolean": fnToBoolean,
	"tobooleanornull": fnToBooleanOrNull, "char_length": fnCharLength, "character_length": fnCharLength, "normalize": fnNormalize,
	"durationbetween": fnDurationBetween, "duration.between": fnDurationBetween, "duration_between": fnDurationBetween, "point": fnPoint,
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
	// Neo4j exposes only these temporal-difference helpers; each requires two
	// temporal arguments and returns a duration value.
	"duration.inseconds": durIn("seconds"), "duration.indays": durIn("days"), "duration.inmonths": durIn("months"),
	// Single-argument numeric functions via num1.
	"abs": n1(math.Abs, false), "ceil": n1(math.Ceil, false), "ceiling": n1(math.Ceil, false), "floor": n1(math.Floor, false),
	"sqrt": n1(math.Sqrt, true), "exp": n1(math.Exp, true), "log": n1(math.Log, true),
	"log10": n1(math.Log10, true), "sin": n1(math.Sin, true), "cos": n1(math.Cos, true),
	"tan": n1(math.Tan, true), "acos": n1(neo4jAcos, true), "asin": n1(math.Asin, true),
	"atan": n1(math.Atan, true), "cosh": n1(math.Cosh, true), "sinh": n1(math.Sinh, true),
	"tanh": n1(math.Tanh, true), "ln": n1(math.Log, true),
	"cot":      n1(func(f float64) float64 { return 1 / math.Tan(f) }, true),
	"coth":     n1(func(f float64) float64 { return 1 / math.Tanh(f) }, true),
	"haversin": n1(func(f float64) float64 { return (1 - math.Cos(f)) / 2 }, true),
	"degrees":  n1(func(f float64) float64 { return f * 180 / math.Pi }, true),
	"radians":  n1(func(f float64) float64 { return f * math.Pi / 180 }, true),
	// Zero-argument constants and generators.
	"randomuuid": func([]any) (any, error) { return randomUUID(), nil },
	"file":       func([]any) (any, error) { return nil, fmt.Errorf("cypher: file() is only available inside LOAD CSV") },
	"linenumber": func([]any) (any, error) {
		return nil, fmt.Errorf("cypher: linenumber() is only available inside LOAD CSV")
	},
	"uuid":                      fnUUID,
	"uuid.mostsignificantbits":  func(args []any) (any, error) { return fnUUIDBits(args, true) },
	"uuid.leastsignificantbits": func(args []any) (any, error) { return fnUUIDBits(args, false) },
	"rand":                      func([]any) (any, error) { return rand.Float64(), nil },
	"pi":                        func([]any) (any, error) { return math.Pi, nil },
	"e":                         func([]any) (any, error) { return math.E, nil },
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
	"graph.names": fnGraphNames, "graph.propertiesbyname": fnGraphPropertiesByName,
	"graph.byname": fnGraphReferenceUseOnly, "graph.byelementid": fnGraphReferenceUseOnly,
	"date": fnDate, "date.transaction": fnDate, "date.statement": fnDate, "date.realtime": fnDate, "date.fromclock": fnDate,
	"datetime": fnDateTime, "zoneddatetime": fnDateTime, "zoned_datetime": fnDateTime, "datetime.transaction": fnDateTime, "datetime.statement": fnDateTime,
	"datetime.realtime": fnDateTime, "datetime.fromclock": fnDateTime,
	"localdatetime": fnLocalDateTime, "local_datetime": fnLocalDateTime, "local_date_time": fnLocalDateTime, "localdatetime.transaction": fnLocalDateTime, "localdatetime.statement": fnLocalDateTime,
	"localdatetime.realtime": fnLocalDateTime, "localdatetime.fromclock": fnLocalDateTime,
	"time": fnTime, "zonedtime": fnTime, "zoned_time": fnTime, "time.transaction": fnTime, "time.statement": fnTime,
	"time.realtime": fnTime, "time.fromclock": fnTime,
	"localtime": fnLocalTime, "local_time": fnLocalTime, "localtime.transaction": fnLocalTime, "localtime.statement": fnLocalTime,
	"localtime.realtime": fnLocalTime, "localtime.fromclock": fnLocalTime,
	"duration": fnDuration, "duration.transaction": fnDuration, "duration.statement": fnDuration,
	"range":                fnRangeCtx,
	"elementid":            fnElementIDWithContext,
	"db.namefromelementid": fnDatabaseNameFromElementID,
	"endnode":              fnEndNode, "startnode": fnStartNode,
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
		if err := c.checkCancelled(); err != nil {
			return nil, err
		}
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

func evalMapComp(r row, c *EvalCtx, mc MapCompExpr) (any, error) {
	source, err := evalExpr(r, c, mc.In)
	if err != nil || source == nil {
		return nil, err
	}
	type binding struct{ key, value any }
	var bindings []binding
	if mc.KeyVar == "" {
		list, ok := source.([]any)
		if !ok {
			return nil, fmt.Errorf("cypher: IN operand of map comprehension is not a list: %s", describe(source))
		}
		bindings = make([]binding, len(list))
		for i, item := range list {
			bindings[i] = binding{value: item}
		}
	} else {
		values, ok := source.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("cypher: IN operand of map comprehension is not a map: %s", describe(source))
		}
		keys := make([]string, 0, len(values))
		for key := range values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		bindings = make([]binding, len(keys))
		for i, key := range keys {
			bindings[i] = binding{key: key, value: values[key]}
		}
	}
	out := make(map[string]any)
	for _, item := range bindings {
		if err := c.checkCancelled(); err != nil {
			return nil, err
		}
		sub := cloneRow(r)
		if mc.KeyVar != "" {
			sub[mc.KeyVar] = item.key
		}
		sub[mc.ValueVar] = item.value
		if mc.Where != nil {
			predicate, err := evalExpr(sub, c, mc.Where)
			if err != nil {
				return nil, err
			}
			matches, err := boolVal(predicate)
			if err != nil {
				return nil, err
			}
			if !matches {
				continue
			}
		}
		key, err := evalExpr(sub, c, mc.Key)
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: map comprehension key must be a STRING, got %s", describe(key))
		}
		value, err := evalExpr(sub, c, mc.Value)
		if err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, nil
}

// evalPatternComp evaluates a pattern comprehension.
func evalPatternComp(r row, c *EvalCtx, pc PatternCompExpr) (any, error) {
	frames, err := matchPattern(c.g, c, []row{r}, pc.Pattern)
	if err != nil {
		return nil, err
	}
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
