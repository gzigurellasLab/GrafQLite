package cypher

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// pathConditions has the conditions of a WHERE that a shortest path must meet.
// The search goes on to longer paths until one meets them.
type pathConditions struct {
	pattern Pattern
	// each has the conditions on every node or relationship of the path.
	each []elementCondition
	// whole has the other ones about the path.
	whole []Expr
	// others has the conditions that are not about the path.
	others []Expr
	// later has the patterns of the MATCH that have no values yet.
	later []Pattern
	// onlyFast forbids to try one path after the other.
	onlyFast bool
}

type elementCondition struct {
	PredCallExpr
	relationships bool
}

func (p Pattern) isNameOfPath(name string) bool {
	return name != "" && (slices.Contains(p.pathNames(), name) || name == p.Elements[1].(RelElem).Var)
}

// conditionsOfPath returns nil if the search needs no conditions.
func conditionsOfPath(pattern Pattern, where Expr) *pathConditions {
	if pattern.ShortestPath == "" {
		return nil
	}
	conditions := pathConditions{pattern: pattern}
	for _, condition := range conjuncts(where) {
		if !slices.ContainsFunc(exprVars(condition), pattern.isNameOfPath) {
			conditions.others = append(conditions.others, condition)
		} else if each, ok := conditionOnElements(condition, pattern); ok {
			conditions.each = append(conditions.each, each)
		} else {
			conditions.whole = append(conditions.whole, condition)
		}
	}
	if conditions.each == nil && conditions.whole == nil {
		return nil
	}
	return &conditions
}

// conditionOnElements recognizes all(...) and none(...) of the nodes or the
// relationships of the path.
func conditionOnElements(condition Expr, pattern Pattern) (elementCondition, bool) {
	each, ok := condition.(PredCallExpr)
	if !ok || each.Name != "all" && each.Name != "none" || each.Where == nil || slices.ContainsFunc(exprVars(each.Where), pattern.isNameOfPath) {
		return elementCondition{}, false
	}
	if list, ok := each.List.(VarExpr); ok {
		return elementCondition{each, true}, list.Name == pattern.Elements[1].(RelElem).Var
	}
	call, ok := each.List.(CallExpr)
	if !ok || len(call.Args) != 1 {
		return elementCondition{}, false
	}
	path, ok := call.Args[0].(VarExpr)
	if !ok || !slices.Contains(pattern.pathNames(), path.Name) {
		return elementCondition{}, false
	}
	relationships := strings.EqualFold(call.Name, "relationships")
	return elementCondition{each, relationships}, relationships || strings.EqualFold(call.Name, "nodes")
}

// patternsInOrder puts a shortest path after the patterns whose variables its
// conditions use.
func patternsInOrder(patterns []Pattern, where Expr) []Pattern {
	needsLater := func(at int) bool {
		conditions := conditionsOfPath(patterns[at], where)
		if conditions == nil {
			return false
		}
		names := conditions.names()
		return slices.ContainsFunc(names, func(name string) bool { return bindsVariable(patterns[at+1:], name) })
	}
	var first, last []Pattern
	for at, pattern := range patterns {
		if at < len(patterns)-1 && needsLater(at) {
			last = append(last, pattern)
		} else {
			first = append(first, pattern)
		}
	}
	if last == nil {
		return patterns
	}
	return append(first, last...)
}

func bindsVariable(patterns []Pattern, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern Pattern) bool {
		return patternVariablesInScope(pattern)[name] || slices.Contains(pattern.pathNames(), name)
	})
}

func (c *pathConditions) names() []string {
	var names []string
	for _, each := range c.each {
		names = append(names, exprVars(each.PredCallExpr)...)
	}
	for _, condition := range c.whole {
		names = append(names, exprVars(condition)...)
	}
	return names
}

// exhaustiveSearchForbidden is the error if only an exhaustive search could go on.
func exhaustiveSearchForbidden() error {
	return &ShortestPathError{"The shortest path between two nodes does not meet the conditions of the WHERE. Only a search through all paths can find another one, " +
		"and the setting " + exhaustiveSetting + " forbids it. If you want the conditions to apply to the shortest path alone, put a WITH between the MATCH and the WHERE.",
		gqlstatus.New("51N22")}
}

