package cypher

import (
	"bytes"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/vectordb"
	"math"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"
)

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
	case "IS NORMALIZED", "IS NOT NORMALIZED":
		l, err := evalExpr(r, c, b.L)
		if err != nil {
			return nil, err
		}
		return evalNormalizedPredicate(l, b.NormalizationForm, b.Op == "IS NOT NORMALIZED")
	case "*":
		if number, ok := constantNumber(b); ok {
			return number, nil
		}
		if rest, constant, count := constantFactor(b); count > 1 {
			b.L, b.R = rest, LitExpr{Val: constant}
		}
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
		if left, ok := l.(map[string]any); ok && b.Op == "+" && isCypher25Language(c) {
			if right, ok := rv.(map[string]any); ok {
				return mergeMaps(left, right), nil
			}
		}
		return arith(b.Op, l, rv)
	case "||":
		result, concatErr := arith(b.Op, l, rv)
		if concatErr != nil {
			if parameter, ok := incompatibleConcatenationParameter(b); ok {
				return nil, fmt.Errorf("cypher: type mismatch for parameter %q: expected String or List<T> but was %s", parameter.Name, neo4jCypherTypeName(parameterValue(b, l, rv)))
			}
		}
		return result, concatErr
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
		return listContains(itemsOf(rv), l), nil
	case "=~":
		return regexMatch(l, rv)
	case "STARTS WITH", "ENDS WITH", "CONTAINS":
		return stringPred(b.Op, l, rv)
	case "IS BEFORE", "IS NOT BEFORE", "IS AFTER", "IS NOT AFTER",
		"IS SAME INSTANT", "IS NOT SAME INSTANT", "IS SAME REPRESENTATION", "IS NOT SAME REPRESENTATION":
		return temporalPredicate(b.Op, l, rv), nil
	}
	return nil, fmt.Errorf("cypher: unknown operator %q", b.Op)
}

// listContains is value IN list: true, false, or nil when a null in the list,
// or in the value, leaves it open.
func listContains(list []any, value any) any {
	if len(list) == 0 {
		return false
	}
	if value == nil {
		return nil
	}
	seenNull := false
	for _, item := range list {
		eq, isNull := equalThreeWay(value, item)
		if isNull {
			seenNull = true
			continue
		}
		if eq {
			return true
		}
	}
	if seenNull {
		return nil
	}
	return false
}

func incompatibleConcatenationParameter(expression BinExpr) (ParamExpr, bool) {
	if parameter, ok := expression.L.(ParamExpr); ok {
		return parameter, true
	}
	if parameter, ok := expression.R.(ParamExpr); ok {
		return parameter, true
	}
	return ParamExpr{}, false
}

func parameterValue(expression BinExpr, left, right any) any {
	if _, ok := expression.L.(ParamExpr); ok {
		return left
	}
	return right
}

func neo4jCypherTypeName(value any) string {
	switch value.(type) {
	case nil:
		return "Null"
	case bool:
		return "Boolean"
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "Integer"
	case float32, float64:
		return "Float"
	case string:
		return "String"
	case []any:
		return "List<T>"
	case map[string]any:
		return "Map"
	default:
		return describe(value)
	}
}

func evalNormalizedPredicate(value any, form string, negated bool) (any, error) {
	text, ok := value.(string)
	if !ok {
		return nil, nil
	}
	if form == "" {
		form = "NFC"
	}
	var normalization norm.Form
	switch form {
	case "NFC":
		normalization = norm.NFC
	case "NFD":
		normalization = norm.NFD
	case "NFKC":
		normalization = norm.NFKC
	case "NFKD":
		normalization = norm.NFKD
	default:
		return nil, fmt.Errorf("cypher: unsupported Unicode normalization form %q", form)
	}
	normalized := normalization.IsNormalString(text)
	if negated {
		normalized = !normalized
	}
	return normalized, nil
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
	case graph.Float32List:
		return []float32(t), true
	case graph.Vector:
		values := t.Coordinates()
		out := make([]float32, len(values))
		for i, value := range values {
			number, ok := vectorNumber(value)
			if !ok || math.IsNaN(number) || math.IsInf(number, 0) || math.Abs(number) > math.MaxFloat32 {
				return nil, false
			}
			out[i] = float32(number)
		}
		return out, true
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
	case "=", "<>", "!=":
		eq, isNull := equalThreeWay(l, r)
		if isNull {
			return nil, nil
		}
		return eq == (op == "="), nil
	}
	cmp, err := compareTernary(l, r)
	if err != nil {
		// Comparing incomparable types (e.g. int > string) yields null.
		return nil, nil
	}
	eq := cmp == 0 && !isNanPair(l, r)
	if eq && (op == "<" || op == ">") {
		switch l.(type) {
		case DurationValue, PointValue, graph.Vector:
			return nil, nil
		}
	}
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

