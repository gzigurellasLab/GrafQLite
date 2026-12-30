package cypher

import (
	"fmt"
	"slices"
	"strings"
)

func checkExpr(s *semScope, e Expr) error {
	if e == nil {
		return nil
	}
	switch v := e.(type) {
	case VarExpr:
		if !s.has(v.Name) {
			return fmt.Errorf("cypher: variable %q not defined", v.Name)
		}
		delete(s.redeclarable, v.Name)
	case PropExpr:
		if ve, ok := v.Target.(VarExpr); ok {
			if sv, ok := s.vars[ve.Name]; ok && sv.kind == "path" {
				// A path has no properties; accessing .name on a path fails.
				return fmt.Errorf("cypher: cannot access property on a path (variable %q)", ve.Name)
			}
		}
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		if typ := inferStaticCypherType(s, v.Target); staticallyCannotHaveProperties(typ) {
			return fmt.Errorf("cypher: cannot access property %q on a value of type %s", v.Key, typ)
		}
	case IndexExpr:
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		return checkExpr(s, v.Index)
	case SliceExpr:
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		if err := checkExpr(s, v.From); err != nil {
			return err
		}
		return checkExpr(s, v.To)
	case ListExpr:
		for _, el := range v.Elems {
			if err := checkExpr(s, el); err != nil {
				return err
			}
		}
	case MapExpr:
		for _, el := range v.Vals {
			if err := checkExpr(s, el); err != nil {
				return err
			}
		}
	case MapProjectionExpr:
		if err := checkExpr(s, v.Source); err != nil {
			return err
		}
		for _, entry := range v.Entries {
			if err := checkExpr(s, entry.Expr); err != nil {
				return err
			}
		}
	case ListCompExpr:
		// Aggregates may appear in the iterable (e.g. [x IN collect(p) | ...]) but
		// not in the WHERE or result clauses.
		if hasAggregateNoSubquery(v.Where) || hasAggregateNoSubquery(v.Result) {
			return fmt.Errorf("cypher: aggregate functions are not allowed in list comprehensions")
		}
		if err := checkExpr(s, v.In); err != nil {
			return err
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars) // comprehension body sees outer variables
		sub.vars[v.Var] = semVar{kind: "value", cypherType: inferStaticListElementType(s, v.In)}
		if err := checkExpr(sub, v.Where); err != nil {
			return err
		}
		if err := checkBoolean(sub, v.Where); err != nil {
			return err
		}
		return checkExpr(sub, v.Result)
	case MapCompExpr:
		if hasAggregateNoSubquery(v.Where) || hasAggregateNoSubquery(v.Key) || hasAggregateNoSubquery(v.Value) {
			return fmt.Errorf("cypher: aggregate functions are not allowed in map comprehensions")
		}
		if err := checkExpr(s, v.In); err != nil {
			return err
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars)
		if v.KeyVar != "" {
			sub.vars[v.KeyVar] = semVar{kind: "value"}
		}
		sub.vars[v.ValueVar] = semVar{kind: "value"}
		if err := checkExpr(sub, v.Where); err != nil {
			return err
		}
		if err := checkExpr(sub, v.Key); err != nil {
			return err
		}
		return checkExpr(sub, v.Value)
	case PatternCompExpr:
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars)
		if err := analyzePattern(sub, v.Pattern, false, map[string]bool{}); err != nil {
			return err
		}
		if v.Pattern.PathVar != "" {
			sub.vars[v.Pattern.PathVar] = semVar{kind: "path"}
		}
		if err := checkExpr(sub, v.Where); err != nil {
			return err
		}
		if err := checkBoolean(sub, v.Where); err != nil {
			return err
		}
		return checkExpr(sub, v.Result)
	case CaseExpr:
		if err := checkExpr(s, v.Operand); err != nil {
			return err
		}
		for _, w := range v.Whens {
			if len(w.Comparisons) > 0 {
				for _, comparison := range w.Comparisons {
					if comparison.Labeled != nil {
						if v.Operand == nil {
							return fmt.Errorf("cypher: WHEN IS LABELED requires a simple CASE operand")
						}
						if err := checkLabelPredicateOperand(s, v.Operand); err != nil {
							return err
						}
						if err := checkLabelExpr(s, *comparison.Labeled); err != nil {
							return err
						}
					} else if err := checkExpr(s, comparison.Value); err != nil {
						return err
					}
				}
			} else if w.Labeled != nil {
				if v.Operand == nil {
					return fmt.Errorf("cypher: WHEN IS LABELED requires a simple CASE operand")
				}
				if err := checkLabelPredicateOperand(s, v.Operand); err != nil {
					return err
				}
				if err := checkLabelExpr(s, *w.Labeled); err != nil {
					return err
				}
			} else if err := checkExpr(s, w.When); err != nil {
				return err
			} else if v.Operand == nil {
				if err := checkBoolean(s, w.When); err != nil {
					return err
				}
			}
			if err := checkExpr(s, w.Then); err != nil {
				return err
			}
		}
		return checkExpr(s, v.Else)
	case BinExpr:
		if err := checkExpr(s, v.L); err != nil {
			return err
		}
		if err := checkExpr(s, v.R); err != nil {
			return err
		}
		if v.Op == "AND" || v.Op == "OR" || v.Op == "XOR" {
			for _, operand := range []Expr{v.L, v.R} {
				if err := checkBoolean(s, operand); err != nil {
					return err
				}
			}
		}
		if v.Op == "+" {
			left, right := inferStaticCypherType(s, v.L), inferStaticCypherType(s, v.R)
			if left == "MAP" && right == "MAP" {
				return fmt.Errorf("cypher: Type mismatch: expected List<T> but was Map")
			}
			if left == "MAP" && right == "STRING" || left == "STRING" && right == "MAP" {
				return fmt.Errorf("cypher: Type mismatch: expected Boolean, Float, Integer, Point, String, Duration, Date, Time, LocalTime, LocalDateTime, DateTime, Vector or List<T> but was Map")
			}
		}
		if v.Op == "||" {
			left, right := inferStaticCypherType(s, v.L), inferStaticCypherType(s, v.R)
			unknown := func(typ string) bool {
				return typ == "" || typ == "ANY" || typ == "NULL" || strings.Contains(typ, " | ")
			}
			if !unknown(left) && !unknown(right) {
				bothStrings := left == "STRING" && right == "STRING"
				bothLists := strings.HasPrefix(left, "LIST<") && strings.HasPrefix(right, "LIST<")
				if !bothStrings && !bothLists {
					return fmt.Errorf("cypher: type mismatch for operator ||: expected compatible strings or lists but got %s and %s", left, right)
				}
			}
		}
		if v.Op == "+" {
			left, right := inferStaticCypherType(s, v.L), inferStaticCypherType(s, v.R)
			if left == "MAP" && right == "MAP" {
				return fmt.Errorf("cypher: Type mismatch: expected List<T> but was Map")
			}
			if left == "MAP" && right != "" && right != "NULL" && !strings.HasPrefix(right, "LIST<") {
				return fmt.Errorf("cypher: Type mismatch: expected List<T> but was %s", titleCypherType(right))
			}
			if right == "MAP" && left != "" && left != "NULL" && !strings.HasPrefix(left, "LIST<") {
				return fmt.Errorf("cypher: Type mismatch: expected List<T> but was %s", titleCypherType(left))
			}
			leftNumeric := left == "INTEGER" || left == "FLOAT"
			rightNumeric := right == "INTEGER" || right == "FLOAT"
			if left == "BOOLEAN" && rightNumeric {
				return fmt.Errorf("cypher: Type mismatch: expected String or List<T> but was %s", titleCypherType(right))
			}
			if right == "BOOLEAN" && leftNumeric {
				return fmt.Errorf("cypher: Type mismatch: expected String or List<T> but was %s", titleCypherType(left))
			}
		}
		return nil
	case UnExpr:
		if err := checkExpr(s, v.X); err != nil {
			return err
		}
		if v.Op == "NOT" {
			return checkBoolean(s, v.X)
		}
		return checkSignOperand(s, v)
	case CallExpr:
		return checkCallExpr(s, v)
	case ExistsExpr:
		return checkExpr(s, v.Arg)
	case PredCallExpr:
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars) // quantifier body sees outer variables
		sub.vars[v.Var] = semVar{kind: "value", cypherType: inferStaticListElementType(s, v.List)}
		if err := checkExpr(sub, v.Where); err != nil {
			return err
		}
		return checkBoolean(sub, v.Where)
	case HasLabelExpr:
		if !s.has(v.Var) {
			return fmt.Errorf("cypher: variable %q not defined", v.Var)
		}
	case TypePredicate:
		return checkExpr(s, v.Value)
	case ReduceExpr:
		if err := checkExpr(s, v.Init); err != nil {
			return err
		}
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars) // reduce body sees outer variables
		sub.vars[v.AccVar] = semVar{kind: "value"}
		sub.vars[v.ListVar] = semVar{kind: "value"}
		return checkExpr(sub, v.Body)
	case AllReduceExpr:
		if err := checkExpr(s, v.Init); err != nil {
			return err
		}
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		initialType := inferStaticCypherType(s, v.Init)
		if initialType == "NULL" {
			initialType = ""
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars)
		sub.vars[v.AccVar] = semVar{kind: "value", cypherType: initialType}
		sub.vars[v.ListVar] = semVar{kind: "value", cypherType: inferStaticListElementType(s, v.List)}
		if err := checkExpr(sub, v.Step); err != nil {
			return err
		}
		if err := checkPredicate(sub, v.Predicate); err != nil {
			return err
		}
		stepType := inferStaticCypherType(sub, v.Step)
		if stepType == "NULL" {
			stepType = ""
		}
		wrongType := func(typ string) bool { return !acceptsStaticType(initialType, typ) }
		if initialType != "" && stepType != "" && slices.ContainsFunc(splitStaticCypherTypeUnion(stepType), wrongType) {
			return fmt.Errorf("cypher: allReduce() reducer has type %s, but accumulator initial value has type %s", stepType, initialType)
		}
		return nil
	case LabeledExpr:
		if err := checkExpr(s, v.Value); err != nil {
			return err
		}
		if err := checkLabelPredicateOperand(s, v.Value); err != nil {
			return err
		}
		return checkLabelExpr(s, v.Expr)
	case SubqueryExpr:
		return checkSubqueryExpr(s, v)
	case PatternExpr:
		// A pattern predicate cannot introduce new (unbound) variables.
		for _, el := range v.Pattern.Elements {
			if ne, ok := el.(NodeElem); ok && ne.Var != "" && !s.has(ne.Var) {
				return fmt.Errorf("cypher: variable %q not defined", ne.Var)
			}
			if re, ok := el.(RelElem); ok && re.Var != "" && !s.has(re.Var) {
				return fmt.Errorf("cypher: variable %q not defined", re.Var)
			}
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars)
		return analyzePattern(sub, v.Pattern, false, map[string]bool{})
	case LitExpr, ParamExpr:
	}
	return nil
}

