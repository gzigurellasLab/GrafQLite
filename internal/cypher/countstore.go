package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// storedCount stands for matches that a query only counts. The graph knows how
// many nodes a label and how many relationships a type has.
type storedCount struct {
	as            string
	nodes         []string // for each node of the match its label, or ""
	relationships bool
	types         []string
}

func (storedCount) isClause() {}

func (c storedCount) value(g *graph.Graph) int64 {
	if c.relationships {
		if len(c.types) == 0 {
			return int64(g.RelCount())
		}
		total := 0
		for _, name := range slices.Compact(slices.Sorted(slices.Values(c.types))) {
			total += g.RelCountByType(name)
		}
		return int64(total)
	}
	product := int64(1)
	for _, label := range c.nodes {
		if label == "" {
			product *= int64(g.NodeCount())
		} else {
			product *= int64(g.NodeCountByLabel(label))
		}
	}
	return product
}

func (c storedCount) execute(g *graph.Graph, ctx *EvalCtx, rows []row) []row {
	ctx.recordDBHits(1)
	counted := row{}
	if len(rows) != 0 {
		counted = maps.Clone(rows[0])
	}
	counted[c.as] = c.value(g)
	return []row{counted}
}

func (c storedCount) operator() (string, string) {
	operator, counted := "NodeCountFromCountStore", ""
	if c.relationships {
		operator = "RelationshipCountFromCountStore"
		counted = "()-[]->()"
		if len(c.types) != 0 {
			counted = "()-[:" + strings.Join(c.types, "|") + "]->()"
		}
	} else {
		var nodes []string
		for _, label := range c.nodes {
			if label != "" {
				label = ":" + label
			}
			nodes = append(nodes, "("+label+")")
		}
		counted = strings.Join(nodes, ", ")
	}
	return operator, fmt.Sprintf("count( %s ) AS %s", counted, planName(c.as))
}

// useStoredCounts replaces the first matches of a query that only counts their
// rows. The names are the variables that have a value before the query. An
// EntityAccessFilter hides elements, which the counts of the graph include.
func useStoredCounts(clauses []Clause, names []string, params Params) []Clause {
	if _, filtered := params[EntityAccessFilterParam]; filtered {
		return clauses
	}
	count := storedCount{}
	matched := map[string]bool{}
	matches := 0
	for ; matches < len(clauses); matches++ {
		match, ok := clauses[matches].(MatchClause)
		if !ok {
			break
		}
		if count.relationships || !count.add(match, matched) {
			return clauses
		}
	}
	if matches == 0 || matches == len(clauses) || slices.ContainsFunc(names, func(name string) bool { return matched[name] }) {
		return clauses
	}
	var projection Projection
	var projected Clause
	switch clause := clauses[matches].(type) {
	case ReturnClause:
		projection = clause.Projection
	case WithClause:
		projection = clause.Projection
	default:
		return clauses
	}
	if projection.Star || projection.GroupBySet || projection.GroupByAll || len(projection.GroupBy) != 0 || len(projection.Items) == 0 {
		return clauses
	}
	for count.as = "anon_0"; slices.Contains(names, count.as); {
		count.as += "_"
	}
	if name := colName(projection.Items[0]); len(projection.Items) == 1 && countsRows(projection.Items[0].Expr, matched) {
		count.as = name
	}
	items := make([]ReturnItem, len(projection.Items))
	for i, item := range projection.Items {
		items[i] = item
		items[i].Alias = colName(item)
		expression, counts := withStoredCount(item.Expr, count.as, matched)
		if !counts || len(collectAggregates(expression)) != 0 {
			return clauses
		}
		for name := range referencedVariables(expression) {
			if name != count.as {
				return clauses
			}
		}
		items[i].Expr = expression
	}
	projection.Items = items
	if projection.Order != nil {
		for _, item := range projection.Order.Items {
			if len(collectAggregates(item.Expr)) != 0 {
				return clauses
			}
		}
	}
	projected = ReturnClause{projection}
	if _, with := clauses[matches].(WithClause); with {
		projected = WithClause{projection}
	}
	return append([]Clause{count, projected}, clauses[matches+1:]...)
}

