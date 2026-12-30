package cypher

import "strings"

// EvaluateConstantExpression evaluates an expression that depends only on
// literals and query parameters. The boolean is false for expressions that
// refer to row variables, graph entities, or non-deterministic/graph functions.
// Callers that make authorization decisions can use that distinction to fall
// back to a conservative wildcard privilege instead of guessing a token.
func EvaluateConstantExpression(expression Expr, params Params) (value any, constant bool, err error) {
	defer recoverPanic(&err)
	if !authorizationConstantExpr(expression) {
		return nil, false, nil
	}
	value, err = evalExpr(row{}, NewEvalCtx(nil, params), expression)
	return value, true, err
}

func authorizationConstantExpr(expression Expr) bool {
	safe := func(expressions ...Expr) bool {
		for _, expression := range expressions {
			if !authorizationConstantExpr(expression) {
				return false
			}
		}
		return true
	}
	switch value := expression.(type) {
	case LitExpr, ParamExpr:
		return true
	case ListExpr:
		return safe(value.Elems...)
	case MapExpr:
		return safe(value.Vals...)
	case BinExpr:
		return safe(value.L, value.R)
	case UnExpr:
		return safe(value.X)
	case IndexExpr:
		return safe(value.Target, value.Index)
	case SliceExpr:
		parts := []Expr{value.Target}
		if value.From != nil {
			parts = append(parts, value.From)
		}
		if value.To != nil {
			parts = append(parts, value.To)
		}
		return safe(parts...)
	case CaseExpr:
		parts := make([]Expr, 0, len(value.Whens)*2+2)
		if value.Operand != nil {
			parts = append(parts, value.Operand)
		}
		for _, branch := range value.Whens {
			parts = append(parts, branch.When, branch.Then)
			for _, comparison := range branch.Comparisons {
				if comparison.Labeled != nil {
					// Pattern-dependent label comparators cannot be safely folded
					// during authorization preflight.
					return false
				}
				parts = append(parts, comparison.Value)
			}
		}
		if value.Else != nil {
			parts = append(parts, value.Else)
		}
		return safe(parts...)
	case CallExpr:
		// Only deterministic scalar functions whose implementations do not
		// inspect graph state are safe to pre-evaluate for authorization.
		switch strings.ToLower(value.Name) {
		case "tolower", "toupper", "trim", "ltrim", "rtrim", "tostring", "tointeger", "tofloat", "coalesce", "left", "right", "substring", "replace", "reverse", "size", "cardinality", "point", "date", "datetime", "localdatetime", "time", "localtime", "duration":
			return safe(value.Args...)
		default:
			return false
		}
	default:
		return false
	}
}
