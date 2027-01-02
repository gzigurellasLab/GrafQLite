package cypher

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// relationshipCount returns the number of rows of a subquery that only matches
// the relationships of a node that it knows, such as COUNT { (a)-[:KNOWS]->() }.
// The matcher would read each relationship and the node at its other end.
func relationshipCount(ctx *EvalCtx, clauses []Clause, r row) (count int64, known bool) {
	if ctx.entityAccessFilter != nil { // it hides elements
		return 0, false
	}
	switch len(clauses) {
	case 1:
	case 2:
		if returned, ok := clauses[1].(ReturnClause); !ok || !keepsRows(returned) {
			return 0, false
		}
	default:
		return 0, false
	}
	match, ok := clauses[0].(MatchClause)
	if !ok || match.Optional || match.Where != nil || match.QuantifiedPruneWhere != nil || match.Search != nil ||
		len(match.PlannerHints) != 0 || len(match.Patterns) != 1 {
		return 0, false
	}
	pattern := match.Patterns[0]
	if len(pattern.Elements) != 3 || pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.ShortestPath != "" || pattern.SubpathVar != "" || pattern.Quantified != nil || pattern.Prefix != nil || pattern.Where != nil {
		return 0, false
	}
	first, relationship, last := pattern.Elements[0].(NodeElem), pattern.Elements[1].(RelElem), pattern.Elements[2].(NodeElem)
	if relationship.VarLength || len(relationship.DynamicTypes) != 0 || len(relationship.Props) != 0 || relationship.Where != nil ||
		!anyNode(first) || !anyNode(last) || hasValue(r, relationship.Var) ||
		first.Var != "" && first.Var == last.Var || hasValue(r, first.Var) == hasValue(r, last.Var) {
		return 0, false
	}
	start, forwards, backwards := first.Var, graph.Outgoing, graph.Incoming
	if hasValue(r, last.Var) {
		start, forwards, backwards = last.Var, backwards, forwards
	}
	direction := graph.Either
	switch relationship.Dir {
	case DirOutgoing:
		direction = forwards
	case DirIncoming:
		direction = backwards
	}
	if r[start] == nil {
		return 0, true
	}
	node, ok := r[start].(*graph.Node)
	if !ok || !ctx.g.Owns(node) || ctx.g.Node(node.ID) == nil {
		return 0, false
	}
	return int64(ctx.g.Degree(node.ID, direction, relationship.Types)), true
}

// keepsRows tells whether a RETURN of variables has a row for each one before it.
func keepsRows(returned ReturnClause) bool {
	return !returned.Distinct && returned.Skip == nil && returned.Limit == nil &&
		!slices.ContainsFunc(returned.Items, func(item ReturnItem) bool { _, variable := item.Expr.(VarExpr); return !variable })
}

func hasValue(r row, name string) bool {
	_, has := r[name]
	return has && name != ""
}

// anyNode tells whether a pattern has no condition on a node.
func anyNode(node NodeElem) bool {
	return len(node.Labels) == 0 && len(node.DynamicLabels) == 0 && node.LabelExpr == nil && len(node.Props) == 0 && node.Where == nil
}
