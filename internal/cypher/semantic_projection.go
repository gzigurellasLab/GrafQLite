package cypher

import (
	"errors"
	"fmt"
)

func checkProjectionOrder(s *semScope, nextVars map[string]semVar, p Projection, projHasAgg bool, isReturn bool) error {
	if p.Order == nil {
		return nil
	}
	orderScope := layerAliases(s, nextVars, !p.GroupBySet && (!p.Distinct || !isReturn))
	for _, it := range p.Order.Items {
		if _, variable := it.Expr.(VarExpr); !variable && projectionContainsExpression(p, it.Expr) {
			continue // already checked as a projected expression
		}
		if !projHasAgg && hasAggregateNoSubquery(it.Expr) {
			return fmt.Errorf("cypher: aggregate functions in ORDER BY require aggregation in the projection")
		}
		if projHasAgg && hasAggregateNoSubquery(it.Expr) {
			for _, part := range orderNonAggParts(it.Expr) {
				switch part.(type) {
				case LitExpr, ParamExpr, VarExpr, PropExpr:
				default:
					return fmt.Errorf("cypher: ambiguous aggregation expression in ORDER BY")
				}
			}
		}
		if err := checkProjectionScopeExpr(s, nextVars, orderScope, it.Expr, p.GroupBySet); err != nil {
			// RETURN DISTINCT may order by the original expression when that exact
			// expression is part of the DISTINCT projection, even if it was given
			// an alias (or has no alias). Other pre-projection variables remain out
			// of scope, as required by Neo4j's DISTINCT ordering rules.
			if isReturn && p.Distinct && projectionContainsExpression(p, it.Expr) && checkExpr(s, it.Expr) == nil {
				continue
			}
			return err
		}
	}
	return nil
}

func projectionContainsExpression(projection Projection, expression Expr) bool {
	if expression == nil {
		return false
	}
	text := exprText(expression)
	for _, item := range projection.Items {
		if item.Expr != nil && exprText(item.Expr) == text {
			return true
		}
	}
	return false
}

// checkProjectionWhere validates a WITH ... WHERE predicate. Both the incoming scope and the newly projected aliases are visible to
// the predicate (Neo4j allows either), so it is checked against their union.
func checkProjectionWhere(s *semScope, nextVars map[string]semVar, where Expr, grouped bool) error {
	if where == nil {
		return nil
	}
	whereScope := layerAliases(s, nextVars, !grouped)
	if grouped {
		if err := checkProjectionScopeExpr(s, nextVars, whereScope, where, true); err != nil {
			return err
		}
	}
	return checkPredicate(whereScope, where)
}

func checkProjectionScopeExpr(source *semScope, projected map[string]semVar, visible *semScope, expression Expr, grouped bool) error {
	if err := checkExpr(visible, expression); err == nil {
		return nil
	} else if grouped {
		for _, name := range exprVars(expression) {
			if _, existedBeforeProjection := source.vars[name]; !existedBeforeProjection {
				continue
			}
			if _, isProjected := projected[name]; !isProjected {
				return fmt.Errorf("cypher: inaccessible variable %q after GROUP BY projection", name)
			}
		}
		return err
	} else {
		return err
	}
}

