package cypher

import (
	"sort"
	"strings"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// OpKind classifies one logical operation in the query plan, mirroring the clause kind that produces it.
type OpKind int

const (
	OpMatch OpKind = iota
	OpCreate
	OpMerge
	OpSet
	OpRemove
	OpDelete
	OpUnwind
	OpForeach
	OpCall
	OpWhere
	OpWith
	OpReturn
	OpNoop
)

var opNames = [...]string{
	OpMatch: "MATCH", OpCreate: "CREATE", OpMerge: "MERGE", OpSet: "SET", OpRemove: "REMOVE",
	OpDelete: "DELETE", OpUnwind: "UNWIND", OpForeach: "FOREACH", OpCall: "CALL", OpWhere: "WHERE",
	OpWith: "WITH", OpReturn: "RETURN", OpNoop: "NOOP",
}

func (k OpKind) String() string { return opNames[k] }

// PlanOp is one logical operation. It carries its kind and the source clause so execution can be
// delegated unchanged, plus derived flags that planning rewrites and cost estimation consult.
type PlanOp struct {
	Kind         OpKind
	Clause       Clause // original AST node; behavior-preserving execution delegates to it
	IsWrite      bool   // mutates graph state (CREATE/MERGE/SET/REMOVE/DELETE/FOREACH)
	ProducesRows bool   // yields a new row stream driving subsequent ops
	Terminal     bool   // ends the main pipeline with a result set (RETURN)
}

// Plan is the logical representation of one query branch: an ordered sequence of operations. A UNION is
// represented by a second sub-plan, mirroring Query.Union / UnionAll.
type Plan struct {
	Ops      []PlanOp
	Union    *Plan
	UnionAll bool
}

func kindOf(c Clause) OpKind {
	switch c.(type) {
	case MatchClause:
		return OpMatch
	case CreateClause:
		return OpCreate
	case MergeClause:
		return OpMerge
	case SetClause:
		return OpSet
	case RemoveClause:
		return OpRemove
	case DeleteClause:
		return OpDelete
	case UnwindClause:
		return OpUnwind
	case ForeachClause:
		return OpForeach
	case CallClause:
		return OpCall
	case WhereClause:
		return OpWhere
	case WithClause:
		return OpWith
	case ReturnClause:
		return OpReturn
	default:
		return OpNoop
	}
}

func opFlags(k OpKind) (write, produces, terminal bool) {
	switch k {
	case OpCreate, OpMerge, OpSet, OpRemove, OpDelete, OpForeach:
		return true, false, false
	case OpMatch, OpUnwind, OpCall, OpWith:
		return false, true, false
	case OpWhere:
		return false, false, false // filters rows in place; produces no new stream of its own
	case OpReturn:
		return false, false, true
	default:
		return false, false, false
	}
}

// BuildPlan derives the logical plan from a parsed query. It is total for any structurally valid clause
// list (AnalyzeQuery has already vetted it) and recurses through UNION branches. Each op retains its
// source clause so a freshly built plan executes identically to the raw clause sequence.
func BuildPlan(q *Query) *Plan {
	plan := &Plan{}
	if q == nil {
		return plan
	}
	plan.UnionAll = q.UnionAll
	for _, c := range q.Clauses {
		k := kindOf(c)
		w, p, t := opFlags(k)
		plan.Ops = append(plan.Ops, PlanOp{Kind: k, Clause: c, IsWrite: w, ProducesRows: p, Terminal: t})
	}
	if q.Union != nil {
		plan.Union = BuildPlan(q.Union)
	}
	return plan
}

// Clauses projects the plan back to its clause sequence for execution. Because each op retains its source
// clause, a rewritten plan executes identically unless an op was reordered or replaced.
func (p *Plan) Clauses() []Clause {
	out := make([]Clause, len(p.Ops))
	for i, op := range p.Ops {
		out[i] = op.Clause
	}
	return out
}

// HasWrite reports whether any operation mutates graph state.
func (p *Plan) HasWrite() bool {
	for _, op := range p.Ops {
		if op.IsWrite {
			return true
		}
	}
	return false
}

// HasReturn reports whether the branch terminates in a RETURN projection.
func (p *Plan) HasReturn() bool {
	for _, op := range p.Ops {
		if op.Terminal {
			return true
		}
	}
	return false
}

// OpsOfKind returns the indices of all operations of the given kind, in order.
func (p *Plan) OpsOfKind(k OpKind) []int {
	var out []int
	for i, op := range p.Ops {
		if op.Kind == k {
			out = append(out, i)
		}
	}
	return out
}

// String renders the plan as an ordered list of operation names for debugging and tests.
func (p *Plan) String() string {
	names := make([]string, len(p.Ops))
	for i, op := range p.Ops {
		names[i] = op.Kind.String()
	}
	s := strings.Join(names, " -> ")
	if p.Union != nil {
		op := "UNION"
		if p.UnionAll {
			op = "UNION ALL"
		}
		return s + " | " + op + " (" + p.Union.String() + ")"
	}
	return s
}

// OptimizeClauses derives a logical plan for clauses, applies the semantic-preserving rewrite pipeline,
// and returns the resulting sequence. The graph is supplied so rewrites can consult index statistics; g may
// be nil when stats are unavailable (rewrites then skip stat-dependent rules). This is the hook through
// which rule-based and cost-based planning take effect.
func OptimizeClauses(g *graph.Graph, clauses []Clause) []Clause {
	plan := &Plan{}
	for _, c := range clauses {
		k := kindOf(c)
		w, p, t := opFlags(k)
		plan.Ops = append(plan.Ops, PlanOp{Kind: k, Clause: c, IsWrite: w, ProducesRows: p, Terminal: t})
	}
	return RewritePlan(plan, g).Clauses()
}

// RewritePlan applies the rule-based rewrite pipeline to plan and returns it. Each rule must preserve
// query semantics; rules that need index statistics are skipped when g is nil.
func RewritePlan(plan *Plan, g *graph.Graph) *Plan {
	reorderMatchPatterns(plan, g)
	return plan
}

// reorderMatchPatterns chooses a minimum-cost ordering of the subpatterns within each MATCH, subject to the
// constraint that a pattern may not move before another pattern it depends on (one that binds a variable it
// references). Because execution joins subpatterns sequentially, expanding selective patterns first keeps
// intermediate frame counts low; among all dependency-valid orderings we pick the one with the lowest
// estimated cost. The original ordering is used as the deterministic tie-breaker, so behavior only changes
// when a strictly cheaper valid ordering exists.
func reorderMatchPatterns(plan *Plan, g *graph.Graph) {
	if g == nil {
		return
	}
	for i := range plan.Ops {
		op := &plan.Ops[i]
		mc, ok := op.Clause.(MatchClause)
		if !ok || len(mc.Patterns) < 2 {
			continue
		}
		pats := mc.Patterns
		n := len(pats)

		vars := make([]map[string]struct{}, n)
		for i := range pats {
			vars[i] = patternVars(pats[i])
		}
		// dep[j] is the set of patterns that must precede j. Any two subpatterns sharing a variable are
		// dependent: whichever binds it first in the original order must stay first, so we pin their relative
		// order (conservative and always safe). Fully disjoint subpatterns remain free to reorder by cost.
		dep := make([]map[int]bool, n)
		for k := 0; k < n; k++ {
			dep[k] = map[int]bool{}
		}
		for a := 0; a < n; a++ {
			for b := a + 1; b < n; b++ {
				if shareVar(vars[a], vars[b]) {
					dep[b][a] = true // later pattern must remain after the earlier one
				}
			}
		}

		best := pats
		bestCost := orderCost(g, best, vars)
		for _, perm := range permutations(n) {
			if !validOrdering(perm, dep) {
				continue
			}
			cand := make([]Pattern, n)
			for pos, idx := range perm {
				cand[pos] = pats[idx]
			}
			if c := orderCost(g, cand, vars); c < bestCost {
				best, bestCost = cand, c
			}
		}
		mc.Patterns = best
		op.Clause = mc // store the (possibly reordered) clause back into the op
	}
}

// shareVar reports whether two subpatterns reference any common variable.
func shareVar(a, b map[string]struct{}) bool {
	for v := range a {
		if _, ok := b[v]; ok {
			return true
		}
	}
	return false
}

// validOrdering reports whether perm respects every dependency edge (each pattern appears after its deps).
func validOrdering(perm []int, dep []map[int]bool) bool {
	pos := make([]int, len(perm))
	for p, idx := range perm {
		pos[idx] = p
	}
	for j := 0; j < len(perm); j++ {
		for d := range dep[j] {
			if pos[d] > pos[j] {
				return false
			}
		}
	}
	return true
}

// orderCost estimates the total work of expanding subpatterns in the given order: the sum over each stage of
// the running row count after that stage. Expanding more selective patterns first keeps intermediate counts
// (and hence this sum) minimal.
func orderCost(g *graph.Graph, pats []Pattern, vars []map[string]struct{}) int64 {
	var rows int64 = 1 // context base; relative ordering is what matters
	var cost int64
	for _, p := range pats {
		rows *= int64(estimateSelectivity(g, p)) + 1 // +1 avoids collapsing to zero for empty estimates
		cost += rows
	}
	return cost
}

// permutations returns all orderings of 0..n-1. n is tiny in practice (subpatterns per MATCH).
func permutations(n int) [][]int {
	if n <= 1 {
		return [][]int{make([]int, n)}
	}
	var out [][]int
	base := make([]int, n)
	for i := range base {
		base[i] = i
	}
	var rec func(k int, cur []int)
	rec = func(k int, cur []int) {
		if k == n {
			cp := append([]int(nil), cur...)
			out = append(out, cp)
			return
		}
		for i := 0; i < n; i++ {
			if used(cur, base[i]) {
				continue
			}
			rec(k+1, append(cur, base[i]))
		}
	}
	rec(0, nil)
	return out
}

func used(cur []int, v int) bool {
	for _, x := range cur {
		if x == v {
			return true
		}
	}
	return false
}

// independentPatterns reports whether two subpatterns can be swapped without changing the join result: they
// must share no variable at all, so neither binds a value the other then refines.
func independentPatterns(a, b map[string]struct{}) bool {
	for v := range a {
		if _, ok := b[v]; ok {
			return false
		}
	}
	return true
}

// patternVars returns every variable name bound or referenced anywhere in the pattern (nodes, relationships,
// and an optional path variable).
func patternVars(p Pattern) map[string]struct{} {
	set := map[string]struct{}{}
	if p.PathVar != "" {
		set[p.PathVar] = struct{}{}
	}
	for _, e := range p.Elements {
		switch el := e.(type) {
		case NodeElem:
			if el.Var != "" {
				set[el.Var] = struct{}{}
			}
		case RelElem:
			if el.Var != "" {
				set[el.Var] = struct{}{}
			}
		}
	}
	return set
}

// estimateSelectivity returns a coarse lower bound on the number of rows a subpattern can produce, using
// index statistics. The most selective node element (fewest candidate labels/properties) drives the value;
// an unconstrained pattern estimates to the whole graph. Lower is more selective.
func estimateSelectivity(g *graph.Graph, p Pattern) int {
	total := g.NodeCount()
	best := -1
	for _, e := range p.Elements {
		ne, ok := e.(NodeElem)
		if !ok || len(ne.Labels) != 1 {
			continue
		}
		label := ne.Labels[0]
		cand := g.NodeCountByLabel(label)
		for _, k := range sortedLiteralPropKeys(ne.Props) {
			val := ne.Props[k].(LitExpr).Val
			if c := g.PropPointCount(label, k, val); c < cand {
				cand = c
			}
		}
		if best == -1 || cand < best {
			best = cand
		}
	}
	if best == -1 {
		return total
	}
	return best
}

// sortedLiteralPropKeys returns the keys of ne.Props whose constraint is a non-nil literal, sorted for
// deterministic selection.
func sortedLiteralPropKeys(props map[string]Expr) []string {
	keys := make([]string, 0, len(props))
	for k, e := range props {
		if lit, ok := e.(LitExpr); ok && lit.Val != nil {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// optimizeQuery returns a query whose main-branch clauses have passed through the planner. The UNION tail
// (if any) is left for execOn to handle recursively, so union semantics are unaffected by this pass.
func optimizeQuery(g *graph.Graph, q *Query) *Query {
	if len(q.Clauses) == 0 {
		return q
	}
	o := *q
	o.Clauses = OptimizeClauses(g, q.Clauses)
	return &o
}
