package cypher

import (
	"slices"
	"strings"
)

// checkGrouping checks that the projection reads variables only in aggregates
// and in the expressions by which it groups the rows. The items of the
// projection must be valid.
func checkGrouping(s *semScope, p Projection, groupKeys []Expr) error {
	explicit := p.GroupBySet && !p.GroupByAll
	if !explicit {
		groupKeys = nil
		for _, item := range p.Items {
			// Neo4j does not look for other expressions than these in the
			// expressions that have aggregates.
			if owner, _ := ownerOfProperty(item.Expr); owner && !hasAggregateNoSubquery(item.Expr) {
				groupKeys = append(groupKeys, item.Expr)
			}
		}
	}
	keys := make(map[string]bool, len(groupKeys))
	for _, key := range groupKeys {
		keys[exprText(key)] = true
	}
	for _, item := range p.Items {
		if !explicit && !hasAggregateNoSubquery(item.Expr) {
			continue
		}
		if err := checkGrouped(s, item.Expr, keys); err != nil {
			return err
		}
	}
	return nil
}

// checkGrouped checks an expression of a projection that has aggregates.
func checkGrouped(s *semScope, expression Expr, keys map[string]bool) error {
	names, first := ungroupedVariables(s, expression, keys)
	if len(names) == 0 {
		return nil
	}
	return &placedError{
		place: place{offset: -1}, about: first, fromStart: true,
		message: "Aggregation column contains implicit grouping expressions. " +
			"For example, in 'RETURN n.a, n.a + n.b + count(*)' the aggregation expression 'n.a + n.b + count(*)' includes the implicit grouping key 'n.b'. " +
			"It may be possible to rewrite the query by extracting these grouping/aggregation expressions into a preceding WITH clause. " +
			"Illegal expression(s): " + strings.Join(names, ", "),
		code: "42I18", args: []any{listOfColumns(names, "`")},
	}
}

// ownerOfProperty reports if the expression is a variable or a property of one,
// and returns the name of the variable.
func ownerOfProperty(expression Expr) (bool, string) {
	if property, ok := expression.(PropExpr); ok {
		expression = property.Target
	}
	variable, ok := expression.(VarExpr)
	return ok, variable.Name
}

// ungroupedVariables returns the names of the variables that the expression
// reads outside of aggregates and of the keys, and where it reads the first.
func ungroupedVariables(s *semScope, expression Expr, keys map[string]bool) (names []string, first Expr) {
	visitVariables(expression, func(part Expr) bool {
		if call, ok := part.(CallExpr); ok && isAggregateFunction(call.Name) {
			return true
		}
		return keys[exprText(part)]
	}, func(variable Expr, name string) {
		if _, constant := s.imported[name]; constant {
			return // the subquery runs for one value of it
		}
		if !s.has(name) || slices.Contains(names, name) {
			return // a variable that a subquery declares
		}
		if names = append(names, name); first == nil {
			first = variable
		}
	})
	return names, first
}
