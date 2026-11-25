package cypher

import (
	"fmt"
	"reflect"
)

func evalLogical(r row, c *EvalCtx, b BinExpr) (any, error) {
	l, err := evalExpr(r, c, b.L)
	if err != nil {
		return nil, err
	}
	left, isLeftBoolean := l.(bool)
	if l != nil && !isLeftBoolean {
		return nil, fmt.Errorf("cypher: %s requires boolean operands, got %s", b.Op, describe(l))
	}
	if b.Op == "AND" && isLeftBoolean && !left {
		if staticallyKnownNonBoolean(b.R) {
			return nil, fmt.Errorf("cypher: %s requires boolean operands", b.Op)
		}
		return false, nil
	}
	if b.Op == "OR" && isLeftBoolean && left {
		if staticallyKnownNonBoolean(b.R) {
			return nil, fmt.Errorf("cypher: %s requires boolean operands", b.Op)
		}
		return true, nil
	}
	rv, err := evalExpr(r, c, b.R)
	if err != nil {
		return nil, err
	}
	if rv != nil && !isBool(rv) {
		return nil, fmt.Errorf("cypher: %s requires boolean operands, got %s", b.Op, describe(rv))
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

func staticallyKnownNonBoolean(expression Expr) bool {
	typ := inferStaticCypherType(nil, expression)
	return typ != "" && typ != "ANY" && typ != "BOOLEAN" && typ != "NULL"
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
	equal, isNull := equalThreeWay(a, b)
	return !isNull && equal
}

// compare orders two comparable values (numbers or strings).
