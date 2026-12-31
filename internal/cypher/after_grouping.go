package cypher

import (
	"fmt"
	"slices"
)

// groups reports if the projection makes groups of its rows.
func (p Projection) groups() bool {
	return p.Distinct || p.GroupBySet || hasAggregate(p)
}

// columnTexts has the text of the expression of each column.
func columnTexts(p Projection) map[string]bool {
	texts := map[string]bool{}
	for _, item := range p.Items {
		texts[exprText(item.Expr)] = true
	}
	return texts
}

// aggregatesOfSubclauses returns the aggregates of each ORDER BY item and of
// WHERE, for those that have any.
func (p Projection) aggregatesOfSubclauses() [][]*CallExpr {
	var all [][]*CallExpr
	add := func(expression Expr) {
		if calls := collectAggregates(expression); len(calls) > 0 {
			all = append(all, calls)
		}
	}
	if p.Order != nil {
		for _, item := range p.Order.Items {
			add(item.Expr)
		}
	}
	add(p.Where)
	return all
}

// checkSubclause checks an expression of ORDER BY or WHERE. It can read the
// columns of the projection and the variables from before. But after a
// projection that groups, it can read the latter only in aggregates and in the
// expressions that the projection groups by.
func checkSubclause(s *semScope, columns map[string]semVar, p Projection, expression Expr, isReturn bool) error {
	scope := layerAliases(s, columns, true)
	if !p.groups() {
		return checkExpr(scope, expression)
	}
	keys := columnTexts(p)
	scope.aggregates = withAggregates
	if err := checkExpr(scope, expression); err != nil {
		return err
	}
	before := childSemScope(s)
	before.imported = s.imported
	for name, variable := range s.vars {
		if _, isColumn := columns[name]; !isColumn {
			before.vars[name] = variable
		}
	}
	if hasAggregateNoSubquery(expression) {
		if err := checkAggregatesOfSubclause(s, columns, p, expression, keys); err != nil {
			return err
		}
		if !s.isCypher25() {
			keys = keysBesideAggregates(p)
		}
		return checkGrouped(before, expression, keys)
	}
	names, variable := ungroupedVariables(before, expression, keys)
	if len(names) == 0 {
		return nil
	}
	clause, using := "WITH", "`DISTINCT` or an aggregation"
	if isReturn {
		clause = "RETURN"
	}
	if s.isCypher25() {
		using = "`DISTINCT`, an aggregation, or a `GROUP BY` clause"
	}
	return &placedError{
		place: place{offset: -1}, about: variable, fromStart: true,
		message: "In a WITH/RETURN with DISTINCT or an aggregation, it is not possible to access variables declared before the WITH/RETURN: " + names[0],
		code:    "42N44", args: []any{names[0], clause, using},
	}
}

// keysBesideAggregates returns the columns that an expression with aggregates
// can repeat in Cypher 5: openCypher rejects those that are more than a variable
// or a property and have no alias. Neo4j accepts them.
func keysBesideAggregates(p Projection) map[string]bool {
	keys := map[string]bool{}
	for _, item := range p.Items {
		simple, _ := ownerOfProperty(item.Expr)
		if _, variable := item.Expr.(VarExpr); variable || simple || item.Alias != "" || hasAggregateNoSubquery(item.Expr) {
			keys[exprText(item.Expr)] = true
		}
	}
	return keys
}

// checkAggregatesOfSubclause checks that the aggregates, which read the rows
// from before the projection, do not read its columns.
func checkAggregatesOfSubclause(s *semScope, columns map[string]semVar, p Projection, expression Expr, keys map[string]bool) error {
	var err error
	for _, aggregate := range collectAggregates(expression) {
		if keys[exprText(*aggregate)] {
			continue
		}
		for _, argument := range aggregate.Args {
			visitVariables(argument, nil, func(_ Expr, name string) {
				_, isColumn := columns[name]
				passed := s.has(name) && !slices.ContainsFunc(p.Items, func(item ReturnItem) bool {
					same, ok := item.Expr.(VarExpr)
					return item.Alias == name && !(ok && same.Name == name)
				})
				if isColumn && !passed && err == nil {
					err = &placedError{
						place: place{offset: -1}, about: expression,
						message: fmt.Sprintf("Aggregation in subclause expression is not allowed to reference variables declared in the same clause: `%s`.", name),
						code:    "42I79", args: []any{name},
					}
				}
			})
		}
	}
	return err
}