// matchWithConditions matches a pattern of a MATCH. A shortest path that does
// not meet the conditions makes place for the shortest one that does.
func matchWithConditions(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern, later []Pattern, where Expr, match func([]row) ([]matchFrame, error)) ([]matchFrame, error) {
	if pattern.ShortestPath != "" && pattern.Elements[1].(RelElem).MinHops != 0 && settingNamed(sameEndsSetting).current() == "false" {
		withSameEnds := match
		match = func(rows []row) ([]matchFrame, error) {
			frames, err := withSameEnds(rows)
			return slices.DeleteFunc(frames, func(frame matchFrame) bool {
				start, end := endsOf(frame.path)
				return start == end
			}), err
		}
	}
	conditions := conditionsOfPath(pattern, where)
	if conditions == nil {
		return match(rows)
	}
	conditions.later = later
	conditions.onlyFast = conditions.whole != nil && settingNamed(exhaustiveSetting).current() == "true"
	var out []matchFrame
	for _, input := range rows {
		frames, err := match([]row{input})
		if err != nil {
			return nil, err
		}
		if len(frames) == 0 && conditions.onlyFast && conditions.hasEnds(input) {
			if met, _, err := conditions.allMet(input, ctx, conditions.others); err != nil || met {
				return nil, cmp.Or(err, exhaustiveSearchForbidden())
			}
		}
		pattern.namePaths(frames)
		for len(frames) != 0 {
			start, end := endsOf(frames[0].path)
			var same, rest []matchFrame // with the same ends
			for _, frame := range frames {
				if s, e := endsOf(frame.path); s == start && e == end {
					same = append(same, frame)
				} else {
					rest = append(rest, frame)
				}
			}
			frames = rest
			found, err := conditions.shortest(g, ctx, same)
			if err != nil {
				return nil, err
			}
			out = append(out, found...)
		}
	}
	return out, nil
}

// hasEnds reports whether the row has both nodes.
func (c *pathConditions) hasEnds(r row) bool {
	start, _ := r[c.pattern.Elements[0].(NodeElem).Var].(*graph.Node)
	end, _ := r[c.pattern.Elements[2].(NodeElem).Var].(*graph.Node)
	return start != nil && end != nil
}

func endsOf(path PathValue) (start, end *graph.Node) {
	start, _ = path[0].(*graph.Node)
	end, _ = path[len(path)-1].(*graph.Node)
	return start, end
}

// shortest returns the shortest paths between two nodes that meet the
// conditions, given those that are the shortest without conditions.
func (c *pathConditions) shortest(g *graph.Graph, ctx *EvalCtx, frames []matchFrame) ([]matchFrame, error) {
	met, known, err := c.allMet(frames[0].r, ctx, c.others)
	if err != nil || !met {
		return nil, err
	}
	all := slices.Clone(c.whole)
	for _, each := range c.each {
		all = append(all, each.PredCallExpr)
	}
	var meeting []matchFrame
	for _, frame := range frames {
		if met, known, err = c.allMet(frame.r, ctx, all); err != nil {
			return nil, err
		}
		if !known {
			return frames, nil // the WHERE decides
		}
		if met {
			meeting = append(meeting, frame)
		}
	}
	if meeting != nil {
		return meeting, nil
	}
	defer func(shares bool) { ctx.sharesRelationships = shares }(ctx.sharesRelationships)
	ctx.sharesRelationships = true
	search := conditionalSearch{pathConditions: c, g: g, ctx: ctx, frame: frames[0], relationship: c.pattern.Elements[1].(RelElem)}
	found, err := search.run()
	if err == nil && found == nil && c.onlyFast {
		err = exhaustiveSearchForbidden()
	}
	return found, err
}