// analyzeProjection validates RETURN/WITH items and updates the scope.
func analyzeProjection(s *semScope, p Projection, isReturn bool) error {
	for _, bound := range []Expr{p.Skip, p.Limit} {
		if err := checkLiteralBound(bound); err != nil {
			return err
		}
	}
	groupKeys := []Expr(nil)
	if p.GroupBySet {
		if p.Star {
			return fmt.Errorf("cypher: GROUP BY cannot be combined with *")
		}
		if p.GroupByAll && len(p.GroupBy) != 0 {
			return fmt.Errorf("cypher: GROUP BY ALL cannot include explicit grouping keys")
		}
		var err error
		groupKeys, err = resolveProjectionGroupKeys(p)
		if err != nil {
			return err
		}
		for _, key := range groupKeys {
			if hasAggregateNoSubquery(key) {
				return fmt.Errorf("cypher: GROUP BY expressions cannot contain aggregate functions")
			}
			if err := checkExpr(s, key); err != nil {
				return err
			}
		}
	}
	if p.Star && isReturn && !s.hasOwnVariables() {
		// RETURN * requires at least one variable in scope; WITH * with no
		// variables is a legal row passthrough.
		return errorAt(p.at, "42I37", nil, "RETURN * is not allowed when there are no variables in scope")
	}
	if p.Star && len(p.Items) != 0 {
		names := make([]string, 0, len(s.vars))
		for name := range s.vars {
			names = append(names, name)
		}
		p = withStarItems(p, names)
	}
	seen := map[string]sourceOffset{} // the first item of each column
	next := childSemScope(s)
	for name, value := range s.imported {
		next.vars[name] = value
		next.imported[name] = value
	}
	// AmbiguousAggregationExpression: a non-group-key variable mixed with an
	// aggregate inside a single computed (binary/unary) expression is invalid.
	if p.GroupBySet && !p.GroupByAll {
		if err := checkExplicitGroupingItems(p.Items, groupKeys); err != nil {
			return err
		}
	} else {
		if err := checkAmbiguousAggregation(p.Items); err != nil {
			return err
		}
	}
	for _, it := range p.Items {
		// Pattern expressions are not allowed as projection items.
		if _, ok := it.Expr.(PatternExpr); ok {
			return fmt.Errorf("cypher: a pattern cannot be used in a RETURN/WITH projection")
		}
		if err := checkExpr(s, it.Expr); err != nil {
			return err
		}
		name := it.Alias
		if name == "" {
			if ve, ok := it.Expr.(VarExpr); ok {
				name = ve.Name
			}
		}
		if !isReturn {
			// WITH items that are bare expressions need an alias.
			if name == "" {
				return errorAt(it.at, "42N21", []any{"WITH"}, "Expression in WITH must be aliased (use AS)")
			}
		}
		if name == "" {
			// The column of an expression has a name, but is not a variable.
			column := colName(it)
			if first, ok := seen[column]; ok {
				return duplicateColumnError(s, first, it.aliasAt)
			}
			seen[column] = it.at
		} else {
			if _, imported := s.imported[name]; imported {
				variable, isSameVariable := it.Expr.(VarExpr)
				if !isSameVariable || variable.Name != name {
					return fmt.Errorf("cypher: scope-clause variable %q cannot be redeclared", name)
				}
			}
			if first, ok := seen[name]; ok {
				return duplicateColumnError(s, first, it.aliasAt)
			}
			seen[name] = it.at
			variable := semVar{
				kind:       inferredKind(s, it.Expr),
				cypherType: inferStaticCypherType(s, it.Expr),
			}
			if source, ok := it.Expr.(VarExpr); ok {
				if original, exists := s.vars[source.Name]; exists {
					variable.groupElement = original.groupElement
				}
			}
			next.vars[name] = variable
		}
	}
	if p.Star {
		for name, v := range s.vars {
			if !isUnnamed(name) {
				next.vars[name] = v
			}
		}
	}
	projHasAgg := false
	for _, it := range p.Items {
		if hasAggregateNoSubquery(it.Expr) {
			projHasAgg = true
		}
	}
	if err := checkProjectionOrder(s, next.vars, p, projHasAgg, isReturn); err != nil {
		return err
	}
	if err := checkProjectionWhere(s, next.vars, p.Where, p.GroupBySet); err != nil {
		return err
	}
	if !isReturn {
		*s = *next
	} else {
		s.vars = next.vars
	}
	return nil
}

// hasOwnVariables reports whether the scope has a variable that a CALL
// subquery did not import with a scope clause.
func (s *semScope) hasOwnVariables() bool {
	for name := range s.vars {
		if _, imported := s.imported[name]; !imported && !isUnnamed(name) {
			return true
		}
	}
	return false
}