// storedRowCount returns the number of rows of a subquery that EXISTS or COUNT
// needs only the number of, if the graph knows it.
func storedRowCount(g *graph.Graph, clauses []Clause, input row, params Params) (int64, bool) {
	if len(clauses) == 0 || g == nil {
		return 0, false
	}
	if returned, ok := clauses[len(clauses)-1].(ReturnClause); ok {
		if returned.Distinct || returned.Skip != nil || returned.Limit != nil {
			return 0, false
		}
		for _, item := range returned.Items {
			if _, variable := item.Expr.(VarExpr); !variable {
				return 0, false
			}
		}
		clauses = clauses[:len(clauses)-1]
	}
	counting := ReturnClause{Projection{Items: []ReturnItem{{Expr: CallExpr{Name: "count", Star: true}, Alias: "rows"}}}}
	planned := useStoredCounts(append(slices.Clone(clauses), counting), slices.Collect(maps.Keys(input)), params)
	count, ok := planned[0].(storedCount)
	return count.value(g), ok && len(planned) == 2
}

// partContinues tells whether a part of the query gets rows from another part.
func (q *Query) partContinues(part *Query) bool {
	return q.continued || part == q.NextQuery ||
		part == q.Union && slices.ContainsFunc(q.Clauses, func(clause Clause) bool { _, next := clause.(NextClause); return next })
}

// add takes a match into the count if it is of single nodes with at most one
// label, or of all relationships of some types.
func (c *storedCount) add(match MatchClause, matched map[string]bool) bool {
	if match.Optional || match.Where != nil || match.QuantifiedPruneWhere != nil || match.Search != nil || len(match.PlannerHints) != 0 {
		return false
	}
	for _, pattern := range match.Patterns {
		if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" || pattern.ShortestPath != "" || pattern.SubpathVar != "" ||
			pattern.Quantified != nil || pattern.Prefix != nil || pattern.Where != nil {
			return false
		}
		names := 0
		for _, element := range pattern.Elements {
			var name string
			switch element := element.(type) {
			case NodeElem:
				if len(element.Labels) > 1 || len(element.DynamicLabels) != 0 || element.LabelExpr != nil || len(element.Props) != 0 || element.Where != nil ||
					len(element.Labels) != 0 && len(pattern.Elements) != 1 {
					return false
				}
				name = element.Var
			case RelElem:
				if element.VarLength || element.Dir == DirEither || len(element.DynamicTypes) != 0 || len(element.Props) != 0 || element.Where != nil {
					return false
				}
				name = element.Var
			}
			if name != "" {
				names++
				if matched[name] {
					return false
				}
				matched[name] = true
			}
		}
		if len(pattern.Elements) == 1 {
			c.nodes = append(c.nodes, strings.Join(pattern.Elements[0].(NodeElem).Labels, ""))
			continue
		}
		if len(pattern.Elements) != 3 || len(match.Patterns) != 1 || len(c.nodes) != 0 {
			return false
		}
		c.relationships, c.types = true, pattern.Elements[1].(RelElem).Types
	}
	return len(match.Patterns) != 0
}

// countsRows tells whether an expression is the number of rows: count(*), or
// count of a variable that always has a value.
func countsRows(expression Expr, matched map[string]bool) bool {
	call, ok := expression.(CallExpr)
	if !ok || !strings.EqualFold(call.Name, "count") || call.Distinct {
		return false
	}
	if call.Star || len(call.Args) != 1 {
		return call.Star && len(call.Args) == 0
	}
	variable, ok := call.Args[0].(VarExpr)
	return ok && matched[variable.Name]
}

// withStoredCount puts a variable in the place of the counts of an expression,
// and tells whether there are any.
func withStoredCount(expression Expr, name string, matched map[string]bool) (Expr, bool) {
	if countsRows(expression, matched) {
		return VarExpr{Name: name}, true
	}
	found := false
	replaced := func(part Expr) Expr {
		part, counts := withStoredCount(part, name, matched)
		found = found || counts
		return part
	}
	all := func(parts []Expr) []Expr {
		parts = slices.Clone(parts)
		for i := range parts {
			parts[i] = replaced(parts[i])
		}
		return parts
	}
	switch value := expression.(type) {
	case BinExpr:
		value.L, value.R = replaced(value.L), replaced(value.R)
		expression = value
	case UnExpr:
		value.X = replaced(value.X)
		expression = value
	case CallExpr:
		if !isAggregateFunction(value.Name) {
			value.Args = all(value.Args)
			expression = value
		}
	case ListExpr:
		value.Elems = all(value.Elems)
		expression = value
	case MapExpr:
		value.Vals = all(value.Vals)
		expression = value
	}
	return expression, found
}