// allMet evaluates conditions. known is false if one of them has a variable
// that only a later pattern binds; such a condition counts as met.
func (c *pathConditions) allMet(r row, ctx *EvalCtx, conditions []Expr) (met, known bool, err error) {
	known = true
	for _, condition := range conditions {
		if slices.ContainsFunc(exprVars(condition), func(name string) bool {
			_, bound := r[name]
			return !bound && bindsVariable(c.later, name)
		}) {
			known = false
			continue
		}
		if met, err := evalInlinePatternPredicate(r, ctx, condition); err != nil || !met {
			return false, true, err
		}
	}
	return true, known, nil
}

// A conditionalSearch tries the paths between two nodes, shorter ones first.
type conditionalSearch struct {
	*pathConditions
	g            *graph.Graph
	ctx          *EvalCtx
	frame        matchFrame
	relationship RelElem
	target       *graph.Node
	distance     map[uint64]int // from a node to the target
	allowed      map[uint64]bool
	used         map[uint64]bool
	path         PathValue
	cut          bool // a longer path may exist
	found        []matchFrame
}

func (s *conditionalSearch) run() ([]matchFrame, error) {
	start, target := endsOf(s.frame.path)
	if s.pattern.Reversed {
		start, target = target, start
	}
	s.target, s.allowed, s.used, s.path = target, map[uint64]bool{}, map[uint64]bool{}, PathValue{start}
	if err := s.measureDistances(); err != nil {
		return nil, err
	}
	shortest, connected := s.distance[start.ID]
	if allowed, err := s.allows(start, false); err != nil || !allowed || !connected {
		return nil, err
	}
	longest := s.relationship.MaxHops
	if limit, limited, err := s.greatestLength(); err != nil {
		return nil, err
	} else if limited && (longest < 0 || limit < longest) {
		longest = max(limit, 0)
	}
	least := 1
	if s.relationship.MinHops == 0 {
		least = 0
	}
	for length := max(shortest, least); longest < 0 || length <= longest; length++ {
		s.cut = false
		if err := s.extend(start, length); err != nil {
			return nil, err
		}
		if s.found != nil || !s.cut || s.onlyFast {
			break
		}
	}
	if s.pattern.Reversed {
		return turnBack(s.found, s.pattern), nil
	}
	return s.found, nil
}

// greatestLength returns what conditions such as length(p) <= 5 allow.
func (s *conditionalSearch) greatestLength() (limit int, limited bool, err error) {
	for _, condition := range s.whole {
		comparison, ok := condition.(BinExpr)
		if !ok {
			continue
		}
		operator, length, bound := comparison.Op, comparison.L, comparison.R
		if flipped, ok := map[string]string{">": "<", ">=": "<=", "=": "="}[operator]; ok && !s.isLength(length) {
			operator, length, bound = flipped, bound, length
		}
		if operator != "<" && operator != "<=" && operator != "=" || !s.isLength(length) || slices.ContainsFunc(exprVars(bound), s.pattern.isNameOfPath) {
			continue
		}
		value, err := evalExpr(s.frame.r, s.ctx, bound)
		if err != nil {
			return 0, false, err
		}
		number, ok := toFloat(value)
		if !ok || !(math.Abs(number) < math.MaxInt32) {
			continue
		}
		most := int(math.Floor(number))
		if operator == "<" {
			most = int(math.Ceil(number)) - 1
		}
		if !limited || most < limit {
			limit, limited = most, true
		}
	}
	return limit, limited, nil
}