// staticallyCannotHaveProperties identifies types whose values can never be
// property containers. Keep this deliberately narrow: MAP, graph entities,
// temporal values, points, unknown values, and NULL retain their own semantics.
func staticallyCannotHaveProperties(typ string) bool {
	switch typ {
	case "BOOLEAN", "FLOAT", "INTEGER", "STRING", "VECTOR":
		return true
	}
	return strings.HasPrefix(typ, "LIST<")
}

func expressionContainsSubquery(expression Expr) bool {
	contains := func(expressions ...Expr) bool {
		for _, child := range expressions {
			if expressionContainsSubquery(child) {
				return true
			}
		}
		return false
	}
	containsLabel := func(label LabelExpr) bool { return labelExprContainsSubquery(label) }
	switch value := expression.(type) {
	case SubqueryExpr, PatternExpr:
		return true
	case ExistsExpr:
		return expressionContainsSubquery(value.Arg)
	case PropExpr:
		return contains(value.Target)
	case IndexExpr:
		return contains(value.Target, value.Index)
	case SliceExpr:
		return contains(value.Target, value.From, value.To)
	case ListExpr:
		return contains(value.Elems...)
	case MapExpr:
		return contains(value.Vals...)
	case MapProjectionExpr:
		if contains(value.Source) {
			return true
		}
		for _, entry := range value.Entries {
			if expressionContainsSubquery(entry.Expr) {
				return true
			}
		}
	case ListCompExpr:
		return contains(value.In, value.Where, value.Result)
	case MapCompExpr:
		return contains(value.In, value.Where, value.Key, value.Value)
	case PatternCompExpr:
		return true
	case CaseExpr:
		if contains(value.Operand, value.Else) {
			return true
		}
		for _, branch := range value.Whens {
			if contains(branch.When, branch.Then) || branch.Labeled != nil && containsLabel(*branch.Labeled) {
				return true
			}
			for _, comparison := range branch.Comparisons {
				if contains(comparison.Value) || comparison.Labeled != nil && containsLabel(*comparison.Labeled) {
					return true
				}
			}
		}
	case BinExpr:
		return contains(value.L, value.R)
	case UnExpr:
		return contains(value.X)
	case CallExpr:
		return contains(value.Args...)
	case PredCallExpr:
		return contains(value.List, value.Where)
	case ReduceExpr:
		return contains(value.Init, value.List, value.Body)
	case AllReduceExpr:
		return contains(value.Init, value.List, value.Step, value.Predicate)
	case LabeledExpr:
		return contains(value.Value) || containsLabel(value.Expr)
	}
	return false
}

