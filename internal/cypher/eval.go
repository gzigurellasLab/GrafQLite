package cypher

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/vectordb"
)

// row is one set of variable bindings, mapping variable names to values.
type row map[string]any

// Params are query parameters referenced by $name.
type Params map[string]any

// Cancellation is an optional cooperative query-cancellation hook. Protocol
// adapters can provide it through the reserved __gql.cancel parameter without
// exposing transport concerns to the evaluator.
type Cancellation interface {
	IsCancelled() bool
}

var ErrQueryTerminated = errors.New("cypher: query terminated")

// EvalCtx carries state needed to evaluate expressions: the graph (for
// pattern comprehension) and query parameters.
type EvalCtx struct {
	g      *graph.Graph
	params Params
	now    time.Time
	// matchErr carries an expression error out of the boolean matcher helpers,
	// whose public shape is intentionally a predicate.  Cypher must surface
	// errors from dynamic tokens (for example a null label), not silently turn
	// them into an empty match.
	matchErr error
	// aggResolver, when set, resolves aggregate function calls (used to
	// evaluate expressions containing aggregates during group-by projection).
	aggResolver func(call CallExpr) (any, error)
	// boundCols holds the column names of the current pipeline stage's binding, so a
	// RETURN/WITH * can still declare its output columns when there are zero rows.
	boundCols []string
	// callDepth tracks evalCall nesting depth; argScratch[d] is a reusable argument buffer at that depth, avoiding a fresh slice
	// allocation on every function-call evaluation (a hot path). Buffers are indexed by depth so nested calls never alias one another.
	callDepth  int
	argScratch [][]any
}

func (c *EvalCtx) recordMatchError(err error) {
	if c.matchErr == nil {
		c.matchErr = err
	}
}

func NewEvalCtx(g *graph.Graph, p Params) *EvalCtx { return &EvalCtx{g: g, params: p, now: time.Now()} }

func (c *EvalCtx) checkCancelled() error {
	if token, ok := c.params["__gql.cancel"].(Cancellation); ok && token.IsCancelled() {
		return ErrQueryTerminated
	}
	return nil
}

// argBuf returns a reusable argument scratch slice at the given call depth, growing it only when needed. Callers fill every element
// before use; stale tail elements beyond len are invisible to consumers of the returned slice.
func (c *EvalCtx) argBuf(depth int, n int) []any {
	for len(c.argScratch) <= depth {
		c.argScratch = append(c.argScratch, nil)
	}
	b := c.argScratch[depth]
	if cap(b) < n {
		b = make([]any, n)
		c.argScratch[depth] = b
	}
	return b[:n]
}

// evalExpr evaluates e against bindings r and query params p.
func evalExpr(r row, c *EvalCtx, e Expr) (any, error) {
	switch v := e.(type) {
	case LitExpr:
		return v.Val, nil
	case ParamExpr:
		val, ok := c.params[v.Name]
		if !ok {
			return nil, fmt.Errorf("cypher: missing parameter $%s", v.Name)
		}
		return val, nil
	case StarExpr:
		return nil, fmt.Errorf("cypher: '*' is only valid in RETURN * or count(*)")
	case VarExpr:
		val, ok := r[v.Name]
		if !ok {
			return nil, fmt.Errorf("cypher: variable %q is not defined", v.Name)
		}
		return val, nil
	case PropExpr:
		tv, err := evalExpr(r, c, v.Target)
		if err != nil {
			return nil, err
		}
		if isDeletedEntity(tv) {
			return nil, fmt.Errorf("cypher: cannot access property of a deleted entity")
		}
		return propValue(tv, v.Key)
	case IndexExpr:
		tv, err := evalExpr(r, c, v.Target)
		if err != nil {
			return nil, err
		}
		iv, err := evalExpr(r, c, v.Index)
		if err != nil {
			return nil, err
		}
		return indexValue(tv, iv)
	case SliceExpr:
		return evalSlice(r, c, v)
	case ListExpr:
		out := make([]any, len(v.Elems))
		for i := range v.Elems {
			val, err := evalExpr(r, c, v.Elems[i])
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		return out, nil
	case MapExpr:
		out := make(map[string]any, len(v.Keys))
		for i := range v.Keys {
			val, err := evalExpr(r, c, v.Vals[i])
			if err != nil {
				return nil, err
			}
			out[v.Keys[i]] = val
		}
		return out, nil
	case MapProjectionExpr:
		source, err := evalExpr(r, c, v.Source)
		if err != nil {
			return nil, err
		}
		if source == nil {
			return nil, nil
		}
		out := make(map[string]any)
		if v.Entries != nil {
			for _, entry := range v.Entries {
				if entry.All {
					props, err := fnProperties([]any{source})
					if err != nil {
						return nil, err
					}
					for key, value := range props.(map[string]any) {
						out[key] = value
					}
					continue
				}
				if entry.Shorthand {
					value, err := propValue(source, entry.Key)
					if err != nil {
						return nil, err
					}
					out[entry.Key] = value
					continue
				}
				value, err := evalExpr(r, c, entry.Expr)
				if err != nil {
					return nil, err
				}
				out[entry.Key] = value
			}
		}
		return out, nil
	case ListCompExpr:
		return evalListComp(r, c, v)
	case PatternCompExpr:
		return evalPatternComp(r, c, v)
	case CaseExpr:
		return evalCase(r, c, v)
	case BinExpr:
		return evalBin(r, c, v)
	case UnExpr:
		return evalUnary(r, c, v)
	case CallExpr:
		return evalCall(r, c, v)
	case PredCallExpr:
		return evalPredCall(r, c, v)
	case ExistsExpr:
		return evalExists(r, c, v)
	case ReduceExpr:
		return evalReduce(r, c, v)
	case SubqueryExpr:
		return evalSubquery(r, c, v)
	case PatternExpr:
		frames, err := matchPattern(c.g, c, []row{r}, v.Pattern)
		if err != nil {
			return nil, err
		}
		return len(frames) > 0, nil
	case HasLabelExpr:
		switch x := r[v.Var].(type) {
		case nil:
			// A label check on null is null (e.g. an unmatched OPTIONAL MATCH).
			return nil, nil
		case *graph.Node:
			for _, want := range v.Labels {
				found := false
				for _, have := range x.Labels {
					if have == want {
						found = true
						break
					}
				}
				if !found {
					return false, nil
				}
			}
			return true, nil
		case *graph.Relationship:
			// A relationship label check matches its single type against every label.
			for _, want := range v.Labels {
				if x.Type != want {
					return false, nil
				}
			}
			return true, nil
		default:
			return nil, fmt.Errorf("cypher: label check requires a node or relationship, got %s", describe(r[v.Var]))
		}
	}
	return nil, fmt.Errorf("cypher: unknown expression type %T", e)
}

func evalUnary(r row, c *EvalCtx, v UnExpr) (any, error) {
	x, err := evalExpr(r, c, v.X)
	if err != nil {
		return nil, err
	}
	switch v.Op {
	case "NOT":
		if x == nil {
			return nil, nil
		}
		b, ok := x.(bool)
		if !ok {
			return nil, fmt.Errorf("cypher: NOT requires a boolean, got %s", describe(x))
		}
		return !b, nil
	case "-":
		if x == nil {
			return nil, nil
		}
		switch n := x.(type) {
		case int64:
			return -n, nil
		case float64:
			return -n, nil
		}
		return nil, fmt.Errorf("cypher: unary '-' requires a number, got %s", describe(x))
	}
	return nil, fmt.Errorf("cypher: unknown unary op %q", v.Op)
}

func evalExists(r row, c *EvalCtx, v ExistsExpr) (any, error) {
	// EXISTS(expr): for property access, true when the property exists
	// (even if null-valued); otherwise true when the value is non-null.
	if pe, ok := v.Arg.(PropExpr); ok {
		tv, err := evalExpr(r, c, pe.Target)
		if err != nil {
			return nil, err
		}
		_, present := propLookup(tv, pe.Key)
		return present, nil
	}
	val, err := evalExpr(r, c, v.Arg)
	if err != nil {
		return nil, err
	}
	return val != nil, nil
}

func evalSubquery(r row, c *EvalCtx, sq SubqueryExpr) (any, error) {
	rows, final, err := runClauses(c.g, sq.Clauses, c.params, []row{cloneRow(r)})
	if err != nil {
		return nil, err
	}
	n := len(rows)
	if final != nil {
		n = final.RowCount()
	}
	if sq.Kind == "count" {
		return int64(n), nil
	}
	return n > 0, nil
}

func evalReduce(r row, c *EvalCtx, re ReduceExpr) (any, error) {
	list, err := evalExpr(r, c, re.List)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	lv, ok := list.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: reduce() list operand is not a list: %s", describe(list))
	}
	acc, err := evalExpr(r, c, re.Init)
	if err != nil {
		return nil, err
	}
	for _, item := range lv {
		sub := cloneRow(r)
		sub[re.AccVar] = acc
		sub[re.ListVar] = item
		acc, err = evalExpr(sub, c, re.Body)
		if err != nil {
			return nil, err
		}
	}
	return acc, nil
}

