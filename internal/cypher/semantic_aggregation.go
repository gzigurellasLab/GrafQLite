package cypher

// exprChildren invokes f on the immediate sub-expressions of e for container nodes.
func exprChildren(e Expr, f func(Expr)) {
	switch v := e.(type) {
	case BinExpr:
		f(v.L)
		f(v.R)
	case UnExpr:
		f(v.X)
	case ListExpr:
		for _, el := range v.Elems {
			f(el)
		}
	case MapExpr:
		for _, val := range v.Vals {
			f(val)
		}
	case MapCompExpr:
		f(v.In)
		f(v.Where)
		f(v.Key)
		f(v.Value)
	case MapProjectionExpr:
		f(v.Source)
		for _, entry := range v.Entries {
			f(entry.Expr)
		}
	case PropExpr:
		f(v.Target)
	case IndexExpr:
		f(v.Target)
		f(v.Index)
	case SliceExpr:
		if v.From != nil {
			f(v.From)
		}
		if v.To != nil {
			f(v.To)
		}
	}
}

// patternIn returns the first pattern in an expression that is used as a value.
func patternIn(e Expr) (pattern Expr) {
	walk(e, func(x Expr) bool {
		switch x.(type) {
		case ExistsExpr:
			return false // exists(pattern) is an ordinary boolean
		case PatternExpr:
			if pattern == nil {
				pattern = x
			}
			return false
		}
		return true
	})
	return pattern
}

// hasAggregateNoSubquery reports whether e contains an aggregate call,
// ignoring any nested subquery (EXISTS/COUNT scopes have their own rules).
func hasAggregateNoSubquery(e Expr) bool {
	found := false
	if e == nil {
		return false
	}
	walk(e, func(x Expr) bool {
		switch x.(type) {
		case SubqueryExpr:
			return false
		case CallExpr:
			if isAggregateFunction(x.(CallExpr).Name) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// containsRand reports whether e contains a rand() call.
func containsRand(e Expr) bool {
	found := false
	walk(e, func(x Expr) bool {
		if ce, ok := x.(CallExpr); ok && ce.Name == "rand" {
			found = true
			return false
		}
		return true
	})
	return found
}

// checkPredicate validates a WHERE expression: the whole
// expression must not be a statically-known non-boolean (e.g. a bare node).
func checkPredicate(s *semScope, e Expr) error {
	if err := checkExpr(s, e); err != nil {
		return err
	}
	return checkBoolean(s, e)
}