// isLength recognizes length(p) and size(r).
func (s *conditionalSearch) isLength(expression Expr) bool {
	call, ok := expression.(CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	of, ok := call.Args[0].(VarExpr)
	return ok && (strings.EqualFold(call.Name, "length") && slices.Contains(s.pattern.pathNames(), of.Name) ||
		strings.EqualFold(call.Name, "size") && of.Name == s.relationship.Var)
}

// allows evaluates the conditions on each element of the path.
func (s *conditionalSearch) allows(element any, relationship bool) (bool, error) {
	var r row
	for _, condition := range s.each {
		if condition.relationships != relationship {
			continue
		}
		if r == nil {
			r = cloneRow(s.frame.r)
		}
		outer, shadows := r[condition.Var]
		r[condition.Var] = element
		value, err := evalExpr(r, s.ctx, condition.Where)
		if shadows {
			r[condition.Var] = outer
		} else {
			delete(r, condition.Var)
		}
		if err != nil {
			return false, err
		}
		if holds, ok := value.(bool); !ok || holds != (condition.Name == "all") {
			return false, nil
		}
	}
	return true, nil
}

// steps returns the relationships from a node, or to it if back is true, that
// the pattern and the conditions allow.
func (s *conditionalSearch) steps(node uint64, back bool, visit func(*graph.Relationship, *graph.Node) error) error {
	if err := s.ctx.checkCancelled(); err != nil {
		return err
	}
	types := relationshipTypeForLookup(s.relationship, relTypeLookupForRow(s.ctx, s.frame.r, s.relationship))
	candidates := s.g.Neighbors(node, graph.Either, types)
	s.ctx.recordDBHits(int64(len(candidates)))
	for _, relationship := range candidates {
		other := relationship.End
		if other == node {
			other = relationship.Start
		}
		from := node
		if back {
			from = other
		}
		if !orientationOk(relationship, from, s.relationship.Dir) {
			continue
		}
		next := s.g.Node(other)
		if next == nil {
			continue
		}
		allowed, known := s.allowed[relationship.ID]
		if !known {
			var err error
			if allowed = relMatches(relationship, s.relationship, s.frame.r, s.ctx); allowed {
				allowed, err = s.allows(relationship, true)
			}
			if err != nil {
				return err
			}
			s.allowed[relationship.ID] = allowed
		}
		if allowed {
			if err := visit(relationship, next); err != nil {
				return err
			}
		}
	}
	return s.ctx.matchErr
}

// measureDistances finds the nodes that lead to the target.
func (s *conditionalSearch) measureDistances() error {
	s.distance = map[uint64]int{}
	if allowed, err := s.allows(s.target, false); err != nil || !allowed {
		return err
	}
	s.distance[s.target.ID] = 0
	for queue := []uint64{s.target.ID}; len(queue) != 0; queue = queue[1:] {
		err := s.steps(queue[0], true, func(_ *graph.Relationship, before *graph.Node) error {
			if _, known := s.distance[before.ID]; known {
				return nil
			}
			allowed, err := s.allows(before, false)
			if allowed {
				s.distance[before.ID] = s.distance[queue[0]] + 1
				queue = append(queue, before.ID)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// extend looks for paths to the target with the given number of relationships
// more. It sets cut if it leaves out longer ones.
func (s *conditionalSearch) extend(node *graph.Node, more int) error {
	if more == 0 {
		s.cut = true
		if node != s.target {
			return nil
		}
		return s.check()
	}
	return s.steps(node.ID, false, func(relationship *graph.Relationship, next *graph.Node) error {
		distance, leads := s.distance[next.ID]
		if s.used[relationship.ID] || !leads || s.found != nil && s.pattern.ShortestPath != "allShortestPaths" {
			return nil
		}
		if distance > more-1 {
			s.cut = true
			return nil
		}
		s.used[relationship.ID] = true
		s.path = append(s.path, relationship, next)
		err := s.extend(next, more-1)
		s.path = s.path[:len(s.path)-2]
		delete(s.used, relationship.ID)
		return err
	})
}

// check keeps the path if it meets the conditions on the whole path.
func (s *conditionalSearch) check() error {
	frame := matchFrame{r: cloneRow(s.frame.r), path: slices.Clone(s.path), deferredInlineWhere: s.frame.deferredInlineWhere}
	if name := s.relationship.Var; name != "" {
		list := []any{}
		for _, element := range frame.path {
			if relationship, ok := element.(*graph.Relationship); ok {
				list = append(list, relationship)
			}
		}
		frame.r[name] = list
	}
	written := []matchFrame{frame}
	if s.pattern.Reversed {
		written = turnBack([]matchFrame{{r: cloneRow(frame.r), path: frame.path}}, s.pattern)
	}
	s.pattern.namePaths(written)
	met, _, err := s.allMet(written[0].r, s.ctx, s.whole)
	if met {
		s.found = append(s.found, frame)
	}
	return err
}
