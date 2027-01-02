package cypher

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func evalLogical(r row, c *EvalCtx, b BinExpr) (any, error) {
	if literal, ok := booleanLiteral(b.R); ok && b.Op != "XOR" && literal == (b.Op == "OR") {
		return literal, nil // whatever the other side is, even an error
	}
	l, err := evalExpr(r, c, b.L)
	if err != nil {
		return nil, err
	}
	if literal, ok := booleanLiteral(b.R); ok && l != nil && !isBool(l) && (b.Op != "XOR" || !literal) {
		return besideLiteral(b.Op, literal, l), nil
	}
	if l, err = condition(l); err != nil {
		return nil, err
	}
	left, isLeftBoolean := l.(bool)
	if b.Op == "AND" && isLeftBoolean && !left {
		if staticallyKnownNonBoolean(b.R) {
			return nil, notPredicateExpression(r, c, b.R)
		}
		return false, nil
	}
	if b.Op == "OR" && isLeftBoolean && left {
		if staticallyKnownNonBoolean(b.R) {
			return nil, notPredicateExpression(r, c, b.R)
		}
		return true, nil
	}
	rv, err := evalExpr(r, c, b.R)
	if err != nil {
		return nil, err
	}
	if literal, ok := booleanLiteral(b.L); ok && rv != nil && !isBool(rv) && (b.Op != "XOR" || !literal) {
		return besideLiteral(b.Op, literal, rv), nil
	}
	if rv, err = condition(rv); err != nil {
		return nil, err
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

// notPredicateExpression is the error for an expression that never gives a BOOLEAN.
func notPredicateExpression(r row, c *EvalCtx, e Expr) error {
	value, err := evalExpr(r, c, e)
	if err != nil {
		return err
	}
	return notPredicate(value)
}

func booleanLiteral(e Expr) (value, ok bool) {
	if literal, isLiteral := e.(LitExpr); isLiteral {
		value, ok = literal.Val.(bool)
	}
	return value, ok
}

// condition returns the BOOLEAN or null that a value stands for in a condition. A
// list is true if it has elements, and a map always.
func condition(value any) (any, error) {
	switch value := value.(type) {
	case nil, bool:
		return value, nil
	case []any:
		return len(value) > 0, nil
	case map[string]any:
		return true, nil
	}
	return nil, notPredicate(value)
}

// besideLiteral is the result of AND, OR or XOR for a literal and a value that is
// not a BOOLEAN. Neo4j leaves out the literal if it cannot change the result, and
// then does not look at the type of the value.
func besideLiteral(operator string, literal bool, value any) any {
	if operator == "XOR" || literal == (operator == "AND") {
		return value
	}
	return literal
}

func staticallyKnownNonBoolean(expression Expr) bool {
	typ := inferStaticCypherType(nil, expression)
	return !acceptsStaticType("BOOLEAN", typ)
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
// null as false.
func boolVal(v any) (bool, error) {
	value, err := condition(v)
	holds, _ := value.(bool)
	return holds, err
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
	a, b = graph.Expand(a), graph.Expand(b)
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
	switch a.(type) {
	case int64, float64:
		order, ok := graph.CompareNumbers(a, b)
		return ok && order == 0, false
	}
	if eq, ok := temporalEqual(a, b); ok {
		return eq, false
	}
	return sameEntity(a, b) || reflect.DeepEqual(a, b), false
}

// sameEntity tells whether both are the same node, relationship or path.
func sameEntity(a, b any) bool {
	switch a := a.(type) {
	case *graph.Node:
		b, ok := b.(*graph.Node)
		return ok && a.Same(b)
	case *graph.Relationship:
		b, ok := b.(*graph.Relationship)
		return ok && a.Same(b)
	case PathValue:
		b, ok := b.(PathValue)
		return ok && slices.EqualFunc(a, b, sameEntity)
	}
	return false
}

// temporalEqual reports whether a and b are the same temporal or point type and
// compare equal by value (not by reflect.DeepEqual). ok is false when a and b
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
	case PointValue:
		bv, ok := b.(PointValue)
		if !ok {
			return false, false
		}
		return av.SRID == bv.SRID && av.HasZ == bv.HasZ && av.X == bv.X && av.Y == bv.Y && (!av.HasZ || av.Z == bv.Z), true
	}
	order, ok := compareTemporalOrder(a, b)
	return ok && order == 0, ok
}

// Equal tells whether a = b is true in a query.
func Equal(a, b any) bool { return valuesEqual(a, b) }

func valuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	equal, isNull := equalThreeWay(a, b)
	return !isNull && equal
}

// compare orders two comparable values (numbers or strings).
