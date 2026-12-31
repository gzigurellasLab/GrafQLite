package cypher

import (
	"maps"
	"slices"
)

// forgottenVariables has the patterns and subqueries of ORDER BY and WHERE
// after a projection that groups. The variables from before the projection have
// ended there, so that these parts can declare new ones with their names. It
// maps the text of each part to the names.
type forgottenVariables map[string][]string

// add adds the patterns and subqueries of the expression, except those that are
// columns and those in aggregates: they read the rows from before.
func (f forgottenVariables) add(expression Expr, columns map[string]bool, ended []string) {
	visitor := variableVisitor{
		skip: func(part Expr) bool {
			call, ok := part.(CallExpr)
			return ok && isAggregateFunction(call.Name)
		},
		visit: func(Expr, string) {},
		enter: func(part Expr, declared map[string]bool) {
			text := exprText(part)
			if columns[text] {
				return
			}
			f[text] = slices.DeleteFunc(slices.Clone(ended), func(name string) bool { return declared[name] })
		},
	}
	visitor.expressions(expression)
}

// removeFrom returns the row that the pattern or subquery reads.
func (f forgottenVariables) removeFrom(r row, part Expr) row {
	if len(f) == 0 {
		return r
	}
	names := f[exprText(part)]
	if len(names) == 0 {
		return r
	}
	r = maps.Clone(r)
	for _, name := range names {
		delete(r, name)
	}
	return r
}

// withoutForgotten returns the scope that the pattern or subquery reads.
func (s *semScope) withoutForgotten(part Expr) *semScope {
	if len(s.forgotten) == 0 {
		return s
	}
	names := s.forgotten[exprText(part)]
	scope := *s
	scope.forgotten = nil
	scope.vars = cloneVars(s.vars)
	for _, name := range names {
		delete(scope.vars, name)
	}
	return &scope
}

// forgottenAtRunTime returns the forgotten variables of ORDER BY or WHERE. The
// source is a row with the variables from before the projection.
func forgottenAtRunTime(ctx *EvalCtx, source row, p Projection, columns []string, expressions ...Expr) forgottenVariables {
	if !p.groups() {
		return nil
	}
	var ended []string
	for name := range source {
		if _, kept := ctx.outer[name]; !kept && !slices.Contains(columns, name) {
			ended = append(ended, name)
		}
	}
	forgotten := forgottenVariables{}
	texts := columnTexts(p)
	for _, expression := range expressions {
		forgotten.add(expression, texts, ended)
	}
	return forgotten
}

func (o *OrderClause) expressions() []Expr {
	expressions := make([]Expr, len(o.Items))
	for i, item := range o.Items {
		expressions[i] = item.Expr
	}
	return expressions
}
