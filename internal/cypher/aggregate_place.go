package cypher

import "fmt"

// aggregateUse says if the expression that is checked can have an aggregate.
// Scopes made from another one start with noAggregates.
type aggregateUse int

const (
	noAggregates aggregateUse = iota
	withAggregates
	insideAggregate
)

// checkAggregating checks an expression in which aggregates are allowed.
func checkAggregating(s *semScope, expression Expr) error {
	return s.using(withAggregates, func() error { return checkExpr(s, expression) })
}

func (s *semScope) using(use aggregateUse, check func() error) error {
	defer func(before aggregateUse) { s.aggregates = before }(s.aggregates)
	s.aggregates = use
	return check()
}

// checkAggregate checks that the aggregate is in a place that allows it.
func checkAggregate(s *semScope, call CallExpr) error {
	switch s.aggregates {
	case noAggregates:
		return invalidAggregate(call)
	case insideAggregate:
		return misplacedAggregate(call, "Can't use aggregate functions inside of aggregate functions.")
	}
	for _, argument := range call.Args {
		if containsRand(argument) {
			return &placedError{place: place{offset: -1}, message: "Can't use non-deterministic (random) functions inside of aggregate functions.", code: "22N34"}
		}
	}
	return nil
}

func invalidAggregate(call CallExpr) error {
	return misplacedAggregate(call, fmt.Sprintf("Invalid use of aggregating function %s(...) in this context", registeredName(call.Name)))
}

func misplacedAggregate(expression Expr, message string) error {
	text := exprText(expression)
	switch expression := expression.(type) {
	case CallExpr:
		text = registeredName(expression.Name) + text[len(expression.Name):]
	case BinExpr:
		text = text[1 : len(text)-1] // without the parentheses
	}
	return &placedError{place: place{offset: -1}, about: expression, message: message, code: "42I24", args: []any{text}}
}

func registeredName(name string) string {
	if registered := functionNames()[name]; registered != "" {
		return registered
	}
	return name
}

// checkOrderWithoutAggregates checks an expression of ORDER BY if the
// projection has no aggregate.
func checkOrderWithoutAggregates(s *semScope, p Projection, expression Expr, isReturn bool) error {
	if !hasAggregateNoSubquery(expression) {
		return nil
	}
	if s.isCypher25() {
		return notProjected(expression)
	}
	clause := "WITH"
	if isReturn {
		clause = "RETURN"
	}
	return errorAt(p.at, "42N23", []any{clause}, "Cannot use aggregation in ORDER BY if there are no aggregate expressions in the preceding "+clause)
}

// notProjected is the error about an expression with aggregates that has to be a
// column of the projection.
func notProjected(expression Expr) error {
	return misplacedAggregate(expression, fmt.Sprintf("Illegal aggregation expression(s) in order by: %s. If an aggregation expression is used in order by, "+
		"it also needs to be a projection item on it's own. For example, in 'RETURN n.a, 1 + count(*) ORDER BY count(*) + 1' the aggregation expression 'count(*) + 1' "+
		"is not a projection item on its own, but it could be rewritten to 'RETURN n.a, 1 + count(*) AS cnt ORDER BY 1 + count(*)'.",
		misplacedAggregate(expression, "").(*placedError).args[0]))
}

// firstAggregate returns the first aggregate in the expression, or nil.
func firstAggregate(expression Expr) Expr { return firstAggregateOutside(expression, nil) }

// firstAggregateOutside leaves out the columns, whose text is given.
func firstAggregateOutside(expression Expr, columns map[string]bool) Expr {
	var first Expr
	walk(expression, func(x Expr) bool {
		if len(columns) != 0 && columns[exprText(x)] {
			return false
		}
		if call, ok := x.(CallExpr); ok && first == nil && isAggregateFunction(call.Name) {
			first = call
		}
		_, subquery := x.(SubqueryExpr)
		return first == nil && !subquery
	})
	return first
}