func evalCase(r row, ctx *EvalCtx, c CaseExpr) (any, error) {
	var operand any
	if c.Operand != nil {
		var err error
		operand, err = evalExpr(r, ctx, c.Operand)
		if err != nil {
			return nil, err
		}
	}
	for _, w := range c.Whens {
		when, err := evalExpr(r, ctx, w.When)
		if err != nil {
			return nil, err
		}
		if c.Operand != nil {
			// simple CASE: equality with the operand.
			if valuesEqual(operand, when) {
				return evalExpr(r, ctx, w.Then)
			}
		} else {
			// Searched CASE: WHEN must be a boolean.
			if when == nil {
				continue
			}
			b, ok := when.(bool)
			if !ok {
				return nil, fmt.Errorf("cypher: CASE WHEN requires a boolean, got %s", describe(when))
			}
			if b {
				return evalExpr(r, ctx, w.Then)
			}
		}
	}
	if c.Else != nil {
		return evalExpr(r, ctx, c.Else)
	}
	return nil, nil
}

func evalSlice(r row, c *EvalCtx, v SliceExpr) (any, error) {
	tv, err := evalExpr(r, c, v.Target)
	if err != nil {
		return nil, err
	}
	if tv == nil {
		return nil, nil
	}
	list, ok := tv.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: slice target is not a list: %s", describe(tv))
	}
	lo, hi := 0, len(list)
	if v.From != nil {
		fv, err := evalExpr(r, c, v.From)
		if err != nil {
			return nil, err
		}
		if fv == nil { // a null bound yields a null slice (Neo4j behavior)
			return nil, nil
		}
		fi, ok := fv.(int64)
		if !ok {
			return nil, fmt.Errorf("cypher: slice lower bound must be an integer")
		}
		lo = int(fi)
	}
	if v.To != nil {
		tvv, err := evalExpr(r, c, v.To)
		if err != nil {
			return nil, err
		}
		if tvv == nil { // a null bound yields a null slice (Neo4j behavior)
			return nil, nil
		}
		ti, ok := tvv.(int64)
		if !ok {
			return nil, fmt.Errorf("cypher: slice upper bound must be an integer")
		}
		hi = int(ti)
	}
	lo = clampIndex(lo, len(list))
	hi = clampIndex(hi, len(list))
	if lo > hi {
		lo = hi
	}
	return list[lo:hi], nil
}

func clampIndex(i, n int) int {
	if i < 0 {
		i += n
	}
	if i < 0 {
		return 0
	}
	if i > n {
		return n
	}
	return i
}

