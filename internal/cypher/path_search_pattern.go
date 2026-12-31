package cypher

import (
	"maps"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// maxPathStates limits the size of an automaton. {1,100000} needs one state
// for each repetition.
const maxPathStates = 10_000

// pathAutomaton accepts the sequences of nodes and relationships that a path
// pattern can match. It may accept more, because it checks each element alone
// and knows no variables of other elements.
type pathAutomaton struct {
	states []pathState
	last   int // the state after the whole pattern; the first one is 0
	// first and final are the patterns of the nodes at the two ends, or nil.
	first, final *NodeElem
}

type pathState struct {
	nodes   []NodeElem // that the node in this state matches
	out, in []pathStep
	// same and sameBefore are the states that follow and precede without a
	// relationship, as in (a) ((b)-->(c))+.
	same, sameBefore []int
}

type pathStep struct {
	relationship RelElem
	state        int // where the step leads; in the list "in", where it comes from
}

// newPathAutomaton returns nil if the pattern is too large. The names are those
// of all variables of the pattern, and known tells which have a value before.
func newPathAutomaton(pattern Pattern, known row) *pathAutomaton {
	a := &pathAutomaton{states: make([]pathState, 1)}
	builder := automatonBuilder{automaton: a, names: variablesOfPath(pattern), known: known}
	a.last = builder.add(pattern, conjuncts(pattern.Where), 0)
	if len(a.states) > maxPathStates {
		return nil
	}
	a.first, a.final = pattern.ends()
	for _, end := range []*NodeElem{a.first, a.final} {
		if end != nil {
			*end = builder.node(*end, conjuncts(pattern.Where))
		}
	}
	for from := range a.states {
		for _, step := range a.states[from].out {
			to := &a.states[step.state]
			to.in = append(to.in, pathStep{step.relationship, from})
		}
		for _, next := range a.states[from].same {
			a.states[next].sameBefore = append(a.states[next].sameBefore, from)
		}
	}
	return a
}

type automatonBuilder struct {
	automaton *pathAutomaton
	names     map[string]bool
	known     row
}

func (b *automatonBuilder) state(nodes ...NodeElem) int {
	b.automaton.states = append(b.automaton.states, pathState{nodes: nodes})
	return len(b.automaton.states) - 1
}

func (b *automatonBuilder) step(from int, relationship RelElem, to int) {
	b.automaton.states[from].out = append(b.automaton.states[from].out, pathStep{relationship, to})
}

func (b *automatonBuilder) join(from, to int) {
	b.automaton.states[from].same = append(b.automaton.states[from].same, to)
}

// add adds the pattern after a state, and returns the state at its end. The
// conditions are those of the whole path.
func (b *automatonBuilder) add(pattern Pattern, conditions []Expr, from int) int {
	if pattern.Prefix != nil {
		from = b.add(*pattern.Prefix, append(conjuncts(pattern.Prefix.Where), conditions...), from)
	}
	if repeated := pattern.Quantified; repeated != nil {
		conditions := append(conjuncts(repeated.Where), conjuncts(repeated.Pattern.Where)...)
		return b.repeat(from, repeated.Min, repeated.Max, func(from int) int {
			return b.elements(repeated.Pattern.Elements, conditions, from)
		})
	}
	return b.elements(pattern.Elements, conditions, from)
}

// repeat adds something between least and most times; most is -1 for no limit.
func (b *automatonBuilder) repeat(from, least, most int, add func(from int) int) int {
	end := b.state()
	if least == 0 {
		b.join(from, end)
	}
	last := most
	if most < 0 {
		last = max(least, 1)
	}
	for i := 1; i <= last && len(b.automaton.states) <= maxPathStates; i++ {
		start := b.state()
		b.join(from, start)
		from = add(start)
		if i >= least {
			b.join(from, end)
		}
		if i == last && most < 0 {
			b.join(from, start)
		}
	}
	return end
}

func (b *automatonBuilder) elements(elements []PatternElem, conditions []Expr, from int) int {
	for i, element := range elements {
		switch value := element.(type) {
		case NodeElem:
			value = b.node(value, conditions)
			if i == 0 {
				start := b.state(value)
				b.join(from, start)
				from = start
			} else {
				b.automaton.states[from].nodes = append(b.automaton.states[from].nodes, value)
			}
		case RelElem:
			value.Props = b.provable(value.Props)
			if !value.VarLength {
				value.Where = b.withConditions(value.Where, value.Var, conditions)
				to := b.state()
				b.step(from, value, to)
				from = to
				continue
			}
			least, most := value.MinHops, value.MaxHops
			if least < 0 {
				least = 1
			}
			value.Var = "" // the name is that of the list
			end := b.repeat(from, least, most, func(from int) int {
				to := b.state()
				b.step(from, value, to)
				return to
			})
			from = end
		}
	}
	return from
}

// node returns the pattern of a node with the conditions that need only it.
func (b *automatonBuilder) node(node NodeElem, conditions []Expr) NodeElem {
	node.Props = b.provable(node.Props)
	node.Where = b.withConditions(node.Where, node.Var, conditions)
	return node
}

// provable returns the properties whose value does not depend on another part
// of the pattern.
func (b *automatonBuilder) provable(properties map[string]Expr) map[string]Expr {
	kept := maps.Clone(properties)
	maps.DeleteFunc(kept, func(_ string, value Expr) bool { return !b.onlyNeeds(value, "") })
	return kept
}

// withConditions adds the conditions that need only this variable.
func (b *automatonBuilder) withConditions(where Expr, variable string, conditions []Expr) Expr {
	for _, condition := range conditions {
		if variable == "" || !referencedVariables(condition)[variable] || !b.onlyNeeds(condition, variable) {
			continue
		}
		if where == nil {
			where = condition
		} else {
			where = BinExpr{Op: "AND", L: where, R: condition}
		}
	}
	return where
}

func (b *automatonBuilder) onlyNeeds(expression Expr, variable string) bool {
	for name := range referencedVariables(expression) {
		if _, known := b.known[name]; name != variable && !known && b.names[name] {
			return false
		}
	}
	return true
}

// variablesOfPath returns all names that a path pattern declares.
func variablesOfPath(pattern Pattern) map[string]bool {
	names := patternVariablesInScope(pattern)
	if pattern.Prefix != nil {
		maps.Copy(names, variablesOfPath(*pattern.Prefix))
	}
	if pattern.Quantified != nil {
		maps.Copy(names, variablesOfPath(pattern.Quantified.Pattern))
	}
	for _, name := range []string{pattern.PathVar, pattern.SubpathVar} {
		if name != "" {
			names[name] = true
		}
	}
	return names
}

// ends returns the first and the last node pattern of a path pattern. A part
// that can be repeated 0 times has none.
func (p Pattern) ends() (first, last *NodeElem) {
	elements := p.Elements
	if p.Quantified != nil {
		elements = nil
		if p.Quantified.Min > 0 {
			elements = p.Quantified.Pattern.Elements
		}
	}
	if len(elements) != 0 {
		start, _ := elements[0].(NodeElem)
		end, _ := elements[len(elements)-1].(NodeElem)
		first, last = &start, &end
	}
	if p.Prefix != nil {
		first, _ = p.Prefix.ends()
	}
	return first, last
}

// onePath is a graph in which only the relationships of one path can be found.
type onePath struct {
	graph.StorageEngine
	path []any
}

func (g onePath) GetNeighbors(id uint64, direction graph.Direction, typ string) []*graph.Relationship {
	var found []*graph.Relationship
	for _, element := range g.path {
		relationship, ok := element.(*graph.Relationship)
		if !ok || typ != "" && relationship.Type != typ || slices.Contains(found, relationship) {
			continue
		}
		if direction != graph.Incoming && relationship.Start == id || direction != graph.Outgoing && relationship.End == id {
			found = append(found, relationship)
		}
	}
	return found
}

// These are the names of nodes at the ends of a path that the query does not
// name.
const (
	hiddenStart = "  start of the path"
	hiddenEnd   = "  end of the path"
)

// withNamedStart returns the pattern with a name for its first node.
func (p Pattern) withNamedStart() (Pattern, string) {
	if p.Prefix != nil {
		prefix, name := p.Prefix.withNamedStart()
		p.Prefix = &prefix
		return p, name
	}
	if p.Quantified != nil {
		repeated := *p.Quantified
		var name string
		repeated.Pattern, name = repeated.Pattern.withNamedStart()
		p.Quantified = &repeated
		return p, name
	}
	start, _ := p.Elements[0].(NodeElem)
	if start.Var == "" {
		start.Var = hiddenStart
		p.Elements = slices.Clone(p.Elements)
		p.Elements[0] = start
	}
	return p, start.Var
}

// nameEndOfRelationshipList names the end of a pattern such as (a)-[*]->(),
// and tells whether it had no name.
func (p *Pattern) nameEndOfRelationshipList() bool {
	if !p.isRelationshipList() {
		return false
	}
	end := p.Elements[2].(NodeElem)
	if end.Var != "" {
		return false
	}
	end.Var = hiddenEnd
	p.Elements = []PatternElem{p.Elements[0], p.Elements[1], end}
	return true
}

// isRelationshipList tells whether a pattern is one relationship with a number
// of repetitions between two nodes.
func (p *Pattern) isRelationshipList() bool {
	if p.Prefix != nil || p.Quantified != nil || p.Where != nil || len(p.Elements) != 3 {
		return false
	}
	relationship, ok := p.Elements[1].(RelElem)
	return ok && relationship.VarLength
}

// searchesRelationshipList tells whether expandVarLength knows how to find only
// the selected paths of a pattern.
func (ctx *EvalCtx) searchesRelationshipList(g *graph.Graph, pattern Pattern, input row, count int) bool {
	toKnownEnd, shortest, _ := pathSelectorSearchModes(pattern, input, count)
	if shortest {
		return true
	}
	if !pattern.isRelationshipList() {
		return false
	}
	relationship, end := pattern.Elements[1].(RelElem), pattern.Elements[2].(NodeElem)
	if relationship.MinHops > 1 || relationship.Where != nil || end.Where != nil || input[relationship.Var] != nil {
		return false
	}
	switch pattern.PathSelector {
	case "SHORTEST", "SHORTEST_GROUPS":
		return toKnownEnd || count > 1 && g.NodeCount() >= compactGraph
	case "ANY_SHORTEST", "ALL_SHORTEST":
		return toKnownEnd
	}
	return false
}
