package cypher

import (
	"slices"
	"strings"
)

// firstWith returns the WITH at the start of a subquery, after USE or not. In
// a CALL without a scope clause it imports variables.
func firstWith(clauses []Clause) (WithClause, bool) {
	if at := firstWithAt(clauses); at >= 0 {
		return clauses[at].(WithClause), true
	}
	return WithClause{}, false
}

func firstWithAt(clauses []Clause) int {
	for i, clause := range clauses[:min(2, len(clauses))] {
		switch clause.(type) {
		case WithClause:
			return i
		case UseClause:
			if i == 0 {
				continue
			}
		}
		break
	}
	return -1
}

// importingWith returns the WITH that imports variables, which is one with a
// star or with a variable of the outer rows. WITH 1 AS a is like any other WITH.
func importingWith(clauses []Clause, outer map[string]semVar) (WithClause, bool) {
	with, ok := firstWith(clauses)
	if !ok || with.Star {
		return with, ok
	}
	return with, slices.ContainsFunc(with.Items, func(item ReturnItem) bool {
		return slices.ContainsFunc(exprVars(item.Expr), func(name string) bool {
			_, exists := outer[name]
			return exists
		})
	})
}

// checkImportingWith checks the importing WITH at the start of a subquery.
func checkImportingWith(clauses []Clause) error {
	at := firstWithAt(clauses)
	p := clauses[at].(WithClause).Projection
	wrong := func(what, message string) error {
		return misplacedClause(&clauses[at], "42I28", []any{what}, "Importing WITH should consist only of simple references to outside variables. "+message)
	}
	for _, item := range p.Items {
		if variable, ok := item.Expr.(VarExpr); !ok || item.Alias != "" && item.Alias != variable.Name {
			what := exprText(item.Expr)
			if _, ok := item.Expr.(BinExpr); ok {
				what = strings.TrimSuffix(strings.TrimPrefix(what, "("), ")")
			}
			if item.Alias != "" {
				what += " AS " + item.Alias
			}
			return wrong(what, "Aliasing or expressions are not supported.")
		}
	}
	for _, subclause := range []struct {
		name string
		used bool
	}{{"DISTINCT", p.Distinct}, {"ORDER BY", p.Order != nil}, {"WHERE", p.Where != nil}, {"SKIP", p.Skip != nil}, {"LIMIT", p.Limit != nil}} {
		if subclause.used {
			return wrong(subclause.name, subclause.name+" is not allowed.")
		}
	}
	return nil
}

// onlyImports reports whether a WITH just names variables.
func onlyImports(p Projection) bool {
	if p.Distinct || p.Order != nil || p.Where != nil || p.Skip != nil || p.Limit != nil {
		return false
	}
	return !slices.ContainsFunc(p.Items, func(item ReturnItem) bool {
		variable, ok := item.Expr.(VarExpr)
		return !ok || item.Alias != "" && item.Alias != variable.Name
	})
}