func indexValue(target, idx any) (any, error) {
	if target == nil || idx == nil {
		return nil, nil
	}
	switch t := target.(type) {
	case []any:
		i, ok := toInt64(idx)
		if !ok {
			return nil, fmt.Errorf("cypher: index must be an integer when indexing a list")
		}
		n := int(i)
		if n < 0 {
			n += len(t)
		}
		if n < 0 || n >= len(t) {
			return nil, nil
		}
		return t[n], nil
	case map[string]any:
		key, ok := idx.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: map key must be a string")
		}
		return t[key], nil
	case *graph.Node, *graph.Relationship:
		// Dynamic property access: n['name'] looks up the named property. A missing
		// property yields null (Neo4j behavior); a non-string key is an error.
		key, ok := idx.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: cannot index a value of type %s", describe(target))
		}
		v, _ := propLookup(t, key)
		return v, nil
	case string:
		// Cypher does not allow element access on strings (Neo4j: "expected
		// List<T> but was String"); only lists and maps are indexable.
		return nil, fmt.Errorf("cypher: expected List<T> but was String")
	default:
		return nil, fmt.Errorf("cypher: cannot index a value of type %s", describe(target))
	}
}

// isDeletedEntity reports whether el is a node or relationship that has been
// removed from the graph (access after deletion is an error in Neo4j).
func isDeletedEntity(el any) bool {
	switch v := el.(type) {
	case *graph.Node:
		return v.Deleted
	case *graph.Relationship:
		return v.Deleted
	}
	return false
}

func propValue(el any, key string) (any, error) {
	if el == nil {
		return nil, nil
	}
	switch el.(type) {
	case *graph.Node, *graph.Relationship, map[string]any,
		DateValue, LocalDateTimeValue, DateTimeValue, TimeValue, LocalTimeValue,
		DurationValue, PointValue:
		v, _ := propLookup(el, key)
		return v, nil
	default:
		return nil, fmt.Errorf("cypher: property access on %s is not supported", describe(el))
	}
}

func propLookup(el any, key string) (any, bool) {
	switch v := el.(type) {
	case *graph.Node:
		val, ok := v.Props[key]
		return val, ok
	case *graph.Relationship:
		val, ok := v.Props[key]
		return val, ok
	case map[string]any:
		val, ok := v[key]
		return val, ok
	default:
		return temporalAccessor(el, key)
	}
}

// temporalAccessor returns a component of a temporal/spatial value, e.g.
// date.year, datetime.hour, duration.days, point.x.
func temporalAccessor(el any, key string) (any, bool) {
	switch v := el.(type) {
	case DateValue:
		return dateComponent(v.t, key)
	case LocalDateTimeValue:
		return datetimeComponent(v.t, key)
	case DateTimeValue:
		return datetimeComponent(v.t, key)
	case TimeValue:
		return timeComponent(v.t, key)
	case LocalTimeValue:
		return timeComponent(v.t, key)
	case DurationValue:
		return durationComponent(v, key)
	case PointValue:
		switch key {
		case "x":
			return v.X, true
		case "y":
			return v.Y, true
		case "z":
			if v.HasZ {
				return v.Z, true
			}
		case "srid":
			return v.SRID, true
		}
	}
	return nil, false
}

func dateComponent(t time.Time, key string) (any, bool) {
	switch key {
	case "year":
		return int64(t.Year()), true
	case "quarter":
		return int64((int(t.Month())-1)/3 + 1), true
	case "month":
		return int64(t.Month()), true
	case "week":
		_, w := t.ISOWeek()
		return int64(w), true
	case "weekYear":
		y, _ := t.ISOWeek()
		return int64(y), true
	case "day":
		return int64(t.Day()), true
	case "ordinalDay":
		return int64(t.YearDay()), true
	case "weekDay", "dayOfWeek", "dayofweek":
		return int64(neo4jWeekDay(t)), true
	case "dayOfQuarter":
		qStart := time.Date(t.Year(), time.Month(((int(t.Month())-1)/3)*3+1), 1, 0, 0, 0, 0, t.Location())
		return int64(t.YearDay() - qStart.YearDay() + 1), true
	}
	return nil, false
}

func datetimeComponent(t time.Time, key string) (any, bool) {
	if v, ok := dateComponent(t, key); ok {
		return v, true
	}
	return timeComponent(t, key)
}

func timeComponent(t time.Time, key string) (any, bool) {
	switch key {
	case "hour":
		return int64(t.Hour()), true
	case "minute":
		return int64(t.Minute()), true
	case "second":
		return int64(t.Second()), true
	case "millisecond":
		return int64(t.Nanosecond() / 1e6), true
	case "microsecond":
		return int64(t.Nanosecond() / 1e3), true
	case "nanosecond":
		return int64(t.Nanosecond()), true
	case "timezone":
		// Named IANA zone -> its id; otherwise the fixed offset ("Z" for zero).
		if loc := t.Location(); loc != nil && loc != time.UTC {
			if id := loc.String(); id != "" && id != "Local" {
				return id, true
			}
		}
		_, off := t.Zone()
		if off == 0 {
			return "Z", true
		}
		sign := "+"
		if off < 0 {
			sign = "-"
			off = -off
		}
		return fmt.Sprintf("%s%02d:%02d", sign, off/3600, (off%3600)/60), true
	case "offset":
		_, off := t.Zone()
		if off == 0 {
			return "+00:00", true
		}
		sign := "+"
		if off < 0 {
			sign = "-"
			off = -off
		}
		return fmt.Sprintf("%s%02d:%02d", sign, off/3600, (off%3600)/60), true
	case "offsetminutes", "offsetMinutes":
		_, off := t.Zone()
		return int64(off / 60), true
	case "offsetseconds", "offsetSeconds":
		_, off := t.Zone()
		return int64(off), true
	case "epochseconds", "epochSeconds":
		return t.Unix(), true
	case "epochmillis", "epochMillis":
		return t.UnixNano() / 1e6, true
	}
	return nil, false
}