// typeRank returns the rank of the type in ORDER BY, as measured with Neo4j 5.26
// (lower = ordered earlier). Null ranks last.
func typeRank(v any) int {
	switch v.(type) {
	case map[string]any:
		return 0 // MAP
	case *graph.Node:
		return 1 // NODE
	case *graph.Relationship:
		return 2 // RELATIONSHIP
	case []any, graph.Float32List, graph.ByteArray:
		return 3 // LIST
	case PathValue:
		return 4 // PATH
	case graph.Vector:
		return 5 // VECTOR
	case PointValue:
		return 6 // POINT
	case DateTimeValue:
		return 7 // ZONED_DATE_TIME
	case LocalDateTimeValue:
		return 8 // LOCAL_DATE_TIME
	case DateValue:
		return 9 // DATE
	case TimeValue:
		return 10 // ZONED_TIME
	case LocalTimeValue:
		return 11 // LOCAL_TIME
	case DurationValue:
		return 12 // DURATION
	case string:
		return 13 // TEXT
	case UUIDValue:
		return 14 // UUID
	case bool:
		return 15 // BOOLEAN
	case int64, float64:
		return 16 // NUMBER (INTEGER/FLOAT)
	case nil:
		return 17 // NULL (last)
	default:
		return 18
	}
}

// compareTernary compares two non-null values for the <,<=,>,>= operators.
// Values of different types (different ranks) are a type error, matching
// Neo4j's ternary comparison (UNDEFINED).
func compareTernary(a, b any) (int, error) {
	if typeRank(a) != typeRank(b) {
		return 0, fmt.Errorf("cypher: cannot compare %s and %s", describe(a), describe(b))
	}
	if isNanPair(a, b) {
		return 0, nil // compareResult makes all relational operators false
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
	a, b = graph.Expand(a), graph.Expand(b)
	switch x := a.(type) {
	case int64, float64:
		if _, ok := toFloat(b); !ok {
			return 0, false
		}
		return graph.CompareNumbers(a, b)
	case DurationValue, PointValue, graph.Vector:
		// These can be equal, but none is less than another.
		return 0, valuesEqual(a, b)
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return 0, false
		}
		return compareMaps(x, y, orderCompare)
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
// lists compare element-wise then by length. An error is returned only when an operand pair cannot be compared.
func compareSameGroup(a, b any) (int, error) {
	a, b = graph.Expand(a), graph.Expand(b)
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
		order, _ := graph.CompareNumbers(a, b)
		return order, nil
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
	case graph.Vector:
		return compareVectors(va, b.(graph.Vector)), nil
	case UUIDValue:
		bv, ok := b.(UUIDValue)
		if !ok {
			return 0, nil
		}
		return bytes.Compare(va[:], bv[:]), nil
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
	case PathValue:
		return compareTotal([]any(va), []any(b.(PathValue)))
	case DurationValue:
		return compareDurations(va, b.(DurationValue)), nil
	case PointValue:
		return comparePoints(va, b.(PointValue)), nil
	case map[string]any:
		var failed error
		order, _ := compareMaps(va, b.(map[string]any), func(a, b any) (int, bool) {
			order, err := compareTotal(a, b)
			failed = err
			return order, err == nil
		})
		return order, failed
	default:
		order, _ := compareTemporalOrder(a, b)
		return order, nil
	}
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
		return nil, typeError("a regular expression must be a string, got %s", describe(r))
	}
	re, err := compileRegex(pat)
	if err != nil {
		return nil, err
	}
	return re.MatchWhole(s)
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

// evalLogical implements 3-valued logic for AND/OR/XOR. A decisive left
// boolean short-circuits the right operand; semantic analysis remains
// responsible for rejecting statically known non-boolean operands.
