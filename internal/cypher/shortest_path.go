package cypher

import (
	"errors"
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// legacyShortestPath gives the pattern inside shortestPath(...) or
// allShortestPaths(...) its path selector, or rejects it as Neo4j does.
func legacyShortestPath(function string, pattern Pattern) (Pattern, error) {
	if hasQuantifier(pattern) {
		return Pattern{}, fmt.Errorf("cypher: %s(...) contains quantified pattern. This is currently not supported.", function)
	}
	if len(pattern.Elements) != 3 {
		return Pattern{}, fmt.Errorf("cypher: %s(...) requires a pattern containing a single relationship", function)
	}
	relationship := pattern.Elements[1].(RelElem)
	switch {
	case relationship.VarLength && relationship.MinHops > 1:
		return Pattern{}, fmt.Errorf("cypher: %s(...) does not support a minimal length different from 0 or 1", function)
	case relationship.Where != nil:
		return Pattern{}, fmt.Errorf("cypher: Relationship pattern predicates are not supported for variable-length relationships.")
	case len(relationship.Props) > 0 || relationship.PropsMap != nil:
		return Pattern{}, fmt.Errorf("cypher: %s(...) contains properties. This is currently not supported.", function)
	}
	if !relationship.VarLength { // its variable is a list all the same
		relationship.VarLength, relationship.LegacyVarLength = true, true
		relationship.MinHops, relationship.MaxHops = 1, 1
	}
	pattern.Elements = []PatternElem{pattern.Elements[0], relationship, pattern.Elements[2]}
	pattern.ShortestPath, pattern.PathSelector, pattern.PathSelectorCount = function, "ANY_SHORTEST", 1
	if function == "allShortestPaths" {
		pattern.PathSelector = "ALL_SHORTEST"
	}
	return pattern, nil
}

var errShortestPathToSameNode = errors.New("cypher: The shortest path algorithm does not work when the start and end nodes are the same. " +
	"This can happen if you perform a shortestPath search after a cartesian product that might have the same start and end nodes " +
	"for some of the rows passed to shortestPath. If you want the path between two common nodes, use a variable length pattern, " +
	"order by the path length and limit to one result.")

// checkShortestPathEnds fails if a row can use one node as the start and the
// end of the pattern, and the predicate of the MATCH does not exclude it.
func checkShortestPathEnds(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern, where Expr) error {
	if pattern.ShortestPath == "" {
		return nil
	}
	start, end := pattern.Elements[0].(NodeElem), pattern.Elements[2].(NodeElem)
	sameVariable := start.Var != "" && start.Var == end.Var
	if !sameVariable && pattern.Elements[1].(RelElem).MinHops == 0 {
		return nil
	}
	probe := NewEvalCtx(g, ctx.params) // so that a profile does not count these reads
	probe.dbHits = nil
	excluded := func(r row, node *graph.Node) (bool, error) {
		if node != nil {
			r = cloneRow(r)
			r[start.Var], r[end.Var] = node, node
			for _, side := range []NodeElem{start, end} {
				if !nodeMatches(node, side, r, probe) {
					return true, nil
				}
				if side.Where != nil {
					if matches, err := evalInlinePatternPredicate(r, probe, side.Where); err != nil || !matches {
						return true, err
					}
				}
			}
		}
		for _, condition := range conjuncts(where) {
			known := true
			for name := range referencedVariables(condition) {
				_, bound := r[name]
				known = known && bound && name != pattern.PathVar
			}
			if !known {
				continue
			}
			if matches, err := evalInlinePatternPredicate(r, probe, condition); err != nil || !matches {
				return true, err
			}
		}
		return false, nil
	}
	for _, r := range rows {
		var candidates []*graph.Node
		startValue, startBound := r[start.Var]
		endValue, endBound := r[end.Var]
		startNode, _ := startValue.(*graph.Node)
		endNode, _ := endValue.(*graph.Node)
		switch {
		case startBound && endBound && startNode != endNode, !sameVariable && (startBound && startNode == nil || endBound && endNode == nil):
			continue
		case startBound:
			candidates = []*graph.Node{startNode}
		case endBound:
			candidates = []*graph.Node{endNode}
		default:
			frames, err := matchPattern(g, probe, []row{cloneRow(r)}, Pattern{Elements: []PatternElem{start}})
			if err != nil {
				return err
			}
			for _, frame := range frames {
				candidates = append(candidates, frame.path[0].(*graph.Node))
			}
		}
		for _, node := range candidates {
			if skip, err := excluded(r, node); err != nil {
				return err
			} else if !skip {
				return errShortestPathToSameNode
			}
		}
	}
	return nil
}

// conjuncts returns the conditions that AND joins.
func conjuncts(condition Expr) []Expr {
	if both, ok := condition.(BinExpr); ok && both.Op == "AND" {
		return append(conjuncts(both.L), conjuncts(both.R)...)
	}
	if condition == nil {
		return nil
	}
	return []Expr{condition}
}