func durationComponent(d DurationValue, key string) (any, bool) {
	// Neo4j durations keep three independent buckets: months, days and a
	// sub-day time bucket. The plain accessors are cumulative totals within
	// their bucket; the "...Of..." accessors are the residual within the next
	// larger unit.
	switch key {
	case "years":
		return d.Months / 12, true
	case "quarters":
		return d.Months / 3, true
	case "months":
		return d.Months, true
	case "weeks":
		return d.Days / 7, true
	case "days":
		return d.Days, true
	case "hours":
		return d.Seconds / 3600, true
	case "minutes":
		return d.Seconds / 60, true
	case "seconds":
		return d.Seconds, true
	case "milliseconds":
		return d.Seconds*1000 + d.Nanos/1e6, true
	case "microseconds":
		return d.Seconds*1e6 + d.Nanos/1e3, true
	case "nanoseconds":
		return d.Seconds*1e9 + d.Nanos, true
	case "quartersofyear", "quartersOfYear":
		return (d.Months % 12) / 3, true
	case "monthsofquarter", "monthsOfQuarter":
		return (d.Months % 12) % 3, true
	case "monthsofyear", "monthsOfYear":
		return d.Months % 12, true
	case "daysofweek", "daysOfWeek":
		return d.Days % 7, true
	case "minutesofhour", "minutesOfHour":
		return (d.Seconds / 60) % 60, true
	case "secondsofminute", "secondsOfMinute":
		return d.Seconds % 60, true
	case "millisecondsofsecond", "millisecondsOfSecond":
		return d.Nanos / 1e6, true
	case "microsecondsofsecond", "microsecondsOfSecond":
		return d.Nanos / 1e3, true
	case "nanosecondsofsecond", "nanosecondsOfSecond":
		return d.Nanos, true
	}
	return nil, false
}

// neo4jWeekDay maps a Go weekday to Neo4j's: Monday=1 ... Sunday=7.
func neo4jWeekDay(t time.Time) int {
	d := int(t.Weekday()) // 0=Sunday
	if d == 0 {
		return 7
	}
	return d
}

func evalBin(r row, c *EvalCtx, b BinExpr) (any, error) {
	switch b.Op {
	case "AND", "OR", "XOR":
		return evalLogical(r, c, b)
	case "IS NULL", "IS NOT NULL":
		l, err := evalExpr(r, c, b.L)
		if err != nil {
			return nil, err
		}
		isNull := l == nil
		if b.Op == "IS NULL" {
			return isNull, nil
		}
		return !isNull, nil
	}

	l, err := evalExpr(r, c, b.L)
	if err != nil {
		return nil, err
	}
	rv, err := evalExpr(r, c, b.R)
	if err != nil {
		return nil, err
	}

	switch b.Op {
	case "=", "<>", "!=", "<", "<=", ">", ">=":
		return compareResult(b.Op, l, rv)
	case "+", "-", "*", "/", "%", "^":
		return arith(b.Op, l, rv)
	case "<->":
		d, derr := vectorDistance(l, rv)
		if derr != nil {
			return nil, derr
		}
		return d, nil
	case "IN":
		if rv == nil {
			return nil, nil
		}
		list, ok := rv.([]any)
		if !ok {
			return nil, fmt.Errorf("cypher: right operand of IN is not a list: %s", describe(rv))
		}
		if len(list) == 0 {
			// An empty list contains nothing; membership is false even for null.
			return false, nil
		}
		if l == nil {
			return nil, nil
		}
		seenNull := false
		for _, item := range list {
			eq, isNull := equalThreeWay(l, item)
			if isNull {
				seenNull = true
				continue
			}
			if eq {
				return true, nil
			}
		}
		if seenNull {
			return nil, nil
		}
		return false, nil
	case "=~":
		return regexMatch(l, rv)
	case "STARTS WITH", "ENDS WITH", "CONTAINS":
		return stringPred(b.Op, l, rv)
	}
	return nil, fmt.Errorf("cypher: unknown operator %q", b.Op)
}

// vectorDistance computes the cosine distance between two vectors (lower = more similar), using the same metric as the ANN
// index so ORDER BY on `<->` ranks identically to SearchVector. Both operands must be numeric lists of equal length.
func vectorDistance(l, rv any) (float64, error) {
	a, okA := toFloat32Vec(l)
	if !okA {
		return 0, fmt.Errorf("cypher: left operand of <-> is not a numeric vector")
	}
	b, okB := toFloat32Vec(rv)
	if !okB {
		return 0, fmt.Errorf("cypher: right operand of <-> is not a numeric vector")
	}
	if len(a) != len(b) {
		return 0, fmt.Errorf("cypher: dimension mismatch in <-> (%d vs %d)", len(a), len(b))
	}
	return vectordb.Distance(vectordb.Cosine, a, b), nil
}

