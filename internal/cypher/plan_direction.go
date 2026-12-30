package cypher

import (
	"maps"
	"math"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// startAtSelectiveEnds turns the paths that begin at many nodes and end at few:
// at a node of an earlier clause or at one that an index finds. A match starts
// at the first node of its pattern.
func startAtSelectiveEnds(g *graph.Graph, ops []PlanOp, params Params) {
	if g == nil {
		return
	}
	for index, op := range ops {
		match, ok := op.Clause.(MatchClause)
		if !ok || match.RepeatableElements || match.Search != nil || len(match.PlannerHints) != 0 {
			continue
		}
		ends := pathEnds{g, planningContext(g, params, match.Patterns), match, planInputBindings(ops, index)}
		patterns := make([]Pattern, 0, len(match.Patterns))
		for _, pattern := range match.Patterns {
			if ends.better(pattern) {
				turned := reverseFixedPattern(pattern)
				turned.Reversed = !pattern.Reversed
				patterns = append(patterns, turned)
			} else if inner, found := ends.inner(pattern); found {
				patterns = append(patterns, Pattern{Elements: []PatternElem{pattern.Elements[inner]}}, withKnownNode(pattern, inner))
			} else if inner, found := ends.relationship(pattern); found {
				patterns = append(patterns, aroundRelationship(pattern, inner)...)
			} else {
				patterns = append(patterns, pattern)
			}
			for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
				ends.bound[name] = true
			}
		}
		match.Patterns = patterns
		ops[index].Clause = match
	}
}

type pathEnds struct {
	g     *graph.Graph
	ctx   *EvalCtx
	match MatchClause
	bound map[string]bool
}

