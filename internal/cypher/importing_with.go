package cypher

import (
	"fmt"
	"slices"
)

// firstWith returns the WITH at the start of a subquery, after USE or not. In
// a CALL without a scope clause it imports variables.
func firstWith(clauses []Clause) (WithClause, bool) {
	if len(clauses) > 0 {
		if _, use := clauses[0].(UseClause); use {
			clauses = clauses[1:]
		}
	}
	if len(clauses) == 0 {
		return WithClause{}, false
	}
	with, ok := clauses[0].(WithClause)
	return with, ok
}

// importingWith returns the WITH that imports variables, which is one with a
// star or with a variable of the outer rows. WITH 1 AS a is like any other WITH.
func importingWith(clauses []Clause, outer map[string]semVar) (WithClause, bool) {
	with, ok := firstWith(clauses)
	if !ok || with.Star {
		return with, ok
	}
	return with, slices.ContainsFunc(with.expressions(), func(expression Expr) bool {
		return slices.ContainsFunc(exprVars(expression), func(name string) bool {
			_, exists := outer[name]
			return exists
		})
	})
}

// expressions returns the expressions of a projection and of its subclauses.
func (p Projection) expressions() []Expr {
	expressions := []Expr{p.Skip, p.Limit, p.Where}
	for _, item := range p.Items {
		expressions = append(expressions, item.Expr)
	}
	if p.Order != nil {
		for _, item := range p.Order.Items {
			expressions = append(expressions, item.Expr)
		}
	}
	return expressions
}

func checkImportingWith(with WithClause) error {
	p := with.Projection
	if p.Distinct || p.Where != nil || p.Order != nil || p.Skip != nil || p.Limit != nil {
		return fmt.Errorf("cypher: importing WITH in a CALL subquery can contain only direct variable references")
	}
	for _, item := range p.Items {
		if variable, ok := item.Expr.(VarExpr); !ok || item.Alias != "" && item.Alias != variable.Name {
			return fmt.Errorf("cypher: importing WITH in a CALL subquery can contain only direct variable references")
		}
	}
	return nil
}
