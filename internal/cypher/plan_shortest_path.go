package cypher

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// findShortestPathEnds puts the ends of shortest paths in a MATCH of their own,
// if this finds few last nodes. The search then only reads what is between both
// ends. The operations are those that planning made of the clauses.
func findShortestPathEnds(g *graph.Graph, clauses []Clause, ops []PlanOp, params Params) ([]Clause, bool) {
	if g == nil || len(ops) != len(clauses) {
		return clauses, false
	}
	var result []Clause
	for index, op := range ops {
		match, ok := op.Clause.(MatchClause)
		if !ok || match.Optional || match.RepeatableElements || match.Search != nil || len(match.PlannerHints) != 0 || len(match.Patterns) != 1 {
			continue
		}
		ends := pathEnds{g, planningContext(g, params, match.Patterns), match, planInputBindings(ops, index)}
		if !ends.fewShortestPathEnds(match.Patterns[0]) {
			continue
		}
		if result == nil {
			result = slices.Clone(clauses)
		}
		nodes, paths := splitShortestPath(clauses[index].(MatchClause), ends.bound)
		at := index + len(result) - len(clauses)
		result = slices.Replace(result, at, at+1, Clause(nodes), Clause(paths))
	}
	return result, result != nil
}

func (p pathEnds) fewShortestPathEnds(pattern Pattern) bool {
	if pattern.PathSelector == "" || pattern.PathMode != "" || pattern.SubpathVar != "" || pattern.Quantified != nil ||
		pattern.Prefix != nil || pattern.Where != nil || len(pattern.Elements) != 3 {
		return false
	}
	start, _ := pattern.Elements[0].(NodeElem)
	relationship, _ := pattern.Elements[1].(RelElem)
	end, _ := pattern.Elements[2].(NodeElem)
	if !relationship.VarLength || start.Var == "" || end.Var == "" || start.Var == end.Var || p.bound[end.Var] || p.dependsOnOrder(pattern) {
		return false
	}
	rows, selective := p.rows(end)
	return selective && rows <= maxShortestPathEnds
}

// maxShortestPathEnds is the count of last nodes for which a search to each of
// them costs less than one search from the first node to everywhere.
const maxShortestPathEnds = 10

// splitShortestPath returns a match of the ends of the path, with the
// conditions that only need these, and one of the paths between them.
func splitShortestPath(match MatchClause, bound map[string]bool) (nodes, paths MatchClause) {
	pattern := match.Patterns[0]
	start, end := pattern.Elements[0].(NodeElem), pattern.Elements[2].(NodeElem)
	nodes, paths = match, match
	nodes.Patterns, nodes.Where, paths.Where = nil, nil, nil
	if !bound[start.Var] {
		nodes.Patterns = append(nodes.Patterns, Pattern{Elements: []PatternElem{start}})
		pattern = withKnownNode(pattern, 0)
	}
	nodes.Patterns = append(nodes.Patterns, Pattern{Elements: []PatternElem{end}})
	paths.Patterns = []Pattern{withKnownNode(pattern, 2)}
	for _, condition := range conjuncts(match.Where) {
		needsPath := false
		for name := range referencedVariables(condition) {
			needsPath = needsPath || name != start.Var && name != end.Var && !bound[name]
		}
		if needsPath {
			paths.Where = both(paths.Where, condition)
		} else {
			nodes.Where = both(nodes.Where, condition)
		}
	}
	return nodes, paths
}

func both(left, right Expr) Expr {
	if left == nil {
		return right
	}
	return BinExpr{Op: "AND", L: left, R: right}
}