// better tells whether a match of the pattern should start at its last node.
func (p pathEnds) better(pattern Pattern) bool {
	if !plainPath(pattern) {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	end, endOK := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
	if !startOK || !endOK || start.Var != "" && start.Var == end.Var || p.dependsOnOrder(pattern) {
		return false
	}
	rows, selective := p.rows(end)
	if !selective {
		return false
	}
	others, _ := p.rows(start)
	return rows < others
}

// inner returns the index of a node inside of the path where a match should
// start: an index finds it, and an end of the path would need more nodes.
func (p pathEnds) inner(pattern Pattern) (int, bool) {
	if !plainPath(pattern) || len(pattern.Elements) < 5 || p.dependsOnOrder(pattern) {
		return 0, false
	}
	start, _ := pattern.Elements[0].(NodeElem)
	fewest, _ := p.rows(start)
	best := 0
	for i := 1; i < len(pattern.Elements)-1; i++ {
		switch element := pattern.Elements[i].(type) {
		case RelElem:
			if element.VarLength || element.Where != nil || len(element.DynamicTypes) != 0 || !matchPropertyMapIsStable(element.Props) {
				return 0, false
			}
		case NodeElem:
			if element.Var == "" || p.bound[element.Var] {
				continue
			}
			if rows, selective := p.rows(element); selective && rows < fewest {
				best, fewest = i, rows
			}
		}
	}
	return best, best != 0
}

// relationship returns the index of a relationship of a longer path that an
// identifier or an index finds, if no index finds the first node.
func (p pathEnds) relationship(pattern Pattern) (int, bool) {
	if !plainPath(pattern) || len(pattern.Elements) < 5 || pattern.PathVar != "" || elementsReferToOthers(pattern) {
		return 0, false
	}
	best, fewest := 0, math.Inf(1)
	for i, element := range pattern.Elements {
		switch element := element.(type) {
		case NodeElem:
			if _, selective := p.rows(element); element.Var == "" || selective {
				return 0, false
			}
		case RelElem:
			if p.bound[element.Var] {
				return 0, false
			}
			if rows, found := p.relationshipRows(element); found && rows < fewest {
				best, fewest = i, rows
			}
		}
	}
	return best, best != 0
}

func (p pathEnds) relationshipRows(relationship RelElem) (float64, bool) {
	if relationship.VarLength {
		return 0, false
	}
	if _, byID := p.match.IDPredicates[relationship.Var]; byID {
		return 1, true
	}
	name, values, seek := relationshipSchemaIndexProbeForRow(p.g, p.ctx, nil, relationship, p.match.IndexPredicates[relationship.Var])
	if !seek {
		return 0, false
	}
	return relationshipSeekRows(p.g, name, values), true
}

// aroundRelationship splits a path into the relationship with its nodes, and
// the parts before and after it, which start at these nodes.
func aroundRelationship(pattern Pattern, index int) []Pattern {
	first := Pattern{Elements: slices.Clone(pattern.Elements[index-1 : index+2])}
	patterns := []Pattern{first}
	if index > 1 {
		before := reverseFixedPattern(withKnownNode(Pattern{Elements: pattern.Elements[:index]}, index-1))
		before.Reversed = !pattern.Reversed
		patterns = append(patterns, before)
	}
	if index+2 < len(pattern.Elements) {
		patterns = append(patterns, withKnownNode(Pattern{Elements: pattern.Elements[index+1:]}, 0))
	}
	return patterns
}

// withKnownNode returns the pattern for a node that has a value already.
func withKnownNode(pattern Pattern, index int) Pattern {
	pattern.Elements = slices.Clone(pattern.Elements)
	pattern.Elements[index] = NodeElem{Var: pattern.Elements[index].(NodeElem).Var}
	return pattern
}

func plainPath(pattern Pattern) bool {
	return pattern.PathMode == "" && pattern.PathSelector == "" && pattern.ShortestPath == "" && pattern.SubpathVar == "" &&
		pattern.Quantified == nil && pattern.Prefix == nil && pattern.Where == nil && len(pattern.Elements) >= 3 && len(pattern.Elements)%2 != 0
}

// dependsOnOrder tells whether an element refers to another one of the pattern,
// or whether a relationship has a value or can be found by itself.
func (p pathEnds) dependsOnOrder(pattern Pattern) bool {
	if elementsReferToOthers(pattern) {
		return true
	}
	for _, element := range pattern.Elements {
		if relationship, ok := element.(RelElem); ok {
			_, _, seek := relationshipSchemaIndexProbeForRow(p.g, p.ctx, nil, relationship, p.match.IndexPredicates[relationship.Var])
			if _, byID := p.match.IDPredicates[relationship.Var]; seek || byID || p.bound[relationship.Var] {
				return true
			}
		}
	}
	return false
}

// elementsReferToOthers tells whether a property or predicate inside of an
// element uses another element of the pattern.
func elementsReferToOthers(pattern Pattern) bool {
	names := patternVariablesInScope(pattern)
	for i, element := range pattern.Elements {
		var own string
		var expressions []Expr
		switch value := element.(type) {
		case NodeElem:
			if i%2 != 0 {
				return true
			}
			own, expressions = value.Var, append(slices.Collect(maps.Values(value.Props)), append(slices.Clone(value.DynamicLabels), value.Where)...)
		case RelElem:
			own, expressions = value.Var, append(slices.Collect(maps.Values(value.Props)), append(slices.Clone(value.DynamicTypes), value.Where)...)
		}
		for _, expression := range expressions {
			if expression == nil {
				continue
			}
			for name := range referencedVariables(expression) {
				if name != own && names[name] {
					return true
				}
			}
		}
	}
	return false
}

// rows estimates how many nodes a match gets for this node without the rest of
// the pattern. It reports whether it finds them without a scan.
func (p pathEnds) rows(node NodeElem) (float64, bool) {
	if node.Var != "" && p.bound[node.Var] {
		return 1, true
	}
	if predicate, exists := p.match.IDPredicates[node.Var]; exists {
		if ids, known := predicate.ids(p.ctx, nil); known {
			return float64(len(ids)), true
		}
		return 1, true
	}
	scan := float64(p.g.NodeCount())
	for _, label := range node.Labels {
		scan = math.Min(scan, float64(p.g.NodeCountByLabel(label)))
	}
	if len(node.Labels) != 1 || len(node.DynamicLabels) != 0 || p.g.IndexCatalog() == nil {
		return scan, false
	}
	label, values := node.Labels[0], map[string]any{}
	for _, predicates := range []map[string]Expr{p.match.IndexPredicates[node.Var], node.Props} {
		for property, expression := range predicates {
			if p.known(expression) {
				values[property] = expression
			}
		}
	}
	if index, properties, found := p.g.IndexCatalog().FindNodePropertyIndex(label, values); found {
		if index.Unique {
			return 1, true
		}
		indexed := indexedNodes(p.g, label).valuesOf(properties...)
		return float64(indexed.population) / math.Max(1, float64(indexed.distinct)), true
	}
	if _, property, members, _, seek := nodeSchemaMembershipIndexProbeForRow(p.g, p.ctx, nil, node, p.match.IndexMembershipPredicates[node.Var]); seek {
		rows := 0
		for _, member := range members {
			if isRowValue(member) {
				rows++
			} else {
				rows += p.g.PropPointCount(label, property, member)
			}
		}
		return float64(rows), true
	}
	return scan, false
}

// known tells whether an expression has its value before the match.
func (p pathEnds) known(expression Expr) bool {
	for name := range referencedVariables(expression) {
		if !p.bound[name] {
			return false
		}
	}
	return true
}

// turnBack gives the matches of a reversed pattern the order of the query.
func turnBack(frames []matchFrame, pattern Pattern) []matchFrame {
	for i := range frames {
		frames[i].path = slices.Clone(frames[i].path)
		slices.Reverse(frames[i].path)
		for _, element := range pattern.Elements {
			if relationship, ok := element.(RelElem); ok && relationship.VarLength && relationship.Var != "" {
				if list, ok := frames[i].r[relationship.Var].([]any); ok {
					list = slices.Clone(list)
					slices.Reverse(list)
					frames[i].r[relationship.Var] = list
				}
			}
		}
	}
	return frames
}