func resolveProjectionGroupKeys(projection Projection) ([]Expr, error) {
	keys := make([]Expr, 0, len(projection.GroupBy))
	for _, key := range projection.GroupBy {
		if alias, ok := key.(VarExpr); ok {
			for _, item := range projection.Items {
				if item.Alias == alias.Name {
					key = item.Expr
					break
				}
				if item.Alias == "" {
					if variable, ok := item.Expr.(VarExpr); ok && variable.Name == alias.Name {
						key = item.Expr
						break
					}
				}
			}
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func checkExplicitGroupingItems(items []ReturnItem, keys []Expr) error {
	keySet := make(map[string]bool, len(keys))
	for _, key := range keys {
		keySet[exprText(key)] = true
	}
	for _, item := range items {
		if !hasAggregateNoSubquery(item.Expr) {
			if !explicitGroupingExpressionCovered(item.Expr, keySet) {
				return fmt.Errorf("cypher: projection expression %q is not a GROUP BY key", exprText(item.Expr))
			}
			continue
		}
		for _, component := range nonAggComponents(item.Expr) {
			if !explicitGroupingExpressionCovered(component, keySet) {
				return fmt.Errorf("cypher: expression %q is not a GROUP BY key", exprText(component))
			}
		}
	}
	return nil
}

func explicitGroupingExpressionCovered(expression Expr, keys map[string]bool) bool {
	if len(exprVars(expression)) == 0 || keys[exprText(expression)] {
		return true
	}
	switch value := expression.(type) {
	case BinExpr:
		return explicitGroupingExpressionCovered(value.L, keys) && explicitGroupingExpressionCovered(value.R, keys)
	case UnExpr:
		return explicitGroupingExpressionCovered(value.X, keys)
	case CallExpr:
		if isAggregateFunction(value.Name) {
			return false
		}
		for _, argument := range value.Args {
			if !explicitGroupingExpressionCovered(argument, keys) {
				return false
			}
		}
		return true
	case ListExpr:
		for _, element := range value.Elems {
			if !explicitGroupingExpressionCovered(element, keys) {
				return false
			}
		}
		return true
	case MapExpr:
		for _, element := range value.Vals {
			if !explicitGroupingExpressionCovered(element, keys) {
				return false
			}
		}
		return true
	case CaseExpr:
		if !explicitGroupingExpressionCovered(value.Operand, keys) || !explicitGroupingExpressionCovered(value.Else, keys) {
			return false
		}
		for _, branch := range value.Whens {
			if !explicitGroupingExpressionCovered(branch.When, keys) || !explicitGroupingExpressionCovered(branch.Then, keys) {
				return false
			}
			for _, comparison := range branch.Comparisons {
				if !explicitGroupingExpressionCovered(comparison.Value, keys) {
					return false
				}
			}
		}
		return true
	default:
		return false
	}
}

// checkExpr validates every variable reference in e is in scope, descending
// into local-binding constructs (list comps, predicates, reduce).

// checkLiteralBound checks a SKIP or LIMIT that does not depend on a parameter.
func checkLiteralBound(expression Expr) error {
	if expression == nil {
		return nil
	}
	value, constant, err := EvaluateConstantExpression(expression, nil)
	if !constant || err != nil {
		return nil
	}
	if literal, ok := expression.(LitExpr); ok && literal.Val == nil {
		return syntaxError(fmt.Errorf("cypher: null is not a valid number of rows: LIMIT and SKIP need a non-negative integer"))
	}
	if _, err = boundValue(value); err != nil && value != nil {
		return syntaxError(errors.New(err.Error()))
	}
	return nil
}

// duplicateColumnError is about the first of two items in Cypher 5, and about
// the name of the second in Cypher 25.
func duplicateColumnError(s *semScope, first, secondName sourceOffset) error {
	if s.isCypher25() {
		first = secondName
	}
	return errorAt(first, "42N38", nil, "Multiple result columns with the same name are not supported")
}