// toFloat32Vec coerces a Cypher numeric-list value into []float32. It accepts a []float32 directly or lists of ints/floats.
func toFloat32Vec(v any) ([]float32, bool) {
	switch t := v.(type) {
	case []float32:
		return t, true
	case []int64:
		out := make([]float32, len(t))
		for i, x := range t {
			out[i] = float32(x)
		}
		return out, true
	case []float64:
		out := make([]float32, len(t))
		for i, x := range t {
			out[i] = float32(x)
		}
		return out, true
	case []int:
		out := make([]float32, len(t))
		for i, x := range t {
			out[i] = float32(x)
		}
		return out, true
	case []any:
		out := make([]float32, 0, len(t))
		for _, e := range t {
			switch n := e.(type) {
			case int64:
				out = append(out, float32(n))
			case int:
				out = append(out, float32(n))
			case float64:
				out = append(out, float32(n))
			case float32:
				out = append(out, n)
			default:
				return nil, false
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func compareResult(op string, l, r any) (any, error) {
	if l == nil || r == nil {
		return nil, nil // null comparison yields null
	}
	switch op {
	case "=":
		eq, isNull := equalThreeWay(l, r)
		if isNull {
			return nil, nil
		}
		return eq, nil
	case "<>", "!=":
		return !valuesEqual(l, r), nil
	}
	cmp, err := compareTernary(l, r)
	if err != nil {
		// Comparing incomparable types (e.g. int > string) yields null.
		return nil, nil
	}
	eq := cmp == 0 && !isNanPair(l, r)
	switch op {
	case "<":
		return cmp < 0, nil
	case "<=":
		return eq || cmp < 0, nil
	case ">":
		return cmp > 0, nil
	case ">=":
		return eq || cmp > 0, nil
	}
	return nil, fmt.Errorf("cypher: unknown comparison %q", op)
}

// isNanPair reports whether either operand is a NaN number; such operands compare
// unequal to every value, so <= and >= must be false rather than true.
func isNanPair(a, b any) bool {
	if fa, ok := a.(float64); ok && math.IsNaN(fa) {
		return true
	}
	fb, ok := b.(float64)
	return ok && math.IsNaN(fb)
}

// typeRank returns the Neo4j orderability rank for a value (per the ValueGroup
// CIP ordering; lower = ordered earlier). Null (NO_VALUE) ranks last.
func typeRank(v any) int {
	switch v.(type) {
	case DateTimeValue:
		return 0 // ZONED_DATE_TIME
	case LocalDateTimeValue:
		return 1 // LOCAL_DATE_TIME
	case DateValue:
		return 2 // DATE
	case TimeValue:
		return 3 // ZONED_TIME
	case LocalTimeValue:
		return 4 // LOCAL_TIME
	case DurationValue:
		return 5 // DURATION
	case PointValue:
		return 6 // POINT (cartesian/geodetic)
	case map[string]any:
		return 7 // MAP
	case *graph.Node:
		return 8 // NODE
	case *graph.Relationship:
		return 9 // RELATIONSHIP
	case []any:
		return 10 // LIST
	case PathValue:
		return 11 // PATH
	case string:
		return 12 // TEXT
	case bool:
		return 13 // BOOLEAN
	case int64, float64:
		return 14 // NUMBER (INTEGER/FLOAT)
	case nil:
		return 15 // NULL (last)
	default:
		return 16
	}
}

// compareTernary compares two non-null values for the <,<=,>,>= operators.
// Values of different types (different ranks) are a type error, matching
// Neo4j's ternary comparison (UNDEFINED).
func compareTernary(a, b any) (int, error) {
	if typeRank(a) != typeRank(b) {
		return 0, fmt.Errorf("cypher: cannot compare %s and %s", describe(a), describe(b))
	}
	cmp, defined := orderCompare(a, b)
	if !defined {
		// Undefined comparison (an incomparable or null list element, or NaN vs a number)
		// yields null for the relational operators.
		return 0, fmt.Errorf("cypher: undefined comparison")
	}
	return cmp, nil
}

// orderCompare returns the ternary ordering of a and b for the <, <=, >, >= operators
// with Neo4j's three-valued semantics: defined=false means the result is null (an
// operand is NaN, or a list element is incomparable/null at the deciding position).
func orderCompare(a, b any) (int, bool) {
	if a == nil || b == nil {
		return 0, false // a null element makes the ordering comparison undefined
	}
	switch x := a.(type) {
	case int64, float64:
		an, ok1 := toFloat(a)
		bn, ok2 := toFloat(b)
		if !ok1 || !ok2 {
			return 0, false
		}
		if math.IsNaN(an) || math.IsNaN(bn) {
			// NaN compares unequal to every number: all relational operators are false.
			return 0, true
		}
		switch {
		case an < bn:
			return -1, true
		case an > bn:
			return 1, true
		default:
			return 0, true
		}
	case []any:
		y, ok := b.([]any)
		if !ok {
			return 0, false
		}
		n := len(x)
		if len(y) < n {
			n = len(y)
		}
		for i := 0; i < n; i++ {
			cmp, defined := orderCompare(x[i], y[i])
			if !defined {
				return 0, false
			}
			if cmp != 0 {
				return cmp, true
			}
		}
		switch {
		case len(x) < len(y):
			return -1, true
		case len(x) > len(y):
			return 1, true
		default:
			return 0, true
		}
	default:
		if typeRank(a) != typeRank(b) {
			return 0, false // incomparable element types -> undefined
		}
		cmp, err := compareSameGroup(a, b)
		if err != nil {
			return 0, false
		}
		return cmp, true
	}
}

// compareTotal compares two values for ORDER BY: cross-type values order by
// their group rank (no error), and nulls sort last.
func compareTotal(a, b any) (int, error) {
	ra, rb := typeRank(a), typeRank(b)
	if ra != rb {
		if ra < rb {
			return -1, nil
		}
		return 1, nil
	}
	return compareSameGroup(a, b)
}

// compareSameGroup compares two values of the same type group (compareTotal has
// already confirmed their ranks match) and returns a total ordering: -1, 0, or 1.
// It underpins ORDER BY and DISTINCT, so it must be deterministic for every value
// type. NaN is ordered after all other numbers; nodes and relationships order by ID;
// lists compare element-wise then by length; temporals and points delegate to
// compareTemporal. An error is returned only when an operand pair cannot be compared.
func compareSameGroup(a, b any) (int, error) {
	switch va := a.(type) {
	case int64, float64:
		an, _ := toFloat(a)
		bn, _ := toFloat(b)
		nanA, nanB := math.IsNaN(an), math.IsNaN(bn)
		if nanA != nanB {
			// NaN sorts after every other number (ascending).
			if nanA {
				return 1, nil
			}
			return -1, nil
		}
		switch {
		case an < bn:
			return -1, nil
		case an > bn:
			return 1, nil
		default:
			return 0, nil
		}
	case string:
		bs := b.(string)
		switch {
		case va < bs:
			return -1, nil
		case va > bs:
			return 1, nil
		default:
			return 0, nil
		}
	case bool:
		bb := b.(bool)
		switch {
		case va == bb:
			return 0, nil
		case !va:
			return -1, nil
		default:
			return 1, nil
		}
	case *graph.Node:
		bn, ok := b.(*graph.Node)
		if !ok {
			return 0, nil
		}
		switch {
		case va.ID < bn.ID:
			return -1, nil
		case va.ID > bn.ID:
			return 1, nil
		default:
			return 0, nil
		}
	case *graph.Relationship:
		br, ok := b.(*graph.Relationship)
		if !ok {
			return 0, nil
		}
		switch {
		case va.ID < br.ID:
			return -1, nil
		case va.ID > br.ID:
			return 1, nil
		default:
			return 0, nil
		}
	case nil:
		return 0, nil
	case []any:
		bl, ok := b.([]any)
		if !ok {
			return 0, nil
		}
		n := len(va)
		if len(bl) < n {
			n = len(bl)
		}
		for i := 0; i < n; i++ {
			cmp, err := compareTotal(va[i], bl[i])
			if err != nil {
				return 0, err
			}
			if cmp != 0 {
				return cmp, nil
			}
		}
		switch {
		case len(va) < len(bl):
			return -1, nil
		case len(va) > len(bl):
			return 1, nil
		default:
			return 0, nil
		}
	default:
		return compareTemporal(a, b)
	}
}

// compareTemporal compares temporal/point values of the same type.
func compareTemporal(a, b any) (int, error) {
	ta := temporalTime(a)
	tb := temporalTime(b)
	if ta != nil && tb != nil {
		switch {
		case ta.Before(*tb):
			return -1, nil
		case ta.After(*tb):
			return 1, nil
		default:
			return 0, nil
		}
	}
	// Same rank but not temporally comparable (e.g. two points).
	if _, aok := a.(PointValue); aok {
		return 0, fmt.Errorf("cypher: cannot compare points")
	}
	return 0, nil
}

func temporalTime(v any) *time.Time {
	switch t := v.(type) {
	case DateValue:
		return &t.t
	case DateTimeValue:
		return &t.t
	case LocalDateTimeValue:
		return &t.t
	case TimeValue:
		return &t.t
	case LocalTimeValue:
		return &t.t
	}
	return nil
}

func regexMatch(l, r any) (any, error) {
	if l == nil || r == nil {
		return nil, nil
	}
	s, ok := l.(string)
	if !ok {
		return nil, nil
	}
	pat, ok := r.(string)
	if !ok {
		return nil, nil
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, fmt.Errorf("cypher: invalid regex %q: %v", pat, err)
	}
	return re.MatchString(s), nil
}

func stringPred(op string, l, r any) (any, error) {
	if l == nil || r == nil {
		return nil, nil
	}
	ls, ok := l.(string)
	if !ok {
		return nil, nil // non-string operand yields null, as in Neo4j
	}
	rs, ok := r.(string)
	if !ok {
		return nil, nil
	}
	switch op {
	case "STARTS WITH":
		return strings.HasPrefix(ls, rs), nil
	case "ENDS WITH":
		return strings.HasSuffix(ls, rs), nil
	case "CONTAINS":
		return strings.Contains(ls, rs), nil
	}
	return nil, fmt.Errorf("cypher: unknown string predicate %q", op)
}

// evalLogical implements 3-valued logic for AND/OR/XOR. Both operands are
// evaluated and type-checked before any short-circuit, matching Neo4j which
// raises a TypeError when either operand is a non-boolean, non-null value even
// if the other side would otherwise determine the result.
func evalLogical(r row, c *EvalCtx, b BinExpr) (any, error) {
	l, err := evalExpr(r, c, b.L)
	if err != nil {
		return nil, err
	}
	rv, err := evalExpr(r, c, b.R)
	if err != nil {
		return nil, err
	}
	for _, v := range []any{l, rv} {
		if v != nil && !isBool(v) {
			return nil, fmt.Errorf("cypher: %s requires boolean operands, got %s", b.Op, describe(v))
		}
	}
	lb := boolOf(l)
	rb := boolOf(rv)
	switch b.Op {
	case "AND":
		if lb != nil && !*lb {
			return false, nil
		}
		if rb != nil && !*rb {
			return false, nil
		}
		if lb == nil || rb == nil {
			return nil, nil
		}
		return true, nil
	case "OR":
		if lb != nil && *lb {
			return true, nil
		}
		if rb != nil && *rb {
			return true, nil
		}
		if lb == nil || rb == nil {
			return nil, nil
		}
		return false, nil
	case "XOR":
		if lb == nil || rb == nil {
			return nil, nil
		}
		return *lb != *rb, nil
	}
	return nil, fmt.Errorf("cypher: unknown logical op %q", b.Op)
}

func isBool(v any) bool {
	_, ok := v.(bool)
	return ok
}

// boolOf returns a tri-state boolean: true, false, or nil (unknown).
func boolOf(v any) *bool {
	if v == nil {
		return nil
	}
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

// boolVal coerces an evaluated expression to a boolean for WHERE, treating
// null as false and rejecting non-boolean non-null values.
func boolVal(v any) (bool, error) {
	if v == nil {
		return false, nil
	}
	if b, ok := v.(bool); ok {
		return b, nil
	}
	return false, fmt.Errorf("cypher: expected boolean, got %s", describe(v))
}

// valuesEqual compares two values, treating numeric types as equal when
// numerically identical.
// equalThreeWay implements Neo4j's three-valued equality: (equal, isNull).
// A comparison involving null (directly or nested in a list) is null, and a
// list equality is null when any element comparison is null.
func equalThreeWay(a, b any) (bool, bool) {
	if a == nil || b == nil {
		return false, true
	}
	al, aok := a.([]any)
	bl, bok := b.([]any)
	if aok && bok {
		if len(al) != len(bl) {
			return false, false
		}
		nullSeen := false
		for i := range al {
			eq, isNull := equalThreeWay(al[i], bl[i])
			if !isNull && !eq {
				// A definitely-unequal element makes the lists unequal; a null in
				// another slot cannot turn that into an unknown result.
				return false, false
			}
			if isNull {
				nullSeen = true
			}
		}
		if nullSeen {
			return false, true
		}
		return true, false
	}
	if am, aok := a.(map[string]any); aok {
		if bm, bok := b.(map[string]any); bok {
			if len(am) != len(bm) {
				return false, false
			}
			nullSeen := false
			for k, av := range am {
				bv, exists := bm[k]
				if !exists {
					return false, false
				}
				eq, isNull := equalThreeWay(av, bv)
				if isNull {
					nullSeen = true
				} else if !eq {
					return false, false
				}
			}
			if nullSeen {
				return false, true
			}
			return true, false
		}
		return false, false
	}
	// Exact integer comparison first so large int64 values are not rounded through float64.
	if ai, aok := a.(int64); aok && ai != int64OverflowMag {
		if bi, bok := b.(int64); bok && bi != int64OverflowMag {
			return ai == bi, false
		}
	}
	if an, anok := toFloat(a); anok {
		if bn, bok := toFloat(b); bok {
			return an == bn, false
		}
		return false, false
	}
	if eq, ok := temporalEqual(a, b); ok {
		return eq, false
	}
	return reflect.DeepEqual(a, b), false
}

// temporalEqual reports whether a and b are the same temporal or point type and
// compare equal by value (not by reflect.DeepEqual). Durations compare their
// normalized totals; zoned temporals (DateTime, Time) compare instants; local
// temporals and dates compare wall-clock components. ok is false when a and b
// are not both the same temporal/point type.
func temporalEqual(a, b any) (bool, bool) {
	switch av := a.(type) {
	case DurationValue:
		bv, ok := b.(DurationValue)
		if !ok {
			return false, false
		}
		return av.Months == bv.Months && av.Days == bv.Days &&
			av.Seconds*1000000000+av.Nanos == bv.Seconds*1000000000+bv.Nanos, true
	case DateValue:
		bv, ok := b.(DateValue)
		if !ok {
			return false, false
		}
		return av.t.Format("2006-01-02") == bv.t.Format("2006-01-02"), true
	case LocalDateTimeValue:
		bv, ok := b.(LocalDateTimeValue)
		if !ok {
			return false, false
		}
		return av.String() == bv.String(), true
	case DateTimeValue:
		bv, ok := b.(DateTimeValue)
		if !ok {
			return false, false
		}
		return av.t.Equal(bv.t), true
	case LocalTimeValue:
		bv, ok := b.(LocalTimeValue)
		if !ok {
			return false, false
		}
		return av.String() == bv.String(), true
	case TimeValue:
		bv, ok := b.(TimeValue)
		if !ok {
			return false, false
		}
		return av.t.Equal(bv.t), true
	case PointValue:
		bv, ok := b.(PointValue)
		if !ok {
			return false, false
		}
		return av.SRID == bv.SRID && av.HasZ == bv.HasZ && av.X == bv.X && av.Y == bv.Y && (!av.HasZ || av.Z == bv.Z), true
	}
	return false, false
}

func valuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	// Exact integer comparison first so large int64 values are not rounded through float64.
	if ai, aok := a.(int64); aok && ai != int64OverflowMag {
		if bi, bok := b.(int64); bok && bi != int64OverflowMag {
			return ai == bi
		}
	}
	if an, aok := toFloat(a); aok {
		if bn, bok := toFloat(b); bok {
			return an == bn
		}
		return false
	}
	if eq, ok := temporalEqual(a, b); ok {
		return eq
	}
	return reflect.DeepEqual(a, b)
}

// compare orders two comparable values (numbers or strings).

func arith(op string, a, b any) (any, error) {
	if a == nil || b == nil {
		return nil, nil
	}
	// Temporal + duration arithmetic.
	if op == "+" || op == "-" {
		if r, ok := temporalAddDuration(a, b, op == "-"); ok {
			return r, nil
		}
	}
	// duration * number / duration / number.
	if op == "*" || op == "/" {
		if r, ok := durationScale(a, b, op == "/"); ok {
			return r, nil
		}
	}
	if op == "+" {
		if as, aok := a.(string); aok {
			if bs, bok := b.(string); bok {
				return as + bs, nil
			}
		}
		if al, aok := a.([]any); aok {
			if bl, bok := b.([]any); bok {
				out := make([]any, 0, len(al)+len(bl))
				out = append(out, al...)
				out = append(out, bl...)
				return out, nil
			}
			// list + scalar appends.
			out := make([]any, 0, len(al)+1)
			out = append(out, al...)
			out = append(out, b)
			return out, nil
		}
		if bl, bok := b.([]any); bok {
			// scalar + list prepends.
			out := make([]any, 0, len(bl)+1)
			out = append(out, a)
			out = append(out, bl...)
			return out, nil
		}
	}
	an, aok := toFloat(a)
	bn, bok := toFloat(b)
	if !aok || !bok {
		return nil, fmt.Errorf("cypher: operator %s requires numeric operands, got %s and %s",
			op, describe(a), describe(b))
	}
	// Integer / integer yields integer (truncating) division, like Neo4j.
	if ai, aIsInt := a.(int64); aIsInt {
		if bi, bIsInt := b.(int64); bIsInt {
			if op == "/" {
				if bi == 0 {
					return nil, fmt.Errorf("cypher: division by zero")
				}
				return ai / bi, nil
			}
			if op == "%" {
				if bi == 0 {
					return nil, fmt.Errorf("cypher: division by zero")
				}
				return ai % bi, nil
			}
		}
	}
	var res float64
	switch op {
	case "+":
		res = an + bn
	case "-":
		res = an - bn
	case "*":
		res = an * bn
	case "/":
		// Float division by zero yields Inf/NaN (like Neo4j); only integer
		// division by zero is an error (handled above for int64 operands).
		res = an / bn
	case "%":
		if bn == 0 {
			return nil, fmt.Errorf("cypher: division by zero")
		}
		res = math.Mod(an, bn)
	case "^":
		// Exponentiation always yields a float, matching Neo4j.
		return math.Pow(an, bn), nil
	default:
		return nil, fmt.Errorf("cypher: unknown arithmetic operator %q", op)
	}
	if _, aInt := a.(int64); aInt {
		if _, bInt := b.(int64); bInt {
			if res == math.Trunc(res) && res >= math.MinInt64 && res <= math.MaxInt64 {
				return int64(res), nil
			}
		}
	}
	return res, nil
}

// temporalAddDuration applies a duration to a temporal value (t + d / t - d),
// or combines two durations. Returns ok=false when the operands are not a
// temporal/duration pair.
// addMonthsClamped adds whole months to t using Neo4j/Java semantics: the day of
// month is clamped to the last valid day of the target month, so Jan 31 plus one
// month yields Feb 29 (or Feb 28) rather than overflowing into March.
func addMonthsClamped(t time.Time, months int) time.Time {
	y, m, d := t.Date()
	abs := y*12 + int(m-1) + months
	if abs < 0 {
		abs = 0 // defensive: keep within representable range
	}
	ny := abs / 12
	nm := time.Month(abs%12) + 1
	dim := daysInMonth(ny, nm)
	if d > dim {
		d = dim
	}
	return time.Date(ny, nm, d, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}

func temporalAddDuration(a, b any, subtract bool) (any, bool) {
	// duration ± duration.
	if da, ok := a.(DurationValue); ok {
		if db, ok := b.(DurationValue); ok {
			if subtract {
				db.Months = -db.Months
				db.Days = -db.Days
				db.Seconds = -db.Seconds
				db.Nanos = -db.Nanos
			}
			res := DurationValue{Months: da.Months + db.Months, Days: da.Days + db.Days, Seconds: da.Seconds + db.Seconds, Nanos: da.Nanos + db.Nanos}
			res.normalize()
			return res, true
		}
	}
	// temporal ± duration.
	ta := temporalTime(a)
	if ta == nil {
		return nil, false
	}
	db, ok := b.(DurationValue)
	if !ok {
		return nil, false
	}
	t := *ta
	if subtract {
		db.Months = -db.Months
		db.Days = -db.Days
		db.Seconds = -db.Seconds
		db.Nanos = -db.Nanos
	}
	if _, isDate := a.(DateValue); isDate {
		// Neo4j DateValue.add: value.plusMonths(totalMonths()).plusDays(totalDays())
		// where totalDays() = days + seconds/SECONDS_PER_DAY. The sub-day part
		// (seconds within a day and nanos) is dropped.
		t = addMonthsClamped(t, int(db.Months))
		t = t.AddDate(0, 0, int(db.Days+db.Seconds/86400))
	} else {
		t = addMonthsClamped(t, int(db.Months))
		t = t.AddDate(0, 0, int(db.Days))
		t = t.Add(time.Duration(db.Seconds*1e9 + db.Nanos))
	}
	switch a.(type) {
	case DateValue:
		return DateValue{t: t}, true
	case LocalDateTimeValue:
		return LocalDateTimeValue{t: t}, true
	case DateTimeValue:
		return DateTimeValue{t: t}, true
	case TimeValue:
		return TimeValue{t: t}, true
	case LocalTimeValue:
		return LocalTimeValue{t: t}, true
	}
	return nil, false
}

// durationScale multiplies or divides a duration by a number.
func durationScale(a, b any, divide bool) (any, bool) {
	d, ok := a.(DurationValue)
	if !ok {
		return nil, false
	}
	if !divide {
		// Neo4j DurationValue.mul: an integral factor multiplies each
		// component exactly; a floating-point factor uses approximate().
		if iv, ok := b.(int64); ok {
			return DurationValue{Months: d.Months * iv, Days: d.Days * iv, Seconds: d.Seconds * iv, Nanos: d.Nanos * iv}, true
		}
	}
	n, ok := toFloat(b)
	if !ok {
		return nil, false
	}
	f := n
	if divide {
		if n == 0 {
			return nil, true
		}
		f = 1.0 / n
	}
	// Neo4j div() always uses approximate(months/n, days/n, seconds/n, nanos/n);
	// mul() by float uses approximate too.
	return durationApproximate(float64(d.Months)*f, float64(d.Days)*f, float64(d.Seconds)*f, float64(d.Nanos)*f), true
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// toInt64 reports whether v holds an integer value usable as a list/index
// position. Only int64 qualifies; float and other types are rejected so that
// indexing with, e.g., 0.5 is a type error rather than silent truncation.
func toInt64(v any) (int64, bool) {
	n, ok := v.(int64)
	return n, ok
}

func describe(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case *graph.Node:
		return fmt.Sprintf("node(%d)", t.ID)
	case *graph.Relationship:
		return fmt.Sprintf("relationship(%d)", t.ID)
	case []any:
		return "list"
	case map[string]any:
		return "map"
	default:
		return fmt.Sprintf("%T", v)
	}
}

// sortKeys returns deterministic keys for the given list of values (used for
// DISTINCT dedup).
func sortKeysString(vals []any) string {
	var sb strings.Builder
	for i, v := range vals {
		if i > 0 {
			sb.WriteByte('|')
		}
		switch t := v.(type) {
		case *graph.Node:
			fmt.Fprintf(&sb, "node(%d)", t.ID)
		case *graph.Relationship:
			fmt.Fprintf(&sb, "rel(%d)", t.ID)
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			sb.WriteString("{")
			for j, k := range keys {
				if j > 0 {
					sb.WriteString(",")
				}
				fmt.Fprintf(&sb, "%s:%v", k, t[k])
			}
			sb.WriteString("}")
		default:
			fmt.Fprintf(&sb, "%v", v)
		}
	}
	return sb.String()
}
