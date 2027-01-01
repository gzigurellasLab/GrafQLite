package cypher

import (
	"fmt"
	"slices"
)

func checkExpr(s *semScope, e Expr) error {
	if e == nil {
		return nil
	}
	switch v := e.(type) {
	case VarExpr:
		if !s.has(v.Name) {
			return undefinedVariable(v.Name)
		}
		delete(s.redeclarable, v.Name)
		return s.referCreated(v.Name)
	case PropExpr:
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		s.noteOwner(v.Target)
		if typ := inferStaticCypherType(s, v.Target); staticallyCannotHaveProperties(typ) {
			return s.typeMismatch(v.Target, roleOf(v.Target), propertyOwners, typ)
		}
	case IndexExpr:
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		if err := checkExpr(s, v.Index); err != nil {
			return err
		}
		s.noteOwner(v.Target)
		return checkIndexTypes(s, v)
	case SliceExpr:
		if err := checkExpr(s, v.Target); err != nil {
			return err
		}
		if err := checkExpr(s, v.From); err != nil {
			return err
		}
		if err := checkExpr(s, v.To); err != nil {
			return err
		}
		if err := checkStaticType(s, v.Target, "LIST<ANY>"); err != nil {
			return err
		}
		for _, bound := range []Expr{v.From, v.To} {
			if bound == nil {
				continue
			}
			if err := checkStaticType(s, bound, "INTEGER"); err != nil {
				return err
			}
		}
		return nil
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
		s.noteOwner(v.Source)
		if typ := inferStaticCypherType(s, v.Source); staticallyCannotHaveProperties(typ) {
			return s.typeMismatch(v.Source, roleOf(v.Source), []string{"MAP", "NODE", "RELATIONSHIP"}, typ)
		}
		for _, entry := range v.Entries {
			if err := checkExpr(s, entry.Expr); err != nil {
				return err
			}
		}
	case ListCompExpr:
		if err := checkExpr(s, v.In); err != nil {
			return err
		}
		if err := checkStaticType(s, v.In, "LIST<ANY>"); err != nil {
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
		if err := checkExpr(s, v.In); err != nil {
			return err
		}
		source := "LIST<ANY>"
		if v.KeyVar != "" {
			source = "MAP"
		}
		if err := checkStaticType(s, v.In, source); err != nil {
			return err
		}
		if actual := inferStaticCypherType(s, v.In); source == "MAP" && (actual == "NODE" || actual == "RELATIONSHIP") {
			return s.typeMismatch(v.In, roleOf(v.In), []string{source}, actual)
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars)
		if v.KeyVar != "" {
			sub.vars[v.KeyVar] = semVar{kind: "value", cypherType: "STRING"}
			sub.vars[v.ValueVar] = semVar{kind: "value"}
		} else {
			sub.vars[v.ValueVar] = semVar{kind: "value", cypherType: inferStaticListElementType(s, v.In)}
		}
		if err := checkExpr(sub, v.Where); err != nil {
			return err
		}
		if err := checkBoolean(sub, v.Where); err != nil {
			return err
		}
		if err := checkExpr(sub, v.Key); err != nil {
			return err
		}
		if err := checkStaticType(sub, v.Key, "STRING"); err != nil {
			return err
		}
		return checkExpr(sub, v.Value)
	case PatternCompExpr:
		s = s.withoutForgotten(v)
		if v.Pattern.ShortestPath != "" {
			if err := checkShortestPathExpr(s, v.Pattern); err != nil {
				return err
			}
		}
		sub, err := patternComprehensionScope(s, v.Pattern)
		if err != nil {
			return err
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
		if isArithmetic(v.Op) {
			_, err := checkArithmetic(s, v)
			return err
		}
		if err := checkExpr(s, v.L); err != nil {
			return err
		}
		if err := checkExpr(s, v.R); err != nil {
			return err
		}
		switch v.Op {
		case "AND", "OR", "XOR":
			if err := checkBooleanRole(s, v.L, ""); err != nil {
				return err
			}
			return checkBooleanRole(s, v.R, "")
		case "=~":
			if err := checkStaticType(s, v.L, "STRING"); err != nil {
				return err
			}
			return checkStaticType(s, v.R, "STRING")
		case "IN":
			return checkStaticType(s, v.R, "LIST<ANY>")
		}
		return nil
	case UnExpr:
		if err := checkExpr(s, v.X); err != nil {
			return err
		}
		if v.Op == "NOT" {
			return checkBooleanRole(s, v.X, "")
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
		if err := checkStaticType(s, v.List, "LIST<ANY>"); err != nil {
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
			return undefinedVariable(v.Var)
		}
		if err := s.referCreated(v.Var); err != nil {
			return err
		}
		return checkLabelPredicateOperand(s, VarExpr{Name: v.Var})
	case TypePredicate:
		return checkExpr(s, v.Value)
	case ReduceExpr:
		if err := checkExpr(s, v.Init); err != nil {
			return err
		}
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		if err := checkStaticType(s, v.List, "LIST<ANY>"); err != nil {
			return err
		}
		sub := reduceScope(s, v) // the body sees outer variables too
		if err := checkExpr(sub, v.Body); err != nil {
			return err
		}
		return checkReduceTypes(s, v.Body, inferStaticCypherType(s, v.Init), inferStaticCypherType(sub, v.Body))
	case AllReduceExpr:
		if !s.isCypher25() {
			return unknownFunction("allReduce")
		}
		if err := checkExpr(s, v.Init); err != nil {
			return err
		}
		if err := checkExpr(s, v.List); err != nil {
			return err
		}
		if err := checkStaticType(s, v.List, "LIST<ANY>"); err != nil {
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
		if !slices.ContainsFunc(possibleTypes(initialType), func(typ string) bool { return acceptsStaticType(typ, stepType) }) {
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
		s.noteOwner(v.Value)
		return checkLabelExpr(s, v.Expr)
	case SubqueryExpr:
		return checkSubqueryExpr(s.withoutForgotten(v), v)
	case PatternExpr:
		s = s.withoutForgotten(v)
		// A pattern predicate cannot introduce new (unbound) variables.
		if err := checkBoundPattern(s, v.Pattern, newInPatternExpression); err != nil {
			return err
		}
		sub := childSemScope(s)
		sub.vars = cloneVars(s.vars)
		return analyzePattern(sub, v.Pattern, nil, map[string]bool{})
	case LitExpr, ParamExpr:
	}
	return nil
}

// staticallyCannotHaveProperties identifies types whose values can never be
// property containers. Keep this deliberately narrow: MAP, graph entities,
// temporal values, points, unknown values, and NULL retain their own semantics.
func staticallyCannotHaveProperties(typ string) bool {
	return !slices.ContainsFunc(possibleTypes(typ), func(typ string) bool { return slices.Contains(propertyOwners, typ) })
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
	if err := wrongShortestPathCall(v); err != nil {
		return err
	}
	known := isKnownFunction(v.Name) && (s.isCypher25() || !isCypher25OnlyFunction(v.Name))
	if v.Distinct && !isAggregateFunction(v.Name) && (known || !s.isCypher25()) && !(s.isCypher25() && isTemporalFunction(v.Name)) {
		return distinctInFunction(v.Name)
	}
	if !known {
		return unknownFunction(v.Name)
	}
	if err := checkArgumentCount(s, v); err != nil {
		return err
	}
	use := s.aggregates
	if isAggregateFunction(v.Name) {
		if err := checkAggregate(s, v); err != nil {
			return err
		}
		use = insideAggregate
	}
	err := s.using(use, func() error {
		for _, a := range v.Args {
			if err := checkExpr(s, a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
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
				return patternInSize(a)
			}
		}
	}
	if err := checkPercentileLiteral(v); err != nil {
		return err
	}
	return checkArgTypes(s, v)
}

// checkSubqueryExpr checks a subquery in an expression. Its clauses can use all
// variables around it.
func checkSubqueryExpr(s *semScope, v SubqueryExpr) error {
	if err := v.checkBody(); err != nil {
		return err
	}
	if union, ok := subqueryUnion(v.Clauses); ok {
		return analyzeSubqueryUnion(s, union, true)
	}
	if err := checkClauses(v.Clauses); err != nil {
		return err
	}
	sub := childSemScope(s)
	sub.vars, sub.imported = cloneVars(s.vars), keptVariables(v.Clauses, s.vars)
	for _, c := range v.Clauses {
		if err := analyzeClause(sub, c); err != nil {
			return err
		}
	}
	return nil
}

// checkBody rejects a subquery that updates the graph or has the wrong end.
func (v SubqueryExpr) checkBody() error {
	name, kind := "An Exists", "Exists"
	switch v.Kind {
	case "count":
		name, kind = "A Count", "Count"
	case "collect":
		name, kind = "A Collect", "Collect"
	}
	wrong := func(code, message string, args ...any) error {
		return &placedError{place: place{offset: -1}, about: v, code: code, args: args, message: name + " Expression " + message}
	}
	if HasWrite(&Query{Clauses: v.Clauses}) {
		return wrong("42N57", "cannot contain any updates", kind)
	}
	union, ok := subqueryUnion(v.Clauses)
	if !ok {
		union = UnionClause{Query: &Query{Clauses: v.Clauses}}
	}
	unionError := checkUnion(union.Query, true)
	if placed, ok := unionError.(*placedError); ok && placed.code != "42N39" {
		return unionError
	}
	for part := union.Query; part != nil; part = part.Union {
		if v.Kind == "collect" {
			if returnsStar(part.Clauses) || unionError != nil || len(subqueryOutputNames(part.Clauses)) != 1 {
				return wrong("42N22", "must end with a single return column.")
			}
		} else if endsInFinish(part.Clauses) {
			return wrong("42I57", "cannot contain a query ending with FINISH.", name)
		}
	}
	if unionError != nil || v.Kind == "exists" || union.Query.Union == nil || union.Query.UnionAll || !returnsNothing(union.Query) {
		return unionError
	}
	for part := union.Query; part != nil; part = part.Union {
		if err := checkConclusion(part.Clauses); err != nil {
			return err
		}
	}
	return nil
}

// patternComprehensionScope returns the scope of WHERE and of the result of a
// pattern comprehension. The path variable is known only there, and hides an
// outer variable or a variable of the pattern with its name.
func patternComprehensionScope(s *semScope, pattern Pattern) (*semScope, error) {
	scope := childSemScope(s)
	scope.vars = cloneVars(s.vars)
	name := pattern.PathVar
	if err := analyzePattern(scope, withoutPathVariable(pattern), nil, map[string]bool{}); err != nil {
		return nil, err
	}
	if name != "" {
		scope.vars[name] = semVar{kind: "path"}
	}
	return scope, nil
}

func withoutPathVariable(pattern Pattern) Pattern {
	pattern.PathVar = ""
	if pattern.Prefix != nil {
		prefix := withoutPathVariable(*pattern.Prefix)
		pattern.Prefix = &prefix
	}
	if pattern.Quantified != nil {
		quantified := *pattern.Quantified
		quantified.Pattern = withoutPathVariable(quantified.Pattern)
		pattern.Quantified = &quantified
	}
	return pattern
}
