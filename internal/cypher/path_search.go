package cypher

import (
	"cmp"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// pathSearch finds the shortest paths of a pattern from one node, the root, to
// others, without following the paths that a selector does not keep.
//
// It first goes from the root through the pairs of a node and a state of the
// pattern, and notes the length of the shortest way to each. Then it goes back
// from each end, only where the rest of the way is long enough. The first step
// ignores which relationships a path already has and conditions on several
// elements; the second step, and the ordinary matcher at last, check them.
type pathSearch struct {
	g         *graph.Graph
	ctx       *EvalCtx
	pattern   Pattern // without its selector
	input     row
	automaton *pathAutomaton
	// fromEnd says that the root is the last node of the paths.
	fromEnd bool
	root    *graph.Node

	reached map[placeOnPath]*[2]int // the least even and the least odd length, or -1
	border  []placeOnPath           // reached at the length depth
	depth   int
	ends    []*graph.Node // in the last state, in the order in which they were reached

	selector string
	count    int
}

type placeOnPath struct {
	node  uint64
	state int
}

// manyEnds is the number of ends from which one search for all of them is better
// than one for each.
const manyEnds = 32

// compactGraph is the number of nodes below which one ordinary traversal is
// cheaper than a search with two steps.
const compactGraph = 16

// selectPaths returns the paths that a selector keeps for an input row, and
// false if it does not know the pattern, or if onlyFewEnds is true and the
// paths may have many ends.
func selectPaths(g *graph.Graph, ctx *EvalCtx, input row, pattern Pattern, selector string, count int, onlyFewEnds bool) ([]matchFrame, bool, error) {
	if selector == "ALL" || pattern.ShortestPath != "" || usesKnownList(pattern, input) {
		return nil, false, nil
	}
	automaton := newPathAutomaton(pattern, input)
	if automaton == nil {
		return nil, false, nil
	}
	search := pathSearch{g: g, ctx: ctx, pattern: pattern, input: input, automaton: automaton, selector: selector, count: count}
	names := ctx.inlinePatternScopeVars
	ctx.inlinePatternScopeVars = variablesOfPath(pattern)
	defer func() { ctx.inlinePatternScopeVars = names }()

	starts, startKnown, err := search.candidates(0)
	if err != nil {
		return nil, true, err
	}
	ends, endKnown, err := search.candidates(automaton.last)
	if err != nil {
		return nil, true, err
	}
	if onlyFewEnds && (!endKnown || len(ends) > manyEnds || g.NodeCount() < compactGraph) {
		return nil, false, nil
	}
	switch {
	case !startKnown && endKnown:
		search.fromEnd, starts, ends, endKnown = true, ends, nil, false
	case !startKnown:
		starts = g.Engine().Nodes()
	}
	var frames []matchFrame
	for _, root := range starts {
		found, err := search.from(root, ends, endKnown)
		if err != nil {
			return nil, true, err
		}
		frames = append(frames, found...)
	}
	return frames, true, nil
}

// usesKnownList tells whether a relationship list such as [r*] has a value
// before the pattern.
func usesKnownList(pattern Pattern, input row) bool {
	return slices.ContainsFunc(relationshipsOf([]Pattern{pattern}), func(relationship RelElem) bool {
		_, known := input[relationship.Var]
		return known && relationship.VarLength && relationship.Var != ""
	})
}

// candidates returns the nodes that match the pattern at one end, and whether
// it is likely that they are few. No pattern gives nil.
func (s *pathSearch) candidates(state int) ([]*graph.Node, bool, error) {
	node := s.automaton.first
	if state == s.automaton.last {
		node = s.automaton.final
	}
	if node == nil {
		return nil, false, nil
	}
	_, known := s.input[node.Var]
	known = known && node.Var != ""
	few := known || len(node.Props) != 0 || node.Where != nil || nodeHasUsableIndexAccessForRow(s.g, s.ctx, s.input, *node)
	if !few && state == s.automaton.last {
		return nil, false, nil
	}
	frames, err := expandNode(s.g, s.ctx, []matchFrame{{r: cloneRow(s.input)}}, *node)
	if err == nil {
		err = s.ctx.matchErr
	}
	nodes := make([]*graph.Node, 0, len(frames))
	seen := make(map[uint64]bool, len(frames))
	for _, frame := range frames {
		if node := frame.path[len(frame.path)-1].(*graph.Node); !seen[node.ID] {
			seen[node.ID] = true
			nodes = append(nodes, node)
		}
	}
	return nodes, few, err
}

// states returns the state of the root, and the one at the other end.
func (s *pathSearch) states() (root, other int) {
	if s.fromEnd {
		return s.automaton.last, 0
	}
	return 0, s.automaton.last
}

// from returns the selected paths between the root and the ends, or all nodes
// if the ends are not known.
func (s *pathSearch) from(root *graph.Node, ends []*graph.Node, endsKnown bool) ([]matchFrame, error) {
	if root == nil || root.Deleted {
		return nil, nil
	}
	if endsKnown && len(ends) == 1 && (s.count <= 1 || s.selector == "ALL_SHORTEST") {
		end, err := s.between(root, ends[0])
		if err != nil || end != nil {
			return end.frames, err
		}
	}
	s.startAt(root)
	open := map[uint64]*searchedEnd{}
	var order []*searchedEnd
	add := func(nodes []*graph.Node) {
		for _, node := range nodes {
			if open[node.ID] == nil {
				open[node.ID] = &searchedEnd{node: node, lengths: map[int]bool{}}
				order = append(order, open[node.ID])
			}
		}
	}
	if endsKnown {
		add(ends)
	}
	for length := 0; ; length++ {
		if err := s.extend(length); err != nil {
			return nil, err
		}
		if !endsKnown {
			add(s.ends)
			s.ends = nil
		}
		waiting := false
		for _, end := range order {
			if end.done {
				continue
			}
			if err := s.search(end, length); err != nil {
				return nil, err
			}
			waiting = waiting || !end.done
		}
		if !waiting && (endsKnown || len(s.border) == 0) {
			break
		}
	}
	var frames []matchFrame
	for _, end := range order {
		frames = append(frames, end.frames...)
	}
	return frames, nil
}

func (s *pathSearch) startAt(root *graph.Node) {
	s.root, s.depth, s.border, s.ends = root, 0, nil, nil
	s.reached = map[placeOnPath]*[2]int{}
	state, _ := s.states()
	s.reach(root, state, 0)
}

// between searches from the root and from the only end at the same time, until
// the two searches meet. It is enough to look at the places that are on a way of
// that length. It returns nil if the selector needs longer paths too, because
// for example all ways of that length repeat a relationship.
func (s *pathSearch) between(root, last *graph.Node) (*searchedEnd, error) {
	end := &searchedEnd{node: last, lengths: map[int]bool{}}
	s.startAt(root)
	back := *s
	back.fromEnd = !s.fromEnd
	back.startAt(last)
	for !s.meets(&back) {
		nearer := s
		if len(back.border) < len(s.border) {
			nearer = &back
		}
		if len(nearer.border) == 0 {
			return end, nil // no way leads from one to the other
		}
		if err := nearer.extend(nearer.depth + 1); err != nil {
			return end, err
		}
	}
	length := s.depth + back.depth
	for s.depth < length {
		rest := length - s.depth
		s.border = slices.DeleteFunc(s.border, func(place placeOnPath) bool {
			lengths := back.reached[place]
			return lengths == nil || lengths[rest%2] != rest
		})
		if err := s.extend(s.depth + 1); err != nil {
			return end, err
		}
	}
	if err := s.search(end, length); err != nil {
		return end, err
	}
	if !s.complete(end) {
		return nil, nil
	}
	return end, nil
}

// meets tells whether both searches have reached the same place. The shortest
// way through it has the length of both together.
func (s *pathSearch) meets(back *pathSearch) bool {
	border, other := s.border, back.reached
	if len(back.border) < len(border) {
		border, other = back.border, s.reached
	}
	return slices.ContainsFunc(border, func(place placeOnPath) bool { return other[place] != nil })
}

// reach notes that a node can be reached in a state, and in the states that
// follow without a relationship.
func (s *pathSearch) reach(node *graph.Node, state, length int) {
	place := placeOnPath{node.ID, state}
	lengths := s.reached[place]
	if lengths != nil && lengths[length%2] >= 0 {
		return
	}
	for _, pattern := range s.automaton.states[state].nodes {
		if !s.nodeFits(node, pattern) {
			return
		}
	}
	if lengths == nil {
		lengths = &[2]int{-1, -1}
		s.reached[place] = lengths
		if _, other := s.states(); state == other {
			s.ends = append(s.ends, node)
		}
	}
	lengths[length%2] = length
	s.border = append(s.border, place)
	next := s.automaton.states[state].same
	if s.fromEnd {
		next = s.automaton.states[state].sameBefore
	}
	for _, state := range next {
		s.reach(node, state, length)
	}
}

func (s *pathSearch) nodeFits(node *graph.Node, pattern NodeElem) bool {
	if value, known := s.input[pattern.Var]; known && pattern.Var != "" && !sameElement(value, node) {
		return false
	}
	return nodeMatches(node, pattern, s.input, s.ctx)
}

// extend finds what can be reached with ways of this length.
func (s *pathSearch) extend(length int) error {
	for s.depth < length && len(s.border) != 0 {
		s.depth++
		border := s.border
		s.border = nil
		for _, place := range border {
			if err := s.ctx.checkCancelled(); err != nil {
				return err
			}
			for _, step := range s.steps(place.state, s.fromEnd) {
				s.follow(place.node, step, s.fromEnd, func(_ *graph.Relationship, node *graph.Node) {
					s.reach(node, step.state, s.depth)
				})
			}
			if s.ctx.matchErr != nil {
				return s.ctx.matchErr
			}
		}
	}
	return nil
}

func (s *pathSearch) steps(state int, backwards bool) []pathStep {
	if backwards {
		return s.automaton.states[state].in
	}
	return s.automaton.states[state].out
}

// follow calls visit for each relationship at a node that a step can take, with
// the node at its other side.
func (s *pathSearch) follow(from uint64, step pathStep, backwards bool, visit func(*graph.Relationship, *graph.Node)) {
	pattern := step.relationship
	direction := pattern.Dir
	if backwards {
		switch direction {
		case DirOutgoing:
			direction = DirIncoming
		case DirIncoming:
			direction = DirOutgoing
		}
	}
	lookup := graph.Either
	switch direction {
	case DirOutgoing:
		lookup = graph.Outgoing
	case DirIncoming:
		lookup = graph.Incoming
	}
	relationships := s.g.Neighbors(from, lookup, relationshipTypeForLookup(pattern, relTypeLookupForRow(s.ctx, s.input, pattern)))
	s.ctx.recordDBHits(int64(len(relationships)))
	for _, relationship := range relationships {
		if !orientationOk(relationship, from, direction) || !s.relationshipFits(relationship, pattern) {
			continue
		}
		other := relationship.End
		if other == from {
			other = relationship.Start
		}
		if direction == DirOutgoing {
			other = relationship.End
		}
		node := s.g.Node(other)
		s.ctx.recordDBHits(1)
		if node != nil {
			visit(relationship, node)
		}
	}
}

func (s *pathSearch) relationshipFits(relationship *graph.Relationship, pattern RelElem) bool {
	if value, known := s.input[pattern.Var]; known && pattern.Var != "" {
		if before, ok := value.(*graph.Relationship); !ok || before.ID != relationship.ID {
			return false
		}
	}
	return relMatches(relationship, pattern, s.input, s.ctx)
}

// searchedEnd is the search for the paths between the root and another node.
type searchedEnd struct {
	node    *graph.Node
	frames  []matchFrame
	lengths map[int]bool // of the paths found
	longer  [2]bool      // whether the last search of an even or odd length left out a longer path
	done    bool
	steps   int // of all searches
}

// carefulAfter is the number of steps after which the search for an end checks
// that the way so far can still lead to the root. Without the check, it could
// take all ways through a part of the graph that has no other way out.
const carefulAfter = 1000

// search finds the paths of one length to an end.
func (s *pathSearch) search(end *searchedEnd, length int) error {
	_, state := s.states()
	exhausted := len(s.border) == 0
	way := &wayBack{end: end, elements: []any{end.node}}
	if err := s.goBack(way, end.node, s.withSame([]int{state}, end.node, length, way), length); err != nil {
		return err
	}
	end.longer[length%2] = way.longer || !exhausted
	if length > 0 && !end.longer[0] && !end.longer[1] {
		end.done = true
	}
	end.done = end.done || s.complete(end)
	return nil
}

// complete tells whether the selector needs no longer paths to an end.
func (s *pathSearch) complete(end *searchedEnd) bool {
	switch s.selector {
	case "ANY", "SHORTEST", "ANY_SHORTEST":
		return len(end.frames) >= s.count
	case "ALL_SHORTEST":
		return len(end.lengths) > 0
	}
	return len(end.lengths) >= s.count
}

// wayBack is the part of a path that the search has from an end.
type wayBack struct {
	end      *searchedEnd
	elements []any
	longer   bool // a longer path can exist
}

// mayReach tells whether a way of this length can go from a node in a state to
// the root. It can be longer than the least one only by an even number.
func (s *pathSearch) mayReach(node *graph.Node, state, length int, way *wayBack) bool {
	lengths := s.reached[placeOnPath{node.ID, state}]
	if lengths == nil {
		return false
	}
	least := lengths[length&1]
	if least > length {
		way.longer = true
	}
	return least >= 0 && least <= length
}

// withSame adds the states from which the given ones follow without a
// relationship, and leaves out those that are too far away from the root.
func (s *pathSearch) withSame(states []int, node *graph.Node, length int, way *wayBack) []int {
	var kept []int
	for i := 0; i < len(states); i++ {
		if slices.Contains(states[:i], states[i]) || !s.mayReach(node, states[i], length, way) {
			continue
		}
		kept = append(kept, states[i])
		if s.fromEnd {
			states = append(states, s.automaton.states[states[i]].same...)
		} else {
			states = append(states, s.automaton.states[states[i]].sameBefore...)
		}
	}
	return kept
}

// goBack follows all ways of this length from a node to the root. The states
// are all those in which the way so far can be at the node, so that it takes
// each way once.
func (s *pathSearch) goBack(way *wayBack, node *graph.Node, states []int, length int) error {
	if len(states) == 0 {
		return nil
	}
	if err := s.ctx.checkCancelled(); err != nil {
		return err
	}
	if way.end.steps++; way.end.steps > carefulAfter && !s.leadsToRoot(way, node, states) {
		return s.ctx.matchErr
	}
	if root, _ := s.states(); length == 0 && slices.Contains(states, root) {
		if err := s.found(way); err != nil || s.enough(way.end) {
			return err
		}
	}
	type nextStep struct {
		relationship *graph.Relationship
		node         *graph.Node
		states       []int
	}
	var next []*nextStep
	byID := map[uint64]*nextStep{}
	for _, state := range states {
		for _, step := range s.steps(state, !s.fromEnd) {
			s.follow(node.ID, step, !s.fromEnd, func(relationship *graph.Relationship, other *graph.Node) {
				if !s.ctx.repeatableElements && relUsed(way.elements, relationship.ID) || s.ctx.acyclic && nodeUsed(way.elements, other.ID) {
					return
				}
				known := byID[relationship.ID]
				if known == nil {
					known = &nextStep{relationship: relationship, node: other}
					byID[relationship.ID] = known
					next = append(next, known)
				}
				known.states = append(known.states, step.state)
			})
		}
	}
	if s.ctx.matchErr != nil {
		return s.ctx.matchErr
	}
	for _, step := range next {
		states := s.withSame(step.states, step.node, length-1, way)
		if len(states) == 0 {
			continue
		}
		way.elements = append(way.elements, step.relationship, step.node)
		if err := s.goBack(way, step.node, states, length-1); err != nil {
			return err
		}
		way.elements = way.elements[:len(way.elements)-2]
		if s.enough(way.end) {
			return nil
		}
	}
	return nil
}

// leadsToRoot tells whether a way of any length goes from the node to the root
// without what the way so far has.
func (s *pathSearch) leadsToRoot(way *wayBack, node *graph.Node, states []int) bool {
	rootState, _ := s.states()
	seen := map[placeOnPath]bool{}
	var open []placeOnPath
	add := func(node uint64, states ...int) {
		for i := 0; i < len(states); i++ {
			place := placeOnPath{node, states[i]}
			if seen[place] || s.reached[place] == nil {
				continue
			}
			seen[place] = true
			open = append(open, place)
			same := s.automaton.states[states[i]].sameBefore
			if s.fromEnd {
				same = s.automaton.states[states[i]].same
			}
			states = append(slices.Clone(states), same...)
		}
	}
	add(node.ID, states...)
	// The nearest places are at the end, so that most searches are short.
	for len(open) != 0 && s.ctx.matchErr == nil {
		place := open[len(open)-1]
		open = open[:len(open)-1]
		if place == (placeOnPath{s.root.ID, rootState}) {
			return true
		}
		known := len(open)
		for _, step := range s.steps(place.state, !s.fromEnd) {
			s.follow(place.node, step, !s.fromEnd, func(relationship *graph.Relationship, other *graph.Node) {
				if !s.ctx.repeatableElements && relUsed(way.elements, relationship.ID) || s.ctx.acyclic && nodeUsed(way.elements, other.ID) {
					return
				}
				add(other.ID, step.state)
			})
		}
		slices.SortStableFunc(open[known:], func(a, b placeOnPath) int {
			return cmp.Compare(s.least(b), s.least(a))
		})
	}
	return false
}

// least returns the length of the shortest way from the root to a place.
func (s *pathSearch) least(place placeOnPath) int {
	lengths := s.reached[place]
	if lengths[0] < 0 || lengths[1] >= 0 && lengths[1] < lengths[0] {
		return lengths[1]
	}
	return lengths[0]
}

// enough tells whether the paths of an end are complete before all of the
// current length are found.
func (s *pathSearch) enough(end *searchedEnd) bool {
	switch s.selector {
	case "ANY", "SHORTEST", "ANY_SHORTEST":
		return len(end.frames) >= s.count
	}
	return false
}

// found gives a path to the ordinary matcher, which checks all of the pattern
// and binds its variables.
func (s *pathSearch) found(way *wayBack) error {
	path := slices.Clone(way.elements)
	if !s.fromEnd {
		slices.Reverse(path)
	}
	names := s.ctx.inlinePatternScopeVars
	s.ctx.inlinePatternScopeVars = nil
	defer func() { s.ctx.inlinePatternScopeVars = names }()
	pattern, start := s.pattern.withNamedStart()
	input := cloneRow(s.input)
	input[start] = path[0]
	frames, err := matchPattern(graph.NewWithEngine(onePath{s.g.Engine(), path}), s.ctx, []row{input}, pattern)
	if err != nil {
		return err
	}
	for _, frame := range frames {
		if !slices.EqualFunc(frame.path, path, sameGraphElement) {
			continue
		}
		if start == hiddenStart {
			delete(frame.r, start)
		}
		way.end.frames = append(way.end.frames, frame)
		way.end.lengths[len(path)/2] = true
	}
	return nil
}

func sameGraphElement(a, b any) bool {
	switch a := a.(type) {
	case *graph.Node:
		b, ok := b.(*graph.Node)
		return ok && a.ID == b.ID
	case *graph.Relationship:
		b, ok := b.(*graph.Relationship)
		return ok && a.ID == b.ID
	}
	return false
}
