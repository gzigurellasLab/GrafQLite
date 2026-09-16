package cypher

import (
	"fmt"
)

func checkProjectionOrder(s *semScope, nextVars map[string]semVar, p Projection, projHasAgg bool, isReturn bool) error {
	if p.Order == nil {
		return nil
	}
	orderScope := layerAliases(s, nextVars, !p.Distinct || !isReturn)
	for _, it := range p.Order.Items {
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
		if err := checkExpr(orderScope, it.Expr); err != nil {
			return err
		}
	}
	return nil
}

// checkProjectionWhere validates a WITH ... WHERE predicate. Both the incoming scope and the newly projected aliases are visible to
// the predicate (Neo4j allows either), so it is checked against their union with no shadowing.
func checkProjectionWhere(s *semScope, nextVars map[string]semVar, where Expr) error {
	if where == nil {
		return nil
	}
	whereScope := layerAliases(s, nextVars, true)
	return checkPredicate(whereScope, where)
}

// analyzeProjection validates RETURN/WITH items and updates the scope.
func analyzeProjection(s *semScope, p Projection, isReturn bool) error {
	if p.Star && isReturn && len(s.vars) == 0 {
		// RETURN * requires at least one variable in scope; WITH * with no
		// variables is a legal row passthrough.
		return fmt.Errorf("cypher: RETURN * is not allowed when there are no variables in scope")
	}
	seen := map[string]bool{}
	next := newSemScope()
	// AmbiguousAggregationExpression: a non-group-key variable mixed with an
	// aggregate inside a single computed (binary/unary) expression is invalid.
	if err := checkAmbiguousAggregation(p.Items); err != nil {
		return err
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
				return fmt.Errorf("cypher: expression in WITH must be aliased (use AS)")
			}
		}
		if name != "" {
			if seen[name] {
				return fmt.Errorf("cypher: multiple result columns with the same name are not allowed (column %q)", name)
			}
			seen[name] = true
			next.vars[name] = semVar{kind: inferredKind(s, it.Expr)}
		}
	}
	if p.Star {
		for name, v := range s.vars {
			next.vars[name] = v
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
	if err := checkProjectionWhere(s, next.vars, p.Where); err != nil {
		return err
	}
	if !isReturn {
		*s = *next
	} else {
		s.vars = next.vars
	}
	return nil
}

// checkExpr validates every variable reference in e is in scope, descending
// into local-binding constructs (list comps, predicates, reduce).