func labelExprContainsSubquery(expression LabelExpr) bool {
	if expressionContainsSubquery(expression.Dynamic) {
		return true
	}
	if expression.Left != nil && labelExprContainsSubquery(*expression.Left) {
		return true
	}
	return expression.Right != nil && labelExprContainsSubquery(*expression.Right)
}

// checkCallExpr validates a function call expression: the name must be known, every argument must itself be valid, size() rejects bare patterns, aggregates may not embed rand(), and the argument types must match.
func checkCallExpr(s *semScope, v CallExpr) error {
	if !isKnownFunction(v.Name) {
		return fmt.Errorf("cypher: unknown function %q()", v.Name)
	}
	if err := checkArgumentCount(s, v); err != nil {
		return err
	}
	for _, a := range v.Args {
		if err := checkExpr(s, a); err != nil {
			return err
		}
	}
	if aggregate, exists := lookupUserAggregateFunction(v.Name); exists {
		if v.Star || len(v.Args) < aggregate.minArgs || aggregate.maxArgs >= 0 && len(v.Args) > aggregate.maxArgs {
			return fmt.Errorf("cypher: invalid number of arguments for aggregate function %s()", v.Name)
		}
	}
	// size() rejects a bare pattern argument (use a pattern comprehension instead).
	if v.Name == "size" {
		for _, a := range v.Args {
			if _, ok := a.(PatternExpr); ok {
				return fmt.Errorf("cypher: size() does not accept a pattern argument")
			}
		}
	}
	if isAggregateFunction(v.Name) {
		for _, a := range v.Args {
			if containsRand(a) {
				return fmt.Errorf("cypher: non-deterministic function rand() cannot be used inside an aggregate")
			}
		}
	}
	if err := checkPercentileLiteral(v); err != nil {
		return err
	}
	return checkArgTypes(s, v)
}

