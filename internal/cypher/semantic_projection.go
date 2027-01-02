package cypher

import (
	"fmt"
	"slices"
)

func checkProjectionOrder(s *semScope, nextVars map[string]semVar, p Projection, isReturn bool) error {
	if p.Order == nil {
		return nil
	}
	for _, it := range p.Order.Items {
		if _, variable := it.Expr.(VarExpr); !variable && projectionContainsExpression(p, it.Expr) {
			continue // already checked as a projected expression
		}
		if !hasAggregate(p) && !(p.groups() && s.isCypher25()) {
			if err := checkOrderWithoutAggregates(s, p, it.Expr, isReturn); err != nil {
				return err
			}
		}
		if !s.isCypher25() { // allows only the aggregates that are columns
			if aggregate := firstAggregateOutside(it.Expr, columnTexts(p)); aggregate != nil {
				return notProjected(aggregate)
			}
		}
		if err := checkSubclause(s, nextVars, p, it.Expr, isReturn); err != nil {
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

// checkProjectionWhere validates the predicate of WITH ... WHERE.
func checkProjectionWhere(s *semScope, nextVars map[string]semVar, p Projection) error {
	if p.Where == nil {
		return nil
	}
	if s.isCypher25() && !p.groups() {
		if err := checkOrderWithoutAggregates(s, p, p.Where, false); err != nil {
			return err
		}
	}
	if !s.isCypher25() {
		if aggregate := firstAggregateOutside(p.Where, columnTexts(p)); aggregate != nil {
			return invalidAggregate(aggregate.(CallExpr))
		}
	}
	if err := checkSubclause(s, nextVars, p, p.Where, false); err != nil {
		return err
	}
	return checkBoolean(layerAliases(s, nextVars, true), p.Where)
}

// analyzeProjection validates RETURN/WITH items and updates the scope.
func analyzeProjection(s *semScope, p Projection, isReturn bool) error {
	for _, bound := range []rowBound{skipBound(p), limitBound(p)} {
		if err := bound.check(s); err != nil {
			return err
		}
	}
	groupKeys := []Expr(nil)
	if p.GroupBySet {
		if p.GroupByAll && len(p.GroupBy) != 0 {
			return fmt.Errorf("cypher: GROUP BY ALL cannot include explicit grouping keys")
		}
		var err error
		groupKeys, err = resolveProjectionGroupKeys(p)
		if err != nil {
			return err
		}
		for _, key := range groupKeys {
			if call, found := firstAggregate(key).(CallExpr); found {
				return invalidAggregate(call)
			}
			if err := checkExpr(s, key); err != nil {
				return invalidGroupKey(p, err)
			}
		}
	}
	if p.Star && isReturn && !s.hasOwnVariables() {
		// RETURN * requires at least one variable in scope; WITH * with no
		// variables is a legal row passthrough.
		return errorAt(p.at, "42I37", nil, "RETURN * is not allowed when there are no variables in scope")
	}
	if p.Star && (len(p.Items) != 0 || p.groups()) {
		names := make([]string, 0, len(s.vars))
		for name := range s.vars {
			if !isUnnamed(name) {
				names = append(names, name)
			}
		}
		p = withStarItems(p, names)
	}
	seen := map[string]sourceOffset{} // the first item of each column
	var redeclared error              // reported after other errors of the items
	next := childSemScope(s)
	for name, value := range s.imported {
		next.vars[name] = value
		next.imported[name] = value
	}
	for _, it := range p.Items {
		// Pattern expressions are not allowed as projection items.
		if _, ok := it.Expr.(PatternExpr); ok {
			return patternAsValue(it.Expr)
		}
		if err := checkAggregating(s, it.Expr); err != nil {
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
			if variable, ok := it.Expr.(VarExpr); redeclared == nil && !isReturn && (!ok || variable.Name != name) {
				redeclared = s.declareAgain(it.aliasAt, name)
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
	if redeclared != nil {
		return redeclared
	}
	if err := checkGrouping(s, p, groupKeys); err != nil {
		return invalidGroupKey(p, err)
	}
	if p.Star {
		for name, v := range s.vars {
			if !isUnnamed(name) {
				next.vars[name] = v
			}
		}
	}
	if err := checkProjectionOrder(s, next.vars, p, isReturn); err != nil {
		return err
	}
	if err := checkProjectionWhere(s, next.vars, p); err != nil {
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

// invalidGroupKey replaces an error of a projection if a grouping key uses a
// column of the projection in an expression.
func invalidGroupKey(p Projection, err error) error {
	for _, key := range p.GroupBy {
		if _, variable := key.(VarExpr); variable || p.Star {
			continue
		}
		for _, name := range exprVars(key) {
			if slices.ContainsFunc(p.Items, func(item ReturnItem) bool { return colName(item) == name }) {
				text := filterText(key)
				return &placedError{place: place{offset: -1}, about: key, code: "42I80", args: []any{text, name}, message: fmt.Sprintf("The grouping element '%s' is not a valid grouping key. A grouping element that references the projection item alias `%s` must be a simple variable reference.", text, name)}
			}
		}
	}
	return err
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

// checkExpr validates every variable reference in e is in scope, descending
// into local-binding constructs (list comps, predicates, reduce).

// duplicateColumnError is about the first of two items in Cypher 5, and about
// the name of the second in Cypher 25.
func duplicateColumnError(s *semScope, first, secondName sourceOffset) error {
	if s.isCypher25() {
		first = secondName
	}
	return sameColumnNames(first)
}

func sameColumnNames(at sourceOffset) error {
	return errorAt(at, "42N38", nil, "Multiple result columns with the same name are not supported")
}
