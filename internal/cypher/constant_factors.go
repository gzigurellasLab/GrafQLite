package cypher

// constantFactor splits a product into its constant factor and the rest, and
// returns how many constants the factor combines. Neo4j multiplies the
// constants first: x * 0.1 * 0.2 is x * 0.02, which can have other digits.
func constantFactor(product BinExpr) (rest Expr, constant any, count int) {
	rest = product.L
	constant, ok := constantNumber(product.R)
	if !ok {
		rest = product.R
		if constant, ok = constantNumber(product.L); !ok {
			return product, nil, 0
		}
	}
	inner, isProduct := rest.(BinExpr)
	if !isProduct || inner.Op != "*" {
		return rest, constant, 1
	}
	innerRest, innerConstant, count := constantFactor(inner)
	if count == 0 {
		return rest, constant, 1
	}
	combined, err := arith("*", innerConstant, constant)
	if err != nil {
		return rest, constant, 1 // too large: multiply one by one
	}
	return innerRest, combined, count + 1
}

// constantNumber returns the number that literals and arithmetic with them give.
func constantNumber(expression Expr) (any, bool) {
	switch expression := expression.(type) {
	case LitExpr:
		switch expression.Val.(type) {
		case int64, float64:
			return expression.Val, true
		}
	case UnExpr:
		if expression.Op != "-" && expression.Op != "+" {
			return nil, false
		}
		number, ok := constantNumber(expression.X)
		if !ok || expression.Op == "+" {
			return number, ok
		}
		number, err := arith("-", int64(0), number)
		return number, err == nil
	case BinExpr:
		switch expression.Op {
		case "+", "-", "*", "/", "%", "^":
		default:
			return nil, false
		}
		right, ok := constantNumber(expression.R)
		if !ok {
			return nil, false
		}
		left, ok := constantNumber(expression.L)
		if !ok {
			return nil, false
		}
		number, err := arith(expression.Op, left, right)
		return number, err == nil
	}
	return nil, false
}