// checkSubqueryExpr validates an EXISTS/COUNT subquery. An exists subquery may not contain update clauses; the inner
// clauses are analyzed in a scope that inherits all outer variables.
func checkSubqueryExpr(s *semScope, v SubqueryExpr) error {
	if v.Kind == "exists" || v.Kind == "count" || v.Kind == "collect" {
		for _, c := range v.Clauses {
			if HasWrite(&Query{Clauses: []Clause{c}}) {
				return fmt.Errorf("cypher: %s subquery cannot contain a write clause", strings.ToUpper(v.Kind))
			}
		}
	}
	if union, ok := subqueryUnion(v.Clauses); ok {
		if err := analyzeSubqueryUnion(s, union, true); err != nil {
			return err
		}
	} else {
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars)
		for _, c := range v.Clauses {
			if err := analyzeClause(sub, c); err != nil {
				return err
			}
		}
	}
	if v.Kind == "collect" && len(subqueryOutputNames(v.Clauses)) != 1 {
		return fmt.Errorf("cypher: COLLECT subquery must return exactly one column")
	}
	return nil
}

// isDeletableExpr reports whether e is statically a node, relationship, path,
// or a list of those (the only things DELETE accepts).
func isDeletableExpr(s *semScope, e Expr) bool {
	switch v := e.(type) {
	case VarExpr:
		return true // could be a node/rel/path/list at runtime; runtime validates
	case ListExpr:
		return true
	case IndexExpr, SliceExpr:
		return true // indexing into a list of nodes is a valid delete
	case PropExpr:
		// A property read on a statically-typed node or relationship yields a scalar
		// (not deletable); on any other base (a map, an unknown value) it may yield an
		// entity such as DELETE m.node, so defer the check to runtime.
		switch staticKind(s, v.Target) {
		case "node", "rel":
			return false
		default:
			return true
		}
	case LitExpr, BinExpr, UnExpr, CallExpr:
		return false // computational expressions are never deletable entities
	}
	return true
}
