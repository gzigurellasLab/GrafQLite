package cypher

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// legacyShortestPath gives the pattern inside shortestPath(...) or
// allShortestPaths(...) its path selector, or rejects it as Neo4j does. The
// function is at the position start.
func (p *parser) legacyShortestPath(function string, start int, pattern Pattern) (Pattern, error) {
	fail := func(at int, code, format string) error {
		return errorAt(p.sourceOffset(at), code, []any{function}, fmt.Sprintf(format, function))
	}
	afterNode := start + 3 // the start of the relationship
	for depth := 1; depth > 0; afterNode++ {
		switch p.toks[afterNode].kind {
		case tLParen:
			depth++
		case tRParen:
			depth--
		}
	}
	if hasQuantifier(pattern) {
		return Pattern{}, fail(afterNode, "42I23", "%s(...) contains quantified pattern. This is currently not supported.")
	}
	if len(pattern.Elements) != 3 {
		return Pattern{}, fail(start, "42N40", "%s(...) requires a pattern containing a single relationship")
	}
	relationship := pattern.Elements[1].(RelElem)
	switch {
	case relationship.VarLength && relationship.MinHops > 1:
		at := afterNode
		for p.toks[at].kind != tStar {
			at++
		}
		return Pattern{}, fail(at+1, "42I08", "%s(...) does not support a minimal length different from 0 or 1")
	case len(relationship.Props) > 0 || relationship.PropsMap != nil:
		return Pattern{}, fail(start, "42N56", "%s(...) contains properties. This is currently not supported.")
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

// parseShortestPathExpr reads shortestPath(...) or allShortestPaths(...) as a
// value. Neo4j ignores labels and properties of the nodes there.
func (p *parser) parseShortestPathExpr() (Expr, error) {
	start := p.sourceOffset(p.pos)
	pattern, err := p.parsePattern()
	if err != nil {
		return nil, err
	}
	for _, index := range []int{0, 2} {
		node := pattern.Elements[index].(NodeElem)
		if node.Var == "" {
			return nil, errorAt(start, "42N65", []any{pattern.ShortestPath}, fmt.Sprintf("A %s(...) requires bound nodes when not part of a MATCH clause.", pattern.ShortestPath))
		}
		pattern.Elements[index] = NodeElem{Var: node.Var, Where: node.Where}
	}
	pattern.PathVar = p.unnamedVariable()
	return PatternCompExpr{Pattern: pattern, Result: VarExpr{Name: pattern.PathVar}}, nil
}

// checkShortestPathExpr rejects what Neo4j does not allow in a shortest path
// that is a value.
func checkShortestPathExpr(s *semScope, pattern Pattern) error {
	for _, element := range pattern.Elements {
		if node, ok := element.(NodeElem); ok && node.Where != nil {
			return &placedError{
				place: place{offset: -1}, about: node.Where, code: "42I32", args: []any{"an expression"},
				message: "Node pattern predicates are not allowed in an expression, but only in a MATCH clause or inside a pattern comprehension",
			}
		}
	}
	return checkBoundPattern(s, pattern, undefinedVariable)
}

// wrongShortestPathCall is the error about a call of shortestPath or
// allShortestPaths without a pattern. It is nil for other functions.
func wrongShortestPathCall(call CallExpr) error {
	arity := functionArity{name: "shortestPath", min: 1, max: 1, signatures: []string{"shortestPath(pathPattern :: PATH) :: PATH"}}
	if strings.EqualFold(call.Name, "allShortestPaths") {
		arity.name, arity.signatures = "allShortestPaths", []string{"allShortestPaths(pathPattern :: PATH) :: LIST<PATH>"}
	}
	switch {
	case !strings.EqualFold(call.Name, arity.name):
		return nil
	case len(call.Args) != 1:
		return arity.wrongArgumentCount(call)
	}
	return &placedError{
		place: place{offset: -1}, about: call, status: "22G03", code: "22N27", args: []any{"argument", arity.name, "pattern"},
		message: fmt.Sprintf("%s(...) can only be used with a path pattern as its argument, e.g. %s((a)-[*]->(b)).", arity.name, arity.name),
	}
}

// boundInShortestPath is the error about a relationship that the query has
// before the shortest path that names it.
func boundInShortestPath(relationship, function string) error {
	return &placedError{
		place: place{offset: -1}, variable: relationship, use: relationshipStart, code: "42N66", args: []any{function},
		message: fmt.Sprintf("Bound relationships not allowed in %s(...)", function),
	}
}

// checkBoundPattern rejects a pattern that introduces a variable.
func checkBoundPattern(s *semScope, pattern Pattern, unknown func(name string) error) error {
	for _, element := range pattern.Elements {
		if node, ok := element.(NodeElem); ok && node.Var != "" && !s.has(node.Var) {
			return unknown(node.Var)
		}
		if relationship, ok := element.(RelElem); ok && relationship.Var != "" && !s.has(relationship.Var) {
			return unknown(relationship.Var)
		}
	}
	return nil
}

// evalShortestPath returns the paths between two nodes. shortestPath gives one
// path or null, and allShortestPaths a list. Both give null for a null node.
func evalShortestPath(r row, ctx *EvalCtx, expression PatternCompExpr) (any, error) {
	pattern := expression.Pattern
	start, _ := r[pattern.Elements[0].(NodeElem).Var].(*graph.Node)
	end, _ := r[pattern.Elements[2].(NodeElem).Var].(*graph.Node)
	if start == nil || end == nil {
		return nil, nil
	}
	if start == end && pattern.Elements[1].(RelElem).MinHops != 0 && settingNamed(sameEndsSetting).current() != "false" {
		return nil, shortestPathToSameNode()
	}
	frames, err := matchInExpression(r, ctx, pattern)
	if err != nil {
		return nil, err
	}
	paths := make([]any, len(frames))
	for index, frame := range frames {
		paths[index] = PathValue(append([]any(nil), frame.path...))
	}
	switch {
	case pattern.ShortestPath == "allShortestPaths":
		return paths, nil
	case len(paths) == 0:
		return nil, nil
	}
	return paths[0], nil
}

// ShortestPathError says why a search for a shortest path does not go on.
type ShortestPathError struct {
	message string
	status  *gqlstatus.Status
}

func (e *ShortestPathError) Error() string                { return "cypher: " + e.message }
func (e *ShortestPathError) GQLStatus() *gqlstatus.Status { return e.status }

func shortestPathToSameNode() error {
	return &ShortestPathError{"The shortest path algorithm does not work when the start and end nodes are the same. " +
		"This can happen if you perform a shortestPath search after a cartesian product that might have the same start and end nodes " +
		"for some of the rows passed to shortestPath. If you want the path between two common nodes, use a variable length pattern, " +
		"order by the path length and limit to one result.", gqlstatus.New("51N23")}
}

// checkShortestPathEnds fails if a row can use one node as the start and the
// end of the pattern, and the predicate of the MATCH does not exclude it.
func checkShortestPathEnds(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern, where Expr) error {
	if pattern.ShortestPath == "" || settingNamed(sameEndsSetting).current() == "false" {
		return nil
	}
	start, end := pattern.Elements[0].(NodeElem), pattern.Elements[2].(NodeElem)
	sameVariable := start.Var != "" && start.Var == end.Var
	if !sameVariable && pattern.Elements[1].(RelElem).MinHops == 0 {
		return nil
	}
	probe := NewEvalCtx(g, ctx.params) // so that a profile does not count these reads
	probe.dbHits = nil
	probe.idPredicates = ctx.idPredicates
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
				return shortestPathToSameNode()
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

// shortestPathsToStart returns the shortest paths that lead back to the start
// of the search. Each has a first relationship and then a shortest
// path without it. A search that passes each node once does not find them.
func shortestPathsToStart(g *graph.Graph, ctx *EvalCtx, frame matchFrame, start *graph.Node, relationship RelElem, end NodeElem, maxHops int) ([]matchFrame, error) {
	if start == nil || !nodeMatches(start, end, frame.r, ctx) {
		return nil, nil
	}
	var shortest []matchFrame
	least := 0
	candidates := g.Neighbors(start.ID, graph.Either, relationshipTypeForLookup(relationship, relTypeLookupForRow(ctx, frame.r, relationship)))
	ctx.recordDBHits(int64(len(candidates)))
	for _, first := range candidates {
		if !ctx.repeatableElements && relUsed(frame.path, first.ID) || !orientationOk(first, start.ID, relationship.Dir) ||
			!relMatches(first, relationship, frame.r, ctx) {
			continue
		}
		other := first.End
		if other == start.ID {
			other = first.Start
		}
		node := g.Node(other)
		if node == nil || node != start && maxHops == 1 {
			continue
		}
		known := cloneRow(frame.r)
		known[end.Var] = start
		after := matchFrame{r: known, path: append(slices.Clone(frame.path), first, node), deferredInlineWhere: frame.deferredInlineWhere}
		found, _, err := expandShortestPathToBoundTarget(g, ctx, after, node, relationship, end, 0, max(maxHops-1, -1))
		if err != nil {
			return nil, err
		}
		if len(found) == 0 || len(shortest) != 0 && len(found[0].path) > least {
			continue
		}
		for i := range found {
			if relationship.Var != "" {
				rest, _ := found[i].r[relationship.Var].([]any)
				found[i].r[relationship.Var] = append([]any{first}, rest...)
			}
		}
		if len(shortest) != 0 && len(found[0].path) < least {
			shortest = nil
		}
		shortest, least = append(shortest, found...), len(found[0].path)
	}
	return shortest, nil
}
