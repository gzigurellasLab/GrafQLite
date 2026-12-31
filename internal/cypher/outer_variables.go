package cypher

import (
	"cmp"
	"maps"
	"slices"
)

// keptVariables returns the outer variables that the subquery of an expression
// sees in all of its clauses, also after a WITH that does not list them. Neo4j
// does not let it declare one of them again. We do, and it hides the outer one.
func keptVariables[V any](clauses []Clause, outer map[string]V) map[string]V {
	if union, ok := subqueryUnion(clauses); ok {
		clauses = union.Query.Clauses
	}
	kept := maps.Clone(outer)
	hide := func(items []ReturnItem) {
		for _, item := range items {
			if variable, ok := item.Expr.(VarExpr); !ok || variable.Name != item.Alias {
				delete(kept, item.Alias)
			}
		}
	}
	for i, clause := range clauses {
		switch clause := clause.(type) {
		case ReturnClause:
			if i < len(clauses)-1 { // before NEXT
				hide(clause.Items)
			}
		case UnwindClause:
			delete(kept, clause.As)
		case ForClause:
			delete(kept, clause.Var)
		case LoadCSVClause:
			delete(kept, clause.As)
		case LetClause:
			hide(clause.Items)
		case WithClause:
			hide(clause.Items)
		case ConditionalClause:
			if i < len(clauses)-1 {
				for _, name := range queryColumns(clause.Branches[0].Query) {
					delete(kept, name)
				}
			}
		case CallClause:
			for _, item := range clause.Yields {
				delete(kept, cmp.Or(item.Alias, item.Col))
			}
		}
	}
	return kept
}

// importedNames returns the names of the variables that the subquery keeps.
func (c SubqueryClause) importedNames(outer row) []string {
	if !c.HasScopeClause {
		return nil
	}
	kept := keptVariables(c.Clauses, outer)
	if c.Scope != nil { // it is nil for CALL (*)
		maps.DeleteFunc(kept, func(name string, _ any) bool { return !slices.Contains(c.Scope, name) })
	}
	maps.DeleteFunc(kept, func(name string, _ any) bool { return isUnnamed(name) })
	return slices.Collect(maps.Keys(kept))
}

func (c SubqueryClause) importsVariables() bool {
	if c.HasScopeClause {
		return c.Scope == nil || len(c.Scope) != 0
	}
	with, _ := firstWith(c.Clauses)
	return with.Star || len(with.Items) != 0
}

// usesKeptVariables reports whether a clause ends the scope of variables, so
// that those that the subquery keeps matter.
func usesKeptVariables(clauses []Clause) bool {
	return slices.ContainsFunc(clauses, func(clause Clause) bool {
		switch clause := clause.(type) {
		case WithClause, NextClause:
			return true
		case ReturnClause:
			return clause.groups()
		}
		return false
	})
}

func firstRow(rows []row) row {
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}
