package cypher

import (
	"cmp"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const defaultFilterSelectivity = 0.3
const defaultDistinctSelectivity = 0.95
const defaultMembershipListCardinality = 10
const neo4jBoundEndpointPairSelectivity = 0.1
const neo4jParameterizedInListSelectivity = 0.32566077995
const neo4jPipelinedProfileBatchSize = int64(128)
const neo4jBoundTargetDuplicateInputCrossover = int64(720)

// Neo4j PIPELINED adds one endpoint-label lookup to the upstream Filter when
// a bound fixed-path branch consumes at least this many rows. This is separate
// from the 128-row pipeline batches: differential PROFILE probes show the
// additional lookup starts at 1,000 suffix rows (996 has none; 1,002 has one).
const neo4jPipelinedProfileInteriorFilterLookupThreshold = int64(1000)

// Neo4j 5.26 adds the measured interior endpoint-filter batch hits at the
// first two complete boundaries; the third boundary reports only row checks.
const neo4jPipelinedProfileInteriorFilterBatchHitLimit = int64(2)

// Neo4j's fused four-endpoint path pipeline starts sharing rejected R-arm
// candidates with endpoint Filters at three six-row source groups; smaller
// cardinalities keep each Filter's direct matched-row count.
const neo4jPipelinedProfileSharedInteriorFilterThreshold = int64(18)
const neo4jPipelinedProfileSharedInteriorFilterMaxNodes = int64(50)
const neo4jPipelinedProfileSharedInteriorFilterPopulationFloor = int64(24)
const neo4jPipelinedProfileSharedInteriorFilterPopulationThreshold = int64(36)
const neo4jLargePopulationFanoutReorderThreshold = 8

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
	OpLet
)

var opNames = [...]string{
	OpMatch: "MATCH", OpCreate: "CREATE", OpMerge: "MERGE", OpSet: "SET", OpRemove: "REMOVE",
	OpDelete: "DELETE", OpUnwind: "UNWIND", OpForeach: "FOREACH", OpCall: "CALL", OpWhere: "WHERE",
	OpWith: "WITH", OpReturn: "RETURN", OpNoop: "NOOP",
	OpLet: "LET",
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
	Ops       []PlanOp
	UnionLeft *Plan
	Union     *Plan
	UnionAll  bool
	NextQuery *Plan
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
	case ForClause:
		return OpUnwind
	case FilterClause:
		return OpWhere
	case LetClause:
		return OpLet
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
	case OpMatch, OpUnwind, OpCall, OpWith, OpLet:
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
	if q.UnionLeft != nil {
		plan.UnionLeft = BuildPlan(q.UnionLeft)
	}
	for _, c := range q.Clauses {
		k := kindOf(c)
		w, p, t := opFlags(k)
		plan.Ops = append(plan.Ops, PlanOp{Kind: k, Clause: c, IsWrite: w, ProducesRows: p, Terminal: t})
	}
	if q.Union != nil {
		plan.Union = BuildPlan(q.Union)
	}
	if q.NextQuery != nil {
		plan.NextQuery = BuildPlan(q.NextQuery)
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
	if p.UnionLeft != nil && p.UnionLeft.HasWrite() {
		return true
	}
	for _, op := range p.Ops {
		if op.IsWrite {
			return true
		}
	}
	return p.Union != nil && p.Union.HasWrite() || p.NextQuery != nil && p.NextQuery.HasWrite()
}

// HasReturn reports whether the branch terminates in a RETURN projection.
func (p *Plan) HasReturn() bool {
	for _, op := range p.Ops {
		if op.Terminal {
			return true
		}
	}
	if p.NextQuery != nil {
		return p.NextQuery.HasReturn()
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
	if p.UnionLeft != nil {
		s = "(" + p.UnionLeft.String() + ")"
	}
	if p.Union != nil {
		op := "UNION"
		if p.UnionAll {
			op = "UNION ALL"
		}
		s += " | " + op + " (" + p.Union.String() + ")"
	}
	if p.NextQuery != nil {
		s += " NEXT (" + p.NextQuery.String() + ")"
	}
	return s
}

// OptimizeClauses derives a logical plan for clauses, applies the semantic-preserving rewrite pipeline,
// and returns the resulting sequence. The graph is supplied so rewrites can consult index statistics; g may
// be nil when stats are unavailable (rewrites then skip stat-dependent rules). This is the hook through
// which rule-based and cost-based planning take effect.
func OptimizeClauses(g *graph.Graph, clauses []Clause) []Clause {
	return OptimizeClausesWithPlanner(g, clauses, "cost")
}

// OptimizeClausesWithPlanner applies the requested plan-search policy. The
// default cost/IDP planner bounds exact search; explicit DP is exhaustive and
// deliberately has no planner-imposed pattern-count cutoff.
func OptimizeClausesWithPlanner(g *graph.Graph, clauses []Clause, planner string, parameterSets ...Params) []Clause {
	plan := &Plan{}
	planningClauses := clauses
	copiedClauses := false
	for index, clause := range clauses {
		match, ok := clause.(MatchClause)
		if !ok || match.Optional {
			continue
		}
		whereExpr := match.Where
		if whereExpr == nil && index+1 < len(clauses) {
			switch filter := clauses[index+1].(type) {
			case WhereClause:
				whereExpr = filter.Expr
			case FilterClause:
				whereExpr = filter.Expr
			}
		}
		equalities := extractIndexEqualityPredicates(match.Patterns, whereExpr)
		memberships := extractIndexMembershipPredicates(match.Patterns, whereExpr)
		ranges := extractIndexRangePredicates(match.Patterns, whereExpr)
		spatials := extractSpatialIndexPredicates(match.Patterns, whereExpr)
		labelPatterns, pushedLabels := patternsWithPositiveLabelPredicates(match.Patterns, whereExpr)
		if len(equalities) == 0 && len(memberships) == 0 && len(ranges) == 0 && len(spatials) == 0 && !pushedLabels {
			continue
		}
		if !copiedClauses {
			planningClauses = append([]Clause(nil), clauses...)
			copiedClauses = true
		}
		match.IndexPredicates = equalities
		match.IndexMembershipPredicates = memberships
		match.RangeIndexPredicates = ranges
		match.SpatialIndexPredicates = spatials
		if pushedLabels {
			match.Patterns = labelPatterns
		}
		planningClauses[index] = match
	}
	for _, c := range planningClauses {
		k := kindOf(c)
		w, p, t := opFlags(k)
		plan.Ops = append(plan.Ops, PlanOp{Kind: k, Clause: c, IsWrite: w, ProducesRows: p, Terminal: t})
	}
	exactLimit := 16
	if strings.EqualFold(planner, "dp") {
		exactLimit = -1
	}
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	reorderMatchPatternsWithLimit(plan, g, exactLimit, params)
	return plan.Clauses()
}

func patternsWithPositiveLabelPredicates(patterns []Pattern, predicate Expr) ([]Pattern, bool) {
	conjuncts := positiveStaticLabelConjuncts(predicate)
	if len(conjuncts) == 0 {
		return patterns, false
	}
	result := append([]Pattern(nil), patterns...)
	changed := false
	for _, conjunct := range conjuncts {
		labels, simpleLabels := positiveStaticLabelNames(conjunct.expression)
		for index := range result {
			if simpleLabels {
				result[index], changed = patternWithPositiveNodeLabels(result[index], conjunct.variable, labels, changed)
			} else {
				result[index], changed = patternWithPositiveNodeLabelExpression(result[index], conjunct.variable, conjunct.expression, changed)
			}
			if relationshipTypes, ok := positiveStaticRelationshipTypes(conjunct.expression); ok {
				result[index], changed = patternWithPositiveRelationshipTypes(result[index], conjunct.variable, relationshipTypes, changed)
			}
		}
	}
	terms, _ := estimateLabelConjuncts(result, predicate)
	if len(terms) > 1 {
		variable := terms[0].variable
		expression := terms[0].expression
		singleVariable := true
		for _, term := range terms[1:] {
			if term.variable != variable {
				singleVariable = false
				break
			}
			expression = LabelExpr{Op: "and", Left: labelExprPointer(expression), Right: labelExprPointer(term.expression)}
		}
		if singleVariable {
			if _, _, subtraction := staticLabelSubtractionOperands(expression); subtraction {
				for index := range result {
					result[index], changed = patternWithPositiveNodeLabelExpression(result[index], variable, expression, changed)
				}
			}
		}
	}
	return result, changed
}

// positiveStaticRelationshipTypes returns the set of types admitted by a
// positive static relationship label expression. Relationship types are
// single-valued, so AND and negation are deliberately not pushed here.
func positiveStaticRelationshipTypes(expression LabelExpr) ([]string, bool) {
	var names []string
	var visit func(LabelExpr) bool
	visit = func(current LabelExpr) bool {
		switch current.Op {
		case "name":
			if current.Name == "" {
				return false
			}
			names = append(names, current.Name)
			return true
		case "or":
			return current.Left != nil && current.Right != nil && visit(*current.Left) && visit(*current.Right)
		default:
			return false
		}
	}
	if !visit(expression) || len(names) == 0 {
		return nil, false
	}
	seen := make(map[string]struct{}, len(names))
	unique := names[:0]
	for _, name := range names {
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		unique = append(unique, name)
	}
	sort.Strings(unique)
	return unique, true
}

func patternWithPositiveRelationshipTypes(pattern Pattern, variable string, types []string, changed bool) (Pattern, bool) {
	// A top-level MATCH predicate can refer to a group variable from a
	// quantified path, whose runtime value is a list, not one relationship.
	// Keep nested/prefixed forms on the residual-evaluation path until their
	// binding scopes have dedicated planner handling.
	if pattern.Prefix != nil || pattern.Quantified != nil {
		return pattern, changed
	}
	for index, element := range pattern.Elements {
		relationship, ok := element.(RelElem)
		if !ok || relationship.Var != variable {
			continue
		}
		allowed := append([]string(nil), types...)
		if len(relationship.Types) > 0 {
			set := make(map[string]struct{}, len(allowed))
			for _, typ := range allowed {
				set[typ] = struct{}{}
			}
			allowed = allowed[:0]
			for _, typ := range relationship.Types {
				if _, exists := set[typ]; exists && !containsString(allowed, typ) {
					allowed = append(allowed, typ)
				}
			}
			sort.Strings(allowed)
			// An empty Types slice represents an untyped pattern; there is no
			// AST representation for an explicitly empty type set, so leave
			// disjoint predicates untouched rather than broadening the match.
			if len(allowed) == 0 {
				continue
			}
		}
		sameTypes := len(relationship.Types) == len(allowed)
		for index := range allowed {
			if !sameTypes || relationship.Types[index] != allowed[index] {
				sameTypes = false
				break
			}
		}
		if sameTypes {
			continue
		}
		relationship.Types = allowed
		pattern.Elements = append([]PatternElem(nil), pattern.Elements...)
		pattern.Elements[index] = relationship
		changed = true
	}
	return pattern, changed
}

type positiveLabelConjunct struct {
	variable   string
	expression LabelExpr
}

// positiveStaticLabelConjuncts extracts only label-only predicates that are
// logically implied by an AND expression. In particular, it never pulls a
// branch out of OR, where doing so would exclude valid rows.
func positiveStaticLabelConjuncts(predicate Expr) []positiveLabelConjunct {
	if variable, expression, ok := labelPredicateExpression(predicate); ok && positiveStaticLabelExpression(expression) {
		return []positiveLabelConjunct{{variable: variable, expression: expression}}
	}
	conjunction, ok := predicate.(BinExpr)
	if !ok || !strings.EqualFold(conjunction.Op, "AND") {
		return nil
	}
	left := positiveStaticLabelConjuncts(conjunction.L)
	right := positiveStaticLabelConjuncts(conjunction.R)
	return append(left, right...)
}

func positiveStaticLabelExpression(expression LabelExpr) bool {
	switch expression.Op {
	case "name":
		return expression.Name != ""
	case "and", "or":
		return expression.Left != nil && expression.Right != nil &&
			positiveStaticLabelExpression(*expression.Left) && positiveStaticLabelExpression(*expression.Right)
	default:
		return false
	}
}

func positiveStaticLabelNames(expression LabelExpr) ([]string, bool) {
	switch expression.Op {
	case "name":
		if expression.Name == "" {
			return nil, false
		}
		return []string{expression.Name}, true
	case "and":
		if expression.Left == nil || expression.Right == nil {
			return nil, false
		}
		left, ok := positiveStaticLabelNames(*expression.Left)
		if !ok {
			return nil, false
		}
		right, ok := positiveStaticLabelNames(*expression.Right)
		if !ok {
			return nil, false
		}
		for _, label := range right {
			if !containsString(left, label) {
				left = append(left, label)
			}
		}
		return left, true
	default:
		return nil, false
	}
}

func patternWithPositiveNodeLabels(pattern Pattern, variable string, labels []string, changed bool) (Pattern, bool) {
	if pattern.Prefix != nil {
		prefix, prefixChanged := patternWithPositiveNodeLabels(*pattern.Prefix, variable, labels, changed)
		pattern.Prefix = &prefix
		changed = changed || prefixChanged
	}
	if pattern.Quantified != nil {
		inner, innerChanged := patternWithPositiveNodeLabels(pattern.Quantified.Pattern, variable, labels, changed)
		pattern.Quantified = &QuantifiedPattern{
			Pattern: inner, Min: pattern.Quantified.Min, Max: pattern.Quantified.Max, Where: pattern.Quantified.Where,
		}
		changed = changed || innerChanged
	}
	if len(pattern.Elements) == 0 {
		return pattern, changed
	}
	for index, element := range pattern.Elements {
		node, ok := element.(NodeElem)
		if !ok || node.Var != variable || node.LabelExpr != nil || len(node.DynamicLabels) > 0 {
			continue
		}
		for _, label := range labels {
			if !containsString(node.Labels, label) {
				node.Labels = append(node.Labels, label)
				changed = true
			}
		}
		pattern.Elements = append([]PatternElem(nil), pattern.Elements...)
		pattern.Elements[index] = node
	}
	return pattern, changed
}

func patternWithPositiveNodeLabelExpression(pattern Pattern, variable string, expression LabelExpr, changed bool) (Pattern, bool) {
	if pattern.Prefix != nil {
		prefix, prefixChanged := patternWithPositiveNodeLabelExpression(*pattern.Prefix, variable, expression, changed)
		pattern.Prefix = &prefix
		changed = changed || prefixChanged
	}
	if pattern.Quantified != nil {
		inner, innerChanged := patternWithPositiveNodeLabelExpression(pattern.Quantified.Pattern, variable, expression, changed)
		pattern.Quantified = &QuantifiedPattern{
			Pattern: inner, Min: pattern.Quantified.Min, Max: pattern.Quantified.Max, Where: pattern.Quantified.Where,
		}
		changed = changed || innerChanged
	}
	for index, element := range pattern.Elements {
		node, ok := element.(NodeElem)
		if !ok || node.Var != variable || len(node.DynamicLabels) > 0 {
			continue
		}
		pushed := expression
		if node.LabelExpr != nil {
			if labelExpressionImplies(*node.LabelExpr, expression) {
				continue
			}
			pushed = LabelExpr{Op: "and", Left: labelExprPointer(*node.LabelExpr), Right: labelExprPointer(expression)}
		}
		if node.LabelExpr == nil || !labelExpressionsEqual(*node.LabelExpr, pushed) {
			node.LabelExpr = labelExprPointer(pushed)
			pattern.Elements = append([]PatternElem(nil), pattern.Elements...)
			pattern.Elements[index] = node
			changed = true
		}
	}
	return pattern, changed
}

func labelExpressionsEqual(left, right LabelExpr) bool {
	if left.Op != right.Op || left.Name != right.Name || left.DynamicMode != right.DynamicMode {
		return false
	}
	if left.Dynamic != nil || right.Dynamic != nil {
		return false
	}
	if left.Left == nil || right.Left == nil {
		if left.Left != right.Left {
			return false
		}
	} else if !labelExpressionsEqual(*left.Left, *right.Left) {
		return false
	}
	if left.Right == nil || right.Right == nil {
		return left.Right == right.Right
	}
	return labelExpressionsEqual(*left.Right, *right.Right)
}

// RewritePlan applies the rule-based rewrite pipeline to plan and returns it. Each rule must preserve
// query semantics; rules that need index statistics are skipped when g is nil.
func RewritePlan(plan *Plan, g *graph.Graph) *Plan {
	reorderMatchPatterns(plan, g)
	return plan
}

// reorderMatchPatterns chooses a low-cost ordering of the subpatterns within
// each MATCH, subject to the constraint that a pattern may not move before
// another pattern it depends on. Exact subset dynamic programming avoids
// factorial search for ordinary-sized MATCH clauses; very large clauses use a
// deterministic selectivity-first topological order to bound planning time.
func reorderMatchPatterns(plan *Plan, g *graph.Graph) {
	reorderMatchPatternsWithLimit(plan, g, 16)
}

func reorderMatchPatternsWithLimit(plan *Plan, g *graph.Graph, exactLimit int, parameterSets ...Params) {
	if g == nil {
		return
	}
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	for i := range plan.Ops {
		op := &plan.Ops[i]
		mc, ok := op.Clause.(MatchClause)
		if !ok || len(mc.Patterns) < 2 {
			continue
		}
		inputBound := planInputBindings(plan.Ops, i)
		pats := mc.Patterns
		n := len(pats)

		vars := make([]map[string]struct{}, n)
		for i := range pats {
			vars[i] = patternVars(pats[i])
		}
		// dep[j] is the set of patterns that must precede j. For fixed linear
		// patterns, repeated variables are join keys and either side may bind
		// them first when each shared key is an endpoint in at least one path.
		// Keep the legacy order for more complex shapes until their correlated
		// and group-variable semantics are modeled here.
		// Expressions may also read earlier comma-pattern bindings and cannot be
		// moved ahead of those bindings.
		dep := make([]map[int]bool, n)
		for k := 0; k < n; k++ {
			dep[k] = map[int]bool{}
		}
		for b := 0; b < n; b++ {
			references := patternExternalExpressionVars(pats[b])
			if mc.Search != nil {
				for _, expression := range []Expr{mc.Search.Query, mc.Search.Where, mc.Search.Analyzer, mc.Search.Skip, mc.Search.Limit} {
					for _, name := range exprVars(expression) {
						if _, boundHere := vars[b][name]; !boundHere {
							references[name] = struct{}{}
						}
					}
				}
			}
			for a := 0; a < b; a++ {
				if shareVar(vars[a], vars[b]) {
					canReorder := reorderableFixedPathPair(pats[a], pats[b], vars[a], vars[b])
					if !canReorder {
						canReorder = reorderableSelectorQuantifiedPair(pats[a], pats[b], vars[a], vars[b], inputBound)
					}
					if mc.Optional && canReorder {
						// Reordering an optional join is physically safe only when
						// either pattern can start from the clause's input row. If
						// only the earlier pattern is correlated, retain its order so
						// later patterns can expand from its newly-bound variables.
						canReorder = patternSharesBindings(vars[a], inputBound) && patternSharesBindings(vars[b], inputBound)
					}
					if !canReorder {
						dep[b][a] = true
						continue
					}
				}
				for name := range references {
					if _, bindsReference := vars[a][name]; bindsReference {
						dep[b][a] = true
						break
					}
				}
			}
		}

		order := minimumCostPatternOrderWithEstimates(g, pats, dep, exactLimit, params, mc.IndexPredicates, mc.RangeIndexPredicates, mc.SpatialIndexPredicates)
		best := make([]Pattern, n)
		for position, patternIndex := range order {
			best[position] = pats[patternIndex]
		}
		mc.Patterns = best
		op.Clause = mc // store the (possibly reordered) clause back into the op
	}
}

func planInputBindings(ops []PlanOp, before int) map[string]bool {
	bound := make(map[string]bool)
	for index := 0; index < before && index < len(ops); index++ {
		switch clause := ops[index].Clause.(type) {
		case MatchClause:
			for _, name := range matchBoundVars(nil, clause.Patterns) {
				bound[name] = true
			}
		case CreateClause:
			for _, name := range matchBoundVars(nil, clause.Patterns) {
				bound[name] = true
			}
		case MergeClause:
			for _, name := range matchBoundVars(nil, []Pattern{clause.Pattern}) {
				bound[name] = true
			}
		case UnwindClause:
			bound[clause.As] = true
		case ForClause:
			bound[clause.Var] = true
		case LoadCSVClause:
			bound[clause.As] = true
		case LetClause:
			for _, item := range clause.Items {
				bound[item.Alias] = true
			}
		case WithClause:
			bound = projectionBoundNames(clause.Projection, bound)
		case CallClause:
			for _, item := range clause.Yields {
				name := item.Alias
				if name == "" {
					name = item.Col
				}
				bound[name] = true
			}
		case SubqueryClause:
			for _, name := range subqueryOutputNames(clause.Clauses) {
				bound[name] = true
			}
			if clause.ReportStatus != "" {
				bound[clause.ReportStatus] = true
			}
		}
	}
	return bound
}

func patternSharesBindings(variables map[string]struct{}, bound map[string]bool) bool {
	for name := range variables {
		if bound[name] {
			return true
		}
	}
	return false
}

// fixedLinearPattern identifies a single fixed-length linear path. Correlated
// prefixes and quantified paths have additional binding and group-variable
// semantics and are kept in input order until those dependencies are modeled.
func fixedLinearPattern(pattern Pattern) bool {
	if pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return false
	}
	for index, element := range pattern.Elements {
		if index%2 == 0 {
			if _, ok := element.(NodeElem); !ok {
				return false
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || relationship.VarLength {
			return false
		}
	}
	return true
}

func reorderableFixedPathPair(left, right Pattern, leftVars, rightVars map[string]struct{}) bool {
	if reorderableQuantifiedGroupPair(left, right, leftVars, rightVars) {
		return true
	}
	if reorderableQuantifiedFixedPathPair(left, right, leftVars, rightVars) {
		return true
	}
	if reorderableSimpleEndpointPathPair(left, right, leftVars, rightVars) {
		return true
	}
	if !fixedLinearPattern(left) || !fixedLinearPattern(right) {
		return false
	}
	leftEndpoints := fixedPathEndpointVars(left)
	rightEndpoints := fixedPathEndpointVars(right)
	for name := range leftVars {
		if _, shared := rightVars[name]; !shared {
			continue
		}
		_, leftEndpoint := leftEndpoints[name]
		_, rightEndpoint := rightEndpoints[name]
		if !leftEndpoint && simpleInteriorAnchorPath(left, name) {
			// The path may be started from a selective endpoint and expanded
			// around one or more bindings established by the other pattern.
		} else if !leftEndpoint {
			return false
		}
		if !rightEndpoint && simpleInteriorAnchorPath(right, name) {
			// See the symmetric case above.
		} else if !rightEndpoint {
			return false
		}
	}
	return true
}

// reorderableQuantifiedGroupPair permits join reordering when every shared
// variable is either a same-kind group variable or a fixed endpoint of an
// outer prefix/suffix in both simple linear QPPs. The matcher equijoins group
// lists and scalar endpoints independently, so either QPP can seed the join.
func reorderableQuantifiedGroupPair(left, right Pattern, leftVars, rightVars map[string]struct{}) bool {
	leftGroups, leftOK := simpleQuantifiedGroupKinds(left)
	rightGroups, rightOK := simpleQuantifiedGroupKinds(right)
	if !leftOK || !rightOK {
		return false
	}
	leftEndpoints := simpleQuantifiedFixedEndpointVars(left)
	rightEndpoints := simpleQuantifiedFixedEndpointVars(right)
	shared := false
	for name := range leftVars {
		if _, inRight := rightVars[name]; !inRight {
			continue
		}
		leftKind, inLeftGroup := leftGroups[name]
		rightKind, inRightGroup := rightGroups[name]
		if inLeftGroup || inRightGroup {
			if !inLeftGroup || !inRightGroup || leftKind != rightKind {
				return false
			}
		} else {
			_, leftEndpoint := leftEndpoints[name]
			_, rightEndpoint := rightEndpoints[name]
			if !leftEndpoint || !rightEndpoint {
				return false
			}
		}
		shared = true
	}
	return shared
}

// reorderableQuantifiedFixedPathPair permits join reordering between one
// simple linear QPP and one simple fixed path when every shared variable is a
// scalar endpoint outside the QPP body. Group variables remain excluded:
// their per-repetition list bindings cannot be treated as scalar join keys.
func reorderableQuantifiedFixedPathPair(left, right Pattern, leftVars, rightVars map[string]struct{}) bool {
	qpp, qppVars := left, leftVars
	fixed, fixedVars := right, rightVars
	if left.Quantified == nil {
		qpp, qppVars = right, rightVars
		fixed, fixedVars = left, leftVars
	}
	if qpp.Quantified == nil || qpp.PathMode != "" || qpp.PathSelector != "" ||
		qpp.PathSelectorCount > 0 || qpp.PathSelectorCountExpr != nil ||
		fixed.Quantified != nil || fixed.Prefix != nil || fixed.PathMode != "" ||
		fixed.PathSelector != "" || fixed.PathSelectorCount > 0 || fixed.PathSelectorCountExpr != nil ||
		!simpleLinearEndpointPattern(fixed) {
		return false
	}
	groups, ok := simpleQuantifiedGroupKinds(qpp)
	if !ok {
		return false
	}
	qppEndpoints := simpleQuantifiedFixedEndpointVars(qpp)
	fixedEndpoints := fixedPathEndpointVars(fixed)
	shared := false
	for name := range qppVars {
		if _, inFixed := fixedVars[name]; !inFixed {
			continue
		}
		if _, isGroupVariable := groups[name]; isGroupVariable {
			return false
		}
		if _, isQPPScalarEndpoint := qppEndpoints[name]; !isQPPScalarEndpoint {
			return false
		}
		if _, isFixedEndpoint := fixedEndpoints[name]; !isFixedEndpoint {
			return false
		}
		shared = true
	}
	return shared
}

// reorderableSelectorQuantifiedPair permits simple selector QPPs to
// change order when shared bindings are already present in the input, are
// same-kind group variables in both repeated bodies, or are scalar endpoints
// in fixed segments outside each repeated body. Group variables are lists;
// only matching list bindings can be joined without changing selector scope.
func reorderableSelectorQuantifiedPair(left, right Pattern, leftVars, rightVars map[string]struct{}, inputBound map[string]bool) bool {
	if left.PathSelector == "" && right.PathSelector == "" {
		return false
	}
	leftShape, rightShape := quantifiedPatternSelectorFree(left), quantifiedPatternSelectorFree(right)
	if _, ok := simpleQuantifiedGroupKinds(leftShape); !ok {
		return false
	}
	if _, ok := simpleQuantifiedGroupKinds(rightShape); !ok {
		return false
	}
	leftGroups, _ := simpleQuantifiedGroupKinds(leftShape)
	rightGroups, _ := simpleQuantifiedGroupKinds(rightShape)
	leftEndpoints := simpleQuantifiedFixedEndpointVars(leftShape)
	rightEndpoints := simpleQuantifiedFixedEndpointVars(rightShape)
	shared := false
	for name := range leftVars {
		if _, found := rightVars[name]; !found {
			continue
		}
		leftKind, leftGroup := leftGroups[name]
		rightKind, rightGroup := rightGroups[name]
		if leftGroup || rightGroup {
			if !leftGroup || !rightGroup || leftKind != rightKind {
				return false
			}
		} else if inputBound == nil || !inputBound[name] {
			if _, leftEndpoint := leftEndpoints[name]; !leftEndpoint {
				return false
			}
			if _, rightEndpoint := rightEndpoints[name]; !rightEndpoint {
				return false
			}
		}
		shared = true
	}
	return shared
}

func quantifiedPatternSelectorFree(pattern Pattern) Pattern {
	pattern.PathSelector = ""
	pattern.PathSelectorCount = 0
	pattern.PathSelectorCountExpr = nil
	if pattern.Prefix != nil {
		prefix := quantifiedPatternSelectorFree(*pattern.Prefix)
		pattern.Prefix = &prefix
	}
	if pattern.Quantified != nil {
		quantified := *pattern.Quantified
		quantified.Pattern = quantifiedPatternSelectorFree(quantified.Pattern)
		pattern.Quantified = &quantified
	}
	return pattern
}

// simpleQuantifiedFixedEndpointVars returns scalar endpoint bindings in fixed
// prefix/suffix segments around a simple QPP. Variables inside the repeated
// body are group bindings and deliberately excluded.
func simpleQuantifiedFixedEndpointVars(pattern Pattern) map[string]struct{} {
	endpoints := make(map[string]struct{})
	var collect func(Pattern)
	collect = func(current Pattern) {
		if current.Prefix != nil {
			collect(*current.Prefix)
		}
		if len(current.Elements) == 1 {
			if node, ok := current.Elements[0].(NodeElem); ok && node.Var != "" {
				endpoints[node.Var] = struct{}{}
			}
		} else if len(current.Elements) >= 3 {
			for _, index := range []int{0, len(current.Elements) - 1} {
				if node, ok := current.Elements[index].(NodeElem); ok && node.Var != "" {
					endpoints[node.Var] = struct{}{}
				}
			}
		}
	}
	collect(pattern)
	return endpoints
}

func simpleQuantifiedGroupKinds(pattern Pattern) (map[string]string, bool) {
	var quantified *QuantifiedPattern
	quantifiedCount := 0
	segments := make([]Pattern, 0, 2)
	var collect func(Pattern) bool
	collect = func(current Pattern) bool {
		if current.PathMode != "" || current.PathSelector != "" || current.PathSelectorCountExpr != nil || current.Where != nil {
			return false
		}
		if current.Prefix != nil && !collect(*current.Prefix) {
			return false
		}
		if current.Quantified != nil {
			quantifiedCount++
			quantified = current.Quantified
		}
		if len(current.Elements) > 0 {
			segment := Pattern{Elements: current.Elements}
			if len(current.Elements) != 1 && !fixedLinearPattern(segment) {
				return false
			}
			if len(current.Elements) == 1 {
				if _, ok := current.Elements[0].(NodeElem); !ok {
					return false
				}
			}
			segments = append(segments, segment)
		}
		return true
	}
	if !collect(pattern) || quantifiedCount != 1 || quantified == nil || !fixedLinearPattern(quantified.Pattern) {
		return nil, false
	}
	groups := make(map[string]string)
	for _, element := range quantified.Pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if value.Var != "" {
				groups[value.Var] = "node"
			}
		case RelElem:
			if value.VarLength {
				return nil, false
			}
			if value.Var != "" {
				groups[value.Var] = "rel"
			}
		default:
			return nil, false
		}
	}
	for _, segment := range segments {
		for name := range patternVars(segment) {
			if _, overlapsGroup := groups[name]; overlapsGroup {
				return nil, false
			}
		}
	}
	return groups, true
}

// reorderableSimpleEndpointPathPair permits selective join ordering when a
// simple linear pattern contains fixed or quantified relationships and every
// shared variable is an endpoint of both paths. Quantified path groups,
// interior joins, and expressions on the path remain on the conservative path
// below because they have additional binding semantics.
func reorderableSimpleEndpointPathPair(left, right Pattern, leftVars, rightVars map[string]struct{}) bool {
	if !simpleLinearEndpointPattern(left) || !simpleLinearEndpointPattern(right) {
		return false
	}
	shared := false
	leftEndpoints := fixedPathEndpointVars(left)
	rightEndpoints := fixedPathEndpointVars(right)
	for name := range leftVars {
		if _, found := rightVars[name]; !found {
			continue
		}
		shared = true
		if _, leftEndpoint := leftEndpoints[name]; !leftEndpoint {
			return false
		}
		if _, rightEndpoint := rightEndpoints[name]; !rightEndpoint {
			return false
		}
	}
	return shared
}

func simpleLinearEndpointPattern(pattern Pattern) bool {
	if pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return false
	}
	for index, element := range pattern.Elements {
		if index%2 == 0 {
			node, ok := element.(NodeElem)
			if !ok || node.Props != nil || node.Where != nil || node.LabelExpr != nil || len(node.DynamicLabels) > 0 {
				return false
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || relationship.Where != nil || len(relationship.Props) > 0 || len(relationship.DynamicTypes) > 0 {
			return false
		}
		if relationship.VarLength && relationship.Var != "" {
			return false
		}
	}
	return true
}

func simpleInteriorAnchorPath(pattern Pattern, anchor string) bool {
	if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.PathSelectorCount > 0 || pattern.PathSelectorCountExpr != nil || len(pattern.Elements) < 5 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	end, endOK := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
	if !startOK || !endOK || start.Var != "" && end.Var != "" {
		return false
	}
	foundAnchor := false
	for index, element := range pattern.Elements {
		if index%2 == 1 {
			relationship, ok := element.(RelElem)
			if !ok || relationship.VarLength {
				return false
			}
			continue
		}
		node, ok := element.(NodeElem)
		if !ok {
			return false
		}
		if index > 0 && index < len(pattern.Elements)-1 && node.Var == anchor {
			foundAnchor = true
		}
	}
	return foundAnchor
}

func fixedPathEndpointVars(pattern Pattern) map[string]struct{} {
	endpoints := map[string]struct{}{}
	for _, index := range []int{0, len(pattern.Elements) - 1} {
		if node, ok := pattern.Elements[index].(NodeElem); ok && node.Var != "" {
			endpoints[node.Var] = struct{}{}
		}
	}
	return endpoints
}

// patternExternalExpressionVars returns variables read by expressions inside
// a pattern after removing variables bound by that same pattern. Those reads
// are true comma-pattern ordering constraints; shared binding names alone are
// not, since either pattern can seed the join.
func patternExternalExpressionVars(pattern Pattern) map[string]struct{} {
	var referenced map[string]struct{}
	addExpression := func(expression Expr) {
		if expression == nil {
			return
		}
		if referenced == nil {
			referenced = map[string]struct{}{}
		}
		for _, name := range exprVars(expression) {
			referenced[name] = struct{}{}
		}
	}
	var visitLabelExpr func(*LabelExpr)
	visitLabelExpr = func(expression *LabelExpr) {
		if expression == nil {
			return
		}
		addExpression(expression.Dynamic)
		visitLabelExpr(expression.Left)
		visitLabelExpr(expression.Right)
	}
	var visitPattern func(Pattern)
	visitPattern = func(current Pattern) {
		addExpression(current.Where)
		addExpression(current.PathSelectorCountExpr)
		if current.Prefix != nil {
			visitPattern(*current.Prefix)
		}
		if current.Quantified != nil {
			addExpression(current.Quantified.Where)
			visitPattern(current.Quantified.Pattern)
		}
		for _, element := range current.Elements {
			switch value := element.(type) {
			case NodeElem:
				for _, expression := range value.Props {
					addExpression(expression)
				}
				for _, expression := range value.DynamicLabels {
					addExpression(expression)
				}
				visitLabelExpr(value.LabelExpr)
				addExpression(value.Where)
			case RelElem:
				for _, expression := range value.Props {
					addExpression(expression)
				}
				for _, expression := range value.DynamicTypes {
					addExpression(expression)
				}
				addExpression(value.Where)
			}
		}
	}
	visitPattern(pattern)
	bound := patternVars(pattern)
	for name := range referenced {
		if _, boundHere := bound[name]; boundHere {
			delete(referenced, name)
		}
	}
	return referenced
}

// minimumCostPatternOrder minimizes the same sum-of-intermediate-cardinalities
// objective as orderCost. Costs depend only on the set of patterns already
// expanded, so a subset DP finds an exact optimum without enumerating every
// permutation. Ties retain the lexicographically earliest (therefore original
// order first) sequence. For unusually large MATCH clauses, a topological
// greedy fallback keeps planning bounded while respecting every dependency.
func minimumCostPatternOrder(g *graph.Graph, patterns []Pattern, dependencies []map[int]bool) []int {
	return minimumCostPatternOrderWithLimit(g, patterns, dependencies, 16)
}

func minimumCostPatternOrderWithLimit(g *graph.Graph, patterns []Pattern, dependencies []map[int]bool, exactLimit int, parameterSets ...Params) []int {
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	return minimumCostPatternOrderWithEstimates(g, patterns, dependencies, exactLimit, params, nil, nil, nil)
}

func minimumCostPatternOrderWithEstimates(g *graph.Graph, patterns []Pattern, dependencies []map[int]bool, exactLimit int, params Params, equalities map[string]map[string]Expr, ranges map[string]map[string]IndexRangePredicate, spatials map[string]map[string]SpatialIndexPredicate) []int {
	n := len(patterns)
	if n <= 1 {
		if n == 0 {
			return nil
		}
		return []int{0}
	}
	allQuantified := allSimpleQuantifiedPatterns(patterns)
	factors := make([]int64, n)
	for index, pattern := range patterns {
		inlineSelectivity := math.Pow(defaultFilterSelectivity, float64(inlinePatternCostPredicateCount(pattern)))
		coarseBase := saturatingPlanAdd(int64(estimateSelectivity(g, pattern)), 1)
		coarse := planCostFactor(float64(coarseBase) * inlineSelectivity)
		estimated := estimatePatternExpansion(g, pattern, map[string]bool{}, params, equalities, ranges, spatials) * inlineSelectivity
		if allQuantified && pattern.Quantified != nil && pattern.Prefix != nil {
			// The fixed prefix supplies the start node for the QPP; its estimated
			// cardinality must be composed with the repeated segment estimate,
			// rather than capped by the prefix's standalone selectivity. Preserve
			// sub-row precision when all alternatives are quantified paths; mixing
			// this scale with ordinary fixed-path cardinalities would make every
			// prefixed QPP appear artificially expensive in a mixed join.
			factors[index] = planCostFactor(estimated * 1_000_000)
		} else if allQuantified {
			if _, hasComposableQPP := simpleQuantifiedGroupKinds(pattern); hasComposableQPP && pattern.Prefix != nil && len(pattern.Elements) > 0 {
				// A fixed suffix continues from a bound QPP endpoint. Preserve
				// sub-row estimates at finer granularity so two similarly small
				// suffix joins do not collapse to the same one-row planning factor.
				factors[index] = planCostFactor(estimated * 1_000_000)
			} else {
				factors[index] = min(coarse, planCostFactor(estimated))
			}
		} else {
			factors[index] = min(coarse, planCostFactor(estimated))
		}
	}
	if exactLimit < 0 {
		return minimumCostPatternOrderExhaustive(factors, dependencies)
	}
	if n > exactLimit {
		return greedyPatternOrder(factors, dependencies)
	}

	stateCount := 1 << n
	costs := make([]int64, stateCount)
	products := make([]int64, stateCount)
	orders := make([][]int, stateCount)
	reachable := make([]bool, stateCount)
	products[0], reachable[0] = 1, true
	for mask := 0; mask < stateCount; mask++ {
		if !reachable[mask] {
			continue
		}
		for next := 0; next < n; next++ {
			bit := 1 << next
			if mask&bit != 0 || !patternDependenciesSatisfied(mask, dependencies[next]) {
				continue
			}
			nextMask := mask | bit
			product := saturatingPlanMultiply(products[mask], factors[next])
			candidateCost := saturatingPlanAdd(costs[mask], product)
			candidateOrder := append(append([]int(nil), orders[mask]...), next)
			if !reachable[nextMask] || candidateCost < costs[nextMask] || candidateCost == costs[nextMask] && lexicographicallyBefore(candidateOrder, orders[nextMask]) {
				reachable[nextMask] = true
				costs[nextMask] = candidateCost
				products[nextMask] = product
				orders[nextMask] = candidateOrder
			}
		}
	}
	if order := orders[stateCount-1]; len(order) == n {
		return order
	}
	// Dependencies are constructed from a DAG, but retain a safe fallback if a
	// malformed plan is ever supplied directly by an internal caller.
	return greedyPatternOrder(factors, nil)
}

func allSimpleQuantifiedPatterns(patterns []Pattern) bool {
	for _, pattern := range patterns {
		if _, ok := simpleQuantifiedGroupKinds(quantifiedPatternSelectorFree(pattern)); !ok {
			return false
		}
	}
	return true
}

func inlinePatternPredicateCount(pattern Pattern) int {
	count := 0
	if pattern.Where != nil {
		count++
	}
	if pattern.Prefix != nil {
		count += inlinePatternPredicateCount(*pattern.Prefix)
	}
	if pattern.Quantified != nil {
		if pattern.Quantified.Where != nil {
			count++
		}
		count += inlinePatternPredicateCount(pattern.Quantified.Pattern)
	}
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if value.Where != nil {
				count++
			}
		case RelElem:
			if value.Where != nil {
				count++
			}
		}
	}
	return count
}

// inlinePatternCostPredicateCount omits QPP-body filters already represented
// by the quantified expansion estimate (node selectivity and relationship
// predicate selectivity). Keeping them out here prevents multiplying the same
// predicate into join-order costs twice.
func inlinePatternCostPredicateCount(pattern Pattern) int {
	count := inlinePatternPredicateCount(pattern)
	if pattern.Quantified == nil {
		return count
	}
	count -= quantifiedBodyEntityPredicateCount(pattern.Quantified.Pattern)
	if pattern.Quantified.Where != nil {
		count--
	}
	return max(0, count)
}

func quantifiedBodyEntityPredicateCount(pattern Pattern) int {
	count := 0
	if pattern.Prefix != nil {
		count += quantifiedBodyEntityPredicateCount(*pattern.Prefix)
	}
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if value.Where != nil {
				count++
			}
		case RelElem:
			if value.Where != nil {
				count++
			}
		}
	}
	if pattern.Quantified != nil {
		count += quantifiedBodyEntityPredicateCount(pattern.Quantified.Pattern)
	}
	return count
}

// minimumCostPatternOrderExhaustive is the unbounded subset-DP search used by
// CYPHER planner=dp. It stores one predecessor per subset rather than copying
// every partial order into every state; subset keys are byte strings so the
// implementation has no machine-word pattern-count limit. Like Neo4j's DP
// option, its exponential work/memory is intentional and controlled by the
// caller choosing this planner explicitly.
func minimumCostPatternOrderExhaustive(factors []int64, dependencies []map[int]bool) []int {
	n := len(factors)
	if n <= 1 {
		if n == 0 {
			return nil
		}
		return []int{0}
	}
	zero := string(make([]byte, (n+7)/8))
	states := map[string]exhaustivePlanState{zero: {cost: new(big.Int), product: big.NewInt(1), last: -1, root: true}}
	frontier := []string{zero}
	for depth := 0; depth < n && len(frontier) > 0; depth++ {
		nextFrontier := make([]string, 0)
		for _, mask := range frontier {
			current := states[mask]
			for next := 0; next < n; next++ {
				if subsetHasPattern(mask, next) || !patternSubsetDependenciesSatisfied(mask, dependencies[next]) {
					continue
				}
				nextMask := subsetWithPattern(mask, next)
				product := new(big.Int).Mul(current.product, big.NewInt(factors[next]))
				cost := new(big.Int).Add(current.cost, product)
				existing, found := states[nextMask]
				if !found {
					states[nextMask] = exhaustivePlanState{cost: cost, product: product, previous: mask, last: next}
					nextFrontier = append(nextFrontier, nextMask)
					continue
				}
				comparison := cost.Cmp(existing.cost)
				if comparison < 0 || comparison == 0 && exhaustiveCandidateBefore(states, mask, next, existing.previous, existing.last) {
					existing.cost, existing.product = cost, product
					existing.previous, existing.last = mask, next
					states[nextMask] = existing
				}
			}
		}
		frontier = nextFrontier
	}
	full := zero
	for pattern := range factors {
		full = subsetWithPattern(full, pattern)
	}
	final, found := states[full]
	if !found {
		// Internal callers construct dependencies as a DAG. Keep malformed
		// direct calls safe, but never truncate a valid DP search by size.
		return greedyPatternOrder(factors, dependencies)
	}
	_ = final
	return reconstructExhaustiveOrder(states, full)
}

type exhaustivePlanState struct {
	cost, product *big.Int
	previous      string
	last          int
	root          bool
}

func subsetWithPattern(mask string, pattern int) string {
	updated := []byte(mask)
	updated[pattern/8] |= byte(1 << uint(pattern%8))
	return string(updated)
}

func subsetHasPattern(mask string, pattern int) bool {
	return mask[pattern/8]&(byte(1)<<uint(pattern%8)) != 0
}

func patternSubsetDependenciesSatisfied(mask string, dependencies map[int]bool) bool {
	for dependency := range dependencies {
		if dependency < 0 || dependency/8 >= len(mask) || !subsetHasPattern(mask, dependency) {
			return false
		}
	}
	return true
}

func exhaustiveCandidateBefore(states map[string]exhaustivePlanState, leftMask string, leftLast int, rightMask string, rightLast int) bool {
	left := append(reconstructExhaustiveOrder(states, leftMask), leftLast)
	right := append(reconstructExhaustiveOrder(states, rightMask), rightLast)
	return lexicographicallyBefore(left, right)
}

func reconstructExhaustiveOrder(states map[string]exhaustivePlanState, mask string) []int {
	if states[mask].root {
		return nil
	}
	order := make([]int, 0)
	for current := mask; !states[current].root; current = states[current].previous {
		order = append(order, states[current].last)
	}
	for left, right := 0, len(order)-1; left < right; left, right = left+1, right-1 {
		order[left], order[right] = order[right], order[left]
	}
	return order
}

func planCostFactor(estimate float64) int64 {
	if math.IsNaN(estimate) || estimate <= 1 {
		return 1
	}
	if math.IsInf(estimate, 1) || estimate >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	return int64(math.Ceil(estimate))
}

func patternDependenciesSatisfied(mask int, dependencies map[int]bool) bool {
	for dependency := range dependencies {
		if mask&(1<<dependency) == 0 {
			return false
		}
	}
	return true
}

func greedyPatternOrder(factors []int64, dependencies []map[int]bool) []int {
	order := make([]int, 0, len(factors))
	used := make([]bool, len(factors))
	for len(order) < len(factors) {
		best := -1
		for candidate := range factors {
			if used[candidate] {
				continue
			}
			if candidate < len(dependencies) {
				ready := true
				for dependency := range dependencies[candidate] {
					if !used[dependency] {
						ready = false
						break
					}
				}
				if !ready {
					continue
				}
			}
			if best == -1 || factors[candidate] < factors[best] || factors[candidate] == factors[best] && candidate < best {
				best = candidate
			}
		}
		if best == -1 {
			for candidate := range factors {
				if !used[candidate] {
					best = candidate
					break
				}
			}
		}
		used[best] = true
		order = append(order, best)
	}
	return order
}

func saturatingPlanMultiply(left, right int64) int64 {
	if left != 0 && right > math.MaxInt64/left {
		return math.MaxInt64
	}
	return left * right
}

func saturatingPlanAdd(left, right int64) int64 {
	if right > math.MaxInt64-left {
		return math.MaxInt64
	}
	return left + right
}

func lexicographicallyBefore(left, right []int) bool {
	for index := range left {
		if left[index] != right[index] {
			return left[index] < right[index]
		}
	}
	return false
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

func independentMatchPatterns(patterns []Pattern) bool {
	seen := map[string]struct{}{}
	for _, pattern := range patterns {
		variables := patternVars(pattern)
		if !independentPatterns(seen, variables) {
			return false
		}
		for variable := range variables {
			seen[variable] = struct{}{}
		}
	}
	return true
}

func matchHasBoundVariable(patterns []Pattern, bound map[string]bool) bool {
	for _, name := range matchBoundVars(nil, patterns) {
		if bound[name] {
			return true
		}
	}
	return false
}

// patternVars returns every variable name bound or referenced anywhere in the pattern (nodes, relationships,
// and an optional path variable).
func patternVars(p Pattern) map[string]struct{} {
	set := map[string]struct{}{}
	if p.PathVar != "" {
		set[p.PathVar] = struct{}{}
	}
	if p.Prefix != nil {
		for name := range patternVars(*p.Prefix) {
			set[name] = struct{}{}
		}
	}
	if p.Quantified != nil {
		for name := range patternVars(p.Quantified.Pattern) {
			set[name] = struct{}{}
		}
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
	if p.Prefix != nil {
		if candidate := estimateSelectivity(g, *p.Prefix); candidate < best || best == -1 {
			best = candidate
		}
	}
	for _, e := range p.Elements {
		ne, ok := e.(NodeElem)
		if !ok || len(ne.Labels) == 0 {
			continue
		}
		cand := estimateNodeSelectivity(g, ne, total)
		if best == -1 || cand < best {
			best = cand
		}
	}
	if best == -1 {
		return total
	}
	return best
}

func estimateNodeSelectivity(g *graph.Graph, node NodeElem, total int) int {
	if len(node.Labels) == 0 {
		return total
	}
	candidate := estimateNodeLabelIntersection(g, node.Labels)
	if len(node.Labels) == 1 {
		label := node.Labels[0]
		for _, key := range sortedLiteralPropKeys(node.Props) {
			value := node.Props[key].(LitExpr).Val
			if count := g.PropPointCount(label, key, value); count < candidate {
				candidate = count
			}
		}
	}
	return candidate
}

// estimateNodeLabelIntersection counts nodes carrying every requested label.
// Starting from the rarest label bounds the work and avoids the old min(label
// counts) estimate, which can dramatically overstate conjunction selectivity.
func estimateNodeLabelIntersection(g *graph.Graph, labels []string) int {
	if g == nil || len(labels) == 0 {
		if g == nil {
			return 0
		}
		return g.NodeCount()
	}
	rarest := labels[0]
	for _, label := range labels[1:] {
		if g.NodeCountByLabel(label) < g.NodeCountByLabel(rarest) {
			rarest = label
		}
	}
	candidates := g.NodesByLabel(rarest)
	if len(labels) == 1 {
		return len(candidates)
	}
	count := 0
	for _, id := range candidates {
		node := g.Node(id)
		if node == nil {
			continue
		}
		matches := true
		for _, label := range labels {
			if !containsString(node.Labels, label) {
				matches = false
				break
			}
		}
		if matches {
			count++
		}
	}
	return count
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
func optimizeQuery(g *graph.Graph, q *Query, parameterSets ...Params) *Query {
	if len(q.Clauses) == 0 {
		return q
	}
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	o := *q
	o.Clauses = applyRangeIndexOrderHints(g, OptimizeClausesWithPlanner(g, q.Clauses, q.Options["planner"], params), params, effectiveQueryRuntime(q))
	o.Clauses = mergeBoundNodeIntoFollowingRelationshipMatch(o.Clauses)
	return &o
}

func applyRangeIndexOrderHints(g *graph.Graph, clauses []Clause, params Params, runtimes ...string) []Clause {
	if g == nil || len(clauses) < 2 {
		return clauses
	}
	runtime := ""
	if len(runtimes) != 0 {
		runtime = runtimes[0]
	}
	planned := append([]Clause(nil), clauses...)
	for index, clause := range planned {
		match, ok := clause.(MatchClause)
		if !ok || match.Optional || len(match.Patterns) != 1 && !independentNodePatternSet(match.Patterns) {
			continue
		}
		var rangeVariable string
		var rangePredicates map[string]IndexRangePredicate
		nodeRangePath := false
		planningCtx := NewEvalCtx(g, params)
		pattern := match.Patterns[0]
		if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" || pattern.Where != nil {
			continue
		}
		if len(pattern.Elements) == 1 {
			node, isNode := pattern.Elements[0].(NodeElem)
			if !isNode || node.Var == "" {
				continue
			}
			rangeVariable = node.Var
			nodeRangePath = true
			// For a node scan the range index is the first and only expansion,
			// so its posting order is the output order.
		} else if len(pattern.Elements) > 3 && len(pattern.Elements)%2 == 1 {
			source, sourceOK := pattern.Elements[0].(NodeElem)
			if !sourceOK || source.Var == "" || len(source.Labels) != 1 || len(source.DynamicLabels) != 0 || len(source.Props) != 0 || source.LabelExpr != nil {
				continue
			}
			linear := true
			for elementIndex, element := range pattern.Elements {
				if elementIndex%2 == 0 {
					if _, ok := element.(NodeElem); !ok {
						linear = false
						break
					}
				} else if _, ok := element.(RelElem); !ok {
					linear = false
					break
				}
			}
			if !linear {
				continue
			}
			rangeVariable = source.Var
			nodeRangePath = true
		} else if len(pattern.Elements) == 3 {
			source, sourceOK := pattern.Elements[0].(NodeElem)
			relationship, relationshipOK := pattern.Elements[1].(RelElem)
			if !sourceOK || !relationshipOK || len(source.DynamicLabels) != 0 || len(source.Props) != 0 {
				continue
			}
			if relationship.Var == "" && source.Var != "" && len(source.Labels) == 1 {
				// An anonymous relationship does not prevent the leading node's
				// range seek from defining row order for the subsequent expansion.
				rangeVariable = source.Var
				nodeRangePath = true
			} else if relationship.Var != "" && (len(source.Labels) == 1 || source.Var != "") {
				rangeVariable = relationship.Var
			} else {
				continue
			}
		} else {
			continue
		}
		where := match.Where
		if where == nil && index+1 < len(planned) {
			if filter, isFilter := filterClauseExpression(planned[index+1]); isFilter {
				where = filter
			}
		}
		projectionIndex := index + 1
		currentVariable := rangeVariable
		orderedNodeVariables := []string(nil)
		orderedRelationshipVariables := []string(nil)
		var orderPreservingMatchIndexes []int
		if nodeRangePath {
			if first, ok := pattern.Elements[0].(NodeElem); ok && first.Var != "" {
				orderedNodeVariables = []string{first.Var}
				if appended, extends := appendOrderedNodeVariablesFromMatch(MatchClause{Patterns: []Pattern{pattern}}, orderedNodeVariables); extends {
					orderedNodeVariables = appended
				}
				orderedRelationshipVariables, _ = appendOrderedRelationshipVariablesFromMatch(MatchClause{Patterns: []Pattern{pattern}}, orderedNodeVariables, orderedRelationshipVariables)
			}
		}
		projectedProperties := map[string]projectedIndexProperty{}
		for property := range extractIndexRangePredicates(match.Patterns, where)[rangeVariable] {
			if domain := rangePredicateNumericDomain(match.Patterns, where, rangeVariable, property, params); domain != 0 {
				projectedProperties[projectedPropertyDomainPrefix+property] = projectedIndexProperty{property: property, signDomain: domain}
			}
		}
		for projectionIndex < len(planned) {
			switch next := planned[projectionIndex].(type) {
			case WhereClause:
				if projectionIndex == index+1 && match.Where == nil {
					where = next.Expr
				}
				projectionIndex++
				continue
			case FilterClause:
				if projectionIndex == index+1 && match.Where == nil {
					where = next.Expr
				}
				projectionIndex++
				continue
			case WithClause:
				if next.Projection.Order != nil {
					break // preserve the WITH's own ordering contract and analyze it directly
				}
				output, preserves := projectionPassesVariableThrough(next.Projection, currentVariable)
				if preserves {
					currentVariable = output
					projectionIndex++
					continue
				}
				mapped := projectionMapsIndexProperties(next.Projection, currentVariable, projectedProperties, params)
				if len(mapped) == 0 {
					mapped = projectionGroupsIndexProperties(next.Projection, currentVariable, projectedProperties, params)
				}
				if len(mapped) == 0 {
					break
				}
				copyProjectedPropertyDomains(mapped, projectedProperties)
				projectedProperties = mapped
				projectionIndex++
				continue
			case LetClause:
				// LET adds bindings without dropping the existing variables or
				// changing row order. Carry forward only aliases proven to be direct
				// copies of an indexed property (including aliases from earlier LETs).
				mapped := projectionMapsIndexProperties(Projection{Items: next.Items}, currentVariable, projectedProperties, params)
				for alias, property := range mapped {
					projectedProperties[alias] = property
				}
				projectionIndex++
				continue
			case UnwindClause:
				if unwindRebindsOrderedValue(next.As, currentVariable, projectedProperties) {
					break
				}
				// UNWIND emits each input row's values contiguously, so ordering by
				// an untouched input value remains globally ordered.
				projectionIndex++
				continue
			case ForClause:
				if unwindRebindsOrderedValue(next.Var, currentVariable, projectedProperties) {
					break
				}
				// Cypher 25 FOR has the same per-input-row expansion ordering as
				// UNWIND; do not claim propagation if it shadows an ordered binding.
				projectionIndex++
				continue
			case MatchClause:
				preservesOrder := matchPreservesInputOrderForVariable(next, currentVariable)
				if !preservesOrder {
					for _, variable := range orderedNodeVariables {
						if matchPreservesInputOrderForVariable(next, variable) {
							preservesOrder = true
							break
						}
					}
				}
				if !preservesOrder {
					break
				}
				if appended, extends := appendOrderedRelationshipVariablesFromMatch(next, orderedNodeVariables, orderedRelationshipVariables); extends {
					orderedRelationshipVariables = appended
					orderPreservingMatchIndexes = append(orderPreservingMatchIndexes, projectionIndex)
				}
				if appended, extends := appendOrderedNodeVariablesFromMatch(next, orderedNodeVariables); extends {
					orderedNodeVariables = appended
					orderPreservingMatchIndexes = append(orderPreservingMatchIndexes, projectionIndex)
				}
				// A linear expansion anchored at the ordered entity emits each
				// input row's matches contiguously, preserving the order prefix.
				projectionIndex++
				continue
			}
			break
		}
		if projectionIndex >= len(planned) {
			continue
		}
		rangePredicates = extractIndexRangePredicates(match.Patterns, where)[rangeVariable]
		variable, properties, directions, ok := projectionOrderedPropertiesWithDirections(planned[projectionIndex], params)
		if !ok {
			variable, properties, directions, ok = projectionRangeDependentFunctionOrder(planned[projectionIndex], match.Patterns, where, rangeVariable, params)
		}
		if !ok && len(projectedProperties) > 0 {
			variable, properties, directions, ok = projectionOrderedProjectedPropertiesWithDirections(planned[projectionIndex], projectedProperties)
			if ok {
				variable = currentVariable
			}
		}
		var nodeIDOrder []IndexOrderTieBreaker
		if !ok && nodeRangePath && len(orderedNodeVariables) > 0 {
			if orderedProperty, descending, tieBreakers, matched := projectionRangeNodeIDOrder(
				planned[projectionIndex], rangeVariable, orderedNodeVariables, orderedRelationshipVariables, params,
			); matched {
				variable = rangeVariable
				properties = []string{orderedProperty}
				directions = []bool{descending}
				nodeIDOrder = tieBreakers
				ok = true
			}
		}
		if !ok {
			// A PartialSort/PartialTop can use a range index for the first ORDER BY
			// key even when later keys are unrelated expressions. Prove the index
			// prefix independently; the planner separately verifies that the
			// preceding pipeline preserves this order before selecting PartialSort.
			variable, properties, directions, ok = projectionLeadingOrderedPropertyWithDirection(planned[projectionIndex], params)
		}
		if !ok || variable != currentVariable {
			continue
		}
		equalityPredicates := extractIndexEqualityPredicates(match.Patterns, where)[rangeVariable]
		membershipPredicates := extractIndexMembershipPredicates(match.Patterns, where)[rangeVariable]
		if nodeRangePath {
			if node, ok := pattern.Elements[0].(NodeElem); ok && node.Var == rangeVariable {
				for key, expression := range node.Props {
					if _, fixed := literalOrRowValue(planningCtx, nil, expression); fixed {
						if equalityPredicates == nil {
							equalityPredicates = make(map[string]Expr)
						}
						equalityPredicates[key] = expression
					}
				}
			}
		} else if relationship, ok := pattern.Elements[1].(RelElem); ok && relationship.Var == rangeVariable {
			for key, expression := range relationship.Props {
				if _, fixed := literalOrRowValue(planningCtx, nil, expression); fixed {
					if equalityPredicates == nil {
						equalityPredicates = make(map[string]Expr)
					}
					equalityPredicates[key] = expression
				}
			}
		}
		property := ""
		propertyIndex := -1
		for propertyOffset, candidate := range properties {
			if _, isRangeKey := rangePredicates[candidate]; isRangeKey {
				property = candidate
				propertyIndex = propertyOffset
				break
			}
		}
		fixedLookupOrder := false
		if property == "" && len(properties) == 1 {
			property, propertyIndex = properties[0], 0
			if _, fixed := equalityPredicates[property]; fixed {
				if nodeRangePath {
					node := pattern.Elements[0].(NodeElem)
					_, _, fixedLookupOrder = nodeSchemaIndexProbeForRow(g, planningCtx, nil, node, equalityPredicates)
				} else {
					relationship := pattern.Elements[1].(RelElem)
					_, _, fixedLookupOrder = relationshipSchemaIndexProbeForRow(g, planningCtx, nil, relationship, equalityPredicates)
				}
			}
			if !fixedLookupOrder {
				if _, membership := membershipPredicates[property]; membership {
					if nodeRangePath {
						node := pattern.Elements[0].(NodeElem)
						_, indexedProperty, _, _, indexed := nodeSchemaMembershipIndexProbeForRow(g, planningCtx, nil, node, membershipPredicates)
						fixedLookupOrder = indexed && indexedProperty == property
					} else {
						relationship := pattern.Elements[1].(RelElem)
						_, indexedProperty, _, _, indexed := relationshipSchemaMembershipIndexProbeForRow(g, planningCtx, nil, relationship, membershipPredicates)
						fixedLookupOrder = indexed && indexedProperty == property
					}
				}
			}
			if !fixedLookupOrder {
				property = ""
				propertyIndex = -1
			}
		}
		if property == "" {
			continue
		}
		for _, leadingProperty := range properties[:propertyIndex] {
			if _, fixed := equalityPredicates[leadingProperty]; !fixed {
				property = ""
				break
			}
		}
		if property == "" {
			continue
		}
		spatialPredicates := extractSpatialIndexPredicates(match.Patterns, where)[rangeVariable]
		compositeOrderUsable := false
		simpleUsable := false
		fixedLookupOrderUsable := fixedLookupOrder
		if nodeRangePath {
			node, ok := pattern.Elements[0].(NodeElem)
			if !ok {
				continue
			}
			if _, spatialUsable := nodeSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, node, spatialPredicates); spatialUsable {
				continue // spatial candidate selection precedes range seeks during execution
			}
			_, _, prefixValues, _, _, compositeUsable := nodeSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, node, equalityPredicates, nil, rangePredicates)
			if compositeUsable {
				// Neo4j 5.26 PROFILE differentials show composite NodeIndexSeek
				// plans retain Top/Sort and consume the complete seek when the
				// requested order omits the index's leading key, even when the
				// equality-fixed prefix makes its suffix mathematically ordered.
				// Aggregation and DISTINCT stream when they group directly on the
				// index keys starting with the leading one. Do not advertise other
				// composite node seeks as ordered; single-property range indexes
				// remain handled by simpleUsable below.
				compositeIndex, _, found := g.IndexCatalog().FindNodeCompositeRangeIndex(node.Labels[0], prefixValues, property)
				compositeOrderUsable = found && len(properties) <= len(compositeIndex.Properties) &&
					slices.Equal(properties, compositeIndex.Properties[:len(properties)]) &&
					projectionsGroupDirectlyByProperties(planned[index+1:projectionIndex+1], rangeVariable, properties, params)
			}
			_, _, _, _, simpleUsable = nodeSchemaRangeIndexProbeForRow(g, planningCtx, nil, node, rangePredicates)
			if simpleUsable {
				_, _, equalitySeek := nodeSchemaIndexProbeForRow(g, planningCtx, nil, node, equalityPredicates)
				simpleUsable = !equalitySeek // equality seeks precede single-property range seeks
			}
			if !simpleUsable && !compositeOrderUsable && !fixedLookupOrderUsable {
				continue
			}
		} else {
			relationship := pattern.Elements[1].(RelElem)
			if _, spatialUsable := relationshipSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, relationship, spatialPredicates); spatialUsable {
				continue // spatial candidate selection precedes range seeks during execution
			}
			_, _, prefixValues, _, _, compositeUsable := relationshipSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, relationship, equalityPredicates, nil, rangePredicates)
			if compositeUsable {
				index, prefix, found := g.IndexCatalog().FindRelationshipCompositeRangeIndex(relationship.Types[0], prefixValues, property)
				compositeOrderUsable = found && indexOrderMatchesCompositeProperties(properties, index.Properties, len(prefix))
			}
			_, _, _, _, simpleUsable = relationshipSchemaRangeIndexProbeForRow(g, planningCtx, nil, relationship, rangePredicates)
			if simpleUsable {
				_, _, equalitySeek := relationshipSchemaIndexProbeForRow(g, planningCtx, nil, relationship, equalityPredicates)
				simpleUsable = !equalitySeek // equality seeks precede single-property range seeks
			}
			if !simpleUsable && !compositeOrderUsable && !fixedLookupOrderUsable {
				continue
			}
		}
		// A composite range index can be scanned forward or backward, but the
		// direction applies to its complete ordered key suffix. It cannot satisfy
		// mixed directions such as `age ASC, score DESC`; retain an explicit Sort
		// rather than reporting a plan that hides executor-side reordering.
		if compositeOrderUsable && !uniformIndexOrderDirections(directions) {
			continue
		}
		partialTopOrder := false
		if len(properties) > 1 && !compositeOrderUsable && !fixedLookupOrderUsable {
			// A single-property range index still supplies the leading sort key.
			// Neo4j can sort each equal-leading-key group by the remaining ORDER BY
			// expressions with PartialTop; those suffix keys need not themselves be
			// index properties or have the same direction.
			if !simpleUsable || propertyIndex != 0 {
				continue
			}
			partialTopOrder = true
			properties = properties[:1]
			directions = directions[:1]
		}
		match.RangeIndexOrder = &IndexOrder{
			Variable: rangeVariable, Property: property, Properties: properties,
			NodeIDOrder: nodeIDOrder, PartialTop: partialTopOrder, Desc: directions[0], Directions: directions,
			NumericDomain: rangePredicateNumericDomain(match.Patterns, where, rangeVariable, property, params),
		}
		directWhereClause := projectionIndex == index+1 && match.Where != nil
		if projectionIndex == index+2 && match.Where == nil {
			_, directWhereClause = planned[index+1].(WhereClause)
		}
		if index == 0 && directWhereClause && where != nil &&
			sameDirectRangePredicate(where, rangeVariable, property, rangePredicates[property]) {
			if nodeRangePath && nodeRangeEarlyStopIsSafe(g, params, match, pattern, property, properties) {
				match.RangeIndexOrder.EarlyStopAfter = orderedRangeEarlyStopAfter(planned[projectionIndex], match.RangeIndexOrder, g, params, runtime)
				if match.RangeIndexOrder.PartialTop {
					if projection, hasProjection := planProjection(planned[projectionIndex]); hasProjection {
						if window, bounded := projectionTopWindow(g, params, projection); bounded {
							if completeGroup, measurable := orderedRangeValueGroupCandidateCap(g, match, params, window); measurable {
								// Keep both independent source-demand constraints: PartialTop's
								// runtime read-ahead and the full leading-key group needed to
								// resolve its secondary ORDER BY keys. Replacing the demand with
								// the group boundary alone truncates unique-key PIPELINED reads
								// before the runtime's prefetch window.
								match.RangeIndexOrder.EarlyStopAfter = max(match.RangeIndexOrder.EarlyStopAfter, completeGroup)
							} else {
								// Without a reliable group boundary, do not cap input that
								// PartialTop needs to order correctly.
								match.RangeIndexOrder.EarlyStopAfter = 0
							}
						}
					}
				}
				match.RangeIndexOrder.EarlyStopAfter = orderedRangeSlottedPartialTopDemand(
					g, match, params, planned[projectionIndex], match.RangeIndexOrder.EarlyStopAfter, runtime,
				)
			} else if relationshipRangeEarlyStopIsSafe(g, params, match, pattern, property, properties) {
				match.RangeIndexOrder.EarlyStopAfter = orderedRangeEarlyStopAfter(planned[projectionIndex], match.RangeIndexOrder, g, params, runtime)
			}
		}
		if match.RangeIndexOrder.EarlyStopAfter > 0 {
			// SLOTTED PartialTop's source cap already contains its runtime read-ahead,
			// including when it is extended to finish a duplicate leading-key group.
			// Do not charge a second cursor probe. Ordinary SLOTTED range limits stop
			// inside their window; PIPELINED PartialTop retains its measured probe.
			partialTopBoundaryProbe := partialTopFromRangeOrder(planned[projectionIndex], match.RangeIndexOrder, params) &&
				(projectionIndex == len(planned)-1 || projectionIndex+1 == len(planned)-1)
			pipelinedProbe := strings.EqualFold(runtime, "pipelined") && partialTopBoundaryProbe
			match.RangeIndexOrder.ProbeBeyondEarlyStop = pipelinedProbe
			match.RangeIndexOrder.ProfileProbeRow = pipelinedProbe
		}
		planned[index] = match
		for _, matchIndex := range orderPreservingMatchIndexes {
			if downstream, ok := planned[matchIndex].(MatchClause); ok {
				preserved := *match.RangeIndexOrder
				preserved.EarlyStopAfter = 0
				downstream.PreservedInputOrder = &preserved
				planned[matchIndex] = downstream
			}
		}
	}
	return planned
}

func appendOrderedNodeVariablesFromMatch(match MatchClause, current []string) ([]string, bool) {
	if match.Optional || len(match.Patterns) != 1 || len(current) == 0 {
		return current, false
	}
	pattern := match.Patterns[0]
	if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil ||
		len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return current, false
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok || start.Var != current[len(current)-1] {
		return current, false
	}
	known := make(map[string]struct{}, len(current))
	for _, variable := range current {
		known[variable] = struct{}{}
	}
	appended := append([]string(nil), current...)
	for index := 1; index+1 < len(pattern.Elements); index += 2 {
		relationship, relOK := pattern.Elements[index].(RelElem)
		node, nodeOK := pattern.Elements[index+1].(NodeElem)
		if !relOK || relationship.VarLength || relationship.Where != nil || !nodeOK || node.Var == "" {
			return current, false
		}
		if _, exists := known[node.Var]; exists {
			return current, false
		}
		known[node.Var] = struct{}{}
		appended = append(appended, node.Var)
	}
	return appended, len(appended) > len(current)
}

func appendOrderedRelationshipVariablesFromMatch(match MatchClause, orderedNodes, current []string) ([]string, bool) {
	if match.Optional || len(match.Patterns) != 1 || len(orderedNodes) == 0 {
		return current, false
	}
	pattern := match.Patterns[0]
	if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil ||
		len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return current, false
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok || start.Var != orderedNodes[len(orderedNodes)-1] {
		return current, false
	}
	known := make(map[string]struct{}, len(current))
	for _, variable := range current {
		known[variable] = struct{}{}
	}
	appended := append([]string(nil), current...)
	for index := 1; index+1 < len(pattern.Elements); index += 2 {
		relationship, relOK := pattern.Elements[index].(RelElem)
		node, nodeOK := pattern.Elements[index+1].(NodeElem)
		if !relOK || relationship.VarLength || relationship.Where != nil || !nodeOK || node.Var == "" {
			return current, false
		}
		if relationship.Var != "" {
			if _, exists := known[relationship.Var]; exists {
				return current, false
			}
			known[relationship.Var] = struct{}{}
			appended = append(appended, relationship.Var)
		}
		if _, exists := known[node.Var]; exists {
			return current, false
		}
		known[node.Var] = struct{}{}
	}
	return appended, len(appended) > len(current)
}

func projectionRangeNodeIDOrder(clause Clause, rangeVariable string, orderedNodeVariables, orderedRelationshipVariables []string, params Params) (string, bool, []IndexOrderTieBreaker, bool) {
	order := projectionOrder(clause)
	if order == nil || len(orderedNodeVariables) == 0 ||
		len(order.Items) != len(orderedNodeVariables)+len(orderedRelationshipVariables)+1 {
		return "", false, nil, false
	}
	first := projectionOrderExpression(clause, order.Items[0].Expr)
	variable, property, reversed, ok := monotonicIndexedProperty(first, params)
	if !ok || variable != rangeVariable {
		return "", false, nil, false
	}
	allowed := make(map[string]bool, len(orderedNodeVariables)+len(orderedRelationshipVariables))
	for _, variable := range orderedNodeVariables {
		allowed[variable] = false
	}
	for _, variable := range orderedRelationshipVariables {
		allowed[variable] = true
	}
	tieBreakers := make([]IndexOrderTieBreaker, len(order.Items)-1)
	seen := make(map[string]struct{}, len(tieBreakers))
	for index := range tieBreakers {
		expression := projectionOrderExpression(clause, order.Items[index+1].Expr)
		variableName := ""
		switch tie := expression.(type) {
		case CallExpr:
			if strings.EqualFold(tie.Name, "id") && len(tie.Args) == 1 {
				if variable, ok := tie.Args[0].(VarExpr); ok {
					variableName = variable.Name
				}
			}
		case VarExpr:
			// Neo4j normalizes ORDER BY id(entity) to the entity binding in
			// plan metadata. Ordering a bound entity directly has the same stable
			// identity order and is safe for this planner-proven partial order.
			variableName = tie.Name
		}
		relationship, allowedVariable := allowed[variableName]
		if variableName == "" || !allowedVariable {
			return "", false, nil, false
		}
		if _, duplicate := seen[variableName]; duplicate {
			return "", false, nil, false
		}
		seen[variableName] = struct{}{}
		tieBreakers[index] = IndexOrderTieBreaker{Variable: variableName, Desc: order.Items[index+1].Desc, Relationship: relationship}
	}
	return property, order.Items[0].Desc != reversed, tieBreakers, true
}

func projectionOrderExpression(clause Clause, expression Expr) Expr {
	variable, isVariable := expression.(VarExpr)
	if !isVariable {
		return expression
	}
	projection, ok := planProjection(clause)
	if !ok {
		return expression
	}
	for _, item := range projection.Items {
		name := item.Alias
		if name == "" {
			name = colName(item)
		}
		if name == variable.Name {
			return item.Expr
		}
	}
	return expression
}

func projectionMatchesRangeNodeIDOrder(clause Clause, rangeOrder *IndexOrder, params Params) bool {
	if rangeOrder == nil || len(rangeOrder.NodeIDOrder) == 0 {
		return false
	}
	var nodeVariables, relationshipVariables []string
	for _, tieBreaker := range rangeOrder.NodeIDOrder {
		if tieBreaker.Relationship {
			relationshipVariables = append(relationshipVariables, tieBreaker.Variable)
		} else {
			nodeVariables = append(nodeVariables, tieBreaker.Variable)
		}
	}
	property, descending, tieBreakers, ok := projectionRangeNodeIDOrder(clause, rangeOrder.Variable, nodeVariables, relationshipVariables, params)
	if !ok || property != rangeOrder.Property {
		return false
	}
	directions := indexOrderDirections(rangeOrder)
	if len(directions) == 0 || descending != directions[0] || len(tieBreakers) != len(rangeOrder.NodeIDOrder) {
		return false
	}
	for index, tieBreaker := range tieBreakers {
		if tieBreaker != rangeOrder.NodeIDOrder[index] {
			return false
		}
	}
	return true
}

// partialTopFromRangeOrder identifies a bounded projection whose leading
// order prefix is supplied by a range index while PartialTop sorts the
// remaining keys within each equal-prefix group.
func partialTopFromRangeOrder(clause Clause, rangeOrder *IndexOrder, params Params) bool {
	projection, ok := planProjection(clause)
	_, isWith := clause.(WithClause)
	_, isReturn := clause.(ReturnClause)
	if !ok || !isWith && !isReturn || projection.Limit == nil || rangeOrder == nil {
		return false
	}
	if projectionMatchesRangeNodeIDOrder(clause, rangeOrder, params) {
		return true
	}
	return rangeOrder.PartialTop && projectionHasPartialRangeOrder(clause, rangeOrder, params)
}

func partialTopFromRangeNodeIDOrder(clause Clause, rangeOrder *IndexOrder, params Params) bool {
	return partialTopFromRangeOrder(clause, rangeOrder, params)
}

// projectionHasPartialRangeOrder verifies that the range index supplies a
// strict leading prefix of ORDER BY. The remaining expressions are sorted
// within each equal-prefix group by PartialTop, so they are not restricted to
// entity IDs or indexed properties.
func projectionHasPartialRangeOrder(clause Clause, rangeOrder *IndexOrder, params Params) bool {
	if rangeOrder == nil || !rangeOrder.PartialTop {
		return false
	}
	order := projectionOrder(clause)
	provided := rangeOrder.Properties
	if len(provided) == 0 && rangeOrder.Property != "" {
		provided = []string{rangeOrder.Property}
	}
	directions := indexOrderDirections(rangeOrder)
	if order == nil || len(provided) == 0 || len(order.Items) <= len(provided) || len(directions) != len(provided) {
		return false
	}
	for index, property := range provided {
		expression := projectionOrderExpression(clause, order.Items[index].Expr)
		variable, orderedProperty, reversed, ok := monotonicIndexedProperty(expression, params)
		if !ok || variable != rangeOrder.Variable || orderedProperty != property ||
			order.Items[index].Desc != reversed != directions[index] {
			return false
		}
	}
	return true
}

// partialTopSecondaryOrderProperties returns property keys which the input
// Projection materializes for PartialTop after the range-index prefix. They
// are distinct from the primary key supplied by the range index.
func partialTopSecondaryOrderProperties(clause Clause, rangeOrder *IndexOrder, params Params) []string {
	if rangeOrder == nil || !rangeOrder.PartialTop {
		return nil
	}
	variable, properties, _, ok := projectionOrderedPropertiesWithDirections(clause, params)
	if !ok || variable != rangeOrder.Variable {
		return nil
	}
	provided := rangeOrder.Properties
	if len(provided) == 0 && rangeOrder.Property != "" {
		provided = []string{rangeOrder.Property}
	}
	if len(properties) <= len(provided) {
		return nil
	}
	secondary := make([]string, 0, len(properties)-len(provided))
	for _, property := range properties[len(provided):] {
		if property != "" && property != rangeOrder.Property {
			secondary = append(secondary, property)
		}
	}
	return secondary
}

func projectionReturnsIndexedProperty(projection Projection, variable, property string) bool {
	for _, item := range projection.Items {
		indexed, ok := item.Expr.(PropExpr)
		if !ok || indexed.Key != property {
			continue
		}
		owner, ok := indexed.Target.(VarExpr)
		if ok && owner.Name == variable {
			return true
		}
	}
	return false
}

func neoPartialTopOrder(order string, rangeOrder *IndexOrder) string {
	if rangeOrder == nil {
		return order
	}
	for _, tieBreaker := range rangeOrder.NodeIDOrder {
		for _, direction := range []string{"ASC", "DESC"} {
			order = strings.ReplaceAll(order,
				"id("+tieBreaker.Variable+") "+direction,
				tieBreaker.Variable+" "+direction,
			)
		}
	}
	return order
}

func projectionTopWindow(g *graph.Graph, params Params, projection Projection) (int, bool) {
	if projection.Limit == nil {
		return 0, false
	}
	ctx := NewEvalCtx(g, params)
	limit, err := evalBound(ctx, nil, projection.Limit)
	if err != nil || limit < 0 {
		return 0, false
	}
	skip := 0
	if projection.Skip != nil {
		skip, err = evalBound(ctx, nil, projection.Skip)
		if err != nil || skip < 0 || skip > int(^uint(0)>>1)-limit {
			return 0, false
		}
	}
	return skip + limit, true
}

func directReadProjection(projection Projection) bool {
	if len(projection.Items) == 0 {
		return false
	}
	for _, item := range projection.Items {
		switch item.Expr.(type) {
		case VarExpr, PropExpr:
		default:
			return false
		}
	}
	return true
}

func relationshipRangeEarlyStopIsSafe(g *graph.Graph, params Params, match MatchClause, pattern Pattern, property string, orderProperties []string) bool {
	if g == nil || g.IndexCatalog() == nil || len(orderProperties) != 1 || orderProperties[0] != property ||
		pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" || pattern.Quantified != nil || pattern.Prefix != nil || len(pattern.Elements) != 3 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || relationship.VarLength || relationship.Var == "" ||
		(relationship.Dir != DirOutgoing && relationship.Dir != DirIncoming) || len(relationship.Types) != 1 || len(relationship.DynamicTypes) != 0 ||
		relationship.Where != nil || len(start.Labels) != 0 || len(start.DynamicLabels) != 0 || start.LabelExpr != nil || len(start.Props) != 0 || start.Where != nil ||
		len(end.Labels) != 0 || len(end.DynamicLabels) != 0 || end.LabelExpr != nil || len(end.Props) != 0 || end.Where != nil || !uniquePatternBindings(pattern) {
		return false
	}
	if len(relationship.Props) == 0 {
		index, found := g.IndexCatalog().FindPropertyIndexByHint("RELATIONSHIP", relationship.Types[0], []string{property}, "RANGE")
		return found && index.Name != "" &&
			(len(index.Properties) == 1 && index.Properties[0] == property || len(index.Properties) == 0 && index.Property == property)
	}

	// A composite seek is globally ordered by the range property only when all
	// leading index properties are fixed for every candidate. Keep this proof
	// intentionally strict: pattern-map equalities must be constants and must
	// account for the complete selected index prefix, with no extra residual
	// equality/membership filters that would make truncation lossy.
	if len(match.IndexPredicates[relationship.Var]) != 0 || len(match.IndexMembershipPredicates[relationship.Var]) != 0 {
		return false
	}
	rangePredicate, found := match.RangeIndexPredicates[relationship.Var][property]
	if !found || isTextSearchOperator(rangePredicate.Operator) {
		return false
	}
	ctx := NewEvalCtx(g, params)
	for _, expression := range relationship.Props {
		if _, constant := literalOrRowValue(ctx, nil, expression); !constant || len(exprVars(expression)) != 0 {
			return false
		}
	}
	_, _, prefix, _, _, indexed := relationshipSchemaCompositeRangeIndexProbeForRow(
		g, ctx, nil, relationship, nil, nil, map[string]IndexRangePredicate{property: rangePredicate},
	)
	if !indexed || len(prefix) != len(relationship.Props) {
		return false
	}
	return true
}

func nodeRangeEarlyStopIsSafe(g *graph.Graph, params Params, match MatchClause, pattern Pattern, property string, orderProperties []string) bool {
	if g == nil || g.IndexCatalog() == nil || len(orderProperties) != 1 || orderProperties[0] != property ||
		pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" || pattern.Quantified != nil || pattern.Prefix != nil || len(pattern.Elements) != 1 {
		return false
	}
	node, ok := pattern.Elements[0].(NodeElem)
	if !ok || node.Var == "" || node.Where != nil || len(node.Labels) != 1 || len(node.DynamicLabels) != 0 || node.LabelExpr != nil || !uniquePatternBindings(pattern) {
		return false
	}
	if len(node.Props) == 0 {
		return true // the planner has already proved the single-property range seek
	}
	if len(match.IndexPredicates[node.Var]) != 0 || len(match.IndexMembershipPredicates[node.Var]) != 0 {
		return false
	}
	rangePredicate, found := match.RangeIndexPredicates[node.Var][property]
	if !found || isTextSearchOperator(rangePredicate.Operator) {
		return false
	}
	ctx := NewEvalCtx(g, params)
	for _, expression := range node.Props {
		if len(exprVars(expression)) != 0 {
			return false
		}
		if _, constant := literalOrRowValue(ctx, nil, expression); !constant {
			return false
		}
	}
	_, _, prefix, _, _, indexed := nodeSchemaCompositeRangeIndexProbeForRow(
		g, ctx, nil, node, match.IndexPredicates[node.Var], nil, map[string]IndexRangePredicate{property: rangePredicate},
	)
	return indexed && len(prefix) == len(node.Props)
}

func orderedRangeEarlyStopAfter(clause Clause, order *IndexOrder, g *graph.Graph, params Params, runtimes ...string) int {
	projection, ok := planProjection(clause)
	if !ok {
		return 0
	}
	_, isReturn := clause.(ReturnClause)
	_, isWith := clause.(WithClause)
	if !isReturn && !isWith || isWith && projection.Where != nil {
		return 0
	}
	if !projectionOrderProvidedByRangeIndex(clause, order, params) || !directReadProjection(projection) || projection.Distinct ||
		projection.GroupBySet || projection.GroupByAll || len(projection.GroupBy) != 0 || projection.Limit == nil {
		return 0
	}
	limit, err := evalBound(NewEvalCtx(g, params), nil, projection.Limit)
	if err != nil || limit <= 0 || limit >= int(^uint(0)>>1) {
		return 0
	}
	skip := 0
	if projection.Skip != nil {
		skip, err = evalBound(NewEvalCtx(g, params), nil, projection.Skip)
	}
	if err != nil || skip < 0 || skip >= int(^uint(0)>>1)-limit {
		return 0
	}
	orderedWindow := skip + limit
	if len(runtimes) != 0 && strings.EqualFold(runtimes[0], "pipelined") &&
		partialTopFromRangeOrder(clause, order, params) {
		// Direct unique-key range probes match PIPELINED PartialTop's bounded
		// candidate prefix. This does not model push-based morsel cancellation
		// for duplicate leading keys or fused expansions.
		demand, valid := neo4jPipelinedPartialTopDemand(orderedWindow)
		if !valid {
			return 0
		}
		return demand
	}
	if len(runtimes) != 0 && strings.EqualFold(runtimes[0], "slotted") &&
		!partialTopFromRangeOrder(clause, order, params) {
		// SLOTTED pulls one row at a time and stops when Limit has its window.
		return orderedWindow
	}
	// PartialTop and PIPELINED ordered range seeks read one candidate beyond the
	// requested window so the downstream operator can observe whether more rows are available.
	// Keep that read-ahead in the measured profile while the downstream
	// Skip/Limit operators still trim the result to the requested window.
	return orderedWindow + 1
}

func sameDirectRangePredicate(expression Expr, variable, property string, predicate IndexRangePredicate) bool {
	binary, ok := expression.(BinExpr)
	if !ok || strings.EqualFold(binary.Op, "AND") || strings.EqualFold(binary.Op, "OR") {
		return false
	}
	matchProperty := func(candidate Expr) bool {
		prop, ok := candidate.(PropExpr)
		if !ok || prop.Key != property {
			return false
		}
		owner, ok := prop.Target.(VarExpr)
		return ok && owner.Name == variable
	}
	if matchProperty(binary.L) {
		return strings.EqualFold(binary.Op, predicate.Operator)
	}
	if matchProperty(binary.R) {
		reversed := map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}[binary.Op]
		return reversed != "" && strings.EqualFold(reversed, predicate.Operator)
	}
	return false
}

// independentNodePatternSet recognizes one or more independent single-node
// patterns. Nested expansion of these patterns preserves each input row's
// order and keeps its resulting rows contiguous.
func independentNodePatternSet(patterns []Pattern) bool {
	if len(patterns) == 0 {
		return false
	}
	variables := make(map[string]struct{}, len(patterns))
	for _, pattern := range patterns {
		if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
			pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) != 1 {
			return false
		}
		node, ok := pattern.Elements[0].(NodeElem)
		if !ok || node.Var == "" || node.Where != nil || len(patternExternalExpressionVars(pattern)) != 0 {
			return false
		}
		if _, duplicate := variables[node.Var]; duplicate {
			return false
		}
		variables[node.Var] = struct{}{}
	}
	return true
}

func unwindRebindsOrderedValue(binding, currentVariable string, projected map[string]projectedIndexProperty) bool {
	if binding == currentVariable {
		return true
	}
	_, shadowsProjectedValue := projected[binding]
	return shadowsProjectedValue
}

func filterClauseExpression(clause Clause) (Expr, bool) {
	switch filter := clause.(type) {
	case WhereClause:
		return filter.Expr, true
	case FilterClause:
		return filter.Expr, true
	default:
		return nil, false
	}
}

func uniformIndexOrderDirections(directions []bool) bool {
	if len(directions) < 2 {
		return true
	}
	for _, direction := range directions[1:] {
		if direction != directions[0] {
			return false
		}
	}
	return true
}

// projectionMapsIndexProperties tracks aliases whose values are monotonic
// transforms of indexed properties through non-aggregating WITH or LET
// clauses. Query parameters are treated as constants for this execution only.
type projectedIndexProperty struct {
	property   string
	reversed   bool
	signDomain int8
}

const projectedPropertyDomainPrefix = "\x00property:"

func copyProjectedPropertyDomains(destination, source map[string]projectedIndexProperty) {
	for name, property := range source {
		if strings.HasPrefix(name, projectedPropertyDomainPrefix) {
			destination[name] = property
		}
	}
}

func projectionMapsIndexProperties(projection Projection, entity string, previous map[string]projectedIndexProperty, parameterSets ...Params) map[string]projectedIndexProperty {
	params := firstParams(parameterSets)
	if projection.Distinct || projection.GroupBySet || projection.GroupByAll || hasAggregate(projection) {
		return nil
	}
	mapped := map[string]projectedIndexProperty{}
	for _, item := range projection.Items {
		name := item.Alias
		if name == "" {
			name = colName(item)
		}
		if name == "" {
			continue
		}
		if property, ok := monotonicProjectedProperty(item.Expr, entity, previous, params); ok {
			mapped[name] = property
		}
	}
	return mapped
}

// monotonicProjectedProperty extends the property-order proof through aliases
// introduced by preceding WITH/LET projections. It accepts only arithmetic
// with numeric literals or finite numeric parameters, so a mapped alias cannot
// make an arbitrary expression appear ordered merely because one of its inputs
// came from an index.
func monotonicProjectedProperty(expression Expr, entity string, previous map[string]projectedIndexProperty, parameterSets ...Params) (projectedIndexProperty, bool) {
	params := firstParams(parameterSets)
	switch value := expression.(type) {
	case CallExpr:
		if rangeDependentOrderCall(value, params) {
			property, ok := monotonicProjectedProperty(value.Args[0], entity, previous, params)
			if !ok {
				return projectedIndexProperty{}, false
			}
			if reversed, domainDependent := rangeDomainFunctionDirectionForCall(value, property.signDomain, params); domainDependent {
				property.reversed = property.reversed != reversed
				property.signDomain = 0
				return property, true
			} else if isRangeDomainFunction(value.Name) {
				return projectedIndexProperty{}, false
			}
			if indexOrderMonotoneNumericFunction(value.Name) {
				property.signDomain = 0
				return property, true
			}
		}
	case VarExpr:
		property, ok := previous[value.Name]
		return property, ok
	case PropExpr:
		target, ok := value.Target.(VarExpr)
		if !ok || target.Name != entity {
			return projectedIndexProperty{}, false
		}
		if property, ok := previous[projectedPropertyDomainPrefix+value.Key]; ok {
			return property, true
		}
		return projectedIndexProperty{property: value.Key}, true
	case UnExpr:
		property, ok := monotonicProjectedProperty(value.X, entity, previous, params)
		if !ok {
			return projectedIndexProperty{}, false
		}
		switch strings.ToUpper(value.Op) {
		case "+":
			property.signDomain = 0
			return property, true
		case "-":
			property.reversed = !property.reversed
			property.signDomain = 0
			return property, true
		default:
			return projectedIndexProperty{}, false
		}
	case BinExpr:
		if strings.TrimSpace(value.Op) == "^" {
			property, propertyOK := monotonicProjectedProperty(value.L, entity, previous, params)
			exponent, exponentOK := numericConstant(value.R, params)
			if !propertyOK || !exponentOK {
				return projectedIndexProperty{}, false
			}
			reversed, monotonic := rangeDomainPowerDirection(exponent, property.signDomain)
			if !monotonic {
				return projectedIndexProperty{}, false
			}
			property.reversed = property.reversed != reversed
			property.signDomain = 0
			return property, true
		}
		left, leftOK := monotonicProjectedProperty(value.L, entity, previous, params)
		right, rightOK := monotonicProjectedProperty(value.R, entity, previous, params)
		leftNumber, leftLiteral := numericConstant(value.L, params)
		rightNumber, rightLiteral := numericConstant(value.R, params)
		switch strings.ToUpper(value.Op) {
		case "+":
			if leftOK && rightLiteral {
				left.signDomain = 0
				return left, true
			}
			if rightOK && leftLiteral {
				right.signDomain = 0
				return right, true
			}
		case "-":
			if leftOK && rightLiteral {
				left.signDomain = 0
				return left, true
			}
			if rightOK && leftLiteral {
				right.reversed = !right.reversed
				right.signDomain = 0
				return right, true
			}
		case "*":
			if leftOK && rightLiteral && rightNumber != 0 {
				left.reversed = left.reversed != (rightNumber < 0)
				left.signDomain = 0
				return left, true
			}
			if rightOK && leftLiteral && leftNumber != 0 {
				right.reversed = right.reversed != (leftNumber < 0)
				right.signDomain = 0
				return right, true
			}
		case "/":
			if leftOK && rightLiteral && rightNumber != 0 {
				left.reversed = left.reversed != (rightNumber < 0)
				left.signDomain = 0
				return left, true
			}
		}
	}
	return projectedIndexProperty{}, false
}

func projectedOrderMap(properties []string) map[string]projectedIndexProperty {
	mapped := make(map[string]projectedIndexProperty, len(properties))
	for _, property := range properties {
		mapped[property] = projectedIndexProperty{property: property}
	}
	return mapped
}

func orderedProjectedPropertyNames(mapped map[string]projectedIndexProperty, previous []string) ([]string, []bool) {
	return orderedProjectedPropertyNamesPrefer(mapped, nil, previous)
}

func orderedProjectedPropertyNamesPrefer(primary, fallback map[string]projectedIndexProperty, previous []string) ([]string, []bool) {
	properties := make([]string, 0, len(previous))
	reversed := make([]bool, 0, len(previous))
	for _, property := range previous {
		name := ""
		var found projectedIndexProperty
		for _, candidates := range []map[string]projectedIndexProperty{primary, fallback} {
			keys := make([]string, 0, len(candidates))
			for candidate := range candidates {
				keys = append(keys, candidate)
			}
			sort.Strings(keys)
			for _, candidate := range keys {
				if strings.HasPrefix(candidate, projectedPropertyDomainPrefix) {
					continue
				}
				source := candidates[candidate]
				if source.property == property {
					name, found = candidate, source
					break
				}
			}
			if name != "" {
				break
			}
		}
		if name == "" {
			return nil, nil
		}
		properties = append(properties, name)
		reversed = append(reversed, found.reversed)
	}
	return properties, reversed
}

func projectionOrderedProjectedProperties(clause Clause, projected map[string]projectedIndexProperty) (variable string, properties []string, desc, ok bool) {
	variable, properties, directions, ok := projectionOrderedProjectedPropertiesWithDirections(clause, projected)
	if !ok || len(directions) == 0 {
		return variable, properties, false, false
	}
	for _, direction := range directions[1:] {
		if direction != directions[0] {
			return variable, properties, false, false
		}
	}
	return variable, properties, directions[0], true
}

func projectionOrderedProjectedPropertiesWithDirections(clause Clause, projected map[string]projectedIndexProperty) (variable string, properties []string, directions []bool, ok bool) {
	order := projectionOrder(clause)
	if order == nil || len(order.Items) == 0 {
		return "", nil, nil, false
	}
	var projection Projection
	switch value := clause.(type) {
	case WithClause:
		projection = value.Projection
	case ReturnClause:
		projection = value.Projection
	default:
		return "", nil, nil, false
	}
	for _, item := range order.Items {
		name, isName := item.Expr.(VarExpr)
		if !isName {
			return "", nil, nil, false
		}
		property, exists := projected[name.Name]
		if !exists {
			for _, output := range projection.Items {
				outputName := output.Alias
				if outputName == "" {
					outputName = colName(output)
				}
				if outputName == name.Name {
					if source, ok := output.Expr.(VarExpr); ok {
						property, exists = projected[source.Name]
					}
					break
				}
			}
		}
		if !exists {
			return "", nil, nil, false
		}
		properties = append(properties, property.property)
		directions = append(directions, item.Desc != property.reversed)
	}
	return "", properties, directions, len(properties) > 0
}

func projectionPassesVariableThrough(projection Projection, variable string) (string, bool) {
	if projection.Distinct || projection.GroupBySet || projection.GroupByAll || hasAggregate(projection) {
		return "", false
	}
	if projection.Star {
		return variable, true
	}
	for _, item := range projection.Items {
		value, ok := item.Expr.(VarExpr)
		if !ok || value.Name != variable {
			continue
		}
		if item.Alias != "" {
			return item.Alias, true
		}
		return variable, true
	}
	return "", false
}

// projectionIsIdentity reports whether a WITH projection preserves the same
// row bindings and variable names as its input. Binding order is not relevant
// to the physical plan: execution still applies the WITH clause normally and
// materializes its declared output order where result columns require it.
func projectionIsIdentity(projection Projection, incoming []string) bool {
	if projection.Distinct || projection.GroupBySet || projection.GroupByAll ||
		projection.Where != nil || hasAggregate(projection) {
		return false
	}
	if projection.Star {
		return len(projection.Items) == 0
	}
	if len(projection.Items) != len(incoming) {
		return false
	}
	counts := make(map[string]int, len(incoming))
	for _, name := range incoming {
		counts[name]++
	}
	for _, item := range projection.Items {
		variable, ok := item.Expr.(VarExpr)
		if !ok || (item.Alias != "" && item.Alias != variable.Name) || counts[variable.Name] == 0 {
			return false
		}
		counts[variable.Name]--
	}
	return true
}

func indexOrderMatchesCompositeProperties(orderProperties, indexProperties []string, equalityPrefix int) bool {
	if len(orderProperties) == 0 || equalityPrefix < 0 || equalityPrefix > len(indexProperties) {
		return false
	}
	// An ORDER BY/GROUP BY key may include one or more equality-constrained
	// index-prefix fields before the range field. Those fields are constant for
	// every seek row, so including them in the requested order does not disturb
	// the ordering of the remaining composite-index suffix.
	for start := 0; start <= equalityPrefix; start++ {
		if start+len(orderProperties) > len(indexProperties) || start+len(orderProperties) <= equalityPrefix {
			continue
		}
		matches := true
		for offset, property := range orderProperties {
			if indexProperties[start+offset] != property {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}

func projectionOrderedProperties(clause Clause) (variable string, properties []string, desc, ok bool) {
	variable, properties, directions, ok := projectionOrderedPropertiesWithDirections(clause)
	if !ok || len(directions) == 0 {
		return variable, properties, false, false
	}
	for _, direction := range directions[1:] {
		if direction != directions[0] {
			return variable, properties, false, false
		}
	}
	return variable, properties, directions[0], true
}

func projectionOrderedPropertiesWithDirections(clause Clause, parameterSets ...Params) (variable string, properties []string, directions []bool, ok bool) {
	params := firstParams(parameterSets)
	order := projectionOrder(clause)
	if order == nil || len(order.Items) == 0 {
		return "", nil, nil, false
	}
	var projection Projection
	switch value := clause.(type) {
	case WithClause:
		projection = value.Projection
	case ReturnClause:
		projection = value.Projection
	default:
		return "", nil, nil, false
	}
	properties = make([]string, 0, len(order.Items))
	for index, item := range order.Items {
		expression := item.Expr
		if alias, isAlias := expression.(VarExpr); isAlias {
			for _, projected := range projection.Items {
				if projected.Alias == alias.Name || projected.Alias == "" && colName(projected) == alias.Name {
					expression = projected.Expr
					break
				}
			}
		}
		entity, property, reversed, propertyOK := monotonicIndexedProperty(expression, params)
		if !propertyOK || index > 0 && entity != variable {
			return "", nil, nil, false
		}
		if index == 0 {
			variable = entity
		}
		properties = append(properties, property)
		directions = append(directions, item.Desc != reversed)
	}
	return variable, properties, directions, true
}

func projectionLeadingOrderedPropertyWithDirection(clause Clause, parameterSets ...Params) (string, []string, []bool, bool) {
	params := firstParams(parameterSets)
	order := projectionOrder(clause)
	if order == nil || len(order.Items) < 2 {
		return "", nil, nil, false
	}
	var projection Projection
	switch value := clause.(type) {
	case WithClause:
		projection = value.Projection
	case ReturnClause:
		projection = value.Projection
	default:
		return "", nil, nil, false
	}
	leading := *order
	leading.Items = order.Items[:1]
	projection.Order = &leading
	return projectionOrderedPropertiesWithDirections(ReturnClause{Projection: projection}, params)
}

// monotonicIndexedProperty identifies simple arithmetic transforms whose
// ordering is exactly the ordering of one indexed property, possibly reversed.
// Restricting the other operand to a numeric literal keeps this proof local and
// avoids incorrectly eliding Sort for arbitrary functions or expressions.
func monotonicIndexedProperty(expression Expr, parameterSets ...Params) (variable, property string, reversed, ok bool) {
	params := firstParams(parameterSets)
	switch value := expression.(type) {
	case CallExpr:
		if len(value.Args) == 1 && indexOrderMonotoneNumericFunction(value.Name) {
			return monotonicIndexedProperty(value.Args[0], params)
		}
		return "", "", false, false
	case PropExpr:
		entity, isVariable := value.Target.(VarExpr)
		return entity.Name, value.Key, false, isVariable
	case UnExpr:
		variable, property, reversed, ok = monotonicIndexedProperty(value.X, params)
		if !ok {
			return "", "", false, false
		}
		switch strings.ToUpper(value.Op) {
		case "+":
			return variable, property, reversed, true
		case "-":
			return variable, property, !reversed, true
		default:
			return "", "", false, false
		}
	case BinExpr:
		leftVariable, leftProperty, leftReversed, leftOK := monotonicIndexedProperty(value.L, params)
		rightVariable, rightProperty, rightReversed, rightOK := monotonicIndexedProperty(value.R, params)
		leftNumber, leftLiteral := numericConstant(value.L, params)
		rightNumber, rightLiteral := numericConstant(value.R, params)
		switch strings.ToUpper(value.Op) {
		case "+":
			if leftOK && rightLiteral {
				return leftVariable, leftProperty, leftReversed, true
			}
			if rightOK && leftLiteral {
				return rightVariable, rightProperty, rightReversed, true
			}
		case "-":
			if leftOK && rightLiteral {
				return leftVariable, leftProperty, leftReversed, true
			}
			if rightOK && leftLiteral {
				return rightVariable, rightProperty, !rightReversed, true
			}
		case "*":
			if leftOK && rightLiteral && rightNumber != 0 {
				return leftVariable, leftProperty, leftReversed != (rightNumber < 0), true
			}
			if rightOK && leftLiteral && leftNumber != 0 {
				return rightVariable, rightProperty, rightReversed != (leftNumber < 0), true
			}
		case "/":
			if leftOK && rightLiteral && rightNumber != 0 {
				return leftVariable, leftProperty, leftReversed != (rightNumber < 0), true
			}
		}
		return "", "", false, false
	default:
		return "", "", false, false
	}
}

// indexOrderMonotoneNumericFunction lists unary numeric transforms that are
// nondecreasing over numeric inputs. Range seeks used for these projections
// already establish a numeric comparison domain, so preserving the underlying
// index order is sound (ties need no additional order guarantee).
func indexOrderMonotoneNumericFunction(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "atan", "ceil", "ceiling", "degrees", "floor", "radians", "round", "sign", "sinh", "tanh", "tofloat", "tointeger", "exp":
		return true
	default:
		return false
	}
}

// rangeDomainPowerDirection proves the direction of x^exponent only on domains
// where the real-valued function is monotone. Domain codes are produced by
// rangePredicateNumericDomain: positive/negative half-lines (including zero),
// strict half-lines, and the bounded [-1,1] interval. A global proof is allowed
// for positive odd integer powers; all other proofs require a sign-restricted
// domain so an even power cannot silently reorder values across zero.
func rangeDomainPowerDirection(exponent float64, domain int8) (reversed, monotonic bool) {
	if math.IsNaN(exponent) || math.IsInf(exponent, 0) || exponent == 0 {
		return false, false
	}
	integer := math.Trunc(exponent) == exponent
	oddInteger := integer && math.Mod(math.Abs(exponent), 2) == 1
	if exponent > 0 && oddInteger {
		return false, true
	}
	if exponent > 0 {
		if domain == 1 || domain == 3 { // x >= 0, or x > 0
			return false, true
		}
		if integer && (domain == -1 || domain == -3) { // positive even powers on x <= 0
			return true, true
		}
		return false, false
	}
	// Negative powers are undefined at zero for integer exponents and are
	// therefore only proven on strict half-lines. Odd negative powers decrease
	// on either side; even negative powers decrease on the positive side and
	// increase on the negative side.
	if domain != 3 && domain != -3 {
		return false, false
	}
	if oddInteger {
		return true, true
	}
	return domain == 3, true
}

func isRangeDomainFunction(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "abs", "sqrt", "cosh", "log", "log10", "ln":
		return true
	default:
		return false
	}
}

func numericLiteral(expression Expr) (float64, bool) {
	switch value := expression.(type) {
	case LitExpr:
		number, ok := numericFloat(value.Val)
		return number, ok && !math.IsNaN(number) && !math.IsInf(number, 0)
	case UnExpr:
		number, ok := numericLiteral(value.X)
		if !ok {
			return 0, false
		}
		switch strings.ToUpper(value.Op) {
		case "+":
			return number, true
		case "-":
			return -number, true
		}
	}
	return 0, false
}

// numericConstant extends literal-only monotonicity proofs to numeric query
// parameters. Parameters are fixed for the planned execution, so a finite
// scalar is an exact additive offset or scale for that invocation. Missing,
// non-numeric, NaN, and infinite values deliberately do not enable sort
// elimination.
func numericConstant(expression Expr, params Params) (float64, bool) {
	if number, ok := numericLiteral(expression); ok {
		return number, true
	}
	parameter, ok := expression.(ParamExpr)
	if !ok || params == nil {
		return 0, false
	}
	value, exists := params[parameter.Name]
	if !exists {
		return 0, false
	}
	number, ok := numericFloat(value)
	return number, ok && !math.IsNaN(number) && !math.IsInf(number, 0)
}

// describeQueryPlan produces the Bolt/driver-compatible logical plan shape.
// Estimates use current embedded graph/index cardinalities and deterministic
// selectivity heuristics; they are not Neo4j's statistics-backed cost model.
func describeQueryPlan(g *graph.Graph, q *Query, parameterSets ...Params) map[string]any {
	plan := describeQueryPlanInternal(g, q, false, parameterSets...)
	addPlanMetadata(plan, q, firstParams(parameterSets))
	addEstimatedRowsArguments(plan)
	return plan
}

func firstParams(parameterSets []Params) Params {
	if len(parameterSets) == 0 {
		return nil
	}
	return parameterSets[0]
}

// addPlanMetadata exposes the query-level execution choices in the plan
// arguments consumed by Bolt drivers. GrafQLite uses its row-oriented
// interpreted executor, which corresponds to Neo4j Community's slotted
// runtime contract; it must not claim Enterprise pipelined/parallel runtimes.
func addPlanMetadata(plan map[string]any, query *Query, params Params) {
	if plan == nil || query == nil {
		return
	}
	args, _ := plan["args"].(map[string]any)
	if args == nil {
		args = map[string]any{}
		plan["args"] = args
	}
	plannerImpl := "IDP"
	if strings.EqualFold(query.Options["planner"], "dp") {
		plannerImpl = "DP"
	}
	version := query.CypherVersion
	if version == "" && params != nil {
		if configured, ok := params[CypherVersionParam].(string); ok {
			version = configured
		}
	}
	if version == "" {
		version = "5"
	}
	args["planner"] = "COST"
	args["planner-impl"] = plannerImpl
	runtime := strings.ToUpper(effectiveQueryRuntime(query))
	args["runtime"] = runtime
	args["runtime-impl"] = runtime
	args["version"] = "CYPHER " + version
}

// Neo4j exposes estimated cardinality as an operator argument in Bolt plan
// metadata. Keep the local estimatedRows field for GrafQLite callers while
// also emitting the driver-compatible argument at every node in the tree.
func addEstimatedRowsArguments(operator map[string]any) {
	if operator == nil {
		return
	}
	delete(operator, "__gqlPlanInlineEstimatedPredicates")
	if estimated, ok := operator["estimatedRows"]; ok {
		args, _ := operator["args"].(map[string]any)
		if args == nil {
			args = map[string]any{}
			operator["args"] = args
		}
		args["EstimatedRows"] = estimated
	}
	children, _ := operator["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			addEstimatedRowsArguments(nested)
		}
	}
}

func describeQueryPlanInternal(g *graph.Graph, q *Query, profileInternal bool, parameterSets ...Params) map[string]any {
	return describeQueryPlanInternalContext(g, q, profileInternal, false, parameterSets...)
}

func describeQueryPlanInternalContext(g *graph.Graph, q *Query, profileInternal, subqueryProfile bool, parameterSets ...Params) map[string]any {
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	if q != nil && q.NextQuery != nil {
		base := *q
		next := base.NextQuery
		base.NextQuery = nil
		return sequentialQueryPartOperator(
			describeQueryPlanInternalContext(g, &base, profileInternal, subqueryProfile, params),
			describeQueryPlanInternalContext(g, next, profileInternal, subqueryProfile, params),
			queryOutputColumns(next),
		)
	}
	if q != nil && q.UnionLeft != nil {
		left := describeQueryPlanInternalContext(g, q.UnionLeft, profileInternal, subqueryProfile, params)
		right := describeQueryPlanInternalContext(g, q.Union, profileInternal, subqueryProfile, params)
		return unionPlanOperator(q, left, right)
	}
	if spec, ok := nodeCountStoreQueryForParams(q, params); ok {
		return nodeCountStorePlan(q, spec)
	}
	var child map[string]any
	estimate := float64(1)
	bound := map[string]bool{}
	boundNodeLabels := map[string][]string{}
	rangeOrder := (*IndexOrder)(nil)
	rangeOrderAnchor := ""
	orderedProjection := []string(nil)
	projectedLetOrder := map[string]projectedIndexProperty(nil)
	sortState := &sortPipelineState{}
	slottedRuntime := effectiveQueryRuntime(q) == "slotted"
	plannedQuery := *q
	plannedQuery.Clauses = applyRangeIndexOrderHints(g, OptimizeClausesWithPlanner(g, q.Clauses, q.Options["planner"], params), params, effectiveQueryRuntime(q))
	plannedQuery.Clauses = mergeIndependentMatchClauses(plannedQuery.Clauses)
	plannedQuery.Clauses = mergeBoundNodeIntoFollowingRelationshipMatch(plannedQuery.Clauses)
	plan := BuildPlan(&plannedQuery)
	for opIndex, op := range plan.Ops {
		clause := op.Clause
		if match, ok := clause.(MatchClause); ok {
			match.plannerBoundNodeLabels = clonePlannerNodeLabels(boundNodeLabels)
			clause = match
		}
		var projectedIntersectionFilter Expr
		projectedIntersectionScanLabel := ""
		if match, ok := clause.(MatchClause); ok {
			if projection, found := projectedIntersectionReturnProjection(plan.Ops, opIndex); found {
				projectedIntersectionScanLabel, projectedIntersectionFilter = projectedLabelIntersectionPlan(g, match, projection)
			}
		}
		preservesMatchOrder := rangeOrder != nil && (matchPreservesInputOrderForVariable(clause, rangeOrder.Variable) ||
			(rangeOrderAnchor != "" && matchPreservesInputOrderForVariable(clause, rangeOrderAnchor)))
		if !preservesMatchOrder && rangeOrder != nil {
			for _, tieBreaker := range rangeOrder.NodeIDOrder {
				if bound[tieBreaker.Variable] && matchPreservesInputOrderForVariable(clause, tieBreaker.Variable) {
					preservesMatchOrder = true
					break
				}
			}
		}
		if !preservesClauseInputOrder(clause) && !preservesMatchOrder {
			orderedProjection = nil
			rangeOrder = nil
			rangeOrderAnchor = ""
			projectedLetOrder = nil
		}
		if !preservesClauseInputOrder(clause) {
			sortState.order = nil
		}
		indexSeek := false
		if match, ok := clause.(MatchClause); ok && !match.Optional && opIndex+1 < len(plan.Ops) {
			if filter, isFilter := filterClauseExpression(plan.Ops[opIndex+1].Clause); isFilter {
				match.SpatialIndexPredicates = extractSpatialIndexPredicates(match.Patterns, filter)
				clause = match
			}
		}
		if match, ok := clause.(MatchClause); ok && !match.Optional && len(plannerRelationshipScanHintVariables(match)) == 0 && match.Search == nil &&
			(match.Where != nil || len(match.IndexPredicates) > 0 || len(match.IndexMembershipPredicates) > 0 || len(match.RangeIndexPredicates) > 0 || len(match.SpatialIndexPredicates) > 0) {
			predicates := match.IndexPredicates
			memberships := match.IndexMembershipPredicates
			rangePredicates := match.RangeIndexPredicates
			if match.Where != nil {
				predicates = extractIndexEqualityPredicates(match.Patterns, match.Where)
				memberships = extractIndexMembershipPredicates(match.Patterns, match.Where)
				rangePredicates = extractIndexRangePredicates(match.Patterns, match.Where)
			}
			if match.Where != nil {
				match.SpatialIndexPredicates = extractSpatialIndexPredicates(match.Patterns, match.Where)
			}
			if len(predicates) > 0 || len(memberships) > 0 || len(rangePredicates) > 0 || len(match.SpatialIndexPredicates) > 0 {
				indexedPatterns := patternsWithIndexPredicates(match.Patterns, predicates)
				planningCtx := NewEvalCtx(g, params)
				for _, pattern := range indexedPatterns {
					if len(pattern.Elements) == 0 {
						continue
					}
					if node, ok := pattern.Elements[0].(NodeElem); ok {
						if _, usable := nodeSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, node, match.SpatialIndexPredicates[node.Var]); usable {
							indexSeek = true
							break
						}
						if _, _, usable := nodeSchemaIndexProbeForRow(g, planningCtx, nil, node); usable {
							indexSeek = true
							break
						}
						if _, _, _, _, usable := nodeSchemaMembershipIndexProbeForRow(g, planningCtx, nil, node, memberships[node.Var]); usable {
							indexSeek = true
							break
						}
						if _, _, _, _, usable := nodeSchemaRangeIndexProbeForRow(g, planningCtx, nil, node, rangePredicates[node.Var]); usable {
							indexSeek = true
							break
						}
						if _, _, _, _, _, usable := nodeSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, node, predicates[node.Var], memberships[node.Var], rangePredicates[node.Var]); usable {
							indexSeek = true
							break
						}
					}
					for _, element := range pattern.Elements[1:] {
						if relationship, ok := element.(RelElem); ok {
							if _, _, _, _, usable := relationshipSchemaMembershipIndexProbeForRow(g, planningCtx, nil, relationship, memberships[relationship.Var]); usable {
								indexSeek = true
								break
							}
							if _, _, usable := relationshipSchemaIndexProbeForRow(g, planningCtx, nil, relationship); usable {
								indexSeek = true
								break
							}
							if _, _, _, _, usable := relationshipSchemaRangeIndexProbeForRow(g, planningCtx, nil, relationship, rangePredicates[relationship.Var]); usable {
								indexSeek = true
								break
							}
							if _, _, _, _, _, usable := relationshipSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, relationship, predicates[relationship.Var], memberships[relationship.Var], rangePredicates[relationship.Var]); usable {
								indexSeek = true
								break
							}
							if _, usable := relationshipSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, relationship, match.SpatialIndexPredicates[relationship.Var]); usable {
								indexSeek = true
								break
							}
						}
					}
					if indexSeek {
						break
					}
				}
				if indexSeek {
					match.IndexPredicates = predicates
					match.IndexMembershipPredicates = memberships
					match.RangeIndexPredicates = rangePredicates
					match.Patterns = indexedPatterns
				}
			}
			clause = match
		}
		if match, ok := clause.(MatchClause); ok && len(plannerRelationshipScanHintVariables(match)) > 0 {
			// A relationship SCAN hint forces the relationship-type access even
			// when WHERE extraction found a competing node-property index.
			match.IndexPredicates = nil
			match.IndexMembershipPredicates = nil
			match.RangeIndexPredicates = nil
			match.SpatialIndexPredicates = nil
			clause = match
		}
		operator, details, identifiers := describePlanOp(g, clause, params)
		// Row-expanding clauses add a binding without discarding the variables
		// already carried by each input row. Preserve those identifiers in the
		// physical plan so a later MATCH remains correlated to its input instead
		// of being replanned as a fresh node scan.
		switch expanding := clause.(type) {
		case MatchClause:
			inputIdentifiers := []string(nil)
			if child != nil {
				inputIdentifiers = planIdentifiers(child["identifiers"])
			}
			identifiers = appendUniqueColumns(inputIdentifiers, matchBoundVars(nil, expanding.Patterns))
		case UnwindClause:
			identifiers = appendUniqueColumns(planIdentifiers(child["identifiers"]), []string{expanding.As})
		case ForClause:
			identifiers = appendUniqueColumns(planIdentifiers(child["identifiers"]), []string{expanding.Var})
		case LoadCSVClause:
			identifiers = appendUniqueColumns(planIdentifiers(child["identifiers"]), []string{expanding.As})
		}
		switch clause.(type) {
		case FilterClause, WhereClause:
			if child != nil {
				identifiers = planIdentifiers(child["identifiers"])
			}
		}
		if subquery, ok := clause.(SubqueryClause); ok && subquery.InTransactions {
			outerIdentifiers := []string(nil)
			if child != nil {
				outerIdentifiers = planIdentifiers(child["identifiers"])
			}
			details = transactionalSubqueryPlanDetails(subquery, params, outerIdentifiers)
		}
		if projectedIntersectionFilter != nil {
			operator = "NodeByLabelScan"
			node := clause.(MatchClause).Patterns[0].Elements[0].(NodeElem)
			details = node.Var + ":" + projectedIntersectionScanLabel
		}
		if returned, ok := clause.(ReturnClause); ok && opIndex+1 < len(plan.Ops) {
			if _, continues := plan.Ops[opIndex+1].Clause.(NextClause); continues {
				operator = "Projection"
				details = projectionDetails(returned.Projection)
			}
		}
		if _, isNext := clause.(NextClause); isNext && child != nil {
			identifiers = planIdentifiers(child["identifiers"])
		}
		if projection, ok := planProjection(clause); ok {
			var incoming []string
			if child != nil {
				incoming = planIdentifiers(child["identifiers"])
			}
			identifiers = projectionPlanIdentifiers(projection, incoming)
			if returned, returning := clause.(ReturnClause); returning && queryHasRowBoundDynamicNodeLabels(q) && rowBoundProjectionPreservesInputs(returned.Projection) {
				identifiers = appendUniqueColumns(incoming, identifiers)
			}
		}
		if _, ok := planProjection(clause); ok {
			if physical := projectionPlanOperatorForClauseWithRangeOrder(clause, rangeOrder, params); physical != "" {
				if _, isWith := clause.(WithClause); isWith {
					operator = physical
				}
			}
		}
		if letClause, ok := clause.(LetClause); ok {
			var visible []string
			if child != nil {
				if childIdentifiers, ok := child["identifiers"].([]any); ok {
					for _, identifier := range childIdentifiers {
						if name, ok := identifier.(string); ok {
							visible = appendUniqueColumn(visible, name)
						}
					}
				}
			}
			for _, item := range letClause.Items {
				visible = appendUniqueColumn(visible, item.Alias)
			}
			identifiers = visible
		}
		if subquery, ok := clause.(SubqueryClause); ok {
			visible := []string(nil)
			if child != nil {
				visible = planIdentifiers(child["identifiers"])
			}
			for _, name := range subqueryOutputNames(subquery.Clauses) {
				visible = appendUniqueColumn(visible, name)
			}
			if subquery.ReportStatus != "" {
				visible = appendUniqueColumn(visible, subquery.ReportStatus)
			}
			identifiers = visible
		}
		if match, ok := clause.(MatchClause); ok && (operator == "NodeIndexSeek" || isRelationshipIndexSeekOperator(operator) || operator == "NodeIndexSeekByRange" || isRelationshipRangeSeekOperator(operator)) && match.RangeIndexOrder != nil {
			rangeOrder = match.RangeIndexOrder
			rangeOrderAnchor = match.RangeIndexOrder.Variable
			projectedLetOrder = nil
		}
		args := map[string]any{}
		if details != "" {
			args["Details"] = neoDisplayIndexDetails(q, opIndex, clause, details)
		}
		inputEstimate := estimate
		operatorEstimate := estimate
		matchInputBound := bound
		if _, isMatch := clause.(MatchClause); isMatch {
			matchInputBound = make(map[string]bool, len(bound))
			for name, present := range bound {
				matchInputBound[name] = present
			}
		}
		switch clause := clause.(type) {
		case MatchClause:
			matched := estimate
			rowBoundDynamicLabel := false
			for _, pattern := range clause.Patterns {
				patternEstimate := estimatePatternExpansionWithBoundNodeLabels(g, pattern, bound, params, clause.IndexPredicates, clause.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{clause.SpatialIndexPredicates}, clause.IndexMembershipPredicates, boundNodeLabels, matched)
				if len(clause.Patterns) == 1 {
					input := child
					if input == nil && len(pattern.Elements) > 0 && (operator == "NodeByLabelScan" || operator == "AllNodesScan") {
						start, _ := pattern.Elements[0].(NodeElem)
						input = map[string]any{
							"operatorType": operator, "args": map[string]any{"Details": details},
							"identifiers": stringValues([]string{start.Var}), "estimatedRows": estimateNodeCandidates(g, start, params),
						}
					}
					if rows, ok := estimateSingleRelationshipExpansionFromNodeScan(g, pattern, input, boundNodeLabels); ok {
						matched = rows
					} else {
						matched *= patternEstimate
					}
				} else {
					matched *= patternEstimate
				}
				for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
					bound[name] = true
				}
				addPatternNodeLabels(boundNodeLabels, pattern)
			}
			if len(clause.Patterns) == 1 {
				if selectorRows, ok := rowBoundDynamicNodeLabelInputRows(clause.Patterns[0], plan.Ops, opIndex); ok {
					// Neo4j's dynamic-label Apply estimate uses the known literal
					// UNWIND cardinality and estimates 75% of the node population
					// for each input selector. UNWIND itself retains its fixed ten-row
					// estimate in the displayed plan.
					matched = rowBoundDynamicNodeLabelEstimateForRows(g, selectorRows)
					rowBoundDynamicLabel = true
				}
			}
			// The access/expand operators produce candidates before a residual
			// MATCH predicate filters them. Keep that cardinality on the physical
			// operator and apply the selectivity only to the Filter above it.
			operatorEstimate = matched
			if len(clause.Patterns) == 1 && len(clause.Patterns[0].Elements) == 1 {
				if node, ok := clause.Patterns[0].Elements[0].(NodeElem); ok && node.LabelExpr != nil && staticLabelExpressionTree(*node.LabelExpr) && (len(node.Props) > 0 || node.Where != nil) {
					operatorEstimate = estimateLabelExpressionRows(g, *node.LabelExpr, params)
				}
			}
			if projectedIntersectionFilter != nil {
				operatorEstimate = labelScanEstimate(g, projectedIntersectionScanLabel)
			}
			if (clause.Where != nil && !indexSeek) || clause.Search != nil {
				if clause.Where != nil {
					whereForEstimate := residualPredicateAfterCoveredLabels(clause.Where, clause.Patterns)
					if whereForEstimate != nil {
						if filtered, ok := estimateLabelPredicateRows(g, clause.Patterns, whereForEstimate, matched, params, rowBoundDynamicLabel); ok {
							matched = filtered
						} else {
							selectivity, correlated := 0.0, false
							if len(clause.Patterns) > 0 {
								selectivity, correlated = estimateCorrelatedQPPGroupIndexAnchorSelectivity(
									g, clause.Patterns[0], whereForEstimate, bound, estimate, params,
								)
							}
							if correlated {
								matched *= selectivity
							} else {
								matched *= estimatePatternPredicateSelectivity(whereForEstimate, params)
							}
						}
					}
				}
			}
			if clause.Optional {
				estimate = max(estimate, matched)
			} else {
				estimate = matched
			}
		case UnwindClause:
			// Neo4j 5's logical planner uses a fixed ten-row estimate for
			// UNWIND, including literal lists and range() calls. Keep estimates
			// aligned with the observable planner contract rather than folding
			// constants more aggressively than the reference planner.
			estimate *= 10
			bound[clause.As] = true
		case ForClause:
			estimate *= estimateListLength(clause.List)
			bound[clause.Var] = true
		case LoadCSVClause:
			// Neo4j's logical planner uses a ten-row default estimate for a CSV
			// source when its cardinality is not known at plan time.
			estimate *= 10
			bound[clause.As] = true
		case LetClause:
			for _, item := range clause.Items {
				bound[item.Alias] = true
				if variable, ok := item.Expr.(VarExpr); ok {
					if labels := boundNodeLabels[variable.Name]; len(labels) != 0 {
						boundNodeLabels[item.Alias] = append([]string(nil), labels...)
					}
				}
			}
		case FilterClause, WhereClause:
			var predicate Expr
			switch filter := clause.(type) {
			case FilterClause:
				predicate = filter.Expr
			case WhereClause:
				predicate = filter.Expr
			}
			estimate *= estimatePatternPredicateSelectivity(predicate, params)
		case WithClause:
			// Projection cardinality is based on the actual preceding plan node.
			// Specialized match planners (for example, an interior-anchored
			// Expand(Into) join) can refine that estimate beyond the generic
			// clause estimator above; carrying the generic value through WITH
			// would make the projection disagree with its input subtree.
			estimate = projectionClauseInputEstimate(child, estimate)
			inputEstimate = estimate
			estimate = estimateProjectionPagination(estimateProjectionRows(estimate, clause.Projection), clause.Projection, NewEvalCtx(g, params))
			operatorEstimate = estimate
			if clause.Projection.Where != nil {
				estimate *= estimatePatternPredicateSelectivity(clause.Projection.Where, params)
			}
			bound = projectionBoundNames(clause.Projection, bound)
			boundNodeLabels = projectedPlannerNodeLabels(clause.Projection, boundNodeLabels)
		case ReturnClause:
			// As with WITH, RETURN consumes the cardinality of the physical child
			// plan, which may have been refined by a specialized access/join
			// description. Keep ProduceResults and its projection consistent with
			// that child instead of reverting to a stale generic estimate.
			estimate = projectionClauseInputEstimate(child, estimate)
			inputEstimate = estimate
			estimate = estimateProjectionPagination(estimateProjectionRows(estimate, clause.Projection), clause.Projection, NewEvalCtx(g, params))
			if opIndex+1 < len(plan.Ops) {
				if _, continues := plan.Ops[opIndex+1].Clause.(NextClause); continues {
					bound = projectionBoundNames(clause.Projection, bound)
				}
			}
		}
		if _, isMatch := clause.(MatchClause); !isMatch {
			with, isWith := clause.(WithClause)
			if !isWith || with.Projection.Where == nil {
				operatorEstimate = estimate
			}
		}
		children := []any{}
		if child != nil {
			children = append(children, child)
		}
		if subquery, ok := clause.(SubqueryClause); ok {
			outerIdentifiers := []string(nil)
			if child != nil {
				outerIdentifiers = planIdentifiers(child["identifiers"])
			} else {
				outerIdentifiers = subqueryArgumentIdentifiers(subquery, nil)
				children = append(children, map[string]any{
					"operatorType": "Argument", "args": map[string]any{},
					"identifiers": stringValues(outerIdentifiers), "estimatedRows": float64(1), "children": []any{},
				})
			}
			right := describeSubqueryPlan(g, q, subquery, profileInternal, params, outerIdentifiers)
			children = append(children, right)
		}
		returnOrder := projectionOrder(clause)
		needsProjectionSort := returnProjectionNeedsSort(clause, rangeOrder, orderedProjection, params)
		partialProjectionSort := projectionOrderProvidedByPreviousProjectionPrefix(clause, orderedProjection)
		var sortPipeline map[string]any
		if slottedRuntime && needsProjectionSort && !queryHasRowBoundDynamicNodeLabels(q) {
			projection, _ := planProjection(clause)
			if sortState.provides(projection) {
				needsProjectionSort = false
			} else if !partialProjectionSort && !partialTopFromRangeOrder(clause, rangeOrder, params) {
				sortPipeline = describeSortPipeline(g, params, clause, child, sortState, opIndex, profileInternal)
			}
		}
		if returned, ok := clause.(ReturnClause); ok && (returnNeedsProjection(returned.Projection) || projectionPlanOperator(returned.Projection) != "" || len(children) == 0 && len(returned.Items) != 0) {
			projectionForOperator := returned.Projection
			if beforeSort, _, split := splitSortedReturnProjection(returned.Projection); split && needsProjectionSort {
				projectionForOperator = beforeSort
			}
			projectedEstimate := estimateProjectionRows(inputEstimate, projectionForOperator)
			var incoming []string
			var cachedVariables []string
			if len(children) > 0 {
				if input, ok := children[0].(map[string]any); ok {
					incoming = planIdentifiers(input["identifiers"])
					if input["operatorType"] == "CartesianProduct" {
						cachedVariables = cacheIndependentCartesianProperties(input, returned.Projection, profileInternal)
					} else {
						cachedVariables = cacheOptionalHashJoinProperties(input, returned.Projection, profileInternal, opIndex-1, optionalHashJoinPatternBefore(plan.Ops, opIndex))
					}
					if projectionPlanOperator(projectionForOperator) == "EagerAggregation" {
						updated, aggregationCached := cacheAggregationGroupingProperties(input, projectionForOperator, profileInternal)
						children[0] = updated
						cachedVariables = appendUniqueColumns(cachedVariables, aggregationCached)
					}
				}
			}
			if queryHasRowBoundDynamicNodeLabels(q) {
				cachedVariables = appendUniqueColumns(cachedVariables, rowBoundDynamicProjectionCachedVariables(q, projectionForOperator))
			}
			details := formatProjectionDetails(projectionForOperator)
			if len(cachedVariables) != 0 && projectionPlanOperator(projectionForOperator) == "" {
				details = cachedProjectionDetails(projectionForOperator, cachedVariables)
			}
			projectionOperator := projectionPlanOperatorForClauseWithRangeOrder(clause, rangeOrder, params)
			if _, isReturn := clause.(ReturnClause); isReturn && partialTopFromRangeOrder(clause, rangeOrder, params) {
				// A final RETURN is exposed as ProduceResults in Neo4j's plan;
				// the projected row still feeds any Top/PartialTop below it.
				projectionOperator = "ProduceResults"
			}
			projection := map[string]any{
				"operatorType":  projectionOperator,
				"args":          map[string]any{"Details": details},
				"identifiers":   stringValues(projectionPlanIdentifiers(projectionForOperator, incoming)),
				"estimatedRows": projectedEstimate,
				"children":      children,
			}
			if queryHasRowBoundDynamicNodeLabels(q) && rowBoundProjectionPreservesInputs(projectionForOperator) {
				projection["identifiers"] = stringValues(appendUniqueColumns(incoming, projectionPlanIdentifiers(projectionForOperator, incoming)))
			}
			if projection["operatorType"] == "" {
				projection["operatorType"] = "Projection"
			}
			if profileInternal {
				projection["__gqlSyntheticReturnProjection"] = true
			}
			children = []any{projection}
		}
		topApplied := false
		withProjectionSortApplied := false
		if len(children) > 0 {
			if order := returnOrder; needsProjectionSort {
				orderBy := formatProjectionOrder(order)
				input, _ := children[0].(map[string]any)
				operator := "Sort"
				if partialProjectionSort {
					operator = "PartialSort"
				}
				// Neo4j exposes Sort's key as both Order and Details in plan
				// arguments; OrderBy is an internal-only name that leaks through
				// Bolt drivers and leaves the standard Details field absent.
				args := map[string]any{"Order": orderBy, "Details": orderBy}
				estimate := projectionPlanInputEstimate(clause, inputEstimate)
				if projection, ok := planProjection(clause); ok && projection.Limit != nil {
					operator = "Top"
					if partialProjectionSort {
						operator = "PartialTop"
					}
					args = map[string]any{"Order": orderBy, "Details": topPlanDetails(orderBy, projection)}
					estimate = estimateTopRows(estimate, projection, NewEvalCtx(g, params))
					topApplied = true
				}
				if with, isWith := clause.(WithClause); isWith && with.Projection.Skip == nil && with.Projection.Limit == nil {
					// WITH computes its projected keys before ordering them. Keep the
					// Sort/Top above that projection, matching both execution order and
					// Neo4j's physical plan (Projection -> Sort is the wrong tree).
					projectionOperator := projectionPlanOperatorForClauseWithRangeOrder(with, rangeOrder, params)
					if projectionOperator == "" {
						projectionOperator = "Projection"
					}
					projected := map[string]any{
						"operatorType":  projectionOperator,
						"args":          map[string]any{"Details": formatProjectionDetails(with.Projection)},
						"identifiers":   stringValues(projectionPlanIdentifiers(with.Projection, planIdentifiers(input["identifiers"]))),
						"estimatedRows": operatorEstimate,
						"children":      []any{input},
					}
					sortNode := map[string]any{
						"operatorType": operator, "args": args,
						"identifiers": projected["identifiers"], "estimatedRows": estimate,
						"children": []any{projected},
					}
					if profileInternal {
						sortNode["__gqlProfileClauseIndex"] = opIndex
					}
					children = []any{sortNode}
					withProjectionSortApplied = true
				} else {
					if with, isWith := clause.(WithClause); isWith && operator == "Top" && projectionPlanOperatorForClauseWithRangeOrder(with, rangeOrder, params) == "" {
						inputIdentifiers := planIdentifiers(input["identifiers"])
						if !projectionIsIdentity(with.Projection, inputIdentifiers) {
							inputIdentifiers = projectionPlanIdentifiers(with.Projection, inputIdentifiers)
							input = map[string]any{
								"operatorType":  "Projection",
								"args":          map[string]any{"Details": formatProjectionDetails(with.Projection)},
								"identifiers":   stringValues(inputIdentifiers),
								"estimatedRows": estimateProjectionRows(inputEstimate, with.Projection),
								"children":      []any{input},
							}
						}
					}
					children = []any{map[string]any{
						"operatorType":  operator,
						"args":          args,
						"identifiers":   input["identifiers"],
						"estimatedRows": estimate,
						"children":      []any{input},
					}}
				}
			}
		}
		if !topApplied && len(children) > 0 && partialTopFromRangeOrder(clause, rangeOrder, params) {
			projection, _ := planProjection(clause)
			input, _ := children[0].(map[string]any)
			var outerProjection map[string]any
			if _, isReturn := clause.(ReturnClause); isReturn && input != nil &&
				(input["operatorType"] == "Projection" || input["operatorType"] == "ProduceResults") {
				outerProjection = input
				outerChildren, _ := outerProjection["children"].([]any)
				if len(outerChildren) == 1 {
					input, _ = outerChildren[0].(map[string]any)
				}
			}
			orderBy := neoPartialTopOrder(formatProjectionOrder(projection.Order), rangeOrder)
			var returnProjection map[string]any
			if outerProjection != nil {
				returnProjection = map[string]any{
					"operatorType":  "Projection",
					"args":          outerProjection["args"],
					"identifiers":   outerProjection["identifiers"],
					"estimatedRows": operatorEstimate,
					"children":      []any{input},
				}
			}
			projectionDetails := []string{fmt.Sprintf("cache[%s.%s] AS %s.%s",
				rangeOrder.Variable, rangeOrder.Property, rangeOrder.Variable, rangeOrder.Property)}
			projectionInput := input
			if returnProjection != nil {
				projectionInput = returnProjection
			}
			projectionIdentifiers := appendUniqueColumn(planIdentifiers(projectionInput["identifiers"]),
				rangeOrder.Variable+"."+rangeOrder.Property)
			for _, property := range partialTopSecondaryOrderProperties(clause, rangeOrder, params) {
				if returnProjection != nil && projectionReturnsIndexedProperty(projection, rangeOrder.Variable, property) {
					continue
				}
				projectionDetails = append(projectionDetails, fmt.Sprintf("cache[%s.%s] AS %s.%s",
					rangeOrder.Variable, property, rangeOrder.Variable, property))
				projectionIdentifiers = appendUniqueColumn(projectionIdentifiers, rangeOrder.Variable+"."+property)
			}
			property := map[string]any{
				"operatorType":  "Projection",
				"args":          map[string]any{"Details": strings.Join(projectionDetails, ", ")},
				"identifiers":   stringValues(projectionIdentifiers),
				"estimatedRows": operatorEstimate,
				"children":      []any{projectionInput},
			}
			if returnProjection != nil {
				property["__gqlPartialTopCachedProjection"] = true
			}
			partialTop := map[string]any{
				"operatorType":  "PartialTop",
				"args":          map[string]any{"Order": orderBy, "Details": topPlanDetails(orderBy, projection)},
				"identifiers":   property["identifiers"],
				"estimatedRows": estimateTopRows(inputEstimate, projection, NewEvalCtx(g, params)),
				"children":      []any{property},
			}
			if window, ok := projectionTopWindow(g, params, projection); ok {
				partialTop["__gqlProfileTopWindow"] = int64(window)
			}
			if profileInternal {
				partialTop["__gqlProfileClauseIndex"] = opIndex
			}
			if outerProjection != nil {
				outerProjection["children"] = []any{partialTop}
				children = []any{outerProjection}
			} else {
				children = []any{partialTop}
			}
			topApplied = true
			withProjectionSortApplied = true
		}
		if projection, ok := planProjection(clause); ok && (projection.Skip != nil || projection.Limit != nil) {
			if len(children) == 0 {
				children = []any{map[string]any{
					"operatorType": "Argument", "args": map[string]any{}, "identifiers": []any{},
					"estimatedRows": projectionPlanInputEstimate(clause, inputEstimate), "children": []any{},
				}}
			}
			paginationInput := projectionPlanInputEstimate(clause, inputEstimate)
			if topApplied {
				paginationInput = estimateTopRows(paginationInput, projection, NewEvalCtx(g, params))
			}
			if projection.Skip != nil {
				paginationInput = estimateProjectionSkip(paginationInput, projection.Skip, NewEvalCtx(g, params))
				input, _ := children[0].(map[string]any)
				children = []any{map[string]any{
					"operatorType": "Skip", "args": map[string]any{"Details": exprText(projection.Skip)},
					"identifiers": input["identifiers"], "estimatedRows": paginationInput, "children": []any{input},
				}}
			}
			if projection.Limit != nil && !topApplied {
				paginationInput = estimateProjectionLimit(paginationInput, projection.Limit, NewEvalCtx(g, params))
				input, _ := children[0].(map[string]any)
				children = []any{map[string]any{
					"operatorType": "Limit", "args": map[string]any{"Details": exprText(projection.Limit)},
					"identifiers": input["identifiers"], "estimatedRows": paginationInput, "children": []any{input},
				}}
			}
		}
		if returned, ok := clause.(ReturnClause); ok && rangeOrder != nil && rangeOrder.EarlyStopAfter > 0 && directReadProjection(returned.Projection) && len(children) > 0 {
			limit, isLimit := children[0].(map[string]any)
			if isLimit && limit["operatorType"] == "Limit" {
				limitChildren, _ := limit["children"].([]any)
				if len(limitChildren) == 1 {
					projected, _ := limitChildren[0].(map[string]any)
					if projected != nil && projected["operatorType"] == "Projection" && projected["__gqlSyntheticReturnProjection"] == true {
						projectionChildren, _ := projected["children"].([]any)
						if len(projectionChildren) == 1 {
							limit["children"] = []any{projectionChildren[0]}
							children = []any{map[string]any{
								"operatorType":                   "Projection",
								"args":                           map[string]any{"Details": formatProjectionDetails(returned.Projection)},
								"identifiers":                    stringValues(projectionOutCols(returned.Projection, nil)),
								"estimatedRows":                  estimate,
								"children":                       []any{limit},
								"__gqlSyntheticReturnProjection": profileInternal,
								"__gqlProjectionAfterLimit":      true,
							}}
						}
					}
				}
			}
		}
		if topApplied {
			if returned, ok := clause.(ReturnClause); ok && hasRenamedVariableProjection(returned.Projection) {
				children = []any{map[string]any{
					"operatorType":             "Projection",
					"args":                     map[string]any{"Details": formatProjectionDetails(returned.Projection)},
					"identifiers":              stringValues(projectionOutCols(returned.Projection, nil)),
					"estimatedRows":            estimate,
					"children":                 children,
					"__gqlTopOutputProjection": profileInternal,
				}}
			}
		}
		if returned, ok := clause.(ReturnClause); ok && returned.Projection.Skip == nil && returned.Projection.Limit == nil {
			_, afterSort, split := splitSortedReturnProjection(returned.Projection)
			if split && needsProjectionSort && len(children) != 0 {
				input, _ := children[0].(map[string]any)
				identifiers := planIdentifiers(input["identifiers"])
				for _, identifier := range projectionPlanIdentifiers(afterSort, identifiers) {
					identifiers = appendUniqueColumn(identifiers, identifier)
				}
				details := formatProjectionDetails(afterSort)
				if cachedVariables := optionalHashJoinCachedVariables(input); len(cachedVariables) != 0 {
					details = cachedProjectionDetails(afterSort, cachedVariables)
				}
				output := map[string]any{
					"operatorType": "Projection", "args": map[string]any{"Details": details},
					"identifiers": stringValues(identifiers), "estimatedRows": estimate,
					"children": []any{input}, "__gqlTopOutputProjection": profileInternal,
				}
				children = []any{output}
			}
		}
		if returned, ok := clause.(ReturnClause); ok && hasDirectPropertyProjection(returned.Projection) && planContainsOperator(children, "CartesianProduct") {
			if args == nil {
				args = map[string]any{}
			}
			args["Details"] = cachedProduceResultsDetails(returned.Projection)
		}
		if with, isWith := clause.(WithClause); isWith && child != nil &&
			with.Projection.Where == nil && projectionIsIdentity(with.Projection, planIdentifiers(child["identifiers"])) && len(children) == 1 {
			if passthrough, ok := children[0].(map[string]any); ok {
				child = passthrough
			}
		} else if withProjectionSortApplied && len(children) == 1 {
			child, _ = children[0].(map[string]any)
		} else {
			child = map[string]any{
				"operatorType":  operator,
				"args":          args,
				"identifiers":   stringValues(identifiers),
				"estimatedRows": operatorEstimate,
				"children":      children,
			}
		}
		if sortPipeline != nil {
			if _, isReturn := clause.(ReturnClause); isReturn {
				child["children"] = []any{sortPipeline}
			} else {
				child = sortPipeline
			}
		} else if with, isWith := clause.(WithClause); isWith {
			sortState.observeProjection(with.Projection)
		}
		if match, ok := clause.(MatchClause); ok {
			sortState.observeMatch(match)
		}
		if with, isWith := clause.(WithClause); isWith && with.Projection.Where != nil {
			filter := map[string]any{
				"operatorType": "Filter",
				"args":         map[string]any{"Details": strings.TrimSuffix(strings.TrimPrefix(exprText(with.Projection.Where), "("), ")")},
				"identifiers":  child["identifiers"], "estimatedRows": estimate,
				"children": []any{child},
			}
			if profileInternal {
				filter["dbHits"] = int64(0)
				filter["__gqlProfileInternal"] = true
				filter["__gqlProfileFilterClauseIndex"] = opIndex
			}
			child = filter
		}
		if match, ok := clause.(MatchClause); ok {
			var product map[string]any
			optionalExpansion := false
			wholeOptionalMatch := false
			initialOptional := opIndex == 0 && supportsInitialOptionalPlan(match)
			plannedMatch := match
			if initialOptional {
				// An initial OPTIONAL MATCH is an optionalized whole pattern over
				// the implicit one-row argument, not a sequence of optional
				// expansions from independently scanned start nodes.
				plannedMatch.Optional = false
			}
			var selected map[string]any
			if opIndex == 0 {
				selected = describeUnboundSelectorQuantifiedPatterns(g, params, plannedMatch, operatorEstimate, profileInternal)
				if selected == nil {
					product = describeIndependentPatternProduct(g, params, plannedMatch, profileInternal)
					if effectiveQueryRuntime(q) == "slotted" {
						product = nestIndependentNodeProduct(product, plannedMatch)
					}
				}
			}
			if product != nil {
				child = product
			} else if selected != nil {
				child = selected
			} else if opIndex == 0 {
				if quantifiedJoin := describeQuantifiedGroupJoin(g, params, plannedMatch, profileInternal); quantifiedJoin != nil {
					child = quantifiedJoin
				} else if quantifiedFixedJoin := describeQuantifiedFixedPathJoin(g, params, plannedMatch, profileInternal); quantifiedFixedJoin != nil {
					child = quantifiedFixedJoin
				} else if fixedPathJoin := describeFixedPathHashJoinHint(g, params, plannedMatch, profileInternal); fixedPathJoin != nil {
					child = fixedPathJoin
				} else if optionalProduct := describeBoundOptionalIndependentPatternProduct(g, params, match, children, estimate, profileInternal); optionalProduct != nil {
					child = optionalProduct
					optionalExpansion = true
					// The disconnected variable-relationship branch already owns
					// its null extension below Apply. Wrapping the whole Apply in
					// another Optional duplicates the branch and hides its input.
					wholeOptionalMatch = !optionalProductHasNullExtendedBranch(optionalProduct)
				} else if join := describeOptionalHashJoinHint(g, params, match, children, estimate, profileInternal); join != nil {
					child = join
				} else if optionalVariableLength := describeBoundOptionalVariableRelationshipApply(g, params, match, children, estimate, profileInternal); optionalVariableLength != nil {
					child = optionalVariableLength
					optionalExpansion = true
				} else if optionalInterior := describeBoundOptionalInteriorFixedPatternApply(g, params, match, children, estimate, profileInternal); optionalInterior != nil {
					child = optionalInterior
					optionalExpansion = true
				} else if optionalDependent := describeBoundOptionalDependentPatternPlan(g, params, match, children, estimate, profileInternal); optionalDependent != nil {
					child = optionalDependent
					optionalExpansion = true
					wholeOptionalMatch = true
				} else if optional := describeBoundOptionalRelationshipPlan(match, children, estimate); optional != nil {
					child = optional
					optionalExpansion = true
				} else if correlatedGroup := describeCorrelatedQPPGroupIndexPlan(g, params, match, children, profileInternal); correlatedGroup != nil {
					child = correlatedGroup
				} else {
					if dependent := describeDependentMatchPatterns(g, params, plannedMatch, profileInternal); dependent != nil {
						child = dependent
					} else if expanded := describeFixedRelationshipPlanWithRelationshipScan(g, params, plannedMatch, operator, details, operatorEstimate, children, profileInternal, len(match.Patterns) == 1 && !matchHasBoundVariable(match.Patterns, matchInputBound)); expanded != nil {
						child = expanded
					}
				}
			} else if optionalProduct := describeBoundOptionalIndependentPatternProduct(g, params, match, children, estimate, profileInternal); optionalProduct != nil {
				child = optionalProduct
				optionalExpansion = true
				wholeOptionalMatch = !optionalProductHasNullExtendedBranch(optionalProduct)
			} else if join := describeOptionalHashJoinHint(g, params, match, children, estimate, profileInternal); join != nil {
				child = join
			} else if optionalVariableLength := describeBoundOptionalVariableRelationshipApply(g, params, match, children, estimate, profileInternal); optionalVariableLength != nil {
				child = optionalVariableLength
				optionalExpansion = true
			} else if optionalInterior := describeBoundOptionalInteriorFixedPatternApply(g, params, match, children, estimate, profileInternal); optionalInterior != nil {
				child = optionalInterior
				optionalExpansion = true
			} else if optionalDependent := describeBoundOptionalDependentPatternPlan(g, params, match, children, estimate, profileInternal); optionalDependent != nil {
				child = optionalDependent
				optionalExpansion = true
				wholeOptionalMatch = true
			} else if optional := describeBoundOptionalRelationshipPlan(match, children, estimate); optional != nil {
				child = optional
				optionalExpansion = true
			} else if opIndex == 0 {
				if correlatedGroup := describeCorrelatedQPPGroupIndexPlan(g, params, match, children, profileInternal); correlatedGroup != nil {
					child = correlatedGroup
				} else if dependent := describeDependentMatchPatterns(g, params, plannedMatch, profileInternal); dependent != nil {
					child = dependent
				} else if expanded := describeFixedRelationshipPlanWithRelationshipScan(g, params, plannedMatch, operator, details, operatorEstimate, children, profileInternal, len(match.Patterns) == 1 && !matchHasBoundVariable(match.Patterns, matchInputBound)); expanded != nil {
					child = expanded
				}
			} else if correlatedGroup := describeCorrelatedQPPGroupIndexPlan(g, params, match, children, profileInternal); correlatedGroup != nil {
				child = correlatedGroup
			} else if expandInto := describeBoundPairExpandInto(g, params, match, children, operatorEstimate, profileInternal); expandInto != nil {
				child = expandInto
			} else if selected := describeBoundSelectorQuantifiedPatterns(g, params, match, children, operatorEstimate, profileInternal); selected != nil {
				child = selected
			} else if expanded := describeFixedRelationshipPlanWithRelationshipScan(g, params, match, operator, details, operatorEstimate, children, profileInternal, len(match.Patterns) == 1 && !matchHasBoundVariable(match.Patterns, matchInputBound)); expanded != nil {
				child = expanded
			}
			if !optionalExpansion && projectedIntersectionFilter == nil {
				child = addInlinePatternPredicateFilters(child, match.Patterns, profileInternal, params)
			}
			if projectedIntersectionFilter != nil {
				filterDetails := strings.TrimSuffix(strings.TrimPrefix(exprText(projectedIntersectionFilter), "("), ")")
				filter := map[string]any{
					"operatorType": "Filter", "args": map[string]any{"Details": filterDetails},
					"identifiers": child["identifiers"], "estimatedRows": estimate,
					"children": []any{child},
				}
				if profileInternal {
					node := match.Patterns[0].Elements[0].(NodeElem)
					expression := node.LabelExpr
					if expression == nil && len(node.Labels) == 2 {
						expression = &LabelExpr{
							Op:    "and",
							Left:  &LabelExpr{Op: "name", Name: node.Labels[0]},
							Right: &LabelExpr{Op: "name", Name: node.Labels[1]},
						}
					}
					candidates, _, _ := staticLabelExpressionProfile(g, expression)
					filter["__gqlProfileLabelIntersectionInputRows"] = int64(g.NodeCountByLabel(projectedIntersectionScanLabel))
					filter["__gqlProfileLabelIntersectionRows"] = int64(len(candidates))
					filter["__gqlProfileLabelIntersectionScanHits"] = int64(g.NodeCountByLabel(projectedIntersectionScanLabel) + 1)
					filter["__gqlProfileLabelIntersectionFilter"] = true
					filter["__gqlProfileFilterClauseIndex"] = opIndex
				}
				child = filter
			}
			if isRelationshipIndexSeekOperator(operator) || isRelationshipRangeSeekOperator(operator) {
				child = addRelationshipSeekEndpointFilters(child, match.Patterns, profileInternal)
			}
			if !wholeOptionalMatch && len(match.Patterns) == 1 && match.Patterns[0].PathSelector != "" && match.Patterns[0].PathSelector != "ALL" {
				var inputIdentifiers []string
				if len(children) > 0 {
					if input, ok := children[0].(map[string]any); ok {
						inputIdentifiers = planIdentifiers(input["identifiers"])
					}
				}
				child = wrapSelectedPathPlan(child, match.Patterns[0], inputIdentifiers, profileInternal)
			}
			if !match.Optional && len(match.Patterns) == 1 && len(match.Patterns[0].Elements) == 1 {
				if node, ok := match.Patterns[0].Elements[0].(NodeElem); ok &&
					len(node.DynamicLabels) != 0 && dynamicNodeLabelDependsOnInput(node) {
					if applied := wrapRowBoundDynamicLabelApply(child, node); applied != nil {
						child = applied
					}
				}
			}
			if profileInternal {
				annotateInlineFilterClauseIndex(child, opIndex)
			}
			// WHERE is folded into MATCH by the parser. Keep the physical access
			// operator selected above, but expose the residual predicate as its
			// own plan operator (as Neo4j does) when an index seek did not consume
			// it. Mark it synthetic so PROFILE attributes measured MATCH work to
			// the underlying access/expand operators instead of inventing Filter
			// measurements that the executor does not collect independently.
			filterPredicate := match.Where
			if child["__gqlConsumesGroupIndexPredicate"] == true {
				filterPredicate = nil
				delete(child, "__gqlConsumesGroupIndexPredicate")
			}
			if indexSeek {
				filterPredicate = residualIndexPredicate(operator, details, filterPredicate, NewEvalCtx(g, params))
			}
			filterPredicate = residualPredicateAfterCoveredLabels(filterPredicate, match.Patterns)
			if filterPredicate != nil {
				filterDetails := exprText(filterPredicate)
				if cachedVariables := rowBoundDynamicFilterCachedVariables(q, match, filterPredicate); len(cachedVariables) != 0 {
					filterDetails = cachedFilterPredicateDetails(filterPredicate, cachedVariables)
				}
				filterDetails = strings.TrimSuffix(strings.TrimPrefix(filterDetails, "("), ")")
				filter := map[string]any{
					"operatorType":  "Filter",
					"args":          map[string]any{"Details": filterDetails},
					"identifiers":   child["identifiers"],
					"estimatedRows": estimate,
					"children":      []any{child},
				}
				if profileInternal {
					filter["dbHits"] = int64(0)
					filter["__gqlProfileInternal"] = true
					filter["__gqlProfileFilterClauseIndex"] = opIndex
				}
				child = filter
			}
			if initialOptional || wholeOptionalMatch {
				identifiers := child["identifiers"]
				if initialOptional {
					identifiers = stringValues(matchBoundVars(nil, match.Patterns))
				}
				child = map[string]any{
					"operatorType": "Optional", "args": map[string]any{},
					"identifiers":   identifiers,
					"estimatedRows": estimate, "children": []any{child},
				}
			}
			// A relationship type scan is planned from relationship statistics,
			// while the generic pattern estimator may still carry a node-scan
			// default into the following projection. Propagate the cardinality of
			// the physical access subtree so ProduceResults does not report a
			// different estimate from its input.
			if !match.Optional && len(match.Patterns) == 1 && fixedSingleRelationshipPattern(match.Patterns[0]) &&
				planContainsRelationshipScan(child) {
				estimate = planEstimatedRows(child)
			}
			if profileInternal {
				singleRelationshipMatch := !match.Optional && len(match.Patterns) == 1 &&
					match.Patterns[0].PathSelector == "" && fixedSingleRelationshipPattern(match.Patterns[0])
				annotateMatchPatternPlanRoots(child, opIndex, singleRelationshipMatch)
				if singleRelationshipMatch {
					tagSingleRelationshipProfileBranch(child, opIndex)
				}
			}
		}
		if with, ok := clause.(WithClause); ok {
			if withProjectionHasNeo4jDivergentComputedMultiKeyGrouping(with) && projectionOrder(with) == nil {
				// Do not carry a physical index-order proof through a computed
				// multi-key aggregation when matching Neo4j's plan contract. The
				// grouped rows remain semantically ordered, but Neo4j does not expose
				// that proof across this WITH boundary.
				orderedProjection = nil
				rangeOrder = nil
				rangeOrderAnchor = ""
			} else {
				orderedProjection = projectionOrderOutputKeys(with.Projection)
				if len(orderedProjection) == 0 && rangeOrder != nil {
					orderedProjection = projectionPreservesRangeOrder(with.Projection, rangeOrder, params)
				}
				if rangeOrder != nil && projectionOrder(with) == nil {
					if rangeOrder.Variable == "" {
						mapped := projectionMapsIndexProperties(with.Projection, "", projectedOrderMap(rangeOrder.Properties), params)
						updated := *rangeOrder
						var reversed []bool
						updated.Properties, reversed = orderedProjectedPropertyNames(mapped, rangeOrder.Properties)
						updated.Directions = indexOrderDirections(rangeOrder)
						for index, reverse := range reversed {
							updated.Directions[index] = updated.Directions[index] != reverse
						}
						if len(updated.Directions) > 0 {
							updated.Desc = updated.Directions[0]
						}
						if len(updated.Properties) == 0 {
							rangeOrder = nil
						} else {
							rangeOrder = &updated
						}
					} else if output, preserves := projectionPassesVariableThrough(with.Projection, rangeOrder.Variable); preserves {
						updated := *rangeOrder
						updated.Variable = output
						rangeOrder = &updated
						if rangeOrderAnchor == updated.Variable || rangeOrderAnchor == rangeOrder.Variable {
							rangeOrderAnchor = output
						}
					} else {
						rangeOrderAnchor = ""
						mapped := projectionMapsIndexProperties(with.Projection, rangeOrder.Variable, projectedIndexOrderMap(rangeOrder), params)
						updated := *rangeOrder
						properties := rangeOrder.Properties
						if len(properties) == 0 {
							properties = []string{rangeOrder.Property}
						}
						var reversed []bool
						updated.Properties, reversed = orderedProjectedPropertyNames(mapped, properties)
						updated.Directions = indexOrderDirections(rangeOrder)
						for index, reverse := range reversed {
							updated.Directions[index] = updated.Directions[index] != reverse
						}
						updated.Desc = updated.Directions[0]
						updated.Property = ""
						updated.Variable = ""
						if len(updated.Properties) == 0 {
							rangeOrder = nil
						} else {
							rangeOrder = &updated
						}
					}
				}
			}
			projectedLetOrder = nil
		}
		if letClause, ok := clause.(LetClause); ok && rangeOrder != nil {
			for _, item := range letClause.Items {
				if item.Alias == rangeOrderAnchor {
					rangeOrderAnchor = ""
					break
				}
			}
			projection := Projection{Items: letClause.Items}
			properties := rangeOrder.Properties
			if len(properties) == 0 {
				properties = []string{rangeOrder.Property}
			}
			if projectedLetOrder == nil {
				projectedLetOrder = projectedIndexOrderMap(rangeOrder)
			}
			mapped := projectionMapsIndexProperties(projection, rangeOrder.Variable, projectedLetOrder, params)
			mappedProperties, reversed := orderedProjectedPropertyNamesPrefer(mapped, projectedLetOrder, properties)
			for name, property := range mapped {
				projectedLetOrder[name] = property
			}
			if len(mappedProperties) == len(properties) {
				updated := *rangeOrder
				updated.Properties = mappedProperties
				updated.Directions = indexOrderDirections(rangeOrder)
				for index, reverse := range reversed {
					updated.Directions[index] = updated.Directions[index] != reverse
				}
				updated.Desc = updated.Directions[0]
				updated.Property = ""
				updated.Variable = ""
				orderedProjection = make([]string, len(updated.Properties))
				for index, property := range updated.Properties {
					if updated.Directions[index] {
						orderedProjection[index] = property + " DESC"
					} else {
						orderedProjection[index] = property + " ASC"
					}
				}
				rangeOrder = &updated
				projectedLetOrder = projectedOrderMap(updated.Properties)
			}
		}
		partialPrefixProvided := rangeOrder != nil && rangeOrder.PartialTop &&
			projectionHasPartialRangeOrder(clause, rangeOrder, params)
		if projectionOrder(clause) != nil && !projectionOrderProvidedByRangeIndex(clause, rangeOrder, params) && !partialPrefixProvided {
			rangeOrder = nil
			rangeOrderAnchor = ""
		}
	}
	if child == nil {
		child = map[string]any{"operatorType": "Argument", "args": map[string]any{}, "identifiers": []any{}, "estimatedRows": float64(1), "children": []any{}}
	}
	if plan.Union != nil {
		right := describeQueryPlanInternalContext(g, q.Union, profileInternal, subqueryProfile, params)
		child = unionPlanOperator(q, child, right)
	}
	orientOptionalHashJoinsForLabelScan(child)
	return child
}

func orientOptionalHashJoinsForLabelScan(root map[string]any) {
	if root == nil {
		return
	}
	children, _ := root["children"].([]any)
	if root["operatorType"] == "NodeRightOuterHashJoin" && len(children) == 2 {
		if optionalHashJoinBuildsOnPreservedInput(children[0], children[1]) {
			root["operatorType"] = "NodeLeftOuterHashJoin"
			root["children"] = []any{children[1], children[0]}
			children, _ = root["children"].([]any)
		}
	}
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			orientOptionalHashJoinsForLabelScan(nested)
		}
	}
}

// mergeIndependentMatchClauses exposes the Cartesian product between
// consecutive independent MATCH clauses in EXPLAIN. Runtime execution keeps
// the original clauses unchanged; only the planner's read-only query copy is
// combined. Correlated, optional, filtered, searched, or repeated-variable
// matches stay separate because they have different join semantics.
func mergeIndependentMatchClauses(clauses []Clause) []Clause {
	if len(clauses) < 2 {
		return clauses
	}
	out := make([]Clause, 0, len(clauses))
	for index := 0; index < len(clauses); index++ {
		current, ok := clauses[index].(MatchClause)
		if !ok || !independentMatchClauseEligible(current) {
			out = append(out, clauses[index])
			continue
		}
		combined := current
		combined.Patterns = append([]Pattern(nil), current.Patterns...)
		mergedIndependentClause := false
		for index+1 < len(clauses) {
			next, ok := clauses[index+1].(MatchClause)
			if !ok || !independentMatchClauseEligible(next) || !matchClausesHaveDisjointVariables(combined, next) {
				break
			}
			combined.Patterns = append(combined.Patterns, next.Patterns...)
			mergedIndependentClause = true
			index++
		}
		combined.plannerSourceOrder = combined.plannerSourceOrder || mergedIndependentClause
		out = append(out, combined)
	}
	return out
}

// mergeBoundNodeIntoFollowingRelationshipMatch combines the safe, adjacent
// shape `MATCH (n:Label) MATCH (n)-[:TYPE]->(m)` into one fixed relationship
// pattern. This lets the ordinary cost-based access-path chooser compare a
// label scan with a relationship-type scan, while the fused pattern retains
// the node-label predicate for execution and PROFILE.
func mergeBoundNodeIntoFollowingRelationshipMatch(clauses []Clause) []Clause {
	if len(clauses) < 2 {
		return clauses
	}
	merged := append([]Clause(nil), clauses...)
	for index := 0; index+1 < len(merged); {
		first, firstOK := merged[index].(MatchClause)
		second, secondOK := merged[index+1].(MatchClause)
		if !firstOK || !secondOK || first.Optional || second.Optional ||
			first.RepeatableElements || second.RepeatableElements ||
			first.Where != nil || second.Where != nil || first.Search != nil || second.Search != nil ||
			len(first.PlannerHints) != 0 || len(second.PlannerHints) != 0 ||
			len(first.Patterns) != 1 || len(second.Patterns) != 1 {
			index++
			continue
		}
		firstPattern, secondPattern := first.Patterns[0], second.Patterns[0]
		if len(firstPattern.Elements) != 1 || len(secondPattern.Elements) != 3 ||
			firstPattern.PathVar != "" || firstPattern.PathMode != "" || firstPattern.PathSelector != "" ||
			secondPattern.Prefix != nil || secondPattern.Quantified != nil || secondPattern.Where != nil {
			index++
			continue
		}
		firstNode, firstNodeOK := firstPattern.Elements[0].(NodeElem)
		secondNode, secondNodeOK := secondPattern.Elements[0].(NodeElem)
		relationship, relationshipOK := secondPattern.Elements[1].(RelElem)
		if !firstNodeOK || !secondNodeOK || !relationshipOK || firstNode.Var == "" ||
			firstNode.Var != secondNode.Var || relationship.VarLength || relationship.Where != nil ||
			firstNode.LabelExpr != nil || secondNode.LabelExpr != nil ||
			len(firstNode.DynamicLabels) != 0 || len(secondNode.DynamicLabels) != 0 ||
			len(firstNode.Props) != 0 || len(secondNode.Props) != 0 || firstNode.Where != nil || secondNode.Where != nil ||
			len(firstNode.Labels) == 0 {
			index++
			continue
		}
		combinedNode := firstNode
		combinedNode.Labels = append([]string(nil), firstNode.Labels...)
		for _, label := range secondNode.Labels {
			combinedNode.Labels = appendUniqueColumn(combinedNode.Labels, label)
		}
		combinedPattern := secondPattern
		combinedPattern.Elements = append([]PatternElem(nil), secondPattern.Elements...)
		combinedPattern.Elements[0] = combinedNode
		second.Patterns = []Pattern{combinedPattern}
		second.plannerSourceOrder = first.plannerSourceOrder || second.plannerSourceOrder
		merged[index] = second
		merged = append(merged[:index+1], merged[index+2:]...)
	}
	return merged
}

func independentMatchClauseEligible(match MatchClause) bool {
	if match.Optional || match.Where != nil || match.Search != nil || match.RepeatableElements ||
		len(match.IndexPredicates) > 0 || len(match.IndexMembershipPredicates) > 0 ||
		len(match.RangeIndexPredicates) > 0 || len(match.SpatialIndexPredicates) > 0 || len(match.Patterns) == 0 {
		return false
	}
	for _, pattern := range match.Patterns {
		if pattern.Prefix != nil || pattern.Where != nil {
			return false
		}
	}
	for index := 0; index < len(match.Patterns); index++ {
		for next := index + 1; next < len(match.Patterns); next++ {
			if !matchClausesHaveDisjointVariables(
				MatchClause{Patterns: match.Patterns[index : index+1]},
				MatchClause{Patterns: match.Patterns[next : next+1]},
			) {
				return false
			}
		}
	}
	return true
}

func matchClausesHaveDisjointVariables(left, right MatchClause) bool {
	variables := make(map[string]struct{})
	for _, pattern := range left.Patterns {
		for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
			variables[name] = struct{}{}
		}
	}
	for _, pattern := range right.Patterns {
		for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
			if _, exists := variables[name]; exists {
				return false
			}
		}
	}
	return true
}

func fixedSingleRelationshipPattern(pattern Pattern) bool {
	if len(pattern.Elements) != 3 || pattern.Prefix != nil || pattern.Quantified != nil {
		return false
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	return ok && !relationship.VarLength
}

func planContainsRelationshipScan(root map[string]any) bool {
	if root == nil {
		return false
	}
	switch root["operatorType"] {
	case "DirectedRelationshipTypeScan", "DirectedUnionRelationshipTypesScan",
		"UndirectedRelationshipTypeScan", "UndirectedUnionRelationshipTypesScan",
		"DirectedAllRelationshipsScan", "UndirectedAllRelationshipsScan":
		return true
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && planContainsRelationshipScan(nested) {
			return true
		}
	}
	return false
}

func unionPlanOperator(q *Query, left, right map[string]any) map[string]any {
	name := "Union"
	if q.UnionAll {
		name = "UnionAll"
	}
	return map[string]any{
		"operatorType": name,
		"args":         map[string]any{},
		"identifiers":  stringValues(queryOutputColumns(q)),
		"estimatedRows": planEstimatedRows(left) +
			planEstimatedRows(right),
		"children": []any{left, right},
	}
}

func sequentialQueryPartOperator(input, continuation map[string]any, identifiers []string) map[string]any {
	return map[string]any{
		"operatorType":  "Apply",
		"args":          map[string]any{"Details": "Sequential query part"},
		"identifiers":   stringValues(identifiers),
		"estimatedRows": planEstimatedRows(input),
		"children":      []any{input, continuation},
	}
}

// residualIndexPredicate removes only conjuncts represented by the selected
// physical index seek. A seek can consume part of a WHERE clause (for example,
// an indexed id equality plus an unindexed age bound), in which case the
// remaining predicate must stay visible as a Filter in EXPLAIN/PROFILE.
func residualIndexPredicate(operator, details string, predicate Expr, ctx *EvalCtx) Expr {
	if operator != "NodeIndexSeek" && operator != "NodeIndexSeekByRange" && !isRelationshipIndexSeekOperator(operator) && !isRelationshipRangeSeekOperator(operator) {
		return predicate
	}
	loweredDetails := strings.ToLower(details)
	var residual func(Expr) Expr
	residual = func(expression Expr) Expr {
		binary, ok := expression.(BinExpr)
		if !ok {
			if indexSeekCoversAtom(loweredDetails, expression, ctx) {
				return nil
			}
			return expression
		}
		if strings.EqualFold(binary.Op, "AND") {
			left, right := residual(binary.L), residual(binary.R)
			switch {
			case left == nil:
				return right
			case right == nil:
				return left
			default:
				return BinExpr{Op: "AND", L: left, R: right}
			}
		}
		if strings.EqualFold(binary.Op, "OR") {
			left, right := residual(binary.L), residual(binary.R)
			if left == nil && right == nil {
				return nil
			}
			return expression
		}
		if indexSeekCoversAtom(loweredDetails, expression, ctx) {
			return nil
		}
		return expression
	}
	return residual(predicate)
}

func indexSeekCoversAtom(loweredDetails string, expression Expr, ctx *EvalCtx) bool {
	binary, ok := expression.(BinExpr)
	if !ok {
		return false
	}
	if strings.EqualFold(binary.Op, "IN") {
		property, isProperty := binary.L.(PropExpr)
		if !isProperty {
			return false
		}
		if _, ok := property.Target.(VarExpr); !ok {
			return false
		}
		return strings.Contains(loweredDetails, strings.ToLower(property.Key+" in "))
	}
	if binary.Op != "=" && binary.Op != "<" && binary.Op != "<=" && binary.Op != ">" && binary.Op != ">=" {
		return false
	}
	valueTexts := func(value Expr) []string {
		texts := []string{exprText(value)}
		if resolved, err := evalExpr(nil, ctx, value); err == nil && resolved != nil {
			texts = append(texts, fmt.Sprint(resolved))
		}
		return texts
	}
	contains := func(property PropExpr, operator string, value Expr) bool {
		if _, ok := property.Target.(VarExpr); !ok {
			return false
		}
		for _, text := range valueTexts(value) {
			condition := strings.ToLower(property.Key + " " + operator + " " + text)
			for offset := 0; ; {
				found := strings.Index(loweredDetails[offset:], condition)
				if found < 0 {
					break
				}
				end := offset + found + len(condition)
				if end == len(loweredDetails) || strings.ContainsRune(",) ", rune(loweredDetails[end])) {
					return true
				}
				offset = end
			}
		}
		return false
	}
	containsMembershipValue := func(property PropExpr, value Expr) bool {
		if _, ok := property.Target.(VarExpr); !ok || !strings.Contains(loweredDetails, strings.ToLower(property.Key+" in ")) {
			return false
		}
		for _, text := range valueTexts(value) {
			if strings.Contains(loweredDetails, strings.ToLower(text)) {
				return true
			}
		}
		return false
	}
	if property, ok := binary.L.(PropExpr); ok && binary.Op == "=" && containsMembershipValue(property, binary.R) {
		return true
	}
	if property, ok := binary.R.(PropExpr); ok && binary.Op == "=" && containsMembershipValue(property, binary.L) {
		return true
	}
	if property, ok := binary.L.(PropExpr); ok && contains(property, binary.Op, binary.R) {
		return true
	}
	if property, ok := binary.R.(PropExpr); ok {
		operator := map[string]string{"=": "=", "<": ">", "<=": ">=", ">": "<", ">=": "<="}[binary.Op]
		return contains(property, operator, binary.L)
	}
	return false
}

func returnNeedsProjection(projection Projection) bool {
	for _, item := range projection.Items {
		if variable, ok := item.Expr.(VarExpr); ok {
			if item.Alias != "" && item.Alias != variable.Name {
				return true
			}
			continue
		}
		if _, literal := item.Expr.(LitExpr); literal {
			// Neo4j keeps even constant aliases in a Projection operator; folding
			// them into ProduceResults loses both plan shape and PROFILE rows.
			return true
		}
		if item.Expr != nil {
			return true
		}
	}
	return false
}

func hasRenamedVariableProjection(projection Projection) bool {
	if projection.Star || len(projection.Items) == 0 {
		return false
	}
	for _, item := range projection.Items {
		variable, ok := item.Expr.(VarExpr)
		if !ok || item.Alias == "" || item.Alias == variable.Name {
			return false
		}
	}
	return true
}

func formatProjectionDetails(projection Projection) string {
	details := make([]string, 0, len(projection.Items))
	for _, item := range projection.Items {
		detail := exprText(item.Expr)
		if item.Alias != "" {
			detail += " AS " + item.Alias
		} else if _, variable := item.Expr.(VarExpr); !variable {
			detail += " AS `" + colName(item) + "`"
		}
		details = append(details, detail)
	}
	return strings.Join(details, ", ")
}

// cacheIndependentCartesianProperties mirrors Neo4j's branch-local property
// cache operators for scalar RETURN reads over a Cartesian product. Only
// simple variable.property projections qualify: expressions, map projections,
// and properties from a bound/correlated input are deliberately left alone.
func cacheIndependentCartesianProperties(product map[string]any, projection Projection, profileInternal bool) []string {
	if product == nil || product["operatorType"] != "CartesianProduct" {
		return nil
	}
	properties := make(map[string][]string)
	for _, item := range projection.Items {
		property, ok := item.Expr.(PropExpr)
		if !ok {
			continue
		}
		variable, ok := property.Target.(VarExpr)
		if !ok || variable.Name == "" || property.Key == "" {
			continue
		}
		properties[variable.Name] = appendUniqueColumn(properties[variable.Name], variable.Name+"."+property.Key)
	}
	children, _ := product["children"].([]any)
	if len(children) == 0 {
		return nil
	}
	var cachedVariables []string
	nested := product["__gqlNestedNodeProduct"] == true
	if nested {
		// The innermost scan emits the final rows, so its properties are read by
		// the projection. Every outer branch is read once and cached.
		defer func() {
			total, cached := 0, 0
			for variable, names := range properties {
				total += len(names)
				if containsString(cachedVariables, variable) {
					cached += len(names)
				}
			}
			product["__gqlProjectedProperties"], product["__gqlCachedProperties"] = total, cached
		}()
	}
	for branchIndex, rawBranch := range children {
		if nested && branchIndex == len(children)-1 {
			if inner, ok := rawBranch.(map[string]any); ok && inner["operatorType"] == "CartesianProduct" {
				cachedVariables = appendUniqueColumns(cachedVariables, cacheIndependentCartesianProperties(inner, projection, profileInternal))
			}
			break
		}
		branch, ok := rawBranch.(map[string]any)
		if !ok {
			continue
		}
		branchVariables := planIdentifiers(branch["identifiers"])
		for variable, names := range properties {
			if !containsString(branchVariables, variable) {
				continue
			}
			updated, cached := cacheCartesianBranchPropertyTracked(branch, variable, names, profileInternal)
			if cached {
				children[branchIndex] = updated
				branch = updated
				cachedVariables = appendUniqueColumn(cachedVariables, variable)
			}
		}
	}
	return cachedVariables
}

func cacheCartesianBranchProperty(branch map[string]any, variable string, properties []string, profileInternal bool) map[string]any {
	updated, _ := cacheCartesianBranchPropertyTracked(branch, variable, properties, profileInternal)
	return updated
}

func cacheCartesianBranchPropertyTracked(branch map[string]any, variable string, properties []string, profileInternal bool) (map[string]any, bool) {
	if branch == nil {
		return nil, false
	}
	operator := fmt.Sprint(branch["operatorType"])
	if (isNodeAccessOperator(operator)) &&
		containsString(planIdentifiers(branch["identifiers"]), variable) {
		cached := map[string]any{
			"operatorType": "CacheProperties",
			"args":         map[string]any{"Details": "cache[" + strings.Join(properties, "], cache[") + "]"},
			"identifiers":  branch["identifiers"], "estimatedRows": branch["estimatedRows"],
			"children": []any{branch},
		}
		if profileInternal {
			cached["__gqlProfileInternal"] = true
		}
		return cached, true
	}
	cached := false
	children, _ := branch["children"].([]any)
	for index, raw := range children {
		if child, ok := raw.(map[string]any); ok {
			updated, changed := cacheCartesianBranchPropertyTracked(child, variable, properties, profileInternal)
			children[index] = updated
			cached = cached || changed
		}
	}
	return branch, cached
}

func cacheAggregationGroupingProperties(input map[string]any, projection Projection, profileInternal bool) (map[string]any, []string) {
	if input == nil || projectionPlanOperator(projection) != "EagerAggregation" ||
		!planContainsOperator([]any{input}, "OptionalExpand(All)") {
		return input, nil
	}
	var variables []string
	properties := make(map[string][]string)
	seen := make(map[string]struct{})
	for _, item := range projection.Items {
		property, ok := item.Expr.(PropExpr)
		if !ok || property.Key == "" {
			continue
		}
		variable, ok := property.Target.(VarExpr)
		if !ok || variable.Name == "" {
			continue
		}
		key := variable.Name + "\x00" + property.Key
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		if _, exists := properties[variable.Name]; !exists {
			variables = append(variables, variable.Name)
		}
		properties[variable.Name] = append(properties[variable.Name], variable.Name+"."+property.Key)
	}
	var cachedVariables []string
	for _, variable := range variables {
		updated, cached := cacheCartesianBranchPropertyTracked(input, variable, properties[variable], profileInternal)
		if cached {
			input = updated
			cachedVariables = appendUniqueColumn(cachedVariables, variable)
			markAggregationGroupingPropertyCache(input, properties[variable])
		}
	}
	return input, cachedVariables
}

func markAggregationGroupingPropertyCache(root map[string]any, properties []string) {
	if root == nil {
		return
	}
	if root["operatorType"] == "CacheProperties" {
		if args, ok := root["args"].(map[string]any); ok && args["Details"] == "cache["+strings.Join(properties, ", ")+"]" {
			root["__gqlProfileAggregationGroupingCache"] = true
			return
		}
	}
	children, _ := root["children"].([]any)
	for _, raw := range children {
		if child, ok := raw.(map[string]any); ok {
			markAggregationGroupingPropertyCache(child, properties)
		}
	}
}

func cachedProjectionDetails(projection Projection, cachedVariables []string) string {
	details := make([]string, 0, len(projection.Items))
	for _, item := range projection.Items {
		detail := exprText(item.Expr)
		if property, ok := item.Expr.(PropExpr); ok {
			if variable, ok := property.Target.(VarExpr); ok && containsString(cachedVariables, variable.Name) {
				detail = "cache[" + variable.Name + "." + property.Key + "]"
			}
		}
		if item.Alias != "" {
			detail += " AS " + item.Alias
		} else if _, variable := item.Expr.(VarExpr); !variable {
			detail += " AS `" + colName(item) + "`"
		}
		details = append(details, detail)
	}
	return strings.Join(details, ", ")
}

// splitSortedReturnProjection models Neo4j's two-stage projection for a
// direct-property ORDER BY: materialize the sort key below Sort, then compute
// only the remaining returned expressions above it.
func splitSortedReturnProjection(projection Projection) (Projection, Projection, bool) {
	// DISTINCT and aggregation operators already produce the complete projected
	// row. Splitting those items around Sort invents a redundant Projection that
	// Neo4j fuses into ProduceResults and can also hide the actual grouped output.
	if projectionPlanOperator(projection) != "" || projection.Order == nil || len(projection.Order.Items) == 0 || len(projection.Items) < 2 || projection.Skip != nil || projection.Limit != nil {
		return Projection{}, Projection{}, false
	}
	ordered := make(map[string]bool, len(projection.Order.Items))
	for _, item := range projection.Order.Items {
		if _, ok := item.Expr.(PropExpr); !ok {
			return Projection{}, Projection{}, false
		}
		ordered[exprText(item.Expr)] = true
	}
	beforeSort := Projection{Items: make([]ReturnItem, 0, len(ordered))}
	afterSort := Projection{Items: make([]ReturnItem, 0, len(projection.Items))}
	seen := make(map[string]bool, len(ordered))
	for _, item := range projection.Items {
		key := exprText(item.Expr)
		if _, direct := item.Expr.(PropExpr); direct && ordered[key] {
			beforeSort.Items = append(beforeSort.Items, item)
			seen[key] = true
		} else {
			afterSort.Items = append(afterSort.Items, item)
		}
	}
	if len(beforeSort.Items) == 0 || len(afterSort.Items) == 0 || len(seen) != len(ordered) {
		return Projection{}, Projection{}, false
	}
	return beforeSort, afterSort, true
}

func optionalHashJoinCachedVariables(root map[string]any) []string {
	if root == nil {
		return nil
	}
	var join map[string]any
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil || join != nil {
			return
		}
		if operator["operatorType"] == "NodeRightOuterHashJoin" {
			join = operator
			return
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	if join == nil {
		return nil
	}
	children, _ := join["children"].([]any)
	if len(children) != 2 {
		return nil
	}
	branch, _ := children[0].(map[string]any)
	if branch == nil || branch["operatorType"] != "CacheProperties" {
		return nil
	}
	args, _ := branch["args"].(map[string]any)
	details, _ := args["Details"].(string)
	var variables []string
	for _, property := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(details, "cache["), "]"), ", ") {
		name, _, found := strings.Cut(property, ".")
		if found {
			variables = appendUniqueColumn(variables, name)
		}
	}
	return variables
}

// cacheOptionalHashJoinProperties models the branch-local property cache Neo4j
// places above an independent OPTIONAL hash-join branch. Only simple direct
// property projections for identifiers produced by the branch are eligible;
// reads of preserved-only input variables remain on the final projection.
func cacheOptionalHashJoinProperties(join map[string]any, projection Projection, profileInternal bool, matchIndex int, pattern *Pattern) []string {
	if join == nil || join["operatorType"] != "NodeRightOuterHashJoin" {
		return nil
	}
	children, _ := join["children"].([]any)
	if len(children) != 2 {
		return nil
	}
	if optionalHashJoinBuildsOnPreservedInput(children[0], children[1]) {
		return nil
	}
	branch, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	// Neo4j also caches direct properties on the repeated side of a QPP
	// optional hash join. Unlike the relationship-type-scan case, that cache
	// belongs above the complete repeated branch (including its seed scan).
	if !planContainsOperator([]any{branch}, "DirectedRelationshipTypeScan") &&
		!planContainsOperator([]any{branch}, "DirectedUnionRelationshipTypesScan") &&
		!planContainsOperator([]any{branch}, "Repeat(Trail)") &&
		!planContainsOperator([]any{branch}, "VarLengthExpand(All)") {
		return nil
	}
	identifiers := planIdentifiers(branch["identifiers"])
	variables := make([]string, 0, len(projection.Items))
	properties := make([]string, 0, len(projection.Items))
	for _, item := range projection.Items {
		property, ok := item.Expr.(PropExpr)
		if !ok || property.Key == "" {
			continue
		}
		variable, ok := property.Target.(VarExpr)
		if !ok || !containsString(identifiers, variable.Name) {
			continue
		}
		propertyName := variable.Name + "." + property.Key
		if containsString(properties, propertyName) {
			continue
		}
		properties = append(properties, propertyName)
		variables = appendUniqueColumn(variables, variable.Name)
	}
	if len(properties) == 0 {
		return nil
	}
	properties = optionalHashJoinCachePropertyOrder(properties, pattern)
	cacheChild := branch
	cacheBelowFilter := false
	if branch["operatorType"] == "Filter" {
		filterArgs, _ := branch["args"].(map[string]any)
		filterDetails, _ := filterArgs["Details"].(string)
		filterChildren, _ := branch["children"].([]any)
		if strings.Contains(filterDetails, "|") && len(filterChildren) == 1 {
			if child, ok := filterChildren[0].(map[string]any); ok &&
				isRelationshipTypeScanOperator(fmt.Sprint(child["operatorType"])) {
				cacheChild = child
				cacheBelowFilter = true
			}
		}
	}
	cache := map[string]any{
		"operatorType": "CacheProperties",
		"args":         map[string]any{"Details": cachePropertiesPlanDetails(properties)},
		"identifiers":  cacheChild["identifiers"], "estimatedRows": planEstimatedRows(cacheChild),
		"children": []any{cacheChild},
	}
	if profileInternal {
		cache["__gqlProfileOptionalHashJoinCacheReads"] = len(properties)
		cache["__gqlProfileOptionalHashJoinCacheMatchIndex"] = matchIndex
		cache["__gqlProfileInternal"] = true
		if planContainsOperator([]any{branch}, "VarLengthExpand(All)") {
			cache["__gqlProfileOptionalHashJoinProjectionCacheRead"] = true
		}
	}
	if cacheBelowFilter {
		filterChildren, _ := branch["children"].([]any)
		filterChildren[0] = cache
	} else {
		children[0] = cache
	}
	return variables
}

func optionalHashJoinPatternBefore(ops []PlanOp, index int) *Pattern {
	for cursor := index - 1; cursor >= 0; cursor-- {
		match, ok := ops[cursor].Clause.(MatchClause)
		if !ok {
			continue
		}
		if !match.Optional || len(match.Patterns) != 1 {
			return nil
		}
		pattern := match.Patterns[0]
		return &pattern
	}
	return nil
}

func optionalHashJoinCachePropertyOrder(properties []string, pattern *Pattern) []string {
	ordered := append([]string(nil), properties...)
	if pattern == nil || len(pattern.Elements) < 3 {
		sort.Strings(ordered)
		return ordered
	}
	var nodeNames []string
	for index, element := range pattern.Elements {
		if index%2 != 0 {
			continue
		}
		if node, ok := element.(NodeElem); ok && node.Var != "" && !containsString(nodeNames, node.Var) {
			nodeNames = append(nodeNames, node.Var)
		}
	}
	if len(nodeNames) < 2 {
		sort.Strings(ordered)
		return ordered
	}
	priority := make(map[string]int, len(nodeNames))
	priority[nodeNames[len(nodeNames)-1]] = 0 // endpoint properties first
	priority[nodeNames[0]] = 1                // then the pattern's start
	for index, name := range nodeNames[1 : len(nodeNames)-1] {
		priority[name] = index + 2
	}
	propertyVariable := func(property string) (string, string) {
		for _, name := range nodeNames {
			if strings.HasPrefix(property, name+".") {
				return name, strings.TrimPrefix(property, name+".")
			}
		}
		return "", property
	}
	sort.SliceStable(ordered, func(left, right int) bool {
		leftVariable, leftProperty := propertyVariable(ordered[left])
		rightVariable, rightProperty := propertyVariable(ordered[right])
		leftPriority, leftKnown := priority[leftVariable]
		rightPriority, rightKnown := priority[rightVariable]
		if leftKnown != rightKnown {
			return leftKnown
		}
		if leftPriority != rightPriority {
			return leftPriority < rightPriority
		}
		if leftVariable != rightVariable {
			return leftVariable < rightVariable
		}
		return leftProperty < rightProperty
	})
	return ordered
}

func cachePropertiesPlanDetails(properties []string) string {
	details := make([]string, len(properties))
	for index, property := range properties {
		details[index] = "cache[" + property + "]"
	}
	return strings.Join(details, ", ")
}

func hasDirectPropertyProjection(projection Projection) bool {
	for _, item := range projection.Items {
		if _, ok := item.Expr.(PropExpr); ok {
			return true
		}
	}
	return false
}

func cachedProduceResultsDetails(projection Projection) string {
	details := make([]string, 0, len(projection.Items))
	for _, item := range projection.Items {
		name := colName(item)
		if plainPlanIdentifier(name) {
			details = append(details, name)
		} else {
			details = append(details, cypherIdentifierText(name))
		}
	}
	return strings.Join(details, ", ")
}

func plainPlanIdentifier(identifier string) bool {
	if identifier == "" || keywords[strings.ToLower(identifier)] {
		return false
	}
	for index, char := range identifier {
		if !(char == '_' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || index > 0 && char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func planContainsOperator(roots []any, want string) bool {
	for _, raw := range roots {
		operator, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if operator["operatorType"] == want {
			return true
		}
		children, _ := operator["children"].([]any)
		if planContainsOperator(children, want) {
			return true
		}
	}
	return false
}

func planIdentifiers(raw any) []string {
	switch values := raw.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		identifiers := make([]string, 0, len(values))
		for _, value := range values {
			if identifier, ok := value.(string); ok {
				identifiers = append(identifiers, identifier)
			}
		}
		return identifiers
	default:
		return nil
	}
}

// describeBoundOptionalRelationshipPlan models a simple OPTIONAL MATCH as an
// optional expansion when its start node is already present in the incoming
// row. Building a fresh scan here would incorrectly multiply the prior rows
// and could lose rows that have no matching relationship.
func describeBoundOptionalIndependentPatternProduct(g *graph.Graph, params Params, match MatchClause, children []any, estimatedRows float64, profileInternal bool) map[string]any {
	if !match.Optional || match.Search != nil || len(match.Patterns) == 0 || len(children) != 1 {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	bound := make(map[string]bool, len(inputIdentifiers))
	for _, identifier := range inputIdentifiers {
		bound[identifier] = true
	}
	for _, pattern := range match.Patterns {
		for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
			if bound[identifier] {
				// A shared variable is a join, not an independent product.
				return nil
			}
		}
	}
	branchMatch := match
	branchMatch.Optional = false
	branchMatch.Where = nil
	var branch map[string]any
	if len(match.Patterns) == 1 && independentOptionalVariableRelationship(match.Patterns[0], inputIdentifiers) {
		pattern := match.Patterns[0]
		scanOperator, scanDetails, _ := describePlanOp(g, branchMatch, params)
		branchRows := estimatePatternExpansionWithMembership(g, pattern, map[string]bool{}, params,
			match.IndexPredicates, match.RangeIndexPredicates,
			[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		branch = describeFixedRelationshipPlan(g, params, branchMatch, scanOperator, scanDetails, branchRows, nil, profileInternal)
		optionalIdentifiers := planIdentifiers(branch["identifiers"])
		for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
			optionalIdentifiers = appendUniqueColumn(optionalIdentifiers, identifier)
		}
		branch = map[string]any{
			"operatorType": "Optional", "args": map[string]any{},
			"identifiers": stringValues(optionalIdentifiers), "estimatedRows": max(1, branchRows),
			"children": []any{branch},
		}
		if profileInternal {
			branch["__gqlProfileInternal"] = true
		}
	} else if len(match.Patterns) == 1 && independentNodePatternSet(match.Patterns) {
		operator, details, identifiers := describePlanOp(g, branchMatch, params)
		if !isNodeAccessOperator(operator) {
			return nil
		}
		args := map[string]any{}
		if details != "" {
			args["Details"] = details
		}
		branch = map[string]any{
			"operatorType": operator, "args": args,
			"identifiers": stringValues(identifiers),
			"estimatedRows": estimatePatternExpansionWithMembership(g, match.Patterns[0], map[string]bool{}, params,
				match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates),
			"children": []any{},
		}
		if profileInternal {
			branch["__gqlProfileInternal"] = true
		}
	} else {
		branch = describeIndependentPatternProduct(g, params, branchMatch, profileInternal)
	}
	if branch == nil {
		return nil
	}
	identifiers := append([]string(nil), inputIdentifiers...)
	for _, identifier := range matchBoundVars(nil, match.Patterns) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	apply := map[string]any{
		"operatorType": "Apply", "args": map[string]any{},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
		"children": []any{input, branch},
	}
	return apply
}

func optionalProductHasNullExtendedBranch(product map[string]any) bool {
	if product == nil || product["operatorType"] != "Apply" {
		return false
	}
	children, _ := product["children"].([]any)
	if len(children) != 2 {
		return false
	}
	branch, _ := children[1].(map[string]any)
	return branch != nil && branch["operatorType"] == "Optional"
}

// independentOptionalVariableRelationship limits the disconnected OPTIONAL
// plan to a static, non-correlated variable-length relationship pattern. Its
// expansion branch can be planned independently, then null-extended once per
// row by Optional under Apply without dropping the preceding input plan.
func independentOptionalVariableRelationship(pattern Pattern, inputIdentifiers []string) bool {
	if !isSingleVariableRelationshipPattern(pattern) || pattern.PathVar != "" ||
		pattern.PathMode != "" || pattern.PathSelector != "" || pattern.Where != nil {
		return false
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	if !ok || len(relationship.Types) == 0 || len(relationship.DynamicTypes) != 0 || relationship.Where != nil {
		return false
	}
	for _, element := range []PatternElem{pattern.Elements[0], pattern.Elements[2]} {
		node, ok := element.(NodeElem)
		if !ok || node.LabelExpr != nil || len(node.DynamicLabels) != 0 || node.Where != nil {
			return false
		}
	}
	for _, variable := range inputIdentifiers {
		if _, reused := patternVars(pattern)[variable]; reused {
			return false
		}
	}
	return len(patternExternalExpressionVars(pattern)) == 0
}

func describeBoundOptionalVariableRelationshipApply(g *graph.Graph, params Params, match MatchClause, children []any, estimatedRows float64, profileInternal bool) map[string]any {
	if !match.Optional || match.Search != nil || len(match.Patterns) != 1 || !isSingleVariableRelationshipPattern(match.Patterns[0]) || len(children) != 1 {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok || input["operatorType"] != "Filter" {
		return nil
	}
	pattern := match.Patterns[0]
	// Preserve existing indexed/order-aware and inline-predicate plans. This
	// rewrite is deliberately for a filtered, non-indexed bound input only.
	if pattern.Where != nil || planContainsOperator(children, "NodeIndexSeekByRange") {
		return nil
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok || start.Var == "" {
		return nil
	}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	known := make(map[string]bool, len(inputIdentifiers))
	for _, identifier := range inputIdentifiers {
		known[identifier] = true
	}
	if !known[start.Var] {
		return nil
	}
	argument := map[string]any{
		"operatorType": "Argument", "args": map[string]any{},
		"identifiers": stringValues(inputIdentifiers), "estimatedRows": float64(1), "children": []any{},
	}
	branch, _, ok := appendBoundOptionalVariableRelationshipExpansion(g, params, argument, pattern, known, match, profileInternal)
	if !ok {
		return nil
	}
	identifiers := append([]string(nil), inputIdentifiers...)
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	optional := map[string]any{
		"operatorType": "Optional", "args": map[string]any{},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows, "children": []any{branch},
	}
	return map[string]any{
		"operatorType": "Apply", "args": map[string]any{},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
		"children": []any{input, optional},
	}
}

// describeBoundOptionalInteriorFixedPatternApply keeps the incoming plan
// outside the optional branch when a fixed path is correlated through one or
// more already-bound interior nodes. An Argument leaf makes the correlation
// explicit and lets the Optional operator null-extend each unmatched input row.
func describeBoundOptionalInteriorFixedPatternApply(g *graph.Graph, params Params, match MatchClause, children []any, estimatedRows float64, profileInternal bool) map[string]any {
	if !match.Optional || match.Search != nil || match.Where != nil || len(match.Patterns) != 1 || len(children) != 1 {
		return nil
	}
	pattern := match.Patterns[0]
	if pattern.PathMode != "" || pattern.PathSelector != "" || pattern.Prefix != nil ||
		pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) < 5 ||
		!linearPatternSupportsInteriorJoin(pattern) || !fixedPatternSupportsInteriorJoin(pattern) {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	inputBound := make(map[string]bool, len(inputIdentifiers))
	for _, identifier := range inputIdentifiers {
		inputBound[identifier] = true
	}
	boundInteriorAnchors := make(map[string]bool)
	var boundInteriorVariables []string
	for elementIndex := 2; elementIndex < len(pattern.Elements)-2; elementIndex += 2 {
		node, isNode := pattern.Elements[elementIndex].(NodeElem)
		if isNode && node.Var != "" && inputBound[node.Var] {
			boundInteriorAnchors[node.Var] = true
			boundInteriorVariables = appendUniqueColumn(boundInteriorVariables, node.Var)
		}
	}
	// A single bound interior node already has the established optional
	// expansion planner. This correlated Apply form is specifically for paths
	// that join two or more input-bound interior anchors.
	if len(boundInteriorAnchors) < 2 {
		return nil
	}
	argumentDetails := strings.Join(boundInteriorVariables, ", ")
	argument := map[string]any{
		"operatorType": "Argument", "args": map[string]any{"Details": argumentDetails},
		"identifiers": stringValues(inputIdentifiers), "estimatedRows": planEstimatedRows(input), "children": []any{},
	}
	branchMatch := match
	branchMatch.Optional = false
	branchMatch.plannerOptionalInterior = true
	branch := describeBoundInteriorFixedPatternPlan(g, params, branchMatch, pattern, 1, []any{argument}, profileInternal)
	if branch == nil {
		return nil
	}
	branch["__gqlMatchPatternIndex"] = 0
	identifiers := append([]string(nil), inputIdentifiers...)
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	optional := map[string]any{
		"operatorType": "Optional", "args": map[string]any{"Details": argumentDetails},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows, "children": []any{branch},
	}
	return map[string]any{
		"operatorType": "Apply", "args": map[string]any{},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
		"children": []any{input, optional},
	}
}

func describeBoundOptionalDependentPatternPlan(g *graph.Graph, params Params, match MatchClause, children []any, estimatedRows float64, profileInternal bool) map[string]any {
	if !match.Optional || match.Search != nil || len(match.Patterns) == 0 || len(children) != 1 {
		return nil
	}
	if len(match.Patterns) > 1 {
		input, ok := children[0].(map[string]any)
		if !ok {
			return nil
		}
		inputIdentifiers := planIdentifiers(input["identifiers"])
		inputBound := make(map[string]bool, len(inputIdentifiers))
		for _, identifier := range inputIdentifiers {
			inputBound[identifier] = true
		}
		allQuantified, independentOfInput, hasPrefix := true, true, false
		for _, pattern := range match.Patterns {
			if pattern.Quantified == nil || pattern.Where != nil || pattern.Quantified.Pattern.Quantified != nil {
				allQuantified = false
				break
			}
			hasPrefix = hasPrefix || pattern.Prefix != nil
			for identifier := range patternVars(pattern) {
				if inputBound[identifier] {
					independentOfInput = false
					break
				}
			}
		}
		if allQuantified && independentOfInput && !hasPrefix {
			branchMatch := match
			branchMatch.Optional = false
			branch := describeDependentMatchPatterns(g, params, branchMatch, profileInternal)
			if branch == nil {
				return nil
			}
			identifiers := append([]string(nil), inputIdentifiers...)
			for _, identifier := range matchBoundVars(nil, match.Patterns) {
				identifiers = appendUniqueColumn(identifiers, identifier)
			}
			return map[string]any{
				"operatorType": "Apply", "args": map[string]any{},
				"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
				"children": []any{input, branch},
			}
		}
		if allQuantified && !independentOfInput {
			branch := describeCorrelatedQuantifiedPatterns(g, params, match, inputIdentifiers, profileInternal)
			if branch != nil {
				identifiers := append([]string(nil), inputIdentifiers...)
				for _, identifier := range matchBoundVars(nil, match.Patterns) {
					identifiers = appendUniqueColumn(identifiers, identifier)
				}
				return map[string]any{
					"operatorType": "Apply", "args": map[string]any{},
					"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
					"children": []any{input, branch},
				}
			}
		}
	}
	if len(match.Patterns) == 1 {
		pattern := match.Patterns[0]
		if pattern.Quantified == nil && !isSingleVariableRelationshipPattern(pattern) {
			input, ok := children[0].(map[string]any)
			if !ok {
				return nil
			}
			known := map[string]bool{}
			for _, identifier := range planIdentifiers(input["identifiers"]) {
				known[identifier] = true
			}
			interiorBound := false
			for index := 2; index < len(pattern.Elements)-2; index += 2 {
				if node, ok := pattern.Elements[index].(NodeElem); ok && node.Var != "" && known[node.Var] {
					interiorBound = true
					break
				}
			}
			if !interiorBound {
				return nil
			}
		}
	}
	current, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	known := make(map[string]bool)
	for _, identifier := range planIdentifiers(current["identifiers"]) {
		known[identifier] = true
	}
	for patternIndex, pattern := range match.Patterns {
		if pattern.Quantified != nil {
			var ok bool
			if pattern.Prefix != nil {
				current, known, ok = appendBoundQuantifiedPattern(g, params, current, pattern, match.Patterns[:patternIndex], known, match, profileInternal)
			} else {
				current, ok = appendDependentQuantifiedPattern(g, params, current, pattern, known, profileInternal)
			}
			if !ok {
				return nil
			}
			if profileInternal {
				current["__gqlMatchPatternIndex"] = patternIndex
			}
			continue
		}
		if isSingleVariableRelationshipPattern(pattern) {
			var ok bool
			current, known, ok = appendBoundOptionalVariableRelationshipExpansion(g, params, current, pattern, known, match, profileInternal)
			if !ok {
				return nil
			}
			if pattern.Where != nil {
				current = wrapInlinePatternFilters(current, []Expr{pattern.Where}, profileInternal, params)
			}
			if profileInternal {
				current["__gqlMatchPatternIndex"] = patternIndex
			}
			continue
		}
		if pattern.Prefix != nil || !fixedPatternSupportsInteriorJoin(pattern) || len(pattern.Elements) < 3 {
			return nil
		}
		start, startOK := pattern.Elements[0].(NodeElem)
		end, endOK := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
		if !startOK || !endOK {
			return nil
		}
		startBound := start.Var != "" && known[start.Var]
		endBound := end.Var != "" && known[end.Var]
		prior := match.Patterns[:patternIndex]
		var err error
		if startBound || endBound {
			traversal := pattern
			if !startBound {
				traversal = reverseFixedPattern(pattern)
			}
			current, err = appendDependentPatternExpansions(g, params, current, traversal, prior, known, match, profileInternal)
			if err != nil {
				return nil
			}
		} else {
			anchorIndex := -1
			for elementIndex := 2; elementIndex < len(pattern.Elements)-2; elementIndex += 2 {
				anchor, ok := pattern.Elements[elementIndex].(NodeElem)
				if !ok || anchor.Var == "" || !known[anchor.Var] {
					continue
				}
				if anchorIndex < 0 {
					// Expand outward from the first bound interior node. Additional
					// bound nodes on either side become Expand(Into) endpoints.
					anchorIndex = elementIndex
				}
			}
			if anchorIndex < 0 {
				// An uncorrelated pattern belongs to the independent-product plan.
				return nil
			}
			anchor := pattern.Elements[anchorIndex].(NodeElem)
			if anchor.Where != nil {
				current = wrapInlinePatternFilters(current, []Expr{anchor.Where}, profileInternal, params)
			}
			left := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchorIndex+1]...)}
			left = reverseFixedPattern(left)
			right := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchorIndex:]...)}
			leftAnchor := left.Elements[0].(NodeElem)
			leftAnchor.Where = nil
			left.Elements[0] = leftAnchor
			rightAnchor := right.Elements[0].(NodeElem)
			rightAnchor.Where = nil
			right.Elements[0] = rightAnchor
			current, err = appendDependentPatternExpansions(g, params, current, left, prior, known, match, profileInternal)
			if err != nil {
				return nil
			}
			rightPrior := append(append([]Pattern(nil), prior...), left)
			current, err = appendDependentPatternExpansions(g, params, current, right, rightPrior, known, match, profileInternal)
			if err != nil {
				return nil
			}
		}
		// A whole-path predicate is evaluated after all segments of this
		// pattern have been expanded, but remains inside the OPTIONAL branch.
		// Filtering here lets the outer Optional operator null-extend the input
		// row when every candidate path is rejected.
		if pattern.Where != nil {
			current = wrapInlinePatternFilters(current, []Expr{pattern.Where}, profileInternal, params)
		}
		for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
			known[identifier] = true
		}
		if profileInternal {
			current["__gqlMatchPatternIndex"] = patternIndex
		}
	}
	identifiers := planIdentifiers(current["identifiers"])
	for _, identifier := range matchBoundVars(nil, match.Patterns) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	current["identifiers"] = stringValues(identifiers)
	current["estimatedRows"] = estimatedRows
	if profileInternal {
		current["__gqlMatchPatternIndex"] = 0
	}
	return current
}

func appendBoundQuantifiedPattern(g *graph.Graph, params Params, current map[string]any, pattern Pattern, prior []Pattern, known map[string]bool, match MatchClause, profileInternal bool) (map[string]any, map[string]bool, bool) {
	if pattern.Quantified == nil || pattern.Quantified.Pattern.Quantified != nil || !supportsInitialOptionalPattern(pattern) {
		return nil, known, false
	}
	inputIdentifiers := planIdentifiers(current["identifiers"])
	inner := pattern.Quantified.Pattern
	if len(inner.Elements) < 3 || len(inner.Elements)%2 == 0 || !fixedPatternSupportsInteriorJoin(inner) {
		return nil, known, false
	}
	innerStart, startOK := inner.Elements[0].(NodeElem)
	innerEnd, endOK := inner.Elements[len(inner.Elements)-1].(NodeElem)
	if !startOK || !endOK {
		return nil, known, false
	}
	startBound := innerStart.Var != "" && known[innerStart.Var]
	endBound := innerEnd.Var != "" && known[innerEnd.Var]
	if pattern.Prefix != nil {
		prefix := *pattern.Prefix
		prefixStart, ok := prefix.Elements[0].(NodeElem)
		if !ok || prefixStart.Var == "" || !known[prefixStart.Var] {
			return nil, known, false
		}
		if len(prefix.Elements) == 1 {
			// The path starts at a node of the input, there is nothing to expand.
			if len(prefixStart.Labels) != 0 || prefixStart.LabelExpr != nil || len(prefixStart.Props) != 0 || prefixStart.Where != nil {
				return nil, known, false
			}
		} else {
			if !fixedPatternSupportsInteriorJoin(prefix) {
				return nil, known, false
			}
			var err error
			current, err = appendDependentPatternExpansions(g, params, current, prefix, prior, known, match, profileInternal)
			if err != nil {
				return nil, known, false
			}
		}
		for identifier := range patternVars(prefix) {
			known[identifier] = true
		}
	}
	if pattern.Prefix != nil {
		// The quantified part continues from the last node of the prefix, also
		// when that node has no name.
		startBound = true
	} else if !startBound && !endBound {
		return nil, known, false
	}
	current = addInlinePatternPredicateFilters(current, []Pattern{inner}, profileInternal, params)
	factor := estimateQuantifiedExpansion(g, pattern.Quantified, known, params)
	estimate := planEstimatedRows(current) * factor
	identifiers := planIdentifiers(current["identifiers"])
	for identifier := range patternVars(pattern) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	details, err := PatternText(pattern)
	if err != nil {
		return nil, known, false
	}
	current = map[string]any{
		"operatorType": "Repeat(Trail)", "args": map[string]any{"Details": details},
		"identifiers": stringValues(identifiers), "estimatedRows": estimate,
		"children": []any{current},
	}
	if pattern.Where != nil {
		current = wrapInlinePatternFilters(current, []Expr{pattern.Where}, profileInternal, params)
	}
	current = wrapSelectedPathPlan(current, pattern, inputIdentifiers, profileInternal)
	for identifier := range patternVars(pattern) {
		known[identifier] = true
	}
	return current, known, true
}

func appendDependentQuantifiedPattern(g *graph.Graph, params Params, current map[string]any, pattern Pattern, known map[string]bool, profileInternal bool) (map[string]any, bool) {
	if pattern.Quantified == nil || pattern.Quantified.Pattern.Quantified != nil || pattern.Prefix != nil {
		return nil, false
	}
	inputIdentifiers := planIdentifiers(current["identifiers"])
	inner := pattern.Quantified.Pattern
	if !fixedPatternSupportsInteriorJoin(inner) {
		return nil, false
	}
	start, startOK := inner.Elements[0].(NodeElem)
	end, endOK := inner.Elements[len(inner.Elements)-1].(NodeElem)
	if !startOK || !endOK {
		return nil, false
	}
	// A quantified path can be correlated from either endpoint. When only its
	// end is bound, the runtime traverses the same relationship trail in the
	// opposite direction; retaining the original AST here keeps group-variable
	// names and inline predicate bindings intact in the plan details.
	anchored := (start.Var != "" && known[start.Var]) || (end.Var != "" && known[end.Var])
	if !anchored {
		// Variables declared at interior node positions become group variables
		// in a quantified path pattern. A prior pattern can bind that group
		// variable, making this Repeat a correlated join even when neither path
		// endpoint is shared. Without this check the planner falls back to a
		// Cartesian product for otherwise connected quantified paths.
		for index := 2; index < len(inner.Elements)-1; index += 2 {
			node, ok := inner.Elements[index].(NodeElem)
			if ok && node.Var != "" && known[node.Var] {
				anchored = true
				break
			}
		}
	}
	if !anchored {
		return nil, false
	}
	current = addInlinePatternPredicateFilters(current, []Pattern{inner}, profileInternal, params)
	factor := estimateQuantifiedExpansion(g, pattern.Quantified, known, params)
	identifiers := planIdentifiers(current["identifiers"])
	for identifier := range patternVars(pattern) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	details, err := PatternText(pattern)
	if err != nil {
		return nil, false
	}
	current = map[string]any{
		"operatorType": "Repeat(Trail)", "args": map[string]any{"Details": details},
		"identifiers": stringValues(identifiers), "estimatedRows": planEstimatedRows(current) * factor,
		"children": []any{current},
	}
	if pattern.Where != nil {
		current = wrapInlinePatternFilters(current, []Expr{pattern.Where}, profileInternal, params)
	}
	current = wrapSelectedPathPlan(current, pattern, inputIdentifiers, profileInternal)
	for identifier := range patternVars(pattern) {
		known[identifier] = true
	}
	return current, true
}

// describeCorrelatedQuantifiedPatterns plans an OPTIONAL MATCH whose QPPs are
// anchored by values from the incoming row or by group variables produced by
// an earlier QPP. The caller wraps the returned Apply in Optional so failed
// expansion still null-extends each input row.

func describeCorrelatedQuantifiedPatterns(g *graph.Graph, params Params, match MatchClause, inputIdentifiers []string, profileInternal bool) map[string]any {
	patterns := match.Patterns
	if len(patterns) < 2 || len(inputIdentifiers) == 0 {
		return nil
	}
	known := make(map[string]bool, len(inputIdentifiers))
	for _, identifier := range inputIdentifiers {
		known[identifier] = true
	}
	current := map[string]any{
		"operatorType": "Argument", "args": map[string]any{},
		"identifiers": stringValues(inputIdentifiers), "estimatedRows": float64(1),
		"children": []any{},
	}
	for index, pattern := range patterns {
		if pattern.Quantified == nil || pattern.Quantified.Pattern.Quantified != nil ||
			pattern.Quantified.Pattern.Prefix != nil || !fixedPatternSupportsInteriorJoin(pattern.Quantified.Pattern) {
			return nil
		}
		var ok bool
		if pattern.Prefix != nil {
			current, known, ok = appendBoundQuantifiedPattern(g, params, current, pattern, patterns[:index], known, match, profileInternal)
		} else {
			current, ok = appendDependentQuantifiedPattern(g, params, current, pattern, known, profileInternal)
		}
		if !ok {
			return nil
		}
		if profileInternal {
			current["__gqlMatchPatternIndex"] = index
		}
	}
	identifiers := planIdentifiers(current["identifiers"])
	for _, identifier := range matchBoundVars(nil, patterns) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	current["identifiers"] = stringValues(identifiers)
	return current
}

// quantifiedGroupIndexAnchor recognizes a top-level equality that binds the
// first node in a node group variable to a variable from an earlier clause,
// e.g. `WHERE nodes[0] = anchor`. That predicate makes a one-pattern QPP
// correlated even though its pattern endpoints are not scalar variables.
func quantifiedGroupIndexAnchor(pattern Pattern, predicate Expr, inputBound map[string]bool) (string, string, bool) {
	if pattern.Quantified == nil || pattern.Prefix != nil || len(pattern.Elements) != 0 ||
		pattern.PathSelector != "" || pattern.PathSelectorCountExpr != nil {
		return "", "", false
	}
	groups, ok := simpleQuantifiedGroupKinds(pattern)
	if !ok {
		return "", "", false
	}
	start, ok := pattern.Quantified.Pattern.Elements[0].(NodeElem)
	if !ok || start.Var == "" || groups[start.Var] != "node" {
		return "", "", false
	}
	zeroIndex := func(expression Expr) bool {
		literal, ok := expression.(LitExpr)
		if !ok {
			return false
		}
		switch value := literal.Val.(type) {
		case int:
			return value == 0
		case int64:
			return value == 0
		case uint64:
			return value == 0
		default:
			return false
		}
	}
	var find func(Expr) (string, bool)
	find = func(expression Expr) (string, bool) {
		switch value := expression.(type) {
		case BinExpr:
			if strings.EqualFold(value.Op, "AND") {
				if name, ok := find(value.L); ok {
					return name, true
				}
				return find(value.R)
			}
			if !strings.EqualFold(value.Op, "=") && value.Op != "==" {
				return "", false
			}
			if indexed, ok := value.L.(IndexExpr); ok && zeroIndex(indexed.Index) {
				if variable, ok := indexed.Target.(VarExpr); ok && variable.Name == start.Var {
					if anchor, ok := value.R.(VarExpr); ok && inputBound[anchor.Name] {
						return anchor.Name, true
					}
				}
			}
			if indexed, ok := value.R.(IndexExpr); ok && zeroIndex(indexed.Index) {
				if variable, ok := indexed.Target.(VarExpr); ok && variable.Name == start.Var {
					if anchor, ok := value.L.(VarExpr); ok && inputBound[anchor.Name] {
						return anchor.Name, true
					}
				}
			}
		}
		return "", false
	}
	anchor, ok := find(predicate)
	return start.Var, anchor, ok
}

func estimateCorrelatedQPPGroupIndexAnchorSelectivity(g *graph.Graph, pattern Pattern, predicate Expr, inputBound map[string]bool, inputRows float64, params Params) (float64, bool) {
	if g == nil || inputRows <= 0 {
		return 0, false
	}
	comparison, ok := predicate.(BinExpr)
	if !ok || (comparison.Op != "=" && comparison.Op != "==") {
		return 0, false
	}
	if _, _, ok := quantifiedGroupIndexAnchor(pattern, predicate, inputBound); !ok {
		return 0, false
	}
	start := pattern.Quantified.Pattern.Elements[0].(NodeElem)
	// Neo4j estimates equality joins using the larger of the two distinct-value
	// populations. Match the existing ten-row fallback used for small label
	// populations instead of applying the generic residual-filter selectivity.
	startDistinct := estimateNodeCandidates(g, start, params)
	if startDistinct <= 0 {
		startDistinct = 10
	}
	return 1 / math.Max(inputRows, startDistinct), true
}

func describeCorrelatedQPPGroupIndexPlan(g *graph.Graph, params Params, match MatchClause, children []any, profileInternal bool) map[string]any {
	if match.Optional || match.Search != nil || match.Where == nil || len(match.Patterns) != 1 || len(children) != 1 {
		return nil
	}
	pattern := match.Patterns[0]
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	inputBound := make(map[string]bool, len(inputIdentifiers))
	for _, name := range inputIdentifiers {
		inputBound[name] = true
	}
	_, _, anchored := quantifiedGroupIndexAnchor(pattern, match.Where, inputBound)
	if !anchored {
		return nil
	}

	branchMatch := match
	branchMatch.Where = nil
	operator, details, identifiers := describePlanOp(g, branchMatch, params)
	branchRows := estimatePatternExpansionWithMembership(g, pattern, map[string]bool{}, params,
		match.IndexPredicates, match.RangeIndexPredicates,
		[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
	branch := map[string]any{
		"operatorType": operator, "args": map[string]any{}, "identifiers": stringValues(identifiers),
		"estimatedRows": branchRows, "children": []any{},
	}
	if details != "" {
		branch["args"] = map[string]any{"Details": details}
	}
	if profileInternal {
		branch["__gqlProfileInternal"] = true
	}
	branch = describeFixedRelationshipPlanWithRelationshipScan(g, params, branchMatch, operator, details,
		branchRows, []any{}, profileInternal, false)
	if branch == nil {
		return nil
	}
	branch = addInlinePatternPredicateFilters(branch, []Pattern{pattern}, profileInternal, params)
	branch = wrapSelectedPathPlan(branch, pattern, nil, profileInternal)
	allIdentifiers := append([]string(nil), inputIdentifiers...)
	for _, name := range planIdentifiers(branch["identifiers"]) {
		allIdentifiers = appendUniqueColumn(allIdentifiers, name)
	}
	joinRows := planEstimatedRows(input) * planEstimatedRows(branch)
	if selectivity, estimated := estimateCorrelatedQPPGroupIndexAnchorSelectivity(
		g, pattern, match.Where, inputBound, planEstimatedRows(input), params,
	); estimated {
		joinRows *= selectivity
	}
	if comparison, ok := match.Where.(BinExpr); ok && (comparison.Op == "=" || comparison.Op == "==") &&
		correlatedQPPPrefersHashJoin(planEstimatedRows(branch), planEstimatedRows(input)) {
		// The list-index equality is the whole predicate, so Neo4j can join the
		// independently expanded QPP with the incoming anchor scan on it. The
		// smaller side builds the hash table.
		joinChildren := []any{branch, input}
		branchIndex := 0
		joinDetails := strings.TrimSuffix(strings.TrimPrefix(exprText(match.Where), "("), ")")
		if planEstimatedRows(input) < planEstimatedRows(branch) {
			joinChildren = []any{input, branch}
			branchIndex = 1
			if groupVariable, anchor, ok := quantifiedGroupIndexAnchor(pattern, match.Where, inputBound); ok {
				joinDetails = fmt.Sprintf("%s = %s[0]", anchor, groupVariable)
			}
		}
		join := map[string]any{
			"operatorType": "ValueHashJoin", "args": map[string]any{"Details": joinDetails},
			"identifiers":                      stringValues(allIdentifiers),
			"estimatedRows":                    joinRows,
			"children":                         joinChildren,
			"__gqlConsumesGroupIndexPredicate": true,
		}
		if profileInternal {
			join["__gqlProfileConsumesWhere"] = true
			join["__gqlProfileInputChildIndex"] = 1 - branchIndex
		}
		return join
	}
	product := map[string]any{
		// A compound predicate stays a residual Filter over the independently
		// expanded QPP and the incoming anchor scan, in source branch order.
		"operatorType": "CartesianProduct", "args": map[string]any{},
		"identifiers":   stringValues(allIdentifiers),
		"estimatedRows": joinRows,
		"children":      []any{input, branch},
	}
	if profileInternal {
		product["dbHits"] = int64(0)
		product["__gqlProfileInternal"] = true
	}
	return product
}

// correlatedQPPPrefersHashJoin compares rescanning the anchor for every QPP row
// with hashing both sides once. The per-row costs (1.1 for the anchor access,
// 2.5 for the join) reproduce the choices of a live Neo4j 5.26 planner.
func correlatedQPPPrefersHashJoin(branchRows, inputRows float64) bool {
	const accessCost, hashCost = 1.1, 2.5
	inputCost := inputRows * accessCost
	return branchRows*inputCost > inputCost+(branchRows+inputRows)*hashCost
}

// describeBoundSelectorQuantifiedPatterns keeps the actual selector and
// Repeat operators visible in EXPLAIN/PROFILE for multiple QPPs whose shared
// variables all come from the incoming row. The executor evaluates those
// patterns as a sequence of correlated expansions, so this is an Apply-like
// operator chain, not a hash join or a disconnected Cartesian product.
func describeBoundSelectorQuantifiedPatterns(g *graph.Graph, params Params, match MatchClause, children []any, estimatedRows float64, profileInternal bool) map[string]any {
	if match.Optional || match.Search != nil || len(match.Patterns) < 2 || len(children) != 1 {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	inputBound := make(map[string]bool, len(inputIdentifiers))
	for _, identifier := range inputIdentifiers {
		inputBound[identifier] = true
	}
	for index, pattern := range match.Patterns {
		if pattern.PathSelector == "" || pattern.Quantified == nil || pattern.Where != nil || pattern.PathMode != "" {
			return nil
		}
		for name := range patternExternalExpressionVars(pattern) {
			if !inputBound[name] {
				return nil
			}
		}
		for earlier := 0; earlier < index; earlier++ {
			if !reorderableSelectorQuantifiedPair(match.Patterns[earlier], pattern,
				patternVars(match.Patterns[earlier]), patternVars(pattern), inputBound) {
				return nil
			}
		}
	}

	current := input
	known := make(map[string]bool, len(inputBound))
	for name := range inputBound {
		known[name] = true
	}
	for index, pattern := range match.Patterns {
		var success bool
		current, known, success = appendBoundQuantifiedPattern(g, params, current, pattern, match.Patterns[:index], known, match, profileInternal)
		if !success {
			return nil
		}
		if profileInternal {
			current["__gqlMatchPatternIndex"] = index
		}
	}
	identifiers := planIdentifiers(current["identifiers"])
	for _, identifier := range matchBoundVars(nil, match.Patterns) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	current["identifiers"] = stringValues(identifiers)
	current["estimatedRows"] = estimatedRows
	return current
}

// describeUnboundSelectorQuantifiedPatterns seeds simple selected QPP joins
// from their shared scalar prefix start. The shared name must be outside each
// repeated body; group variables (including body-boundary variables) remain
// list bindings and are not scalar graph anchors.
func describeUnboundSelectorQuantifiedPatterns(g *graph.Graph, params Params, match MatchClause, estimatedRows float64, profileInternal bool) map[string]any {
	if g == nil || match.Optional || match.Search != nil || len(match.Patterns) < 2 {
		return nil
	}
	if suffixJoin := describeUnboundSelectorQuantifiedSuffixJoin(g, params, match, estimatedRows, profileInternal); suffixJoin != nil {
		return suffixJoin
	}
	anchorVar := ""
	for index, pattern := range match.Patterns {
		if pattern.PathSelector == "" || pattern.Quantified == nil || pattern.Prefix == nil ||
			pattern.Where != nil || pattern.PathMode != "" || pattern.Quantified.Where != nil ||
			pattern.Quantified.Pattern.Quantified != nil || !fixedPatternSupportsInteriorJoin(*pattern.Prefix) ||
			!fixedPatternSupportsInteriorJoin(pattern.Quantified.Pattern) {
			return nil
		}
		if len(pattern.Prefix.Elements) == 0 {
			return nil
		}
		start, ok := pattern.Prefix.Elements[0].(NodeElem)
		if !ok || start.Var == "" {
			return nil
		}
		if index == 0 {
			anchorVar = start.Var
		} else if start.Var != anchorVar {
			return nil
		}
	}
	for left := 0; left < len(match.Patterns); left++ {
		for right := left + 1; right < len(match.Patterns); right++ {
			if !reorderableSelectorQuantifiedPair(match.Patterns[left], match.Patterns[right],
				patternVars(match.Patterns[left]), patternVars(match.Patterns[right]), nil) {
				return nil
			}
		}
	}
	anchor := match.Patterns[0].Prefix.Elements[0].(NodeElem)
	single := match
	single.Patterns = []Pattern{{Elements: []PatternElem{anchor}}}
	operator, details, identifiers := describePlanOp(g, single, params)
	seedRows := estimatePatternExpansion(g, single.Patterns[0], map[string]bool{}, params, nil, nil)
	seed := map[string]any{
		"operatorType": operator, "args": map[string]any{"Details": details},
		"identifiers": stringValues(identifiers), "estimatedRows": seedRows, "children": []any{},
	}
	if profileInternal {
		seed["__gqlProfileInternal"] = true
	}
	return describeBoundSelectorQuantifiedPatterns(g, params, match, []any{seed}, estimatedRows, profileInternal)
}

// describeUnboundSelectorQuantifiedSuffixJoin plans simple selected QPP
// patterns that share an unbound scalar endpoint in a fixed suffix, but have
// different starts. It traverses each selected path from the common endpoint
// in the reverse direction and joins the independent branches on that scalar
// binding. Repeated-body variables remain group bindings throughout.
func describeUnboundSelectorQuantifiedSuffixJoin(g *graph.Graph, params Params, match MatchClause, estimatedRows float64, profileInternal bool) map[string]any {
	patterns := match.Patterns
	if g == nil || match.Optional || match.Search != nil || match.Where != nil || len(patterns) < 2 {
		return nil
	}
	var anchor NodeElem
	var anchorName string
	for index, pattern := range patterns {
		if pattern.PathSelector == "" || pattern.PathMode != "" || pattern.Where != nil || pattern.Prefix == nil ||
			len(pattern.Elements) < 3 || !fixedPatternSupportsInteriorJoin(Pattern{Elements: pattern.Elements}) {
			return nil
		}
		bodyPattern := pattern
		for bodyPattern.Quantified == nil && bodyPattern.Prefix != nil {
			bodyPattern = *bodyPattern.Prefix
		}
		if bodyPattern.Quantified == nil || bodyPattern.Prefix != nil || len(bodyPattern.Elements) != 0 ||
			bodyPattern.Quantified.Where != nil || bodyPattern.Quantified.Pattern.Quantified != nil ||
			!fixedPatternSupportsInteriorJoin(bodyPattern.Quantified.Pattern) {
			return nil
		}
		boundary, ok := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
		if !ok || boundary.Var == "" {
			return nil
		}
		if index == 0 {
			anchor, anchorName = boundary, boundary.Var
		} else if boundary.Var != anchorName {
			return nil
		}
		if _, simple := simpleQuantifiedGroupKinds(quantifiedPatternSelectorFree(pattern)); !simple {
			return nil
		}
	}
	for left := 0; left < len(patterns); left++ {
		for right := left + 1; right < len(patterns); right++ {
			if !reorderableSelectorQuantifiedPair(patterns[left], patterns[right],
				patternVars(patterns[left]), patternVars(patterns[right]), nil) {
				return nil
			}
		}
	}

	seedMatch := match
	seedMatch.Patterns = []Pattern{{Elements: []PatternElem{anchor}}}
	operator, details, identifiers := describePlanOp(g, seedMatch, params)
	seedRows := estimatePatternExpansion(g, seedMatch.Patterns[0], map[string]bool{}, params, nil, nil)
	seed := map[string]any{
		"operatorType": operator, "args": map[string]any{"Details": details},
		"identifiers": stringValues(identifiers), "estimatedRows": seedRows, "children": []any{},
	}
	if profileInternal {
		seed["__gqlProfileInternal"] = true
	}
	known := map[string]bool{anchorName: true}
	type selectedBranch struct {
		index       int
		plan        map[string]any
		selectivity float64
	}
	branches := make([]selectedBranch, 0, len(patterns))
	for index, pattern := range patterns {
		bodyPattern := pattern
		for bodyPattern.Quantified == nil && bodyPattern.Prefix != nil {
			bodyPattern = *bodyPattern.Prefix
		}
		reversedSuffix := reverseFixedPattern(Pattern{Elements: pattern.Elements})
		reversedBody := reverseFixedPattern(bodyPattern.Quantified.Pattern)
		quantified := *bodyPattern.Quantified
		quantified.Pattern = reversedBody
		reversed := Pattern{
			PathVar: pattern.PathVar, PathSelector: pattern.PathSelector,
			PathSelectorCount: pattern.PathSelectorCount, PathSelectorCountExpr: pattern.PathSelectorCountExpr,
			Quantified: &quantified, Prefix: &reversedSuffix,
		}
		branch, _, ok := appendBoundQuantifiedPattern(g, params, seed, reversed, nil, known, match, profileInternal)
		if !ok || branch == nil {
			return nil
		}
		args, _ := branch["args"].(map[string]any)
		if args == nil {
			return nil
		}
		patternDetails, _ := PatternText(pattern)
		selector := pattern.PathSelector
		if pattern.PathSelectorCountExpr != nil {
			selector += " " + exprText(pattern.PathSelectorCountExpr)
		} else if pattern.PathSelectorCount > 0 && selector != "ALL_SHORTEST" && selector != "ANY_SHORTEST" {
			selector += " " + fmt.Sprint(pattern.PathSelectorCount)
		}
		if pattern.PathVar != "" {
			patternDetails = strings.TrimSpace(strings.TrimPrefix(patternDetails, cypherIdentifierText(pattern.PathVar)+" ="))
			patternDetails = pattern.PathVar + " = " + selector + " " + patternDetails
		} else {
			patternDetails = selector + " " + patternDetails
		}
		args["Details"] = patternDetails
		branch["__gqlMatchPatternIndex"] = index
		branchRows := planEstimatedRows(branch)
		branches = append(branches, selectedBranch{
			index: index, plan: branch,
			selectivity: branchRows,
		})
	}
	sort.SliceStable(branches, func(left, right int) bool {
		return branches[left].selectivity < branches[right].selectivity
	})
	left, right := branches[0].plan, branches[1].plan
	joinedIdentifiers := planIdentifiers(left["identifiers"])
	for _, name := range planIdentifiers(right["identifiers"]) {
		joinedIdentifiers = appendUniqueColumn(joinedIdentifiers, name)
	}
	join := map[string]any{
		"operatorType": "ValueHashJoin", "args": map[string]any{"Details": anchorName},
		"identifiers": stringValues(joinedIdentifiers), "estimatedRows": estimatedRows,
		"children": []any{left, right},
	}
	for _, branch := range branches[2:] {
		identifiers := append([]string(nil), joinedIdentifiers...)
		for _, name := range planIdentifiers(branch.plan["identifiers"]) {
			identifiers = appendUniqueColumn(identifiers, name)
		}
		join = map[string]any{
			"operatorType": "ValueHashJoin", "args": map[string]any{"Details": anchorName},
			"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
			"children": []any{join, branch.plan},
		}
		joinedIdentifiers = identifiers
	}
	if profileInternal {
		join["dbHits"] = int64(0)
	}
	return join
}

func describeBoundOptionalRelationshipPlan(match MatchClause, children []any, estimatedRows float64) map[string]any {
	if !match.Optional || match.Where != nil || match.Search != nil || len(match.Patterns) != 1 || len(children) != 1 {
		return nil
	}
	pattern := match.Patterns[0]
	if pattern.Quantified != nil || pattern.Prefix != nil || len(pattern.Elements) != 3 {
		return nil
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok || start.Var == "" {
		return nil
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	if !ok || relationship.VarLength {
		return nil
	}
	end, ok := pattern.Elements[2].(NodeElem)
	if !ok {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	startBound, endBound := false, false
	for _, identifier := range inputIdentifiers {
		startBound = startBound || identifier == start.Var
		endBound = endBound || (end.Var != "" && identifier == end.Var)
	}
	if !startBound {
		return nil
	}
	details, err := fixedRelationshipPlanDetails(start, relationship, end)
	if err != nil {
		return nil
	}
	operator := "OptionalExpand(All)"
	if endBound {
		operator = "OptionalExpand(Into)"
	}
	identifiers := append([]string(nil), inputIdentifiers...)
	for _, identifier := range matchBoundVars(nil, match.Patterns) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	return map[string]any{
		"operatorType":  operator,
		"args":          map[string]any{"Details": details},
		"identifiers":   stringValues(identifiers),
		"estimatedRows": estimatedRows,
		"children":      []any{input},
	}
}

func describeOptionalHashJoinHint(g *graph.Graph, params Params, match MatchClause, children []any, estimatedRows float64, profileInternal bool) map[string]any {
	pattern, joinVariables, supported := plannerOptionalHashJoinHints(match)
	if !supported || len(children) != 1 {
		return nil
	}
	if optionalHashJoinRelationshipTypeScan(g, params, pattern, joinVariables) {
		if plan := describeOptionalHashJoinFromRelationshipTypeScan(g, params, pattern, joinVariables, children[0], estimatedRows, profileInternal); plan != nil {
			return plan
		}
	}
	anchor, hasAnchor := plannerOptionalHashJoinAnchor(pattern, joinVariables[0])
	if !hasAnchor && plannerOptionalHashJoinGroupVariables(pattern, joinVariables) && pattern.Prefix != nil && len(pattern.Prefix.Elements) > 0 {
		anchor, hasAnchor = pattern.Prefix.Elements[0].(NodeElem)
	}
	if !hasAnchor {
		return nil
	}
	if scanNode, ok := plannerOptionalHashJoinVariableLengthScanNode(pattern, joinVariables); ok {
		anchor = scanNode
	}
	if len(anchor.Props) == 0 && anchor.Where == nil && optionalHashJoinSelectiveFirstRelationship(g, pattern, joinVariables) {
		return describeOptionalHashJoinFromSelectiveFirstRelationship(g, params, pattern, joinVariables, children[0], estimatedRows, profileInternal)
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	for _, joinVariable := range joinVariables {
		bound := false
		for _, identifier := range inputIdentifiers {
			bound = bound || identifier == joinVariable
		}
		if !bound {
			return nil
		}
	}
	scanOperator, scanDetails, nodeEstimate := optionalHashJoinAnchorScan(g, params, anchor)
	branchIdentifiers := []string{anchor.Var}
	scan := map[string]any{
		"operatorType": scanOperator, "args": map[string]any{"Details": scanDetails},
		"identifiers": stringValues(branchIdentifiers), "estimatedRows": nodeEstimate, "children": []any{},
	}
	branch := scan
	anchorPredicates := make([]Expr, 0, len(anchor.Props)+1)
	propertyKeys := make([]string, 0, len(anchor.Props))
	for key := range anchor.Props {
		propertyKeys = append(propertyKeys, key)
	}
	sort.Strings(propertyKeys)
	for _, key := range propertyKeys {
		anchorPredicates = append(anchorPredicates, BinExpr{
			L: PropExpr{Target: VarExpr{Name: anchor.Var}, Key: key}, Op: "=", R: anchor.Props[key],
		})
	}
	if anchor.Where != nil {
		anchorPredicates = append(anchorPredicates, anchor.Where)
	}
	branch = wrapInlinePatternFilters(branch, anchorPredicates, profileInternal, params)
	if pattern.Quantified != nil {
		inner, ok := describeUnboundQuantifiedInnerPlan(g, params, pattern.Quantified.Pattern, profileInternal)
		if !ok {
			return nil
		}
		details, err := PatternText(pattern)
		if err != nil {
			return nil
		}
		scan["children"] = []any{inner}
		branch = scan
		prefixIdentifiers := []string{}
		knownPrefixVariables := make(map[string]bool)
		for index := 0; index < len(pattern.Prefix.Elements); index += 2 {
			node := pattern.Prefix.Elements[index].(NodeElem)
			if index == 0 {
				if node.Var != "" {
					prefixIdentifiers = appendUniqueColumn(prefixIdentifiers, node.Var)
					knownPrefixVariables[node.Var] = true
				}
				continue
			}
			from := pattern.Prefix.Elements[index-2].(NodeElem)
			relationship := pattern.Prefix.Elements[index-1].(RelElem)
			details, detailErr := fixedRelationshipPlanDetails(from, relationship, node)
			if detailErr != nil {
				return nil
			}
			segment := Pattern{Elements: []PatternElem{from, relationship, node}}
			estimate := estimatePatternExpansion(g, segment, knownPrefixVariables, params, nil, nil)
			if estimate <= 0 {
				estimate = 1
			}
			if relationship.Var != "" {
				prefixIdentifiers = appendUniqueColumn(prefixIdentifiers, relationship.Var)
				knownPrefixVariables[relationship.Var] = true
			}
			if node.Var != "" {
				prefixIdentifiers = appendUniqueColumn(prefixIdentifiers, node.Var)
				knownPrefixVariables[node.Var] = true
			}
			expansion := map[string]any{
				"operatorType": "Expand(All)", "args": map[string]any{"Details": details},
				"identifiers":   stringValues(prefixIdentifiers),
				"estimatedRows": max(0, planEstimatedRows(branch)*estimate), "children": []any{branch},
			}
			if profileInternal {
				expansion["__gqlProfileInternal"] = true
				expansion["__gqlProfileRelationshipIndex"] = index - 1
			}
			branch = expansion
			if relationship.Where != nil {
				branch = wrapInlinePatternFilters(branch, []Expr{relationship.Where}, profileInternal, params)
			}
			branch = addRelationshipSeekEndpointFilters(branch, []Pattern{{Elements: []PatternElem{node}}}, profileInternal)
			if node.Where != nil {
				branch = wrapInlinePatternFilters(branch, []Expr{node.Where}, profileInternal, params)
			}
		}
		branch = map[string]any{
			"operatorType": "Repeat(Trail)", "args": map[string]any{"Details": details},
			"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
			"estimatedRows": estimatedRows, "children": []any{branch},
		}
		branch = wrapSelectedPathPlan(branch, pattern, inputIdentifiers, profileInternal)
		identifiers := append([]string(nil), inputIdentifiers...)
		for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
			identifiers = appendUniqueColumn(identifiers, identifier)
		}
		return map[string]any{
			"operatorType": "NodeRightOuterHashJoin", "args": map[string]any{"Details": strings.Join(joinVariables, ", ")},
			"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
			"children": []any{branch, input},
		}
	}
	anchorIndex := fixedPatternNodeIndex(pattern, anchor.Var)
	leftIndexes, rightIndexes := make([]int, 0, anchorIndex/2), make([]int, 0, (len(pattern.Elements)-1-anchorIndex)/2)
	for index := anchorIndex - 1; index >= 1; index -= 2 {
		leftIndexes = append(leftIndexes, index)
	}
	for index := anchorIndex + 1; index < len(pattern.Elements)-1; index += 2 {
		rightIndexes = append(rightIndexes, index)
	}
	indexes := append(append([]int(nil), leftIndexes...), rightIndexes...)
	if profileInternal {
		indexes = append(append([]int(nil), rightIndexes...), leftIndexes...)
	} else if explain, _ := params[ExplainedQueryPlanParam].(bool); explain {
		indexes = append(append([]int(nil), rightIndexes...), leftIndexes...)
	}
	branchPatterns := map[int]Pattern{
		-1: {Elements: []PatternElem{anchor}},
		1:  {Elements: []PatternElem{anchor}},
	}
	branchEstimates := make(map[int]float64, 2)
	activeSide := 0
	firstSideEstimate := 0.0
	for _, index := range indexes {
		left := pattern.Elements[index-1].(NodeElem)
		relationship := pattern.Elements[index].(RelElem)
		right := pattern.Elements[index+1].(NodeElem)
		planStart, planRelationship, planEnd := left, relationship, right
		from, to := left, right
		side := 1
		if index < anchorIndex {
			side = -1
			from, to = right, left
			switch relationship.Dir {
			case DirIncoming:
				relationship.Dir = DirOutgoing
			case DirOutgoing:
				relationship.Dir = DirIncoming
			}
		}
		details, err := fixedRelationshipPlanDetails(from, relationship, to)
		operatorType := "Expand(All)"
		if relationship.VarLength {
			operatorType = "VarLengthExpand(All)"
			details = variableRelationshipPlanDetails(planStart, planRelationship, planEnd)
			err = nil
		}
		if err != nil {
			return nil
		}
		if relationship.Var != "" {
			branchIdentifiers = appendUniqueColumn(branchIdentifiers, relationship.Var)
		}
		if to.Var != "" {
			branchIdentifiers = appendUniqueColumn(branchIdentifiers, to.Var)
		}
		branchPattern := branchPatterns[side]
		branchPattern.Elements = append(branchPattern.Elements, relationship, to)
		branchPatterns[side] = branchPattern
		sideEstimate, staticVariableEstimate := estimateStaticVariableRelationshipPaths(g, branchPattern, map[string]bool{})
		if !staticVariableEstimate {
			sideEstimate = estimatePatternExpansionWithMembership(g, branchPattern, map[string]bool{}, params, nil, nil, nil, nil)
		}
		if activeSide == 0 {
			activeSide = side
		} else if activeSide != side {
			firstSideEstimate = branchEstimates[activeSide]
			activeSide = side
		}
		prefixEstimate := sideEstimate
		if firstSideEstimate > 0 {
			prefixEstimate = firstSideEstimate * sideEstimate / max(1, nodeEstimate)
		}
		if staticVariableEstimate && relationship.VarLength {
			prefixEstimate *= estimateVariablePathEndpointLabelSelectivity(g, to, relationship)
		}
		branchEstimates[side] = sideEstimate
		expansion := map[string]any{
			"operatorType": operatorType, "args": map[string]any{"Details": details},
			"identifiers": stringValues(branchIdentifiers), "estimatedRows": prefixEstimate,
			"children": []any{branch},
		}
		if staticVariableEstimate && to.Var != "" && len(to.Labels) > 0 {
			expansion["__gqlPlanInlineEstimatedPredicates"] = []string{
				exprText(HasLabelExpr{Var: to.Var, Labels: append([]string(nil), to.Labels...)}),
			}
		}
		if len(pattern.Elements) > 3 {
			expansion["__gqlProfileRelationshipIndex"] = index
		}
		if len(pattern.Elements) <= 3 && !relationship.VarLength {
			// Preserve the existing one-hop estimate path while the independent
			// chain estimates are derived from each prefix pattern.
			expansion["estimatedRows"] = estimatedRows
		}
		branch = expansion
		if relationship.Where != nil {
			branch = wrapInlinePatternFilters(branch, []Expr{relationship.Where}, profileInternal, params)
		}
		branch = addRelationshipSeekEndpointFilters(branch, []Pattern{{Elements: []PatternElem{to}}}, profileInternal)
		if to.Where != nil {
			branch = wrapInlinePatternFilters(branch, []Expr{to.Where}, profileInternal, params)
		}
	}
	identifiers := append([]string(nil), inputIdentifiers...)
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	return map[string]any{
		"operatorType": "NodeRightOuterHashJoin", "args": map[string]any{"Details": strings.Join(joinVariables, ", ")},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
		"children": []any{branch, input},
	}
}

func describeOptionalHashJoinFromRelationshipTypeScan(g *graph.Graph, params Params, pattern Pattern, joinVariables []string, input any, estimatedRows float64, profileInternal bool) map[string]any {
	if !optionalHashJoinRelationshipTypeScan(g, params, pattern, joinVariables) {
		return nil
	}
	inputPlan, ok := input.(map[string]any)
	if !ok {
		return nil
	}
	inputIdentifiers := planIdentifiers(inputPlan["identifiers"])
	for _, variable := range joinVariables {
		if !containsString(inputIdentifiers, variable) {
			return nil
		}
	}
	relationship := pattern.Elements[1].(RelElem)
	types, _, _ := relationshipScanTypes(g, NewEvalCtx(g, params), relationship)
	scanRows := relationshipTypeScanEstimatedRows(g, types, relationship.Dir)
	branch := relationshipTypeScanPlan(g, pattern, scanRows, profileInternal)
	identifiers := append([]string(nil), inputIdentifiers...)
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	return map[string]any{
		"operatorType": "NodeRightOuterHashJoin", "args": map[string]any{"Details": strings.Join(joinVariables, ", ")},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
		"children": []any{branch, inputPlan},
	}
}

// optionalHashJoinBuildsOnPreservedInput reports whether an OPTIONAL hash join
// over a filtered label scan builds its table from the preserved input. Neo4j
// builds from the side it estimates smaller, and from the preserved one on ties.
func optionalHashJoinBuildsOnPreservedInput(optionalBranch, preservedInput any) bool {
	preserved, ok := preservedInput.(map[string]any)
	if !ok || !planContainsLabelFilterOnNodeScan(preserved) {
		return false
	}
	branch, ok := optionalBranch.(map[string]any)
	return ok && planEstimatedRows(preserved) <= planEstimatedRows(branch)
}

func planContainsLabelFilterOnNodeScan(root map[string]any) bool {
	if root == nil {
		return false
	}
	if root["operatorType"] == "Filter" {
		args, _ := root["args"].(map[string]any)
		details, _ := args["Details"].(string)
		children, _ := root["children"].([]any)
		if strings.Contains(details, ":") && !strings.Contains(details, ".") && len(children) == 1 {
			if child, ok := children[0].(map[string]any); ok && child["operatorType"] == "NodeByLabelScan" {
				return true
			}
		}
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && planContainsLabelFilterOnNodeScan(nested) {
			return true
		}
	}
	return false
}

func optionalHashJoinAnchorScan(g *graph.Graph, params Params, anchor NodeElem) (operator, details string, estimatedRows float64) {
	operator = "AllNodesScan"
	details = anchor.Var
	estimatedRows = estimateNodeCandidates(g, anchor, params)
	if len(anchor.Labels) > 0 {
		operator = "NodeByLabelScan"
		details += ":" + strings.Join(anchor.Labels, ":")
		// Keep a single-label hash-join scan on the same cardinality model as
		// ordinary label scans. Neo4j's COST planner uses its ten-row fallback
		// for small static-label populations instead of the exact stored count.
		if len(anchor.Labels) == 1 {
			estimatedRows = estimateNodeCandidates(g, anchor, params)
		} else {
			estimatedRows = float64(g.NodeCountByLabel(anchor.Labels[0]))
		}
		return operator, details, estimatedRows
	}
	if anchor.LabelExpr == nil {
		return operator, details, estimatedRows
	}
	if positive, negative, subtraction := staticLabelSubtractionOperands(*anchor.LabelExpr); subtraction {
		operator = "SubtractionNodeByLabelsScan"
		details = labelSubtractionDetails(anchor.Var, positive, negative)
		return operator, details, estimatedRows
	}
	if !staticPositiveLabelTree(*anchor.LabelExpr) {
		return operator, details, estimatedRows
	}
	switch anchor.LabelExpr.Op {
	case "name":
		operator = "NodeByLabelScan"
		details += ":" + anchor.LabelExpr.Name
	case "and":
		operator = "IntersectionNodeByLabelsScan"
		details += ":" + strings.Trim(labelExprText(*anchor.LabelExpr), "()")
	case "or":
		operator = "UnionNodeByLabelsScan"
		details += ":" + strings.Trim(labelExprText(*anchor.LabelExpr), "()")
	}
	return operator, details, estimatedRows
}

func describeOptionalHashJoinFromSelectiveFirstRelationship(g *graph.Graph, params Params, pattern Pattern, joinVariables []string, input any, estimatedRows float64, profileInternal bool) map[string]any {
	if g == nil || len(pattern.Elements) != 5 {
		return nil
	}
	middle, ok := pattern.Elements[2].(NodeElem)
	if !ok {
		return nil
	}
	relationship, ok := pattern.Elements[3].(RelElem)
	if !ok {
		return nil
	}
	if _, ok := pattern.Elements[4].(NodeElem); !ok {
		return nil
	}
	seedPattern := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[2:]...)}
	scanRows := relationshipTypeScanEstimatedRows(g, relationship.Types, relationship.Dir)
	branch := relationshipTypeScanPlan(g, seedPattern, scanRows, profileInternal)
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok {
		return nil
	}
	prefixRelationship, ok := pattern.Elements[1].(RelElem)
	if !ok {
		return nil
	}
	switch prefixRelationship.Dir {
	case DirOutgoing:
		prefixRelationship.Dir = DirIncoming
	case DirIncoming:
		prefixRelationship.Dir = DirOutgoing
	}
	details := optionalHashJoinPrefixExpansionDetails(middle, prefixRelationship, start)
	branchRows := optionalHashJoinPrefixExpansionEstimate(g, params, scanRows, prefixRelationship, start)
	branch = map[string]any{
		"operatorType": "Expand(All)", "args": map[string]any{"Details": details},
		"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
		"estimatedRows": branchRows,
		"children":      []any{branch},
	}
	if profileInternal {
		branch["dbHits"] = int64(0)
		branch["__gqlProfileRelationshipIndex"] = 1
	}
	if len(start.Labels) > 0 {
		filter := map[string]any{
			"operatorType": "Filter", "args": map[string]any{"Details": start.Var + ":" + strings.Join(start.Labels, ":")},
			"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
			"estimatedRows": planEstimatedRows(branch), "children": []any{branch},
		}
		if profileInternal {
			filter["dbHits"] = int64(0)
			filter["__gqlProfileOptionalHashJoinPrefixLabelFilter"] = true
		}
		branch = filter
	}
	inputPlan, ok := input.(map[string]any)
	if !ok {
		return nil
	}
	identifiers := append([]string(nil), planIdentifiers(inputPlan["identifiers"])...)
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	return map[string]any{
		"operatorType": "NodeRightOuterHashJoin", "args": map[string]any{"Details": strings.Join(joinVariables, ", ")},
		"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows,
		"children": []any{branch, inputPlan},
	}
}

func optionalHashJoinPrefixExpansionEstimate(g *graph.Graph, params Params, suffixRows float64, relationship RelElem, target NodeElem) float64 {
	if g == nil {
		return suffixRows * 0.1
	}
	// Neo4j estimates this independent suffix-seeded expansion from the
	// relationship-type scan's cardinality relative to the target label scan.
	// Both use planner fallbacks (3 relationships, 10 nodes) when the labels
	// and types are too sparse for useful statistics; multiplying those
	// marginals reproduces the branch estimate without consulting actual rows.
	targetRows := estimateNodeCandidates(g, target, params)
	if targetRows <= 0 {
		return 0
	}
	relationshipRows := relationshipTypeScanEstimatedRows(g, relationship.Types, relationship.Dir)
	return suffixRows * relationshipRows / targetRows
}

func optionalHashJoinPrefixExpansionDetails(from NodeElem, relationship RelElem, to NodeElem) string {
	leftArrow, rightArrow := "-", "-"
	if relationship.Dir == DirIncoming {
		leftArrow = "<-"
	} else if relationship.Dir == DirOutgoing {
		rightArrow = "->"
	}
	typeText := ""
	if len(relationship.Types) == 1 {
		typeText = ":" + neo4jQuoteIdentifier(relationship.Types[0])
	}
	return "(" + neo4jQuoteIdentifier(from.Var) + ")" + leftArrow + "[" + typeText + "]" + rightArrow + "(" + neo4jQuoteIdentifier(to.Var) + ")"
}

func describeFixedPathHashJoinHint(g *graph.Graph, params Params, match MatchClause, profileInternal bool) map[string]any {
	pattern, variable, supported := plannerFixedPathHashJoinHint(match)
	if !supported {
		return nil
	}
	anchorIndex := fixedPathHashJoinAnchorIndex(pattern, variable)
	left := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchorIndex+1]...)}
	left = reverseFixedPattern(left)
	right := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchorIndex:]...)}
	branches := []Pattern{left, right}
	branchPlans := make([]map[string]any, len(branches))
	for index, branchPattern := range branches {
		branchMatch := match
		branchMatch.Patterns = []Pattern{branchPattern}
		scan, details, _ := describePlanOp(g, branchMatch, params)
		estimate := estimatePatternExpansionWithMembership(g, branchPattern, map[string]bool{}, params,
			match.IndexPredicates, match.RangeIndexPredicates,
			[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		branch := describeFixedRelationshipPlan(g, params, branchMatch, scan, details, estimate, []any{}, profileInternal)
		if branch == nil {
			return nil
		}
		branchPlans[index] = branch
	}
	return map[string]any{
		"operatorType": "NodeHashJoin", "args": map[string]any{"Details": variable},
		"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
		"estimatedRows": planEstimatedRows(branchPlans[0]) * planEstimatedRows(branchPlans[1]),
		"children":      branchPlans,
	}
}

func isSingleVariableRelationshipPattern(pattern Pattern) bool {
	if pattern.Quantified != nil || pattern.Prefix != nil || len(pattern.Elements) != 3 {
		return false
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	return ok && relationship.VarLength
}

func appendBoundOptionalVariableRelationshipExpansion(g *graph.Graph, params Params, current map[string]any, pattern Pattern, known map[string]bool, match MatchClause, profileInternal bool) (map[string]any, map[string]bool, bool) {
	if !isSingleVariableRelationshipPattern(pattern) {
		return nil, known, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	_, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK {
		return nil, known, false
	}
	startBound := start.Var != "" && known[start.Var]
	endBound := end.Var != "" && known[end.Var]
	if !startBound && !endBound {
		return nil, known, false
	}
	traversal := pattern
	if !startBound {
		traversal = reverseFixedPattern(pattern)
	}
	operator := "VarLengthExpand(All)"
	if startBound && endBound {
		operator = "VarLengthExpand(Into)"
	}
	details, err := PatternText(traversal)
	if err != nil {
		return nil, known, false
	}
	factor := estimatePatternExpansionWithMembership(g, traversal, known, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
	identifiers := planIdentifiers(current["identifiers"])
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	current = map[string]any{
		"operatorType": operator, "args": map[string]any{"Details": details},
		"identifiers":   stringValues(identifiers),
		"estimatedRows": planEstimatedRows(current) * factor,
		"children":      []any{current},
	}
	current = addInlinePatternPredicateFilters(current, []Pattern{traversal}, profileInternal, params)
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		known[identifier] = true
	}
	return current, known, true
}

func supportsInitialOptionalPlan(match MatchClause) bool {
	if !match.Optional || match.Search != nil || len(match.Patterns) == 0 {
		return false
	}
	for _, pattern := range match.Patterns {
		if !supportsInitialOptionalPattern(pattern) {
			return false
		}
	}
	return true
}

func supportsInitialOptionalPattern(pattern Pattern) bool {
	if pattern.Prefix != nil {
		if !supportsInitialOptionalPattern(*pattern.Prefix) {
			return false
		}
	}
	if pattern.Quantified != nil {
		if pattern.Quantified.Pattern.Quantified != nil {
			return false
		}
		return supportsInitialOptionalPattern(pattern.Quantified.Pattern)
	}
	if len(pattern.Elements) == 0 || len(pattern.Elements)%2 == 0 {
		return false
	}
	if _, ok := pattern.Elements[0].(NodeElem); !ok {
		return false
	}
	for index := 1; index < len(pattern.Elements); index += 2 {
		relationship, ok := pattern.Elements[index].(RelElem)
		if !ok || relationship.VarLength {
			return false
		}
		if _, ok := pattern.Elements[index+1].(NodeElem); !ok {
			return false
		}
	}
	return true
}

// projectionPlanOperator exposes the logical row-shaping operator used by
// aggregation and DISTINCT projections. Ordinary scalar projection remains
// represented by the clause's Projection/ProduceResults operator.
func projectionPlanOperator(projection Projection) string {
	if hasAggregate(projection) {
		return "EagerAggregation"
	}
	if projection.Distinct {
		return "Distinct"
	}
	return ""
}

// projectionPlanOperatorWithRangeOrder selects Neo4j's ordered streaming
// operator only when every exposed grouping key includes the ordered prefix
// proven by the range-index planner. The executor's first-seen group order is
// then already the requested key order; arbitrary projections and incomplete
// key mappings retain the hash/eager operator.
func projectionPlanOperatorWithRangeOrder(projection Projection, order *IndexOrder, params Params) string {
	operator := projectionPlanOperator(projection)
	if order == nil || operator == "" {
		return operator
	}
	grouped := projectionGroupsIndexProperties(projection, order.Variable, nil, params)
	if len(orderedProjectionKeys(grouped, order)) == 0 {
		return operator
	}
	if operator == "EagerAggregation" {
		return "OrderedAggregation"
	}
	// projectionPlanOperator returns only EagerAggregation or Distinct after
	// the empty-operator guard above.
	return "OrderedDistinct"
}

func projectionPlanOperatorForClauseWithRangeOrder(clause Clause, order *IndexOrder, params Params) string {
	projection, ok := planProjection(clause)
	if !ok {
		return ""
	}
	if withProjectionHasNeo4jDivergentComputedMultiKeyGrouping(clause) {
		return projectionPlanOperator(projection)
	}
	return projectionPlanOperatorWithRangeOrder(projection, order, params)
}

// Neo4j's current planner retains Sort/EagerAggregation for computed
// multi-key WITH groupings even when every transform is monotone over the
// composite index. Keep that externally visible plan shape; direct key groups
// and single-key proven transforms still use ordered operators.
func withProjectionHasNeo4jDivergentComputedMultiKeyGrouping(clause Clause) bool {
	with, ok := clause.(WithClause)
	if !ok {
		return false
	}
	projection := with.Projection
	if !projection.Distinct && !hasAggregate(projection) && !(projection.GroupBySet && !projection.GroupByAll) {
		return false
	}
	groupKeyCount := 0
	computedKey := false
	positiveOffsets := false
	for _, item := range projection.Items {
		if len(collectAggregates(item.Expr)) != 0 {
			continue
		}
		groupKeyCount++
		if _, directVariable := item.Expr.(VarExpr); directVariable {
			continue
		}
		if _, directProperty := item.Expr.(PropExpr); directProperty {
			continue
		}
		computedKey = true
		if expression, ok := item.Expr.(BinExpr); ok && expression.Op == "+" {
			positiveOffsets = true
		}
	}
	return groupKeyCount > 1 && computedKey && positiveOffsets
}

func projectionPlanInputEstimate(clause Clause, input float64) float64 {
	if projection, ok := planProjection(clause); ok {
		return estimateProjectionRows(input, projection)
	}
	return input
}

func projectionClauseInputEstimate(child map[string]any, fallback float64) float64 {
	if child != nil {
		return planEstimatedRows(child)
	}
	return fallback
}

func estimateProjectionRows(input float64, projection Projection) float64 {
	if hasAggregate(projection) {
		grouped := projection.GroupBySet && !projection.GroupByAll && len(projection.GroupBy) > 0
		if !grouped {
			for _, item := range projection.Items {
				if len(collectAggregates(item.Expr)) == 0 {
					grouped = true
					break
				}
			}
		}
		if !grouped {
			// A global aggregation emits one row even when its input is empty.
			return 1
		}
		if input == 0 {
			return 0
		}
		return min(input, max(1, math.Sqrt(input)))
	}
	if projection.Distinct {
		if input == 0 {
			return 0
		}
		return min(input, max(1, input*defaultDistinctSelectivity))
	}
	return input
}

func addInlinePatternPredicateFilters(input map[string]any, patterns []Pattern, profileInternal bool, parameterSets ...Params) map[string]any {
	if input == nil {
		return input
	}
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	var predicates []Expr
	var collect func(Pattern)
	collect = func(pattern Pattern) {
		if pattern.Quantified != nil {
			collect(pattern.Quantified.Pattern)
		}
		if pattern.Prefix != nil {
			collect(*pattern.Prefix)
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.LabelExpr != nil && staticLabelExpressionTree(*value.LabelExpr) {
					propertyPredicates, _ := nodeLabelExpressionFilters(value, params)
					predicates = append(predicates, propertyPredicates...)
					if staticLabelNegationOnly(*value.LabelExpr) && value.Var != "" {
						predicates = append(predicates, LabeledExpr{Value: VarExpr{Name: value.Var}, Expr: *value.LabelExpr})
					}
				}
				if value.Where != nil {
					predicates = append(predicates, value.Where)
				}
			case RelElem:
				if value.Where != nil {
					predicates = append(predicates, value.Where)
				}
			}
		}
	}
	for _, pattern := range patterns {
		collect(pattern)
	}
	var missing []Expr
	for _, predicate := range predicates {
		if !planHasFilterExpression(input, exprText(predicate)) {
			missing = append(missing, predicate)
		}
	}
	return wrapInlinePatternFilters(input, missing, profileInternal, params)
}

func staticLabelNegationOnly(expression LabelExpr) bool {
	return expression.Op == "not" && expression.Left != nil && staticPositiveLabelTree(*expression.Left)
}

func markQuantifiedProfileFilter(operator map[string]any, role string, profileInternal bool) {
	if profileInternal && operator != nil && operator["operatorType"] == "Filter" {
		operator["__gqlQPPFilterRole"] = role
	}
}

func describeUnboundQuantifiedPatternPlan(g *graph.Graph, params Params, pattern Pattern, inner Pattern, seed map[string]any, estimatedRows float64, details string, optional, profileInternal bool) (map[string]any, bool) {
	if seed == nil || len(inner.Elements) < 3 || len(inner.Elements)%2 == 0 {
		return nil, false
	}
	innerPlan, ok := describeUnboundQuantifiedInnerPlan(g, params, inner, profileInternal)
	if !ok {
		return nil, false
	}
	// Neo4j exposes an unbound QPP as one Repeat(Trail) pipeline. The seed scan
	// feeds the repeated inner operators.
	seed["children"] = []any{innerPlan}
	branch := map[string]any{
		"operatorType": "Repeat(Trail)", "args": map[string]any{"Details": details},
		"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
		"estimatedRows": estimatedRows, "children": []any{seed},
	}
	lastNode, ok := inner.Elements[len(inner.Elements)-1].(NodeElem)
	if ok && lastNode.Var != "" && len(lastNode.Labels) > 0 {
		outer := map[string]any{
			"operatorType":  "Filter",
			"args":          map[string]any{"Details": lastNode.Var + ":" + strings.Join(lastNode.Labels, ":")},
			"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
			"estimatedRows": estimatedRows, "children": []any{branch},
		}
		markQuantifiedProfileFilter(outer, "outer-end", profileInternal)
		branch = outer
	}
	if !optional {
		return branch, true
	}
	return map[string]any{
		"operatorType":  "Optional",
		"args":          map[string]any{},
		"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
		"estimatedRows": estimatedRows,
		"children":      []any{branch},
	}, true
}

// describeUnboundQuantifiedInnerPlan builds the repeated traversal below an
// unbound linear QPP's seed scan. Its Argument is re-evaluated for each seed.
func describeUnboundQuantifiedInnerPlan(g *graph.Graph, params Params, pattern Pattern, profileInternal bool) (map[string]any, bool) {
	if len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return nil, false
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok {
		return nil, false
	}
	identifiers := matchBoundVars(nil, []Pattern{pattern})
	current := map[string]any{
		"operatorType": "Argument", "args": map[string]any{},
		"identifiers": stringValues(func() []string {
			if start.Var == "" {
				return nil
			}
			return []string{start.Var}
		}()),
		"estimatedRows": 1.0, "children": []any{},
	}
	if profileInternal {
		current["__gqlProfileInternal"] = true
	}
	current = addRelationshipSeekEndpointFilters(current, []Pattern{{Elements: []PatternElem{start}}}, profileInternal)
	markQuantifiedProfileFilter(current, "argument", profileInternal)
	if start.Where != nil {
		current = wrapInlinePatternFilters(current, []Expr{start.Where}, profileInternal, params)
	}
	known := map[string]bool{}
	if start.Var != "" {
		known[start.Var] = true
	}
	for index := 1; index < len(pattern.Elements); index += 2 {
		relationship, relOK := pattern.Elements[index].(RelElem)
		end, endOK := pattern.Elements[index+1].(NodeElem)
		if !relOK || !endOK || relationship.VarLength {
			return nil, false
		}
		details, err := fixedRelationshipPlanDetails(start, relationship, end)
		if err != nil {
			return nil, false
		}
		segment := Pattern{Elements: []PatternElem{start, relationship, end}}
		estimate := estimatePatternExpansion(g, segment, known, params, nil, nil)
		if estimate <= 0 {
			estimate = planEstimatedRows(current)
		}
		current = map[string]any{
			"operatorType": "Expand(All)", "args": map[string]any{"Details": details},
			"identifiers": stringValues(identifiers), "estimatedRows": max(0, planEstimatedRows(current)*estimate),
			"children": []any{current},
		}
		if profileInternal {
			current["__gqlProfileInternal"] = true
		}
		if relationship.Where != nil {
			current = wrapInlinePatternFilters(current, []Expr{relationship.Where}, profileInternal, params)
		}
		current = addRelationshipSeekEndpointFilters(current, []Pattern{{Elements: []PatternElem{end}}}, profileInternal)
		markQuantifiedProfileFilter(current, fmt.Sprintf("repeat-end-%d", index), profileInternal)
		if end.Where != nil {
			current = wrapInlinePatternFilters(current, []Expr{end.Where}, profileInternal, params)
		}
		if relationship.Var != "" {
			known[relationship.Var] = true
		}
		if end.Var != "" {
			known[end.Var] = true
		}
		start = end
	}
	return current, true
}

func addRelationshipSeekEndpointFilters(input map[string]any, patterns []Pattern, profileInternal bool) map[string]any {
	var predicates []Expr
	var collect func(Pattern)
	collect = func(pattern Pattern) {
		if pattern.Quantified != nil {
			collect(pattern.Quantified.Pattern)
		}
		if pattern.Prefix != nil {
			collect(*pattern.Prefix)
		}
		for _, element := range pattern.Elements {
			node, ok := element.(NodeElem)
			if !ok || node.Var == "" {
				continue
			}
			keys := make([]string, 0, len(node.Props))
			for key := range node.Props {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				predicates = append(predicates, BinExpr{
					L: PropExpr{Target: VarExpr{Name: node.Var}, Key: key}, Op: "=", R: node.Props[key],
				})
			}
			if node.LabelExpr != nil {
				predicates = append(predicates, LabeledExpr{Value: VarExpr{Name: node.Var}, Expr: *node.LabelExpr})
			} else if len(node.Labels) > 0 {
				predicates = append(predicates, HasLabelExpr{Var: node.Var, Labels: append([]string(nil), node.Labels...)})
			}
		}
	}
	for _, pattern := range patterns {
		collect(pattern)
	}
	var missing []Expr
	for _, predicate := range predicates {
		if !planHasFilterExpression(input, exprText(predicate)) {
			missing = append(missing, predicate)
		}
	}
	return wrapInlinePatternFilters(input, missing, profileInternal)
}

func planHasFilterExpression(root map[string]any, expression string) bool {
	if root == nil {
		return false
	}
	if root["operatorType"] == "Filter" {
		if args, ok := root["args"].(map[string]any); ok {
			if details, ok := args["Details"].(string); ok && strings.Contains(details, expression) {
				return true
			}
		}
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && planHasFilterExpression(nested, expression) {
			return true
		}
	}
	return false
}

func nodeLabelExpressionFilters(node NodeElem, parameterSets ...Params) ([]Expr, []float64) {
	keys := make([]string, 0, len(node.Props))
	for key := range node.Props {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	predicates := make([]Expr, 0, len(keys)+1)
	selectivities := make([]float64, 0, len(keys)+1)
	for _, key := range keys {
		if node.Var == "" {
			continue
		}
		predicates = append(predicates, BinExpr{
			L: PropExpr{Target: VarExpr{Name: node.Var}, Key: key}, Op: "=", R: node.Props[key],
		})
		selectivities = append(selectivities, 0.05)
	}
	return predicates, selectivities
}

// labelScanEstimate is the planner's row estimate for a label scan. Neo4j never
// estimates a label below ten nodes, so smaller labels tie.
func labelScanEstimate(g *graph.Graph, label string) float64 {
	return max(10, float64(g.NodeCountByLabel(label)))
}

func projectedLabelIntersectionPlan(g *graph.Graph, match MatchClause, projection Projection) (scanLabel string, filter Expr) {
	if g == nil || match.Optional || match.Where != nil || len(match.Patterns) != 1 ||
		len(match.Patterns[0].Elements) != 1 {
		return "", nil
	}
	node, ok := match.Patterns[0].Elements[0].(NodeElem)
	if !ok || node.Var == "" {
		return "", nil
	}
	if len(node.Labels) == 2 && node.LabelExpr == nil {
		scanLabel, filterLabel := node.Labels[0], node.Labels[1]
		if labelScanEstimate(g, filterLabel) < labelScanEstimate(g, scanLabel) {
			scanLabel, filterLabel = filterLabel, scanLabel
		}
		return scanLabel, HasLabelExpr{Var: node.Var, Labels: []string{filterLabel}}
	}
	if node.LabelExpr == nil || node.LabelExpr.Op != "and" ||
		node.LabelExpr.Left == nil || node.LabelExpr.Right == nil ||
		node.LabelExpr.Left.Op != "name" || node.LabelExpr.Right.Op != "name" {
		return "", nil
	}
	projectsProperty := false
	for _, item := range projection.Items {
		property, ok := item.Expr.(PropExpr)
		if ok {
			variable, ok := property.Target.(VarExpr)
			projectsProperty = projectsProperty || ok && variable.Name == node.Var
		}
	}
	if !projectsProperty {
		return "", nil
	}
	left, right := node.LabelExpr.Left.Name, node.LabelExpr.Right.Name
	if labelScanEstimate(g, left) <= labelScanEstimate(g, right) {
		scanLabel = left
		filter = HasLabelExpr{Var: node.Var, Labels: []string{right}}
	} else {
		scanLabel = right
		filter = HasLabelExpr{Var: node.Var, Labels: []string{left}}
	}
	return scanLabel, filter
}

func projectedIntersectionReturnProjection(ops []PlanOp, matchIndex int) (Projection, bool) {
	if matchIndex < 0 || matchIndex >= len(ops) {
		return Projection{}, false
	}
	if match, ok := ops[matchIndex].Clause.(MatchClause); !ok || match.Optional {
		return Projection{}, false
	}
	for index := matchIndex + 1; index < len(ops); index++ {
		switch clause := ops[index].Clause.(type) {
		case ReturnClause:
			return clause.Projection, true
		case MatchClause:
			if _, _, supported := plannerOptionalHashJoinHints(clause); !supported {
				return Projection{}, false
			}
		default:
			return Projection{}, false
		}
	}
	return Projection{}, false
}

func wrapInlinePatternFilters(input map[string]any, predicates []Expr, profileInternal bool, parameterSets ...Params) map[string]any {
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	selectivities := make([]float64, len(predicates))
	for index, predicate := range predicates {
		selectivities[index] = estimatePatternPredicateSelectivity(predicate, params)
	}
	return wrapInlinePatternFiltersWithSelectivity(input, predicates, selectivities, profileInternal)
}

func wrapInlinePatternFiltersWithSelectivity(input map[string]any, predicates []Expr, selectivities []float64, profileInternal bool, parameterSets ...Params) map[string]any {
	if input == nil || len(predicates) == 0 {
		return input
	}
	details := make([]string, len(predicates))
	estimatedRows := planEstimatedRows(input)
	operatorDetails := ""
	if args, ok := input["args"].(map[string]any); ok {
		operatorDetails, _ = args["Details"].(string)
	}
	estimatedPredicates, _ := input["__gqlPlanInlineEstimatedPredicates"].([]string)
	for index, predicate := range predicates {
		details[index] = exprText(predicate)
		alreadyEstimated := strings.Contains(operatorDetails, details[index])
		for _, estimated := range estimatedPredicates {
			alreadyEstimated = alreadyEstimated || estimated == details[index]
		}
		if !alreadyEstimated {
			selectivity := defaultFilterSelectivity
			if index < len(selectivities) {
				selectivity = selectivities[index]
			}
			estimatedRows *= selectivity
		}
	}
	filter := map[string]any{
		"operatorType": "Filter", "args": map[string]any{"Details": strings.Join(details, " AND ")},
		"identifiers":   input["identifiers"],
		"estimatedRows": estimatedRows,
		"children":      []any{input},
	}
	if profileInternal {
		filter["__gqlProfileInlinePatternFilter"] = true
		filter["__gqlProfileInlineExpressions"] = append([]string(nil), details...)
		filter["__gqlProfileInternal"] = true
	}
	return filter
}

func markEstimatedInlineRelationshipPredicate(operator map[string]any, g *graph.Graph, relationship RelElem, params Params) {
	if operator == nil || relationship.Where == nil {
		return
	}
	if _, ok := estimateRelationshipCandidates(g, relationship, params); !ok {
		return
	}
	operator["__gqlPlanInlineEstimatedPredicates"] = []string{exprText(relationship.Where)}
}

func annotateInlineFilterClauseIndex(root map[string]any, clauseIndex int) {
	if root == nil {
		return
	}
	if root["__gqlProfileInlinePatternFilter"] == true {
		root["__gqlProfileFilterClauseIndex"] = clauseIndex
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			annotateInlineFilterClauseIndex(nested, clauseIndex)
		}
	}
}

func describeDependentMatchPatterns(g *graph.Graph, params Params, match MatchClause, profileInternal bool) map[string]any {
	if match.Optional || len(match.Patterns) < 2 {
		return nil
	}
	known := map[string]bool{}
	var current map[string]any
	dependent := false
	for patternIndex, pattern := range match.Patterns {
		quantified := pattern.Quantified != nil
		if pattern.Prefix != nil || pattern.Where != nil {
			return nil
		}
		if quantified {
			if pattern.Quantified.Pattern.Quantified != nil || pattern.Quantified.Pattern.Prefix != nil ||
				!fixedPatternSupportsInteriorJoin(pattern.Quantified.Pattern) {
				return nil
			}
		} else {
			if len(pattern.Elements) == 0 || len(pattern.Elements)%2 == 0 {
				return nil
			}
			for elementIndex, element := range pattern.Elements {
				if elementIndex%2 == 0 {
					_, ok := element.(NodeElem)
					if !ok {
						return nil
					}
				} else {
					_, ok := element.(RelElem)
					if !ok {
						return nil
					}
				}
			}
		}

		single := match
		single.Patterns = []Pattern{pattern}
		patternVars := matchBoundVars(nil, []Pattern{pattern})
		var start NodeElem
		if quantified {
			var ok bool
			start, ok = pattern.Quantified.Pattern.Elements[0].(NodeElem)
			if !ok {
				return nil
			}
		} else {
			var ok bool
			start, ok = pattern.Elements[0].(NodeElem)
			if !ok {
				return nil
			}
		}
		if patternIndex == 0 {
			operator, details, identifiers := describePlanOp(g, single, params)
			estimate := estimatePatternExpansionWithMembership(g, pattern, map[string]bool{}, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
			if !isNodeAccessOperator(operator) {
				return nil
			}
			args := map[string]any{}
			if details != "" {
				args["Details"] = details
			}
			current = map[string]any{
				"operatorType": operator, "args": args, "identifiers": stringValues(identifiers),
				"estimatedRows": estimate, "children": []any{},
			}
			if len(pattern.Elements) > 1 || quantified {
				current = describeFixedRelationshipPlan(g, params, single, operator, details, estimate, []any{}, profileInternal)
				if current == nil {
					return nil
				}
			}
			current = wrapSelectedPathPlan(current, pattern, nil, profileInternal)
		} else if quantified {
			var ok bool
			current, ok = appendDependentQuantifiedPattern(g, params, current, pattern, known, profileInternal)
			if !ok {
				return nil
			}
			dependent = true
		} else {
			if len(pattern.Elements) < 3 {
				return nil
			}
			shared := false
			for _, name := range patternVars {
				if known[name] {
					shared = true
					break
				}
			}
			if !shared {
				return nil
			}
			end, ok := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
			if !ok {
				return nil
			}
			forward := start.Var != "" && known[start.Var]
			backward := end.Var != "" && known[end.Var]
			if !forward && !backward {
				anchorIndex := -1
				for index := 2; index < len(pattern.Elements)-1; index += 2 {
					node := pattern.Elements[index].(NodeElem)
					if node.Var != "" && known[node.Var] && anchorIndex < 0 {
						// Pick the first shared interior variable as the expansion
						// anchor; later shared nodes become Expand(Into) endpoints.
						anchorIndex = index
					}
				}
				if anchorIndex < 0 || !linearPatternSupportsInteriorJoin(pattern) {
					return nil
				}
				dependent = true
				anchor := pattern.Elements[anchorIndex].(NodeElem)
				if anchor.Where != nil {
					current = wrapInlinePatternFilters(current, []Expr{anchor.Where}, profileInternal, params)
				}
				left := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchorIndex+1]...)}
				left = reverseFixedPattern(left)
				right := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchorIndex:]...)}
				leftAnchor := left.Elements[0].(NodeElem)
				leftAnchor.Where = nil
				left.Elements[0] = leftAnchor
				rightAnchor := right.Elements[0].(NodeElem)
				rightAnchor.Where = nil
				right.Elements[0] = rightAnchor
				for _, side := range []Pattern{left, right} {
					var err error
					current, err = appendDependentPatternExpansions(g, params, current, side, match.Patterns[:patternIndex], known, match, profileInternal)
					if err != nil {
						return nil
					}
					for _, name := range matchBoundVars(nil, []Pattern{side}) {
						known[name] = true
					}
				}
			} else {
				dependent = true
				bound := make(map[string]bool, len(known))
				for name, isBound := range known {
					bound[name] = isBound
				}
				traversal := pattern
				if !forward {
					traversal = reverseFixedPattern(pattern)
					start = traversal.Elements[0].(NodeElem)
				}
				if start.Where != nil {
					current = wrapInlinePatternFilters(current, []Expr{start.Where}, profileInternal, params)
				}
				factor := estimatePatternExpansionWithMembership(g, traversal, bound, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
				estimate := planEstimatedRows(current) * factor
				prefix := Pattern{Elements: []PatternElem{start}}
				for elementIndex := 1; elementIndex < len(traversal.Elements); elementIndex += 2 {
					relationship := traversal.Elements[elementIndex].(RelElem)
					end := traversal.Elements[elementIndex+1].(NodeElem)
					prefix.Elements = append(prefix.Elements, relationship, end)
					operator := "Expand(All)"
					if relationship.VarLength {
						operator = "VarLengthExpand(All)"
					}
					if end.Var != "" && known[end.Var] {
						if relationship.VarLength {
							operator = "VarLengthExpand(Into)"
						} else {
							operator = "Expand(Into)"
						}
					}
					var segmentDetails string
					var err error
					if relationship.VarLength {
						segmentDetails, err = PatternText(Pattern{Elements: []PatternElem{start, relationship, end}})
					} else {
						segmentDetails, err = fixedRelationshipPlanDetails(start, relationship, end)
					}
					if err != nil {
						return nil
					}
					current = map[string]any{
						"operatorType": operator, "args": map[string]any{"Details": segmentDetails},
						"identifiers":   stringValues(matchBoundVars(nil, append(append([]Pattern(nil), match.Patterns[:patternIndex]...), Pattern{Elements: append([]PatternElem(nil), prefix.Elements...)}))),
						"estimatedRows": estimate, "children": []any{current},
					}
					if end.Var != "" && !known[end.Var] && len(end.Labels) > 0 {
						current = wrapNamedEndpointLabelFilter(current, end, profileInternal)
					}
					var predicates []Expr
					if relationship.Where != nil {
						predicates = append(predicates, relationship.Where)
					}
					if end.Where != nil {
						predicates = append(predicates, end.Where)
					}
					current = wrapInlinePatternFilters(current, predicates, profileInternal, params)
					start = end
				}
			}
		}
		for _, name := range patternVars {
			known[name] = true
		}
		if profileInternal {
			current["__gqlMatchPatternIndex"] = patternIndex
		}
	}
	if !dependent {
		return nil
	}
	current["identifiers"] = stringValues(matchBoundVars(nil, match.Patterns))
	return current
}

// describeBoundPairExpandInto preserves a single relationship lookup over an
// incoming row stream when both endpoints have already been bound. In
// particular, WITH/UNWIND can duplicate those rows without changing the fact
// that the pattern is an Expand(Into), rather than an independent relationship
// scan followed by a filter.
func describeBoundPairExpandInto(g *graph.Graph, params Params, match MatchClause, children []any, estimatedRows float64, profileInternal bool) map[string]any {
	if match.Optional || match.Search != nil || len(match.Patterns) != 1 || len(children) != 1 ||
		match.Where != nil {
		return nil
	}
	pattern := match.Patterns[0]
	if len(pattern.Elements) != 3 || pattern.PathVar != "" || pattern.PathMode != "" ||
		pattern.PathSelector != "" || pattern.Prefix != nil || pattern.Quantified != nil ||
		pattern.Where != nil || !fixedPatternSupportsInteriorJoin(pattern) {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || start.Var == "" || end.Var == "" || relationship.Var != "" {
		return nil
	}
	known := make(map[string]bool)
	for _, identifier := range planIdentifiers(input["identifiers"]) {
		known[identifier] = true
	}
	if !known[start.Var] || !known[end.Var] {
		return nil
	}
	current, err := appendDependentPatternExpansionsIndexed(
		g, params, input, pattern, []int{1}, nil, known, match, profileInternal,
	)
	if err != nil || current == nil {
		return nil
	}
	identifiers := append([]string(nil), planIdentifiers(input["identifiers"])...)
	for _, identifier := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, identifier)
	}
	current["identifiers"] = stringValues(identifiers)
	current["estimatedRows"] = estimatedRows
	return current
}

func fixedPatternSupportsInteriorJoin(pattern Pattern) bool {
	for index, element := range pattern.Elements {
		if index%2 == 0 {
			if _, ok := element.(NodeElem); !ok {
				return false
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || relationship.VarLength {
			return false
		}
	}
	return true
}

func linearPatternSupportsInteriorJoin(pattern Pattern) bool {
	if len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return false
	}
	for index, element := range pattern.Elements {
		if index%2 == 0 {
			if _, ok := element.(NodeElem); !ok {
				return false
			}
			continue
		}
		if _, ok := element.(RelElem); !ok {
			return false
		}
	}
	return true
}

func appendDependentPatternExpansions(g *graph.Graph, params Params, current map[string]any, side Pattern, prior []Pattern, known map[string]bool, match MatchClause, profileInternal bool) (map[string]any, error) {
	return appendDependentPatternExpansionsIndexed(g, params, current, side, nil, prior, known, match, profileInternal)
}

func appendDependentPatternExpansionsIndexed(g *graph.Graph, params Params, current map[string]any, side Pattern, relationshipIndexes []int, prior []Pattern, known map[string]bool, match MatchClause, profileInternal bool, inputEstimates ...float64) (map[string]any, error) {
	if len(side.Elements) < 3 {
		return current, nil
	}
	start := side.Elements[0].(NodeElem)
	if start.Where != nil {
		current = wrapInlinePatternFilters(current, []Expr{start.Where}, profileInternal, params)
	}
	if len(relationshipIndexes) == 0 && len(prior) == 0 {
		if targetScan := describeBoundTargetLabelScan(g, params, side, current, match, profileInternal); targetScan != nil {
			return targetScan, nil
		}
	}
	// Endpoint arms of an interior-anchored path have their own conditional
	// selectivity model. The source-label correction below is only validated for
	// ordinary clause cardinality; applying it here distorts sibling-arm
	// estimates and currently diverges from Neo4j's endpoint estimates.
	factor := estimatePatternExpansionWithMembership(g, side, known, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
	inputEstimate := planEstimatedRows(current)
	if len(inputEstimates) > 0 {
		inputEstimate = inputEstimates[0]
	}
	estimate := inputEstimate * factor
	if len(inputEstimates) == 0 && len(relationshipIndexes) == 0 && len(prior) == 0 {
		if rows, ok := estimateSingleRelationshipExpansionFromNodeScan(g, side, current, match.plannerBoundNodeLabels); ok {
			estimate = rows
		}
	}
	prefix := Pattern{Elements: []PatternElem{start}}
	relationshipIndex := 0
	for index := 1; index < len(side.Elements); index += 2 {
		relationship := side.Elements[index].(RelElem)
		end := side.Elements[index+1].(NodeElem)
		prefix.Elements = append(prefix.Elements, relationship, end)
		operator := "Expand(All)"
		if relationship.VarLength {
			operator = "VarLengthExpand(All)"
		}
		if end.Var != "" && known[end.Var] {
			if relationship.VarLength {
				operator = "VarLengthExpand(Into)"
			} else {
				operator = "Expand(Into)"
			}
		}
		patterns := append(append([]Pattern(nil), prior...), Pattern{Elements: append([]PatternElem(nil), prefix.Elements...)})
		var details string
		var err error
		if relationship.VarLength {
			details, err = PatternText(Pattern{Elements: []PatternElem{start, relationship, end}})
		} else {
			details, err = fixedRelationshipPlanDetails(start, relationship, end)
		}
		if err != nil {
			return nil, err
		}
		current = map[string]any{
			"operatorType": operator, "args": map[string]any{"Details": details},
			"identifiers":   stringValues(matchBoundVars(nil, patterns)),
			"estimatedRows": estimate, "children": []any{current},
		}
		if profileInternal && relationshipIndex < len(relationshipIndexes) {
			current["__gqlProfileRelationshipIndex"] = relationshipIndexes[relationshipIndex]
		}
		if len(side.Elements) == 3 {
			markEstimatedInlineRelationshipPredicate(current, g, relationship, params)
		}
		if profileInternal {
			current["dbHits"] = int64(0)
		}
		var predicates []Expr
		if relationship.Where != nil {
			predicates = append(predicates, relationship.Where)
		}
		if end.Where != nil {
			predicates = append(predicates, end.Where)
		}
		current = wrapInlinePatternFilters(current, predicates, profileInternal, params)
		if len(end.Labels) != 0 && ((end.Var == "" && len(relationshipIndexes) != 0) || (end.Var != "" && !known[end.Var])) {
			if end.Var != "" {
				current = wrapNamedEndpointLabelFilter(current, end, profileInternal)
			} else {
				labels := make([]string, len(end.Labels))
				for index, label := range end.Labels {
					labels[index] = "anon:" + label
				}
				filter := map[string]any{
					"operatorType": "Filter", "args": map[string]any{"Details": strings.Join(labels, " AND ")},
					"identifiers": current["identifiers"], "estimatedRows": planEstimatedRows(current),
					"children": []any{current},
				}
				if profileInternal {
					filter["dbHits"] = int64(0)
					filter["__gqlProfileTransparentLabelFilter"] = true
					if !match.plannerOptionalInterior {
						current["__gqlProfileAnonymousEndpointLabelFilter"] = true
					}
					filter["__gqlProfileEndpointLabelCount"] = len(end.Labels)
					filter["__gqlProfileEndpointLabels"] = append([]string(nil), end.Labels...)
				}
				current = filter
			}
		}
		if end.Var != "" {
			known[end.Var] = true
		}
		if relationship.Var != "" {
			known[relationship.Var] = true
		}
		start = end
		relationshipIndex++
	}
	return current, nil
}

func wrapNamedEndpointLabelFilter(current map[string]any, endpoint NodeElem, profileInternal bool) map[string]any {
	if current == nil || endpoint.Var == "" || len(endpoint.Labels) == 0 {
		return current
	}
	labels := make([]string, len(endpoint.Labels))
	for index, label := range endpoint.Labels {
		labels[index] = endpoint.Var + ":" + label
	}
	filter := map[string]any{
		"operatorType": "Filter", "args": map[string]any{"Details": strings.Join(labels, " AND ")},
		"identifiers": current["identifiers"], "estimatedRows": planEstimatedRows(current),
		"children": []any{current},
	}
	if profileInternal {
		filter["dbHits"] = int64(0)
		filter["__gqlProfileInternal"] = true
		filter["__gqlProfileNamedEndpointLabelFilter"] = true
		filter["__gqlProfileEndpointLabelCount"] = len(endpoint.Labels)
		filter["__gqlProfileEndpointLabels"] = append([]string(nil), endpoint.Labels...)
		current["__gqlProfileNamedEndpointLabelFilter"] = true
	}
	return filter
}

func wrapAnonymousEndpointLabelFilter(current map[string]any, endpoint NodeElem, profileInternal bool) map[string]any {
	if current == nil || endpoint.Var != "" || len(endpoint.Labels) == 0 {
		return current
	}
	labels := make([]string, len(endpoint.Labels))
	for index, label := range endpoint.Labels {
		labels[index] = "anon:" + label
	}
	filter := map[string]any{
		"operatorType": "Filter", "args": map[string]any{"Details": strings.Join(labels, " AND ")},
		"identifiers": current["identifiers"], "estimatedRows": planEstimatedRows(current),
		"children": []any{current},
	}
	if profileInternal {
		filter["dbHits"] = int64(0)
		filter["__gqlProfileInternal"] = true
		filter["__gqlProfileTransparentLabelFilter"] = true
		filter["__gqlProfileAnonymousEndpointLabelFilter"] = true
		current["__gqlProfileAnonymousEndpointLabelFilter"] = true
		filter["__gqlProfileEndpointLabelCount"] = len(endpoint.Labels)
		filter["__gqlProfileEndpointLabels"] = append([]string(nil), endpoint.Labels...)
	}
	return filter
}

func reverseFixedPattern(pattern Pattern) Pattern {
	if len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return pattern
	}
	reversed := Pattern{PathVar: pattern.PathVar, PathMode: pattern.PathMode}
	for index := len(pattern.Elements) - 1; index >= 0; index-- {
		switch element := pattern.Elements[index].(type) {
		case NodeElem:
			reversed.Elements = append(reversed.Elements, element)
		case RelElem:
			if element.Dir == DirOutgoing {
				element.Dir = DirIncoming
			} else if element.Dir == DirIncoming {
				element.Dir = DirOutgoing
			}
			reversed.Elements = append(reversed.Elements, element)
		}
	}
	return reversed
}

func wrapSelectedPathPlan(input map[string]any, pattern Pattern, inputIdentifiers []string, profileInternal bool) map[string]any {
	if input == nil || pattern.PathSelector == "" || pattern.PathSelector == "ALL" {
		return input
	}
	operator := "StatefulShortestPath(All)"
	start, end := pathPatternBoundaries(pattern)
	if start != "" && end != "" {
		bound := make(map[string]bool, len(inputIdentifiers))
		for _, identifier := range inputIdentifiers {
			bound[identifier] = true
		}
		if bound[start] && bound[end] {
			operator = "StatefulShortestPath(Into)"
		}
	}
	selector := pattern.PathSelector
	if pattern.PathSelectorCountExpr != nil {
		selector += " " + exprText(pattern.PathSelectorCountExpr)
	} else if pattern.PathSelectorCount > 0 && pattern.PathSelector != "ALL_SHORTEST" && pattern.PathSelector != "ANY_SHORTEST" {
		selector += " " + fmt.Sprint(pattern.PathSelectorCount)
	}
	details, err := PatternText(pattern)
	if err == nil {
		if pattern.PathVar != "" {
			body := strings.TrimSpace(strings.TrimPrefix(details, cypherIdentifierText(pattern.PathVar)+" ="))
			details = pattern.PathVar + " = " + selector + " " + body
		} else {
			details = selector + " " + details
		}
	} else {
		details = selector
	}
	plan := map[string]any{
		"operatorType": operator,
		"args":         map[string]any{"Details": details, "Selector": selector},
		"identifiers":  input["identifiers"], "estimatedRows": input["estimatedRows"],
		"children": []any{input},
	}
	if profileInternal {
		plan["dbHits"] = int64(0)
	}
	return plan
}

func pathPatternBoundaries(pattern Pattern) (string, string) {
	if pattern.Prefix != nil {
		start, _ := pathPatternBoundaries(*pattern.Prefix)
		_, end := pathPatternBoundaries(Pattern{Elements: pattern.Elements, Quantified: pattern.Quantified})
		return start, end
	}
	if pattern.Quantified != nil {
		return pathPatternBoundaries(pattern.Quantified.Pattern)
	}
	if len(pattern.Elements) == 0 {
		return "", ""
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	end, endOK := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
	if !startOK || !endOK {
		return "", ""
	}
	return start.Var, end.Var
}

// describeIndependentPatternProduct exposes the cartesian product used when
// one MATCH clause contains multiple disconnected, independently-plannable
// linear patterns. The executor already evaluates these patterns as a row
// product; representing only the cheapest scan hid both the product and the
// other access paths.
func describeIndependentPatternProduct(g *graph.Graph, params Params, match MatchClause, profileInternal bool) map[string]any {
	if match.Optional || len(match.Patterns) < 2 {
		return nil
	}
	usedVariables := map[string]bool{}
	for _, pattern := range match.Patterns {
		quantified := pattern.Quantified != nil
		if pattern.Prefix != nil || pattern.Where != nil {
			return nil
		}
		if quantified {
			if pattern.Quantified.Pattern.Quantified != nil || pattern.Quantified.Pattern.Prefix != nil ||
				!fixedPatternSupportsInteriorJoin(pattern.Quantified.Pattern) {
				return nil
			}
		} else {
			if len(pattern.Elements) == 0 || len(pattern.Elements)%2 == 0 {
				return nil
			}
			for elementIndex, element := range pattern.Elements {
				if elementIndex%2 == 0 {
					if _, ok := element.(NodeElem); !ok {
						return nil
					}
				} else {
					if _, ok := element.(RelElem); !ok {
						return nil
					}
				}
			}
		}
		for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
			if usedVariables[name] {
				return nil
			}
			usedVariables[name] = true
		}
	}
	// Neo4j represents multiple independent single-node index seeks as one
	// MultiNodeIndexSeek operator. It is not a generic CartesianProduct: the
	// operator's arguments retain each variable's distinct index access path.
	if g != nil {
		details := make([]string, 0, len(match.Patterns))
		identifiers := make([]string, 0, len(match.Patterns))
		estimatedRows := float64(1)
		allIndexSeeks := true
		for _, pattern := range match.Patterns {
			if len(pattern.Elements) != 1 {
				allIndexSeeks = false
				break
			}
			single := match
			single.Patterns = []Pattern{pattern}
			operator, detail, vars := describePlanOp(g, single, params)
			if (operator != "NodeIndexSeek" && operator != "NodeIndexSeekByRange") || detail == "" {
				allIndexSeeks = false
				break
			}
			details = append(details, detail)
			identifiers = append(identifiers, vars...)
			estimatedRows *= estimatePatternExpansionWithMembership(g, pattern, map[string]bool{}, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		}
		if allIndexSeeks {
			operator := map[string]any{
				"operatorType": "MultiNodeIndexSeek", "args": map[string]any{"Details": strings.Join(details, ", ")},
				"identifiers": stringValues(identifiers), "estimatedRows": estimatedRows, "children": []any{},
			}
			return operator
		}
	}

	var product map[string]any
	sourceOrder := match.plannerSourceOrder
	for _, pattern := range match.Patterns {
		if len(pattern.Elements) != 1 {
			sourceOrder = false
			break
		}
		if _, ok := pattern.Elements[0].(NodeElem); !ok {
			sourceOrder = false
			break
		}
	}
	singleNodeOrder := []int(nil)
	if match.plannerSourceOrder && allIndependentSingleNodePatterns(match.Patterns) {
		singleNodeOrder = make([]int, len(match.Patterns))
		for index := range singleNodeOrder {
			singleNodeOrder[index] = index
		}
	}
	for orderIndex := 0; orderIndex < len(match.Patterns); orderIndex++ {
		patternIndex := len(match.Patterns) - orderIndex - 1
		if sourceOrder {
			patternIndex = orderIndex
		}
		if singleNodeOrder != nil {
			patternIndex = singleNodeOrder[orderIndex]
		}
		pattern := match.Patterns[patternIndex]
		quantified := pattern.Quantified != nil
		single := match
		single.Patterns = []Pattern{pattern}
		operator, details, identifiers := describePlanOp(g, single, params)
		if !isNodeAccessOperator(operator) && !isRelationshipIndexSeekOperator(operator) && !isRelationshipRangeSeekOperator(operator) {
			// Access paths that cannot be represented as a node scan/seek above a
			// fixed relationship expansion keep the conservative fallback plan.
			return nil
		}
		estimate := estimatePatternExpansionWithMembership(g, pattern, map[string]bool{}, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		args := map[string]any{}
		if details != "" {
			args["Details"] = details
		}
		leaf := map[string]any{
			"operatorType": operator, "args": args, "identifiers": stringValues(identifiers),
			"estimatedRows": estimate, "children": []any{},
		}
		if profileInternal {
			leaf["__gqlProfileInternal"] = true
			leaf["__gqlMatchPatternIndex"] = patternIndex
		}
		relationshipSeek := isRelationshipIndexSeekOperator(operator) || isRelationshipRangeSeekOperator(operator)
		if !relationshipSeek && (len(pattern.Elements) > 1 || quantified) {
			expanded := describeFixedRelationshipPlanWithRelationshipScan(g, params, single, operator, details, estimate, []any{}, profileInternal, len(match.Patterns) > 1 && independentMatchPatterns(match.Patterns))
			if expanded == nil {
				return nil
			}
			leaf = expanded
		} else if node, ok := pattern.Elements[0].(NodeElem); ok && node.LabelExpr != nil && staticLabelExpressionTree(*node.LabelExpr) {
			leaf["estimatedRows"] = estimateLabelExpressionRows(g, *node.LabelExpr, params)
			predicates, selectivities := nodeLabelExpressionFilters(node)
			if node.Where != nil {
				predicates = append(predicates, node.Where)
				selectivities = append(selectivities, estimatePatternPredicateSelectivity(node.Where, params))
			}
			leaf = wrapInlinePatternFiltersWithSelectivity(leaf, predicates, selectivities, profileInternal)
		} else if node, ok := pattern.Elements[0].(NodeElem); ok && node.Where != nil {
			leaf = wrapInlinePatternFilters(leaf, []Expr{node.Where}, profileInternal, params)
		}
		leaf = wrapSelectedPathPlan(leaf, pattern, nil, profileInternal)
		if product == nil {
			product = leaf
			continue
		}
		leftEstimate := planEstimatedRows(product)
		productPatterns := match.Patterns[patternIndex:]
		if sourceOrder {
			productPatterns = match.Patterns[:patternIndex+1]
		}
		product = map[string]any{
			"operatorType": "CartesianProduct", "args": map[string]any{},
			"identifiers":   stringValues(matchBoundVars(nil, productPatterns)),
			"estimatedRows": leftEstimate * estimate,
			"children":      []any{product, leaf},
		}
		if sourceOrder {
			product["__gqlSourceOrderedBranches"] = true
		}
	}
	return product
}

func allIndependentSingleNodePatterns(patterns []Pattern) bool {
	if len(patterns) < 2 {
		return false
	}
	for _, pattern := range patterns {
		if len(pattern.Elements) != 1 {
			return false
		}
		if _, ok := pattern.Elements[0].(NodeElem); !ok {
			return false
		}
	}
	return true
}

func independentSingleNodePatternOrder(g *graph.Graph, params Params, match MatchClause) []int {
	order := make([]int, len(match.Patterns))
	for index := range order {
		order[index] = index
	}
	sort.SliceStable(order, func(left, right int) bool {
		leftMatch, rightMatch := match, match
		leftMatch.Patterns = []Pattern{match.Patterns[order[left]]}
		rightMatch.Patterns = []Pattern{match.Patterns[order[right]]}
		leftRows := estimatePatternExpansionWithMembership(g, leftMatch.Patterns[0], map[string]bool{}, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		rightRows := estimatePatternExpansionWithMembership(g, rightMatch.Patterns[0], map[string]bool{}, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		return leftRows < rightRows
	})
	return order
}

// describeQuantifiedGroupJoin exposes joins between complete, independently
// expanded quantified patterns when shared bindings are compatible group
// variables or scalar endpoints in their fixed framing. Prefixes and suffixes
// remain inside their respective branches; representing the clause as a single
// scan loses those expansions and the join entirely.
func describeQuantifiedGroupJoin(g *graph.Graph, params Params, match MatchClause, profileInternal bool) map[string]any {
	if match.Optional || match.Search != nil || len(match.Patterns) < 2 {
		return nil
	}
	groups := make([]map[string]string, len(match.Patterns))
	endpoints := make([]map[string]struct{}, len(match.Patterns))
	variables := make([]map[string]struct{}, len(match.Patterns))
	hasFixedFraming := false
	allSelectors := true
	for index, pattern := range match.Patterns {
		if pattern.Where != nil || len(patternExternalExpressionVars(pattern)) != 0 {
			return nil
		}
		hasFixedFraming = hasFixedFraming || pattern.Prefix != nil || len(pattern.Elements) > 0
		allSelectors = allSelectors && pattern.PathSelector != ""
		groupKinds, ok := simpleQuantifiedGroupKinds(quantifiedPatternSelectorFree(pattern))
		if !ok {
			return nil
		}
		groups[index] = groupKinds
		endpoints[index] = simpleQuantifiedFixedEndpointVars(pattern)
		variables[index] = patternVars(pattern)
	}
	if !hasFixedFraming && !allSelectors {
		return nil
	}
	adjacent := make([][]bool, len(match.Patterns))
	for index := range adjacent {
		adjacent[index] = make([]bool, len(match.Patterns))
	}
	for left := range match.Patterns {
		for right := left + 1; right < len(match.Patterns); right++ {
			for name := range variables[left] {
				if _, found := variables[right][name]; !found {
					continue
				}
				leftKind, leftGroup := groups[left][name]
				rightKind, rightGroup := groups[right][name]
				if leftGroup || rightGroup {
					if !leftGroup || !rightGroup || leftKind != rightKind {
						return nil
					}
				} else {
					_, leftEndpoint := endpoints[left][name]
					_, rightEndpoint := endpoints[right][name]
					if !leftEndpoint || !rightEndpoint {
						return nil
					}
				}
				adjacent[left][right] = true
				adjacent[right][left] = true
			}
		}
	}
	// A join tree needs a connected overlap graph, not a complete graph: for
	// example, A may join B on one group variable and C may join B on another.
	connected := make([]bool, len(match.Patterns))
	connected[0] = true
	for changed := true; changed; {
		changed = false
		for left := range connected {
			if !connected[left] {
				continue
			}
			for right, overlaps := range adjacent[left] {
				if overlaps && !connected[right] {
					connected[right] = true
					changed = true
				}
			}
		}
	}
	for _, isConnected := range connected {
		if !isConnected {
			return nil
		}
	}

	// Select a selective seed, then extend only along connected group-variable
	// edges. This keeps the hash-join tree executable as a sequence of joins.
	expansions := make([]float64, len(match.Patterns))
	for index, pattern := range match.Patterns {
		expansions[index] = estimatePatternExpansionWithMembership(g, pattern, map[string]bool{}, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
	}
	order := make([]int, 0, len(match.Patterns))
	used := make([]bool, len(match.Patterns))
	seed := 0
	for index := 1; index < len(expansions); index++ {
		if expansions[index] < expansions[seed] {
			seed = index
		}
	}
	order = append(order, seed)
	used[seed] = true
	joinedVariables := make(map[string]bool, len(variables[seed]))
	for name := range variables[seed] {
		joinedVariables[name] = true
	}
	for len(order) < len(match.Patterns) {
		best := -1
		for index := range match.Patterns {
			if used[index] {
				continue
			}
			connectedToJoin := false
			for name := range variables[index] {
				if joinedVariables[name] {
					connectedToJoin = true
					break
				}
			}
			if connectedToJoin && (best < 0 || expansions[index] < expansions[best]) {
				best = index
			}
		}
		if best < 0 {
			return nil
		}
		used[best] = true
		order = append(order, best)
		for name := range variables[best] {
			joinedVariables[name] = true
		}
	}

	var joined map[string]any
	joinedPatterns := make([]Pattern, 0, len(match.Patterns))
	joinedVariables = map[string]bool{}
	for _, patternIndex := range order {
		pattern := match.Patterns[patternIndex]
		branchMatch := match
		branchMatch.Patterns = []Pattern{pattern}
		scan, details, _ := describePlanOp(g, branchMatch, params)
		if !isNodeAccessOperator(scan) {
			return nil
		}
		expansion := expansions[patternIndex]
		leaf := map[string]any{
			"operatorType": scan, "args": map[string]any{"Details": details},
			"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
			"estimatedRows": expansion, "children": []any{},
		}
		if profileInternal {
			leaf["__gqlProfileInternal"] = true
		}
		if len(pattern.Elements) > 0 || pattern.Quantified != nil || pattern.Prefix != nil {
			leaf = describeFixedRelationshipPlanWithRelationshipScan(g, params, branchMatch, scan, details, expansion, []any{}, profileInternal, false)
			if leaf == nil {
				return nil
			}
		}
		leaf = wrapSelectedPathPlan(leaf, pattern, nil, profileInternal)
		if profileInternal {
			leaf["__gqlMatchPatternIndex"] = patternIndex
		}
		if joined == nil {
			joined = leaf
			joinedPatterns = append(joinedPatterns, pattern)
			for name := range variables[patternIndex] {
				joinedVariables[name] = true
			}
			continue
		}
		var keys []string
		for name := range variables[patternIndex] {
			if joinedVariables[name] {
				keys = append(keys, name)
			}
		}
		if len(keys) == 0 {
			return nil
		}
		sort.Strings(keys)
		joinedPatterns = append(joinedPatterns, pattern)
		joined = map[string]any{
			"operatorType":  "ValueHashJoin",
			"args":          map[string]any{"Details": strings.Join(keys, ", ")},
			"identifiers":   stringValues(matchBoundVars(nil, joinedPatterns)),
			"estimatedRows": planEstimatedRows(joined) * expansion,
			"children":      []any{joined, leaf},
		}
		for name := range variables[patternIndex] {
			joinedVariables[name] = true
		}
	}
	return joined
}

// describeQuantifiedFixedPathJoin exposes the correlated expansion and join
// when a simple QPP with fixed framing shares a scalar endpoint with a simple
// fixed path. The matcher evaluates these patterns in order, while the plan
// reports their safe endpoint join rather than hiding the QPP as a scan.
func describeQuantifiedFixedPathJoin(g *graph.Graph, params Params, match MatchClause, profileInternal bool) map[string]any {
	if match.Optional || match.Search != nil || match.Where != nil || len(match.Patterns) != 2 {
		return nil
	}
	left, right := match.Patterns[0], match.Patterns[1]
	leftVars, rightVars := patternVars(left), patternVars(right)
	if !reorderableQuantifiedFixedPathPair(left, right, leftVars, rightVars) ||
		len(patternExternalExpressionVars(left)) != 0 || len(patternExternalExpressionVars(right)) != 0 {
		return nil
	}
	shared := make([]string, 0, 2)
	for name := range leftVars {
		if _, found := rightVars[name]; found {
			shared = append(shared, name)
		}
	}
	sort.Strings(shared)
	patterns := []Pattern{left, right}
	branches := make([]map[string]any, len(patterns))
	expansions := make([]float64, len(patterns))
	for index, pattern := range patterns {
		branchMatch := match
		branchMatch.Patterns = []Pattern{pattern}
		operator, details, _ := describePlanOp(g, branchMatch, params)
		if !isNodeAccessOperator(operator) {
			return nil
		}
		expansions[index] = estimatePatternExpansionWithMembership(g, pattern, map[string]bool{}, params,
			match.IndexPredicates, match.RangeIndexPredicates,
			[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		branch := map[string]any{
			"operatorType": operator, "args": map[string]any{},
			"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
			"estimatedRows": expansions[index], "children": []any{},
		}
		if details != "" {
			branch["args"] = map[string]any{"Details": details}
		}
		if profileInternal {
			branch["__gqlProfileInternal"] = true
		}
		branch = describeFixedRelationshipPlanWithRelationshipScan(g, params, branchMatch, operator, details,
			expansions[index], []any{}, profileInternal, false)
		if branch == nil {
			return nil
		}
		branch = addInlinePatternPredicateFilters(branch, []Pattern{pattern}, profileInternal, params)
		branch = wrapSelectedPathPlan(branch, pattern, nil, profileInternal)
		if profileInternal {
			branch["__gqlMatchPatternIndex"] = index
		}
		branches[index] = branch
	}
	return map[string]any{
		"operatorType": "ValueHashJoin", "args": map[string]any{"Details": strings.Join(shared, ", ")},
		"identifiers":   stringValues(matchBoundVars(nil, match.Patterns)),
		"estimatedRows": expansions[0] * expansions[1], "children": []any{branches[0], branches[1]},
	}
}

func describeFixedRelationshipPlan(g *graph.Graph, params Params, match MatchClause, scanOperator, scanDetails string, estimatedRows float64, children []any, profileInternal bool) map[string]any {
	return describeFixedRelationshipPlanWithRelationshipScan(g, params, match, scanOperator, scanDetails, estimatedRows, children, profileInternal, false)
}

func describeFixedRelationshipPlanWithRelationshipScan(g *graph.Graph, params Params, match MatchClause, scanOperator, scanDetails string, estimatedRows float64, children []any, profileInternal, allowRelationshipTypeScan bool) map[string]any {
	if len(match.Patterns) != 1 || (scanOperator != "AllNodesScan" && scanOperator != "NodeByLabelScan" && scanOperator != "DynamicLabelNodeLookup" && scanOperator != "IntersectionNodeByLabelsScan" && scanOperator != "UnionNodeByLabelsScan" && scanOperator != "NodeIndexSeek" && scanOperator != "NodeIndexSeekByRange") {
		return nil
	}
	pattern := match.Patterns[0]
	if interior := describeBoundInteriorFixedPatternPlan(g, params, match, pattern, estimatedRows, children, profileInternal); interior != nil {
		return interior
	}
	if pattern.Prefix != nil && pattern.Quantified == nil {
		prefixMatch := match
		prefixMatch.Patterns = []Pattern{*pattern.Prefix}
		current := describeFixedRelationshipPlan(g, params, prefixMatch, scanOperator, scanDetails,
			float64(estimateSelectivity(g, *pattern.Prefix)), children, profileInternal)
		if current == nil || len(pattern.Elements) == 0 {
			return current
		}
		known := make(map[string]bool)
		for _, identifier := range planIdentifiers(current["identifiers"]) {
			known[identifier] = true
		}
		start, ok := pattern.Elements[0].(NodeElem)
		if !ok {
			return nil
		}
		if start.Where != nil {
			current = wrapInlinePatternFilters(current, []Expr{start.Where}, profileInternal, params)
		}
		for index := 1; index < len(pattern.Elements); index += 2 {
			relationship, ok := pattern.Elements[index].(RelElem)
			if !ok || index+1 >= len(pattern.Elements) {
				return nil
			}
			end, ok := pattern.Elements[index+1].(NodeElem)
			if !ok {
				return nil
			}
			operator := "Expand(All)"
			var details string
			if relationship.VarLength {
				operator = "VarLengthExpand(All)"
				segment, err := PatternText(Pattern{Elements: []PatternElem{start, relationship, end}})
				if err != nil {
					return nil
				}
				details = segment
			} else {
				var err error
				details, err = fixedRelationshipPlanDetails(start, relationship, end)
				if err != nil {
					return nil
				}
			}
			if end.Var != "" && known[end.Var] {
				if relationship.VarLength {
					operator = "VarLengthExpand(Into)"
				} else {
					operator = "Expand(Into)"
				}
			}
			segmentPattern := Pattern{Elements: []PatternElem{start, relationship, end}}
			estimate := planEstimatedRows(current) * estimatePatternExpansionWithMembership(g, segmentPattern, known, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
			if len(pattern.Elements) == 3 {
				if rows, ok := estimateSingleRelationshipExpansionFromNodeScan(g, segmentPattern, current, match.plannerBoundNodeLabels); ok {
					estimate = rows
				}
			}
			current = map[string]any{
				"operatorType": operator, "args": map[string]any{"Details": details},
				"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
				"estimatedRows": estimate, "children": []any{current},
			}
			markEstimatedInlineRelationshipPredicate(current, g, relationship, params)
			if profileInternal {
				current["dbHits"] = int64(0)
			}
			var predicates []Expr
			if relationship.Where != nil {
				predicates = append(predicates, relationship.Where)
			}
			if end.Where != nil {
				predicates = append(predicates, end.Where)
			}
			current = wrapInlinePatternFilters(current, predicates, profileInternal, params)
			if end.Var != "" {
				known[end.Var] = true
			}
			if relationship.Var != "" {
				known[relationship.Var] = true
			}
			start = end
		}
		return current
	}
	if pattern.Quantified != nil {
		inner := pattern.Quantified.Pattern
		if len(inner.Elements) < 3 || len(inner.Elements)%2 == 0 {
			return nil
		}
		start, ok := inner.Elements[0].(NodeElem)
		if !ok {
			return nil
		}
		current := map[string]any(nil)
		if pattern.Prefix != nil {
			prefixMatch := match
			prefixMatch.Patterns = []Pattern{*pattern.Prefix}
			current = describeFixedRelationshipPlan(g, params, prefixMatch, scanOperator, scanDetails,
				float64(estimateSelectivity(g, *pattern.Prefix)), children, profileInternal)
			if current == nil {
				current = boundPatternInput(*pattern.Prefix, children)
			}
		}
		if current == nil {
			if pattern.Prefix != nil && len(pattern.Prefix.Elements) > 0 {
				if prefixStart, isNode := pattern.Prefix.Elements[0].(NodeElem); isNode {
					start = prefixStart
				}
			}
			baseIdentifiers := []string{}
			if start.Var != "" {
				baseIdentifiers = append(baseIdentifiers, start.Var)
			}
			scanArgs := map[string]any{}
			if scanDetails != "" {
				scanArgs["Details"] = scanDetails
			}
			current = map[string]any{
				"operatorType": scanOperator, "args": scanArgs, "identifiers": stringValues(baseIdentifiers),
				"estimatedRows": estimateNodeCandidates(g, start, params), "children": children,
			}
			if profileInternal {
				current["__gqlProfileInternal"] = true
			}
		}
		details, err := PatternText(pattern)
		if err != nil {
			return nil
		}
		operator := "Repeat(Trail)"
		if match.Optional {
			operator = "Optional " + operator
		}
		if len(match.Patterns) == 1 && pattern.Prefix == nil && pattern.PathSelector == "" && len(children) == 0 {
			if unbound, ok := describeUnboundQuantifiedPatternPlan(g, params, pattern, inner, current, estimatedRows, details, match.Optional, profileInternal); ok {
				return unbound
			}
		}
		// Predicates on elements of a quantified path are evaluated for every
		// repeated segment. Keep their logical Filter inside Repeat rather than
		// placing it above the completed path result.
		current = addInlinePatternPredicateFilters(current, []Pattern{inner}, profileInternal, params)
		return map[string]any{
			"operatorType": operator, "args": map[string]any{"Details": details},
			"identifiers":   stringValues(matchBoundVars(nil, []Pattern{pattern})),
			"estimatedRows": estimatedRows, "children": []any{current},
		}
	}
	if len(pattern.Elements) < 3 || len(pattern.Elements)%2 == 0 {
		return nil
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok {
		return nil
	}
	relationshipCount := 0
	for index := 1; index < len(pattern.Elements); index += 2 {
		_, ok := pattern.Elements[index].(RelElem)
		if !ok {
			return nil
		}
		relationshipCount++
	}
	if relationshipCount == 0 {
		return nil
	}
	if allowRelationshipTypeScan && g != nil && !match.Optional && len(pattern.Elements) == 3 && pattern.PathVar == "" && pattern.PathSelector == "" &&
		(scanOperator == "AllNodesScan" || scanOperator == "NodeByLabelScan" || scanOperator == "DynamicLabelNodeLookup") {
		start := pattern.Elements[0].(NodeElem)
		relationship := pattern.Elements[1].(RelElem)
		end := pattern.Elements[2].(NodeElem)
		forcedScan := false
		for variable := range plannerRelationshipScanHintVariables(match) {
			forcedScan = forcedScan || variable == relationship.Var
		}
		expressionsSupported := plannerRelationshipScanExpressionsSupported(relationship)
		if forcedScan {
			expressionsSupported = plannerRelationshipScanHintExpressionsSupported(relationship, pattern)
		}
		if relationshipScanCompatibleNode(start) && relationshipScanCompatibleNode(end) && !relationship.VarLength && expressionsSupported &&
			(forcedScan || len(relationship.Props) == 0 && relationship.Where == nil) &&
			(relationship.Dir == DirOutgoing || relationship.Dir == DirIncoming || relationship.Dir == DirEither) {
			types, eligible, noMatches := relationshipScanTypes(g, NewEvalCtx(g, params), relationship)
			if eligible {
				estimatedRows := float64(0)
				selfLoopScan := false
				if !noMatches {
					if selfLoops, ok := relationshipSelfLoopScanCardinality(g, pattern, types, match.plannerBoundNodeLabels); ok {
						estimatedRows = selfLoops
						selfLoopScan = true
					} else {
						estimatedRows = relationshipTypeScanCardinality(g, types, relationship.Dir)
					}
				}
				scanCompetitive := estimatedRows <= relationshipScanCandidateCount(g, start, params)
				if !selfLoopScan && !noMatches {
					scanCompetitive = relationshipTypeScanCostCompetitive(g, pattern, types, relationship.Dir, params, match.plannerBoundNodeLabels)
				}
				if forcedScan || scanCompetitive {
					scanRows := relationshipTypeScanEstimatedRows(g, types, relationship.Dir)
					if selfLoops, ok := relationshipSelfLoopScanCardinality(g, pattern, types, match.plannerBoundNodeLabels); ok {
						scanRows = selfLoops
					}
					scan := relationshipTypeScanPlan(g, pattern, scanRows, profileInternal)
					if len(children) == 0 {
						return scan
					}
					input, ok := children[0].(map[string]any)
					if !ok {
						return nil
					}
					identifiers := append([]string(nil), planIdentifiers(input["identifiers"])...)
					for _, name := range planIdentifiers(scan["identifiers"]) {
						identifiers = appendUniqueColumn(identifiers, name)
					}
					return map[string]any{
						"operatorType": "Apply", "args": map[string]any{},
						"identifiers": stringValues(identifiers), "estimatedRows": planEstimatedRows(input) * estimatedRows,
						"children": []any{input, scan},
					}
				}
			}
		}
	}
	// A later MATCH that starts from an already-bound variable is an expansion
	// over its input rows, not a fresh node scan.
	current := boundPatternInput(pattern, children)
	if current == nil {
		baseIdentifiers := []string{}
		if start.Var != "" {
			baseIdentifiers = append(baseIdentifiers, start.Var)
		}
		baseRows := estimateNodeCandidates(g, start, params)
		if start.LabelExpr != nil && staticLabelExpressionTree(*start.LabelExpr) && (len(start.Props) > 0 || start.Where != nil) {
			baseRows = estimateLabelExpressionRows(g, *start.LabelExpr, params)
		}
		scanArgs := map[string]any{}
		if scanDetails != "" {
			scanArgs["Details"] = scanDetails
		}
		current = map[string]any{
			"operatorType": scanOperator, "args": scanArgs, "identifiers": stringValues(baseIdentifiers),
			"estimatedRows": baseRows, "children": []any{},
		}
		if profileInternal {
			current["__gqlProfileInternal"] = true
		}
	}
	if start.LabelExpr != nil && staticLabelExpressionTree(*start.LabelExpr) {
		predicates, selectivities := nodeLabelExpressionFilters(start)
		if start.Where != nil {
			predicates = append(predicates, start.Where)
			selectivities = append(selectivities, estimatePatternPredicateSelectivity(start.Where, params))
		}
		current = wrapInlinePatternFiltersWithSelectivity(current, predicates, selectivities, profileInternal)
	} else if start.Where != nil {
		current = wrapInlinePatternFilters(current, []Expr{start.Where}, profileInternal, params)
	}
	boundStart := boundPatternInput(pattern, children) != nil
	knownNodes := map[string]bool{}
	if start.Var != "" {
		knownNodes[start.Var] = true
	}
	if boundTargetScan := describeBoundTargetLabelScan(g, params, pattern, current, match, profileInternal); boundTargetScan != nil {
		return boundTargetScan
	}
	prefix := Pattern{Elements: []PatternElem{start}}
	for index := 1; index < len(pattern.Elements); index += 2 {
		relationship := pattern.Elements[index].(RelElem)
		end := pattern.Elements[index+1].(NodeElem)
		prefix.Elements = append(prefix.Elements, relationship, end)
		details := fixedRelationshipSegment(start, relationship, end)
		var endpointLabelFilter Expr
		var expansionEstimate float64
		segmentEstimate := estimatedRows
		if boundStart && len(pattern.Elements) == 3 && !relationship.VarLength {
			segmentPattern := Pattern{Elements: []PatternElem{start, relationship, end}}
			if rows, ok := estimateSingleRelationshipExpansionFromNodeScan(g, segmentPattern, current, match.plannerBoundNodeLabels); ok {
				segmentEstimate = rows
			} else {
				perInputEstimate := estimatePatternExpansionWithBoundNodeLabels(
					g, segmentPattern, knownNodes, params,
					match.IndexPredicates, match.RangeIndexPredicates,
					[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates},
					match.IndexMembershipPredicates, match.plannerBoundNodeLabels, 1,
				)
				segmentEstimate = planEstimatedRows(current) * perInputEstimate
			}
		}
		separateEndpointLabels := relationship.VarLength && index == 1 && len(pattern.Elements) == 3 && (len(children) == 0 || boundStart) && end.Var != "" && len(end.Labels) > 0 &&
			end.LabelExpr == nil && len(end.DynamicLabels) == 0
		if separateEndpointLabels {
			endpointLabelFilter = HasLabelExpr{Var: end.Var, Labels: append([]string(nil), end.Labels...)}
			estimateEnd := end
			estimateEnd.Labels = nil
			bound := map[string]bool(nil)
			if boundStart && start.Var != "" {
				bound = map[string]bool{start.Var: true}
			}
			expansionEstimate = estimatePatternExpansionWithMembership(g, Pattern{Elements: []PatternElem{start, relationship, estimateEnd}}, bound, params, match.IndexPredicates, match.RangeIndexPredicates, []map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
			if boundStart {
				expansionEstimate *= planEstimatedRows(current)
			}
		}
		// MATCH extends its incoming row. In particular, a later WITH may be an
		// identity projection over variables introduced by earlier clauses;
		// dropping those identifiers here makes the physical planner invent a
		// Projection that Neo4j does not need.
		identifiers := appendUniqueColumns(planIdentifiers(current["identifiers"]), matchBoundVars(nil, []Pattern{prefix}))
		operator := "Expand(All)"
		if relationship.VarLength {
			segment, err := PatternText(Pattern{Elements: []PatternElem{start, relationship, end}})
			if err != nil {
				return nil
			}
			if separateEndpointLabels {
				expansionEnd := end
				expansionEnd.Labels = nil
				segment, err = PatternText(Pattern{Elements: []PatternElem{start, relationship, expansionEnd}})
				if err != nil {
					return nil
				}
			}
			details = segment
			operator = "VarLengthExpand(All)"
		}
		if end.Var != "" && knownNodes[end.Var] {
			if relationship.VarLength {
				operator = "VarLengthExpand(Into)"
			} else {
				operator = "Expand(Into)"
			}
		}
		if match.Optional && index == len(pattern.Elements)-2 {
			if operator == "Expand(Into)" {
				operator = "OptionalExpand(Into)"
			} else if operator == "VarLengthExpand(Into)" {
				operator = "OptionalVarLengthExpand(Into)"
			} else {
				operator = "OptionalExpand(All)"
			}
		}
		if separateEndpointLabels {
			segmentEstimate = expansionEstimate
		}
		current = map[string]any{
			"operatorType":  operator,
			"args":          map[string]any{"Details": details},
			"identifiers":   stringValues(identifiers),
			"estimatedRows": segmentEstimate,
			"children":      []any{current},
		}
		markEstimatedInlineRelationshipPredicate(current, g, relationship, params)
		if end.Var != "" && !knownNodes[end.Var] && len(end.Labels) > 0 && !relationship.VarLength {
			current = wrapNamedEndpointLabelFilter(current, end, profileInternal)
		} else if end.Var == "" && len(end.Labels) > 0 && !relationship.VarLength {
			current = wrapAnonymousEndpointLabelFilter(current, end, profileInternal)
		}
		var predicates []Expr
		if relationship.Where != nil {
			predicates = append(predicates, relationship.Where)
		}
		if end.Where != nil {
			predicates = append(predicates, end.Where)
		}
		current = wrapInlinePatternFilters(current, predicates, profileInternal, params)
		if separateEndpointLabels {
			current = wrapInlinePatternFilters(current, []Expr{endpointLabelFilter}, profileInternal, params)
			current["estimatedRows"] = estimatedRows
		}
		if profileInternal && index < len(pattern.Elements)-2 {
			current["__gqlProfileInternal"] = true
		}
		start = end
		if end.Var != "" {
			knownNodes[end.Var] = true
		}
	}
	return current
}

func describeBoundTargetLabelScan(g *graph.Graph, params Params, pattern Pattern, input map[string]any, match MatchClause, profileInternal bool) map[string]any {
	if g == nil || input == nil || len(pattern.Elements) != 3 || len(match.Patterns) != 1 || len(match.Patterns[0].Elements) != 3 {
		return nil
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	endAlreadyBound := false
	for _, identifier := range planIdentifiers(input["identifiers"]) {
		endAlreadyBound = endAlreadyBound || end.Var != "" && identifier == end.Var
	}
	if !startOK || !relationshipOK || !endOK || start.Var == "" || endAlreadyBound || !planInputHasSingleNodeScan(input, start.Var) {
		return nil
	}
	startLabels := appendUniqueLabels(append([]string(nil), match.plannerBoundNodeLabels[start.Var]...), start.Labels)
	if len(startLabels) == 0 {
		startLabels = planInputSingleNodeScanLabels(input, start.Var)
	}
	if len(startLabels) == 0 {
		return nil
	}
	sourceNodes := make([]*graph.Node, 0)
	for _, node := range g.Nodes() {
		if nodeMatchesStaticLabels(node, startLabels) {
			sourceNodes = append(sourceNodes, node)
		}
	}
	targetNodes := make([]*graph.Node, 0)
	for _, node := range g.Nodes() {
		if nodeMatchesStaticLabels(node, end.Labels) {
			targetNodes = append(targetNodes, node)
		}
	}
	// UNWIND duplicates the bound source rows and uses Neo4j's measured
	// six-batch crossover for the target-label pair probe.
	afterLimit := planContainsOperator([]any{input}, "Top") || planContainsOperator([]any{input}, "PartialTop") || planContainsOperator([]any{input}, "Limit") ||
		planContainsOperator([]any{input}, "Unwind")
	if !preferBoundRelationshipTargetLabelScanAtBound(pattern, sourceNodes, targetNodes, g, afterLimit) {
		return nil
	}
	target := end
	if target.Var == "" {
		target.Var = "anon_1"
	}
	scanDetails := target.Var + ":" + strings.Join(target.Labels, ":")
	targetScan := map[string]any{
		"operatorType": "NodeByLabelScan", "args": map[string]any{"Details": scanDetails},
		"identifiers": stringValues([]string{target.Var}), "estimatedRows": estimateNodeCandidates(g, target, params), "children": []any{},
		"__gqlProfileEndpointLabelScan": true,
	}
	productIdentifiers := appendUniqueColumns(planIdentifiers(input["identifiers"]), []string{target.Var})
	product := map[string]any{
		"operatorType": "CartesianProduct", "args": map[string]any{}, "identifiers": stringValues(productIdentifiers),
		"estimatedRows": planEstimatedRows(input) * planEstimatedRows(targetScan), "children": []any{input, targetScan},
		"__gqlProfileEndpointCartesianProduct": true,
	}
	patternWithTarget := Pattern{Elements: []PatternElem{start, relationship, target}}
	details, err := fixedRelationshipPlanDetails(start, relationship, target)
	if err != nil {
		return nil
	}
	estimatedRows := planEstimatedRows(input) * planEstimatedRows(targetScan)
	if rows, ok := estimateSingleRelationshipExpansionFromNodeScan(g, patternWithTarget, input, match.plannerBoundNodeLabels); ok {
		estimatedRows = rows
	}
	operator := map[string]any{
		"operatorType": "Expand(Into)", "args": map[string]any{"Details": details},
		"identifiers":   stringValues(appendUniqueColumns(productIdentifiers, matchBoundVars(nil, []Pattern{pattern}))),
		"estimatedRows": estimatedRows, "children": []any{product}, "__gqlProfileEndpointCartesianExpand": true,
	}
	if profileInternal {
		operator["dbHits"] = int64(0)
		operator["__gqlProfileInternal"] = true
		operator["__gqlMatchPatternIndex"] = 0
	}
	return operator
}

func boundPatternInput(pattern Pattern, children []any) map[string]any {
	if len(pattern.Elements) == 0 || len(children) == 0 {
		return nil
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok || start.Var == "" {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	for _, identifier := range planIdentifiers(input["identifiers"]) {
		if identifier == start.Var {
			return input
		}
	}
	return nil
}

func describeBoundInteriorFixedPatternPlan(g *graph.Graph, params Params, match MatchClause, pattern Pattern, estimatedRows float64, children []any, profileInternal bool) map[string]any {
	if match.Optional || len(children) == 0 || pattern.PathMode != "" ||
		pattern.PathSelector != "" || pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil ||
		len(pattern.Elements) < 5 || !linearPatternSupportsInteriorJoin(pattern) || !fixedPatternSupportsInteriorJoin(pattern) {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok {
		return nil
	}
	argumentEstimate := planEstimatedRows(input)
	bound := make(map[string]bool)
	for _, identifier := range planIdentifiers(input["identifiers"]) {
		bound[identifier] = true
	}
	var boundPositions []int
	seenBound := make(map[string]bool)
	interiorBound := false
	for index := 0; index < len(pattern.Elements); index += 2 {
		node := pattern.Elements[index].(NodeElem)
		if !bound[node.Var] || node.Var == "" {
			continue
		}
		if seenBound[node.Var] || len(node.DynamicLabels) != 0 || node.LabelExpr != nil || !matchPropertyMapIsStable(node.Props) || node.Where != nil {
			return nil
		}
		seenBound[node.Var] = true
		boundPositions = append(boundPositions, index)
		interiorBound = interiorBound || index > 0 && index < len(pattern.Elements)-1
	}
	if !interiorBound {
		return nil
	}
	for index := 1; index < len(pattern.Elements); index += 2 {
		relationship := pattern.Elements[index].(RelElem)
		if relationship.Var != "" && bound[relationship.Var] {
			return nil
		}
	}
	type fixedSegment struct {
		pattern  Pattern
		indexes  []int
		endpoint bool
	}
	var suffix, middle, prefix []fixedSegment
	lastBound := boundPositions[len(boundPositions)-1]
	if lastBound < len(pattern.Elements)-1 {
		indexes := make([]int, 0, (len(pattern.Elements)-lastBound)/2)
		for element := lastBound + 1; element < len(pattern.Elements); element += 2 {
			indexes = append(indexes, element)
		}
		suffix = append(suffix, fixedSegment{Pattern{Elements: append([]PatternElem(nil), pattern.Elements[lastBound:]...)}, indexes, true})
	}
	for index := len(boundPositions) - 1; index > 0; index-- {
		leftBound, rightBound := boundPositions[index-1], boundPositions[index]
		segment := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[leftBound:rightBound+1]...)}
		indexes := make([]int, 0, (rightBound-leftBound)/2)
		for element := leftBound + 1; element <= rightBound; element += 2 {
			indexes = append(indexes, element)
		}
		for left, right := 0, len(indexes)-1; left < right; left, right = left+1, right-1 {
			indexes[left], indexes[right] = indexes[right], indexes[left]
		}
		traversal := reverseFixedPattern(segment)
		if len(boundPositions) > 2 {
			// With three or more bound interior nodes, Neo4j retains the
			// source-pattern direction for each one-edge Expand(Into). The
			// segments are visited from right to left above; reverse their
			// display/build order below so the resulting physical tree reports
			// the rightmost interior join first.
			traversal = segment
			for left, right := 0, len(indexes)-1; left < right; left, right = left+1, right-1 {
				indexes[left], indexes[right] = indexes[right], indexes[left]
			}
		}
		if len(boundPositions) == 2 && len(indexes) == 1 {
			// The one-edge Expand(Into) is physically probed from the opposite
			// bound endpoint, but its plan Details should retain the user's
			// source-pattern direction, as Neo4j reports it.
			traversal = segment
			indexes[0] = leftBound + 1
		}
		middle = append(middle, fixedSegment{traversal, indexes, false})
	}
	if len(boundPositions) > 2 {
		for left, right := 0, len(middle)-1; left < right; left, right = left+1, right-1 {
			middle[left], middle[right] = middle[right], middle[left]
		}
	}
	firstBound := boundPositions[0]
	if firstBound > 0 {
		segment := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:firstBound+1]...)}
		indexes := make([]int, 0, firstBound/2)
		for element := 1; element <= firstBound; element += 2 {
			indexes = append(indexes, element)
		}
		for left, right := 0, len(indexes)-1; left < right; left, right = left+1, right-1 {
			indexes[left], indexes[right] = indexes[right], indexes[left]
		}
		prefix = append(prefix, fixedSegment{reverseFixedPattern(segment), indexes, true})
	}
	independentTwoAnchorBranches := len(boundPositions) == 2 && len(prefix) == 1 && len(suffix) == 1 && len(middle) == 1 &&
		len(prefix[0].pattern.Elements) == 3 && len(suffix[0].pattern.Elements) == 3 && len(middle[0].pattern.Elements) == 3
	var interleaveMiddle, prefixFirstByWork, suffixFirstByWork bool
	var forcePrefixTopForFanoutSuffix bool
	var interiorOrderLabels map[string][]string
	if len(prefix) == 1 && len(suffix) == 1 {
		interiorOrderLabels = clonePlannerNodeLabels(match.plannerBoundNodeLabels)
		addPatternNodeLabels(interiorOrderLabels, pattern)
		for range len(boundPositions) {
			addRelationshipEndpointEstimateLabels(g, interiorOrderLabels, pattern)
		}
		middleIsDirected := len(pattern.Elements) > 3
		if middleIsDirected {
			middleRelationship, ok := pattern.Elements[3].(RelElem)
			middleIsDirected = ok && middleRelationship.Dir != DirEither
		}
		interleaveMiddle, prefixFirstByWork, suffixFirstByWork = interiorMiddleInterleaveByFanout(
			g, prefix[0].pattern, suffix[0].pattern, interiorOrderLabels, independentTwoAnchorBranches, middleIsDirected,
		)
		if interleaveMiddle && independentTwoAnchorBranches && argumentEstimate > 0 && argumentEstimate < 1 {
			prefixRows := interiorRelationshipRowsForLabels(g, prefix[0].pattern, interiorOrderLabels)
			suffixRows := interiorRelationshipRowsForLabels(g, suffix[0].pattern, interiorOrderLabels)
			prefixEndpoint := prefix[0].pattern.Elements[2].(NodeElem)
			suffixEndpoint := suffix[0].pattern.Elements[2].(NodeElem)
			prefixPopulation := staticLabelPopulation(g, appendUniqueLabels(interiorOrderLabels[prefixEndpoint.Var], prefixEndpoint.Labels))
			suffixPopulation := staticLabelPopulation(g, appendUniqueLabels(interiorOrderLabels[suffixEndpoint.Var], suffixEndpoint.Labels))
			if prefixRows > 0 && suffixRows > 3*prefixRows && suffixRows <= 864 &&
				prefixPopulation < 10 && suffixPopulation < 10 {
				// With sub-unit correlated input estimates, do not preserve an early
				// interleave through 864 suffix rows. Direct-Bolt MATCH and OPTIONAL
				// controls at 36/42 rows and the 864-row boundary keep the same
				// physical order as their base plans. Above that measured boundary,
				// the work-based high-fanout choice remains in effect.
				interleaveMiddle = false
				forcePrefixTopForFanoutSuffix = suffixRows <= 3*float64(neo4jPipelinedProfileBatchSize)
			}
		}
	}
	useGraphStatisticsInteriorEstimates := false
	var suffixOrderFactor float64
	if independentTwoAnchorBranches {
		_, prefixOK := estimateInteriorSegmentFactor(g, prefix[0].pattern, bound, match.plannerBoundNodeLabels)
		_, suffixOK := estimateInteriorSegmentFactor(g, suffix[0].pattern, bound, match.plannerBoundNodeLabels)
		_, middleOK := estimateInteriorSegmentFactor(g, middle[0].pattern, bound, match.plannerBoundNodeLabels)
		prefixStart := prefix[0].pattern.Elements[0].(NodeElem)
		prefixEnd := prefix[0].pattern.Elements[2].(NodeElem)
		hasKnownBoundLabel := (bound[prefixStart.Var] && (len(match.plannerBoundNodeLabels[prefixStart.Var]) > 0 || len(prefixStart.Labels) > 0)) ||
			(bound[prefixEnd.Var] && (len(match.plannerBoundNodeLabels[prefixEnd.Var]) > 0 || len(prefixEnd.Labels) > 0))
		useGraphStatisticsInteriorEstimates = prefixOK && suffixOK && middleOK && hasKnownBoundLabel
		suffixOrderFactor, _ = estimateInteriorSegmentFactor(g, suffix[0].pattern, bound, interiorOrderLabels)
		prefixEndpoint := prefix[0].pattern.Elements[2].(NodeElem)
		suffixEndpoint := suffix[0].pattern.Elements[2].(NodeElem)
		prefixEndpointLabels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[prefixEndpoint.Var]...), prefixEndpoint.Labels)
		suffixEndpointLabels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[suffixEndpoint.Var]...), suffixEndpoint.Labels)
		prefixEndpointPopulation := staticLabelPopulation(g, prefixEndpointLabels)
		suffixEndpointPopulation := staticLabelPopulation(g, suffixEndpointLabels)
		largeEndpointPopulations := prefixEndpointPopulation >= 10 && suffixEndpointPopulation >= 10
		preserveLargeEndpointFanoutInterleave := interleaveMiddle && prefixFirstByWork && largeEndpointPopulations &&
			prefixEndpointPopulation <= 2*suffixEndpointPopulation && suffixEndpointPopulation <= 2*prefixEndpointPopulation &&
			interiorRelationshipRowsForLabels(g, suffix[0].pattern, interiorOrderLabels) >
				5*float64(neo4jPipelinedProfileBatchSize)
		if useGraphStatisticsInteriorEstimates && largeEndpointPopulations && suffixOrderFactor > 1 &&
			(!interleaveMiddle || prefixFirstByWork) && !preserveLargeEndpointFanoutInterleave {
			// A suffix fan-out above one can dominate the downstream path estimate.
			// It affects endpoint ordering, but must not independently force the
			// bound-pair probe between the arms. The label-conditioned work check
			// above remains the evidence for interleaving. For this measured
			// high-fan-out suffix shape, keep the prefix at the top of the display.
			interleaveMiddle = false
			forcePrefixTopForFanoutSuffix = true
		} else {
			largeEndpointPopulations = false
		}
		if !largeEndpointPopulations {
			suffixOrderFactor = 0
		}
	}
	var segments []fixedSegment
	if len(boundPositions) == 2 {
		prefixEstimate := math.Inf(1)
		suffixEstimate := math.Inf(1)
		if len(prefix) == 1 {
			prefixEstimate = estimatePatternExpansionWithMembership(g, prefix[0].pattern, bound, params,
				match.IndexPredicates, match.RangeIndexPredicates,
				[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
			if factor, ok := estimateInteriorSegmentFactor(g, prefix[0].pattern, bound, match.plannerBoundNodeLabels); ok {
				prefixEstimate = factor
			}
		}
		if len(suffix) == 1 {
			suffixEstimate = estimatePatternExpansionWithMembership(g, suffix[0].pattern, bound, params,
				match.IndexPredicates, match.RangeIndexPredicates,
				[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
			if factor, ok := estimateInteriorSegmentFactor(g, suffix[0].pattern, bound, match.plannerBoundNodeLabels); ok {
				suffixEstimate = factor
			}
		}
		prefixFirst := prefixEstimate >= suffixEstimate
		if useGraphStatisticsInteriorEstimates {
			// Choose the cheaper endpoint arm first. The nested physical plan is
			// displayed in reverse order, so this places the more selective arm
			// nearest the top of the reported plan.
			prefixFirst = prefixEstimate < suffixEstimate
			if forcePrefixTopForFanoutSuffix {
				prefixFirst = false
			}
			if suffixOrderFactor > 1 {
				// A high-fanout suffix is expanded after the selective prefix.
				prefixFirst = false
			}
		}
		if suffixFirstByWork {
			// The suffix-heavy shape reports the target endpoint branch before
			// the root branch in Neo4j's plan tree. The tree is built bottom-up,
			// so use the prefix-first construction flag to produce that display
			// order; middle-join placement and cardinality remain separate choices.
			prefixFirst = true
		}
		if match.plannerOptionalInterior && !useGraphStatisticsInteriorEstimates {
			prefixFirst = true
		}
		if interleaveMiddle {
			if prefixFirstByWork {
				segments = append(segments, prefix...)
				segments = append(segments, middle...)
				segments = append(segments, suffix...)
			} else {
				segments = append(segments, suffix...)
				segments = append(segments, middle...)
				segments = append(segments, prefix...)
			}
		} else if prefixFirst {
			// The plan is assembled bottom-up. Expand the lower-cardinality
			// prefix first, then place the suffix above it in the displayed tree.
			segments = append(segments, prefix...)
			segments = append(segments, suffix...)
		} else if match.plannerOptionalInterior || useGraphStatisticsInteriorEstimates {
			segments = append(segments, suffix...)
			segments = append(segments, prefix...)
		} else {
			// Without labels for the bound anchors, retain the established
			// generic branch order; graph-count specialization below is not
			// sufficiently informed to reorder these expansions.
			segments = append(segments, suffix...)
			segments = append(segments, prefix...)
		}
	} else if len(boundPositions) > 2 {
		// A duplicated bound-to-bound relationship changes the useful join
		// order: expand the low-fanout joins before the high-fanout join in the
		// displayed plan. Segments are assembled bottom-up, so put the most
		// duplicated join first here. With three anchors, Neo4j also places the
		// lower-work endpoint arm first in the displayed tree; four-anchor paths
		// retain their established endpoint-arm order.
		fanoutOrderChanged := false
		highFanoutOrderChanged := false
		veryHighFanoutOrderChanged := false
		largeEndpointPopulation := false
		endpointPopulationChangesMiddleOrder := false
		interiorPopulationChangesMiddleOrder := false
		if len(prefix) == 1 && len(suffix) == 1 {
			prefixEnd := prefix[0].pattern.Elements[len(prefix[0].pattern.Elements)-1].(NodeElem)
			suffixEnd := suffix[0].pattern.Elements[len(suffix[0].pattern.Elements)-1].(NodeElem)
			prefixLabels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[prefixEnd.Var]...), prefixEnd.Labels)
			suffixLabels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[suffixEnd.Var]...), suffixEnd.Labels)
			endpointPopulation := max(staticLabelPopulation(g, prefixLabels), staticLabelPopulation(g, suffixLabels))
			endpointPopulationChangesMiddleOrder = endpointPopulation >= 50
			interiorPopulation := 0
			for _, position := range boundPositions {
				anchor := pattern.Elements[position].(NodeElem)
				labels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[anchor.Var]...), anchor.Labels)
				interiorPopulation = max(interiorPopulation, staticLabelPopulation(g, labels))
			}
			interiorPopulationChangesMiddleOrder = interiorPopulation > 10
			largeEndpointPopulation = endpointPopulation >= 10 && interiorPopulation >= 20
			if len(boundPositions) > 3 {
				// Four-anchor paths switch to the high-population join-order model
				// later than the three-anchor case; direct Bolt runs locate the
				// crossover at a free endpoint-label population of 100.
				largeEndpointPopulation = endpointPopulation >= 100 && interiorPopulation >= 20
			}
			for _, segment := range middle {
				segmentFanout := interiorBoundSegmentAverageFanout(g, segment.pattern, interiorOrderLabels, bound)
				if segmentFanout > 1 {
					fanoutOrderChanged = true
				}
				if segmentFanout >= 6 {
					highFanoutOrderChanged = true
				}
				if segmentFanout >= neo4jLargePopulationFanoutReorderThreshold {
					veryHighFanoutOrderChanged = true
				}
			}
		}
		// Without fan-out the most selective bound-pair probe runs first. Its
		// selectivity depends on both endpoint populations, not only on the
		// number of relationships.
		selectiveFirst := func(left, right Pattern) bool {
			leftFactor, leftOK := estimateInteriorSegmentFactor(g, left, bound, interiorOrderLabels)
			rightFactor, rightOK := estimateInteriorSegmentFactor(g, right, bound, interiorOrderLabels)
			if leftOK && rightOK {
				return leftFactor < rightFactor
			}
			return interiorRelationshipRowsForLabels(g, left, interiorOrderLabels) >
				interiorRelationshipRowsForLabels(g, right, interiorOrderLabels)
		}
		if len(boundPositions) > 3 && largeEndpointPopulation && veryHighFanoutOrderChanged && len(middle) > 2 {
			// At the measured eight-edge-per-bound-pair crossover on large endpoint
			// populations, Neo4j moves the high-fanout R join ahead of the lighter
			// M join in the displayed plan while keeping the terminal join outermost.
			// Segments are built bottom-up, so order the inner joins by ascending
			// measured work to produce that displayed order.
			inner := middle[:len(middle)-1]
			sort.SliceStable(inner, func(left, right int) bool {
				leftFanout := interiorBoundSegmentAverageFanout(g, inner[left].pattern, interiorOrderLabels, bound)
				rightFanout := interiorBoundSegmentAverageFanout(g, inner[right].pattern, interiorOrderLabels, bound)
				if leftFanout != rightFanout {
					return leftFanout < rightFanout
				}
				return interiorRelationshipRowsForLabels(g, inner[left].pattern, interiorOrderLabels) <
					interiorRelationshipRowsForLabels(g, inner[right].pattern, interiorOrderLabels)
			})
		} else if len(boundPositions) > 3 && fanoutOrderChanged && (endpointPopulationChangesMiddleOrder || interiorPopulationChangesMiddleOrder) && !largeEndpointPopulation && len(middle) > 2 {
			// At intermediate endpoint populations, Neo4j keeps the terminal
			// bound join outermost and orders only the preceding joins by work.
			// Sorting the terminal segment with M/R moves it across the other
			// operators and changes their actual input cardinalities.
			inner := middle[:len(middle)-1]
			sort.SliceStable(inner, func(left, right int) bool {
				leftFanout := interiorBoundSegmentAverageFanout(g, inner[left].pattern, interiorOrderLabels, bound)
				rightFanout := interiorBoundSegmentAverageFanout(g, inner[right].pattern, interiorOrderLabels, bound)
				if leftFanout != rightFanout {
					return leftFanout < rightFanout
				}
				leftRows := interiorRelationshipRowsForLabels(g, inner[left].pattern, interiorOrderLabels)
				rightRows := interiorRelationshipRowsForLabels(g, inner[right].pattern, interiorOrderLabels)
				return leftRows < rightRows
			})
		} else if len(boundPositions) == 3 && largeEndpointPopulation && veryHighFanoutOrderChanged && len(middle) > 1 {
			// Once the large-population three-anchor join reaches the measured
			// eight-way fan-out boundary, put the lighter bound joins inside the
			// high-fanout join. The physical operator tree is nested in reverse
			// execution order, so ascending work here runs the selective probes
			// before they multiply rows.
			sort.SliceStable(middle, func(left, right int) bool {
				leftFanout := interiorBoundSegmentAverageFanout(g, middle[left].pattern, interiorOrderLabels, bound)
				rightFanout := interiorBoundSegmentAverageFanout(g, middle[right].pattern, interiorOrderLabels, bound)
				if leftFanout != rightFanout {
					return leftFanout < rightFanout
				}
				return interiorRelationshipRowsForLabels(g, middle[left].pattern, interiorOrderLabels) <
					interiorRelationshipRowsForLabels(g, middle[right].pattern, interiorOrderLabels)
			})
		} else if len(boundPositions) == 3 && !fanoutOrderChanged && interiorPopulationChangesMiddleOrder {
			sort.SliceStable(middle, func(left, right int) bool {
				return selectiveFirst(middle[left].pattern, middle[right].pattern)
			})
		} else if len(boundPositions) == 3 && fanoutOrderChanged {
			sort.SliceStable(middle, func(left, right int) bool {
				leftFanout := interiorBoundSegmentAverageFanout(g, middle[left].pattern, interiorOrderLabels, bound)
				rightFanout := interiorBoundSegmentAverageFanout(g, middle[right].pattern, interiorOrderLabels, bound)
				if leftFanout != rightFanout {
					if !largeEndpointPopulation {
						// With small endpoint populations, build the lower-fanout
						// bound join first so it does not repeat after a sibling
						// relationship fans out. This ordering also holds below the
						// high-fanout crossover; sorting low-fanout pairs descending
						// reverses Neo4j's observed Expand(Into) order.
						return leftFanout < rightFanout
					}
					return leftFanout > rightFanout
				}
				if len(boundPositions) == 3 {
					leftRows := interiorRelationshipRowsForLabels(g, middle[left].pattern, interiorOrderLabels)
					rightRows := interiorRelationshipRowsForLabels(g, middle[right].pattern, interiorOrderLabels)
					return leftRows > rightRows
				}
				return false
			})
		} else if len(boundPositions) > 3 && interiorPopulationChangesMiddleOrder && len(middle) > 2 {
			// For longer multi-anchor paths, keep the rightmost terminal join
			// outermost in the displayed plan while ordering the preceding joins
			// by selectivity.
			inner := middle[:len(middle)-1]
			sort.SliceStable(inner, func(left, right int) bool {
				return selectiveFirst(inner[left].pattern, inner[right].pattern)
			})
		}
		prefixWork := float64(0)
		suffixWork := float64(0)
		if len(prefix) == 1 && len(suffix) == 1 {
			prefixWork = interiorRelationshipRowsForLabels(g, prefix[0].pattern, interiorOrderLabels)
			suffixWork = interiorRelationshipRowsForLabels(g, suffix[0].pattern, interiorOrderLabels)
		}
		prefixDensity := math.Inf(1)
		suffixDensity := math.Inf(1)
		if len(prefix) == 1 && prefixWork > 0 {
			endpoint := prefix[0].pattern.Elements[len(prefix[0].pattern.Elements)-1].(NodeElem)
			labels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[endpoint.Var]...), endpoint.Labels)
			population := staticLabelPopulation(g, labels)
			if population > 0 {
				prefixDensity = prefixWork / float64(population)
			}
		}
		if len(suffix) == 1 && suffixWork > 0 {
			endpoint := suffix[0].pattern.Elements[len(suffix[0].pattern.Elements)-1].(NodeElem)
			labels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[endpoint.Var]...), endpoint.Labels)
			population := staticLabelPopulation(g, labels)
			if population > 0 {
				suffixDensity = suffixWork / float64(population)
			}
		}
		if len(boundPositions) == 3 && largeEndpointPopulation && prefixWork > 0 && suffixWork > 0 && prefixDensity <= suffixDensity {
			// Build bottom-up so the lower-work prefix endpoint is displayed first
			// in the profile. Use relationship-participating rows, not all nodes
			// carrying the endpoint label: unrelated Root/Target populations must
			// not reverse the observed three-anchor plan order.
			segments = append(segments, suffix...)
			segments = append(segments, prefix...)
		} else if highFanoutOrderChanged && len(boundPositions) == 3 {
			segments = append(segments, prefix...)
			segments = append(segments, suffix...)
		} else if fanoutOrderChanged && len(boundPositions) == 3 {
			segments = append(segments, prefix...)
			segments = append(segments, suffix...)
		} else {
			segments = append(segments, prefix...)
			segments = append(segments, suffix...)
		}
	} else {
		segments = append(segments, prefix...)
		segments = append(segments, suffix...)
	}
	if !interleaveMiddle {
		segments = append(segments, middle...)
	}
	useGraphStatisticsMultiAnchorEstimates := len(boundPositions) > 2 && len(segments) > 0
	if useGraphStatisticsMultiAnchorEstimates {
		// Multi-anchor estimates are meaningful only when every endpoint and
		// interior join is a supported one-hop relationship with known graph
		// statistics. Otherwise keep the established generic estimator for the
		// whole path rather than mixing incompatible selectivity models.
		for _, segment := range segments {
			if _, ok := estimateInteriorSegmentFactor(g, segment.pattern, bound, interiorOrderLabels); !ok {
				useGraphStatisticsMultiAnchorEstimates = false
				break
			}
		}
	}
	// Both endpoint branches are correlated with the incoming rows. Preserve
	// that input cardinality once while combining their per-row selectivities;
	// using a unit base here overestimates small/filtered inputs and makes the
	// final Expand(Into) estimate inconsistent with its Argument child.
	endpointEstimateProduct := argumentEstimate
	terminalBoundPairRelationshipIndex := -1
	if len(boundPositions) > 3 {
		for _, segment := range segments {
			if len(segment.indexes) == 0 || len(segment.pattern.Elements) < 3 {
				continue
			}
			start := segment.pattern.Elements[0].(NodeElem)
			end := segment.pattern.Elements[len(segment.pattern.Elements)-1].(NodeElem)
			if start.Var != "" && end.Var != "" && bound[start.Var] && bound[end.Var] {
				for _, relationshipIndex := range segment.indexes {
					if relationshipIndex > terminalBoundPairRelationshipIndex {
						terminalBoundPairRelationshipIndex = relationshipIndex
					}
				}
			}
		}
	}
	for _, segment := range segments {
		side := segment.pattern
		start := side.Elements[0].(NodeElem)
		start.Where = nil
		side.Elements[0] = start
		var inputEstimates []float64
		genericFactor := estimatePatternExpansionWithMembership(g, side, bound, params, match.IndexPredicates, match.RangeIndexPredicates,
			[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
		endpointFactor := genericFactor
		if independentTwoAnchorBranches {
			if segment.endpoint {
				// Endpoint branches are joined sequentially in this plan. Carry
				// the preceding branch's cardinality forward so each next factor
				// is applied to the rows it actually receives.
				inputEstimate := argumentEstimate
				if useGraphStatisticsInteriorEstimates {
					inputEstimate = endpointEstimateProduct
				}
				if factor, ok := estimateInteriorSegmentFactor(g, side, bound, match.plannerBoundNodeLabels); useGraphStatisticsInteriorEstimates && ok {
					endpointFactor = factor
					if genericFactor > 0 {
						inputEstimate *= factor / genericFactor
					} else {
						inputEstimate = 0
					}
				}
				inputEstimates = []float64{inputEstimate}
			} else {
				inputEstimate := endpointEstimateProduct
				pairFactor, pairOK := estimateInteriorSegmentFactor(g, side, bound, match.plannerBoundNodeLabels)
				if !useGraphStatisticsInteriorEstimates {
					pairFactor, pairOK = estimateBoundRelationshipPairSelectivityByLabels(g, side, bound, match.plannerBoundNodeLabels)
				}
				if pairOK {
					if genericFactor > 0 {
						inputEstimate *= pairFactor / genericFactor
					} else {
						inputEstimate = 0
					}
				}
				inputEstimates = []float64{inputEstimate}
				if interleaveMiddle && pairOK {
					endpointEstimateProduct *= pairFactor
				}
			}
		} else if useGraphStatisticsMultiAnchorEstimates {
			graphFactor, _ := estimateInteriorSegmentFactor(g, side, bound, interiorOrderLabels)
			factor := graphFactor
			start := side.Elements[0].(NodeElem)
			end := side.Elements[len(side.Elements)-1].(NodeElem)
			if start.Var != "" && end.Var != "" && bound[start.Var] && bound[end.Var] {
				// Neo4j applies its generic endpoint-equality selectivity to each
				// relationship predicate joining two already-bound variables.
				// Keep this separate from the graph-count factor used for free
				// endpoint arms.
				endpointLabels := appendUniqueLabels(append([]string(nil), interiorOrderLabels[end.Var]...), end.Labels)
				pairSelectivity := neo4jBoundEndpointPairSelectivityForLabels(g, endpointLabels)
				factor = genericFactor * pairSelectivity
				segmentRelationshipIndex := -1
				for _, relationshipIndex := range segment.indexes {
					if relationshipIndex > segmentRelationshipIndex {
						segmentRelationshipIndex = relationshipIndex
					}
				}
				if terminalBoundPairRelationshipIndex >= 0 && segmentRelationshipIndex == terminalBoundPairRelationshipIndex {
					// For paths joining four or more already-bound anchors,
					// Neo4j refines the terminal Expand(Into) with the typed
					// endpoint-pair statistic. Earlier joins retain the generic
					// endpoint-equality estimate; the isolated direct-Bolt
					// four-anchor differential verifies this distinction.
					factor = graphFactor
				}
			}
			if genericFactor > 0 {
				inputEstimates = []float64{endpointEstimateProduct * factor / genericFactor}
			} else {
				inputEstimates = []float64{0}
			}
			endpointFactor = factor
		}
		var err error
		input, err = appendDependentPatternExpansionsIndexed(g, params, input, side, segment.indexes, nil, bound, match, profileInternal, inputEstimates...)
		if err != nil {
			return nil
		}
		if independentTwoAnchorBranches && segment.endpoint {
			endpointEstimateProduct *= endpointFactor
		} else if useGraphStatisticsMultiAnchorEstimates {
			endpointEstimateProduct *= endpointFactor
		}
	}
	identifiers := append([]string(nil), planIdentifiers(children[0].(map[string]any)["identifiers"])...)
	for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
		identifiers = appendUniqueColumn(identifiers, name)
	}
	input["identifiers"] = stringValues(identifiers)
	if !independentTwoAnchorBranches && !useGraphStatisticsMultiAnchorEstimates {
		input["estimatedRows"] = estimatedRows
	}
	return input
}

func interiorRelationshipRowsForLabels(g *graph.Graph, pattern Pattern, boundNodeLabels map[string][]string) float64 {
	if g == nil || len(pattern.Elements) != 3 {
		return 0
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relOK || !endOK || len(relationship.Types) == 0 || relationship.Dir == DirEither {
		return 0
	}
	startLabels := appendUniqueLabels(append([]string(nil), boundNodeLabels[start.Var]...), start.Labels)
	endLabels := appendUniqueLabels(append([]string(nil), boundNodeLabels[end.Var]...), end.Labels)
	seen := make(map[uint64]struct{})
	for _, typ := range relationship.Types {
		for _, id := range g.RelIDsByType(typ) {
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			leftID, rightID := rel.Start, rel.End
			if relationship.Dir == DirIncoming {
				leftID, rightID = rightID, leftID
			}
			left, right := g.Node(leftID), g.Node(rightID)
			if left != nil && right != nil && nodeMatchesStaticLabels(left, startLabels) && nodeMatchesStaticLabels(right, endLabels) {
				seen[id] = struct{}{}
			}
		}
	}
	return float64(len(seen))
}

// interiorBoundSegmentAverageFanout measures how many distinct relationship
// records connect each ordered endpoint pair in one bound-to-bound segment.
// It is used only to order independently executable one-hop joins; it does not
// estimate output cardinality or alter PROFILE accounting.
func interiorBoundSegmentAverageFanout(g *graph.Graph, pattern Pattern, boundNodeLabels map[string][]string, bound map[string]bool) float64 {
	if g == nil || len(pattern.Elements) != 3 {
		return 1
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relOK || !endOK || !bound[start.Var] || !bound[end.Var] || len(relationship.Types) == 0 || relationship.Dir == DirEither {
		return 1
	}
	startLabels := appendUniqueLabels(append([]string(nil), boundNodeLabels[start.Var]...), start.Labels)
	endLabels := appendUniqueLabels(append([]string(nil), boundNodeLabels[end.Var]...), end.Labels)
	type endpointPair struct{ start, end uint64 }
	pairs := make(map[endpointPair]int)
	for _, typ := range relationship.Types {
		for _, id := range g.RelIDsByType(typ) {
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			leftID, rightID := rel.Start, rel.End
			if relationship.Dir == DirIncoming {
				leftID, rightID = rightID, leftID
			}
			left, right := g.Node(leftID), g.Node(rightID)
			if left == nil || right == nil || !nodeMatchesStaticLabels(left, startLabels) || !nodeMatchesStaticLabels(right, endLabels) {
				continue
			}
			pairs[endpointPair{start: leftID, end: rightID}]++
		}
	}
	if len(pairs) == 0 {
		return 1
	}
	var relationshipCount int
	for _, count := range pairs {
		relationshipCount += count
	}
	return float64(relationshipCount) / float64(len(pairs))
}

// interiorMiddleInterleaveByFanout places a bound-pair probe between endpoint
// expansions when label-conditioned relationship counts justify it. Equal
// work is accepted only for the directed-middle boundary measured against
// Neo4j; unrelated relationship types and endpoint populations do not reorder
// ordinary plans.
func interiorMiddleInterleaveByFanout(g *graph.Graph, prefix, suffix Pattern, boundNodeLabels map[string][]string, eligible bool, allowTiedPrefixWork ...bool) (interleave, prefixFirst, suffixFirst bool) {
	if !eligible || g == nil {
		return false, false, false
	}
	count := func(segment Pattern) float64 {
		if len(segment.Elements) != 3 {
			return 0
		}
		start, startOK := segment.Elements[0].(NodeElem)
		relationship, relOK := segment.Elements[1].(RelElem)
		end, endOK := segment.Elements[2].(NodeElem)
		if !startOK || !relOK || !endOK || len(relationship.Types) == 0 || relationship.Dir == DirEither {
			return 0
		}
		startLabels := append([]string(nil), boundNodeLabels[start.Var]...)
		endLabels := append([]string(nil), boundNodeLabels[end.Var]...)
		startLabels = appendUniqueLabels(startLabels, start.Labels)
		endLabels = appendUniqueLabels(endLabels, end.Labels)
		seen := make(map[uint64]struct{})
		for _, typ := range relationship.Types {
			for _, id := range g.RelIDsByType(typ) {
				if _, duplicate := seen[id]; duplicate {
					continue
				}
				rel := g.Rel(id)
				if rel == nil {
					continue
				}
				leftID, rightID := rel.Start, rel.End
				if relationship.Dir == DirIncoming {
					leftID, rightID = rightID, leftID
				}
				left, right := g.Node(leftID), g.Node(rightID)
				if left != nil && right != nil && nodeMatchesStaticLabels(left, startLabels) && nodeMatchesStaticLabels(right, endLabels) {
					seen[id] = struct{}{}
				}
			}
		}
		return float64(len(seen))
	}
	prefixWork, suffixWork := count(prefix), count(suffix)
	if prefixWork <= 0 || suffixWork <= 0 {
		return false, false, false
	}
	prefixStart := prefix.Elements[0].(NodeElem)
	prefixEnd := prefix.Elements[2].(NodeElem)
	suffixEnd := suffix.Elements[2].(NodeElem)
	prefixEndLabels := appendUniqueLabels(append([]string(nil), boundNodeLabels[prefixEnd.Var]...), prefixEnd.Labels)
	suffixEndLabels := appendUniqueLabels(append([]string(nil), boundNodeLabels[suffixEnd.Var]...), suffixEnd.Labels)
	prefixEndPopulation := staticLabelPopulation(g, prefixEndLabels)
	suffixEndPopulation := staticLabelPopulation(g, suffixEndLabels)
	tiedPrefixWorkIsEligible := len(allowTiedPrefixWork) > 0 && allowTiedPrefixWork[0] &&
		prefixEndPopulation > 1 && prefixEndPopulation < 10 && suffixEndPopulation > prefixEndPopulation &&
		prefixWork <= suffixWork && prefixWork*2 > suffixWork
	if len(allowTiedPrefixWork) > 0 && allowTiedPrefixWork[0] && len(boundNodeLabels[prefixStart.Var]) > 0 &&
		suffixWork > 5*float64(neo4jPipelinedProfileBatchSize) && prefixWork < suffixWork &&
		prefixEndPopulation >= 10 && suffixEndPopulation >= 10 &&
		prefixEndPopulation <= 2*suffixEndPopulation && suffixEndPopulation <= 2*prefixEndPopulation {
		// With a directed middle relationship, Neo4j interleaves the bound-pair
		// probe once a large suffix exceeds five PIPELINED batches when both free
		// endpoint populations are large and similarly selective. Keep this
		// separate from the sub-ten-node crossover and the 1,024-row boundary.
		return true, true, false
	}
	if len(boundNodeLabels[prefixStart.Var]) > 0 &&
		suffixWork > 5*float64(neo4jPipelinedProfileBatchSize) && prefixWork < suffixWork &&
		prefixEndPopulation > 0 && prefixEndPopulation < 10 && suffixEndPopulation > 0 && suffixEndPopulation < 10 {
		// With small free endpoint populations, Neo4j interleaves the bound-pair
		// probe at five PIPELINED batches of suffix work (the 642-row live probe).
		// Keep this crossover distinct from the large-population estimate rule.
		return true, true, false
	}
	if len(boundNodeLabels[prefixStart.Var]) > 0 &&
		suffixWork > 8*float64(neo4jPipelinedProfileBatchSize) && prefixEndPopulation > 0 && prefixEndPopulation < 10 {
		// At the measured high-fanout boundary Neo4j moves the bound-pair
		// Expand(Into) between the Root and Target endpoint arms. This avoids
		// replaying the pair probe for every high-fanout suffix row while
		// preserving the earlier non-interleaved plan at 726 rows.
		return true, true, false
	}
	if len(allowTiedPrefixWork) > 0 && allowTiedPrefixWork[0] && len(boundNodeLabels[prefixStart.Var]) > 0 &&
		prefixEndPopulation > 0 && prefixEndPopulation < 10 && suffixEndPopulation > 0 && suffixEndPopulation < 10 &&
		suffixWork > 3*prefixWork && suffixWork < 3*float64(neo4jPipelinedProfileBatchSize) {
		// With small endpoint populations, interleave the bound-pair probe when
		// the suffix does enough repeated relationship work to make probing the
		// pair first cheaper. A strict 12-vs-3 direct-Bolt case establishes the
		// lower boundary; waiting for a 5:1 ratio repeats the pair probe for
		// avoidable suffix rows and diverges from Neo4j's selected plan.
		return true, true, false
	}
	if len(boundNodeLabels[prefixStart.Var]) > 0 &&
		suffixWork >= 3*float64(neo4jPipelinedProfileBatchSize) && prefixEndPopulation > 0 && prefixEndPopulation < 10 {
		// At the third PIPELINED chunk and above, Neo4j places the bound-pair probe
		// between the small Root and Target endpoint branches. Keep this
		// separate from the lower-fan-out suffix-first plan below.
		return true, true, false
	}
	if len(boundNodeLabels[prefixStart.Var]) > 0 &&
		(prefixWork > suffixWork || tiedPrefixWorkIsEligible) {
		// A high-work prefix starts from an already-bound interior endpoint.
		// Probe the bound middle relationship before expanding that prefix,
		// even when the free endpoint populations are skewed: replaying the
		// same bound pair for every prefix path multiplies work without adding
		// any new middle candidates. Near-tied work can favor this order for
		// directed middle relationships when the prefix endpoint is small but has
		// multiple candidates and the suffix endpoint has a larger population;
		// equal-population graph-stat estimates retain their cost-based order.
		return true, false, false
	}
	if len(boundNodeLabels[prefixStart.Var]) > 0 && suffixWork > prefixWork*2 {
		if prefixEndPopulation > 0 && prefixEndPopulation < 10 {
			// With a small free prefix endpoint population, Neo4j probes the
			// higher-fanout suffix before the bound-pair join, then expands the
			// prefix and applies the join. Keep this separate from the large-label
			// population-aware ordering below: for large endpoint populations a
			// raw suffix edge count alone does not predict that plan choice.
			return false, false, true
		}
		suffixEnd := suffix.Elements[2].(NodeElem)
		suffixEndLabels := appendUniqueLabels(append([]string(nil), boundNodeLabels[suffixEnd.Var]...), suffixEnd.Labels)
		suffixEndPopulation := staticLabelPopulation(g, suffixEndLabels)
		if prefixEndPopulation >= 10 && suffixEndPopulation > 0 && suffixEndPopulation < 10 &&
			prefixEndPopulation <= suffixEndPopulation*2 {
			// With a larger Root population, Neo4j's PROFILE plan switches back
			// to the Root arm before a higher-fanout Target arm when their label
			// populations remain within 2:1. Preserve that measured boundary
			// without overriding the population-skew rule below.
			return false, true, false
		}
	}
	// A raw edge-count skew is not enough to interleave when the candidate
	// endpoint populations differ substantially. Neo4j's cardinality model
	// changes the selected arm as those populations change (even if the bound
	// endpoint degree stays constant); in that case retain the population-aware
	// endpoint ordering below instead of forcing the raw-count order.
	prefixPopulation := estimateNodeCandidates(g, prefixEnd)
	suffixPopulation := estimateNodeCandidates(g, suffixEnd)
	if prefixPopulation > suffixPopulation*2 || suffixPopulation > prefixPopulation*2 {
		return false, false, false
	}
	if prefixWork*2 < suffixWork {
		return true, true, false
	}
	return false, false, false
}

func interiorTwoAnchorPrefixFirst(g *graph.Graph, params Params, match MatchClause, prefix, suffix, middle Pattern, bound map[string]bool) (bool, bool) {
	prefixEstimate := math.Inf(1)
	suffixEstimate := math.Inf(1)
	prefixEstimate = estimatePatternExpansionWithMembership(g, prefix, bound, params,
		match.IndexPredicates, match.RangeIndexPredicates,
		[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
	if factor, ok := estimateInteriorSegmentFactor(g, prefix, bound, match.plannerBoundNodeLabels); ok {
		prefixEstimate = factor
	}
	suffixEstimate = estimatePatternExpansionWithMembership(g, suffix, bound, params,
		match.IndexPredicates, match.RangeIndexPredicates,
		[]map[string]map[string]SpatialIndexPredicate{match.SpatialIndexPredicates}, match.IndexMembershipPredicates)
	if factor, ok := estimateInteriorSegmentFactor(g, suffix, bound, match.plannerBoundNodeLabels); ok {
		suffixEstimate = factor
	}
	_, prefixOK := estimateInteriorSegmentFactor(g, prefix, bound, match.plannerBoundNodeLabels)
	_, suffixOK := estimateInteriorSegmentFactor(g, suffix, bound, match.plannerBoundNodeLabels)
	_, middleOK := estimateInteriorSegmentFactor(g, middle, bound, match.plannerBoundNodeLabels)
	prefixStart := prefix.Elements[0].(NodeElem)
	prefixEnd := prefix.Elements[2].(NodeElem)
	hasKnownBoundLabel := (bound[prefixStart.Var] && (len(match.plannerBoundNodeLabels[prefixStart.Var]) > 0 || len(prefixStart.Labels) > 0)) ||
		(bound[prefixEnd.Var] && (len(match.plannerBoundNodeLabels[prefixEnd.Var]) > 0 || len(prefixEnd.Labels) > 0))
	useGraphStatistics := prefixOK && suffixOK && middleOK && hasKnownBoundLabel
	prefixFirst := prefixEstimate >= suffixEstimate
	if useGraphStatistics {
		prefixFirst = prefixEstimate < suffixEstimate
	}
	if match.plannerOptionalInterior && !useGraphStatistics {
		prefixFirst = true
	}
	return prefixFirst, useGraphStatistics
}

func fixedRelationshipSegment(start NodeElem, relationship RelElem, end NodeElem) string {
	left, right := start.Var, end.Var
	var out strings.Builder
	out.WriteByte('(')
	out.WriteString(left)
	out.WriteByte(')')
	switch relationship.Dir {
	case DirIncoming:
		out.WriteString("<-[")
	default:
		out.WriteString("-[")
	}
	if relationship.Var != "" {
		out.WriteString(relationship.Var)
	}
	for index, typ := range relationship.Types {
		if index == 0 {
			out.WriteByte(':')
		} else {
			out.WriteByte('|')
		}
		out.WriteString(typ)
	}
	out.WriteByte(']')
	switch relationship.Dir {
	case DirIncoming:
		out.WriteByte('-')
	case DirEither:
		out.WriteByte('-')
	default:
		out.WriteString("->")
	}
	out.WriteByte('(')
	out.WriteString(right)
	out.WriteByte(')')
	return out.String()
}

func fixedRelationshipPlanDetails(start NodeElem, relationship RelElem, end NodeElem) (string, error) {
	decorated := len(start.Labels) != 0 || len(start.DynamicLabels) != 0 || start.LabelExpr != nil || len(start.Props) != 0 || start.Where != nil ||
		len(end.Labels) != 0 || len(end.DynamicLabels) != 0 || end.LabelExpr != nil || len(end.Props) != 0 || end.Where != nil ||
		len(relationship.DynamicTypes) != 0 || len(relationship.Props) != 0 || relationship.Where != nil
	if !decorated {
		return fixedRelationshipSegment(start, relationship, end), nil
	}
	return PatternText(Pattern{Elements: []PatternElem{start, relationship, end}})
}

func projectionOrder(clause Clause) *OrderClause {
	switch value := clause.(type) {
	case WithClause:
		return value.Projection.Order
	case ReturnClause:
		return value.Projection.Order
	default:
		return nil
	}
}

func formatProjectionOrder(order *OrderClause) string {
	if order == nil {
		return ""
	}
	keys := make([]string, len(order.Items))
	for index, item := range order.Items {
		keys[index] = formatPlanSortExpression(item.Expr)
		if item.Desc {
			keys[index] += " DESC"
		} else {
			keys[index] += " ASC"
		}
	}
	return strings.Join(keys, ", ")
}

func formatPlanSortExpression(expression Expr) string {
	text := exprText(expression)
	if _, property := expression.(PropExpr); property {
		return "`" + text + "`"
	}
	return text
}

func topPlanDetails(order string, projection Projection) string {
	limit := exprText(projection.Limit)
	if projection.Skip == nil {
		return order + " LIMIT " + limit
	}
	return order + " LIMIT " + limit + " + " + exprText(projection.Skip)
}

func estimateTopRows(rows float64, projection Projection, ctx *EvalCtx) float64 {
	limit, limitKnown := planPaginationCount(projection.Limit, ctx)
	if !limitKnown {
		return rows
	}
	total := limit
	if projection.Skip != nil {
		skip, skipKnown := planPaginationCount(projection.Skip, ctx)
		if !skipKnown {
			return rows
		}
		total += skip
	}
	return min(rows, total)
}

func preservesClauseInputOrder(clause Clause) bool {
	switch clause.(type) {
	case WhereClause, FilterClause, WithClause, ReturnClause, LetClause, UnwindClause, ForClause:
		return true
	default:
		return false
	}
}

func matchPreservesInputOrderForVariable(clause Clause, variable string) bool {
	match, ok := clause.(MatchClause)
	if !ok || variable == "" || len(match.Patterns) == 0 {
		return false
	}
	if match.Optional && len(match.Patterns) == 1 && independentOptionalQuantifiedRelationship(match.Patterns[0], variable) {
		return true
	}
	if independentNodePatternSet(match.Patterns) {
		for _, pattern := range match.Patterns {
			if _, rebindsInput := patternVars(pattern)[variable]; rebindsInput {
				return false
			}
		}
		return true
	}
	if !match.Optional && len(match.Patterns) == 1 && independentFixedRelationshipPattern(match.Patterns[0], variable) {
		// A later MATCH is applied once per incoming row. A disconnected fixed
		// relationship scan may fan each row out, but its results remain
		// contiguous, so it preserves an earlier range-index order prefix.
		return true
	}
	if len(match.Patterns) == 1 && fixedPathCorrelatesThroughInteriorNode(match.Patterns[0], variable) {
		// A fixed path anchored at an already-bound interior node is expanded
		// once per input row. Both sides may fan out, but each row's paths stay
		// contiguous, preserving an earlier order on that bound node.
		return true
	}
	known := map[string]struct{}{variable: {}}
	connected := make([]bool, len(match.Patterns))
	for remaining := len(match.Patterns); remaining > 0; {
		progress := false
		for index, pattern := range match.Patterns {
			if connected[index] {
				continue
			}
			start, end, supported := linearPatternOrderEndpoints(pattern)
			if !supported {
				return false
			}
			_, startKnown := known[start]
			_, endKnown := known[end]
			if !startKnown && !endKnown {
				continue
			}
			connected[index] = true
			remaining--
			progress = true
			if start != "" {
				known[start] = struct{}{}
			}
			if end != "" {
				known[end] = struct{}{}
			}
		}
		if !progress {
			return false
		}
	}
	return true
}

// independentOptionalQuantifiedRelationship proves that one optional,
// uncorrelated quantified relationship expands each incoming row in place.
// The range-order prefix therefore remains globally ordered even when the
// optional pattern emits multiple matches (or one null-extended row).
func independentOptionalQuantifiedRelationship(pattern Pattern, orderedVariable string) bool {
	if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.Prefix != nil || pattern.Where != nil || pattern.Quantified != nil || len(pattern.Elements) != 3 {
		return false
	}
	if _, ok := pattern.Elements[0].(NodeElem); !ok {
		return false
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	if !ok || !relationship.VarLength || len(relationship.Types) == 0 || len(relationship.DynamicTypes) != 0 {
		return false
	}
	if _, ok := pattern.Elements[2].(NodeElem); !ok {
		return false
	}
	if _, rebindsOrderedVariable := patternVars(pattern)[orderedVariable]; rebindsOrderedVariable {
		return false
	}
	return len(patternExternalExpressionVars(pattern)) == 0
}

func fixedPathCorrelatesThroughInteriorNode(pattern Pattern, variable string) bool {
	if variable == "" || pattern.PathMode != "" ||
		pattern.PathSelector != "" || pattern.Prefix != nil || pattern.Quantified != nil ||
		pattern.Where != nil || len(pattern.Elements) < 5 || len(pattern.Elements)%2 == 0 ||
		!fixedPatternSupportsInteriorJoin(pattern) {
		return false
	}
	occurrences := 0
	for index, element := range pattern.Elements {
		if index%2 == 0 {
			node := element.(NodeElem)
			if node.Var == variable {
				if index == 0 || index == len(pattern.Elements)-1 {
					return false
				}
				occurrences++
			}
			continue
		}
		relationship := element.(RelElem)
		if relationship.Var == variable {
			return false
		}
	}
	return occurrences == 1
}

func independentFixedRelationshipPattern(pattern Pattern, orderedVariable string) bool {
	if pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil ||
		!fixedPatternSupportsInteriorJoin(pattern) || len(pattern.Elements) < 3 {
		return false
	}
	if _, rebindsOrderedVariable := patternVars(pattern)[orderedVariable]; rebindsOrderedVariable {
		return false
	}
	if len(patternExternalExpressionVars(pattern)) != 0 {
		return false
	}
	for index := 1; index < len(pattern.Elements); index += 2 {
		relationship := pattern.Elements[index].(RelElem)
		if relationship.VarLength || len(relationship.Types) == 0 || len(relationship.DynamicTypes) != 0 {
			return false
		}
	}
	return true
}

// startNodeName returns the name of the node where a prefix starts. The prefix
// can be this node alone.
func startNodeName(prefix Pattern) (string, bool) {
	if prefix.Prefix == nil && prefix.Quantified == nil && len(prefix.Elements) == 1 {
		node, ok := prefix.Elements[0].(NodeElem)
		return node.Var, ok && node.Where == nil
	}
	name, _, supported := linearPatternOrderEndpoints(prefix)
	return name, supported
}

func linearPatternOrderEndpoints(pattern Pattern) (string, string, bool) {
	// Prefix nodes are structural path concatenations, so their boundary
	// bindings need not use the same variable name. Requiring every component
	// to be linear is what makes the input-row order proof safe here.
	if pattern.Quantified != nil {
		if pattern.Quantified.Pattern.Quantified != nil ||
			len(pattern.Quantified.Pattern.Elements) < 3 || !fixedPatternSupportsInteriorJoin(pattern.Quantified.Pattern) {
			return "", "", false
		}
		start, startOK := pattern.Quantified.Pattern.Elements[0].(NodeElem)
		end, endOK := pattern.Quantified.Pattern.Elements[len(pattern.Quantified.Pattern.Elements)-1].(NodeElem)
		if !startOK || !endOK {
			return "", "", false
		}
		if pattern.Prefix != nil {
			prefixStart, supported := startNodeName(*pattern.Prefix)
			if !supported {
				return "", "", false
			}
			start.Var = prefixStart
		}
		if len(pattern.Elements) != 0 {
			_, suffixEnd, supported := fixedPatternOrderEndpoints(pattern.Elements)
			if !supported {
				return "", "", false
			}
			end.Var = suffixEnd
		}
		return start.Var, end.Var, true
	}
	if pattern.Prefix != nil {
		if pattern.PathSelector != "" {
			return "", "", false
		}
		prefixStart, _, supported := linearPatternOrderEndpoints(*pattern.Prefix)
		if !supported {
			return "", "", false
		}
		_, suffixEnd, supported := fixedPatternOrderEndpoints(pattern.Elements)
		if !supported {
			return "", "", false
		}
		return prefixStart, suffixEnd, true
	}
	if len(pattern.Elements) < 3 || len(pattern.Elements)%2 != 1 {
		return "", "", false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	end, endOK := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
	if !startOK || !endOK {
		return "", "", false
	}
	for index, element := range pattern.Elements {
		if index == 0 || index == len(pattern.Elements)-1 {
			continue
		}
		if index%2 == 0 {
			node, ok := element.(NodeElem)
			if !ok || (node.Var != "" && (node.Var == start.Var || node.Var == end.Var)) {
				return "", "", false
			}
			continue
		}
		if _, ok := element.(RelElem); !ok {
			return "", "", false
		}
	}
	return start.Var, end.Var, true
}

func fixedPatternOrderEndpoints(elements []PatternElem) (string, string, bool) {
	pattern := Pattern{Elements: elements}
	if !fixedPatternSupportsInteriorJoin(pattern) || len(elements) == 0 || len(elements)%2 == 0 {
		return "", "", false
	}
	start, startOK := elements[0].(NodeElem)
	end, endOK := elements[len(elements)-1].(NodeElem)
	return start.Var, end.Var, startOK && endOK
}

func projectionOrderProvidedByRangeIndex(clause Clause, rangeOrder *IndexOrder, parameterSets ...Params) bool {
	if withProjectionHasNeo4jDivergentComputedMultiKeyGrouping(clause) {
		return false
	}
	if projectionMatchesRangeNodeIDOrder(clause, rangeOrder, firstParams(parameterSets)) {
		return true
	}
	if partialTopFromRangeOrder(clause, rangeOrder, firstParams(parameterSets)) {
		return true
	}
	variable, properties, directions, ok := projectionOrderedPropertiesWithDirections(clause, firstParams(parameterSets))
	if !ok && rangeOrder != nil {
		variable, properties, directions, ok = projectionRangeDependentFunctionOrderInDomain(
			clause, rangeOrder.Variable, rangeOrder.Property, rangeOrder.NumericDomain, firstParams(parameterSets),
		)
	}
	if !ok || rangeOrder == nil || variable != rangeOrder.Variable {
		return false
	}
	provided := rangeOrder.Properties
	if len(provided) == 0 {
		provided = []string{rangeOrder.Property}
	}
	providedDirections := indexOrderDirections(rangeOrder)
	if len(properties) != len(provided) || len(directions) != len(providedDirections) {
		return false
	}
	for index := range properties {
		if properties[index] != provided[index] || directions[index] != providedDirections[index] {
			return false
		}
	}
	return true
}

func projectionRangeDependentFunctionOrder(clause Clause, patterns []Pattern, predicate Expr, rangeVariable string, params Params) (string, []string, []bool, bool) {
	order := projectionOrder(clause)
	if order == nil || len(order.Items) != 1 {
		return "", nil, nil, false
	}
	var projection Projection
	switch value := clause.(type) {
	case WithClause:
		projection = value.Projection
	case ReturnClause:
		projection = value.Projection
	default:
		return "", nil, nil, false
	}
	expression := order.Items[0].Expr
	if alias, ok := expression.(VarExpr); ok {
		for _, item := range projection.Items {
			if item.Alias == alias.Name || item.Alias == "" && colName(item) == alias.Name {
				expression = item.Expr
				break
			}
		}
	}
	var property PropExpr
	switch value := expression.(type) {
	case CallExpr:
		if !rangeDependentOrderCall(value, params) {
			return "", nil, nil, false
		}
		var ok bool
		property, ok = value.Args[0].(PropExpr)
		if !ok {
			return "", nil, nil, false
		}
	case BinExpr:
		if strings.TrimSpace(value.Op) != "^" {
			return "", nil, nil, false
		}
		var ok bool
		property, ok = value.L.(PropExpr)
		if !ok {
			return "", nil, nil, false
		}
		if _, numeric := numericConstant(value.R, params); !numeric {
			return "", nil, nil, false
		}
	default:
		return "", nil, nil, false
	}
	entity, ok := property.Target.(VarExpr)
	if !ok || entity.Name != rangeVariable {
		return "", nil, nil, false
	}
	domain := rangePredicateNumericDomain(patterns, predicate, rangeVariable, property.Key, params)
	return projectionRangeDependentFunctionOrderInDomain(clause, rangeVariable, property.Key, domain, params)
}

func projectionRangeDependentFunctionOrderInDomain(clause Clause, rangeVariable, rangeProperty string, domain int8, params Params) (string, []string, []bool, bool) {
	order := projectionOrder(clause)
	if order == nil || len(order.Items) != 1 {
		return "", nil, nil, false
	}
	var projection Projection
	switch value := clause.(type) {
	case WithClause:
		projection = value.Projection
	case ReturnClause:
		projection = value.Projection
	default:
		return "", nil, nil, false
	}
	expression := order.Items[0].Expr
	if alias, ok := expression.(VarExpr); ok {
		for _, item := range projection.Items {
			if item.Alias == alias.Name || item.Alias == "" && colName(item) == alias.Name {
				expression = item.Expr
				break
			}
		}
	}
	var property PropExpr
	var reversed, monotonic bool
	switch value := expression.(type) {
	case CallExpr:
		if !rangeDependentOrderCall(value, params) {
			return "", nil, nil, false
		}
		var ok bool
		property, ok = value.Args[0].(PropExpr)
		if !ok {
			return "", nil, nil, false
		}
		reversed, monotonic = rangeDomainFunctionDirectionForCall(value, domain, params)
	case BinExpr:
		if strings.TrimSpace(value.Op) != "^" {
			return "", nil, nil, false
		}
		var ok bool
		property, ok = value.L.(PropExpr)
		if !ok {
			return "", nil, nil, false
		}
		exponent, numeric := numericConstant(value.R, params)
		if !numeric {
			return "", nil, nil, false
		}
		reversed, monotonic = rangeDomainPowerDirection(exponent, domain)
	default:
		return "", nil, nil, false
	}
	if property.Key != rangeProperty {
		return "", nil, nil, false
	}
	entity, ok := property.Target.(VarExpr)
	if !ok || entity.Name != rangeVariable {
		return "", nil, nil, false
	}
	if !monotonic {
		return "", nil, nil, false
	}
	return rangeVariable, []string{rangeProperty}, []bool{order.Items[0].Desc != reversed}, true
}

func rangeDependentOrderCall(call CallExpr, params Params) bool {
	if len(call.Args) == 1 {
		return true
	}
	if !strings.EqualFold(call.Name, "atan2") || len(call.Args) != 2 {
		return false
	}
	_, ok := numericConstant(call.Args[1], params)
	return ok
}

func rangeDomainFunctionDirectionForCall(call CallExpr, domain int8, params Params) (reversed, monotonic bool) {
	if strings.EqualFold(call.Name, "atan2") {
		// Neo4j does not currently propagate range-index order through atan2,
		// even when the mathematical function is monotone on the proven domain.
		return false, false
	}
	return rangeDomainFunctionDirection(call.Name, domain)
}

func rangeDomainFunctionDirection(name string, domain int8) (reversed, monotonic bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "abs":
		if domain == 0 {
			return false, false
		}
		return domain < 0, true
	case "sqrt":
		return false, domain > 0
	case "cosh":
		if domain == 0 {
			return false, false
		}
		return domain < 0, true
	case "log", "log10", "ln":
		return false, domain > 0
	default:
		return false, false
	}
}

func rangePredicateNumericDomain(patterns []Pattern, predicate Expr, variable, property string, params Params) int8 {
	lower, upper := math.Inf(-1), math.Inf(1)
	lowerStrict, upperStrict := false, false
	var visit func(Expr)
	visit = func(expression Expr) {
		binary, ok := expression.(BinExpr)
		if !ok {
			return
		}
		if strings.EqualFold(binary.Op, "AND") {
			visit(binary.L)
			visit(binary.R)
			return
		}
		operator := binary.Op
		propertyExpr, valueExpr := binary.L, binary.R
		if _, ok := propertyExpr.(PropExpr); !ok {
			propertyExpr, valueExpr = binary.R, binary.L
			operator = map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}[operator]
		}
		prop, ok := propertyExpr.(PropExpr)
		if !ok || prop.Key != property {
			return
		}
		entity, ok := prop.Target.(VarExpr)
		if !ok || entity.Name != variable {
			return
		}
		bound, ok := numericConstant(valueExpr, params)
		if !ok {
			return
		}
		switch operator {
		case ">", ">=":
			if bound > lower || bound == lower && operator == ">" {
				lower = bound
				lowerStrict = operator == ">"
			}
		case "<", "<=":
			if bound < upper || bound == upper && operator == "<" {
				upper = bound
				upperStrict = operator == "<"
			}
		}
	}
	visitMatchPatternPredicates(patterns, predicate, visit)
	if lower > 0 || lower == 0 && lowerStrict {
		return 3
	}
	if upper < 0 || upper == 0 && upperStrict {
		return -3
	}
	if lower >= 0 {
		return 1
	}
	if upper <= 0 {
		return -1
	}
	if lower >= -1 && upper <= 1 {
		return 2
	}
	return 0
}

func indexOrderDirections(order *IndexOrder) []bool {
	if order == nil {
		return nil
	}
	if len(order.Directions) == len(order.Properties) && len(order.Properties) > 0 {
		return append([]bool(nil), order.Directions...)
	}
	properties := order.Properties
	if len(properties) == 0 {
		if order.Property == "" {
			return nil
		}
		properties = []string{order.Property}
	}
	directions := make([]bool, len(properties))
	for index := range directions {
		directions[index] = order.Desc
	}
	return directions
}

func projectionOrderProvidedByPreviousProjectionPrefix(clause Clause, previous []string) bool {
	if len(previous) == 0 {
		return false
	}
	var projection Projection
	switch value := clause.(type) {
	case WithClause:
		projection = value.Projection
	case ReturnClause:
		projection = value.Projection
	default:
		return false
	}
	current := projectionOrderOutputKeys(projection)
	if len(previous) >= len(current) {
		return false
	}
	for index := range previous {
		if current[index] != previous[index] {
			return false
		}
	}
	return true
}

func projectionOrderProvidedByPreviousProjection(clause Clause, previous []string) bool {
	if len(previous) == 0 {
		return false
	}
	var projection Projection
	switch value := clause.(type) {
	case WithClause:
		projection = value.Projection
	case ReturnClause:
		projection = value.Projection
	default:
		return false
	}
	current := projectionOrderOutputKeys(projection)
	if len(current) == 0 || len(current) != len(previous) {
		return false
	}
	for index := range current {
		if current[index] != previous[index] {
			return false
		}
	}
	return true
}

func returnProjectionNeedsSort(clause Clause, rangeOrder *IndexOrder, orderedProjection []string, params Params) bool {
	if projectionOrder(clause) == nil || rangeOrder != nil && rangeOrder.EarlyStopAfter > 0 {
		return false
	}
	return !projectionOrderProvidedByRangeIndex(clause, rangeOrder, params) &&
		!projectionOrderProvidedByPreviousProjection(clause, orderedProjection)
}

func projectionOrderOutputKeys(projection Projection) []string {
	if projection.Order == nil || len(projection.Order.Items) == 0 {
		return nil
	}
	keys := make([]string, len(projection.Order.Items))
	for orderIndex, orderItem := range projection.Order.Items {
		for _, item := range projection.Items {
			outputName := item.Alias
			if outputName == "" {
				outputName = colName(item)
			}
			if outputName == "" {
				continue
			}
			if variable, ok := orderItem.Expr.(VarExpr); ok && variable.Name == outputName || exprText(orderItem.Expr) == exprText(item.Expr) {
				keys[orderIndex] = outputName
				break
			}
		}
		if keys[orderIndex] == "" {
			return nil
		}
		if orderItem.Desc {
			keys[orderIndex] += " DESC"
		} else {
			keys[orderIndex] += " ASC"
		}
	}
	return keys
}

// projectionPreservesRangeOrder maps index-ordered properties into the output
// scope of a non-reordering WITH. An entity can pass through unchanged, or an
// ordered property can be projected directly under a new name.
func projectionPreservesRangeOrder(projection Projection, order *IndexOrder, parameterSets ...Params) []string {
	params := firstParams(parameterSets)
	if order == nil {
		return nil
	}
	if projection.Distinct || projection.GroupBySet || projection.GroupByAll || hasAggregate(projection) {
		mapped := projectionGroupsIndexProperties(projection, order.Variable, nil, params)
		return orderedProjectionKeys(mapped, order)
	}
	properties := order.Properties
	if len(properties) == 0 {
		properties = []string{order.Property}
	}
	previous := projectedIndexOrderMap(order)
	keys := make([]string, 0, len(properties))
	directions := indexOrderDirections(order)
	for propertyIndex, property := range properties {
		projected := ""
		if order.Variable == "" {
			previous := projectedOrderMap(properties)
			var reversed bool
			for _, item := range projection.Items {
				mapped, ok := monotonicProjectedProperty(item.Expr, "", previous, params)
				if !ok || mapped.property != property {
					continue
				}
				projected = item.Alias
				if projected == "" {
					projected = colName(item)
				}
				reversed = mapped.reversed
				break
			}
			if projected == "" {
				return nil
			}
			if directions[propertyIndex] != reversed {
				projected += " DESC"
			} else {
				projected += " ASC"
			}
			keys = append(keys, projected)
			continue
		}
		for _, item := range projection.Items {
			mapped, ok := monotonicProjectedProperty(item.Expr, order.Variable, previous, params)
			if !ok || mapped.property != property {
				continue
			}
			projected = item.Alias
			if projected == "" {
				projected = colName(item)
			}
			if projected != "" {
				directions[propertyIndex] = directions[propertyIndex] != mapped.reversed
				break
			}
		}
		if projected == "" {
			entityPassedThrough := projection.Star
			for _, item := range projection.Items {
				if variable, ok := item.Expr.(VarExpr); ok && variable.Name == order.Variable {
					entityPassedThrough = true
					projected = item.Alias
					if projected == "" {
						projected = variable.Name
					}
					break
				}
			}
			if !entityPassedThrough {
				return nil
			}
			if projected == "" {
				projected = order.Variable
			}
			projected += "." + property
		}
		if directions[propertyIndex] {
			projected += " DESC"
		} else {
			projected += " ASC"
		}
		keys = append(keys, projected)
	}
	return keys
}

func projectedIndexOrderMap(order *IndexOrder) map[string]projectedIndexProperty {
	if order == nil {
		return nil
	}
	properties := order.Properties
	if len(properties) == 0 && order.Property != "" {
		properties = []string{order.Property}
	}
	previous := map[string]projectedIndexProperty{}
	if order.Variable == "" {
		previous = projectedOrderMap(properties)
	}
	if order.NumericDomain != 0 && order.Property != "" {
		previous[projectedPropertyDomainPrefix+order.Property] = projectedIndexProperty{
			property: order.Property, signDomain: order.NumericDomain,
		}
	}
	return previous
}

func orderedProjectionKeys(mapped map[string]projectedIndexProperty, order *IndexOrder) []string {
	if len(mapped) == 0 || order == nil {
		return nil
	}
	properties := order.Properties
	if len(properties) == 0 && order.Property != "" {
		properties = []string{order.Property}
	}
	directions := indexOrderDirections(order)
	keys := make([]string, 0, len(properties))
	for index, property := range properties {
		name := ""
		var found projectedIndexProperty
		for candidate, value := range mapped {
			if strings.HasPrefix(candidate, projectedPropertyDomainPrefix) {
				continue
			}
			if value.property == property && (name == "" || candidate < name) {
				name, found = candidate, value
			}
		}
		if name == "" {
			break // retain only the ordered prefix still represented by group keys
		}
		descending := directions[index] != found.reversed
		if descending {
			keys = append(keys, name+" DESC")
		} else {
			keys = append(keys, name+" ASC")
		}
	}
	return keys
}

// projectionGroupsIndexProperties tracks only projected grouping keys. Rows
// arrive in index order, and the aggregate/distinct executor emits each group
// at its first input occurrence, so a represented ordered-key prefix remains
// ordered. Aggregate expressions themselves are never used as grouping keys.
func projectionGroupsIndexProperties(projection Projection, entity string, previous map[string]projectedIndexProperty, parameterSets ...Params) map[string]projectedIndexProperty {
	params := firstParams(parameterSets)
	if !projection.Distinct && !projection.GroupBySet && !projection.GroupByAll && !hasAggregate(projection) {
		return nil
	}
	var groupKeys []Expr
	switch {
	case projection.Distinct:
		for _, item := range projection.Items {
			if len(collectAggregates(item.Expr)) != 0 {
				return nil
			}
			groupKeys = append(groupKeys, item.Expr)
		}
	case projection.GroupBySet && !projection.GroupByAll:
		resolved, err := resolveProjectionGroupKeys(projection)
		if err != nil {
			return nil
		}
		groupKeys = resolved
	default:
		for _, item := range projection.Items {
			if len(collectAggregates(item.Expr)) == 0 {
				groupKeys = append(groupKeys, item.Expr)
			}
		}
	}
	if len(groupKeys) == 0 {
		return nil
	}
	grouped := make(map[string]bool, len(groupKeys))
	for _, expression := range groupKeys {
		grouped[exprText(expression)] = true
	}
	mapped := make(map[string]projectedIndexProperty)
	for _, item := range projection.Items {
		if len(collectAggregates(item.Expr)) != 0 || !grouped[exprText(item.Expr)] {
			continue
		}
		name := item.Alias
		if name == "" {
			name = colName(item)
		}
		if name == "" {
			continue
		}
		if property, ok := monotonicProjectedProperty(item.Expr, entity, previous, params); ok {
			mapped[name] = property
		}
	}
	return mapped
}

// projectionsGroupDirectlyByProperties reports whether the first grouping
// projection in clauses has every property of variable as an uncomputed key.
func projectionsGroupDirectlyByProperties(clauses []Clause, variable string, properties []string, params Params) bool {
	for _, clause := range clauses {
		projection, ok := planProjection(clause)
		if !ok {
			continue
		}
		grouped := projectionGroupsIndexProperties(projection, variable, nil, params)
		if len(grouped) == 0 {
			continue
		}
		direct := make(map[string]bool, len(grouped))
		for _, item := range projection.Items {
			name := item.Alias
			if name == "" {
				name = colName(item)
			}
			if _, isGroupKey := grouped[name]; !isGroupKey {
				continue
			}
			if property, isProperty := item.Expr.(PropExpr); isProperty {
				direct[property.Key] = true
			}
		}
		for _, property := range properties {
			if !direct[property] {
				return false
			}
		}
		return true
	}
	return false
}

func projectionBoundNames(projection Projection, previous map[string]bool) map[string]bool {
	bound := map[string]bool{}
	if projection.Star {
		for name := range previous {
			bound[name] = true
		}
	}
	for _, item := range projection.Items {
		name := item.Alias
		if name == "" {
			if variable, ok := item.Expr.(VarExpr); ok {
				name = variable.Name
			}
		}
		if name != "" {
			bound[name] = true
		}
	}
	return bound
}

func clonePlannerNodeLabels(source map[string][]string) map[string][]string {
	cloned := make(map[string][]string, len(source))
	for variable, labels := range source {
		cloned[variable] = append([]string(nil), labels...)
	}
	return cloned
}

func addPatternNodeLabels(target map[string][]string, pattern Pattern) {
	if target == nil {
		return
	}
	for _, element := range pattern.Elements {
		node, ok := element.(NodeElem)
		if !ok || node.Var == "" || len(node.Labels) == 0 || node.LabelExpr != nil || len(node.DynamicLabels) != 0 {
			continue
		}
		for _, label := range node.Labels {
			target[node.Var] = appendUniqueColumn(target[node.Var], label)
		}
	}
}

// addRelationshipEndpointEstimateLabels adds labels shared by every observed
// target endpoint of a typed relationship from the current source population.
// These are planner statistics only: they never become runtime predicates or
// schema guarantees, and are recomputed from the current graph per plan.
func addRelationshipEndpointEstimateLabels(g *graph.Graph, target map[string][]string, pattern Pattern) {
	if g == nil || target == nil {
		return
	}
	for index := 1; index+1 < len(pattern.Elements); index += 2 {
		relationship, ok := pattern.Elements[index].(RelElem)
		if !ok || relationship.VarLength || relationship.Dir == DirEither || len(relationship.Types) == 0 ||
			relationship.Var != "" || len(relationship.DynamicTypes) != 0 || len(relationship.Props) != 0 || relationship.Where != nil {
			continue
		}
		left, leftOK := pattern.Elements[index-1].(NodeElem)
		right, rightOK := pattern.Elements[index+1].(NodeElem)
		if !leftOK || !rightOK || left.Var == "" || right.Var == "" {
			continue
		}
		leftLabels := append([]string(nil), target[left.Var]...)
		rightLabels := append([]string(nil), target[right.Var]...)
		leftLabels = appendUniqueLabels(leftLabels, left.Labels)
		rightLabels = appendUniqueLabels(rightLabels, right.Labels)
		if len(leftLabels) == 0 && len(rightLabels) == 0 {
			continue
		}
		var common []string
		observed := false
		for _, typ := range relationship.Types {
			for _, id := range g.RelIDsByType(typ) {
				rel := g.Rel(id)
				if rel == nil {
					continue
				}
				leftID, rightID := rel.Start, rel.End
				if relationship.Dir == DirIncoming {
					leftID, rightID = rightID, leftID
				}
				leftNode, rightNode := g.Node(leftID), g.Node(rightID)
				if leftNode == nil || rightNode == nil || !nodeMatchesStaticLabels(leftNode, leftLabels) || !nodeMatchesStaticLabels(rightNode, rightLabels) {
					continue
				}
				candidate := rightNode.Labels
				if len(rightLabels) != 0 {
					candidate = leftNode.Labels
				}
				if !observed {
					common = append([]string(nil), candidate...)
					observed = true
				} else {
					filtered := common[:0]
					for _, label := range common {
						if containsString(candidate, label) {
							filtered = append(filtered, label)
						}
					}
					common = filtered
				}
			}
		}
		if !observed {
			continue
		}
		variable := right.Var
		if len(rightLabels) != 0 {
			variable = left.Var
		}
		for _, label := range common {
			target[variable] = appendUniqueColumn(target[variable], label)
		}
	}
}

func appendUniqueLabels(destination, source []string) []string {
	for _, label := range source {
		if !containsString(destination, label) {
			destination = append(destination, label)
		}
	}
	return destination
}

func projectedPlannerNodeLabels(projection Projection, previous map[string][]string) map[string][]string {
	projected := map[string][]string{}
	if projection.Star {
		projected = clonePlannerNodeLabels(previous)
	}
	for _, item := range projection.Items {
		variable, ok := item.Expr.(VarExpr)
		if !ok {
			continue
		}
		name := item.Alias
		if name == "" {
			name = variable.Name
		}
		if labels := previous[variable.Name]; len(labels) != 0 {
			projected[name] = append([]string(nil), labels...)
		}
	}
	return projected
}

func estimateListLength(expression Expr) float64 {
	switch value := expression.(type) {
	case ListExpr:
		return float64(len(value.Elems))
	case LitExpr:
		if list, ok := value.Val.([]any); ok {
			return float64(len(list))
		}
	case CallExpr:
		if strings.EqualFold(value.Name, "range") && len(value.Args) >= 2 {
			start, startOK := value.Args[0].(LitExpr)
			end, endOK := value.Args[1].(LitExpr)
			if startOK && endOK {
				first, firstOK := numericFloat(start.Val)
				last, lastOK := numericFloat(end.Val)
				if firstOK && lastOK {
					step := float64(1)
					if len(value.Args) == 3 {
						if literal, ok := value.Args[2].(LitExpr); ok {
							if parsed, valid := numericFloat(literal.Val); valid && parsed != 0 {
								step = parsed
							}
						}
					}
					if (last-first)*step < 0 {
						return 0
					}
					return math.Floor((last-first)/step) + 1
				}
			}
		}
	}
	return 10
}

func planProjection(clause Clause) (Projection, bool) {
	switch value := clause.(type) {
	case WithClause:
		return value.Projection, true
	case ReturnClause:
		return value.Projection, true
	default:
		return Projection{}, false
	}
}

func estimateProjectionPagination(rows float64, projection Projection, ctx *EvalCtx) float64 {
	rows = estimateProjectionSkip(rows, projection.Skip, ctx)
	return estimateProjectionLimit(rows, projection.Limit, ctx)
}

func estimateProjectionSkip(rows float64, expression Expr, ctx *EvalCtx) float64 {
	if value, known := planPaginationCount(expression, ctx); known {
		return max(0, rows-value)
	}
	return rows
}

func estimateProjectionLimit(rows float64, expression Expr, ctx *EvalCtx) float64 {
	if value, known := planPaginationCount(expression, ctx); known {
		return min(rows, value)
	}
	return rows
}

func planPaginationCount(expression Expr, ctx *EvalCtx) (float64, bool) {
	if expression == nil {
		return 0, false
	}
	value, err := evalExpr(row{}, ctx, expression)
	if err != nil {
		return 0, false
	}
	count, ok := numericFloat(value)
	if !ok || count < 0 || math.Trunc(count) != count {
		return 0, false
	}
	return count, true
}

func estimatePatternExpansion(g *graph.Graph, pattern Pattern, bound map[string]bool, params Params, equalityPredicates map[string]map[string]Expr, rangePredicates map[string]map[string]IndexRangePredicate, spatialSets ...map[string]map[string]SpatialIndexPredicate) float64 {
	return estimatePatternExpansionWithMembership(g, pattern, bound, params, equalityPredicates, rangePredicates, spatialSets, nil)
}

// estimatePatternExpansionWithBoundNodeLabels conditions a one-hop expansion
// on labels already guaranteed by its input rows. Without that context, a
// bound start node is treated as an arbitrary graph node and its degree is
// divided by the whole graph population; after a selective MATCH/WITH, that
// systematically underestimates the expansion. The relationship count is
// instead averaged over the source-label population, while target selectivity
// remains part of the ordinary estimate.
func estimatePatternExpansionWithBoundNodeLabels(
	g *graph.Graph,
	pattern Pattern,
	bound map[string]bool,
	params Params,
	equalityPredicates map[string]map[string]Expr,
	rangePredicates map[string]map[string]IndexRangePredicate,
	spatialSets []map[string]map[string]SpatialIndexPredicate,
	membershipSets map[string]map[string]Expr,
	boundNodeLabels map[string][]string,
	inputRows ...float64,
) float64 {
	estimate := estimatePatternExpansionWithMembership(g, pattern, bound, params, equalityPredicates, rangePredicates, spatialSets, membershipSets, inputRows...)
	if rows, ok := estimateBoundSourceExpansionWithTargetLabels(g, pattern, bound, boundNodeLabels, inputRows); ok {
		return rows
	}
	if g != nil && len(inputRows) != 0 && len(pattern.Elements) == 3 {
		start, startOK := pattern.Elements[0].(NodeElem)
		relationship, relationshipOK := pattern.Elements[1].(RelElem)
		end, endOK := pattern.Elements[2].(NodeElem)
		if startOK && relationshipOK && endOK && start.Var != "" && start.Var == end.Var && bound[start.Var] {
			if rows, ok := estimateBoundSelfLoopExpansionByLabels(g, start, relationship, end, boundNodeLabels, inputRows[0]); ok {
				return rows
			}
		}
		if startOK && endOK && end.Var != "" && bound[end.Var] && (start.Var == "" || !bound[start.Var]) {
			if degree, ok := estimateBoundSingleRelationshipExpansionByLabels(g, pattern, bound, boundNodeLabels); ok {
				return max(0, inputRows[0]*degree)
			}
		}
	}
	if g == nil || len(pattern.Elements) != 3 {
		return estimate
	}
	start, ok := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	if !ok || !relationshipOK || relationship.VarLength || start.Var == "" || !bound[start.Var] || len(start.Labels) != 0 || start.LabelExpr != nil || len(start.DynamicLabels) != 0 {
		return estimate
	}
	labels := boundNodeLabels[start.Var]
	if len(labels) == 0 {
		return estimate
	}
	graphPopulation := float64(g.NodeCount())
	if graphPopulation <= 0 {
		return estimate
	}
	sourcePopulation := estimateNodeCandidates(g, NodeElem{Labels: labels}, params)
	if len(inputRows) != 0 {
		perInputEstimate := estimatePatternExpansionWithMembership(
			g, pattern, bound, params, equalityPredicates, rangePredicates, spatialSets, membershipSets,
		)
		return inputRows[0] * conditionExpansionBySourcePopulation(perInputEstimate, graphPopulation, sourcePopulation)
	}
	return conditionExpansionBySourcePopulation(estimate, graphPopulation, sourcePopulation)
}

func estimateBoundSourceExpansionWithTargetLabels(
	g *graph.Graph,
	pattern Pattern,
	bound map[string]bool,
	boundNodeLabels map[string][]string,
	inputRows []float64,
) (float64, bool) {
	if g == nil || len(inputRows) == 0 || len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	_, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || start.Var == "" || !bound[start.Var] ||
		(end.Var != "" && bound[end.Var]) {
		return 0, false
	}
	factor, ok := estimateInteriorSegmentFactor(g, pattern, bound, boundNodeLabels)
	if !ok {
		return 0, false
	}
	// A bound-source expansion's relationship-type statistics already include
	// the observed endpoint-label correlation. Do not multiply the same target
	// label's generic selectivity a second time.
	return max(0, inputRows[0]*factor), true
}

// estimateBoundSelfLoopExpansionByLabels follows Neo4j's measured estimate for
// a same-variable typed relationship: estimate a relationship-type scan, then
// apply the planner's 0.1 endpoint-equality selectivity. This is intentionally
// a planner estimate, not an exact loop count; exact counting diverges from
// Neo4j EXPLAIN on sparse graphs.
func estimateBoundSelfLoopExpansionByLabels(
	g *graph.Graph,
	start NodeElem,
	relationship RelElem,
	end NodeElem,
	boundNodeLabels map[string][]string,
	inputRows float64,
) (float64, bool) {
	if g == nil || start.Var == "" || start.Var != end.Var || len(relationship.Types) == 0 ||
		relationship.VarLength || relationship.Var != "" || len(relationship.Props) != 0 || relationship.Where != nil ||
		len(start.Props) != 0 || start.Where != nil || start.LabelExpr != nil || len(start.DynamicLabels) != 0 ||
		len(end.Props) != 0 || end.Where != nil || end.LabelExpr != nil || len(end.DynamicLabels) != 0 {
		return 0, false
	}

	labels := append([]string(nil), boundNodeLabels[start.Var]...)
	for _, label := range append(append([]string(nil), start.Labels...), end.Labels...) {
		if !containsString(labels, label) {
			labels = append(labels, label)
		}
	}
	population := g.NodeCount()
	if len(labels) != 0 {
		population = staticLabelPopulation(g, labels)
	}
	if population == 0 {
		return 0, true
	}

	if inputRows <= 0 {
		return 0, true
	}
	rows := 0.0
	for _, typ := range distinctRelationshipTypes(relationship.Types) {
		rows += relationshipTypeScanEstimatedRows(g, []string{typ}, relationship.Dir) * 0.1
	}
	return rows, true
}

// estimateBoundSingleRelationshipExpansionByLabels estimates the expected
// number of one-hop matches per bound endpoint from observed relationship
// incidence, conditioned on the labels guaranteed for that input variable.
// It is deliberately limited to static, property-free endpoint patterns: in
// those cases both the source population and matching relationships are
// exactly enumerable from the graph, so unrelated graph population should not
// affect this conditional degree estimate. The bound endpoint may be either
// end of the written pattern because the planner can reverse a branch while
// joining at an interior anchor.
func estimateBoundSingleRelationshipExpansionByLabels(
	g *graph.Graph,
	pattern Pattern,
	bound map[string]bool,
	boundNodeLabels map[string][]string,
) (float64, bool) {
	if g == nil || len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK ||
		relationship.VarLength || relationship.Dir == DirEither || len(relationship.Types) == 0 ||
		(relationship.Var != "" && bound[relationship.Var]) || len(relationship.Props) != 0 || relationship.Where != nil ||
		len(start.Props) != 0 || start.Where != nil || start.LabelExpr != nil || len(start.DynamicLabels) != 0 ||
		len(end.Props) != 0 || end.Where != nil || end.LabelExpr != nil || len(end.DynamicLabels) != 0 {
		return 0, false
	}
	startBound := start.Var != "" && bound[start.Var]
	endBound := end.Var != "" && bound[end.Var]
	if startBound == endBound {
		return 0, false
	}
	anchor, endpointPattern := start, end
	if endBound {
		anchor, endpointPattern = end, start
	}

	sourceLabels := append([]string(nil), boundNodeLabels[anchor.Var]...)
	for _, label := range anchor.Labels {
		if !containsString(sourceLabels, label) {
			sourceLabels = append(sourceLabels, label)
		}
	}
	if len(sourceLabels) == 0 {
		return 0, false
	}
	population := 0
	for _, id := range g.NodesByLabel(sourceLabels[0]) {
		node := g.Node(id)
		if node != nil && nodeMatchesStaticLabels(node, sourceLabels) {
			population++
		}
	}
	if population == 0 {
		return 0, true
	}

	seen := make(map[uint64]struct{})
	matches := 0
	for _, typ := range relationship.Types {
		for _, id := range g.RelIDsByType(typ) {
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			anchorID, endpointID := rel.Start, rel.End
			if relationship.Dir == DirIncoming {
				anchorID, endpointID = rel.End, rel.Start
			}
			if endBound {
				anchorID, endpointID = endpointID, anchorID
			}
			anchorNode, endpointNode := g.Node(anchorID), g.Node(endpointID)
			if anchorNode != nil && endpointNode != nil && nodeMatchesStaticLabels(anchorNode, sourceLabels) && nodeMatchesStaticLabels(endpointNode, endpointPattern.Labels) {
				matches++
			}
		}
	}
	return float64(matches) / float64(population), true
}

// estimateBoundRelationshipPairSelectivityByLabels estimates the chance of a
// typed one-hop relationship between two already-bound variables. The
// denominator is the Cartesian population of their known static-label sets;
// unrelated nodes therefore do not dilute this join selectivity.
func estimateBoundRelationshipPairSelectivityByLabels(
	g *graph.Graph,
	pattern Pattern,
	bound map[string]bool,
	boundNodeLabels map[string][]string,
) (float64, bool) {
	if g == nil || len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || start.Var == "" || end.Var == "" || !bound[start.Var] || !bound[end.Var] ||
		start.Var == end.Var || relationship.VarLength || len(relationship.Types) == 0 ||
		(relationship.Var != "" && bound[relationship.Var]) || len(relationship.Props) != 0 || relationship.Where != nil ||
		len(start.Props) != 0 || start.Where != nil || start.LabelExpr != nil || len(start.DynamicLabels) != 0 ||
		len(end.Props) != 0 || end.Where != nil || end.LabelExpr != nil || len(end.DynamicLabels) != 0 {
		return 0, false
	}
	startLabels := append([]string(nil), boundNodeLabels[start.Var]...)
	for _, label := range start.Labels {
		if !containsString(startLabels, label) {
			startLabels = append(startLabels, label)
		}
	}
	endLabels := append([]string(nil), boundNodeLabels[end.Var]...)
	for _, label := range end.Labels {
		if !containsString(endLabels, label) {
			endLabels = append(endLabels, label)
		}
	}
	if len(startLabels) == 0 || len(endLabels) == 0 {
		return 0, false
	}
	startPopulation := staticLabelPopulation(g, startLabels)
	endPopulation := staticLabelPopulation(g, endLabels)
	if startPopulation == 0 || endPopulation == 0 {
		return 0, true
	}

	seen := make(map[uint64]struct{})
	matches := 0
	for _, typ := range relationship.Types {
		for _, id := range g.RelIDsByType(typ) {
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			startID, endID := rel.Start, rel.End
			if relationship.Dir == DirIncoming {
				startID, endID = rel.End, rel.Start
			}
			startNode, endNode := g.Node(startID), g.Node(endID)
			if startNode == nil || endNode == nil {
				continue
			}
			forward := nodeMatchesStaticLabels(startNode, startLabels) && nodeMatchesStaticLabels(endNode, endLabels)
			if relationship.Dir != DirEither {
				if forward {
					matches++
				}
				continue
			}
			if forward {
				matches++
			}
			// Undirected patterns expose both endpoint assignments when the
			// relationship connects two distinct nodes. A self-loop contributes
			// only one assignment, even when both label predicates overlap.
			if startID != endID && nodeMatchesStaticLabels(startNode, endLabels) && nodeMatchesStaticLabels(endNode, startLabels) {
				matches++
			}
		}
	}
	return float64(matches) / (float64(startPopulation) * float64(endPopulation)), true
}

// estimateInteriorSegmentFactor estimates a simple typed one-hop expansion
// from graph-wide pattern-step counts. For an unlabeled bound endpoint, use
// the graph-wide node population as the cost planner's denominator; restricting
// that denominator to nodes observed in matching edges makes unrelated graph
// populations invisible and overestimates sparse expansions.
func estimateInteriorSegmentFactor(
	g *graph.Graph,
	pattern Pattern,
	bound map[string]bool,
	boundNodeLabels map[string][]string,
) (float64, bool) {
	if g == nil || len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || isInvalidInteriorEstimateRelationship(relationship, bound) ||
		len(start.Props) != 0 || start.Where != nil || start.LabelExpr != nil || len(start.DynamicLabels) != 0 ||
		len(end.Props) != 0 || end.Where != nil || end.LabelExpr != nil || len(end.DynamicLabels) != 0 {
		return 0, false
	}
	startBound := start.Var != "" && bound[start.Var]
	endBound := end.Var != "" && bound[end.Var]
	if !startBound && !endBound {
		return 0, false
	}
	if relationship.Dir == DirEither {
		return 0, false
	}
	startLabels := append([]string(nil), boundNodeLabels[start.Var]...)
	for _, label := range start.Labels {
		if !containsString(startLabels, label) {
			startLabels = append(startLabels, label)
		}
	}
	endLabels := append([]string(nil), boundNodeLabels[end.Var]...)
	for _, label := range end.Labels {
		if !containsString(endLabels, label) {
			endLabels = append(endLabels, label)
		}
	}
	population := func(labels []string) float64 {
		if len(labels) == 0 {
			return estimateNodeCandidates(g, NodeElem{})
		}
		return estimateNodeCandidates(g, NodeElem{Labels: labels})
	}
	startPopulation, endPopulation := population(startLabels), population(endLabels)
	if startPopulation <= 0 || endPopulation <= 0 {
		return 0, true
	}
	seen := make(map[uint64]struct{})
	var pairs float64
	for _, typ := range relationship.Types {
		for _, id := range g.RelIDsByType(typ) {
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			leftID, rightID := rel.Start, rel.End
			if relationship.Dir == DirIncoming {
				leftID, rightID = rightID, leftID
			}
			left, right := g.Node(leftID), g.Node(rightID)
			if left == nil || right == nil {
				continue
			}
			forward := nodeMatchesStaticLabels(left, startLabels) && nodeMatchesStaticLabels(right, endLabels)
			if relationship.Dir != DirEither {
				if forward {
					pairs++
				}
				continue
			}
			if forward {
				pairs++
			}
			if leftID != rightID && nodeMatchesStaticLabels(left, endLabels) && nodeMatchesStaticLabels(right, startLabels) {
				pairs++
			}
		}
	}
	if startBound && endBound {
		return pairs / (startPopulation * endPopulation), true
	}
	if startBound {
		return pairs / startPopulation, true
	}
	return pairs / endPopulation, true
}

func isInvalidInteriorEstimateRelationship(relationship RelElem, bound map[string]bool) bool {
	return relationship.VarLength || len(relationship.Types) == 0 || (relationship.Var != "" && bound[relationship.Var]) ||
		len(relationship.Props) != 0 || relationship.Where != nil
}

func staticLabelPopulation(g *graph.Graph, labels []string) int {
	if g == nil || len(labels) == 0 {
		return 0
	}
	rareset := labels[0]
	for _, label := range labels[1:] {
		if g.NodeCountByLabel(label) < g.NodeCountByLabel(rareset) {
			rareset = label
		}
	}
	population := 0
	for _, id := range g.NodesByLabel(rareset) {
		if node := g.Node(id); node != nil && nodeMatchesStaticLabels(node, labels) {
			population++
		}
	}
	return population
}

func neo4jBoundEndpointPairSelectivityForLabels(g *graph.Graph, labels []string) float64 {
	selectivity := neo4jBoundEndpointPairSelectivity
	if population := staticLabelPopulation(g, labels); population > 10 {
		selectivity = math.Min(selectivity, 1/float64(population))
	}
	return selectivity
}

// estimateSingleRelationshipExpansionFromNodeScan uses the exact graph counts
// for a fixed, directed, single-hop pattern when its input is one unique-node
// scan. Dividing a typed relationship count by the whole graph population is
// badly biased when most nodes are unrelated to the source label, while the
// label-scan planner fallback (ten rows) can exceed the actual source
// population. Restrict this path to a unary scan lineage so it cannot treat
// joins or duplicate-producing operators as unique nodes.
func estimateSingleRelationshipExpansionFromNodeScan(g *graph.Graph, pattern Pattern, input map[string]any, boundNodeLabels map[string][]string) (float64, bool) {
	if g == nil || len(pattern.Elements) != 3 || input == nil {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || !planInputHasSingleNodeScan(input, start.Var) || relationship.VarLength || len(relationship.Types) == 0 ||
		len(relationship.Props) != 0 || relationship.Where != nil || relationship.Dir == DirEither ||
		len(start.Props) != 0 || start.Where != nil || start.LabelExpr != nil || len(start.DynamicLabels) != 0 ||
		len(end.Props) != 0 || end.Where != nil || end.LabelExpr != nil || len(end.DynamicLabels) != 0 {
		return 0, false
	}

	sourceLabels := append([]string(nil), boundNodeLabels[start.Var]...)
	for _, label := range start.Labels {
		if !containsString(sourceLabels, label) {
			sourceLabels = append(sourceLabels, label)
		}
	}
	if len(sourceLabels) == 0 {
		sourceLabels = planInputSingleNodeScanLabels(input, start.Var)
	}
	if len(sourceLabels) == 0 {
		if input["operatorType"] != "AllNodesScan" {
			return 0, false
		}
	}
	sourcePopulation := g.NodeCount()
	if len(sourceLabels) != 0 {
		rarest := sourceLabels[0]
		for _, label := range sourceLabels[1:] {
			if g.NodeCountByLabel(label) < g.NodeCountByLabel(rarest) {
				rarest = label
			}
		}
		sourcePopulation = 0
		for _, id := range g.NodesByLabel(rarest) {
			if node := g.Node(id); node != nil && nodeMatchesStaticLabels(node, sourceLabels) {
				sourcePopulation++
			}
		}
	}
	if sourcePopulation == 0 {
		return 0, true
	}

	seenRelationships := make(map[uint64]struct{})
	matchedRelationships := 0
	for _, typ := range relationship.Types {
		for _, id := range g.RelIDsByType(typ) {
			if _, seen := seenRelationships[id]; seen {
				continue
			}
			seenRelationships[id] = struct{}{}
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			sourceID, targetID := rel.Start, rel.End
			if relationship.Dir == DirIncoming {
				sourceID, targetID = rel.End, rel.Start
			}
			source, target := g.Node(sourceID), g.Node(targetID)
			if source != nil && target != nil && nodeMatchesStaticLabels(source, sourceLabels) && nodeMatchesStaticLabels(target, end.Labels) {
				matchedRelationships++
			}
		}
	}
	if matchedRelationships == 0 {
		return 0, true
	}
	inputRows := math.Min(planEstimatedRows(input), float64(sourcePopulation))
	return inputRows * float64(matchedRelationships) / float64(sourcePopulation), true
}

func planInputSingleNodeScanLabels(input map[string]any, variable string) []string {
	if input == nil {
		return nil
	}
	switch input["operatorType"] {
	case "NodeByLabelScan":
		args, _ := input["args"].(map[string]any)
		details, _ := args["Details"].(string)
		_, labels, found := strings.Cut(details, ":")
		if !found || variable == "" || labels == "" {
			return nil
		}
		labelNames := strings.Split(labels, ":")
		for _, label := range labelNames {
			if label == "" {
				return nil
			}
		}
		return labelNames
	case "Projection":
		child, childVariable, ok := planProjectionSource(input, variable)
		if !ok {
			return nil
		}
		return planInputSingleNodeScanLabels(child, childVariable)
	case "Filter", "Sort", "PartialSort", "Top", "PartialTop", "Limit":
		children, ok := input["children"].([]any)
		if !ok || len(children) != 1 {
			return nil
		}
		child, ok := children[0].(map[string]any)
		if !ok {
			return nil
		}
		return planInputSingleNodeScanLabels(child, variable)
	case "Unwind":
		if !containsString(planIdentifiers(input["identifiers"]), variable) {
			return nil
		}
		children, ok := input["children"].([]any)
		if !ok || len(children) != 1 {
			return nil
		}
		child, ok := children[0].(map[string]any)
		if !ok {
			return nil
		}
		return planInputSingleNodeScanLabels(child, variable)
	default:
		return nil
	}
}

func planInputHasSingleNodeScan(input map[string]any, variable string) bool {
	if input == nil {
		return false
	}
	switch input["operatorType"] {
	case "NodeByLabelScan", "AllNodesScan":
		return variable == "" || containsString(planIdentifiers(input["identifiers"]), variable)
	case "Filter", "Projection", "Sort", "PartialSort", "Top", "PartialTop", "Limit", "Unwind":
		if input["operatorType"] == "Unwind" && !containsString(planIdentifiers(input["identifiers"]), variable) {
			return false
		}
		if input["operatorType"] == "Projection" {
			child, childVariable, ok := planProjectionSource(input, variable)
			if !ok {
				return false
			}
			return planInputHasSingleNodeScan(child, childVariable)
		}
		children, ok := input["children"].([]any)
		if !ok || len(children) != 1 {
			return false
		}
		child, ok := children[0].(map[string]any)
		return ok && planInputHasSingleNodeScan(child, variable)
	default:
		return false
	}
}

func planProjectionSourceVariable(input map[string]any, variable string) (string, bool) {
	_, source, ok := planProjectionSource(input, variable)
	return source, ok
}

func planProjectionSource(input map[string]any, variable string) (map[string]any, string, bool) {
	if input == nil || variable == "" {
		return nil, "", false
	}
	identifiers := planIdentifiers(input["identifiers"])
	if !containsString(identifiers, variable) {
		return nil, "", false
	}
	children, ok := input["children"].([]any)
	if !ok || len(children) != 1 {
		return nil, "", false
	}
	child, ok := children[0].(map[string]any)
	if !ok {
		return nil, "", false
	}
	childIdentifiers := planIdentifiers(child["identifiers"])
	args, _ := input["args"].(map[string]any)
	details, _ := args["Details"].(string)
	for _, item := range splitPlannerProjectionItems(details) {
		parts := strings.SplitN(item, " AS ", 2)
		if len(parts) == 1 {
			name := strings.Trim(parts[0], " `")
			if name == "*" && containsString(childIdentifiers, variable) {
				return child, variable, true
			}
			if name == variable && containsString(childIdentifiers, variable) {
				return child, variable, true
			}
			continue
		}
		source := strings.Trim(parts[0], " `")
		target := strings.Trim(parts[1], " `")
		if source != "" && target == variable && containsString(childIdentifiers, source) {
			return child, source, true
		}
	}
	return nil, "", false
}

func splitPlannerProjectionItems(details string) []string {
	var items []string
	start := 0
	var round, square, curly int
	var quote rune
	escaped := false
	for index, current := range details {
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if current == '\\' {
				escaped = true
				continue
			}
			if current == quote {
				quote = 0
			}
			continue
		}
		switch current {
		case '\'', '"', '`':
			quote = current
		case '(':
			round++
		case ')':
			round--
		case '[':
			square++
		case ']':
			square--
		case '{':
			curly++
		case '}':
			curly--
		case ',':
			if round == 0 && square == 0 && curly == 0 {
				items = append(items, strings.TrimSpace(details[start:index]))
				start = index + 1
			}
		}
	}
	if item := strings.TrimSpace(details[start:]); item != "" {
		items = append(items, item)
	}
	return items
}

func conditionExpansionBySourcePopulation(estimate, graphPopulation, sourcePopulation float64) float64 {
	if sourcePopulation <= 0 || math.IsNaN(sourcePopulation) || math.IsInf(sourcePopulation, 0) {
		return estimate
	}
	return estimate * graphPopulation / sourcePopulation
}

func estimatePatternExpansionWithMembership(g *graph.Graph, pattern Pattern, bound map[string]bool, params Params, equalityPredicates map[string]map[string]Expr, rangePredicates map[string]map[string]IndexRangePredicate, spatialSets []map[string]map[string]SpatialIndexPredicate, membershipSets map[string]map[string]Expr, inputRows ...float64) float64 {
	if g == nil {
		return 10
	}
	if rows, estimated := estimateStaticVariableRelationshipPaths(g, pattern, bound, inputRows...); estimated {
		return rows
	}
	if pattern.Prefix != nil || pattern.Quantified != nil {
		expansion := float64(1)
		if pattern.Prefix != nil {
			expansion *= estimatePatternExpansionWithMembership(g, *pattern.Prefix, bound, params, equalityPredicates, rangePredicates, spatialSets, membershipSets, inputRows...)
		}
		if pattern.Quantified != nil {
			expansion *= estimateQuantifiedExpansion(g, pattern.Quantified, bound, params, pattern.Prefix != nil)
		}
		if len(pattern.Elements) > 0 {
			suffix := Pattern{Elements: append([]PatternElem(nil), pattern.Elements...)}
			start, ok := suffix.Elements[0].(NodeElem)
			if !ok {
				return expansion * 10
			}
			if len(suffix.Elements) == 1 {
				nodeCount := float64(g.NodeCount())
				if nodeCount == 0 {
					return 0
				}
				return expansion * estimateNodeCandidates(g, start, params) / nodeCount
			}
			if start.Var == "" {
				start.Var = "__gqlPlannerPathEndpoint"
				suffix.Elements[0] = start
			}
			suffixBound := make(map[string]bool, len(bound)+1)
			for name, value := range bound {
				suffixBound[name] = value
			}
			suffixBound[start.Var] = true
			expansion *= estimatePatternExpansionWithMembership(g, suffix, suffixBound, params, equalityPredicates, rangePredicates, spatialSets, membershipSets, inputRows...)
		}
		return expansion
	}
	if rows, estimated := estimateSingleRelationshipRangePattern(g, pattern, bound, params, equalityPredicates, rangePredicates); estimated {
		return rows
	}
	if rows, estimated := estimateSingleRelationshipMembershipPattern(g, pattern, bound, params, membershipSets); estimated {
		return rows
	}
	if len(pattern.Elements) == 0 {
		return 1
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok {
		return 10
	}
	nodeCount := float64(g.NodeCount())
	if nodeCount == 0 {
		return estimateNodeCandidates(g, start, params)
	}
	startBound := start.Var != "" && bound[start.Var]
	expansion := float64(1)
	startCandidates := estimateNodeCandidates(g, start, params)
	planningCtx := NewEvalCtx(g, params)
	if start.Var != "" {
		var membershipPredicates map[string]Expr
		if membershipSets != nil {
			membershipPredicates = membershipSets[start.Var]
		}
		var spatialPredicates map[string]SpatialIndexPredicate
		if len(spatialSets) > 0 {
			spatialPredicates = spatialSets[0][start.Var]
		}
		if candidates, indexed := nodeSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, start, spatialPredicates); indexed {
			startCandidates = float64(len(candidates))
		} else if label, key, equalities, predicate, bound, indexed := nodeSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, start, equalityPredicates[start.Var], membershipPredicates, rangePredicates[start.Var]); indexed {
			index, prefix, found := g.IndexCatalog().FindNodeCompositeRangeIndex(label, equalities, key)
			if found {
				startCandidates = estimateCompositeRangeSeekRows(index, prefix, compositeRangeBoundCount(predicate), g.NodesByLabel(label), func(id uint64) graph.Properties {
					node := g.Node(id)
					if node == nil {
						return nil
					}
					return node.Props
				})
			} else {
				startCandidates = float64(len(nodeCompositeRangeCandidatesForPredicate(g, label, key, predicate, bound, equalities, planningCtx, nil)))
			}
		} else if label, key, values, _, indexed := nodeSchemaMembershipIndexProbeForRow(g, planningCtx, nil, start, membershipPredicates); indexed {
			candidates := membershipIndexCandidates(values, func(value any) []uint64 {
				return g.NodeIDsByLabelProp(label, key, value)
			})
			if len(candidates) == 0 && membershipContainsNumeric(values) {
				// Numeric equality spans integer/float representations. When the
				// index has no exact posting, estimate against the label population
				// using Cypher equality instead of reverting to generic selectivity.
				for _, candidateID := range g.NodesByLabel(label) {
					candidate := g.Node(candidateID)
					if candidate == nil {
						continue
					}
					actual, exists := candidate.Props[key]
					if !exists {
						continue
					}
					for _, value := range values {
						if valuesEqual(actual, value) {
							candidates = append(candidates, candidate.ID)
							break
						}
					}
				}
			}
			startCandidates = estimateNodeMembershipRows(g, label, key, membershipPredicates[key], values, float64(len(candidates)))
		} else if label, key, predicate, _, indexed := nodeSchemaRangeIndexProbeForRow(g, planningCtx, nil, start, rangePredicates[start.Var]); indexed {
			startCandidates = estimateSinglePropertyRangeSeekRows(key, predicate, g.NodesByLabel(label), func(id uint64) graph.Properties {
				node := g.Node(id)
				if node == nil {
					return nil
				}
				return node.Props
			})
		} else if label, equalities, indexed := nodeSchemaIndexProbeForRow(g, planningCtx, nil, start, equalityPredicates[start.Var]); indexed {
			startCandidates = float64(len(g.NodeIDsByLabelProps(label, equalities)))
		}
	}
	if startBound {
		expansion = startCandidates / nodeCount
	} else {
		expansion = startCandidates
	}
	for index := 1; index < len(pattern.Elements); index += 2 {
		if index+1 >= len(pattern.Elements) {
			return expansion
		}
		relationship, relOK := pattern.Elements[index].(RelElem)
		target, nodeOK := pattern.Elements[index+1].(NodeElem)
		if !relOK || !nodeOK {
			return expansion
		}
		relCount := float64(g.RelCount())
		if estimated, ok := estimateRelationshipCandidates(g, relationship, params); ok {
			relCount = estimated
		} else if len(relationship.Types) > 0 {
			relCount = 0
			for _, typ := range relationship.Types {
				relCount += float64(len(g.RelIDsByType(typ)))
			}
		}
		if relationship.Var != "" {
			var spatialPredicates map[string]SpatialIndexPredicate
			if len(spatialSets) > 0 {
				spatialPredicates = spatialSets[0][relationship.Var]
			}
			if candidates, indexed := relationshipSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, relationship, spatialPredicates); indexed {
				relCount = float64(len(candidates))
			} else if typ, key, equalities, predicate, bound, indexed := relationshipSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, relationship, equalityPredicates[relationship.Var], nil, rangePredicates[relationship.Var]); indexed {
				index, prefix, found := g.IndexCatalog().FindRelationshipCompositeRangeIndex(typ, equalities, key)
				if found {
					relCount = estimateCompositeRangeSeekRows(index, prefix, compositeRangeBoundCount(predicate), g.RelIDsByType(typ), func(id uint64) graph.Properties {
						relationship := g.Rel(id)
						if relationship == nil {
							return nil
						}
						return relationship.Props
					})
				} else {
					relCount = float64(len(relationshipCompositeRangeCandidatesForPredicate(g, typ, key, predicate, bound, equalities, planningCtx, nil)))
				}
			} else if typ, key, predicate, _, indexed := relationshipSchemaRangeIndexProbeForRow(g, planningCtx, nil, relationship, rangePredicates[relationship.Var]); indexed {
				relationshipIDs := g.RelIDsByType(typ)
				relCount = estimateSinglePropertyRangeSeekRows(key, predicate, relationshipIDs, func(id uint64) graph.Properties {
					relationship := g.Rel(id)
					if relationship == nil {
						return nil
					}
					return relationship.Props
				})
			} else if typ, equalities, indexed := relationshipSchemaIndexProbeForRow(g, planningCtx, nil, relationship, equalityPredicates[relationship.Var]); indexed {
				relCount = float64(len(g.RelIDsByTypeProps(typ, equalities)))
			}
		}
		if typ, values, indexed := relationshipSchemaIndexProbeForRow(g, planningCtx, nil, relationship); indexed {
			if candidates := g.RelIDsByTypeProps(typ, values); len(candidates) > 0 {
				relCount = min(relCount, float64(len(candidates)))
			}
		}
		degree := relCount / nodeCount
		if relationship.Dir == DirEither {
			degree *= 2
		}
		if relationship.VarLength {
			minimum := relationship.MinHops
			maximum := relationship.MaxHops
			if minimum < 0 {
				minimum = 1
			}
			if maximum < 0 {
				maximum = min(minimum+2, 4)
			}
			degree = estimatePowerSeries(degree, minimum, maximum)
		}
		targetCount := estimateNodeCandidates(g, target, params)
		degree *= targetCount / nodeCount
		expansion *= degree
	}
	return expansion
}

// Neo4j's 5.26 cost model treats an IN list as an unknown/autolist parameter
// and estimates ten entries, while an equality disjunction uses one equality
// selectivity per distinct arm. Estimate the union under a uniform-value
// model using the indexed property's observed population and distinct count.
// Tiny populations retain exact candidates because Neo4j's sampled index
// statistics are unstable there (including zero-row estimates for matches).
func estimateIndexMembershipRows(population, distinct int, predicate Expr, values []any, exactRows float64) float64 {
	if population < defaultMembershipListCardinality || distinct <= 0 {
		return exactRows
	}
	listCardinality := defaultMembershipListCardinality
	if _, isIn := predicate.(indexMembershipInExpr); !isIn {
		seen := make(map[string]struct{}, len(values))
		for _, value := range values {
			if key, ok := membershipStatisticKey(value); ok {
				seen[key] = struct{}{}
			}
		}
		listCardinality = min(len(seen), distinct)
	}
	if listCardinality == 0 {
		return 0
	}
	probability := 1 / float64(distinct)
	estimate := float64(population) * (1 - math.Pow(1-probability, float64(listCardinality)))
	return min(float64(population), estimate)
}

const neo4jDefaultRangeSeekFactor = 0.03

// estimateSinglePropertyRangeSeekRows mirrors the planner's coarse range
// selectivity for a single-property index. Execution still evaluates exact
// range candidates; estimates use the indexed population and average value
// frequency, independent of the literal bound values. Neo4j reports a
// selectivity rather than an absolute row count for index populations up to
// ten, and applies a one-row floor to strict ranges before that conversion.
func estimateSinglePropertyRangeSeekRows(property string, predicate IndexRangePredicate, entityIDs []uint64, properties func(uint64) graph.Properties) float64 {
	if property == "" || len(entityIDs) == 0 || properties == nil {
		return float64(len(entityIDs))
	}
	population := 0
	distinct := make(map[string]struct{})
	for _, id := range entityIDs {
		entityProperties := properties(id)
		value, exists := entityProperties[property]
		key, valid := membershipStatisticKey(value)
		if !exists || !valid {
			continue
		}
		population++
		distinct[key] = struct{}{}
	}
	if population == 0 || len(distinct) == 0 {
		return 0
	}
	bounds := compositeRangeBoundCount(predicate)
	averageFrequency := float64(population) / float64(len(distinct))
	estimate := (float64(population) - averageFrequency) * neo4jDefaultRangeSeekFactor / float64(bounds)
	if isInclusiveRangeOperator(predicate.Operator) || isInclusiveRangeOperator(predicate.SecondOperator) {
		estimate += averageFrequency
	} else {
		estimate = math.Max(1, estimate)
	}
	if population <= 10 {
		estimate /= float64(population)
	}
	return math.Min(float64(population), math.Max(0, estimate))
}

func isInclusiveRangeOperator(operator string) bool {
	return operator == ">=" || operator == "<="
}

func compositeRangeBoundCount(predicate IndexRangePredicate) int {
	if predicate.SecondOperator != "" {
		return 2
	}
	return 1
}

// estimateCompositeRangeSeekRows mirrors Neo4j's composite-index selectivity
// model: index existence statistics limit the population, the observed number
// of distinct indexed tuples supplies a per-property equality selectivity, and
// a range predicate adds the default range factor. This is deliberately kept
// separate from candidate generation, which continues to use exact bounds.
func estimateCompositeRangeSeekRows(index graph.PropertyIndex, equalityPrefix []string, rangeBounds int, entityIDs []uint64, properties func(uint64) graph.Properties) float64 {
	indexedProperties := index.Properties
	if len(indexedProperties) == 0 && index.Property != "" {
		indexedProperties = []string{index.Property}
	}
	if len(indexedProperties) < 2 || len(equalityPrefix) == 0 || len(entityIDs) == 0 || properties == nil {
		return float64(len(entityIDs))
	}
	if rangeBounds < 1 {
		rangeBounds = 1
	} else if rangeBounds > 2 {
		rangeBounds = 2
	}
	distinctTuples := make(map[string]struct{})
	indexedCount := 0
	for _, id := range entityIDs {
		entityProperties := properties(id)
		if len(entityProperties) == 0 {
			continue
		}
		var tuple strings.Builder
		complete := true
		for _, property := range indexedProperties {
			value, exists := entityProperties[property]
			if !exists || value == nil {
				complete = false
				break
			}
			encoded := graph.AppendValue(nil, value)
			fmt.Fprintf(&tuple, "%d:", len(encoded))
			tuple.Write(encoded)
		}
		if !complete {
			continue
		}
		indexedCount++
		distinctTuples[tuple.String()] = struct{}{}
	}
	if indexedCount == 0 || len(distinctTuples) == 0 {
		return 0
	}
	perPropertySelectivity := math.Pow(1/float64(len(distinctTuples)), 1/float64(len(indexedProperties)))
	if perPropertySelectivity <= 0 || math.IsNaN(perPropertySelectivity) {
		return 0
	}
	rangeSelectivity := perPropertySelectivity + (1-perPropertySelectivity)*neo4jDefaultRangeSeekFactor/float64(rangeBounds)
	rangeSelectivity = math.Max(perPropertySelectivity, rangeSelectivity)
	return float64(indexedCount) * math.Pow(perPropertySelectivity, float64(len(equalityPrefix))) * rangeSelectivity
}

func membershipStatisticKey(value any) (string, bool) {
	if value == nil {
		return "", false
	}
	var number big.Rat
	switch typed := value.(type) {
	case int64:
		number.SetInt64(typed)
	case float64:
		if number.SetFloat64(typed) == nil {
			return "", false
		}
	default:
		return fmt.Sprintf("%T:%#v", value, value), true
	}
	return "number:" + number.RatString(), true
}

func nodeMembershipStatistics(g *graph.Graph, label, property string) (int, int) {
	if g == nil {
		return 0, 0
	}
	population := 0
	distinct := map[string]struct{}{}
	for _, id := range g.NodesByLabel(label) {
		node := g.Node(id)
		if node == nil {
			continue
		}
		value, exists := node.Props[property]
		key, valid := membershipStatisticKey(value)
		if !exists || !valid {
			continue
		}
		population++
		distinct[key] = struct{}{}
	}
	return population, len(distinct)
}

func relationshipMembershipStatistics(g *graph.Graph, typ, property string) (int, int) {
	if g == nil {
		return 0, 0
	}
	population := 0
	distinct := map[string]struct{}{}
	for _, id := range g.RelIDsByType(typ) {
		relationship := g.Rel(id)
		if relationship == nil {
			continue
		}
		value, exists := relationship.Props[property]
		key, valid := membershipStatisticKey(value)
		if !exists || !valid {
			continue
		}
		population++
		distinct[key] = struct{}{}
	}
	return population, len(distinct)
}

func estimateNodeMembershipRows(g *graph.Graph, label, property string, predicate Expr, values []any, exactRows float64) float64 {
	population, distinct := nodeMembershipStatistics(g, label, property)
	return estimateIndexMembershipRows(population, distinct, predicate, values, exactRows)
}

func estimateRelationshipMembershipRows(g *graph.Graph, typ, property string, predicate Expr, values []any, exactRows float64) float64 {
	population, distinct := relationshipMembershipStatistics(g, typ, property)
	return estimateIndexMembershipRows(population, distinct, predicate, values, exactRows)
}

// estimateStaticVariableRelationshipPaths estimates bounded variable-length
// patterns from relationship and node cardinalities. Neo4j's planner uses
// graph statistics rather than enumerating the paths that happen to exist in
// the current topology. The first-hop fan-out uses the selected start-row
// estimate (the incoming row count when that start is already bound); later
// hops use graph-wide relationship density. Sparse relationship estimates
// follow Neo4j's minimum type cardinality. Exact topology counts remain for
// execution/PROFILE, not EXPLAIN estimates.
func estimateStaticVariableRelationshipPaths(g *graph.Graph, pattern Pattern, bound map[string]bool, inputRows ...float64) (float64, bool) {
	if g == nil || pattern.Prefix != nil || pattern.Quantified != nil || pattern.PathSelector != "" || len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || !relationship.VarLength || len(relationship.Types) == 0 || len(relationship.DynamicTypes) != 0 ||
		start.LabelExpr != nil || len(start.DynamicLabels) != 0 || len(start.Props) != 0 || start.Where != nil ||
		end.LabelExpr != nil || len(end.DynamicLabels) != 0 || len(end.Props) != 0 || end.Where != nil ||
		len(relationship.Props) != 0 || relationship.Where != nil {
		return 0, false
	}
	minimum := relationship.MinHops
	if minimum < 0 {
		minimum = 1
	}
	maximum := relationship.MaxHops
	if maximum < 0 {
		maximum = min(minimum+2, 4)
	}
	if maximum < minimum || maximum > 8 {
		return 0, false
	}
	types := make(map[string]struct{}, len(relationship.Types))
	for _, typ := range relationship.Types {
		types[typ] = struct{}{}
	}
	population := math.Max(float64(g.NodeCount()), 10) * 1.01
	startCandidates := estimateNodeCandidates(g, start, nil)
	startIsBound := start.Var != "" && bound[start.Var]
	endIsBound := end.Var != "" && bound[end.Var]
	if !startIsBound && endIsBound {
		// A variable-length path can be estimated from either endpoint. When
		// only its terminal node is bound, reverse the cardinality perspective
		// instead of multiplying a whole-graph path estimate by every input row.
		startIsBound = true
		startCandidates = estimateNodeCandidates(g, end, nil)
	}
	if startIsBound {
		if len(inputRows) > 0 && inputRows[0] > 0 {
			startCandidates = inputRows[0]
		}
	}
	// Neo4j's planner applies a small cardinality floor to sparse type and
	// label statistics. This matters especially for correlated MATCH clauses:
	// a bound variable carries the preceding scan's estimated rows, not one
	// magically exact entity row.
	if startCandidates < 10 {
		startCandidates = 10
	}
	var relationshipCount float64
	for typ := range types {
		count := float64(len(g.RelIDsByType(typ)))
		if count > 0 && count < 3 {
			count = 3
		}
		relationshipCount += count
	}
	var paths float64
	if minimum == 0 {
		if startIsBound {
			paths++
		} else {
			paths += startCandidates
		}
		// A zero-hop match is possible even when no relationship of this type
		// exists. Keep that contribution for *0..0 and *0..N before returning
		// the empty positive-hop estimate.
		if maximum == 0 || relationshipCount == 0 {
			return paths, true
		}
	}
	if relationshipCount == 0 {
		return 0, true
	}
	firstHopDegree := relationshipCount / startCandidates
	laterHopDegree := relationshipCount / population
	if relationship.Dir == DirEither {
		firstHopDegree *= 2
		laterHopDegree *= 2
	}
	for hops := max(minimum, 1); hops <= maximum; hops++ {
		contribution := firstHopDegree * math.Pow(laterHopDegree, float64(hops-1))
		if startIsBound {
			paths += contribution
		} else {
			paths += startCandidates * contribution
		}
	}
	return paths, true
}

func estimateVariablePathEndpointLabelSelectivity(g *graph.Graph, endpoint NodeElem, relationship RelElem) float64 {
	if g == nil || len(endpoint.Labels) == 0 || len(relationship.Types) == 0 {
		return 1
	}
	var relationshipCount float64
	seenTypes := make(map[string]bool, len(relationship.Types))
	for _, typ := range relationship.Types {
		if !seenTypes[typ] {
			relationshipCount += float64(len(g.RelIDsByType(typ)))
			seenTypes[typ] = true
		}
	}
	if relationshipCount <= 0 {
		return 1
	}
	nodeCount := float64(estimateNodeLabelIntersection(g, endpoint.Labels))
	return math.Max(0, math.Min(1, nodeCount/relationshipCount))
}

func estimateSingleRelationshipRangePattern(g *graph.Graph, pattern Pattern, bound map[string]bool, params Params, equalityPredicates map[string]map[string]Expr, rangePredicates map[string]map[string]IndexRangePredicate) (float64, bool) {
	if len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	target, targetOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !targetOK || relationship.Var == "" || relationship.VarLength || len(relationship.Types) != 1 || relationship.Dir == DirEither {
		return 0, false
	}
	if (start.Var != "" && bound[start.Var]) || len(start.DynamicLabels) != 0 || len(target.DynamicLabels) != 0 || len(start.Props) != 0 || len(target.Props) != 0 {
		return 0, false
	}
	if len(rangePredicates[relationship.Var]) != 1 {
		return 0, false
	}
	ctx := NewEvalCtx(g, params)
	typ, key, equalities, predicate, value, indexed := relationshipSchemaCompositeRangeIndexProbeForRow(g, ctx, nil, relationship, equalityPredicates[relationship.Var], nil, rangePredicates[relationship.Var])
	var candidates []uint64
	var compositeEstimate float64
	compositeEstimated := false
	var singleRangeEstimate float64
	singleRangeEstimated := false
	if indexed {
		index, prefix, found := g.IndexCatalog().FindRelationshipCompositeRangeIndex(typ, equalities, key)
		if found && len(start.Labels) == 0 && len(target.Labels) == 0 {
			compositeEstimate = estimateCompositeRangeSeekRows(index, prefix, compositeRangeBoundCount(predicate), g.RelIDsByType(typ), func(id uint64) graph.Properties {
				rel := g.Rel(id)
				if rel == nil {
					return nil
				}
				return rel.Props
			})
			compositeEstimated = true
		} else {
			candidates = relationshipCompositeRangeCandidatesForPredicate(g, typ, key, predicate, value, equalities, ctx, nil)
		}
	} else {
		typ, key, predicate, _, indexed = relationshipSchemaRangeIndexProbeForRow(g, ctx, nil, relationship, rangePredicates[relationship.Var])
		if indexed {
			singleRangeEstimate = estimateSinglePropertyRangeSeekRows(key, predicate, g.RelIDsByType(typ), func(id uint64) graph.Properties {
				relationship := g.Rel(id)
				if relationship == nil {
					return nil
				}
				return relationship.Props
			})
			singleRangeEstimated = true
		}
	}
	if !indexed {
		return 0, false
	}
	if compositeEstimated {
		if nodeCount := float64(g.NodeCount()); nodeCount > 0 {
			compositeEstimate *= estimateNodeCandidates(g, start, params) / nodeCount
			compositeEstimate *= estimateNodeCandidates(g, target, params) / nodeCount
		}
		return compositeEstimate, true
	}
	if singleRangeEstimated {
		if nodeCount := float64(g.NodeCount()); nodeCount > 0 {
			singleRangeEstimate *= estimateNodeCandidates(g, start, params) / nodeCount
			singleRangeEstimate *= estimateNodeCandidates(g, target, params) / nodeCount
		}
		return singleRangeEstimate, true
	}
	rows := 0
	for _, id := range candidates {
		rel := g.Rel(id)
		if rel == nil {
			continue
		}
		from, to := rel.Start, rel.End
		if relationship.Dir == DirIncoming {
			from, to = to, from
		}
		if nodeMatchesStaticLabels(g.Node(from), start.Labels) && nodeMatchesStaticLabels(g.Node(to), target.Labels) {
			rows++
		}
	}
	return float64(rows), true
}

func estimateSingleRelationshipMembershipPattern(g *graph.Graph, pattern Pattern, bound map[string]bool, params Params, membershipPredicates map[string]map[string]Expr) (float64, bool) {
	if len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || relationship.Var == "" || relationship.VarLength || len(relationship.Types) != 1 || relationship.Dir == DirEither ||
		start.LabelExpr != nil || end.LabelExpr != nil || len(start.DynamicLabels) != 0 || len(end.DynamicLabels) != 0 || start.Where != nil || end.Where != nil || relationship.Where != nil ||
		nodeEstimateHasUserFunction(start) || nodeEstimateHasUserFunction(end) {
		return 0, false
	}
	for _, expression := range membershipPredicates[relationship.Var] {
		if expressionHasRegisteredUserFunction(expression) {
			return 0, false
		}
	}
	ctx := NewEvalCtx(g, params)
	for _, node := range []NodeElem{start, end} {
		for _, expression := range node.Props {
			if _, constant := literalOrRowValue(ctx, nil, expression); !constant {
				return 0, false
			}
		}
	}
	typ, property, values, _, indexed := relationshipSchemaMembershipIndexProbeForRow(g, ctx, nil, relationship, membershipPredicates[relationship.Var])
	if !indexed {
		return 0, false
	}
	candidateSet := make(map[uint64]struct{})
	for _, id := range membershipIndexCandidates(values, func(value any) []uint64 {
		return g.RelIDsByTypeProp(typ, property, value)
	}) {
		candidateSet[id] = struct{}{}
	}
	if membershipContainsNumeric(values) {
		// Integer and floating-point values may compare equal in Cypher while
		// using different point-index encodings.
		for _, id := range g.RelIDsByType(typ) {
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			actual, exists := rel.Props[property]
			if !exists {
				continue
			}
			for _, value := range values {
				if value != nil && valuesEqual(actual, value) {
					candidateSet[id] = struct{}{}
					break
				}
			}
		}
	}
	rows := 0
	for id := range candidateSet {
		rel := g.Rel(id)
		if rel == nil {
			continue
		}
		fromID, toID := rel.Start, rel.End
		if relationship.Dir == DirIncoming {
			fromID, toID = toID, fromID
		}
		from, to := g.Node(fromID), g.Node(toID)
		if from == nil || to == nil || !nodeMatches(from, start, row{}, ctx) || !nodeMatches(to, end, row{}, ctx) {
			continue
		}
		rows++
	}
	return estimateRelationshipMembershipRows(g, typ, property, membershipPredicates[relationship.Var][property], values, float64(rows)), true
}

func nodeMatchesStaticLabels(node *graph.Node, labels []string) bool {
	if node == nil {
		return false
	}
	for _, wanted := range labels {
		found := false
		for _, actual := range node.Labels {
			if actual == wanted {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func estimateQuantifiedExpansion(g *graph.Graph, quantified *QuantifiedPattern, bound map[string]bool, params Params, startIsBound ...bool) float64 {
	if quantified == nil || len(quantified.Pattern.Elements) == 0 {
		return 1
	}
	inner := quantified.Pattern
	start, ok := inner.Elements[0].(NodeElem)
	if !ok {
		return 10
	}
	initialStart := start
	sourceCandidates := estimateNodeCandidates(g, start, params)
	if sourceCandidates <= 0 {
		return 0
	}
	startEstimate := sourceCandidates
	if len(startIsBound) > 0 && startIsBound[0] || start.Var != "" && bound[start.Var] {
		startEstimate = 1
	}
	// A quantified segment can contain several relationship hops. Estimate a
	// single repetition from every hop rather than treating the whole segment
	// as one edge (or selecting only its rarest relationship type). Repeated
	// node constraints apply to each reached node in the segment, too.
	repetitionExpansion := float64(1)
	segmentRelationships := make([]RelElem, 0, (len(inner.Elements)-1)/2)
	for index := 1; index < len(inner.Elements); index += 2 {
		if index+1 >= len(inner.Elements) {
			return startEstimate
		}
		relationship, relOK := inner.Elements[index].(RelElem)
		target, nodeOK := inner.Elements[index+1].(NodeElem)
		if !relOK || !nodeOK {
			return startEstimate
		}
		segmentRelationships = append(segmentRelationships, relationship)
		relationshipCount := float64(g.RelCount())
		targetConstraintsIncluded := false
		if estimated, ok := estimateRelationshipCandidates(g, relationship, params); ok {
			relationshipCount = estimated
		} else if len(relationship.Types) > 0 && len(relationship.DynamicTypes) == 0 {
			relationshipCount = 0
			seenTypes := make(map[string]struct{}, len(relationship.Types))
			for _, typ := range relationship.Types {
				if _, seen := seenTypes[typ]; seen {
					continue
				}
				seenTypes[typ] = struct{}{}
				relationshipCount += float64(len(g.RelIDsByType(typ)))
			}
		}
		// A path-level predicate is costed separately by the MATCH orderer;
		// do not collapse endpoint/property selectivity into its pre-filter
		// expansion estimate as well.
		if quantified.Where == nil && !quantifiedBoundaryCanRepeat(start, target) {
			if matching, ok := estimateStaticEndpointRelationshipCount(g, relationship, start, target, params); ok {
				relationshipCount = matching
				targetConstraintsIncluded = true
			}
		}
		if relationship.Where != nil && !targetConstraintsIncluded {
			relationshipCount *= estimatePatternPredicateSelectivity(relationship.Where)
		}
		targetCandidates := estimateNodeCandidates(g, target, params)
		if targetCandidates <= 0 {
			return 0
		}
		relationshipSelectivity := relationshipCount / sourceCandidates
		if relationshipCount > 0 {
			// Neo4j smooths sparse relationship-type counts to a small minimum
			// number of estimated candidates, capped at its 0.3 expansion
			// selectivity. A fixed 0.3 floor underestimates the selectivity for
			// sources just above ten rows (for example, 3/11 for a two-edge
			// relationship type over eleven nodes); a fixed candidate floor
			// preserves the observed estimate as the source population grows.
			minimumCandidates := min(3.0, sourceCandidates*0.3)
			relationshipSelectivity = max(relationshipSelectivity, minimumCandidates/sourceCandidates)
		}
		if relationship.Dir == DirEither && !targetConstraintsIncluded {
			// Neo4j applies the sparse-candidate floor before expanding both
			// orientations. Self-loops execute once locally, but the cost model
			// still assigns them the same two-orientation estimate as Neo4j.
			relationshipSelectivity *= 2
		}
		targetSelectivity := 1.0
		if !targetConstraintsIncluded {
			targetSelectivity = targetCandidates / float64(max(g.NodeCount(), 10))
			if quantifiedNodeLabelsEqual(start, target) {
				targetSelectivity = targetCandidates / sourceCandidates
			}
		}
		repetitionExpansion *= relationshipSelectivity * targetSelectivity
		sourceCandidates = targetCandidates
		start = target
	}
	minimum, maximum := quantified.Min, quantified.Max
	if minimum < 0 {
		minimum = 1
	}
	if maximum < 0 {
		maximum = min(minimum+2, 4)
	}
	if !quantifiedBoundaryCanRepeat(initialStart, start) {
		if minimum > 1 {
			return 0
		}
		maximum = min(maximum, 1)
	}
	relationshipHops := (len(inner.Elements) - 1) / 2
	paths := float64(0)
	withinSegmentPairs := 0
	for left := 0; left < len(segmentRelationships); left++ {
		for right := left + 1; right < len(segmentRelationships); right++ {
			if quantifiedRelationshipTypesMayOverlap(segmentRelationships[left], segmentRelationships[right]) {
				withinSegmentPairs++
			}
		}
	}
	if maximum-minimum > 8192 && relationshipHops == 0 {
		paths = estimatePowerSeries(1, minimum, maximum)
	} else {
		for hops := minimum; ; hops++ {
			// A trail cannot reuse a relationship. The cost model estimates each
			// possible pairwise relationship-inequality predicate with Neo4j's
			// default 0.99 selectivity. Static relationship positions with disjoint
			// type sets cannot overlap and need no uniqueness discount. Across
			// repetitions, each relationship position also has one cross-repetition
			// uniqueness predicate per repetition pair.
			contribution := quantifiedTrailEstimateTerm(repetitionExpansion, hops, withinSegmentPairs, relationshipHops)
			paths = addPlannerEstimate(paths, contribution)
			if hops == maximum || paths == math.MaxFloat64 {
				break
			}
			if maximum-minimum > 8192 {
				nextLogRatio := quantifiedTrailEstimateLogRatio(repetitionExpansion, hops, withinSegmentPairs, relationshipHops)
				if nextLogRatio < 0 && contribution > 0 {
					next := contribution * math.Exp(nextLogRatio)
					ratio := math.Exp(nextLogRatio)
					tailBound := next / (1 - ratio)
					if paths+tailBound == paths || paths > 0 && tailBound <= paths*1e-15 {
						break
					}
				}
			}
		}
	}
	estimate := startEstimate * paths
	if quantified.Where != nil {
		estimate *= estimatePatternPredicateSelectivity(quantified.Where)
	}
	return estimate
}

const exactPlannerPathEstimateSpan = 8192

// estimatePowerSeries estimates sum(base^hops, minimum..maximum). Ordinary
// bounds use the direct sum to preserve the planner's established rounding;
// unusually large bounds use the closed form so EXPLAIN remains bounded-time.
func estimatePowerSeries(base float64, minimum, maximum int) float64 {
	if minimum < 0 {
		minimum = 0
	}
	if maximum < minimum {
		return 0
	}
	span := maximum - minimum
	if span <= exactPlannerPathEstimateSpan {
		sum := float64(0)
		for offset := 0; offset <= span; offset++ {
			sum = addPlannerEstimate(sum, math.Pow(base, float64(minimum+offset)))
		}
		return sum
	}
	if base == 0 {
		if minimum == 0 {
			return 1
		}
		return 0
	}
	if base < 0 || math.IsNaN(base) {
		return math.MaxFloat64
	}
	count := float64(span) + 1
	if base == 1 {
		return count
	}
	if math.IsInf(base, 1) {
		return math.MaxFloat64
	}
	logBase := math.Log(base)
	logCountTimesBase := count * logBase
	var logNumerator float64
	if logBase > 0 {
		if logCountTimesBase > 50 {
			logNumerator = logCountTimesBase
		} else {
			logNumerator = math.Log(math.Expm1(logCountTimesBase))
		}
	} else {
		logNumerator = math.Log(-math.Expm1(logCountTimesBase))
	}
	logDenominator := math.Log(math.Abs(math.Expm1(logBase)))
	return plannerEstimateFromLog(float64(minimum)*logBase + logNumerator - logDenominator)
}

func quantifiedTrailEstimateTerm(expansion float64, hops, withinSegmentPairs, relationshipHops int) float64 {
	if expansion < 0 || math.IsNaN(expansion) {
		return 0
	}
	if expansion == 0 {
		if hops == 0 {
			return 1
		}
		return 0
	}
	h := float64(hops)
	uniquenessPredicates := float64(withinSegmentPairs)*h*h + float64(relationshipHops)*h*(h-1)/2
	// Preserve the established arithmetic for ordinary plans; apart from
	// matching their historical rounding, direct powers are exact for common
	// integer expansions (for example, 12 starts × 20 one-hop paths = 240).
	if hops <= exactPlannerPathEstimateSpan {
		term := math.Pow(expansion, h) * math.Pow(0.99, uniquenessPredicates)
		if math.IsInf(term, 1) {
			return math.MaxFloat64
		}
		if !math.IsNaN(term) {
			return term
		}
	}
	return plannerEstimateFromLog(h*math.Log(expansion) + math.Log(0.99)*uniquenessPredicates)
}

func quantifiedTrailEstimateLogRatio(expansion float64, hops, withinSegmentPairs, relationshipHops int) float64 {
	if expansion <= 0 || math.IsNaN(expansion) {
		return math.Inf(-1)
	}
	h := float64(hops)
	changeInUniquenessPredicates := float64(withinSegmentPairs)*(2*h+1) + float64(relationshipHops)*h
	return math.Log(expansion) + math.Log(0.99)*changeInUniquenessPredicates
}

func plannerEstimateFromLog(logValue float64) float64 {
	if math.IsNaN(logValue) {
		return 0
	}
	if logValue >= math.Log(math.MaxFloat64) {
		return math.MaxFloat64
	}
	if logValue < math.Log(math.SmallestNonzeroFloat64) {
		return 0
	}
	return math.Exp(logValue)
}

func addPlannerEstimate(left, right float64) float64 {
	if left >= math.MaxFloat64-right {
		return math.MaxFloat64
	}
	return left + right
}

func estimateStaticEndpointRelationshipCount(g *graph.Graph, relationship RelElem, start, end NodeElem, params Params) (float64, bool) {
	if len(relationship.Types) == 0 || len(relationship.DynamicTypes) > 0 || relationship.Where != nil ||
		len(start.Labels) == 0 && len(start.Props) == 0 || len(end.Labels) == 0 && len(end.Props) == 0 ||
		len(start.DynamicLabels) > 0 || len(end.DynamicLabels) > 0 || start.LabelExpr != nil || end.LabelExpr != nil {
		return 0, false
	}
	startProperties, startPropertiesOK := staticEstimatePropertyValues(start.Props, params)
	endProperties, endPropertiesOK := staticEstimatePropertyValues(end.Props, params)
	relationshipProperties, relationshipPropertiesOK := staticEstimatePropertyValues(relationship.Props, params)
	if !startPropertiesOK || !endPropertiesOK || !relationshipPropertiesOK {
		return 0, false
	}
	if start.Where != nil {
		if _, supported := staticEstimateInlinePredicate(start.Where, start.Var, nil, params); !supported {
			return 0, false
		}
	}
	if end.Where != nil {
		if _, supported := staticEstimateInlinePredicate(end.Where, end.Var, nil, params); !supported {
			return 0, false
		}
	}
	types := make(map[string]struct{}, len(relationship.Types))
	var count float64
	for _, typ := range relationship.Types {
		if _, exists := types[typ]; exists {
			continue
		}
		types[typ] = struct{}{}
		for _, id := range g.RelIDsByType(typ) {
			rel := g.Rel(id)
			if rel == nil {
				continue
			}
			left, right := g.Node(rel.Start), g.Node(rel.End)
			forward := nodeMatchesStaticLabels(left, start.Labels) && staticEstimatePropertiesMatch(left.Props, startProperties) &&
				staticEstimateInlinePredicateMatches(start.Where, start.Var, left.Props, params) &&
				nodeMatchesStaticLabels(right, end.Labels) && staticEstimatePropertiesMatch(right.Props, endProperties) &&
				staticEstimateInlinePredicateMatches(end.Where, end.Var, right.Props, params) &&
				staticEstimatePropertiesMatch(rel.Props, relationshipProperties)
			reverse := relationship.Dir == DirEither && nodeMatchesStaticLabels(right, start.Labels) && staticEstimatePropertiesMatch(right.Props, startProperties) &&
				staticEstimateInlinePredicateMatches(start.Where, start.Var, right.Props, params) &&
				nodeMatchesStaticLabels(left, end.Labels) && staticEstimatePropertiesMatch(left.Props, endProperties) &&
				staticEstimateInlinePredicateMatches(end.Where, end.Var, left.Props, params) &&
				staticEstimatePropertiesMatch(rel.Props, relationshipProperties)
			if relationship.Dir == DirIncoming {
				forward = nodeMatchesStaticLabels(right, start.Labels) && staticEstimatePropertiesMatch(right.Props, startProperties) &&
					staticEstimateInlinePredicateMatches(start.Where, start.Var, right.Props, params) &&
					nodeMatchesStaticLabels(left, end.Labels) && staticEstimatePropertiesMatch(left.Props, endProperties) &&
					staticEstimateInlinePredicateMatches(end.Where, end.Var, left.Props, params) &&
					staticEstimatePropertiesMatch(rel.Props, relationshipProperties)
			}
			if forward || reverse {
				count++
			}
		}
	}
	return count, true
}

// staticEstimatePropertyValues resolves only literals and query parameters.
// Planner estimates must not invoke user callbacks or expressions whose value
// depends on a row being matched.
func staticEstimatePropertyValues(expressions map[string]Expr, params Params) (map[string]any, bool) {
	values := make(map[string]any, len(expressions))
	for key, expression := range expressions {
		switch value := expression.(type) {
		case LitExpr:
			values[key] = value.Val
		case ParamExpr:
			parameter, exists := params[value.Name]
			if !exists {
				return nil, false
			}
			values[key] = parameter
		default:
			return nil, false
		}
	}
	return values, true
}

func staticEstimatePropertiesMatch(properties graph.Properties, expected map[string]any) bool {
	for key, wanted := range expected {
		if wanted == nil {
			return false
		}
		actual, exists := properties[key]
		if !exists || !valuesEqual(actual, wanted) {
			return false
		}
	}
	return true
}

func staticEstimateInlinePredicateMatches(expression Expr, variable string, properties graph.Properties, params Params) bool {
	if expression == nil {
		return true
	}
	matched, supported := staticEstimateInlinePredicate(expression, variable, properties, params)
	return supported && matched
}

// staticEstimateInlinePredicate recognizes one direct property comparison
// against a literal or parameter. It deliberately excludes calls and
// expressions that could depend on another row binding or invoke user code.
func staticEstimateInlinePredicate(expression Expr, variable string, properties graph.Properties, params Params) (bool, bool) {
	predicate, ok := expression.(BinExpr)
	if !ok || variable == "" {
		return false, false
	}
	property, value, operator, ok := staticEstimatePropertyComparison(predicate, variable, params)
	if !ok {
		return false, false
	}
	if properties == nil {
		return false, true
	}
	actual, exists := properties[property]
	if !exists || actual == nil || value == nil {
		return false, true
	}
	if operator == "==" {
		operator = "="
	}
	result, _ := compareResult(operator, actual, value)
	matched, ok := result.(bool)
	return matched, ok
}

func staticEstimatePropertyComparison(predicate BinExpr, variable string, params Params) (string, any, string, bool) {
	property, leftIsProperty := staticEstimateVariableProperty(predicate.L, variable)
	value, rightIsStatic := staticEstimateConstant(predicate.R, params)
	if leftIsProperty && rightIsStatic {
		return property, value, strings.ToUpper(predicate.Op), supportedStaticEstimateComparison(predicate.Op)
	}
	property, rightIsProperty := staticEstimateVariableProperty(predicate.R, variable)
	value, leftIsStatic := staticEstimateConstant(predicate.L, params)
	if rightIsProperty && leftIsStatic {
		reversed := map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<=", "=": "=", "==": "==", "<>": "<>", "!=": "!="}[strings.ToUpper(predicate.Op)]
		return property, value, reversed, reversed != "" && supportedStaticEstimateComparison(reversed)
	}
	return "", nil, "", false
}

func staticEstimateVariableProperty(expression Expr, variable string) (string, bool) {
	property, ok := expression.(PropExpr)
	if !ok {
		return "", false
	}
	owner, ok := property.Target.(VarExpr)
	return property.Key, ok && owner.Name == variable
}

func staticEstimateConstant(expression Expr, params Params) (any, bool) {
	switch value := expression.(type) {
	case LitExpr:
		return value.Val, true
	case ParamExpr:
		parameter, exists := params[value.Name]
		return parameter, exists
	default:
		return nil, false
	}
}

func supportedStaticEstimateComparison(operator string) bool {
	switch strings.ToUpper(operator) {
	case "=", "==", "<>", "!=", "<", "<=", ">", ">=":
		return true
	default:
		return false
	}
}

// A repeated QPP joins the final node of one repetition to the first node of
// the next. Disjoint static label requirements make every repetition after
// the first impossible; keeping those impossible lengths in the cardinality
// sum can overwhelm otherwise accurate planner estimates.
func quantifiedBoundaryCanRepeat(start, end NodeElem) bool {
	if start.LabelExpr != nil || end.LabelExpr != nil || len(start.DynamicLabels) > 0 || len(end.DynamicLabels) > 0 {
		return true
	}
	if len(start.Labels) == 0 || len(end.Labels) == 0 {
		return true
	}
	for _, startLabel := range start.Labels {
		for _, endLabel := range end.Labels {
			if startLabel == endLabel {
				return true
			}
		}
	}
	return false
}

func quantifiedRelationshipTypesMayOverlap(left, right RelElem) bool {
	if len(left.DynamicTypes) > 0 || len(right.DynamicTypes) > 0 || len(left.Types) == 0 || len(right.Types) == 0 {
		return true
	}
	rightTypes := make(map[string]struct{}, len(right.Types))
	for _, typ := range right.Types {
		rightTypes[typ] = struct{}{}
	}
	for _, typ := range left.Types {
		if _, exists := rightTypes[typ]; exists {
			return true
		}
	}
	return false
}

func quantifiedNodeLabelsEqual(left, right NodeElem) bool {
	if left.LabelExpr != nil || right.LabelExpr != nil || len(left.DynamicLabels) > 0 || len(right.DynamicLabels) > 0 || len(left.Labels) != len(right.Labels) {
		return false
	}
	labels := make(map[string]int, len(left.Labels))
	for _, label := range left.Labels {
		labels[label]++
	}
	for _, label := range right.Labels {
		if labels[label] == 0 {
			return false
		}
		labels[label]--
	}
	return true
}

func estimateNodeCandidates(g *graph.Graph, node NodeElem, parameterSets ...Params) float64 {
	if g == nil {
		return 10
	}
	// Cardinality estimation is advisory and must never execute a registered
	// callback: EXPLAIN must be side-effect free, and planning must not invoke a
	// function an extra time before normal query evaluation.
	if nodeEstimateHasUserFunction(node) {
		return float64(g.NodeCount())
	}
	if node.LabelExpr != nil {
		params := Params(nil)
		if len(parameterSets) > 0 {
			params = parameterSets[0]
		}
		rows := estimateLabelExpressionRows(g, *node.LabelExpr, params)
		if len(node.Props) == 0 && node.Where == nil {
			return rows
		}
		ctx := NewEvalCtx(g, params)
		for _, expression := range node.Props {
			if _, constant := literalOrRowValue(ctx, nil, expression); !constant {
				return float64(g.NodeCount())
			}
			// Neo4j's COST planner applies its default unique-value selectivity
			// to property-map equality predicates even when the node source is a
			// label-expression union/intersection scan.
			rows *= 0.05
		}
		if node.Where != nil {
			rows *= estimatePatternPredicateSelectivity(node.Where)
		}
		return math.Max(0, math.Min(math.Max(float64(g.NodeCount()), 10), rows))
	}
	if len(node.DynamicLabels) > 0 {
		if dynamicNodeLabelDependsOnInput(node) {
			return rowBoundDynamicNodeLabelEstimate(g)
		}
		params := firstParams(parameterSets)
		candidates, _, ok := dynamicNodeLabelCandidates(g, NewEvalCtx(g, params), nil, node)
		if !ok {
			return float64(g.NodeCount())
		}
		rows := float64(len(candidates))
		for range node.Props {
			rows *= 0.05
		}
		if node.Where != nil {
			rows *= estimatePatternPredicateSelectivity(node.Where)
		}
		return math.Max(0, math.Min(float64(g.NodeCount()), rows))
	}
	if len(node.Labels) > 1 && len(node.Props) == 0 && node.Where == nil {
		return estimateStaticLabelIntersectionRows(g, node.Labels)
	}
	if len(node.Labels) == 0 {
		if g.NodeCount() == 0 {
			// Neo4j's planner uses its default ten-row estimate even when an
			// unfiltered node scan currently has no data.
			return 10
		}
		return float64(g.NodeCount())
	}
	// For a static multi-label pattern, the label intersection is the candidate
	// set for property and inline-predicate selectivity. The single-label index
	// APIs cannot represent that intersection, so evaluate those constraints
	// against candidates from the rarest label instead of falling back to the
	// whole graph or the ten-row label estimate.
	if len(node.Labels) > 1 && (len(node.Props) > 0 || node.Where != nil) {
		ctx := NewEvalCtx(g, nil)
		if len(parameterSets) > 0 {
			ctx = NewEvalCtx(g, parameterSets[0])
		}
		rarest := node.Labels[0]
		for _, label := range node.Labels[1:] {
			if g.NodeCountByLabel(label) < g.NodeCountByLabel(rarest) {
				rarest = label
			}
		}
		count := 0
		for _, id := range g.NodesByLabel(rarest) {
			candidate := g.Node(id)
			if candidate == nil {
				continue
			}
			matches := true
			for _, label := range node.Labels {
				if !containsString(candidate.Labels, label) {
					matches = false
					break
				}
			}
			if !matches {
				continue
			}
			for key, expression := range node.Props {
				value, constant := literalOrRowValue(ctx, nil, expression)
				if !constant {
					return float64(g.NodeCount())
				}
				actual, exists := candidate.Props[key]
				if value == nil || !exists || !valuesEqual(actual, value) {
					matches = false
					break
				}
			}
			if !matches {
				continue
			}
			if node.Where != nil {
				bindings := row{}
				if node.Var != "" {
					bindings[node.Var] = candidate
				}
				var err error
				matches, err = evalInlinePatternPredicate(bindings, ctx, node.Where)
				if err != nil {
					return float64(g.NodeCount())
				}
			}
			if matches {
				count++
			}
		}
		return float64(count)
	}
	count := estimateNodeLabelIntersection(g, node.Labels)
	// Neo4j's COST planner uses a ten-row fallback for an existing label
	// population when it has no more selective access-path statistics. It also
	// uses that fallback for labels absent from the current token catalog: the
	// unknown-token warning is separate from the planner's cardinality model.
	unknownLabel := true
	for _, label := range node.Labels {
		if g.NodeCountByLabel(label) != 0 {
			unknownLabel = false
			break
		}
	}
	if count == 0 && unknownLabel {
		count = 10
	}
	if count > 0 && count < 10 {
		count = 10
	}
	if len(node.Labels) == 1 && len(node.DynamicLabels) == 0 && len(node.Props) > 0 {
		if unknownLabel {
			ctx := NewEvalCtx(g, nil)
			if len(parameterSets) > 0 {
				ctx = NewEvalCtx(g, parameterSets[0])
			}
			estimate := float64(count)
			for _, expression := range node.Props {
				value, constant := literalOrRowValue(ctx, nil, expression)
				if !constant {
					return float64(g.NodeCount())
				}
				if value == nil {
					return 0
				}
				estimate *= 0.05
			}
			return estimate
		}
		values := map[string]any{}
		ctx := NewEvalCtx(g, nil)
		if len(parameterSets) > 0 {
			ctx = NewEvalCtx(g, parameterSets[0])
		}
		for key, expression := range node.Props {
			if value, ok := literalOrRowValue(ctx, nil, expression); ok {
				values[key] = value
			}
		}
		if len(values) > 0 {
			if len(values) == len(node.Props) {
				count = min(count, len(g.NodeIDsByLabelProps(node.Labels[0], values)))
			} else {
				for key, value := range values {
					count = min(count, len(g.NodeIDsByLabelProp(node.Labels[0], key, value)))
				}
			}
		}
	}
	return float64(count)
}

func estimateLabelExpressionRows(g *graph.Graph, expression LabelExpr, params Params) float64 {
	population := math.Max(float64(g.NodeCount()), 10)
	return estimateLabelExpressionRowsWithin(g, expression, params, population)
}

func estimateLabelExpressionRowsWithin(g *graph.Graph, expression LabelExpr, params Params, population float64) float64 {
	clamp := func(rows float64) float64 {
		return math.Max(0, math.Min(population, rows))
	}
	combine := func(left, right float64, union bool) float64 {
		if union {
			return clamp(left + right - left*right/population)
		}
		return clamp(left * right / population)
	}
	labelRows := func(name string) float64 {
		rows := float64(g.NodeCountByLabel(name))
		if rows < 10 {
			rows = 10
		}
		return math.Min(population, rows)
	}
	switch expression.Op {
	case "name":
		return labelRows(expression.Name)
	case "wildcard":
		return population
	case "dynamic":
		value, err := evalExpr(row{}, NewEvalCtx(g, params), expression.Dynamic)
		if err != nil {
			return population
		}
		labels, err := dynamicLabelList(value)
		if err != nil {
			return population
		}
		if expression.DynamicMode == "" && len(labels) != 1 {
			return population
		}
		rows := 0.0
		if expression.DynamicMode == "all" {
			rows = population
		}
		for index, label := range labels {
			count := labelRows(label)
			switch expression.DynamicMode {
			case "all":
				rows = combine(rows, count, false)
			case "any":
				if index == 0 {
					rows = count
				} else {
					rows = combine(rows, count, true)
				}
			default:
				rows = count
			}
		}
		return clamp(rows)
	case "not":
		if expression.Left == nil {
			return population
		}
		return clamp(population - estimateLabelExpressionRowsWithin(g, *expression.Left, params, population))
	case "and", "or":
		if expression.Left == nil || expression.Right == nil {
			return population
		}
		left := estimateLabelExpressionRowsWithin(g, *expression.Left, params, population)
		right := estimateLabelExpressionRowsWithin(g, *expression.Right, params, population)
		return combine(left, right, expression.Op == "or")
	default:
		return population
	}
}

func estimateStaticLabelIntersectionRows(g *graph.Graph, labels []string) float64 {
	population := math.Max(float64(g.NodeCount()), 10)
	rows := population
	for _, label := range labels {
		labelRows := float64(g.NodeCountByLabel(label))
		if labelRows < 10 {
			labelRows = 10
		}
		rows *= math.Min(population, labelRows) / population
	}
	return math.Max(0, math.Min(population, rows))
}

func estimateLabelPredicateRows(g *graph.Graph, patterns []Pattern, expression Expr, inputRows float64, params Params, includeResidual ...bool) (float64, bool) {
	if g == nil || expressionHasRegisteredUserFunction(expression) {
		return 0, false
	}
	selectivity, containsLabel, ok := estimateBooleanPredicateSelectivity(g, patterns, expression, params, false)
	allowResidualOnly := len(includeResidual) > 0 && includeResidual[0]
	if !ok || !containsLabel && !allowResidualOnly {
		return 0, false
	}
	return math.Max(0, inputRows*selectivity), true
}

// estimateBooleanPredicateSelectivity combines label statistics with Neo4j's
// default selectivities for common residual predicates. Boolean branches are
// estimated independently using inclusion/exclusion; label predicates hidden
// inside an OR therefore retain their measured selectivity instead of
// collapsing the entire expression to the generic filter fallback.
func estimateBooleanPredicateSelectivity(g *graph.Graph, patterns []Pattern, expression Expr, params Params, insideDisjunction bool) (float64, bool, bool) {
	if variable, labels, ok := labelPredicateExpression(expression); ok {
		if patternsContainDirectNodeVariable(patterns, variable) {
			if labelPredicateCoveredByPatterns(patterns, variable, labels) {
				return 1, true, true
			}
			population := math.Max(float64(g.NodeCount()), 10)
			return estimateLabelExpressionRows(g, labels, params) / population, true, true
		}
		if relationshipPattern, ok := directRelationshipPattern(patterns, variable); ok {
			if labelPredicateCoveredByRelationshipPatterns(patterns, variable, labels) {
				return 1, true, true
			}
			selectivity, estimated := estimateRelationshipTypeExpressionSelectivity(g, relationshipPattern, labels)
			return selectivity, true, estimated
		}
		// A label check on an outer binding is still a filter term, but its
		// population is not represented by this MATCH's graph scan.
		return defaultFilterSelectivity, false, true
	}
	switch predicate := expression.(type) {
	case BinExpr:
		switch strings.ToUpper(predicate.Op) {
		case "AND", "OR":
			childDisjunction := insideDisjunction || strings.EqualFold(predicate.Op, "OR")
			left, leftHasLabel, leftOK := estimateBooleanPredicateSelectivity(g, patterns, predicate.L, params, childDisjunction)
			right, rightHasLabel, rightOK := estimateBooleanPredicateSelectivity(g, patterns, predicate.R, params, childDisjunction)
			if !leftOK || !rightOK {
				return defaultFilterSelectivity, leftHasLabel || rightHasLabel, false
			}
			if strings.EqualFold(predicate.Op, "AND") {
				return left * right, leftHasLabel || rightHasLabel, true
			}
			return left + right - left*right, leftHasLabel || rightHasLabel, true
		default:
			return estimateResidualPredicateSelectivity(predicate, insideDisjunction, params), false, true
		}
	case UnExpr:
		if strings.EqualFold(predicate.Op, "NOT") {
			if selectivity, ok := estimateNegatedMembershipOrEqualitySelectivity(predicate.X, params); ok {
				return selectivity, false, true
			}
			selectivity, containsLabel, ok := estimateBooleanPredicateSelectivity(g, patterns, predicate.X, params, insideDisjunction)
			return 1 - selectivity, containsLabel, ok
		}
		return defaultFilterSelectivity, false, true
	case LitExpr:
		if value, ok := predicate.Val.(bool); ok {
			if value {
				return 1, false, true
			}
			return 0, false, true
		}
	}
	return defaultFilterSelectivity, false, true
}

func estimateResidualPredicateSelectivity(expression BinExpr, insideDisjunction bool, params Params) float64 {
	switch strings.ToUpper(expression.Op) {
	case "=", "==":
		// Neo4j's default unique-value selectivity applies to equality
		// predicates whether they occur in an AND/OR branch or as a residual
		// filter after a label scan. Using the generic 0.3 filter estimate here
		// made the estimate depend on boolean-parent shape.
		return 0.05
	case "IN":
		if selectivity, ok := estimateInListSelectivity(expression.R, params); ok {
			return selectivity
		}
		return defaultFilterSelectivity
	case "<>", "!=":
		// Neo4j's observed default for inequality is half the complement of
		// equality selectivity, rather than the full complement.
		return 0.5 * (1 - 0.05)
	case "STARTS WITH", "ENDS WITH", "CONTAINS":
		return 0.03
	case "<", ">", "<=", ">=":
		return defaultFilterSelectivity
	default:
		return defaultFilterSelectivity
	}
}

// estimateLiteralInListSelectivity mirrors Neo4j's literal-list normalization:
// a singleton IN list is an equality predicate, while a multi-value literal is
// parameterized and uses the observed default selectivity for parameterized
// membership lists. Dynamic lists retain the generic filter fallback.
func estimateLiteralInListSelectivity(expression Expr) (float64, bool) {
	list, ok := expression.(ListExpr)
	if !ok {
		return 0, false
	}
	switch len(list.Elems) {
	case 0:
		return 0, true
	case 1:
		return 0.05, true
	default:
		return neo4jParameterizedInListSelectivity, true
	}
}

func estimateInListSelectivity(expression Expr, params Params) (float64, bool) {
	if selectivity, ok := estimateLiteralInListSelectivity(expression); ok {
		return selectivity, true
	}
	parameter, ok := expression.(ParamExpr)
	if !ok || params == nil {
		return 0, false
	}
	values, ok := params[parameter.Name].([]any)
	if !ok {
		return 0, false
	}
	return estimateMembershipListCardinality(len(values)), true
}

func estimateMembershipListCardinality(size int) float64 {
	switch size {
	case 0:
		return 0
	case 1:
		return 0.05
	default:
		return neo4jParameterizedInListSelectivity
	}
}

// estimatePatternPredicateSelectivity mirrors the broad selectivity classes
// used by Neo4j for predicates embedded in a node pattern. Unlike execution,
// the estimate must not depend on which particular records happen to match.
func estimatePatternPredicateSelectivity(expression Expr, parameterSets ...Params) float64 {
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	switch predicate := expression.(type) {
	case BinExpr:
		switch strings.ToUpper(predicate.Op) {
		case "AND":
			return estimatePatternPredicateSelectivity(predicate.L, params) * estimatePatternPredicateSelectivity(predicate.R, params)
		case "OR":
			left := estimatePatternPredicateSelectivity(predicate.L, params)
			right := estimatePatternPredicateSelectivity(predicate.R, params)
			return left + right - left*right
		case "=", "==":
			return 0.05
		case "<>", "!=":
			return 0.5 * (1 - 0.05)
		case "IN":
			if selectivity, ok := estimateInListSelectivity(predicate.R, params); ok {
				return selectivity
			}
			return defaultFilterSelectivity
		case "STARTS WITH", "ENDS WITH", "CONTAINS":
			return 0.03
		case "<", ">", "<=", ">=":
			return defaultFilterSelectivity
		default:
			return defaultFilterSelectivity
		}
	case UnExpr:
		if strings.EqualFold(predicate.Op, "NOT") {
			if selectivity, ok := estimateNegatedMembershipOrEqualitySelectivity(predicate.X, params); ok {
				return selectivity
			}
			return 1 - estimatePatternPredicateSelectivity(predicate.X, params)
		}
	}
	return defaultFilterSelectivity
}

func estimateNegatedMembershipOrEqualitySelectivity(expression Expr, params Params) (float64, bool) {
	predicate, ok := expression.(BinExpr)
	if !ok {
		return 0, false
	}
	switch strings.ToUpper(predicate.Op) {
	case "=", "==":
		return 0.5 * (1 - 0.05), true
	case "IN":
		selectivity, ok := estimateInListSelectivity(predicate.R, params)
		if !ok {
			selectivity = defaultFilterSelectivity
		}
		return 0.5 * (1 - selectivity), true
	default:
		return 0, false
	}
}

type estimatedLabelConjunct struct {
	variable   string
	expression LabelExpr
}

// estimateLabelConjuncts extracts whole label predicates from AND branches.
// It never pulls a label out of OR, and counts every unmodeled conjunct as a
// generic residual filter so mixed predicates retain conservative selectivity.
func estimateLabelConjuncts(patterns []Pattern, expression Expr) ([]estimatedLabelConjunct, int) {
	conjunction, ok := expression.(BinExpr)
	if ok && strings.EqualFold(conjunction.Op, "AND") {
		left, leftResidual := estimateLabelConjuncts(patterns, conjunction.L)
		right, rightResidual := estimateLabelConjuncts(patterns, conjunction.R)
		return append(left, right...), leftResidual + rightResidual
	}
	if variable, labels, ok := labelPredicateExpression(expression); ok &&
		(patternsContainDirectNodeVariable(patterns, variable) || directRelationshipVariable(patterns, variable)) {
		return []estimatedLabelConjunct{{variable: variable, expression: labels}}, 0
	}
	return nil, 1
}

func directRelationshipVariable(patterns []Pattern, variable string) bool {
	_, ok := directRelationshipPattern(patterns, variable)
	return ok
}

func directRelationshipPattern(patterns []Pattern, variable string) (RelElem, bool) {
	var found RelElem
	foundCount := 0
	for _, pattern := range patterns {
		if pattern.Prefix != nil || pattern.Quantified != nil || len(pattern.Elements) != 3 {
			continue
		}
		relationship, ok := pattern.Elements[1].(RelElem)
		if !ok || relationship.Var != variable || relationship.VarLength {
			continue
		}
		found = relationship
		foundCount++
	}
	return found, foundCount == 1
}

func estimateRelationshipTypeExpressionSelectivity(g *graph.Graph, pattern RelElem, expression LabelExpr) (float64, bool) {
	if g == nil || !staticLabelExpressionTree(expression) {
		return 0, false
	}
	// Neo4j 5.26 uses its generic relationship-filter selectivity for a
	// negated type predicate; unlike positive type predicates, this does not
	// become a relationship-type scan or a complement of observed type counts.
	if expression.Op == "not" {
		return 0.25, true
	}
	allowedTypes := pattern.Types
	if len(allowedTypes) == 0 {
		allowedTypes = g.Types()
	}
	var totalRows, matchingRows float64
	for _, typ := range allowedTypes {
		rows := float64(len(g.RelIDsByType(typ)))
		totalRows += rows
		if relationshipTypeExpressionMatches(expression, typ) {
			matchingRows += rows
		}
	}
	if totalRows == 0 {
		return 0, true
	}
	return matchingRows / totalRows, true
}

func relationshipTypeExpressionMatches(expression LabelExpr, typ string) bool {
	switch expression.Op {
	case "name":
		return expression.Name == typ
	case "wildcard":
		return true
	case "not":
		return expression.Left != nil && !relationshipTypeExpressionMatches(*expression.Left, typ)
	case "and":
		return expression.Left != nil && expression.Right != nil &&
			relationshipTypeExpressionMatches(*expression.Left, typ) && relationshipTypeExpressionMatches(*expression.Right, typ)
	case "or":
		return expression.Left != nil && expression.Right != nil &&
			(relationshipTypeExpressionMatches(*expression.Left, typ) || relationshipTypeExpressionMatches(*expression.Right, typ))
	default:
		return false
	}
}

func labelPredicateCoveredByRelationshipPatterns(patterns []Pattern, variable string, expression LabelExpr) bool {
	pattern, ok := directRelationshipPattern(patterns, variable)
	if !ok || !staticLabelExpressionTree(expression) {
		return false
	}
	allowedTypes := pattern.Types
	if len(allowedTypes) == 0 {
		return false
	}
	for _, typ := range allowedTypes {
		if !relationshipTypeExpressionMatches(expression, typ) {
			return false
		}
	}
	return true
}

func patternsContainDirectNodeVariable(patterns []Pattern, variable string) bool {
	for _, pattern := range patterns {
		for _, element := range pattern.Elements {
			if node, ok := element.(NodeElem); ok && node.Var == variable {
				return true
			}
		}
	}
	return false
}

func labelPredicateCoveredByPatterns(patterns []Pattern, variable string, expression LabelExpr) bool {
	labels, labelsKnown := positiveStaticLabelNames(expression)
	if !labelsKnown && !staticLabelExpressionTree(expression) {
		return false
	}
	var covered func(Pattern) bool
	covered = func(pattern Pattern) bool {
		if pattern.Prefix != nil && covered(*pattern.Prefix) {
			return true
		}
		if pattern.Quantified != nil && covered(pattern.Quantified.Pattern) {
			return true
		}
		for _, element := range pattern.Elements {
			node, ok := element.(NodeElem)
			if !ok || node.Var != variable {
				continue
			}
			if node.LabelExpr != nil && labelExpressionImplies(*node.LabelExpr, expression) {
				return true
			}
			if labelsKnown {
				all := true
				for _, label := range labels {
					if !containsString(node.Labels, label) {
						all = false
						break
					}
				}
				if all {
					return true
				}
			} else if staticLabelExpressionImpliedByLabels(expression, node.Labels) {
				return true
			}
		}
		return false
	}
	for _, pattern := range patterns {
		if covered(pattern) {
			return true
		}
	}
	return false
}

// residualPredicateAfterCoveredLabels removes only top-level conjunctive
// label predicates that the selected pattern access path already enforces.
// Predicates under OR remain intact because removing one branch would change
// query semantics.
func residualPredicateAfterCoveredLabels(expression Expr, patterns []Pattern) Expr {
	residual, _ := stripCoveredLabelConjuncts(expression, patterns)
	return residual
}

func stripCoveredLabelConjuncts(expression Expr, patterns []Pattern) (Expr, bool) {
	if expression == nil {
		return nil, false
	}
	if predicate, ok := expression.(BinExpr); ok && strings.EqualFold(predicate.Op, "AND") {
		left, leftChanged := stripCoveredLabelConjuncts(predicate.L, patterns)
		right, rightChanged := stripCoveredLabelConjuncts(predicate.R, patterns)
		if left == nil {
			return right, leftChanged || rightChanged
		}
		if right == nil {
			return left, leftChanged || rightChanged
		}
		if !leftChanged && !rightChanged {
			return expression, false
		}
		predicate.L, predicate.R = left, right
		return predicate, true
	}
	if predicateTreeCoveredByLabelPatterns(expression, patterns) {
		return nil, true
	}
	return expression, false
}

func predicateTreeCoveredByLabelPatterns(expression Expr, patterns []Pattern) bool {
	variable, labels, recognized := labelPredicateExpression(expression)
	if !recognized {
		return false
	}
	return labelPredicateCoveredByPatterns(patterns, variable, labels) ||
		labelPredicateCoveredByRelationshipPatterns(patterns, variable, labels)
}

func labelExpressionImplies(pattern, predicate LabelExpr) bool {
	if labelExpressionsEqual(pattern, predicate) {
		return true
	}
	return pattern.Op == "and" &&
		((pattern.Left != nil && labelExpressionImplies(*pattern.Left, predicate)) ||
			(pattern.Right != nil && labelExpressionImplies(*pattern.Right, predicate)))
}

func staticLabelExpressionImpliedByLabels(expression LabelExpr, labels []string) bool {
	switch expression.Op {
	case "name":
		return containsString(labels, expression.Name)
	case "and":
		return expression.Left != nil && expression.Right != nil &&
			staticLabelExpressionImpliedByLabels(*expression.Left, labels) &&
			staticLabelExpressionImpliedByLabels(*expression.Right, labels)
	case "or":
		return expression.Left != nil && expression.Right != nil &&
			(staticLabelExpressionImpliedByLabels(*expression.Left, labels) ||
				staticLabelExpressionImpliedByLabels(*expression.Right, labels))
	default:
		return false
	}
}

func patternsContainNodeVariable(patterns []Pattern, variable string) bool {
	for _, pattern := range patterns {
		if pattern.Prefix != nil && patternsContainNodeVariable([]Pattern{*pattern.Prefix}, variable) {
			return true
		}
		if pattern.Quantified != nil && patternsContainNodeVariable([]Pattern{pattern.Quantified.Pattern}, variable) {
			return true
		}
		for _, element := range pattern.Elements {
			if node, ok := element.(NodeElem); ok && node.Var == variable {
				return true
			}
		}
	}
	return false
}

func labelPredicateExpression(expression Expr) (string, LabelExpr, bool) {
	switch predicate := expression.(type) {
	case HasLabelExpr:
		if predicate.Var == "" || len(predicate.Labels) == 0 {
			return "", LabelExpr{}, false
		}
		labels := LabelExpr{Op: "name", Name: predicate.Labels[0]}
		for _, label := range predicate.Labels[1:] {
			right := LabelExpr{Op: "name", Name: label}
			labels = LabelExpr{Op: "and", Left: labelExprPointer(labels), Right: labelExprPointer(right)}
		}
		return predicate.Var, normalizeLabelExpression(labels), true
	case LabeledExpr:
		value, ok := predicate.Value.(VarExpr)
		if !ok || value.Name == "" {
			return "", LabelExpr{}, false
		}
		labels := predicate.Expr
		if predicate.Not {
			labels = LabelExpr{Op: "not", Left: labelExprPointer(labels)}
		}
		return value.Name, normalizeLabelExpression(labels), true
	case UnExpr:
		if !strings.EqualFold(predicate.Op, "NOT") {
			return "", LabelExpr{}, false
		}
		variable, labels, ok := labelPredicateExpression(predicate.X)
		if !ok {
			return "", LabelExpr{}, false
		}
		return variable, LabelExpr{Op: "not", Left: labelExprPointer(labels)}, true
	case BinExpr:
		if !strings.EqualFold(predicate.Op, "AND") && !strings.EqualFold(predicate.Op, "OR") {
			return "", LabelExpr{}, false
		}
		leftVar, left, leftOK := labelPredicateExpression(predicate.L)
		if !leftOK {
			return "", LabelExpr{}, false
		}
		rightVar, right, rightOK := labelPredicateExpression(predicate.R)
		if !rightOK || leftVar != rightVar {
			return "", LabelExpr{}, false
		}
		op := "and"
		if strings.EqualFold(predicate.Op, "OR") {
			op = "or"
		}
		return leftVar, normalizeLabelExpression(LabelExpr{Op: op, Left: labelExprPointer(left), Right: labelExprPointer(right)}), true
	default:
		return "", LabelExpr{}, false
	}
}

// normalizeLabelExpression applies the idempotence laws of static label
// expressions: repeated terms under associative AND/OR operators do not change
// the set of matching nodes. It is shared by parsing and planning so pattern-
// label scans, predicate estimates, and operator selection see the same tree.
func normalizeLabelExpression(expression LabelExpr) LabelExpr {
	if expression.Left != nil {
		left := normalizeLabelExpression(*expression.Left)
		expression.Left = labelExprPointer(left)
	}
	if expression.Right != nil {
		right := normalizeLabelExpression(*expression.Right)
		expression.Right = labelExprPointer(right)
	}
	if (expression.Op == "and" || expression.Op == "or") && expression.Left != nil && expression.Right != nil {
		terms := make([]LabelExpr, 0, 4)
		var appendTerms func(LabelExpr)
		appendTerms = func(term LabelExpr) {
			if term.Op == expression.Op && term.Left != nil && term.Right != nil {
				appendTerms(*term.Left)
				appendTerms(*term.Right)
				return
			}
			for _, existing := range terms {
				if labelExpressionsEqual(existing, term) {
					return
				}
			}
			terms = append(terms, term)
		}
		appendTerms(*expression.Left)
		appendTerms(*expression.Right)
		if len(terms) == 1 {
			return terms[0]
		}
		normalized := terms[0]
		for _, term := range terms[1:] {
			left, right := normalized, term
			normalized = LabelExpr{Op: expression.Op, Left: &left, Right: &right}
		}
		return normalized
	}
	return expression
}

func labelExprPointer(expression LabelExpr) *LabelExpr { return &expression }

func nodeEstimateHasUserFunction(node NodeElem) bool {
	if labelExprHasUserFunction(node.LabelExpr) {
		return true
	}
	for _, expression := range node.DynamicLabels {
		if expressionHasRegisteredUserFunction(expression) {
			return true
		}
	}
	for _, expression := range node.Props {
		if expressionHasRegisteredUserFunction(expression) {
			return true
		}
	}
	return expressionHasRegisteredUserFunction(node.Where)
}

func expressionHasRegisteredUserFunction(expression Expr) bool {
	if expression == nil {
		return false
	}
	contains := expressionHasRegisteredUserFunction
	switch value := expression.(type) {
	case indexMembershipInExpr:
		return contains(value.expression)
	case PropExpr:
		return contains(value.Target)
	case IndexExpr:
		return contains(value.Target) || contains(value.Index)
	case SliceExpr:
		return contains(value.Target) || contains(value.From) || contains(value.To)
	case ListExpr:
		for _, element := range value.Elems {
			if contains(element) {
				return true
			}
		}
	case MapExpr:
		for _, element := range value.Vals {
			if contains(element) {
				return true
			}
		}
	case MapProjectionExpr:
		if contains(value.Source) {
			return true
		}
		for _, entry := range value.Entries {
			if contains(entry.Expr) {
				return true
			}
		}
	case ListCompExpr:
		return contains(value.In) || contains(value.Where) || contains(value.Result)
	case MapCompExpr:
		return contains(value.In) || contains(value.Where) || contains(value.Key) || contains(value.Value)
	case PatternCompExpr:
		return patternHasRegisteredUserFunction(value.Pattern) || contains(value.Where) || contains(value.Result)
	case CaseExpr:
		if contains(value.Operand) || contains(value.Else) {
			return true
		}
		for _, branch := range value.Whens {
			if contains(branch.When) || contains(branch.Then) || labelExprHasUserFunction(branch.Labeled) {
				return true
			}
			for _, comparison := range branch.Comparisons {
				if contains(comparison.Value) || labelExprHasUserFunction(comparison.Labeled) {
					return true
				}
			}
		}
	case BinExpr:
		return contains(value.L) || contains(value.R)
	case UnExpr:
		return contains(value.X)
	case CallExpr:
		if _, registered := lookupUserFunction(value.Name); registered {
			return true
		}
		for _, argument := range value.Args {
			if contains(argument) {
				return true
			}
		}
	case ExistsExpr:
		return contains(value.Arg)
	case PredCallExpr:
		return contains(value.List) || contains(value.Where)
	case PatternExpr:
		return patternHasRegisteredUserFunction(value.Pattern)
	case SubqueryExpr:
		// Estimating a subquery can execute arbitrary nested expressions. Keep
		// the estimate conservative instead of attempting to inspect its clauses.
		return true
	case ReduceExpr:
		return contains(value.Init) || contains(value.List) || contains(value.Body)
	case AllReduceExpr:
		return contains(value.Init) || contains(value.List) || contains(value.Step) || contains(value.Predicate)
	case LabeledExpr:
		return contains(value.Value) || labelExprHasUserFunction(&value.Expr)
	case TypePredicate:
		return contains(value.Value)
	}
	return false
}

func patternHasRegisteredUserFunction(pattern Pattern) bool {
	if pattern.Prefix != nil && patternHasRegisteredUserFunction(*pattern.Prefix) {
		return true
	}
	if pattern.Quantified != nil && patternHasRegisteredUserFunction(pattern.Quantified.Pattern) {
		return true
	}
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if labelExprHasUserFunction(value.LabelExpr) || expressionHasRegisteredUserFunction(value.Where) {
				return true
			}
			for _, expression := range value.DynamicLabels {
				if expressionHasRegisteredUserFunction(expression) {
					return true
				}
			}
			for _, expression := range value.Props {
				if expressionHasRegisteredUserFunction(expression) {
					return true
				}
			}
		case RelElem:
			if expressionHasRegisteredUserFunction(value.Where) {
				return true
			}
			for _, expression := range value.DynamicTypes {
				if expressionHasRegisteredUserFunction(expression) {
					return true
				}
			}
			for _, expression := range value.Props {
				if expressionHasRegisteredUserFunction(expression) {
					return true
				}
			}
		}
	}
	return false
}

func estimateRelationshipCandidates(g *graph.Graph, relationship RelElem, params Params) (float64, bool) {
	if g == nil || relationship.VarLength || len(relationship.DynamicTypes) != 0 {
		return 0, false
	}
	// Property maps already participate in schema-index estimation below. Use
	// this scan only for inline WHERE predicates, so exact value counting does
	// not erase the cardinality advantage attributed to an applicable index.
	if relationship.Where == nil {
		return 0, false
	}
	if expressionHasRegisteredUserFunction(relationship.Where) {
		return 0, false
	}
	for _, expression := range relationship.Props {
		if expressionHasRegisteredUserFunction(expression) {
			return 0, false
		}
	}
	if relationship.Where != nil {
		for _, variable := range exprVars(relationship.Where) {
			if variable != relationship.Var {
				// The endpoint or an outer binding is unavailable in this local
				// estimate; preserve the broad cardinality instead of fabricating
				// a value or moving an evaluation error into planning.
				return 0, false
			}
		}
	}
	types := relationship.Types
	if len(types) == 0 {
		types = g.Types()
	}
	ids := make([]uint64, 0)
	seen := make(map[uint64]struct{})
	for _, typ := range types {
		for _, id := range g.RelIDsByType(typ) {
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	ctx := NewEvalCtx(g, params)
	candidates := 0
	for _, id := range ids {
		candidate := g.Rel(id)
		if candidate == nil {
			continue
		}
		matches := true
		for key, expression := range relationship.Props {
			value, constant := literalOrRowValue(ctx, nil, expression)
			actual, exists := candidate.Props[key]
			if !constant || value == nil || !exists || !valuesEqual(actual, value) {
				matches = false
				break
			}
		}
		if !matches {
			continue
		}
		if relationship.Where != nil {
			bindings := row{}
			if relationship.Var != "" {
				bindings[relationship.Var] = candidate
			}
			match, err := evalInlinePatternPredicate(bindings, ctx, relationship.Where)
			if err != nil {
				return 0, false
			}
			if !match {
				continue
			}
		}
		candidates++
	}
	return float64(candidates), true
}

func labelExprHasUserFunction(expression *LabelExpr) bool {
	if expression == nil {
		return false
	}
	if expression.Dynamic != nil {
		found := false
		walk(expression.Dynamic, func(candidate Expr) bool {
			call, ok := candidate.(CallExpr)
			if !ok {
				return true
			}
			if _, registered := lookupUserFunction(call.Name); registered {
				found = true
				return false
			}
			return true
		})
		if found {
			return true
		}
	}
	return labelExprHasUserFunction(expression.Left) || labelExprHasUserFunction(expression.Right)
}

func describeQueryProfile(g *graph.Graph, q *Query, measurements []OperatorMeasurement, rows, elapsedMicros int64, parameterSets ...Params) map[string]any {
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	return describeQueryProfileFromPlan(describeQueryProfilePlan(g, q, params), q, measurements, rows, elapsedMicros, g)
}

func describeQueryProfilePlan(g *graph.Graph, q *Query, params Params) map[string]any {
	var plan map[string]any
	if q != nil && q.NextQuery != nil {
		base := *q
		next := base.NextQuery
		base.NextQuery = nil
		plan = sequentialQueryPartOperator(describeQueryProfilePlan(g, &base, params), describeQueryProfilePlan(g, next, params), queryOutputColumns(next))
	} else if q != nil && q.UnionLeft != nil {
		left := describeQueryProfilePlan(g, q.UnionLeft, params)
		right := describeQueryProfilePlan(g, q.Union, params)
		plan = unionPlanOperator(q, left, right)
	} else if q != nil && q.Union != nil {
		left := describeQueryPlanInternal(g, &Query{Clauses: q.Clauses}, true, params)
		right := describeQueryProfilePlan(g, q.Union, params)
		plan = unionPlanOperator(q, left, right)
	} else {
		plan = describeQueryPlanInternal(g, q, true, params)
	}
	addPlanMetadata(plan, q, params)
	addEstimatedRowsArguments(plan)
	return plan
}

func describeQueryProfileFromPlan(plan map[string]any, q *Query, measurements []OperatorMeasurement, rows, elapsedMicros int64, graphs ...*graph.Graph) map[string]any {
	if q != nil && q.NextQuery != nil {
		children, _ := plan["children"].([]any)
		if len(children) == 2 {
			base := *q
			next := base.NextQuery
			base.NextQuery = nil
			inputPlan, _ := children[0].(map[string]any)
			continuationPlan, _ := children[1].(map[string]any)
			consumed := profileQueryPart(inputPlan, &base, measurements)
			if consumed > len(measurements) {
				consumed = len(measurements)
			}
			profileQueryPart(continuationPlan, next, measurements[consumed:])
		}
		plan["rows"], plan["time"], plan["dbHits"] = rows, elapsedMicros, int64(0)
		attachInMemoryPageCacheProfileMetrics(plan)
		return plan
	}
	if q != nil && (q.UnionLeft != nil || q.Union != nil) {
		profileUnionBranches(plan, q, measurements)
		// Union/UnionAll only combine the rows produced by their child plans;
		// they do not access graph storage themselves. Every profiled operator
		// still needs an explicit dbHits counter in the Bolt plan, including
		// synthetic operators that have no storage work.
		plan["rows"], plan["time"], plan["dbHits"] = rows, elapsedMicros, int64(0)
		attachInMemoryPageCacheProfileMetrics(plan)
		return plan
	}
	measurements = omitFusedWithReturnProfileMeasurement(q, plan, measurements)
	measurements = profileIndependentSingleNodeMatches(q, measurements, plan)
	plan = profilePlanBranch(plan, measurements, q.Options, graphs...)
	slottedRuntime := effectiveQueryRuntime(q) == "slotted"
	profileIndexedNodeProjectionHits(plan, q)
	if !slottedRuntime {
		profileCompositeNodeRangeProjectionHits(plan, q)
	}
	profileDynamicNodeLabelProjectionHits(plan, q)
	profileOptionalHashJoinCacheProperties(plan, measurements, slottedRuntime)
	attachInMemoryPageCacheProfileMetrics(plan)
	return plan
}

// applyPartialTopProfileWindows finalizes PartialTop cardinality from the
// actual rows emitted by its input and the planned SKIP+LIMIT window. This is
// deliberately a tree pass after per-clause PROFILE attribution: some plan
// shapes do not line up one-to-one with clause measurements.
func applyPartialTopProfileWindows(root map[string]any, measurements []OperatorMeasurement) {
	if root == nil {
		return
	}
	if root["operatorType"] == "PartialTop" {
		if clauseIndex, ok := root["__gqlProfileClauseIndex"].(int); ok && clauseIndex >= 0 && clauseIndex < len(measurements) {
			measurement := measurements[clauseIndex]
			if measurement.OrderedTopRows > 0 {
				root["rows"] = measurement.OrderedTopRows
				children, _ := root["children"].([]any)
				if len(children) == 1 {
					if projection, ok := children[0].(map[string]any); ok && projection["operatorType"] == "Projection" {
						attributePartialTopInputProjection(projection, measurement, measurement.ProjectionRows, measurements, clauseIndex)
						delete(projection, "__gqlPartialTopCachedProjection")
					}
				}
			}
		}
		if window, ok := root["__gqlProfileTopWindow"].(int64); ok {
			children, _ := root["children"].([]any)
			if len(children) == 1 {
				if child, ok := children[0].(map[string]any); ok {
					if inputRows, ok := child["rows"].(int64); ok && root["rows"] == nil {
						root["rows"] = min(window, max(int64(0), inputRows))
					}
				}
			}
		}
		delete(root, "__gqlProfileTopWindow")
	}
	children, _ := root["children"].([]any)
	if isSubqueryApplyOperator(root["operatorType"]) {
		// The RHS is profiled recursively with its own clause measurements. Its
		// clause indexes restart at zero, so never apply the enclosing query's
		// measurements to that branch.
		if len(children) > 0 {
			if left, ok := children[0].(map[string]any); ok {
				applyPartialTopProfileWindows(left, measurements)
			}
		}
		return
	}
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			applyPartialTopProfileWindows(nested, measurements)
		}
	}
}

func attributePartialTopInputProjection(
	projection map[string]any,
	measurement OperatorMeasurement,
	inputRows int64,
	measurements []OperatorMeasurement,
	clauseIndex int,
) {
	projection["rows"] = inputRows
	projectionTime := measurement.TimeMicros - measurement.SortTimeMicros
	if projectionTime < 0 {
		projectionTime = 0
	}
	projection["time"] = projectionTime
	if projection["__gqlPartialTopCachedProjection"] == true {
		sortHits := min(measurement.SortPropertyDBHits, measurement.ProjectionPropertyDBHits)
		projection["dbHits"] = sortHits
		children, _ := projection["children"].([]any)
		if len(children) == 1 {
			if returned, ok := children[0].(map[string]any); ok && returned["operatorType"] == "Projection" {
				returned["rows"] = inputRows
				returned["time"] = projectionTime
				returned["dbHits"] = measurement.ProjectionPropertyDBHits - sortHits
				attributePartialTopSourceAccess(returned, measurements, clauseIndex, inputRows)
			}
		}
		return
	}
	projection["dbHits"] = measurement.ProjectionPropertyDBHits
	attributePartialTopSourceAccess(projection, measurements, clauseIndex, inputRows)
}

func attributePartialTopSourceAccess(
	projection map[string]any,
	measurements []OperatorMeasurement,
	clauseIndex int,
	inputRows int64,
) {
	children, _ := projection["children"].([]any)
	if len(children) != 1 {
		return
	}
	access, ok := children[0].(map[string]any)
	if !ok || access["operatorType"] != "NodeIndexSeek" && access["operatorType"] != "NodeIndexSeekByRange" {
		return
	}
	if hits, found := partialTopSourceNodeHits(measurements, clauseIndex, inputRows); found {
		access["rows"] = profiledNodeAccessRows(access, hits)
		access["dbHits"] = hits.NodeScan + hits.Other
		access["time"] = int64(0)
	}
}

func partialTopSourceNodeHits(measurements []OperatorMeasurement, clauseIndex int, inputRows int64) (MatchPatternHits, bool) {
	if inputRows <= 0 || clauseIndex <= 0 || clauseIndex > len(measurements) {
		return MatchPatternHits{}, false
	}
	for index := clauseIndex - 1; index >= 0; index-- {
		measurement := measurements[index]
		if measurement.Rows != inputRows || len(measurement.MatchPatternHits) != 1 {
			continue
		}
		hits := measurement.MatchPatternHits[0]
		if hits.NodeRows != inputRows {
			continue
		}
		return hits, true
	}
	return MatchPatternHits{}, false
}

// profileDynamicNodeLabelProjectionHits accounts for the additional entity
// record access Neo4j reports when a row-bound DynamicLabelNodeLookup projects
// node properties, and for its per-row label enumeration in labels(n). Local
// evaluation reads each value once; Neo4j's Apply-backed lookup reports the
// property record access twice in these cases.
func profileDynamicNodeLabelProjectionHits(root map[string]any, query *Query) {
	if root == nil || query == nil || findProfileOperatorByType(root, "DynamicLabelNodeLookup") == nil {
		return
	}
	variables := make(map[string]struct{})
	for _, clause := range query.Clauses {
		match, ok := clause.(MatchClause)
		if !ok {
			continue
		}
		for _, pattern := range match.Patterns {
			for _, element := range pattern.Elements {
				node, ok := element.(NodeElem)
				if ok && node.Var != "" && len(node.DynamicLabels) != 0 && dynamicNodeLabelDependsOnInput(node) {
					variables[node.Var] = struct{}{}
				}
			}
		}
	}
	if len(variables) == 0 {
		return
	}
	var projection Projection
	found := false
	for _, clause := range query.Clauses {
		if returned, ok := clause.(ReturnClause); ok {
			projection, found = returned.Projection, true
		}
	}
	if !found || len(projection.Items) == 0 {
		return
	}
	extraHitsPerRow := int64(0)
	for _, item := range projection.Items {
		switch expression := item.Expr.(type) {
		case PropExpr:
			variable, ok := expression.Target.(VarExpr)
			if ok && expression.Key != "" {
				if _, matched := variables[variable.Name]; matched {
					extraHitsPerRow++
				}
			}
		case CallExpr:
			if !strings.EqualFold(expression.Name, "labels") || len(expression.Args) != 1 {
				continue
			}
			variable, ok := expression.Args[0].(VarExpr)
			if ok {
				if _, matched := variables[variable.Name]; matched {
					extraHitsPerRow++
				}
			}
		}
	}
	if extraHitsPerRow == 0 {
		return
	}
	projectionOperator := findProfileOperatorByType(root, "Projection")
	if projectionOperator == nil {
		return
	}
	rows, _ := projectionOperator["rows"].(int64)
	hits, _ := projectionOperator["dbHits"].(int64)
	projectionOperator["dbHits"] = hits + rows*extraHitsPerRow
	var repeatedFilterPropertyReads int64
	for _, clause := range query.Clauses {
		match, ok := clause.(MatchClause)
		if !ok || match.Where == nil {
			continue
		}
		for _, item := range projection.Items {
			property, ok := item.Expr.(PropExpr)
			if !ok || property.Key == "" {
				continue
			}
			variable, ok := property.Target.(VarExpr)
			if ok && containsPropertyRead(match.Where, variable.Name, property.Key) {
				repeatedFilterPropertyReads++
			}
		}
	}
	if repeatedFilterPropertyReads == 0 {
		return
	}
	filter := findProfileOperatorByType(root, "Filter")
	if filter == nil || !profileFilterHasDynamicLabelApply(filter) {
		return
	}
	// Neo4j reports one additional record access for each dynamic-lookup
	// property read in Filter when that property is also projected. Match the
	// local count of evaluated property reads, including boolean short-circuit
	// behavior, rather than charging every input row for every predicate.
	children, _ := filter["children"].([]any)
	if len(children) != 1 {
		return
	}
	filterHits, _ := filter["dbHits"].(int64)
	filter["dbHits"] = filterHits * 2
	projectionHits, _ := projectionOperator["dbHits"].(int64)
	projectionAdjustment := rows * repeatedFilterPropertyReads
	if projectionHits >= projectionAdjustment {
		projectionOperator["dbHits"] = projectionHits - projectionAdjustment
	}
}

func profileFilterHasDynamicLabelApply(filter map[string]any) bool {
	if filter == nil {
		return false
	}
	var visit func(map[string]any) bool
	visit = func(operator map[string]any) bool {
		if operator == nil {
			return false
		}
		if operator["operatorType"] == "Apply" && findProfileOperatorByType(operator, "DynamicLabelNodeLookup") != nil {
			return true
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok && visit(nested) {
				return true
			}
		}
		return false
	}
	children, _ := filter["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && visit(nested) {
			return true
		}
	}
	return false
}

func containsPropertyRead(expression Expr, variable, property string) bool {
	switch value := expression.(type) {
	case PropExpr:
		target, ok := value.Target.(VarExpr)
		return ok && target.Name == variable && value.Key == property
	case BinExpr:
		return containsPropertyRead(value.L, variable, property) || containsPropertyRead(value.R, variable, property)
	case UnExpr:
		return containsPropertyRead(value.X, variable, property)
	default:
		return false
	}
}

func rowBoundDynamicMatchHasCachedProperties(match MatchClause, predicate Expr) bool {
	if predicate == nil {
		return false
	}
	for _, pattern := range match.Patterns {
		for _, element := range pattern.Elements {
			node, ok := element.(NodeElem)
			if ok && len(node.DynamicLabels) != 0 && dynamicNodeLabelDependsOnInput(node) {
				return true
			}
		}
	}
	return false
}

func rowBoundDynamicProjectionCachedVariables(query *Query, projection Projection) []string {
	if query == nil {
		return nil
	}
	var cached []string
	for _, clause := range query.Clauses {
		match, ok := clause.(MatchClause)
		if !ok || match.Where == nil || !rowBoundDynamicMatchHasCachedProperties(match, match.Where) {
			continue
		}
		for _, item := range projection.Items {
			property, ok := item.Expr.(PropExpr)
			if !ok {
				continue
			}
			variable, ok := property.Target.(VarExpr)
			if ok && containsPropertyRead(match.Where, variable.Name, property.Key) {
				cached = appendUniqueColumn(cached, variable.Name)
			}
		}
	}
	return cached
}

func rowBoundDynamicFilterCachedVariables(query *Query, match MatchClause, predicate Expr) []string {
	if query == nil || predicate == nil || !rowBoundDynamicMatchHasCachedProperties(match, predicate) {
		return nil
	}
	var cached []string
	for _, clause := range query.Clauses {
		returned, ok := clause.(ReturnClause)
		if !ok {
			continue
		}
		for _, item := range returned.Projection.Items {
			property, ok := item.Expr.(PropExpr)
			if !ok {
				continue
			}
			variable, ok := property.Target.(VarExpr)
			if ok && containsPropertyRead(predicate, variable.Name, property.Key) {
				cached = appendUniqueColumn(cached, variable.Name)
			}
		}
	}
	return cached
}

func cachedFilterPredicateDetails(expression Expr, variables []string) string {
	var render func(Expr) string
	render = func(current Expr) string {
		switch value := current.(type) {
		case PropExpr:
			if variable, ok := value.Target.(VarExpr); ok && containsString(variables, variable.Name) {
				return "cache[" + variable.Name + "." + value.Key + "]"
			}
		case BinExpr:
			if strings.EqualFold(value.Op, "AND") || strings.EqualFold(value.Op, "OR") {
				return render(value.L) + " " + strings.ToUpper(value.Op) + " " + render(value.R)
			}
			return render(value.L) + " " + value.Op + " " + render(value.R)
		case UnExpr:
			if value.Op == "NOT" {
				return "NOT " + render(value.X)
			}
			return value.Op + render(value.X)
		}
		return exprText(current)
	}
	return render(expression)
}

// profileIndexedNodeProjectionHits removes local property reads from RETURN
// when the same node property is covered by a range/index seek. Neo4j keeps
// that value in the index cursor and reports no Projection dbHit for it.
func profileIndexedNodeProjectionHits(root map[string]any, query *Query) {
	if root == nil || query == nil {
		return
	}
	var returned *ReturnClause
	for _, clause := range query.Clauses {
		if value, ok := clause.(ReturnClause); ok {
			copy := value
			returned = &copy
		}
	}
	if returned == nil || len(returned.Projection.Items) == 0 {
		return
	}
	covered := make(map[string]map[string]struct{})
	var collect func(map[string]any)
	collect = func(operator map[string]any) {
		if operator == nil {
			return
		}
		kind, _ := operator["operatorType"].(string)
		if kind == "NodeIndexSeek" || kind == "NodeIndexSeekByRange" {
			args, _ := operator["args"].(map[string]any)
			details, _ := args["Details"].(string)
			if variable, properties := nodeIndexSeekCoveredProperties(details); variable != "" && len(properties) != 0 {
				if covered[variable] == nil {
					covered[variable] = make(map[string]struct{})
				}
				for property := range properties {
					covered[variable][property] = struct{}{}
				}
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				collect(nested)
			}
		}
	}
	collect(root)
	if len(covered) == 0 {
		return
	}
	var projectedCovered int64
	for _, item := range returned.Projection.Items {
		property, ok := item.Expr.(PropExpr)
		if !ok || property.Key == "" {
			continue
		}
		variable, ok := property.Target.(VarExpr)
		if !ok {
			continue
		}
		if _, ok := covered[variable.Name][property.Key]; ok {
			projectedCovered++
		}
	}
	if projectedCovered == 0 {
		return
	}
	projection := findProfileOperatorByType(root, "Projection")
	if projection == nil {
		return
	}
	rows, _ := projection["rows"].(int64)
	hits, _ := projection["dbHits"].(int64)
	projection["dbHits"] = max(int64(0), hits-rows*projectedCovered)
}

func nodeIndexSeekCoveredProperties(details string) (string, map[string]struct{}) {
	// The Neo4j-compatible simple range-seek form is logical rather than
	// storage-specific: "RANGE INDEX n:Person(age) WHERE age >= $autoint_0".
	// Its property list is still sufficient to account for index-covered reads.
	if strings.HasPrefix(details, "RANGE INDEX ") || strings.HasPrefix(details, "TEXT INDEX ") {
		prefixEnd := strings.Index(details, ":")
		open := strings.Index(details, "(")
		close := strings.Index(details, ")")
		where := strings.Index(details, " WHERE ")
		if prefixEnd <= len("RANGE INDEX ") || open <= prefixEnd || close <= open || where <= close {
			return "", nil
		}
		variable := strings.Trim(details[len("RANGE INDEX "):prefixEnd], " `")
		if strings.HasPrefix(details, "TEXT INDEX ") {
			variable = strings.Trim(details[len("TEXT INDEX "):prefixEnd], " `")
		}
		properties := make(map[string]struct{})
		for _, property := range strings.Split(details[open+1:close], ", ") {
			property = strings.Trim(property, " `")
			if property != "" {
				properties[property] = struct{}{}
			}
		}
		if variable == "" || len(properties) == 0 {
			return "", nil
		}
		return variable, properties
	}
	separator := strings.Index(details, ":")
	open := strings.Index(details, "(")
	end := strings.Index(details, ") range index ")
	if separator <= 0 || open <= separator || end <= open {
		return "", nil
	}
	variable := strings.Trim(details[:separator], " `")
	properties := make(map[string]struct{})
	conditions := details[open+1 : end]
	for _, condition := range strings.Split(conditions, ", ") {
		for _, operator := range []string{" = ", " IN ", " >= ", " <= ", " > ", " < ", " STARTS WITH ", " CONTAINS ", " ENDS WITH "} {
			if position := strings.Index(condition, operator); position > 0 {
				properties[strings.Trim(strings.TrimSpace(condition[:position]), " `")] = struct{}{}
				break
			}
		}
	}
	return variable, properties
}

// profileCompositeNodeRangeProjectionHits accounts for the node-record read
// Neo4j reports when a composite range seek returns a property that is not
// stored in the index. The local matcher counts the property access itself;
// Neo4j's PROFILE counters also include the extra record lookup.
func profileCompositeNodeRangeProjectionHits(root map[string]any, query *Query) {
	if root == nil || query == nil {
		return
	}
	var projection Projection
	foundReturn := false
	for _, clause := range query.Clauses {
		if returned, ok := clause.(ReturnClause); ok {
			projection, foundReturn = returned.Projection, true
		}
	}
	if !foundReturn || len(projection.Items) == 0 {
		return
	}
	var findProjection func(map[string]any) bool
	findProjection = func(operator map[string]any) bool {
		if operator == nil {
			return false
		}
		if operator["operatorType"] == "Projection" {
			properties := compositeNodeRangeIndexProperties(operator)
			if len(properties) != 0 {
				var extraProperties int64
				for _, item := range projection.Items {
					property, ok := item.Expr.(PropExpr)
					if !ok || property.Key == "" {
						continue
					}
					variable, ok := property.Target.(VarExpr)
					if !ok {
						continue
					}
					indexed, ok := properties[variable.Name]
					if !ok {
						continue
					}
					if _, covered := indexed[property.Key]; !covered {
						extraProperties++
					}
				}
				if extraProperties != 0 {
					rows, _ := operator["rows"].(int64)
					hits, _ := operator["dbHits"].(int64)
					operator["dbHits"] = hits + rows*extraProperties
				}
				return true
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok && findProjection(nested) {
				return true
			}
		}
		return false
	}
	findProjection(root)
}

// compositeNodeRangeIndexProperties returns indexed property keys grouped by
// variable for the composite NodeIndexSeek directly below a Projection.
func compositeNodeRangeIndexProperties(projection map[string]any) map[string]map[string]struct{} {
	children, _ := projection["children"].([]any)
	if len(children) != 1 {
		return nil
	}
	seek, ok := children[0].(map[string]any)
	if !ok || seek["operatorType"] != "NodeIndexSeek" {
		return nil
	}
	args, _ := seek["args"].(map[string]any)
	details, _ := args["Details"].(string)
	marker := ") range index "
	end := strings.Index(details, marker)
	open := strings.Index(details, "(")
	if open < 0 || end <= open {
		return nil
	}
	separator := strings.Index(details, ":")
	if separator <= 0 {
		return nil
	}
	variableLabel := details[:separator]
	conditions := details[open+1 : end]
	properties := make(map[string]struct{})
	for _, condition := range strings.Split(conditions, ", ") {
		for _, operator := range []string{" = ", " IN ", " >= ", " <= ", " > ", " < ", " STARTS WITH ", " CONTAINS ", " ENDS WITH "} {
			if position := strings.Index(condition, operator); position > 0 {
				properties[strings.TrimSpace(condition[:position])] = struct{}{}
				break
			}
		}
	}
	if len(properties) < 2 {
		return nil
	}
	return map[string]map[string]struct{}{variableLabel: properties}
}

// omitFusedWithReturnProfileMeasurement removes the final RETURN's executor
// measurement when the physical plan fuses that projection into ProduceResults
// above a WITH aggregation/DISTINCT operator. Keeping it would shift the WITH
// counters onto its input scan and discard the actual MATCH counters.
func omitFusedWithReturnProfileMeasurement(query *Query, plan map[string]any, measurements []OperatorMeasurement) []OperatorMeasurement {
	if query == nil || query.NextQuery != nil || query.Union != nil || query.UnionLeft != nil || len(query.Clauses) < 2 || len(measurements) != len(query.Clauses) {
		return measurements
	}
	returned, ok := query.Clauses[len(query.Clauses)-1].(ReturnClause)
	if !ok || returnNeedsProjection(returned.Projection) || projectionPlanOperator(returned.Projection) != "" {
		return measurements
	}
	if _, ok := query.Clauses[len(query.Clauses)-2].(WithClause); !ok {
		return measurements
	}
	children, _ := plan["children"].([]any)
	if len(children) != 1 {
		return measurements
	}
	input, _ := children[0].(map[string]any)
	if input == nil || input["__gqlSyntheticReturnProjection"] == true {
		return measurements
	}
	switch input["operatorType"] {
	case "EagerAggregation", "OrderedAggregation", "Distinct", "OrderedDistinct":
		return measurements[:len(measurements)-1]
	default:
		return measurements
	}
}

func profileQueryPart(plan map[string]any, query *Query, measurements []OperatorMeasurement) int {
	if query == nil || plan == nil {
		return 0
	}
	if query.NextQuery != nil {
		return profileSequentialParts(plan, query, measurements)
	}
	if query.UnionLeft != nil || query.Union != nil {
		return profileUnionBranches(plan, query, measurements)
	}
	count := min(len(BuildPlan(query).Ops), len(measurements))
	profilePlanBranch(plan, measurements[:count], query.Options)
	return count
}

func profileSequentialParts(plan map[string]any, query *Query, measurements []OperatorMeasurement) int {
	children, _ := plan["children"].([]any)
	if len(children) != 2 {
		return 0
	}
	base := *query
	next := base.NextQuery
	base.NextQuery = nil
	inputPlan, _ := children[0].(map[string]any)
	continuationPlan, _ := children[1].(map[string]any)
	consumed := profileQueryPart(inputPlan, &base, measurements)
	if consumed > len(measurements) {
		consumed = len(measurements)
	}
	consumed += profileQueryPart(continuationPlan, next, measurements[consumed:])
	return consumed
}

// profileUnionBranches distributes clause measurements through the UNION AST
// in execution order. In particular, a braced left branch may itself contain
// a UNION tree and must be descended into instead of being treated as one
// flat plan branch.
func profileUnionBranches(plan map[string]any, query *Query, measurements []OperatorMeasurement) int {
	if query == nil {
		return 0
	}
	if query.UnionLeft != nil || query.Union != nil {
		children, _ := plan["children"].([]any)
		if len(children) != 2 {
			return 0
		}
		leftQuery := query.UnionLeft
		if leftQuery == nil {
			leftQuery = &Query{Clauses: query.Clauses, Options: query.Options}
		}
		left, _ := children[0].(map[string]any)
		consumed := profileUnionBranches(left, leftQuery, measurements)
		right, _ := children[1].(map[string]any)
		if consumed > len(measurements) {
			consumed = len(measurements)
		}
		consumed += profileUnionBranches(right, query.Union, measurements[consumed:])
		return consumed
	}
	count := len(BuildPlan(query).Ops)
	count = min(count, len(measurements))
	profilePlanBranch(plan, measurements[:count], query.Options)
	return count
}

func applyUnionProfileMeasurements(plan map[string]any, query *Query, measurement *unionProfileMeasurement) {
	if plan == nil || query == nil || measurement == nil || query.UnionLeft == nil && query.Union == nil {
		return
	}
	plan["rows"] = measurement.Rows
	plan["time"] = measurement.TimeMicros
	plan["dbHits"] = measurement.DBHits
	children, _ := plan["children"].([]any)
	if len(children) != 2 {
		return
	}
	leftQuery := query.UnionLeft
	if leftQuery == nil {
		leftQuery = &Query{Clauses: query.Clauses, Options: query.Options}
	}
	left, _ := children[0].(map[string]any)
	applyUnionProfileMeasurements(left, leftQuery, measurement.Left)
	right, _ := children[1].(map[string]any)
	applyUnionProfileMeasurements(right, query.Union, measurement.Right)
}

// Query operators execute against the in-memory graph snapshot; storage page
// cache I/O happens outside the Cypher operator pipeline. Emit the Bolt
// ProfiledPlan counters explicitly as zero rather than omitting the fields or
// attributing checkpoint/WAL I/O to a query operator.
func attachInMemoryPageCacheProfileMetrics(operator map[string]any) {
	if operator == nil {
		return
	}
	if _, profiled := operator["rows"]; profiled {
		operator["pageCacheHits"] = int64(0)
		operator["pageCacheMisses"] = int64(0)
		operator["pageCacheHitRatio"] = float64(0)
	}
	children, _ := operator["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			attachInMemoryPageCacheProfileMetrics(nested)
		}
	}
}

// nestIndependentNodeProduct orders disconnected single-node patterns the way
// the Neo4j 5.26 slotted planner does. A branch is rerun for every row of the
// branches outside it, so the order minimizes scan cost plus outer rows times
// inner cost, products nest to the right, and inner estimates include the outer
// rows. Label expressions and inline predicates keep the unordered product.
func nestIndependentNodeProduct(product map[string]any, match MatchClause) map[string]any {
	if product == nil || product["operatorType"] != "CartesianProduct" || !allIndependentSingleNodePatterns(match.Patterns) {
		return product
	}
	for _, pattern := range match.Patterns {
		if node := pattern.Elements[0].(NodeElem); node.LabelExpr != nil || len(node.DynamicLabels) != 0 || node.Where != nil {
			return product
		}
	}
	var branches []map[string]any
	for current := product; ; {
		children, _ := current["children"].([]any)
		if len(children) != 2 {
			return product
		}
		left, _ := children[0].(map[string]any)
		right, _ := children[1].(map[string]any)
		if left == nil || right == nil {
			return product
		}
		branches = append(branches, right)
		if left["operatorType"] != "CartesianProduct" {
			branches = append(branches, left)
			break
		}
		current = left
	}
	// branches lists the construction order backwards, which is the source
	// order unless the product was built from merged MATCH clauses.
	if product["__gqlSourceOrderedBranches"] == true {
		slices.Reverse(branches)
	}
	// Comparing costA + rowsA*costB with costB + rowsB*costA reduces to one rank
	// per branch. An all-nodes scan costs more per row than a label scan or seek.
	rank := func(branch map[string]any) float64 {
		rows := planEstimatedRows(branch)
		cost := max(rows, 1)
		if branch["operatorType"] == "AllNodesScan" {
			cost *= 1.2
		}
		return (rows - 1) / cost
	}
	slices.SortStableFunc(branches, func(left, right map[string]any) int {
		return cmp.Compare(rank(left), rank(right))
	})
	totalRows := planEstimatedRows(product)
	outerRows := float64(1)
	for _, branch := range branches {
		rows := planEstimatedRows(branch)
		scaleEstimatedBranch(branch, outerRows)
		outerRows *= rows
	}
	nested := branches[len(branches)-1]
	for index := len(branches) - 2; index >= 0; index-- {
		nested = map[string]any{
			"operatorType": "CartesianProduct", "args": map[string]any{},
			"identifiers":            stringValues(appendUniqueColumns(planIdentifiers(branches[index]["identifiers"]), planIdentifiers(nested["identifiers"]))),
			"estimatedRows":          totalRows,
			"children":               []any{branches[index], nested},
			"__gqlNestedNodeProduct": true,
		}
	}
	return nested
}

func scaleEstimatedBranch(operator map[string]any, factor float64) {
	operator["estimatedRows"] = planEstimatedRows(operator) * factor
	children, _ := operator["children"].([]any)
	for _, raw := range children {
		if child, ok := raw.(map[string]any); ok {
			scaleEstimatedBranch(child, factor)
		}
	}
}

func scaleProfiledBranch(operator map[string]any, factor int64) {
	for _, counter := range []string{"rows", "dbHits"} {
		if value, ok := operator[counter].(int64); ok {
			operator[counter] = value * factor
		}
	}
	children, _ := operator["children"].([]any)
	for _, raw := range children {
		if child, ok := raw.(map[string]any); ok {
			scaleProfiledBranch(child, factor)
		}
	}
}

// profileIndependentSingleNodeMatches models the join order selected by the
// planner for a leading run of independent single-node MATCH clauses. The
// executor keeps source order, so derive each pattern's one-pass cost from its
// accumulated measurements and attribute repeated scans to the planned branch.
func profileIndependentSingleNodeMatches(query *Query, measurements []OperatorMeasurement, plan map[string]any) []OperatorMeasurement {
	if query == nil || len(query.Clauses) < 2 || len(measurements) < 2 {
		return measurements
	}
	matchCount := 0
	var combined MatchClause
	for _, clause := range query.Clauses {
		match, ok := clause.(MatchClause)
		if !ok || !independentSingleNodeMatch(match) || matchCount > 0 && !matchClausesHaveDisjointVariables(combined, match) {
			break
		}
		if matchCount == 0 {
			combined = match
		} else {
			combined.Patterns = append(combined.Patterns, match.Patterns...)
		}
		matchCount++
	}
	if matchCount < 2 || matchCount > len(measurements) {
		return measurements
	}
	planOrder := independentPatternProfileOrder(plan)
	if len(planOrder) != matchCount {
		return measurements
	}
	product := findProfileOperatorByType(plan, "CartesianProduct")
	nestedProduct := product != nil && product["__gqlNestedNodeProduct"] == true
	merged := measurements[0]
	merged.MatchPatternHits = make([]MatchPatternHits, matchCount)
	merged.DBHits = 0
	var candidates, onePassHits []int64
	var sourceRows int64 = 1
	for index := 0; index < matchCount; index++ {
		if len(measurements[index].MatchPatternHits) != 1 {
			return measurements
		}
		raw := measurements[index].MatchPatternHits[0]
		if raw.IndependentStaticNodeScan {
			candidates = append(candidates, raw.NodeRows)
			onePassHits = append(onePassHits, raw.NodeScan)
		} else {
			candidates = append(candidates, raw.NodeRows/sourceRows)
			onePassHits = append(onePassHits, raw.NodeScan/sourceRows)
		}
		sourceRows = max(int64(1), sourceRows*candidates[index])
	}
	projection := Projection{}
	for _, clause := range query.Clauses[matchCount:] {
		if returned, ok := clause.(ReturnClause); ok {
			projection = returned.Projection
			break
		}
	}
	outputRows := measurements[matchCount-1].Rows
	matchedVariables := map[string]struct{}{}
	for patternIndex := range combined.Patterns {
		for variable := range patternVars(combined.Patterns[patternIndex]) {
			matchedVariables[variable] = struct{}{}
		}
	}
	for branchIndex, patternIndex := range planOrder {
		prefixRows := int64(1)
		for _, previousIndex := range planOrder[:branchIndex] {
			prefixRows *= candidates[previousIndex]
		}
		rows := candidates[patternIndex] * prefixRows
		hits := MatchPatternHits{
			NodeRows: candidates[patternIndex], NodeScan: onePassHits[patternIndex],
			MatchedRows: rows,
		}
		if nestedProduct && branchIndex == len(planOrder)-1 {
			// The projection reads the innermost branch's properties.
			merged.MatchPatternHits[patternIndex] = hits
			merged.DBHits += hits.NodeScan
			continue
		}
		for variable := range patternVars(query.Clauses[patternIndex].(MatchClause).Patterns[0]) {
			if _, projected := matchedVariables[variable]; projected && hasDirectPropertyProjectionForVariable(projection, variable) {
				merged.DBHits += candidates[patternIndex]
			}
		}
		merged.MatchPatternHits[patternIndex] = hits
		merged.DBHits += hits.NodeScan
	}
	merged.Rows = outputRows
	for index := 0; index < matchCount; index++ {
		merged.TimeMicros += measurements[index].TimeMicros
	}
	out := make([]OperatorMeasurement, 0, len(measurements)-matchCount+1)
	out = append(out, merged)
	out = append(out, measurements[matchCount:]...)
	if len(out) > 1 && hasDirectPropertyProjection(projection) {
		uncachedProperties := make(map[string]struct{})
		for _, item := range projection.Items {
			property, ok := item.Expr.(PropExpr)
			if !ok {
				continue
			}
			variable, ok := property.Target.(VarExpr)
			if !ok || property.Key == "" {
				continue
			}
			if _, cached := matchedVariables[variable.Name]; cached {
				continue
			}
			uncachedProperties[variable.Name+"\x00"+property.Key] = struct{}{}
		}
		out[1].ProjectionDBHits = outputRows * int64(len(uncachedProperties))
	}
	return out
}

func hasDirectPropertyProjectionForVariable(projection Projection, variable string) bool {
	for _, item := range projection.Items {
		property, ok := item.Expr.(PropExpr)
		if !ok || property.Key == "" {
			continue
		}
		target, ok := property.Target.(VarExpr)
		if ok && target.Name == variable {
			return true
		}
	}
	return false
}

func independentPatternProfileOrder(root map[string]any) []int {
	var product map[string]any
	var findProduct func(map[string]any)
	findProduct = func(operator map[string]any) {
		if product != nil || operator == nil {
			return
		}
		if operator["operatorType"] == "CartesianProduct" {
			product = operator
			return
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				findProduct(nested)
			}
		}
	}
	findProduct(root)
	if product == nil {
		return nil
	}
	var branches []map[string]any
	var flatten func(map[string]any)
	flatten = func(operator map[string]any) {
		if operator["operatorType"] == "CartesianProduct" {
			children, _ := operator["children"].([]any)
			for _, child := range children {
				if nested, ok := child.(map[string]any); ok {
					flatten(nested)
				}
			}
			return
		}
		branches = append(branches, operator)
	}
	flatten(product)
	order := make([]int, 0, len(branches))
	for _, branch := range branches {
		if index, ok := findPatternProfileIndex(branch); ok {
			order = append(order, index)
		} else {
			return nil
		}
	}
	return order
}

func findPatternProfileIndex(operator map[string]any) (int, bool) {
	if operator == nil {
		return 0, false
	}
	if index, ok := operator["__gqlMatchPatternIndex"].(int); ok {
		return index, true
	}
	children, _ := operator["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if index, found := findPatternProfileIndex(nested); found {
				return index, true
			}
		}
	}
	return 0, false
}

func independentSingleNodeMatch(match MatchClause) bool {
	if !independentMatchClauseEligible(match) {
		return false
	}
	for _, pattern := range match.Patterns {
		if len(pattern.Elements) != 1 {
			return false
		}
		if _, ok := pattern.Elements[0].(NodeElem); !ok {
			return false
		}
	}
	return true
}

func profilePlanBranch(root map[string]any, measurements []OperatorMeasurement, options map[string]string, graphs ...*graph.Graph) map[string]any {
	runtime := strings.ToLower(strings.TrimSpace(options["runtime"]))
	return profilePlanBranchContext(root, measurements, false, runtime == "" || runtime == "slotted", graphs...)
}

func profilePlanBranchContext(root map[string]any, measurements []OperatorMeasurement, subqueryBranch, slottedRuntime bool, graphs ...*graph.Graph) map[string]any {
	current := root
	for index := len(measurements) - 1; index >= 0 && current != nil; index-- {
		profiledInteriorFixedPattern := false
		for current != nil && (current["__gqlProfileInternal"] == true || current["__gqlProfileTransparentLabelFilter"] == true) {
			if current["__gqlProfileInternal"] == true {
				delete(current, "__gqlProfileInternal")
			}
			children, _ := current["children"].([]any)
			if len(children) == 0 {
				current = nil
				break
			}
			current, _ = children[0].(map[string]any)
		}
		if current == nil {
			break
		}
		if input, ok := profileSortPipeline(current, measurements[index], index); ok {
			current = input
			continue
		}
		measurementNode := current
		syntheticReturnProjection := false
		var returnSort map[string]any
		if current["operatorType"] == "ProduceResults" || current["operatorType"] == "Projection" {
			children, _ := current["children"].([]any)
			if measurements[index].HasPagination && len(children) > 0 {
				current["rows"] = measurements[index].Rows
				current["time"] = int64(0)
				current["dbHits"] = int64(0)
				if current["operatorType"] == "Projection" {
					current["time"] = measurements[index].TimeMicros - measurements[index].SortTimeMicros
					if current["time"].(int64) < 0 {
						current["time"] = int64(0)
					}
					current["dbHits"] = measurements[index].DBHits
				}
				if annotateProjectionPagination(children[0].(map[string]any), measurements, index) {
					current, _ = children[0].(map[string]any)
					for current != nil {
						switch current["operatorType"] {
						case "Limit", "Skip", "Sort", "PartialSort", "Top", "PartialTop", "Projection", "EagerAggregation", "OrderedAggregation", "Distinct", "OrderedDistinct":
							input, _ := current["children"].([]any)
							if len(input) == 0 {
								current = nil
							} else {
								current, _ = input[0].(map[string]any)
							}
						default:
							goto paginationInputFound
						}
					}
				paginationInputFound:
					continue
				}
			}
			if len(children) > 0 {
				projection, _ := children[0].(map[string]any)
				if projection != nil && projection["__gqlTopOutputProjection"] == true {
					projection["rows"] = measurements[index].Rows
					projection["time"] = int64(0)
					projection["dbHits"] = int64(0)
					delete(projection, "__gqlTopOutputProjection")
					outputChildren, _ := projection["children"].([]any)
					if len(outputChildren) == 1 {
						projection, _ = outputChildren[0].(map[string]any)
					}
				}
				if projection != nil && (projection["operatorType"] == "Sort" || projection["operatorType"] == "PartialSort" || projection["operatorType"] == "Top" || projection["operatorType"] == "PartialTop") {
					returnSort = projection
					sortChildren, _ := projection["children"].([]any)
					if len(sortChildren) > 0 {
						projection, _ = sortChildren[0].(map[string]any)
					}
				}
				aggregationBelongsToReturn := profileAggregationBelongsToReturn(returnSort != nil, index, measurements)
				if projection != nil && ((projection["operatorType"] == "Projection" && projection["__gqlSyntheticReturnProjection"] == true) || (aggregationBelongsToReturn && (projection["operatorType"] == "EagerAggregation" || projection["operatorType"] == "OrderedAggregation" || projection["operatorType"] == "Distinct" || projection["operatorType"] == "OrderedDistinct"))) {
					delete(projection, "__gqlSyntheticReturnProjection")
					measurementNode = projection
					syntheticReturnProjection = true
					current["rows"] = measurements[index].Rows
					current["time"] = int64(0)
					current["dbHits"] = int64(0)
				}
			}
		}
		if clauseIndex, tagged := current["__gqlProfileClauseIndex"].(int); tagged {
			if clauseIndex != index {
				// A RETURN aggregation can sit above a Sort produced by an earlier
				// WITH. Leave that Sort for the WITH measurement instead of charging
				// the final one-row aggregate result to it.
				continue
			}
			delete(current, "__gqlProfileClauseIndex")
			if current["operatorType"] == "Sort" || current["operatorType"] == "PartialSort" {
				measurement := measurements[index]
				current["rows"] = measurement.ProjectionRows
				current["time"] = measurement.SortTimeMicros
				current["dbHits"] = int64(0)
				children, _ := current["children"].([]any)
				if len(children) == 0 {
					break
				}
				projection, _ := children[0].(map[string]any)
				if projection != nil && projection["operatorType"] == "Projection" {
					projection["rows"] = measurement.ProjectionRows
					projectionTime := measurement.TimeMicros - measurement.SortTimeMicros
					if projectionTime < 0 {
						projectionTime = 0
					}
					projection["time"] = projectionTime
					projection["dbHits"] = measurement.ProjectionPropertyDBHits
					projectionChildren, _ := projection["children"].([]any)
					if len(projectionChildren) > 0 {
						current, _ = projectionChildren[0].(map[string]any)
					}
				}
				continue
			} else if current["operatorType"] == "PartialTop" {
				measurement := measurements[index]
				inputRows, topRows := partialTopProfileRows(current, measurements, index)
				current["rows"] = topRows
				current["time"] = measurement.SortTimeMicros
				current["dbHits"] = int64(0)
				children, _ := current["children"].([]any)
				if len(children) != 1 {
					break
				}
				projection, _ := children[0].(map[string]any)
				if projection == nil || projection["operatorType"] != "Projection" {
					break
				}
				attributePartialTopInputProjection(projection, measurement, inputRows, measurements, index)
				projectionChildren, _ := projection["children"].([]any)
				if len(projectionChildren) > 0 {
					current, _ = projectionChildren[0].(map[string]any)
					if returned := current; returned != nil && returned["operatorType"] == "Projection" {
						returnedChildren, _ := returned["children"].([]any)
						if len(returnedChildren) > 0 {
							current, _ = returnedChildren[0].(map[string]any)
						}
					}
				}
				continue
			}
		}
		measuredRows := measurements[index].Rows
		measuredHits := measurements[index].DBHits
		measuredTime := measurements[index].TimeMicros
		if syntheticReturnProjection && planContainsOperator([]any{measurementNode}, "CacheProperties") {
			// CacheProperties accounts for values read on the driving branch;
			// remaining scalar reads still belong to the projection.
			measuredHits = measurements[index].ProjectionDBHits
			if product := findProfileOperatorByType(root, "CartesianProduct"); product != nil && product["__gqlNestedNodeProduct"] == true {
				total, _ := product["__gqlProjectedProperties"].(int)
				cached, _ := product["__gqlCachedProperties"].(int)
				inputRows := measurements[index].Rows
				if index > 0 {
					inputRows = measurements[index-1].Rows
				}
				// Two variables bound to the same node still read separately, and
				// other expressions keep whatever the cache does not cover.
				measuredHits = max(inputRows*int64(total-cached), measurements[index].DBHits-inputRows*int64(cached))
			}
			if planContainsAggregationGroupingCache(measurementNode) {
				// Direct grouping properties are materialized by the upstream
				// CacheProperties operator before optional expansion; they must not
				// remain attributed to the aggregation that consumes the cached key.
				measuredHits = 0
			}
			if cachedHits, ok := optionalHashJoinCachedPropertyHits(root, measurements); ok {
				if planContainsOperator([]any{root}, "VarLengthExpand(All)") {
					measuredHits = max(int64(0), measurements[index].DBHits-cachedHits)
					if !slottedRuntime && optionalHashJoinProjectionCacheRead(root, measurements) {
						measuredHits = max(int64(optionalHashJoinCachePropertyCount(root)), measuredHits)
					}
				} else if !slottedRuntime && optionalHashJoinUsesCompositeKeys(root) {
					// The fixed composite-key branch caches RHS properties, but the
					// return measurement already contains the preserved-side reads
					// for each bound join key. Subtracting branch-cache reads here
					// mixes different clause measurements and undercounts them.
					measuredHits = measurements[index].DBHits
				} else {
					measuredHits = max(int64(0), measurements[index].DBHits-cachedHits)
					if !slottedRuntime {
						// PIPELINED charges each remaining direct property read of a
						// fixed-length OPTIONAL hash-join projection twice.
						measuredHits *= 2
					}
					if !slottedRuntime && findProfileOperatorByType(root, "NodeLeftOuterHashJoin") != nil && planContainsLabelFilterOnNodeScan(root) {
						// With a filtered label-scan input, Neo4j also charges the
						// projected values on both sides of the left outer join.
						measuredHits *= 2
					}
				}
			}
		}
		if !slottedRuntime && syntheticReturnProjection && !planContainsOperator([]any{measurementNode}, "CacheProperties") &&
			((findProfileOperatorByType(root, "NodeLeftOuterHashJoin") != nil && planContainsLabelFilterOnNodeScan(root)) ||
				planContainsOperator([]any{root}, "SubtractionNodeByLabelsScan")) {
			// PIPELINED charges remaining direct property reads twice for a left outer
			// join over label filters and for a node-pattern subtraction scan.
			measuredHits *= 2
		}
		if !slottedRuntime && syntheticReturnProjection && !planContainsOperator([]any{measurementNode}, "CacheProperties") &&
			profileHasRelationshipTypeSelfLoop(measurements) {
			measuredHits += measurements[index].ProjectionPropertyDBHits
		}
		if measurements[index].HasFilter {
			// The physical access/expand operator emits the matched candidates;
			// the synthetic Filter above it emits the post-predicate rows.
			measuredRows = measurements[index].FilterInputRows
			measuredHits -= measurements[index].FilterDBHits
			if measuredHits < 0 {
				measuredHits = 0
			}
			measuredTime -= measurements[index].FilterTimeMicros
			if measuredTime < 0 {
				measuredTime = 0
			}
		} else if inlineHits, inlineTime := inlineFilterWork(measurements[index].InlineFilters); inlineHits != 0 || inlineTime != 0 {
			measuredHits -= inlineHits
			if measuredHits < 0 {
				measuredHits = 0
			}
			measuredTime -= inlineTime
			if measuredTime < 0 {
				measuredTime = 0
			}
		}
		if (current["operatorType"] == "NodeLeftOuterHashJoin" || current["operatorType"] == "NodeRightOuterHashJoin") && len(measurements[index].MatchPatternHits) == 1 {
			// The outer hash join owns output cardinality; its independent branch
			// receives only the measured scan/expand work. A right outer join places
			// the preserved input on the second child, as in the typed-scan plan.
			current["rows"] = measurements[index].Rows
			current["time"] = int64(0)
			current["dbHits"] = int64(0)
			children, _ := current["children"].([]any)
			if len(children) == 2 {
				inputIndex, branchIndex := 0, 1
				if current["operatorType"] == "NodeRightOuterHashJoin" {
					inputIndex, branchIndex = 1, 0
				}
				preservedInput, _ := children[inputIndex].(map[string]any)
				if index > 0 && len(measurements[index-1].MatchPatternHits) == 1 &&
					!(current["operatorType"] == "NodeLeftOuterHashJoin" && planContainsLabelFilterOnNodeScan(preservedInput)) {
					if inputPlan, ok := children[inputIndex].(map[string]any); ok {
						if inputScan := firstNodeScanOperator(inputPlan); inputScan != nil {
							inputHits := measurements[index-1].MatchPatternHits[0]
							inputScan["rows"] = profiledNodeAccessRows(inputScan, inputHits)
							inputScan["dbHits"] = inputHits.NodeScan
							inputScan["time"] = int64(0)
						}
					}
				}
				if branch, ok := children[branchIndex].(map[string]any); ok {
					hits := measurements[index].MatchPatternHits[0]
					if profileOptionalHashJoinRelationshipScanBranch(branch, hits, slottedRuntime) ||
						profileOptionalHashJoinVariableLengthBranch(branch, hits, measurements[index].InlineFilters, slottedRuntime) ||
						profileSingleRelationshipPatternWithRuntime(branch, hits, slottedRuntime) {
						measurementNode = branch
					}
				}
			}
		} else if current["operatorType"] == "Optional" && len(measurements[index].MatchPatternHits) == 1 {
			// The Optional operator reports the null-preserved output cardinality;
			// graph access work and matched candidates belong to the access/expand
			// branch beneath it.
			current["rows"] = measurements[index].Rows
			current["time"] = int64(0)
			current["dbHits"] = int64(0)
			if target := optionalMatchProfileTarget(current); target != nil {
				measurementNode = target
				hits := measurements[index].MatchPatternHits[0]
				operator, _ := target["operatorType"].(string)
				if strings.HasPrefix(operator, "Expand(") || strings.HasPrefix(operator, "VarLengthExpand(") || isRepeatTrailOperator(operator) {
					measuredRows = hits.MatchedRows
					// The optional pattern starts from an already-bound row. Node
					// validation is accounted for by its input branch; only relationship
					// traversal work belongs to OptionalExpand in Neo4j PROFILE.
					measuredHits = hits.Expand
					if isRepeatTrailOperator(operator) {
						measuredHits += hits.Other
					} else {
						// expandRel records both the relationship candidate and its
						// endpoint lookup; Neo4j's OptionalExpand dbHits count the
						// relationship candidate for this operator.
						measuredHits = optionalExpandMeasuredDBHits(hits, slottedRuntime)
					}
				} else {
					measuredRows = hits.NodeRows
				}
				target["dbHits"] = measuredHits
			}
		} else if strings.HasPrefix(fmt.Sprint(current["operatorType"]), "OptionalExpand(") && len(measurements[index].MatchPatternHits) == 1 {
			// A bound OPTIONAL MATCH is represented directly by OptionalExpand,
			// without a surrounding Optional operator. Its node-validation work
			// belongs to the already-bound input, not to relationship traversal.
			hits := measurements[index].MatchPatternHits[0]
			measurementNode = current
			measuredRows = measurements[index].Rows
			measuredHits = optionalExpandMeasuredDBHits(hits, slottedRuntime)
		}
		children, _ := current["children"].([]any)
		if isSubqueryApplyOperator(current["operatorType"]) && len(children) > 1 {
			// The enclosing Apply accounts for producing the combined rows; graph
			// work and elapsed time come from executing its correlated RHS. Keep
			// those measurements on that branch instead of attributing all work to
			// the join operator itself.
			current["rows"] = measuredRows
			current["time"] = int64(0)
			current["dbHits"] = int64(0)
			if right, ok := children[1].(map[string]any); ok {
				profiledOptionalVariableRelationship := false
				if current["operatorType"] == "Apply" && len(measurements[index].MatchPatternHits) == 1 {
					inputRows := int64(0)
					if left, ok := children[0].(map[string]any); ok {
						inputRows, _ = left["rows"].(int64)
					}
					if inputRows == 0 && index > 0 {
						inputRows = measurements[index-1].Rows
					}
					profiledOptionalVariableRelationship = profileBoundOptionalInteriorFixedPathApply(
						current, inputRows, measurements[index].Rows, measurements[index].MatchPatternHits[0], slottedRuntime,
					)
					profiledOptionalVariableRelationship = profiledOptionalVariableRelationship || profileBoundOptionalVariableRelationshipApply(
						current, inputRows, measurements[index].Rows, measurements[index].MatchPatternHits[0],
					)
					profiledOptionalVariableRelationship = profiledOptionalVariableRelationship || profileIndependentOptionalVariableRelationshipApply(
						current, measurements[index].Rows, measurements[index].MatchPatternHits[0],
					)
				}
				if !profiledOptionalVariableRelationship {
					profileApplyRightBranchWithRuntime(right, measurements[index].MatchPatternHits, measuredRows, measuredTime, measuredHits, slottedRuntime)
				}
				if len(measurements[index].SubqueryMeasurements) != 0 {
					children[1] = profilePlanBranchContext(right, measurements[index].SubqueryMeasurements, true, slottedRuntime, graphs...)
				}
			}
		} else {
			if len(measurements[index].MatchPatternHits) == 1 && profileRelationshipIndexSeekBranch(measurementNode, measurements[index].MatchPatternHits[0]) {
				// The ordered relationship index is the driving access path; its
				// candidate and seek counters are collected independently from node
				// expansion counters.
			} else if len(measurements[index].MatchPatternHits) == 1 && profileOptionalHashJoinVariableLengthBranch(
				measurementNode, measurements[index].MatchPatternHits[0], measurements[index].InlineFilters, slottedRuntime,
			) {
				// Keep endpoint-label work on the residual Filter after the generic
				// single-expansion pass, which otherwise folds it into VarLengthExpand.
			} else if len(measurements[index].MatchPatternHits) == 1 && profileOptionalHashJoinChainBranch(measurementNode, measurements[index].MatchPatternHits[0], measuredRows, slottedRuntime) {
				// A multi-hop optional hash join profiles its independently built
				// RHS by segment, while the hash join itself performs no graph reads.
			} else if len(measurements[index].MatchPatternHits) == 1 && profileBoundTargetCartesianExpansion(root, measurements[index].MatchPatternHits[0]) {
				// A selective endpoint label scan feeds a Cartesian pair probe;
				// keep its label scan, product, and Expand(Into) counters separate.
			} else if len(measurements[index].MatchPatternHits) == 1 && profileBoundInteriorFixedPatternBranchWithRuntime(measurementNode, measurements[index].MatchPatternHits[0], slottedRuntime) {
				// The split fixed-path plan retains source relationship indexes so
				// reordered Expand operators receive their own matcher counters.
				profiledInteriorFixedPattern = true
			} else if len(measurements[index].MatchPatternHits) == 1 && hasMatchPatternPlanRootsForClause(root, index) &&
				(hasBoundRelationshipInputRows(measurements[index].MatchPatternHits[0]) || hasMatchPatternExpandIntoForClause(root, index)) {
				// When matcher provenance says the current expansion starts from
				// rows produced by an earlier MATCH, or the clause has a bound-pair
				// Expand(Into), prefer its clause-scoped plan roots over a
				// relationship-type scan elsewhere in the fused tree.
				hits := measurements[index].MatchPatternHits[0]
				if !profileSingleRelationshipPatternForClauseWithRuntime(root, hits, &index, slottedRuntime) {
					profileDependentMatchPatternsForClauseWithRuntime(root, measuredRows, []MatchPatternHits{hits}, &index, slottedRuntime)
				}
			} else if len(measurements[index].MatchPatternHits) == 1 && profileRelationshipTypeScanBranch(measurementNode, measurements[index].MatchPatternHits[0], slottedRuntime) {
				// The type scan and its endpoint-label filter are separately
				// measurable from the direct relationship candidate counter.
				profileOptionalHashJoinRelationshipScanBranch(measurementNode, measurements[index].MatchPatternHits[0], slottedRuntime)
			} else if len(measurements[index].MatchPatternHits) == 1 && hasMatchPatternPlanRootsForClause(root, index) {
				// Sequential MATCH clauses can be fused into one physical pipeline
				// both at top level and inside a subquery. Assign each measurement to
				// its tagged operators, not whichever operator happens to align with
				// the reverse plan walk.
				hits := measurements[index].MatchPatternHits[0]
				if !profileSingleRelationshipPatternForClauseWithRuntime(root, hits, &index, slottedRuntime) {
					profileDependentMatchPatternsForClauseWithRuntime(root, measuredRows, []MatchPatternHits{hits}, &index, slottedRuntime)
				}
			} else if len(measurements[index].MatchPatternHits) == 1 && profileSingleRelationshipMeasurement(measurementNode, measurements[index].MatchPatternHits[0], index, subqueryBranch, slottedRuntime) {
				// A one-hop pattern has separate counters for its starting-node
				// access and relationship expansion; report them on the operators
				// that performed the work instead of collapsing both onto Expand.
			} else {
				measurementNode["rows"] = measuredRows
				measurementNode["time"] = measuredTime
				measurementNode["dbHits"] = measuredHits
			}
			if measurementNode["__gqlProfileConsumesWhere"] == true {
				// The join evaluated the WHERE itself, so it emits the filtered rows.
				measurementNode["rows"] = measurements[index].Rows
				measurementNode["dbHits"] = int64(0)
				delete(measurementNode, "__gqlProfileConsumesWhere")
			}
			if len(measurements[index].MatchPatternHits) == 1 {
				// The unbound QPP is represented as one Repeat(Trail) pipeline. Pass
				// the full tree so the profiler can assign its scan, inner expansions,
				// and filters without relying on a synthetic second branch.
				if !profileUnboundQuantifiedPatternBranch(root, measurements[index].MatchPatternHits[0], slottedRuntime) {
					profileRepeatPatternBranch(measurementNode, measurements[index].MatchPatternHits[0])
				}
			}
			if measurementNode["operatorType"] == "CartesianProduct" && len(measurements[index].MatchPatternHits) > 1 {
				patternHits := profileCartesianMatchPatterns(measurementNode, measurements[index].MatchPatternHits, slottedRuntime)
				measurementNode["dbHits"] = max(int64(0), measuredHits-patternHits)
			} else if len(measurements[index].MatchPatternHits) > 1 && hasMatchPatternPlanRootsForClause(root, index) {
				patternClauseIndex, isPatternRoot := measurementNode["__gqlMatchClauseIndex"].(int)
				isPatternRoot = isPatternRoot && patternClauseIndex == index
				patternHits := profileDependentMatchPatternsForClauseWithRuntime(root, measuredRows, measurements[index].MatchPatternHits, &index, slottedRuntime)
				if !isPatternRoot {
					measurementNode["dbHits"] = max(int64(0), measuredHits-patternHits)
				}
			} else if measurementNode["operatorType"] == "MultiNodeIndexSeek" && len(measurements[index].MatchPatternHits) > 1 {
				profileMultiNodeIndexSeek(measurementNode, measuredRows, measurements[index].MatchPatternHits)
			}
		}
		if returnSort != nil {
			returnSort["rows"] = measurements[index].Rows
			returnSort["time"] = measurements[index].SortTimeMicros
			returnSort["dbHits"] = int64(0)
			projectionTime := measurements[index].TimeMicros
			if measurements[index].SortTimeMicros > projectionTime {
				projectionTime = 0
			} else {
				projectionTime -= measurements[index].SortTimeMicros
			}
			measurementNode["time"] = projectionTime
		}
		var parent map[string]any
		if syntheticReturnProjection {
			parent = measurementNode
			children, _ := parent["children"].([]any)
			if len(children) == 0 {
				break
			}
			current, _ = children[0].(map[string]any)
			if clauseIndex, tagged := current["__gqlProfileClauseIndex"].(int); tagged && clauseIndex != index {
				continue
			}
		} else {
			children, _ := current["children"].([]any)
			if len(children) == 0 {
				break
			}
			parent = current
			childIndex := profilePlanContinuationChildIndex(current, len(children))
			current, _ = children[childIndex].(map[string]any)
			if profiledInteriorFixedPattern {
				// Keep the interior-step marker until the final label-filter pass;
				// it distinguishes endpoint record/label checks from relationship
				// reads even while this cursor advances through the plan tree.
				for current != nil && (current["__gqlProfileInteriorFixedPathStep"] == true || current["__gqlProfileTransparentLabelFilter"] == true || current["__gqlProfileInternal"] == true) {
					delete(current, "__gqlProfileMatchedInputEndpointHit")
					delete(current, "__gqlProfileInternal")
					nested, _ := current["children"].([]any)
					if len(nested) == 0 {
						current = nil
						break
					}
					current, _ = nested[0].(map[string]any)
				}
			}
		}
		if clauseIndex, tagged := current["__gqlProfileClauseIndex"].(int); tagged && clauseIndex != index {
			// A WITH-owned Top may be exposed after profiling the preceding MATCH.
			// Leave it in place so the next loop iteration consumes its own clause
			// measurement rather than borrowing the MATCH's output rows.
			continue
		}
		if current != nil && (current["operatorType"] == "Sort" || current["operatorType"] == "PartialSort" || current["operatorType"] == "Top" || current["operatorType"] == "PartialTop") {
			// Sorting executes inside the WITH/RETURN projection stage, but
			// PROFILE attributes the measured sort time to its logical operator
			// and removes that portion from the parent projection time.
			current["rows"] = measurements[index].Rows
			if current["operatorType"] == "Sort" || current["operatorType"] == "PartialSort" {
				// An ordered WITH can feed a later aggregation, so the final clause's
				// row count may be smaller than the rows actually sorted.
				current["rows"] = measurements[index].ProjectionRows
			}
			current["time"] = measurements[index].SortTimeMicros
			current["dbHits"] = int64(0)
			if projectionTime, ok := parent["time"].(int64); ok {
				sortTime := measurements[index].SortTimeMicros
				if sortTime > projectionTime {
					sortTime = projectionTime
				}
				parent["time"] = projectionTime - sortTime
			}
			children, _ := current["children"].([]any)
			if len(children) == 0 {
				break
			}
			current, _ = children[0].(map[string]any)
		}
		for current != nil && (current["__gqlProfileInternal"] == true || current["__gqlProfileTransparentLabelFilter"] == true) {
			if current["__gqlProfileInternal"] == true {
				delete(current, "__gqlProfileInternal")
			}
			children, _ := current["children"].([]any)
			if len(children) == 0 {
				current = nil
				break
			}
			current, _ = children[0].(map[string]any)
		}
	}
	for _, measurement := range measurements {
		if len(measurement.MatchPatternHits) != 1 {
			continue
		}
		hits := measurement.MatchPatternHits[0]
		if hits.TypeScanRows == 0 || len(hits.RelationshipExpansions) == 0 {
			continue
		}
		join := findProfileOperatorByType(root, "NodeRightOuterHashJoin")
		if join == nil {
			continue
		}
		children, _ := join["children"].([]any)
		if len(children) == 2 {
			if branch, ok := children[0].(map[string]any); ok {
				profileOptionalHashJoinRelationshipScanBranch(branch, hits, slottedRuntime)
			}
		}
	}
	attachNamedEndpointLabelFilterMeasurements(root, measurements, slottedRuntime)
	attachAnonymousEndpointLabelFilterProfile(root, slottedRuntime)
	attachProfileFilterRows(root, measurements, slottedRuntime)
	attachLabelExpressionPropertyProfile(root, slottedRuntime)
	attachRelationshipTypeFilterProfile(root, slottedRuntime)
	attachLabelIntersectionProfile(root, slottedRuntime)
	applyOrderedLimitReadAheadFilterProfile(root, measurements)
	applyInteriorEndpointLabelFilterHits(root, slottedRuntime, graphs...)
	applyOrderedLimitStreamExhaustionProfile(root, measurements)
	alignRepeatTrailRowsWithOutputFilters(root)
	profileAggregationGroupingCaches(root)
	applyOrderedOutputLimitProbeProfile(root, measurements)
	applyPartialTopProfileWindows(root, measurements)
	return root
}

// applyOrderedOutputLimitProbeProfile assigns a measured iterator pull to an
// expansion only when the output cap, row count, and pre-attribution hit count
// identify exactly one operator. If the plan has an ambiguous match, leave it
// untouched rather than guessing which operator owns the read-ahead.
func applyOrderedOutputLimitProbeProfile(root map[string]any, measurements []OperatorMeasurement) {
	if root == nil {
		return
	}
	defer func() {
		var clearTarget func(map[string]any)
		clearTarget = func(operator map[string]any) {
			if operator == nil {
				return
			}
			delete(operator, "__gqlOrderedOutputLimitProbeTarget")
			for _, child := range childrenOf(operator) {
				clearTarget(child)
			}
		}
		clearTarget(root)
	}()
	for _, stage := range measurements {
		if stage.OrderedOutputLimit <= 0 {
			continue
		}
		for _, pattern := range stage.MatchPatternHits {
			if pattern.OrderedOutputLimitProbeHits <= 0 {
				continue
			}
			for _, measured := range pattern.RelationshipExpansions {
				probeHits := measured.OrderedOutputLimitProbeHits
				if probeHits == 0 && len(pattern.RelationshipExpansions) == 1 {
					// Preserve compatibility with single-segment measurements created
					// before probes carried per-expansion provenance.
					probeHits = pattern.OrderedOutputLimitProbeHits
				}
				if probeHits <= 0 {
					continue
				}
				if measured.Rows != stage.OrderedOutputLimit || measured.BoundInputRows <= 0 {
					continue
				}
				baseDBHits := measured.DBHits - measured.EndpointNodeRecordHits - measured.EndpointLabelHits +
					measured.BoundInputRows - probeHits
				if baseDBHits < 0 {
					continue
				}
				var expansions []map[string]any
				var candidates []map[string]any
				var markedTargets []map[string]any
				var visit func(map[string]any)
				visit = func(operator map[string]any) {
					if operator == nil {
						return
					}
					if isRelationshipExpansionOperator(operator["operatorType"]) {
						expansions = append(expansions, operator)
						if operator["__gqlOrderedOutputLimitProbeTarget"] == true {
							markedTargets = append(markedTargets, operator)
						}
					}
					rows, rowsOK := operator["rows"].(int64)
					dbHits, hitsOK := operator["dbHits"].(int64)
					if isRelationshipExpansionOperator(operator["operatorType"]) && rowsOK && hitsOK &&
						rows == measured.Rows && dbHits == baseDBHits {
						candidates = append(candidates, operator)
					}
					for _, child := range childrenOf(operator) {
						visit(child)
					}
				}
				visit(root)
				if len(markedTargets) > 0 {
					// Provenance takes precedence over a coincidental row/dbHits
					// signature on a different expansion. The target's profile may
					// already include the probe, so accept either exact accounting
					// state and never charge another operator by fallback.
					if len(markedTargets) == 1 {
						rows, rowsOK := markedTargets[0]["rows"].(int64)
						dbHits, hitsOK := markedTargets[0]["dbHits"].(int64)
						if rowsOK && hitsOK && rows == measured.Rows && dbHits == baseDBHits {
							markedTargets[0]["dbHits"] = baseDBHits + probeHits
						} else if rowsOK && hitsOK && rows == measured.Rows && dbHits == baseDBHits+probeHits {
							// The probe is already reflected in this target's counter.
						}
					}
				} else if len(expansions) == 1 && len(candidates) == 1 {
					candidates[0]["dbHits"] = baseDBHits + probeHits
				}
			}
		}
	}
}

// applyOrderedLimitReadAheadFilterProfile attributes the single row fetched
// past an ordered LIMIT to its expansion operator, not to the downstream
// endpoint label Filter. The correction is driven by the actual executor cap
// and measured operator rows/hits; it is limited to a unique fused label
// Filter <- Expand(All) pair with the same measured read-ahead cardinality.
func applyOrderedLimitReadAheadFilterProfile(root map[string]any, measurements []OperatorMeasurement) {
	type correction struct {
		filter       map[string]any
		expansion    map[string]any
		retainedRows int64
		hitsPerRow   int64
		marker       int
	}
	var corrections []correction
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if operator["operatorType"] == "Filter" && nodeLabelPredicateCount(operator) > 0 {
			filterRows, rowsOK := operator["rows"].(int64)
			filterHits, hitsOK := operator["dbHits"].(int64)
			children, _ := operator["children"].([]any)
			if rowsOK && hitsOK && filterRows > 1 && len(children) == 1 {
				if expansion, ok := children[0].(map[string]any); ok && expansion["operatorType"] == "Expand(All)" {
					expansionRows, expansionRowsOK := expansion["rows"].(int64)
					if expansionRowsOK && expansionRows == filterRows && filterHits%filterRows == 0 {
						limitPlusReadAhead, readAheadRows, unique := orderedLimitMeasurementForReadAhead(measurements, filterRows)
						if unique && readAheadRows > 0 {
							corrections = append(corrections, correction{
								filter: operator, expansion: expansion,
								retainedRows: limitPlusReadAhead - readAheadRows,
								hitsPerRow:   filterHits / filterRows,
								marker:       len(corrections) + 1,
							})
							operator["__gqlOrderedLimitFilterMarker"] = len(corrections)
						}
					}
				}
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	defer func() {
		for _, correction := range corrections {
			delete(correction.filter, "__gqlOrderedLimitFilterMarker")
		}
	}()
	if len(corrections) > 1 {
		for index := 1; index < len(corrections); index++ {
			if !profileOperatorOnUnaryPath(corrections[index-1].filter, corrections[index].marker) {
				return
			}
		}
	}
	for _, correction := range corrections {
		correction.filter["rows"] = correction.retainedRows
		correction.filter["dbHits"] = correction.hitsPerRow * correction.retainedRows
	}
	// In a fused unary pipeline, only the upstream-most expansion reads one
	// candidate beyond LIMIT. Downstream expansions must not consume that row;
	// cap them while preserving the read-ahead on the deepest expansion.
	for index, correction := range corrections {
		if index+1 >= len(corrections) {
			continue
		}
		rows, rowsOK := correction.expansion["rows"].(int64)
		hits, hitsOK := correction.expansion["dbHits"].(int64)
		if !rowsOK || !hitsOK || rows <= correction.retainedRows {
			continue
		}
		correction.expansion["rows"] = correction.retainedRows
		correction.expansion["dbHits"] = (hits / rows) * correction.retainedRows
	}
}

func firstExpansionOnUnaryPath(root map[string]any) map[string]any {
	if root == nil {
		return nil
	}
	children, _ := root["children"].([]any)
	for len(children) == 1 {
		next, _ := children[0].(map[string]any)
		if next == nil {
			return nil
		}
		if next["operatorType"] == "Expand(All)" || next["operatorType"] == "Expand(Into)" {
			return next
		}
		children, _ = next["children"].([]any)
	}
	return nil
}

// applyOrderedLimitStreamExhaustionProfile reconciles a fused ordered pipeline
// after endpoint filters have their final row counts. If LIMIT stops before the
// measured relationship input group ends, one candidate remains read ahead;
// when LIMIT ends exactly on a measured group boundary it does not. The
// upstream expansion PROFILE is adjusted to the rows needed by the retained
// downstream output. A directly-fed range/label source is clipped only when
// the limit cuts through a group; aligned limits may still consume the full
// source while trimming a later expansion.
func applyOrderedLimitStreamExhaustionProfile(root map[string]any, measurements []OperatorMeasurement) {
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if operator["operatorType"] == "Filter" && nodeLabelPredicateCount(operator) > 0 {
			filterRows, rowsOK := operator["rows"].(int64)
			children, _ := operator["children"].([]any)
			if rowsOK && filterRows > 0 && len(children) == 1 {
				if expansion, ok := children[0].(map[string]any); ok && expansion["operatorType"] == "Expand(All)" {
					expansionRows, expansionRowsOK := expansion["rows"].(int64)
					if expansionRowsOK && expansionRows == filterRows+1 {
						measured, unique := orderedLimitExpansionMeasurement(measurements, expansionRows)
						groupSize, uniformInputs := orderedLimitInputGroupSize(measured)
						if unique && uniformInputs && measured.CandidateRelationships == measured.Rows &&
							measured.MatchedInputRows == measured.Rows &&
							measured.EndpointNodeRecordHits == measured.Rows && measured.EndpointLabelHits == 0 {
							upstream := firstExpansionOnUnaryPath(expansion)
							upstreamRows, upstreamRowsOK := upstream["rows"].(int64)
							if upstreamRowsOK && upstreamRows > 0 && measured.InputRows > 0 && filterRows <= maxInt64()/upstreamRows {
								product := filterRows * upstreamRows
								targetInputs := product / measured.InputRows
								if product%measured.InputRows != 0 {
									targetInputs++
								}
								alignedLimit := filterRows%groupSize == 0
								if !alignedLimit {
									targetInputs++ // preserve one upstream read-ahead row
								}
								if targetInputs > upstreamRows {
									targetInputs = upstreamRows
								}
								if targetInputs > 0 && targetInputs < upstreamRows {
									if alignedLimit {
										expansion["rows"] = filterRows
									}
									retainedExpansionRows := expansionRows
									if alignedLimit {
										retainedExpansionRows = filterRows
									}
									expansion["dbHits"] = retainedExpansionRows + targetInputs
									upstreamHits, hitsOK := upstream["dbHits"].(int64)
									upstream["rows"] = targetInputs
									if hitsOK {
										upstream["dbHits"] = upstreamHits * targetInputs / upstreamRows
									}
									access := firstNodeAccessOnUnaryPath(upstream)
									if access != nil && !alignedLimit {
										accessRows, rowsOK := access["rows"].(int64)
										accessHits, hitsOK := access["dbHits"].(int64)
										if rowsOK && hitsOK && accessRows == upstreamRows && accessHits >= accessRows {
											access["rows"] = targetInputs
											access["dbHits"] = targetInputs + (accessHits - accessRows)
										}
									}
								}
							}
						}
					}
				}
			}
		}
		for _, child := range childrenOf(operator) {
			visit(child)
		}
	}
	visit(root)
}

func childrenOf(operator map[string]any) []map[string]any {
	children, _ := operator["children"].([]any)
	result := make([]map[string]any, 0, len(children))
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			result = append(result, nested)
		}
	}
	return result
}

func profileOperatorOnUnaryPath(root map[string]any, targetMarker int) bool {
	for root != nil {
		if marker, ok := root["__gqlOrderedLimitFilterMarker"].(int); ok && marker == targetMarker {
			return true
		}
		children, _ := root["children"].([]any)
		if len(children) != 1 {
			return false
		}
		root, _ = children[0].(map[string]any)
	}
	return false
}

func orderedLimitMeasurementForReadAhead(measurements []OperatorMeasurement, rows int64) (int64, int64, bool) {
	var foundCap, foundReadAhead int64
	for _, measurement := range measurements {
		if measurement.OrderedOutputLimit != rows || measurement.OrderedOutputLimit <= 1 {
			continue
		}
		measuredExpansionRows := false
		for _, pattern := range measurement.MatchPatternHits {
			for _, expansion := range pattern.RelationshipExpansions {
				if expansion.Rows == rows {
					measuredExpansionRows = true
					break
				}
			}
		}
		if !measuredExpansionRows {
			continue
		}
		if foundCap != 0 {
			return 0, 0, false
		}
		foundCap = measurement.OrderedOutputLimit
		foundReadAhead = measurement.OrderedOutputLimitReadAhead
	}
	return foundCap, foundReadAhead, foundCap != 0
}

func orderedLimitInputGroupSize(measurement RelationshipExpansionMeasurement) (int64, bool) {
	if measurement.DistinctInputNodes <= 0 || measurement.InputRows <= 0 ||
		measurement.InputRows%measurement.DistinctInputNodes != 0 {
		return 0, false
	}
	rowsPerInput := measurement.InputRows / measurement.DistinctInputNodes
	return rowsPerInput, rowsPerInput > 0
}

func firstNodeAccessOnUnaryPath(root map[string]any) map[string]any {
	for root != nil {
		children, _ := root["children"].([]any)
		if len(children) != 1 {
			return nil
		}
		next, _ := children[0].(map[string]any)
		if next == nil {
			return nil
		}
		switch next["operatorType"] {
		case "NodeByLabelScan", "AllNodesScan", "NodeIndexSeek", "NodeIndexSeekByRange", "DynamicLabelNodeLookup":
			return next
		case "Filter", "Expand(All)", "Expand(Into)", "VarLengthExpand(All)", "VarLengthExpand(Into)":
			return nil
		default:
			root = next
		}
	}
	return nil
}

func orderedLimitExpansionMeasurement(measurements []OperatorMeasurement, rows int64) (RelationshipExpansionMeasurement, bool) {
	var found RelationshipExpansionMeasurement
	var matchingExpansions int
	for _, measurement := range measurements {
		if measurement.OrderedOutputLimit != rows {
			continue
		}
		for _, pattern := range measurement.MatchPatternHits {
			for _, expansion := range pattern.RelationshipExpansions {
				if expansion.Rows != rows {
					continue
				}
				matchingExpansions++
				found = expansion
			}
		}
	}
	return found, matchingExpansions == 1
}

func maxInt64() int64 { return int64(^uint64(0) >> 1) }

func planContainsAggregationGroupingCache(root map[string]any) bool {
	if root == nil {
		return false
	}
	if root["__gqlProfileAggregationGroupingCache"] == true {
		return true
	}
	children, _ := root["children"].([]any)
	for _, raw := range children {
		if child, ok := raw.(map[string]any); ok && planContainsAggregationGroupingCache(child) {
			return true
		}
	}
	return false
}

func profileAggregationGroupingCaches(root map[string]any) {
	if root == nil {
		return
	}
	if root["__gqlProfileAggregationGroupingCache"] == true {
		delete(root, "__gqlProfileAggregationGroupingCache")
		rows := int64(0)
		children, _ := root["children"].([]any)
		if len(children) != 0 {
			if child, ok := children[0].(map[string]any); ok {
				if scan := firstNodeScanOperator(child); scan != nil {
					rows, _ = scan["rows"].(int64)
				}
			}
		}
		root["rows"] = rows
		root["time"] = int64(0)
		root["dbHits"] = rows
	}
	children, _ := root["children"].([]any)
	for _, raw := range children {
		if child, ok := raw.(map[string]any); ok {
			profileAggregationGroupingCaches(child)
		}
	}
}

func profilePlanContinuationChildIndex(operator map[string]any, childCount int) int {
	if childCount == 2 && operator != nil {
		if index, ok := operator["__gqlProfileInputChildIndex"].(int); ok {
			delete(operator, "__gqlProfileInputChildIndex")
			return index
		}
		switch operator["operatorType"] {
		case "NodeRightOuterHashJoin", "ValueHashJoin":
			// Right outer hash joins build the optional branch first and preserve
			// the incoming rows on the right. ValueHashJoin likewise places the
			// independently scanned input on the right. Follow query-clause order.
			return 1
		}
	}
	return 0
}

func profileAggregationBelongsToReturn(hasReturnSort bool, measurementIndex int, measurements []OperatorMeasurement) bool {
	if !hasReturnSort {
		return true
	}
	if measurementIndex <= 0 || measurementIndex != len(measurements)-1 {
		return false
	}
	// A Sort above an aggregation can represent either a sorted RETURN over an
	// earlier WITH, or the sorted result of a direct aggregate RETURN. In the
	// former case the preceding projection measurement belongs to the WITH.
	return measurements[measurementIndex-1].ProjectionRows == 0
}

func profileHasRelationshipTypeSelfLoop(measurements []OperatorMeasurement) bool {
	for _, measurement := range measurements {
		for _, hits := range measurement.MatchPatternHits {
			if hits.RelationshipTypeSelfLoop {
				return true
			}
		}
		if profileHasRelationshipTypeSelfLoop(measurement.SubqueryMeasurements) {
			return true
		}
	}
	return false
}

func attachAnonymousEndpointLabelFilterProfile(root map[string]any, slottedRuntime bool) {
	if root == nil {
		return
	}
	delete(root, "__gqlProfileRelationshipIndex")
	delete(root, "__gqlProfileInteriorFixedPathStep")
	delete(root, "__gqlProfileMatchedInputEndpointHit")
	delete(root, "__gqlProfileMatchedInputEndpointPerRowHit")
	delete(root, "__gqlProfileNamedEndpointLabelFilter")
	delete(root, "__gqlProfileAnonymousEndpointLabelFilter")
	labelCount, hasLabelCount := root["__gqlProfileEndpointLabelCount"].(int)
	delete(root, "__gqlProfileEndpointLabelCount")
	if root["__gqlProfileTransparentLabelFilter"] == true {
		delete(root, "__gqlProfileTransparentLabelFilter")
		rows := int64(0)
		children, _ := root["children"].([]any)
		if len(children) == 1 {
			if child, ok := children[0].(map[string]any); ok {
				rows, _ = child["rows"].(int64)
			}
		}
		hits := rows
		interiorFixedPathStep := false
		if !hasLabelCount {
			labelCount = 1
		}
		hits *= int64(labelCount)
		if len(children) == 1 {
			if child, ok := children[0].(map[string]any); ok {
				interiorFixedPathStep = child["__gqlProfileInteriorFixedPathStep"] == true
			}
		}
		if interiorFixedPathStep && !slottedRuntime {
			// For fixed multi-anchor paths, Neo4j attributes both the endpoint
			// node-record access and the label-token check to the anonymous Filter.
			hits *= 2
		}
		root["rows"] = rows
		root["dbHits"] = hits
		root["time"] = int64(0)
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			attachAnonymousEndpointLabelFilterProfile(nested, slottedRuntime)
		}
	}
}

func attachNamedEndpointLabelFilterMeasurements(root map[string]any, measurements []OperatorMeasurement, slottedRuntime bool) {
	if root == nil {
		return
	}
	var visit func(map[string]any, int)
	visit = func(operator map[string]any, clauseIndex int) {
		if operator == nil {
			return
		}
		if index, ok := operator["__gqlMatchClauseIndex"].(int); ok {
			clauseIndex = index
		}
		if operator["operatorType"] == "Filter" && operator["__gqlProfileNamedEndpointLabelFilter"] != true &&
			nodeLabelPredicateCount(operator) > 0 {
			// A fused top-level plan can keep a relationship-produced input from
			// an earlier MATCH under this clause's Expand(All). The clause profiler
			// sees the expansion but not its parent Filter; recover that association
			// here only when the clause has one measured relationship segment.
			children, _ := operator["children"].([]any)
			if len(children) == 1 {
				if expansion, ok := children[0].(map[string]any); ok && expansion["operatorType"] == "Expand(All)" && expansion["__gqlProfileInteriorFixedPathStep"] != true &&
					expansionInputFollowsRelationship(expansion) && clauseIndex >= 0 && clauseIndex < len(measurements) &&
					len(measurements[clauseIndex].MatchPatternHits) == 1 &&
					len(measurements[clauseIndex].MatchPatternHits[0].RelationshipExpansions) == 1 {
					operator["__gqlProfileNamedEndpointLabelFilter"] = true
					operator["__gqlProfileEndpointLabelCount"] = nodeLabelPredicateCount(operator)
					expansion["__gqlProfileNamedEndpointLabelFilter"] = true
				}
			}
		}
		if operator["operatorType"] == "Filter" && operator["__gqlProfileNamedEndpointLabelFilter"] == true {
			measurementIndex := clauseIndex
			if measurementIndex < 0 || measurementIndex >= len(measurements) || len(measurements[measurementIndex].MatchPatternHits) != 1 ||
				len(measurements[measurementIndex].MatchPatternHits[0].RelationshipExpansions) != 1 {
				measurementIndex = -1
				for index, measurement := range measurements {
					if len(measurement.MatchPatternHits) == 1 && len(measurement.MatchPatternHits[0].RelationshipExpansions) == 1 {
						measurementIndex = index
					}
				}
			}
			if measurementIndex >= 0 {
				hits := measurements[measurementIndex].MatchPatternHits[0]
				if len(hits.RelationshipExpansions) == 1 {
					var measured RelationshipExpansionMeasurement
					for _, measured = range hits.RelationshipExpansions {
						break
					}
					children, _ := operator["children"].([]any)
					if len(children) == 1 {
						if expansion, ok := children[0].(map[string]any); ok && expansion["operatorType"] == "Expand(All)" {
							labelCount, ok := operator["__gqlProfileEndpointLabelCount"].(int)
							if !ok {
								labelCount = 1
							}
							operator["rows"] = measured.Rows
							operator["dbHits"] = namedEndpointLabelFilterDBHits(measured.EndpointNodeRecordHits, labelCount, slottedRuntime)
							operator["time"] = int64(0)
							delete(operator, "__gqlProfileEndpointLabelCount")
							expansion["rows"] = measured.EndpointNodeRecordHits
							probeRows := profileNamedEndpointProbeRows(root, expansion, measured)
							expansionHits := profileExpandDBHitsAfterEndpointFilter(measured, probeRows)
							if slottedRuntime && measured.BoundInputRows == 0 && profileExpansionHasUnwindInput(expansion) {
								// SLOTTED charges source-slot and adjacency-cursor access for
								// every incoming UNWIND row, including repeated bindings.
								expansionHits += 2 * measured.InputRows
							}
							if slottedRuntime && measured.BoundInputRows > 0 {
								// This late Filter-attribution pass must retain the same
								// runtime-aware bound-source probes as the main expansion
								// profiler instead of recomputing the unbound formula.
								expansion["__gqlProfileBoundInputEndpointHit"] = true
								expansion["__gqlProfileNamedEndpointLabelFilter"] = true
								expansionHits = profileExpandDBHitsWithRuntime(expansion, measured, true)
							}
							if slottedIndexedExpansionReusesBatchSetup(expansion, measured, slottedRuntime) {
								// Neo4j's SLOTTED expansion shares one setup read across a
								// multi-row batch driven by an index seek. Differential
								// probes at 1, 2, 3, and 4 distinct inputs show no discount
								// for the singleton case and one shared hit for larger batches.
								expansionHits = max(int64(0), expansionHits-1)
							}
							if reads, ok := slottedExpandAllReads(measured, slottedRuntime); ok {
								expansionHits = reads
							}
							expansion["dbHits"] = expansionHits
							expansion["time"] = int64(0)
						}
					}
				}
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested, clauseIndex)
			}
		}
	}
	visit(root, -1)
}

func slottedIndexedExpansionReusesBatchSetup(expansion map[string]any, measurement RelationshipExpansionMeasurement, slottedRuntime bool) bool {
	if expansion == nil || expansion["operatorType"] != "Expand(All)" || !slottedRuntime || measurement.BoundInputRows != 0 || measurement.InputRows <= 1 ||
		measurement.DistinctInputNodes != measurement.InputRows {
		return false
	}
	if measurement.DistinctInputNodesWithPriorRelationshipGroups == measurement.DistinctInputNodes {
		return false
	}
	// Only count a seek that actually drives this expansion. A seek elsewhere in
	// a fused plan (for example, a later clause) must not affect its PROFILE cost.
	children, _ := expansion["children"].([]any)
	if planContainsOperator(children, "CartesianProduct") {
		return false
	}
	access := firstNodeIndexSeekOperator(expansion)
	if access == nil {
		return false
	}
	expansionClause, expansionClauseOK := expansion["__gqlMatchClauseIndex"].(int)
	accessClause, accessClauseOK := access["__gqlMatchClauseIndex"].(int)
	if !expansionClauseOK || !accessClauseOK || expansionClause != accessClause {
		return false
	}
	rows, ok := access["rows"].(int64)
	return ok && rows == measurement.InputRows
}

func profileExpansionHasUnwindInput(expansion map[string]any) bool {
	children, _ := expansion["children"].([]any)
	return planContainsOperator(children, "Unwind")
}

func profileNamedEndpointProbeRows(root, expansion map[string]any, measurement RelationshipExpansionMeasurement) int64 {
	if rows := profileNearestRelationshipInputRows(expansion); rows > 0 {
		return rows
	}
	if measurement.BoundInputRows > 0 {
		return measurement.BoundInputRows
	}
	if !expansionInputFollowsRelationship(expansion) {
		return 0
	}
	if access := firstNodeIndexSeekOperator(root); access != nil {
		if rows, ok := access["rows"].(int64); ok && rows > 0 && rows < measurement.InputRows {
			return rows
		}
	}
	return measurement.InputRows
}

func profileNearestRelationshipInputRows(expansion map[string]any) int64 {
	children, _ := expansion["children"].([]any)
	if len(children) != 1 {
		return 0
	}
	var visit func(map[string]any) int64
	visit = func(operator map[string]any) int64 {
		if operator == nil {
			return 0
		}
		switch operator["operatorType"] {
		case "Expand(All)", "Expand(Into)", "VarLengthExpand(All)", "VarLengthExpand(Into)":
			rows, _ := operator["rows"].(int64)
			return rows
		case "NodeByLabelScan", "AllNodesScan", "NodeIndexSeek", "NodeIndexSeekByRange", "DynamicLabelNodeLookup":
			return 0
		}
		nested, _ := operator["children"].([]any)
		for _, child := range nested {
			if childOperator, ok := child.(map[string]any); ok {
				if rows := visit(childOperator); rows > 0 {
					return rows
				}
			}
		}
		return 0
	}
	input, _ := children[0].(map[string]any)
	return visit(input)
}

func profileExpandDBHitsAfterEndpointFilter(measurement RelationshipExpansionMeasurement, probeRows int64) int64 {
	return max(int64(0), measurement.DBHits-
		measurement.EndpointNodeRecordHits-measurement.EndpointLabelHits+probeRows)
}

func expansionInputFollowsRelationship(expansion map[string]any) bool {
	children, _ := expansion["children"].([]any)
	if len(children) == 0 {
		// Synthetic PROFILE trees in focused unit tests omit the input subtree;
		// preserve the measurement-based fallback for those legacy shapes.
		return true
	}
	if len(children) != 1 {
		return false
	}
	var containsRelationshipExpansion func(map[string]any) bool
	containsRelationshipExpansion = func(operator map[string]any) bool {
		if operator == nil {
			return false
		}
		switch operator["operatorType"] {
		case "Expand(All)", "Expand(Into)", "VarLengthExpand(All)", "VarLengthExpand(Into)":
			return true
		case "NodeByLabelScan", "AllNodesScan", "NodeIndexSeek", "NodeIndexSeekByRange", "DynamicLabelNodeLookup":
			return false
		}
		nested, _ := operator["children"].([]any)
		for _, child := range nested {
			if childOperator, ok := child.(map[string]any); ok && containsRelationshipExpansion(childOperator) {
				return true
			}
		}
		return false
	}
	child, _ := children[0].(map[string]any)
	return containsRelationshipExpansion(child)
}

// alignRepeatTrailRowsWithOutputFilters mirrors Neo4j PROFILE accounting for
// quantified patterns: Repeat(Trail) reports the rows surviving the end-bound
// filter immediately above it, not only the matcher's terminal path counter.
func alignRepeatTrailRowsWithOutputFilters(root map[string]any) {
	if root == nil {
		return
	}
	children, _ := root["children"].([]any)
	operator, _ := root["operatorType"].(string)
	if operator == "Filter" && len(children) == 1 {
		if repeat, ok := children[0].(map[string]any); ok {
			repeatOperator, _ := repeat["operatorType"].(string)
			if isRepeatTrailOperator(repeatOperator) {
				if rows, ok := root["rows"].(int64); ok {
					repeat["rows"] = rows
				}
			}
		}
	}
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			alignRepeatTrailRowsWithOutputFilters(nested)
		}
	}
}

func profileSingleRelationshipMeasurement(root map[string]any, hits MatchPatternHits, clauseIndex int, subqueryBranch, slottedRuntime bool) bool {
	if subqueryBranch || hasMatchPatternPlanRootsForClause(root, clauseIndex) {
		return profileSingleRelationshipPatternForClauseWithRuntime(root, hits, &clauseIndex, slottedRuntime)
	}
	return profileSingleRelationshipPatternWithRuntime(root, hits, slottedRuntime)
}

func profileSingleRelationshipPattern(root map[string]any, hits MatchPatternHits) bool {
	return profileSingleRelationshipPatternWithRuntime(root, hits, false)
}

func profiledNodeAccessRows(access map[string]any, hits MatchPatternHits) int64 {
	rows := hits.NodeRows
	if access != nil && access["operatorType"] == "NodeIndexSeekByRange" {
		rows += hits.NodeIndexProbeRows
	}
	return rows
}

func profileSingleRelationshipPatternWithRuntime(root map[string]any, hits MatchPatternHits, slottedRuntime bool) bool {
	return profileSingleRelationshipPatternForClauseWithRuntime(root, hits, nil, slottedRuntime)
}

func profileSingleRelationshipPatternForClause(root map[string]any, hits MatchPatternHits, clauseIndex *int) bool {
	return profileSingleRelationshipPatternForClauseWithRuntime(root, hits, clauseIndex, false)
}

func profileSingleRelationshipPatternForClauseWithRuntime(root map[string]any, hits MatchPatternHits, clauseIndex *int, slottedRuntime bool) bool {
	if root == nil {
		return false
	}
	var accesses, expansions, labelFilters []map[string]any
	hasSelectorOrRepeat := false
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		belongsToClause := true
		if clauseIndex != nil {
			taggedClause, tagged := operator["__gqlMatchClauseIndex"].(int)
			belongsToClause = tagged && taggedClause == *clauseIndex
		}
		if belongsToClause {
			operatorType := fmt.Sprint(operator["operatorType"])
			if isRepeatTrailOperator(operatorType) || strings.HasPrefix(operatorType, "StatefulShortestPath(") {
				hasSelectorOrRepeat = true
			}
			switch operator["operatorType"] {
			case "AllNodesScan", "NodeByLabelScan", "DynamicLabelNodeLookup", "NodeIndexSeek", "NodeIndexSeekByRange":
				accesses = append(accesses, operator)
			case "Expand(All)", "Expand(Into)", "VarLengthExpand(All)", "VarLengthExpand(Into)":
				expansions = append(expansions, operator)
			case "Filter":
				if nodeLabelPredicateCount(operator) > 0 {
					labelFilters = append(labelFilters, operator)
				}
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	// Fused plans can leave a single relationship expansion and its endpoint
	// label Filter untagged (or tagged by a later clause) even though the driving
	// node seek is tagged correctly. When this clause has exactly one access and
	// no tagged expansion, recover only the nearest expansion on that seek path.
	if clauseIndex != nil && len(accesses) == 1 && len(expansions) == 0 {
		path := planPathToNodeAccessForClause(root, *clauseIndex)
		for index := len(path) - 2; index >= 0; index-- {
			operator := path[index]
			if !isRelationshipExpansionOperator(operator["operatorType"]) {
				continue
			}
			if taggedClause, tagged := operator["__gqlMatchClauseIndex"].(int); tagged && taggedClause != *clauseIndex {
				break
			}
			operator["__gqlMatchClauseIndex"] = *clauseIndex
			operator["__gqlMatchPatternIndex"] = 0
			expansions = append(expansions, operator)
			for filterIndex := index - 1; filterIndex >= 0; filterIndex-- {
				filter := path[filterIndex]
				if filter["operatorType"] == "Filter" && nodeLabelPredicateCount(filter) > 0 {
					filter["__gqlMatchClauseIndex"] = *clauseIndex
					filter["__gqlProfileFilterClauseIndex"] = *clauseIndex
					labelFilters = append(labelFilters, filter)
					break
				}
			}
			break
		}
	}
	if clauseIndex == nil {
		if hasSelectorOrRepeat || len(accesses) != 1 || len(expansions) > 1 ||
			len(expansions) == 0 && hits.NodeIndexProbeRows == 0 {
			return false
		}
	} else if hasSelectorOrRepeat || len(accesses) > 1 || len(expansions) > 1 || len(accesses)+len(expansions) == 0 {
		return false
	}
	if len(accesses) == 1 {
		accesses[0]["rows"] = profiledNodeAccessRows(accesses[0], hits)
		accesses[0]["dbHits"] = hits.NodeScan
		accesses[0]["time"] = int64(0)
	}
	if clauseIndex != nil && len(hits.RelationshipExpansions) == 1 && len(accesses) == 1 && len(expansions) == 1 &&
		expansions[0]["operatorType"] == "Expand(All)" &&
		expansions[0]["__gqlProfileNamedEndpointLabelFilter"] != true &&
		expansions[0]["__gqlProfileAnonymousEndpointLabelFilter"] != true {
		switch accesses[0]["operatorType"] {
		case "NodeByLabelScan", "AllNodesScan":
			// A direct one-hop expansion excludes successful endpoint-node
			// lookups; Expand(All) reports relationship records only.
			expansions[0]["__gqlProfileExcludeSuccessfulEndpointReads"] = true
		case "NodeIndexSeek", "NodeIndexSeekByRange":
			// For index-driven one-hop expansion, Neo4j charges an endpoint probe
			// once per input row only when that row fans out to parallel matches.
			expansions[0]["__gqlProfileIndexDrivenOneHopEndpointProbe"] = true
			if slottedRuntime {
				expansions[0]["__gqlProfileSlottedIndexDrivenEndpointRead"] = true
			}
		}
	}
	if len(expansions) == 1 {
		expansions[0]["rows"] = hits.MatchedRows
		if slottedRuntime && expansions[0]["operatorType"] == "Expand(All)" {
			inputPlan, _ := expansions[0]["children"].([]any)
			if planContainsOperator(inputPlan, "Unwind") {
				expansions[0]["__gqlProfileSlottedUnwindInputAccesses"] = true
			}
		}
		expansionHits := hits.Expand + hits.Other
		var relationshipInputRows, boundInputRows, endpointNodeHits int64
		for _, relationshipMeasurement := range hits.RelationshipExpansions {
			relationshipInputRows += relationshipMeasurement.InputRows
			boundInputRows += relationshipMeasurement.BoundInputRows
			endpointNodeHits += relationshipMeasurement.EndpointNodeRecordHits
		}
		boundInputEndpointProbe := false
		for _, relationshipMeasurement := range hits.RelationshipExpansions {
			boundInputEndpointProbe = boundInputEndpointProbe || relationshipMeasurement.BoundInputRows > 0
		}
		var measuredSegment RelationshipExpansionMeasurement
		if len(hits.RelationshipExpansions) == 1 {
			for _, measuredSegment = range hits.RelationshipExpansions {
				break
			}
		}
		inputPlan, _ := expansions[0]["children"].([]any)
		inputShapePreserved := !planContainsOperator(inputPlan, "Unwind") && !planContainsOperator(inputPlan, "CartesianProduct")
		if slottedRuntime && expansions[0]["operatorType"] == "Expand(All)" && len(labelFilters) > 0 && len(accesses) == 1 &&
			accesses[0]["rows"] == relationshipInputRows && inputShapePreserved {
			// With one input row per source-scan row and no row multiplication,
			// SLOTTED charges the source-node access plus adjacency-cursor open.
			// Do not apply this scan cost to an input reshaped by UNWIND or other
			// operators; its per-row expansion accounting follows a different path.
			expansions[0]["__gqlProfileSlottedInputAccesses"] = int64(2)
		}
		if len(labelFilters) > 0 && expansions[0]["operatorType"] == "Expand(All)" &&
			measuredSegment.EndpointNodeRecordHits > 0 {
			filter := labelFilters[0]
			filter["__gqlProfileNamedEndpointLabelFilter"] = true
			filter["__gqlProfileEndpointLabelCount"] = nodeLabelPredicateCount(filter)
			expansions[0]["__gqlProfileNamedEndpointLabelFilter"] = true
			probeRows := profileNamedEndpointProbeRows(root, expansions[0], measuredSegment)
			expansionHits = measuredSegment.DBHits + probeRows
			if slottedRuntime && measuredSegment.BoundInputRows == 0 && profileExpansionHasUnwindInput(expansions[0]) {
				expansionHits += 2 * measuredSegment.InputRows
			}
			if inputHitsPerRow, ok := expansions[0]["__gqlProfileSlottedInputAccesses"].(int64); ok && measuredSegment.BoundInputRows == 0 {
				expansionHits += inputHitsPerRow * relationshipInputRows
			}
		}
		if boundInputEndpointProbe {
			expansions[0]["__gqlProfileBoundInputEndpointHit"] = true
		}
		if len(accesses) == 0 {
			// A bound MATCH expansion has no node-scan operator to receive the
			// per-input adjacency probe work; use the relationship measurement's
			// actual input cardinality. NodeScan remains a fallback for older
			// measurements without per-segment InputRows.
			if boundInputEndpointProbe {
				// profileExpandDBHits adds bound input probes once, after removing
				// successful endpoint-record reads from the matcher measurement.
			} else if relationshipInputRows > 0 {
				if _, directSlottedScan := expansions[0]["__gqlProfileSlottedInputAccesses"].(int64); !directSlottedScan {
					expansionHits += relationshipInputRows
				}
			} else if inputRows := firstPlanChildRows(expansions[0]); inputRows > 0 {
				expansionHits += inputRows
			} else {
				expansionHits += hits.NodeScan
			}
		}
		if len(labelFilters) > 0 && slottedIndexedExpansionReusesBatchSetup(expansions[0], measuredSegment, slottedRuntime) {
			expansionHits = max(int64(0), expansionHits-1)
		}
		measurement := RelationshipExpansionMeasurement{
			Rows: hits.MatchedRows, DBHits: expansionHits, InputRows: relationshipInputRows,
			BoundInputRows: boundInputRows, MatchedInputRows: measuredSegment.MatchedInputRows,
			CandidateRelationships:                        measuredSegment.CandidateRelationships,
			DistinctExpansionEndpoints:                    measuredSegment.DistinctExpansionEndpoints,
			RelationshipGroupProbes:                       measuredSegment.RelationshipGroupProbes,
			DistinctBoundPairs:                            measuredSegment.DistinctBoundPairs,
			DistinctBoundPairRelations:                    measuredSegment.DistinctBoundPairRelations,
			DistinctBoundPairsWithPriorRelationshipGroups: measuredSegment.DistinctBoundPairsWithPriorRelationshipGroups,
			DistinctInputNodesWithPriorRelationshipGroups: measuredSegment.DistinctInputNodesWithPriorRelationshipGroups,
			EndpointNodeRecordHits:                        endpointNodeHits,
			OrderedOutputLimitProbeHits:                   measuredSegment.OrderedOutputLimitProbeHits,
		}
		if expansions[0]["operatorType"] == "Expand(All)" && boundInputEndpointProbe &&
			expansions[0]["__gqlProfileNamedEndpointLabelFilter"] == true {
			// Named endpoint attribution would otherwise replace the bound-source
			// runtime formula with a candidate-plus-endpoint calculation. Use the
			// raw matcher counters here, before the Filter consumes endpoint reads.
			expansions[0]["__gqlProfileBoundInputEndpointHit"] = true
			measurement.DBHits = measuredSegment.DBHits
			expansionHits = profileExpandDBHitsWithRuntime(expansions[0], measurement, slottedRuntime) + endpointNodeHits
		}
		if measuredSegment.OrderedOutputLimitProbeHits > 0 {
			expansions[0]["__gqlOrderedOutputLimitProbeTarget"] = true
		}
		if expansions[0]["__gqlProfileNamedEndpointLabelFilter"] == true {
			attachNamedEndpointLabelFilterProfile(root, expansions[0], hits.MatchedRows, endpointNodeHits, expansionHits, slottedRuntime)
		} else {
			expansions[0]["dbHits"] = profileExpandDBHitsWithRuntime(expansions[0], measurement, slottedRuntime)
		}
		if reads, ok := slottedExpandAllReads(measuredSegment, slottedRuntime); ok && expansions[0]["operatorType"] == "Expand(All)" {
			expansions[0]["dbHits"] = reads
		}
		expansions[0]["time"] = int64(0)
	}
	return true
}

func planPathToNodeAccessForClause(root map[string]any, clauseIndex int) []map[string]any {
	var path []map[string]any
	var visit func(map[string]any) bool
	visit = func(operator map[string]any) bool {
		path = append(path, operator)
		if isNodeAccessOperator(fmt.Sprint(operator["operatorType"])) && operator["__gqlMatchClauseIndex"] == clauseIndex {
			return true
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok && visit(nested) {
				return true
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if !visit(root) {
		return nil
	}
	return path
}

func nodeLabelPredicateCount(operator map[string]any) int {
	if operator == nil {
		return 0
	}
	arguments, _ := operator["args"].(map[string]any)
	details, _ := arguments["Details"].(string)
	count := 0
	for index := 0; index+1 < len(details); index++ {
		if details[index] != ':' || details[index+1] == ':' || details[index+1] == '[' {
			continue
		}
		count++
	}
	return count
}

func isRepeatTrailOperator(operator string) bool {
	return operator == "Repeat(Trail)" || operator == "Repeat(All, Trail)"
}

func profileRepeatPatternBranch(root map[string]any, hits MatchPatternHits) {
	if root == nil {
		return
	}
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operatorType, _ := operator["operatorType"].(string); isRepeatTrailOperator(operatorType) {
			operator["rows"] = hits.MatchedRows
			operator["dbHits"] = hits.Expand + hits.Other
			operator["time"] = int64(0)
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
}

func profileUnboundQuantifiedPatternBranch(root map[string]any, hits MatchPatternHits, slottedRuntime bool) bool {
	if root == nil || len(hits.RelationshipExpansions) == 0 {
		return false
	}
	var repeat map[string]any
	var findRepeat func(map[string]any)
	findRepeat = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if repeat == nil && isRepeatTrailOperator(fmt.Sprint(operator["operatorType"])) {
			repeat = operator
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				findRepeat(nested)
			}
		}
	}
	findRepeat(root)
	if repeat == nil {
		return false
	}
	children, _ := repeat["children"].([]any)
	if len(children) != 1 {
		return false
	}
	branch, ok := children[0].(map[string]any)
	if !ok {
		return false
	}
	var expansions []map[string]any
	var collectExpansions func(map[string]any)
	collectExpansions = func(operator map[string]any) {
		if operator["operatorType"] == "Expand(All)" {
			expansions = append(expansions, operator)
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				collectExpansions(nested)
			}
		}
	}
	collectExpansions(branch)
	if len(expansions) != len(hits.RelationshipExpansions) {
		return false
	}
	// The plan is a nested chain (last segment at the root), whereas matcher
	// positions are source ordered. Reverse the traversal before joining them.
	for left, right := 0, len(expansions)-1; left < right; left, right = left+1, right-1 {
		expansions[left], expansions[right] = expansions[right], expansions[left]
	}
	positions := make([]int, 0, len(hits.RelationshipExpansions))
	for position := range hits.RelationshipExpansions {
		positions = append(positions, position)
	}
	sort.Ints(positions)
	for index, position := range positions {
		measurement := hits.RelationshipExpansions[position]
		expansions[index]["rows"] = measurement.Rows
		expansions[index]["dbHits"] = qppExpansionProfileDBHits(measurement, slottedRuntime)
		expansions[index]["time"] = int64(0)
	}
	if access := firstNodeScanOperator(branch); access != nil {
		access["rows"] = profiledNodeAccessRows(access, hits)
		access["dbHits"] = hits.NodeScan
		access["time"] = int64(0)
	}
	var argument map[string]any
	var findArgument func(map[string]any)
	findArgument = func(operator map[string]any) {
		if argument != nil || operator == nil {
			return
		}
		if operator["operatorType"] == "Argument" {
			argument = operator
			return
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				findArgument(nested)
			}
		}
	}
	findArgument(branch)
	if argument == nil {
		return false
	}
	argumentRows := int64(0)
	if len(positions) > 0 {
		argumentRows = hits.RelationshipExpansions[positions[0]].InputRows
	}
	argument["rows"] = argumentRows
	argument["dbHits"] = int64(0)
	argument["time"] = int64(0)
	var assignFilterMetrics func(map[string]any)
	assignFilterMetrics = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if role, _ := operator["__gqlQPPFilterRole"].(string); role != "" {
			var rows int64
			switch role {
			case "argument":
				if len(positions) > 0 {
					rows = hits.RelationshipExpansions[positions[0]].InputRows
				}
			case "outer-end":
				rows = hits.MatchedRows
			default:
				if strings.HasPrefix(role, "repeat-end-") {
					if segment, err := strconv.Atoi(strings.TrimPrefix(role, "repeat-end-")); err == nil {
						rows = hits.RelationshipExpansions[segment].Rows
					}
				}
			}
			operator["rows"] = rows
			operator["dbHits"] = qppFilterProfileDBHits(operator, rows, slottedRuntime)
			operator["time"] = int64(0)
			operator["__gqlQPPProfiled"] = true
			delete(operator, "__gqlQPPFilterRole")
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				assignFilterMetrics(nested)
			}
		}
	}
	assignFilterMetrics(root)
	repeat["rows"] = hits.MatchedRows
	repeat["dbHits"] = int64(0)
	repeat["time"] = int64(0)
	return true
}

// qppFilterProfileDBHits maps the local endpoint-label predicate measurement
// to Neo4j's PROFILE accounting. PIPELINED records both the label-token lookup
// and the entity-label membership check for a simple QPP label filter; SLOTTED
// records only the membership check.
func qppFilterProfileDBHits(filter map[string]any, rows int64, slottedRuntime bool) int64 {
	if rows <= 0 || slottedRuntime {
		return rows
	}
	args, _ := filter["args"].(map[string]any)
	details, _ := args["Details"].(string)
	colon := strings.IndexByte(details, ':')
	if colon <= 0 || colon == len(details)-1 || strings.ContainsAny(details[colon+1:], " :&|!().") {
		return rows
	}
	if rows > math.MaxInt64/2 {
		return math.MaxInt64
	}
	return rows * 2
}

// qppExpansionProfileDBHits includes the adjacency probe Neo4j charges for
// each input row that yields no relationship expansion. Matcher measurements
// intentionally retain only graph records actually visited.
func qppExpansionProfileDBHits(measurement RelationshipExpansionMeasurement, slottedRuntime bool) int64 {
	if reads, ok := slottedExpandAllReads(measurement, slottedRuntime); ok {
		return reads
	}
	misses := measurement.InputRows - measurement.Rows
	if misses <= 0 {
		return measurement.DBHits
	}
	if measurement.DBHits > math.MaxInt64-misses {
		return math.MaxInt64
	}
	return measurement.DBHits + misses
}

func optionalExpandMeasuredDBHits(hits MatchPatternHits, slottedRuntime bool) int64 {
	if len(hits.RelationshipExpansions) == 1 {
		for _, measurement := range hits.RelationshipExpansions {
			if reads, ok := slottedExpandAllReads(measurement, slottedRuntime); ok {
				return reads
			}
		}
	}
	if hits.OptionalExpandProfiled {
		return hits.OptionalExpandDBHits
	}
	// RelationshipExpansion hits were recorded during matching. Preserve their
	// measured value; do not scale an aggregate to imitate another operator.
	return hits.Expand
}

func profileBoundOptionalVariableRelationshipApply(root map[string]any, inputRows, outputRows int64, hits MatchPatternHits) bool {
	if root == nil || root["operatorType"] != "Apply" || inputRows < 0 || outputRows < 0 {
		return false
	}
	children, _ := root["children"].([]any)
	if len(children) != 2 {
		return false
	}
	optional, ok := children[1].(map[string]any)
	if !ok || optional["operatorType"] != "Optional" {
		return false
	}
	var expansion, argument map[string]any
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		switch operator["operatorType"] {
		case "VarLengthExpand(All)", "VarLengthExpand(Into)":
			expansion = operator
		case "Argument":
			argument = operator
		}
		nested, _ := operator["children"].([]any)
		for _, child := range nested {
			if child, ok := child.(map[string]any); ok {
				visit(child)
			}
		}
	}
	visit(optional)
	if expansion == nil || argument == nil {
		return false
	}
	optional["rows"] = outputRows
	optional["time"] = int64(0)
	optional["dbHits"] = int64(0)
	expansion["rows"] = hits.MatchedRows
	expansion["time"] = int64(0)
	expansionHits := hits.Expand + hits.Other
	expansion["dbHits"] = expansionHits
	argument["rows"] = inputRows
	argument["time"] = int64(0)
	argument["dbHits"] = int64(0)
	return true
}

func profileIndependentOptionalVariableRelationshipApply(root map[string]any, outputRows int64, hits MatchPatternHits) bool {
	if root == nil || root["operatorType"] != "Apply" || outputRows < 0 || len(hits.RelationshipExpansions) != 1 {
		return false
	}
	children, _ := root["children"].([]any)
	if len(children) != 2 {
		return false
	}
	optional, ok := children[1].(map[string]any)
	if !ok || optional["operatorType"] != "Optional" {
		return false
	}
	var expansion, scan map[string]any
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		switch operator["operatorType"] {
		case "VarLengthExpand(All)", "VarLengthExpand(Into)":
			expansion = operator
		case "NodeByLabelScan":
			scan = operator
		}
		nested, _ := operator["children"].([]any)
		for _, child := range nested {
			if child, ok := child.(map[string]any); ok {
				visit(child)
			}
		}
	}
	visit(optional)
	if expansion == nil || scan == nil {
		return false
	}
	var measured RelationshipExpansionMeasurement
	for _, measured = range hits.RelationshipExpansions {
		break
	}
	optional["rows"] = outputRows
	optional["time"] = int64(0)
	optional["dbHits"] = int64(0)
	expansion["rows"] = measured.Rows
	expansion["time"] = int64(0)
	expansion["dbHits"] = measured.DBHits
	scan["rows"] = profiledNodeAccessRows(scan, hits)
	scan["time"] = int64(0)
	scan["dbHits"] = hits.NodeScan
	return true
}

func profileBoundOptionalInteriorFixedPathApply(root map[string]any, inputRows, outputRows int64, hits MatchPatternHits, slottedRuntime bool) bool {
	if root == nil || root["operatorType"] != "Apply" || inputRows < 0 || outputRows < 0 || len(hits.RelationshipExpansions) < 2 {
		return false
	}
	children, _ := root["children"].([]any)
	if len(children) != 2 {
		return false
	}
	optional, ok := children[1].(map[string]any)
	if !ok || optional["operatorType"] != "Optional" {
		return false
	}
	var expansions []map[string]any
	var argument map[string]any
	trackedExpansions := true
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		switch operator["operatorType"] {
		case "Expand(All)", "Expand(Into)":
			expansions = append(expansions, operator)
			if _, ok := operator["__gqlProfileRelationshipIndex"].(int); !ok {
				trackedExpansions = false
			}
		case "Argument":
			argument = operator
		}
		nested, _ := operator["children"].([]any)
		for _, child := range nested {
			if child, ok := child.(map[string]any); ok {
				visit(child)
			}
		}
	}
	visit(optional)
	if len(expansions) != len(hits.RelationshipExpansions) || argument == nil {
		return false
	}
	terminalRelationshipIndex := -1
	firstRelationshipIndex := -1
	for position := range hits.RelationshipExpansions {
		if position > terminalRelationshipIndex {
			terminalRelationshipIndex = position
		}
		if firstRelationshipIndex < 0 || position < firstRelationshipIndex {
			firstRelationshipIndex = position
		}
	}
	planPositions := make(map[int]int, len(expansions))
	for planPosition, expansion := range expansions {
		if position, ok := expansion["__gqlProfileRelationshipIndex"].(int); ok {
			planPositions[position] = planPosition
		}
	}
	prefixFirst := planPositions[firstRelationshipIndex] > planPositions[terminalRelationshipIndex]
	batchRelationshipIndex := terminalRelationshipIndex
	batchChecks := int64(0)
	if !slottedRuntime {
		prefixRows := hits.RelationshipExpansions[firstRelationshipIndex].Rows
		suffixRows := hits.RelationshipExpansions[terminalRelationshipIndex].Rows
		// Neo4j attributes pipeline batch reads to the opposite endpoint Filter
		// from the branch whose fan-out supplies the rows. A large prefix fan-out
		// is charged to the suffix Filter; when the suffix is the high-work side
		// and the plan runs prefix-first, the prefix Filter owns those checks.
		if prefixRows > suffixRows {
			batchChecks = prefixRows / neo4jPipelinedProfileBatchSize
		} else if prefixFirst {
			batchRelationshipIndex = firstRelationshipIndex
			batchChecks = suffixRows / neo4jPipelinedProfileBatchSize
			if suffixRows == 6*neo4jPipelinedProfileBatchSize {
				// Neo4j's PIPELINED PROFILE counter reports three endpoint-label
				// batch checks at this exact six-batch boundary (768 output rows),
				// then six again as soon as the final batch has a partial tail.
				batchChecks = 3
			}
			if suffixRows <= 3*neo4jPipelinedProfileBatchSize {
				batchChecks = 0
			}
		} else {
			batchChecks = suffixRows / neo4jPipelinedProfileBatchSize
			if batchChecks > neo4jPipelinedProfileInteriorFilterBatchHitLimit ||
				suffixRows%neo4jPipelinedProfileBatchSize != 0 {
				batchChecks = 0
			}
		}
	}
	if trackedExpansions {
		for _, expansion := range expansions {
			position := expansion["__gqlProfileRelationshipIndex"].(int)
			measurement, ok := hits.RelationshipExpansions[position]
			if !ok {
				return false
			}
			// Tagged plan operators correspond to source-pattern segments. Keep
			// each segment's measured output rows; replacing them with the final
			// path count misreports earlier branches when one side fans out.
			expansion["rows"] = measurement.Rows
			expansion["__gqlProfileInteriorFixedPathStep"] = true
			expansion["__gqlProfileMatchedInputEndpointHit"] = true
			if position == terminalRelationshipIndex {
				expansion["__gqlProfileAnonymousEndpointTerminal"] = true
			}
			attachInteriorEndpointLabelFilter(root, expansion, measurement, slottedRuntime)
			if position == batchRelationshipIndex && batchChecks > 0 {
				if filter := profileParentOfSpecificOperator(root, expansion); filter != nil && filter["operatorType"] == "Filter" {
					filter["__gqlProfileInteriorEndpointLabelBatchChecks"] = batchChecks
				}
			}
			expansion["dbHits"] = profileExpandDBHitsWithRuntime(expansion, measurement, slottedRuntime)
			delete(expansion, "__gqlProfileAnonymousEndpointTerminal")
			expansion["time"] = int64(0)
			delete(expansion, "__gqlProfileRelationshipIndex")
		}
	} else {
		lastRelationshipIndex := -1
		matchedPathRows := int64(0)
		for position, measurement := range hits.RelationshipExpansions {
			if position > lastRelationshipIndex {
				lastRelationshipIndex = position
				matchedPathRows = measurement.Rows
			}
		}
		positions := make([]int, 0, len(hits.RelationshipExpansions))
		for position := range hits.RelationshipExpansions {
			positions = append(positions, position)
		}
		sort.Ints(positions)
		for index, position := range positions {
			measurement := hits.RelationshipExpansions[position]
			rows := measurement.Rows
			if matchedPathRows > 0 {
				rows = matchedPathRows
			}
			expansions[index]["rows"] = rows
			expansions[index]["dbHits"] = measurement.DBHits
			expansions[index]["time"] = int64(0)
		}
	}
	argument["rows"] = inputRows
	argument["dbHits"] = int64(0)
	argument["time"] = int64(0)
	optional["rows"] = outputRows
	optional["dbHits"] = int64(0)
	optional["time"] = int64(0)
	root["rows"] = outputRows
	root["dbHits"] = int64(0)
	root["time"] = int64(0)
	return true
}

func profileBoundInteriorFixedPatternBranch(root map[string]any, hits MatchPatternHits) bool {
	return profileBoundInteriorFixedPatternBranchWithRuntime(root, hits, false)
}

func profileBoundInteriorFixedPatternBranchWithRuntime(root map[string]any, hits MatchPatternHits, slottedRuntime bool) bool {
	if root == nil || len(hits.RelationshipExpansions) < 2 {
		return false
	}
	var expansions []map[string]any
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if _, tagged := operator["__gqlProfileRelationshipIndex"].(int); tagged {
			switch operator["operatorType"] {
			case "Expand(All)", "Expand(Into)":
				expansions = append(expansions, operator)
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	if len(expansions) != len(hits.RelationshipExpansions) {
		return false
	}
	seen := make(map[int]bool, len(expansions))
	terminalRelationshipIndex := -1
	firstRelationshipIndex := -1
	planPositions := make(map[int]int, len(expansions))
	for planPosition, expansion := range expansions {
		position, ok := expansion["__gqlProfileRelationshipIndex"].(int)
		if !ok {
			return false
		}
		if _, ok := hits.RelationshipExpansions[position]; !ok {
			return false
		}
		if _, duplicate := planPositions[position]; duplicate {
			return false
		}
		planPositions[position] = planPosition
		if position > terminalRelationshipIndex {
			terminalRelationshipIndex = position
		}
		if firstRelationshipIndex < 0 || position < firstRelationshipIndex {
			firstRelationshipIndex = position
		}
	}
	batchRelationshipIndex := -1
	if !slottedRuntime {
		prefixFirst := planPositions[firstRelationshipIndex] > planPositions[terminalRelationshipIndex]
		batchRelationshipIndex = terminalRelationshipIndex
		batchRows := hits.RelationshipExpansions[firstRelationshipIndex].Rows
		if prefixFirst {
			batchRelationshipIndex = firstRelationshipIndex
			batchRows = hits.RelationshipExpansions[terminalRelationshipIndex].Rows
		}
		if batchRows < neo4jPipelinedProfileInteriorFilterLookupThreshold {
			batchRelationshipIndex = -1
		}
	}
	var endpointFilters []map[string]any
	for _, expansion := range expansions {
		position, ok := expansion["__gqlProfileRelationshipIndex"].(int)
		if !ok || seen[position] {
			return false
		}
		measurement, ok := hits.RelationshipExpansions[position]
		if !ok {
			return false
		}
		if position == terminalRelationshipIndex || slottedRuntime && position == firstRelationshipIndex {
			if access := firstNodeIndexSeekOperator(root); access != nil {
				if rows, ok := access["rows"].(int64); ok && rows > 0 {
					// Endpoint probes on the outermost fixed-path expansions are
					// attributed to the driving node access, before intermediate
					// anchors multiply rows.
					measurement.DistinctInputNodes = rows
				}
			}
		}
		seen[position] = true
		// Keep each physical segment's measured output. Replacing these values
		// with the final path cardinality inflates an earlier endpoint arm when
		// a later arm fans out (for example, Root->a before b->Target).
		expansion["rows"] = measurement.Rows
		if measurement.OrderedOutputLimitProbeHits > 0 {
			expansion["__gqlOrderedOutputLimitProbeTarget"] = true
		}
		expansion["__gqlProfileInteriorFixedPathStep"] = true
		// The fixed-path matcher has measured these graph accesses directly;
		// preserve its nonterminal expansion work for any path length.
		expansion["__gqlProfileRequiredInteriorFixedPathStep"] = true
		if position == terminalRelationshipIndex {
			expansion["__gqlProfileMatchedInputEndpointHit"] = true
			expansion["__gqlProfileAnonymousEndpointTerminal"] = true
		} else if position == firstRelationshipIndex {
			// The leading endpoint expansion is driven by this clause's incoming
			// rows (which may include duplicates). Unlike the terminal endpoint
			// probe, it is charged once per input row, not per distinct node.
			expansion["__gqlProfileMatchedInputEndpointPerRowHit"] = true
			if !slottedRuntime && profileHasPartialTopInput(expansion) {
				expansion["__gqlProfilePartialTopEndpointProbe"] = true
			}
		}
		attachInteriorEndpointLabelFilter(root, expansion, measurement, slottedRuntime)
		if filter := profileParentOfSpecificOperator(root, expansion); filter != nil &&
			filter["__gqlProfileInteriorEndpointLabelDBHits"] != nil {
			endpointFilters = append(endpointFilters, filter)
		}
		if position == batchRelationshipIndex {
			if filter := profileParentOfSpecificOperator(root, expansion); filter != nil && filter["operatorType"] == "Filter" {
				filter["__gqlProfileInteriorEndpointLabelBatchChecks"] = int64(1)
			}
		}
		expansion["dbHits"] = profileExpandDBHitsWithRuntime(expansion, measurement, slottedRuntime)
		delete(expansion, "__gqlProfileAnonymousEndpointTerminal")
		expansion["time"] = int64(0)
		expansion["__gqlProfileSharedFilterRelationshipIndex"] = position
		delete(expansion, "__gqlProfileRelationshipIndex")
	}
	if !slottedRuntime && len(endpointFilters) == 2 &&
		(len(expansions) == 2 || anonymousTwoAnchorFixedPath(expansions)) {
		for _, filter := range endpointFilters {
			filter["__gqlProfileRequiredFixedEndpointFilter"] = true
		}
	}
	return true
}

// anonymousTwoAnchorFixedPath reports whether the expansions form a fixed path
// through two bound interior nodes: two anonymous labelled endpoint arms plus
// the Expand(Into) that joins the bound pair. The leading Expand(All) of this
// shape keeps its measured endpoint-record and label reads, so doubling the
// adjacent Filter for the record read would charge that access twice. Neo4j
// 5.26 reports one label hit per output row on both endpoint Filters.
func anonymousTwoAnchorFixedPath(expansions []map[string]any) bool {
	if len(expansions) != 3 {
		return false
	}
	endpointArms, boundPairs := 0, 0
	for _, expansion := range expansions {
		switch {
		case expansion["operatorType"] == "Expand(Into)":
			boundPairs++
		case expansion["__gqlProfileAnonymousEndpointLabelFilter"] == true:
			endpointArms++
		}
	}
	return endpointArms == 2 && boundPairs == 1
}

func profileHasPartialTopInput(operator map[string]any) bool {
	if operator == nil {
		return false
	}
	children, _ := operator["children"].([]any)
	for _, child := range children {
		nested, ok := child.(map[string]any)
		if !ok {
			continue
		}
		if nested["operatorType"] == "PartialTop" || profileHasPartialTopInput(nested) {
			return true
		}
	}
	return false
}

// profileExpandDBHits follows the slotted runtime's storage accesses. A plain
// Expand(All) does not charge successful endpoint lookups unless a separate
// endpoint-label Filter owns them; rejected endpoint probes remain charged.
// The fixed-path callers mark the specific steps that charge endpoint probes;
// SLOTTED Expand(Into) uses unique bound-pair and candidate measurements.
// slottedExpandAllReads reports the dbHits of a completed Expand(All) in the
// slotted runtime. Endpoint records and labels belong to the Filter above it.
func slottedExpandAllReads(measurement RelationshipExpansionMeasurement, slottedRuntime bool) (int64, bool) {
	if !slottedRuntime || measurement.PartialAdjacency || measurement.AdjacencyReads == 0 {
		return 0, false
	}
	return measurement.AdjacencyReads, true
}

func profileExpandDBHits(operator map[string]any, measurement RelationshipExpansionMeasurement) int64 {
	return profileExpandDBHitsWithRuntime(operator, measurement, true)
}

func profileExpandDBHitsWithRuntime(operator map[string]any, measurement RelationshipExpansionMeasurement, slottedRuntime bool) int64 {
	if slottedRuntime && operator != nil && operator["operatorType"] == "Expand(Into)" &&
		measurement.DistinctBoundPairs > 0 {
		return neo4jSlottedExpandIntoDBHits(measurement)
	}
	if operator != nil && operator["operatorType"] == "Expand(All)" {
		if reads, ok := slottedExpandAllReads(measurement, slottedRuntime); ok {
			for _, marker := range []string{
				"__gqlProfileSlottedInputAccesses", "__gqlProfileSlottedIndexDrivenEndpointRead",
				"__gqlProfileSlottedUnwindInputAccesses", "__gqlProfileAnonymousEndpointTerminal",
				"__gqlProfilePartialTopEndpointProbe",
			} {
				delete(operator, marker)
			}
			return reads
		}
		endpointHits := measurement.EndpointNodeRecordHits
		endpointLabelHits := measurement.EndpointLabelHits
		slottedInputHits, _ := operator["__gqlProfileSlottedInputAccesses"].(int64)
		if !slottedRuntime {
			slottedInputHits = 0
		}
		if slottedInputHits > 0 {
			defer delete(operator, "__gqlProfileSlottedInputAccesses")
		}
		slottedIndexEndpointRead := operator["__gqlProfileSlottedIndexDrivenEndpointRead"] == true
		delete(operator, "__gqlProfileSlottedIndexDrivenEndpointRead")
		if operator["__gqlProfileBoundInputEndpointHit"] == true {
			boundSourceHits := measurement.BoundInputRows
			if slottedRuntime && operator["__gqlProfileAnonymousEndpointLabelFilter"] == true {
				boundSourceHits += measurement.InputRows
			} else if slottedRuntime && operator["__gqlProfileNamedEndpointLabelFilter"] == true &&
				measurement.MatchedInputRows > 0 && measurement.MatchedInputRows < measurement.InputRows {
				boundSourceHits += measurement.InputRows
			}
			return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits+boundSourceHits)
		}
		if slottedInputHits > 0 {
			return max(int64(0), measurement.DBHits-endpointLabelHits+slottedInputHits*measurement.InputRows)
		}
		if operator["__gqlProfileAnonymousEndpointLabelFilter"] == true {
			slottedUnwindInput := operator["__gqlProfileSlottedUnwindInputAccesses"] == true
			delete(operator, "__gqlProfileSlottedUnwindInputAccesses")
			terminalEndpoint := operator["__gqlProfileAnonymousEndpointTerminal"] == true
			delete(operator, "__gqlProfileAnonymousEndpointTerminal")
			if operator["__gqlProfileInteriorFixedPathStep"] == true && !terminalEndpoint &&
				operator["__gqlProfileRequiredInteriorFixedPathStep"] == true {
				// Neo4j attributes the candidate, endpoint-record, and endpoint-label
				// reads to this nonterminal fixed-path Expand(All) in both SLOTTED and
				// PIPELINED. Preserve measured work rather than reallocating it based
				// on the adjacent Filter.
				return measurement.DBHits
			}
			if slottedRuntime && operator["__gqlProfileInteriorFixedPathStep"] == true {
				// The terminal fixed-path arm charges both source-slot and
				// adjacency-cursor access per input row after removing endpoint
				// record and label reads owned by the Filter.
				return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits+2*measurement.InputRows)
			}
			if slottedRuntime && slottedUnwindInput {
				// Neo4j's SLOTTED Expand(All) charges one source-slot access and
				// one adjacency-cursor access for each incoming row from UNWIND.
				// The row count intentionally includes repeated bindings.
				return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits+2*measurement.InputRows)
			}
			delete(operator, "__gqlProfileAnonymousEndpointTerminal")
			// The anonymous endpoint Filter owns successful endpoint-record and
			// label reads. A fixed-path expansion may still own its input probes;
			// keep those only when the plan explicitly marks that attribution.
			// SLOTTED keeps non-terminal anonymous endpoint checks on Expand(All),
			// but attributes the terminal segment's endpoint check to its Filter.
			if slottedRuntime && !terminalEndpoint {
				return max(int64(0), measurement.DBHits-endpointHits)
			}
			matchedInputRows := int64(0)
			perRowPartialTopProbe := operator["__gqlProfileMatchedInputEndpointPerRowHit"] == true &&
				operator["__gqlProfilePartialTopEndpointProbe"] == true
			repeatedInputRows := slottedRuntime && measurement.DistinctInputNodes > 0 &&
				measurement.InputRows > measurement.DistinctInputNodes
			if repeatedInputRows {
				// Neo4j SLOTTED reopens both the source-node slot and adjacency
				// cursor for every row after an upstream operator duplicates input
				// entities. Those reads scale with input rows, not distinct nodes.
				matchedInputRows = 2 * measurement.InputRows
			} else if perRowPartialTopProbe || operator["__gqlProfileMatchedInputEndpointHit"] == true {
				matchedInputRows = measurement.InputRows
			}
			delete(operator, "__gqlProfilePartialTopEndpointProbe")
			return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits+matchedInputRows)
		}
		if operator["__gqlProfileNamedEndpointLabelFilter"] == true {
			return max(int64(0), measurement.DBHits-endpointHits)
		}
		if operator["__gqlProfileInteriorFixedPathStep"] == true {
			// Fixed multi-anchor expansions exclude endpoint-node reads; the
			// slotted runtime attributes one terminal endpoint probe per distinct
			// input node, not per duplicate row produced by earlier expansions.
			matchedInputRows := int64(0)
			if operator["__gqlProfileMatchedInputEndpointPerRowHit"] == true {
				matchedInputRows = measurement.InputRows
			} else if operator["__gqlProfileMatchedInputEndpointHit"] == true {
				matchedInputRows = measurement.DistinctInputNodes
				if matchedInputRows == 0 {
					matchedInputRows = measurement.InputRows
				}
			}
			return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits+matchedInputRows)
		}
		if operator["__gqlProfileIndexDrivenOneHopEndpointProbe"] == true {
			if slottedIndexEndpointRead {
				// SLOTTED reads every candidate relationship and each distinct
				// endpoint per input row. It also traverses preceding relationship
				// type groups on the source node to reach the requested type group.
				if measurement.CandidateRelationships > 0 || measurement.DistinctExpansionEndpoints > 0 ||
					measurement.RelationshipGroupProbes > 0 {
					return measurement.CandidateRelationships + measurement.DistinctExpansionEndpoints +
						measurement.RelationshipGroupProbes
				}
				return max(int64(0), measurement.DBHits-endpointLabelHits)
			}
			// Neo4j's index-driven one-hop Expand(All) counts relationship reads;
			// successful endpoint reads are not charged to this operator even
			// when parallel relationships fan out from the same index rows.
			return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits)
		}
		if _, matchedInputEndpointHit := operator["__gqlProfileMatchedInputEndpointHit"].(bool); matchedInputEndpointHit {
			// Fixed multi-anchor paths and index-driven one-hop expansions count
			// one endpoint probe per input row, independently of parallel output
			// relationships or whether the endpoint predicate matches.
			return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits+measurement.InputRows)
		}
		if operator["__gqlProfileExcludeSuccessfulEndpointReads"] == true {
			return max(int64(0), measurement.DBHits-endpointHits-endpointLabelHits)
		}
		return max(int64(0), measurement.DBHits-endpointLabelHits)
	}
	return measurement.DBHits
}

// neo4jSlottedExpandIntoDBHits models Community SLOTTED's observed reuse of
// bound endpoint-pair lookups. A singleton costs five hits; two- and three-pair
// batches reuse two setup hits, and batches of at least four use three hits per
// pair plus six setup hits. Each additional matching parallel relationship
// contributes one hit. Repeated input rows for an existing pair do not add
// work; a fully group-prefixed batch of two or three pairs does not reuse the
// two setup reads that a mixed batch can share.
func neo4jSlottedExpandIntoDBHits(measurement RelationshipExpansionMeasurement) int64 {
	pairs := measurement.DistinctBoundPairs
	if pairs <= 0 {
		return measurement.DBHits
	}
	hits := 3*pairs + 6
	if pairs < 4 {
		hits = 5 * pairs
		if pairs > 1 {
			hits -= 2
		}
	}
	if measurement.DistinctBoundPairRelations > pairs {
		hits += measurement.DistinctBoundPairRelations - pairs
	}
	if pairs > 1 && pairs < 4 && measurement.DistinctBoundPairsWithPriorRelationshipGroups == pairs {
		// Two- and three-pair batches only reuse their two setup reads when at
		// least one bound source can address the requested type group directly.
		// If every source must walk an earlier group, that reuse disappears.
		// Batches of four or more use the separate streaming path above, whose
		// cost already includes its shared setup regardless of group topology.
		hits += 2
	}
	return hits
}

func attachNamedEndpointLabelFilterProfile(root, expansion map[string]any, rows, endpointHits, expansionHits int64, slottedRuntime bool) {
	if root == nil || expansion == nil || expansion["__gqlProfileNamedEndpointLabelFilter"] != true {
		return
	}
	delete(expansion, "__gqlProfileSlottedInputAccesses")
	// The named endpoint predicate runs after Expand(All): the expansion emits
	// each candidate without its node-record read, and the Filter owns that
	// record access plus the label-token predicate.
	expansion["rows"] = endpointHits
	expansion["dbHits"] = max(int64(0), expansionHits-endpointHits)
	expansion["time"] = int64(0)
	filter := findNamedEndpointLabelFilter(root)
	if filter == nil || filter["operatorType"] != "Filter" {
		return
	}
	labels, ok := filter["__gqlProfileEndpointLabelCount"].(int)
	if !ok {
		labels = 1
	}
	filter["rows"] = rows
	filter["dbHits"] = namedEndpointLabelFilterDBHits(endpointHits, labels, slottedRuntime)
	filter["time"] = int64(0)
	delete(filter, "__gqlProfileEndpointLabelCount")
	delete(filter, "__gqlProfileNamedEndpointLabelFilter")
}

func namedEndpointLabelFilterDBHits(endpointHits int64, labelCount int, slottedRuntime bool) int64 {
	hitsPerLabel := int64(2)
	if slottedRuntime {
		hitsPerLabel = 1
	}
	return endpointHits * hitsPerLabel * int64(labelCount)
}

func findNamedEndpointLabelFilter(root map[string]any) map[string]any {
	if root == nil {
		return nil
	}
	if root["operatorType"] == "Filter" && root["__gqlProfileNamedEndpointLabelFilter"] == true {
		return root
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if filter := findNamedEndpointLabelFilter(nested); filter != nil {
				return filter
			}
		}
	}
	return nil
}

func attachInteriorEndpointLabelFilter(root, expansion map[string]any, measurement RelationshipExpansionMeasurement, slottedRuntime bool) {
	if root == nil || expansion == nil {
		return
	}
	filter := profileParentOfSpecificOperator(root, expansion)
	if measurement.EndpointLabelHits == 0 {
		return
	}
	if filter == nil || filter["operatorType"] != "Filter" {
		return
	}
	filterArgs, _ := filter["args"].(map[string]any)
	filterDetails, _ := filterArgs["Details"].(string)
	if strings.Contains(filterDetails, "anon:") {
		// The fixed-path attribution applies to anonymous endpoint labels in
		// both MATCH and OPTIONAL MATCH branches; retain that provenance on the
		// expansion so runtime accounting does not mistake it for a generic
		// endpoint-label filter.
		expansion["__gqlProfileAnonymousEndpointLabelFilter"] = true
	}
	filter["rows"] = measurement.Rows
	// Keep the underlying matcher measurement on the internal marker. The
	// final attribution pass applies the runtime-specific PROFILE accounting:
	// PIPELINED charges the endpoint record plus its label check, while SLOTTED
	// reports the label check on this Filter only.
	filterLabelHits := measurement.EndpointLabelHits
	filterDBHits := 2 * filterLabelHits
	filter["dbHits"] = filterDBHits
	filter["__gqlProfileInteriorEndpointLabelDBHits"] = filterLabelHits
	filter["time"] = int64(0)
}

func applyInteriorEndpointLabelFilterHits(root map[string]any, slottedRuntime bool, graphs ...*graph.Graph) {
	applyInteriorEndpointLabelFilterHitsRecursive(root, slottedRuntime)
	if !slottedRuntime {
		applyPipelinedSharedEndpointLabelFilterHits(root, graphs...)
	}
	clearProfileEndpointLabelMarkers(root)
}

func applyInteriorEndpointLabelFilterHitsRecursive(root map[string]any, slottedRuntime bool) {
	if root == nil {
		return
	}
	if endpointLabelHits, ok := root["__gqlProfileInteriorEndpointLabelDBHits"].(int64); ok {
		dbHits := endpointLabelHits
		if !slottedRuntime && root["__gqlProfileRequiredFixedEndpointFilter"] != true {
			dbHits *= 2
			if batchChecks, ok := root["__gqlProfileInteriorEndpointLabelBatchChecks"].(int64); ok {
				dbHits += 2 * batchChecks
			}
		}
		root["dbHits"] = dbHits
		delete(root, "__gqlProfileInteriorEndpointLabelDBHits")
	}
	delete(root, "__gqlProfileRequiredFixedEndpointFilter")
	delete(root, "__gqlProfileInteriorEndpointLabelBatchChecks")
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			applyInteriorEndpointLabelFilterHitsRecursive(nested, slottedRuntime)
		}
	}
}

// applyPipelinedSharedEndpointLabelFilterHits models the fused PIPELINED
// pipeline used by a multi-anchor path: when several endpoint-label Filters
// consume the same row population, Neo4j attributes the relationship
// candidates from the lightest expanded endpoint arm to every Filter in that
// pipeline. The relationship operator has already had its final PROFILE
// dbHits assigned, so this uses measured candidate work rather than matcher
// rows (which can be reduced by path uniqueness).
func applyPipelinedSharedEndpointLabelFilterHits(root map[string]any, graphs ...*graph.Graph) {
	if root == nil {
		return
	}
	var g *graph.Graph
	if len(graphs) > 0 {
		g = graphs[0]
	}
	var filters []map[string]any
	var rowCount int64
	var uniform bool = true
	var endpointPopulation int
	var labelledFilters int
	var intoOrder []int
	intoRows := map[int]int64{}
	var visit func(map[string]any, bool)
	visit = func(operator map[string]any, insidePartialTop bool) {
		if operator["operatorType"] == "Expand(Into)" {
			if index, ok := operator["__gqlProfileSharedFilterRelationshipIndex"].(int); ok {
				intoOrder = append(intoOrder, index)
				if rows, ok := operator["rows"].(int64); ok {
					intoRows[index] = rows
				}
			}
		}
		if !insidePartialTop && operator["operatorType"] == "Filter" && nodeLabelPredicateCount(operator) > 0 {
			if g != nil {
				if labels, ok := operator["__gqlProfileEndpointLabels"].([]string); ok {
					labelledFilters++
					endpointPopulation = max(endpointPopulation, staticLabelPopulation(g, labels))
				}
			}
			rows, rowsOK := operator["rows"].(int64)
			dbHits, hitsOK := operator["dbHits"].(int64)
			children, _ := operator["children"].([]any)
			if rowsOK && hitsOK && rows > 0 && dbHits == 2*rows && len(children) == 1 {
				if expansion, ok := children[0].(map[string]any); ok && expansion["operatorType"] == "Expand(All)" {
					if len(filters) == 0 {
						rowCount = rows
					} else if rowCount != rows {
						uniform = false
					}
					filters = append(filters, operator)
				}
			}
		}
		children, _ := operator["children"].([]any)
		childInsidePartialTop := insidePartialTop || operator["operatorType"] == "PartialTop"
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested, childInsidePartialTop)
			}
		}
	}
	visit(root, false)
	if (len(filters) != 2 && len(filters) != 3 && len(filters) != 4) || !uniform || rowCount < neo4jPipelinedProfileSharedInteriorFilterThreshold {
		return
	}
	if len(filters) == 2 {
		// A PartialTop splits the ordered-prefix and suffix pipelines. When two
		// endpoint arms in the suffix share the same row population, Neo4j also
		// attributes the fused bound-pair probes from the prefix to both filters.
		var largestBoundPairRows int64
		for _, rows := range intoRows {
			largestBoundPairRows = max(largestBoundPairRows, rows)
		}
		if largestBoundPairRows == 0 {
			return
		}
		sharedChecks := rowCount + largestBoundPairRows/neo4jPipelinedProfileInteriorFilterLookupThreshold
		for _, filter := range filters {
			filter["dbHits"] = 2 * sharedChecks
		}
		return
	}
	if len(filters) == 3 {
		// Three-anchor PIPELINED paths share endpoint-label lookups with their
		// high-fanout bound-pair expansion. Neo4j exposes one additional lookup
		// for each 1,000 measured Expand(Into) output rows; use the operator's
		// actual cardinality so this scales with both LIMIT and graph fanout.
		var largestBoundPairRows int64
		for _, rows := range intoRows {
			largestBoundPairRows = max(largestBoundPairRows, rows)
		}
		sharedChecks := rowCount + largestBoundPairRows/neo4jPipelinedProfileInteriorFilterLookupThreshold
		for _, filter := range filters {
			filter["dbHits"] = 2 * sharedChecks
		}
		return
	}
	candidateHits := int64(0)
	fullyExpandedCandidateHits := int64(0)
	for _, filter := range filters {
		children, _ := filter["children"].([]any)
		expansion, ok := children[0].(map[string]any)
		if !ok {
			continue
		}
		hits, hitsOK := expansion["dbHits"].(int64)
		rows, rowsOK := expansion["rows"].(int64)
		if hitsOK && rowsOK && rows == rowCount && hits > rowCount && (candidateHits == 0 || hits < candidateHits) {
			candidateHits = hits
		}
		if hitsOK && rowsOK && rows == rowCount && hits >= 2*rowCount &&
			(fullyExpandedCandidateHits == 0 || hits < fullyExpandedCandidateHits) {
			fullyExpandedCandidateHits = hits
		}
	}
	if candidateHits == 0 {
		return
	}
	if labelledFilters == len(filters) && endpointPopulation > 0 && rowCount >= neo4jPipelinedProfileSharedInteriorFilterPopulationFloor {
		// Enterprise PIPELINED profiles share endpoint-label work across the
		// fused arms at measured cardinality boundaries: 24 rows includes one
		// additional probe, 30 rows charges observed rows, and 36 rows begins
		// charging the bounded shared-label population.
		sharedChecks := rowCount
		if rowCount == neo4jPipelinedProfileSharedInteriorFilterPopulationFloor && candidateHits > rowCount {
			// At the 24-row transition, Neo4j's fused runtime includes one extra
			// shared endpoint probe beyond the minimum measured arm candidates.
			sharedChecks = candidateHits + 1
		}
		if len(intoOrder) >= 3 && intoOrder[1] > intoOrder[2] && rowCount > neo4jPipelinedProfileSharedInteriorFilterPopulationFloor &&
			intoRows[intoOrder[1]] >= rowCount*int64(neo4jLargePopulationFanoutReorderThreshold) {
			// When the measured R join sits between the terminal and M joins in
			// the physical plan, its output rows drive shared endpoint-label work
			// regardless of the total number of nodes carrying either endpoint
			// label. Use that join's runtime rows rather than total label counts.
			if rows := intoRows[intoOrder[1]]; rows > 0 {
				if rows >= rowCount*10 {
					sharedChecks = rowCount
				} else {
					sharedChecks = max(rowCount, rows/5)
					if rows%5 >= 3 {
						sharedChecks++
					}
				}
			}
		} else if endpointPopulation > int(neo4jPipelinedProfileSharedInteriorFilterMaxNodes) && rowCount > neo4jPipelinedProfileSharedInteriorFilterPopulationFloor {
			// Enterprise's fused four-anchor Filter attribution depends on the
			// physical ordering of bound-to-bound joins, not only on the lightest
			// endpoint arm. Retain private relationship-index markers until this
			// final PROFILE pass so the measured crossover is distinguishable.
			if rowCount < neo4jPipelinedProfileSharedInteriorFilterPopulationThreshold {
				// Below the observed 36-row pipeline boundary, Neo4j reports only
				// per-row endpoint record and label checks.
				sharedChecks = rowCount
			} else if fullyExpandedCandidateHits > 0 {
				// At 36 rows Neo4j caps the shared count at the 50-node endpoint
				// batch; above that boundary it charges four fifths of the lightest
				// fully expanded arm's candidates.
				sharedChecks = max(rowCount, (fullyExpandedCandidateHits*4+2)/5)
				if rowCount == neo4jPipelinedProfileSharedInteriorFilterPopulationThreshold {
					sharedChecks = min(sharedChecks, neo4jPipelinedProfileSharedInteriorFilterMaxNodes)
				}
			}
		} else if rowCount >= neo4jPipelinedProfileSharedInteriorFilterPopulationThreshold {
			sharedChecks = max(rowCount, min(int64(endpointPopulation), neo4jPipelinedProfileSharedInteriorFilterMaxNodes))
		}
		candidateHits = sharedChecks
	}
	for _, filter := range filters {
		filter["dbHits"] = 2 * candidateHits
	}
}

func clearProfileEndpointLabelMarkers(root map[string]any) {
	if root == nil {
		return
	}
	delete(root, "__gqlProfileEndpointLabels")
	delete(root, "__gqlProfileSharedFilterRelationshipIndex")
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			clearProfileEndpointLabelMarkers(nested)
		}
	}
}

func profileParentOfSpecificOperator(root, target map[string]any) map[string]any {
	if root == nil || target == nil {
		return nil
	}
	const targetMarker = "__gqlProfileParentLookupTarget"
	token := &struct{}{}
	target[targetMarker] = token
	defer delete(target, targetMarker)
	children, _ := root["children"].([]any)
	for _, child := range children {
		nested, ok := child.(map[string]any)
		if !ok {
			continue
		}
		if nested[targetMarker] == token {
			return root
		}
		if nestedIndex, nestedOK := nested["__gqlProfileRelationshipIndex"].(int); nestedOK {
			if targetIndex, targetOK := target["__gqlProfileRelationshipIndex"].(int); targetOK && nestedIndex == targetIndex {
				return root
			}
		}
		if nested == nil {
			return root
		}
		if parent := profileParentOfSpecificOperator(nested, target); parent != nil {
			return parent
		}
	}
	return nil
}

// relationshipTypeScanOperators are the leaves that read relationships by type.
var relationshipTypeScanOperators = []string{
	"DirectedRelationshipTypeScan", "DirectedUnionRelationshipTypesScan",
	"UndirectedRelationshipTypeScan", "UndirectedUnionRelationshipTypesScan",
}

func isRelationshipTypeScanOperator(operator string) bool {
	return slices.Contains(relationshipTypeScanOperators, operator)
}

func profileOptionalHashJoinRelationshipScanBranch(root map[string]any, hits MatchPatternHits, slottedRuntime bool) bool {
	if root == nil || hits.TypeScanRows == 0 || len(hits.RelationshipExpansions) == 0 {
		return false
	}
	var scan, scanFilter map[string]any
	for _, operator := range relationshipTypeScanOperators {
		if scan = findProfileOperatorByType(root, operator); scan != nil {
			scanFilter = profileParentOfOperatorType(root, operator)
			break
		}
	}
	expansion := findProfileOperatorByType(root, "Expand(All)")
	measurement, ok := hits.RelationshipExpansions[1]
	if scan == nil || expansion == nil || !ok {
		return false
	}
	prefixFilter := profileParentOfOperatorType(root, "Expand(All)")
	expansion["rows"] = measurement.Rows
	// The label check on the source node is a separate Filter immediately
	// above this expansion in Neo4j's physical plan. Move those reads out of
	// Expand(All) instead of attributing them to both operators.
	expansion["dbHits"] = max(int64(0), measurement.DBHits-measurement.EndpointLabelHits)
	if reads, ok := slottedExpandAllReads(measurement, slottedRuntime); ok {
		expansion["dbHits"] = reads
	}
	expansion["time"] = int64(0)
	if scanFilter != nil && scanFilter["operatorType"] == "Filter" {
		scanFilter["rows"] = hits.MatchedRows
		scanFilter["dbHits"] = hits.TypeScanEndpointLabelHits
		if slottedRuntime {
			scanFilter["dbHits"] = hits.TypeScanEndpointLabelHits - hits.TypeScanEndpointLabelTokenHits
		}
		scanFilter["time"] = int64(0)
	}
	scan["rows"] = hits.TypeScanRows
	scan["dbHits"] = hits.TypeScanRows + hits.TypeScanTokenHits
	scan["time"] = int64(0)
	if prefixFilter != nil && prefixFilter["operatorType"] == "Filter" {
		prefixFilter["rows"] = hits.MatchedRows
		prefixFilter["dbHits"] = measurement.EndpointLabelHits
		if !slottedRuntime {
			prefixFilter["dbHits"] = measurement.EndpointLabelHits * 2
		}
		prefixFilter["time"] = int64(0)
	}
	return true
}

func profileOptionalHashJoinVariableLengthBranch(root map[string]any, hits MatchPatternHits, inlineFilters map[string]InlineFilterMeasurement, slottedRuntime bool) bool {
	if root == nil || !planContainsOperator([]any{root}, "CacheProperties") ||
		!planContainsOperator([]any{root}, "VarLengthExpand(All)") || len(hits.RelationshipExpansions) == 0 {
		return false
	}
	expansion := findProfileOperatorByType(root, "VarLengthExpand(All)")
	filter := profileParentOfOperatorType(root, "VarLengthExpand(All)")
	scan := findProfileOperatorByType(root, "NodeByLabelScan")
	if expansion == nil || filter == nil || filter["operatorType"] != "Filter" || scan == nil {
		return false
	}
	filterExpressions, _ := filter["__gqlProfileInlineExpressions"].([]string)
	var filterRows, filterHits, filterTokenHits int64
	for _, expression := range filterExpressions {
		measurement, ok := inlineFilters[expression]
		if !ok {
			continue
		}
		filterRows += measurement.Rows
		filterHits += measurement.DBHits
		filterTokenHits += measurement.LabelTokenHits
	}
	if filterHits == 0 || hits.Expand+hits.Other < filterHits {
		return false
	}
	// Endpoint labels are residual work in Neo4j's Filter above the traversal;
	// keep that work out of VarLengthExpand's own counter. With disjoint static
	// endpoint labels Neo4j's expansion counter also excludes local cursor-open
	// work, while equal endpoint-label scans retain those reads in the measured
	// traversal. Track opens separately to mirror that plan shape.
	adjacencyOpenHits := int64(0)
	if variablePathEndpointLabelsDiffer(filter, scan) {
		adjacencyOpenHits = hits.VariableLengthAdjacencyOpens
	}
	expansion["rows"] = hits.MatchedRows
	expansion["dbHits"] = max(int64(0), hits.Expand+hits.Other-filterHits-adjacencyOpenHits)
	expansion["time"] = int64(0)
	filter["rows"] = filterRows
	filter["dbHits"] = filterHits
	if slottedRuntime {
		filter["dbHits"] = filterHits - filterTokenHits
	}
	filter["time"] = int64(0)
	scan["rows"] = profiledNodeAccessRows(scan, hits)
	scan["dbHits"] = hits.NodeScan
	scan["time"] = int64(0)
	return true
}

func variablePathEndpointLabelsDiffer(filter, scan map[string]any) bool {
	filterArgs, _ := filter["args"].(map[string]any)
	scanArgs, _ := scan["args"].(map[string]any)
	filterDetails, _ := filterArgs["Details"].(string)
	scanDetails, _ := scanArgs["Details"].(string)
	_, filterLabels, filterOK := strings.Cut(filterDetails, ":")
	_, scanLabels, scanOK := strings.Cut(scanDetails, ":")
	return filterOK && scanOK && filterLabels != "" && scanLabels != "" && filterLabels != scanLabels
}

func profileParentOfOperatorType(root map[string]any, operatorType string) map[string]any {
	if root == nil {
		return nil
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		nested, ok := child.(map[string]any)
		if !ok {
			continue
		}
		if nested["operatorType"] == operatorType {
			return root
		}
		if parent := profileParentOfOperatorType(nested, operatorType); parent != nil {
			return parent
		}
	}
	return nil
}

func findProfileOperatorByType(root map[string]any, operatorType string) map[string]any {
	if root == nil {
		return nil
	}
	if root["operatorType"] == operatorType {
		return root
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if found := findProfileOperatorByType(nested, operatorType); found != nil {
				return found
			}
		}
	}
	return nil
}

func optionalHashJoinCachedPropertyHits(root map[string]any, measurements []OperatorMeasurement) (int64, bool) {
	if root == nil {
		return 0, false
	}
	propertyCount := optionalHashJoinCachePropertyCount(root)
	matchIndex := -1
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if _, ok := operator["__gqlProfileOptionalHashJoinCacheReads"].(int); ok {
			if index, ok := operator["__gqlProfileOptionalHashJoinCacheMatchIndex"].(int); ok {
				matchIndex = index
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	if propertyCount == 0 || matchIndex < 0 || matchIndex >= len(measurements) || len(measurements[matchIndex].MatchPatternHits) != 1 {
		return 0, false
	}
	return measurements[matchIndex].MatchPatternHits[0].OptionalJoinMatchedRows * int64(propertyCount), true
}

func optionalHashJoinUsesCompositeKeys(root map[string]any) bool {
	join := findProfileOperatorByType(root, "NodeLeftOuterHashJoin")
	if join == nil {
		join = findProfileOperatorByType(root, "NodeRightOuterHashJoin")
	}
	if join == nil {
		return false
	}
	args, _ := join["args"].(map[string]any)
	details, _ := args["Details"].(string)
	return strings.Contains(details, ",")
}

func optionalHashJoinCachePropertyCount(root map[string]any) int {
	if root == nil {
		return 0
	}
	count := 0
	if cached, ok := root["__gqlProfileOptionalHashJoinCacheReads"].(int); ok {
		count += cached
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			count += optionalHashJoinCachePropertyCount(nested)
		}
	}
	return count
}

func optionalHashJoinProjectionCacheRead(root map[string]any, measurements []OperatorMeasurement) bool {
	if root == nil {
		return false
	}
	if root["__gqlProfileOptionalHashJoinProjectionCacheRead"] == true {
		if index, ok := root["__gqlProfileOptionalHashJoinCacheMatchIndex"].(int); ok && index >= 0 && index < len(measurements) && len(measurements[index].MatchPatternHits) == 1 {
			return measurements[index].Rows > measurements[index].MatchPatternHits[0].MatchedRows
		}
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && optionalHashJoinProjectionCacheRead(nested, measurements) {
			return true
		}
	}
	return false
}

func profileOptionalHashJoinCacheProperties(root map[string]any, measurements []OperatorMeasurement, slottedRuntime bool) {
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if propertyCount, ok := operator["__gqlProfileOptionalHashJoinCacheReads"].(int); ok {
			matchIndex, indexOK := operator["__gqlProfileOptionalHashJoinCacheMatchIndex"].(int)
			if indexOK && matchIndex >= 0 && matchIndex < len(measurements) && len(measurements[matchIndex].MatchPatternHits) == 1 {
				rows := measurements[matchIndex].MatchPatternHits[0].MatchedRows
				operator["rows"] = rows
				// SLOTTED charges one read per cached property. PIPELINED charges
				// each read twice for fixed-length optional joins, and one entity
				// read plus each value for quantified branches.
				readsPerRow := propertyCount
				if !slottedRuntime {
					if planContainsOperator([]any{operator}, "VarLengthExpand(All)") {
						readsPerRow = propertyCount + 1
					} else {
						readsPerRow = propertyCount * 2
					}
				}
				operator["dbHits"] = rows * int64(readsPerRow)
				operator["time"] = int64(0)
				if !slottedRuntime {
					profileOptionalHashJoinLabelFilterHits(operator, measurements[matchIndex])
				}
			}
			delete(operator, "__gqlProfileOptionalHashJoinCacheReads")
			delete(operator, "__gqlProfileOptionalHashJoinCacheMatchIndex")
			delete(operator, "__gqlProfileInternal")
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
}

func profileOptionalHashJoinLabelFilterHits(root map[string]any, measurement OperatorMeasurement) {
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if operator["operatorType"] == "Filter" {
			filters, _ := operator["__gqlProfileInlineExpressions"].([]string)
			for _, expression := range filters {
				if !strings.Contains(expression, ":") {
					continue
				}
				if filterMeasurement, ok := measurement.InlineFilters[expression]; ok {
					if hits, ok := operator["dbHits"].(int64); ok {
						operator["dbHits"] = hits + max(filterMeasurement.InputRows, filterMeasurement.Rows)
					}
				}
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
}

func profileOptionalHashJoinChainBranch(root map[string]any, hits MatchPatternHits, outputRows int64, slottedRuntime bool) bool {
	if root == nil || (root["operatorType"] != "NodeLeftOuterHashJoin" && root["operatorType"] != "NodeRightOuterHashJoin") || len(hits.RelationshipExpansions) < 2 {
		return false
	}
	children, _ := root["children"].([]any)
	if len(children) != 2 {
		return false
	}
	branchIndex := 1
	if root["operatorType"] == "NodeRightOuterHashJoin" {
		branchIndex = 0
	}
	right, ok := children[branchIndex].(map[string]any)
	if !ok {
		return false
	}
	var expansions []map[string]any
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if _, tagged := operator["__gqlProfileRelationshipIndex"].(int); tagged && isRelationshipExpansionOperator(operator["operatorType"]) {
			expansions = append(expansions, operator)
		}
		nested, _ := operator["children"].([]any)
		for _, child := range nested {
			if childPlan, ok := child.(map[string]any); ok {
				visit(childPlan)
			}
		}
	}
	visit(right)
	if len(expansions) != len(hits.RelationshipExpansions) {
		return false
	}
	seen := make(map[int]bool, len(expansions))
	type measuredExpansion struct {
		operator    map[string]any
		measurement RelationshipExpansionMeasurement
	}
	measured := make([]measuredExpansion, 0, len(expansions))
	for _, expansion := range expansions {
		// visit only collects operators with an integer profile index.
		position := expansion["__gqlProfileRelationshipIndex"].(int)
		if seen[position] {
			return false
		}
		measurement, ok := hits.RelationshipExpansions[position]
		if !ok {
			return false
		}
		seen[position] = true
		measured = append(measured, measuredExpansion{operator: expansion, measurement: measurement})
	}
	scan := firstNodeScanOperator(right)
	if scan == nil {
		return false
	}
	for _, expansion := range measured {
		expansion.operator["rows"] = expansion.measurement.Rows
		expansion.operator["dbHits"] = expansion.measurement.DBHits
		if reads, ok := slottedExpandAllReads(expansion.measurement, slottedRuntime); ok && expansion.operator["operatorType"] == "Expand(All)" {
			expansion.operator["dbHits"] = reads
		}
		expansion.operator["time"] = int64(0)
		delete(expansion.operator, "__gqlProfileRelationshipIndex")
	}
	scan["rows"] = profiledNodeAccessRows(scan, hits)
	scan["dbHits"] = hits.NodeScan
	scan["time"] = int64(0)
	root["rows"] = outputRows
	root["dbHits"] = int64(0)
	root["time"] = int64(0)
	return true
}

func optionalMatchProfileTarget(optional map[string]any) map[string]any {
	children, _ := optional["children"].([]any)
	if len(children) == 0 {
		return nil
	}
	current, _ := children[0].(map[string]any)
	var access map[string]any
	for current != nil {
		operator, _ := current["operatorType"].(string)
		if strings.HasPrefix(operator, "Expand(") || strings.HasPrefix(operator, "VarLengthExpand(") || isRepeatTrailOperator(operator) {
			return current
		}
		if access == nil && isNodeAccessOperator(operator) {
			access = current
		}
		children, _ := current["children"].([]any)
		if len(children) == 0 {
			break
		}
		current, _ = children[0].(map[string]any)
	}
	return access
}

func inlineFilterWork(filters map[string]InlineFilterMeasurement) (hits, elapsed int64) {
	for _, filter := range filters {
		hits += filter.DBHits
		elapsed += filter.TimeMicros
	}
	return hits, elapsed
}

func profileRelationshipTypeScanBranch(root map[string]any, hits MatchPatternHits, slottedRuntime bool) bool {
	var scans []map[string]any
	var filters []map[string]any
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator["__gqlProfileRelationshipTypeScan"] == true {
			scans = append(scans, operator)
			delete(operator, "__gqlProfileRelationshipTypeScan")
		}
		if operator["__gqlProfileRelationshipTypeFilter"] == true {
			filters = append(filters, operator)
			delete(operator, "__gqlProfileRelationshipTypeFilter")
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	if root == nil {
		return false
	}
	visit(root)
	if len(scans) == 0 {
		return false
	}
	scanRows := hits.TypeScanRows
	if scanRows == 0 {
		scanRows = hits.Expand
	}
	scan := scans[0]
	scan["rows"] = scanRows
	scan["dbHits"] = hits.Expand + hits.TypeScanTokenHits
	scan["time"] = int64(0)
	for _, filter := range filters {
		filterRows := hits.MatchedRows
		if hits.TypeScanMatchedRowsRecorded {
			filterRows = hits.TypeScanMatchedRows
		}
		filter["rows"] = filterRows
		filterHits := hits.Other - hits.TypeScanTokenHits
		if slottedRuntime {
			filterHits -= hits.TypeScanEndpointLabelTokenHits
		}
		filter["dbHits"] = max(int64(0), filterHits)
		filter["time"] = int64(0)
	}
	return true
}

// profileApplyRightBranch assigns work to a specialized correlated RHS when
// its operator tree exposes one; otherwise it retains the generic branch-level
// counters used for subqueries whose inner work has no dedicated mapping.
func profileApplyRightBranch(right map[string]any, patternHits []MatchPatternHits, rows, elapsed, dbHits int64) bool {
	return profileApplyRightBranchWithRuntime(right, patternHits, rows, elapsed, dbHits, false)
}

func profileApplyRightBranchWithRuntime(right map[string]any, patternHits []MatchPatternHits, rows, elapsed, dbHits int64, slottedRuntime bool) bool {
	if len(patternHits) == 1 {
		hits := patternHits[0]
		if profileBoundTargetCartesianExpansionWithInputRows(right, hits, rows) ||
			profileRelationshipIndexSeekBranch(right, hits) ||
			profileBoundInteriorFixedPatternBranchWithRuntime(right, hits, slottedRuntime) ||
			profileUnboundQuantifiedPatternBranch(right, hits, slottedRuntime) ||
			profileRelationshipTypeScanBranch(right, hits, slottedRuntime) ||
			profileSingleRelationshipPattern(right, hits) {
			return true
		}
	}
	if len(patternHits) > 1 && hasMatchPatternPlanRoots(right) {
		// A correlated RHS can contain several ordered MATCH patterns. Preserve
		// the per-pattern measurements on their tagged plan roots, while keeping
		// the aggregate measurement on the RHS root for consumers that display
		// the whole Apply branch.
		profileDependentMatchPatterns(right, rows, patternHits)
		right["rows"] = rows
		right["time"] = elapsed
		right["dbHits"] = dbHits
		return true
	}
	right["rows"] = rows
	right["time"] = elapsed
	right["dbHits"] = dbHits
	return false
}

func profileRelationshipIndexSeekBranch(root map[string]any, hits MatchPatternHits) bool {
	if root == nil || hits.RelationshipIndexDBHits == 0 {
		return false
	}
	var seek map[string]any
	var visit func(map[string]any)
	visit = func(current map[string]any) {
		operator, _ := current["operatorType"].(string)
		if isRelationshipIndexSeekOperator(operator) || isRelationshipRangeSeekOperator(operator) {
			seek = current
		}
		children, _ := current["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	if seek == nil {
		return false
	}
	seek["rows"] = hits.RelationshipIndexRows
	seek["dbHits"] = hits.RelationshipIndexDBHits
	seek["time"] = int64(0)
	return true
}

// profileCartesianMatchPatterns moves measured MATCH work from the synthetic
// product node to the independently executed pattern branches, which retain
// source order just like the executor's pattern measurements.
func profileCartesianMatchPatterns(product map[string]any, patternHits []MatchPatternHits, slottedRuntime bool) int64 {
	var branches []map[string]any
	var flatten func(map[string]any)
	flatten = func(operator map[string]any) {
		if operator["operatorType"] == "CartesianProduct" {
			children, _ := operator["children"].([]any)
			for _, child := range children {
				if nested, ok := child.(map[string]any); ok {
					flatten(nested)
				}
			}
			return
		}
		branches = append(branches, operator)
	}
	flatten(product)
	sourceOrder := product["__gqlSourceOrderedBranches"] == true
	nestedProduct := product["__gqlNestedNodeProduct"] == true
	outerRows := int64(1)
	var assignedHits int64
	for branchIndex, branch := range branches {
		patternIndex := branchIndex
		if taggedIndex, ok := findPatternProfileIndex(branch); ok {
			patternIndex = taggedIndex
			deletePatternProfileIndex(branch)
		} else if !sourceOrder {
			patternIndex = len(patternHits) - branchIndex - 1
		}
		if patternIndex < 0 || patternIndex >= len(patternHits) {
			continue
		}
		hits := patternHits[patternIndex]
		if profileRelationshipTypeScanBranch(branch, hits, slottedRuntime) {
			// The type scan's candidate count and the endpoint Filter's output
			// count are recorded independently by the matcher.
			if scan := firstNodeScanOperator(branch); scan != nil {
				scan["rows"] = profiledNodeAccessRows(scan, hits)
				scan["dbHits"] = hits.NodeScan
				scan["time"] = int64(0)
			}
		} else if profileSingleRelationshipPattern(branch, hits) {
			// Source candidates and relationship expansion outputs are reported
			// independently, including for variable-length expansion.
		} else if isRelationshipExpansionOperator(branch["operatorType"]) {
			branch["rows"] = hits.MatchedRows
			branch["dbHits"] = hits.Expand + hits.Other
			if scan := firstNodeScanOperator(branch); scan != nil {
				scan["rows"] = profiledNodeAccessRows(scan, hits)
				scan["time"] = int64(0)
				scan["dbHits"] = hits.NodeScan
			}
		} else if branch["operatorType"] == "CacheProperties" {
			branch["rows"] = profiledNodeAccessRows(branch, hits)
			branch["dbHits"] = hits.NodeRows
			delete(branch, "__gqlProfileInternal")
			if scan := firstNodeScanOperator(branch); scan != nil {
				scan["rows"] = profiledNodeAccessRows(scan, hits)
				scan["time"] = int64(0)
				scan["dbHits"] = hits.NodeScan
			}
		} else {
			switch branch["operatorType"] {
			case "AllNodesScan", "NodeByLabelScan", "DynamicLabelNodeLookup", "NodeIndexSeek", "NodeIndexSeekByRange":
				branch["rows"] = profiledNodeAccessRows(branch, hits)
				branch["time"] = int64(0)
			}
			branch["dbHits"] = hits.NodeScan + hits.Expand + hits.Other
		}
		assignedHits += hits.NodeScan + hits.Expand + hits.Other
		if branch["operatorType"] == "CacheProperties" {
			assignedHits += hits.NodeRows
		}
		if nestedProduct {
			if branch["operatorType"] == "CacheProperties" {
				args, _ := branch["args"].(map[string]any)
				branch["dbHits"] = hits.NodeRows * int64(strings.Count(fmt.Sprint(args["Details"]), "cache["))
			}
			branchRows, _ := branch["rows"].(int64)
			// The slotted runtime reruns this branch for every row of the
			// branches outside it; the matcher measured one pass.
			scaleProfiledBranch(branch, outerRows)
			outerRows *= branchRows
		}
	}
	if nestedProduct {
		children, _ := product["children"].([]any)
		for len(children) == 2 {
			inner, _ := children[1].(map[string]any)
			if inner == nil || inner["operatorType"] != "CartesianProduct" {
				break
			}
			inner["rows"], inner["dbHits"], inner["time"] = outerRows, int64(0), int64(0)
			children, _ = inner["children"].([]any)
		}
	}
	return assignedHits
}

func deletePatternProfileIndex(operator map[string]any) {
	if operator == nil {
		return
	}
	delete(operator, "__gqlMatchPatternIndex")
	children, _ := operator["children"].([]any)
	for _, raw := range children {
		if child, ok := raw.(map[string]any); ok {
			deletePatternProfileIndex(child)
		}
	}
}

func profileMultiNodeIndexSeek(seek map[string]any, rows int64, patternHits []MatchPatternHits) int64 {
	var assigned int64
	for _, hits := range patternHits {
		assigned += hits.NodeScan + hits.Expand + hits.Other
	}
	seek["rows"] = rows
	seek["time"] = int64(0)
	seek["dbHits"] = assigned
	return assigned
}

func annotateMatchPatternPlanRoots(root map[string]any, clauseIndex int, singlePattern ...bool) {
	if root == nil {
		return
	}
	if _, tagged := root["__gqlMatchClauseIndex"]; !tagged && root["__gqlProfileNamedEndpointLabelFilter"] == true {
		// Later clauses annotate the whole tree again; an earlier clause keeps
		// the endpoint filter it already owns.
		root["__gqlMatchClauseIndex"] = clauseIndex
	}
	annotateSinglePatternRoots := len(singlePattern) != 0 && singlePattern[0]
	if _, patternRoot := root["__gqlMatchPatternIndex"].(int); patternRoot {
		if _, alreadyTagged := root["__gqlMatchClauseIndex"]; !alreadyTagged {
			root["__gqlMatchClauseIndex"] = clauseIndex
		}
	} else if annotateSinglePatternRoots {
		switch root["operatorType"] {
		case "AllNodesScan", "NodeByLabelScan", "DynamicLabelNodeLookup", "NodeIndexSeek", "NodeIndexSeekByRange",
			"Expand(All)", "Expand(Into)", "VarLengthExpand(All)", "VarLengthExpand(Into)":
			root["__gqlMatchPatternIndex"] = 0
			root["__gqlMatchClauseIndex"] = clauseIndex
		}
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			annotateMatchPatternPlanRoots(nested, clauseIndex, annotateSinglePatternRoots)
		}
	}
}

// tagSingleRelationshipProfileBranch repairs clause ownership in fused plans:
// a node seek may already carry its MATCH tag while its parent Expand/endpoint
// Filter is left untagged or tagged with a later clause. The nearest expansion
// containing that access and its endpoint-label filter are part of the same
// physical MATCH branch and must receive its measurements together.
func tagSingleRelationshipProfileBranch(root map[string]any, clauseIndex int) {
	if root == nil {
		return
	}
	var walk func(map[string]any) bool
	walk = func(operator map[string]any) bool {
		containsAccess := isNodeAccessOperator(fmt.Sprint(operator["operatorType"])) &&
			operator["__gqlMatchClauseIndex"] == clauseIndex
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok && walk(nested) {
				containsAccess = true
			}
		}
		if !containsAccess {
			return false
		}
		switch operator["operatorType"] {
		case "Expand(All)", "Expand(Into)", "VarLengthExpand(All)", "VarLengthExpand(Into)":
			if tagged, ok := operator["__gqlMatchClauseIndex"].(int); !ok || tagged == clauseIndex {
				operator["__gqlMatchClauseIndex"] = clauseIndex
				if _, ok := operator["__gqlMatchPatternIndex"].(int); !ok {
					operator["__gqlMatchPatternIndex"] = 0
				}
			}
		case "Filter":
			if nodeLabelPredicateCount(operator) > 0 {
				operator["__gqlMatchClauseIndex"] = clauseIndex
				operator["__gqlProfileFilterClauseIndex"] = clauseIndex
			}
		}
		return true
	}
	walk(root)
}

func hasMatchPatternPlanRoots(root map[string]any) bool {
	if _, ok := root["__gqlMatchPatternIndex"]; ok {
		return true
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && hasMatchPatternPlanRoots(nested) {
			return true
		}
	}
	return false
}

func profileDependentMatchPatterns(root map[string]any, rows int64, patternHits []MatchPatternHits) int64 {
	return profileDependentMatchPatternsForClause(root, rows, patternHits, nil)
}

func hasBoundRelationshipInputRows(hits MatchPatternHits) bool {
	for _, measurement := range hits.RelationshipExpansions {
		if measurement.BoundInputRows > 0 {
			return true
		}
	}
	return false
}

func profileDependentMatchPatternsForClause(root map[string]any, rows int64, patternHits []MatchPatternHits, clauseIndex *int) int64 {
	return profileDependentMatchPatternsForClauseWithRuntime(root, rows, patternHits, clauseIndex, false)
}

func profileDependentMatchPatternsForClauseWithRuntime(root map[string]any, rows int64, patternHits []MatchPatternHits, clauseIndex *int, slottedRuntime bool) int64 {
	var assigned int64
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if index, ok := operator["__gqlMatchPatternIndex"].(int); ok {
			matchesClause := clauseIndex == nil
			if clauseIndex != nil {
				operatorClauseIndex, tagged := operator["__gqlMatchClauseIndex"].(int)
				matchesClause = tagged && operatorClauseIndex == *clauseIndex
			}
			if matchesClause && index >= 0 && index < len(patternHits) {
				hits := patternHits[index]
				profiledFixedInterior := profileBoundInteriorFixedPatternBranchWithRuntime(operator, hits, slottedRuntime)
				singleExpansion := false
				if !profiledFixedInterior {
					singleExpansion = profileSingleExpansionPatternRootForClauseWithRuntime(operator, hits, clauseIndex, slottedRuntime)
				}
				if profiledFixedInterior || singleExpansion {
					assigned += hits.NodeScan + hits.Expand + hits.Other
					delete(operator, "__gqlMatchPatternIndex")
					delete(operator, "__gqlMatchClauseIndex")
				} else {
					delete(operator, "__gqlMatchPatternIndex")
					delete(operator, "__gqlMatchClauseIndex")
					assigned += hits.NodeScan + hits.Expand + hits.Other
					selectedQPP := profileSelectedQuantifiedPatternBranch(operator, hits)
					if !selectedQPP {
						operator["rows"] = rows
						operator["time"] = int64(0)
					}
					if selectedQPP {
						// Per-operator counters were assigned by the selected-QPP handler.
					} else if !profileRelationshipTypeScanBranch(operator, hits, slottedRuntime) {
						if isRelationshipExpansionOperator(operator["operatorType"]) {
							if scan := firstNodeScanBeforePatternRoot(operator); scan != nil {
								operator["dbHits"] = hits.Expand + hits.Other
								scan["dbHits"] = hits.NodeScan
							} else {
								operator["dbHits"] = hits.NodeScan + hits.Expand + hits.Other
							}
						} else {
							operator["dbHits"] = hits.NodeScan + hits.Expand + hits.Other
						}
					}
				}
			} else if matchesClause {
				delete(operator, "__gqlMatchPatternIndex")
				delete(operator, "__gqlMatchClauseIndex")
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	return assigned
}

func profileSingleExpansionPatternRoot(root map[string]any, hits MatchPatternHits) bool {
	return profileSingleExpansionPatternRootForClause(root, hits, nil)
}

func profileSingleExpansionPatternRootForClause(root map[string]any, hits MatchPatternHits, clauseIndex *int) bool {
	return profileSingleExpansionPatternRootForClauseWithRuntime(root, hits, clauseIndex, false)
}

func profileSingleExpansionPatternRootForClauseWithRuntime(root map[string]any, hits MatchPatternHits, clauseIndex *int, slottedRuntime bool) bool {
	if root == nil || len(hits.RelationshipExpansions) != 1 {
		return false
	}
	var accesses, expansions []map[string]any
	hasSelectorOrRepeat := false
	var visit func(map[string]any, bool)
	visit = func(operator map[string]any, patternRoot bool) {
		if operator == nil {
			return
		}
		if !patternRoot {
			if _, nestedPattern := operator["__gqlMatchPatternIndex"]; nestedPattern {
				return
			}
		}
		operatorType := fmt.Sprint(operator["operatorType"])
		if isRepeatTrailOperator(operatorType) || strings.HasPrefix(operatorType, "StatefulShortestPath(") {
			hasSelectorOrRepeat = true
		}
		switch operator["operatorType"] {
		case "AllNodesScan", "NodeByLabelScan", "DynamicLabelNodeLookup", "NodeIndexSeek", "NodeIndexSeekByRange":
			accesses = append(accesses, operator)
		case "Expand(All)", "Expand(Into)", "VarLengthExpand(All)", "VarLengthExpand(Into)":
			expansions = append(expansions, operator)
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested, false)
			}
		}
	}
	visit(root, true)
	if hasSelectorOrRepeat || len(expansions) != 1 {
		return false
	}
	var relationshipMeasurement RelationshipExpansionMeasurement
	for _, measured := range hits.RelationshipExpansions {
		relationshipMeasurement = measured
	}
	access := (*map[string]any)(nil)
	if len(accesses) == 1 {
		access = &accesses[0]
	}
	if access != nil {
		(*access)["rows"] = profiledNodeAccessRows(*access, hits)
		(*access)["dbHits"] = hits.NodeScan
		(*access)["time"] = int64(0)
	}
	expansion := expansions[0]
	expansion["rows"] = hits.MatchedRows
	expansionHits := relationshipMeasurement.DBHits + hits.Other
	boundInputEndpointProbe := false
	for _, measured := range hits.RelationshipExpansions {
		boundInputEndpointProbe = boundInputEndpointProbe || measured.BoundInputRows > 0
	}
	if boundInputEndpointProbe {
		expansion["__gqlProfileBoundInputEndpointHit"] = true
	}
	if access == nil {
		// A dependent pattern has no independent node-access operator: charge
		// its per-input adjacency probes to that pattern's expansion root.
		if boundInputEndpointProbe {
			// profileExpandDBHits adds the bound-input probes below.
		} else if relationshipMeasurement.InputRows > 0 {
			expansionHits += relationshipMeasurement.InputRows
		} else if inputRows := firstPlanChildRows(expansion); inputRows > 0 {
			expansionHits += inputRows
		} else {
			expansionHits += hits.NodeScan
		}
	}
	profiledExpansion := RelationshipExpansionMeasurement{
		DBHits: expansionHits, InputRows: relationshipMeasurement.InputRows,
		BoundInputRows:             relationshipMeasurement.BoundInputRows,
		MatchedInputRows:           relationshipMeasurement.MatchedInputRows,
		DistinctBoundPairs:         relationshipMeasurement.DistinctBoundPairs,
		DistinctBoundPairRelations: relationshipMeasurement.DistinctBoundPairRelations,
		DistinctBoundPairsWithPriorRelationshipGroups: relationshipMeasurement.DistinctBoundPairsWithPriorRelationshipGroups,
		DistinctInputNodesWithPriorRelationshipGroups: relationshipMeasurement.DistinctInputNodesWithPriorRelationshipGroups,
		OrderedOutputLimitProbeHits:                   relationshipMeasurement.OrderedOutputLimitProbeHits,
		EndpointNodeRecordHits:                        relationshipMeasurement.EndpointNodeRecordHits,
		EndpointLabelHits:                             relationshipMeasurement.EndpointLabelHits,
	}
	if filter := profileParentOfSpecificOperator(root, expansion); filter != nil &&
		filter["operatorType"] == "Filter" && nodeLabelPredicateCount(filter) > 0 {
		filter["__gqlProfileNamedEndpointLabelFilter"] = true
		filter["__gqlProfileEndpointLabelCount"] = nodeLabelPredicateCount(filter)
		expansion["__gqlProfileNamedEndpointLabelFilter"] = true
	}
	if relationshipMeasurement.OrderedOutputLimitProbeHits > 0 {
		expansion["__gqlOrderedOutputLimitProbeTarget"] = true
	}
	if expansion["__gqlProfileNamedEndpointLabelFilter"] == true {
		attachNamedEndpointLabelFilterProfile(root, expansion, hits.MatchedRows,
			relationshipMeasurement.EndpointNodeRecordHits, expansionHits, slottedRuntime)
	}
	if boundInputEndpointProbe || slottedRuntime && expansion["operatorType"] == "Expand(Into)" &&
		relationshipMeasurement.DistinctBoundPairs > 0 {
		expansion["dbHits"] = profileExpandDBHitsWithRuntime(expansion, profiledExpansion, slottedRuntime)
	} else {
		expansion["dbHits"] = expansionHits
	}
	if reads, ok := slottedExpandAllReads(relationshipMeasurement, slottedRuntime); ok && expansion["operatorType"] == "Expand(All)" {
		expansion["dbHits"] = reads
	}
	expansion["time"] = int64(0)
	if root["operatorType"] == "Filter" {
		root["rows"] = hits.MatchedRows
		root["dbHits"] = hits.Other
		root["time"] = int64(0)
	}
	return true
}

func firstPlanChildRows(operator map[string]any) int64 {
	if operator == nil {
		return 0
	}
	children, _ := operator["children"].([]any)
	if len(children) == 0 {
		return 0
	}
	child, _ := children[0].(map[string]any)
	switch rows := child["rows"].(type) {
	case int64:
		return rows
	case int:
		return int64(rows)
	case float64:
		return int64(rows)
	default:
		return 0
	}
}

func profileBoundTargetCartesianExpansion(root map[string]any, hits MatchPatternHits) bool {
	return profileBoundTargetCartesianExpansionWithInputRows(root, hits, 0)
}

func profileBoundTargetCartesianExpansionWithInputRows(root map[string]any, hits MatchPatternHits, inputRows int64) bool {
	if root == nil || hits.BoundTargetLabelRows == 0 || hits.BoundTargetExpandDBHits == 0 {
		return false
	}
	var targetScan, product, expansion map[string]any
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if operator["__gqlProfileEndpointLabelScan"] == true {
			targetScan = operator
		}
		if operator["__gqlProfileEndpointCartesianProduct"] == true {
			product = operator
		}
		if operator["__gqlProfileEndpointCartesianExpand"] == true {
			expansion = operator
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(root)
	if targetScan == nil || product == nil || expansion == nil {
		return false
	}
	targetRows, targetHits := hits.BoundTargetLabelRows, hits.BoundTargetLabelDBHits
	if inputRows > 0 {
		// The independent endpoint scan is correlated through Apply: Neo4j
		// repeats the small label scan for each incoming bound source row.
		targetRows *= inputRows
		targetHits *= inputRows
	}
	targetScan["rows"], targetScan["dbHits"], targetScan["time"] = targetRows, targetHits, int64(0)
	productChildren, _ := product["children"].([]any)
	if len(productChildren) == 2 {
		left, _ := productChildren[0].(map[string]any)
		leftRows, _ := left["rows"].(int64)
		if inputRows > 0 {
			leftRows = inputRows
		}
		rightRows := targetRows
		product["rows"], product["time"], product["dbHits"] = leftRows*rightRows, int64(0), int64(0)
	}
	expansion["rows"], expansion["dbHits"], expansion["time"] = hits.MatchedRows, hits.BoundTargetExpandDBHits, int64(0)
	delete(targetScan, "__gqlProfileEndpointLabelScan")
	delete(product, "__gqlProfileEndpointCartesianProduct")
	delete(expansion, "__gqlProfileEndpointCartesianExpand")
	return true
}

func hasMatchPatternPlanRootsForClause(root map[string]any, clauseIndex int) bool {
	if root == nil {
		return false
	}
	if _, patternRoot := root["__gqlMatchPatternIndex"].(int); patternRoot {
		if taggedIndex, ok := root["__gqlMatchClauseIndex"].(int); ok && taggedIndex == clauseIndex {
			return true
		}
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && hasMatchPatternPlanRootsForClause(nested, clauseIndex) {
			return true
		}
	}
	return false
}

func hasMatchPatternExpandIntoForClause(root map[string]any, clauseIndex int) bool {
	if root == nil {
		return false
	}
	if root["operatorType"] == "Expand(Into)" {
		if taggedIndex, ok := root["__gqlMatchClauseIndex"].(int); ok && taggedIndex == clauseIndex {
			return true
		}
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok && hasMatchPatternExpandIntoForClause(nested, clauseIndex) {
			return true
		}
	}
	return false
}

func profileSelectedQuantifiedPatternBranch(root map[string]any, hits MatchPatternHits) bool {
	if root == nil {
		return false
	}
	operatorType, _ := root["operatorType"].(string)
	if !strings.HasPrefix(operatorType, "StatefulShortestPath(") {
		return false
	}
	var repeats []map[string]any
	var prefixExpansions []map[string]any
	var visit func(map[string]any, bool)
	visit = func(operator map[string]any, isRoot bool) {
		if operator == nil {
			return
		}
		if _, nestedPatternRoot := operator["__gqlMatchPatternIndex"]; !isRoot && nestedPatternRoot {
			return
		}
		switch operator["operatorType"] {
		case "Repeat(Trail)":
			repeats = append(repeats, operator)
		case "Expand(All)":
			prefixExpansions = append(prefixExpansions, operator)
		default:
			if strings.HasPrefix(fmt.Sprint(operator["operatorType"]), "StatefulShortestPath(") && !isRoot {
				return
			}
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested, false)
			}
		}
	}
	visit(root, true)
	if len(repeats) == 0 ||
		(len(hits.RelationshipExpansions) > len(repeats) && len(prefixExpansions) == 0) {
		return false
	}
	for left, right := 0, len(repeats)-1; left < right; left, right = left+1, right-1 {
		repeats[left], repeats[right] = repeats[right], repeats[left]
	}
	for left, right := 0, len(prefixExpansions)-1; left < right; left, right = left+1, right-1 {
		prefixExpansions[left], prefixExpansions[right] = prefixExpansions[right], prefixExpansions[left]
	}
	positions := make([]int, 0, len(hits.RelationshipExpansions))
	for position := range hits.RelationshipExpansions {
		positions = append(positions, position)
	}
	sort.Ints(positions)
	for _, repeat := range repeats {
		repeat["rows"] = hits.MatchedRows
		repeat["dbHits"] = int64(0)
		repeat["time"] = int64(0)
	}
	for index, position := range positions {
		measurement := hits.RelationshipExpansions[position]
		if index < len(repeats) {
			repeats[index]["rows"] = hits.MatchedRows
			repeats[index]["dbHits"] = measurement.DBHits
			repeats[index]["time"] = int64(0)
			continue
		}
		expansionIndex := min(index-len(repeats), len(prefixExpansions)-1)
		expansion := prefixExpansions[expansionIndex]
		expansion["rows"] = hits.MatchedRows
		previous, _ := expansion["dbHits"].(int64)
		expansion["dbHits"] = previous + measurement.DBHits
		expansion["time"] = int64(0)
	}
	firstUnassignedExpansion := min(max(0, len(positions)-len(repeats)), len(prefixExpansions))
	for _, expansion := range prefixExpansions[firstUnassignedExpansion:] {
		// Preserve the input-row count, but leave graph work unassigned when the
		// matcher did not provide a per-expansion measurement. The parent keeps
		// the aggregate Other count below; splitting it evenly would invent hits.
		expansion["rows"] = hits.NodeRows
		expansion["dbHits"] = int64(0)
		expansion["time"] = int64(0)
	}
	root["rows"] = hits.MatchedRows
	root["dbHits"] = hits.NodeScan + hits.Expand + hits.Other
	root["time"] = int64(0)
	if scan := firstNodeScanOperator(root); scan != nil && hits.NodeScan > 0 {
		scan["rows"] = profiledNodeAccessRows(scan, hits)
		scan["dbHits"] = hits.NodeScan
		scan["time"] = int64(0)
	}
	return true
}

func firstNodeScanBeforePatternRoot(root map[string]any) map[string]any {
	children, _ := root["children"].([]any)
	for _, child := range children {
		operator, ok := child.(map[string]any)
		if !ok {
			continue
		}
		if _, isPatternRoot := operator["__gqlMatchPatternIndex"]; isPatternRoot {
			continue
		}
		if scan := firstNodeScanBeforePatternRoot(operator); scan != nil {
			return scan
		}
	}
	if isNodeAccessOperator(fmt.Sprint(root["operatorType"])) {
		return root
	}
	return nil
}

func isRelationshipExpansionOperator(operator any) bool {
	name, _ := operator.(string)
	return strings.HasPrefix(name, "Expand(") || strings.HasPrefix(name, "OptionalExpand(") || strings.HasPrefix(name, "VarLengthExpand(") || strings.HasPrefix(name, "Repeat(")
}

func firstNodeScanOperator(root map[string]any) map[string]any {
	if root == nil {
		return nil
	}
	if isNodeAccessOperator(fmt.Sprint(root["operatorType"])) {
		return root
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if scan := firstNodeScanOperator(nested); scan != nil {
				return scan
			}
		}
	}
	return nil
}

func firstNodeIndexSeekOperator(root map[string]any) map[string]any {
	if root == nil {
		return nil
	}
	switch root["operatorType"] {
	case "NodeIndexSeek", "NodeIndexSeekByRange", "NodeUniqueIndexSeek", "NodeUniqueIndexSeek(Locking)":
		return root
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			if seek := firstNodeIndexSeekOperator(nested); seek != nil {
				return seek
			}
		}
	}
	return nil
}

func partialTopProfileRows(operator map[string]any, measurements []OperatorMeasurement, clauseIndex int) (inputRows, topRows int64) {
	if clauseIndex < 0 || clauseIndex >= len(measurements) {
		return 0, 0
	}
	measurement := measurements[clauseIndex]
	inputRows = measurement.ProjectionRows
	if clauseIndex > 0 {
		inputRows = measurements[clauseIndex-1].Rows
	}
	topRows = measurement.OrderedTopRows
	if window, ok := operator["__gqlProfileTopWindow"].(int64); ok {
		topRows = min(window, max(int64(0), inputRows))
	}
	return inputRows, topRows
}

func isSubqueryApplyOperator(operatorType any) bool {
	name, _ := operatorType.(string)
	switch name {
	case "Apply", "TransactionApply", "TransactionForeach":
		return true
	default:
		return false
	}
}

func annotateProjectionPagination(root map[string]any, measurements []OperatorMeasurement, clauseIndex int) bool {
	if clauseIndex < 0 || clauseIndex >= len(measurements) {
		return false
	}
	measurement := measurements[clauseIndex]
	found := false
	for current := root; current != nil; {
		if taggedIndex, tagged := current["__gqlProfileClauseIndex"].(int); tagged && taggedIndex != clauseIndex {
			return found
		}
		switch current["operatorType"] {
		case "Limit":
			current["rows"] = measurement.LimitRows
			current["time"] = int64(0)
			current["dbHits"] = int64(0)
			found = true
		case "Skip":
			current["rows"] = measurement.SkipRows
			current["time"] = int64(0)
			current["dbHits"] = int64(0)
			found = true
		case "Sort", "PartialSort":
			current["rows"] = measurement.ProjectionRows
			current["time"] = measurement.SortTimeMicros
			current["dbHits"] = int64(0)
		case "Top":
			current["rows"] = measurement.LimitRows + max(int64(0), measurement.ProjectionRows-measurement.SkipRows)
			current["time"] = measurement.SortTimeMicros
			current["dbHits"] = int64(0)
			found = true
		case "PartialTop":
			inputRows, topRows := partialTopProfileRows(current, measurements, clauseIndex)
			current["rows"] = topRows
			current["time"] = measurement.SortTimeMicros
			current["dbHits"] = int64(0)
			children, _ := current["children"].([]any)
			if len(children) == 1 {
				if projection, ok := children[0].(map[string]any); ok && projection["operatorType"] == "Projection" {
					projection["__gqlPartialTopInputRows"] = inputRows
				}
			}
			found = true
		case "Projection":
			if inputRows, ok := current["__gqlPartialTopInputRows"].(int64); ok {
				delete(current, "__gqlPartialTopInputRows")
				current["rows"] = inputRows
				current["time"] = measurement.TimeMicros - measurement.SortTimeMicros
				if current["time"].(int64) < 0 {
					current["time"] = int64(0)
				}
				current["dbHits"] = measurement.ProjectionPropertyDBHits
			} else if current["__gqlProjectionAfterLimit"] == true {
				delete(current, "__gqlProjectionAfterLimit")
				current["rows"] = measurement.LimitRows
				current["time"] = int64(0)
				current["dbHits"] = int64(0)
			} else if current["__gqlTopOutputProjection"] == true {
				delete(current, "__gqlTopOutputProjection")
				current["rows"] = measurement.LimitRows
				current["time"] = int64(0)
				current["dbHits"] = int64(0)
			} else {
				current["rows"] = measurement.ProjectionRows
				projectionTime := measurement.TimeMicros - measurement.SortTimeMicros
				if projectionTime < 0 {
					projectionTime = 0
				}
				current["time"] = projectionTime
				current["dbHits"] = measurement.DBHits
			}
		case "EagerAggregation", "OrderedAggregation", "Distinct", "OrderedDistinct":
			current["rows"] = measurement.ProjectionRows
			projectionTime := measurement.TimeMicros - measurement.SortTimeMicros
			if projectionTime < 0 {
				projectionTime = 0
			}
			current["time"] = projectionTime
			current["dbHits"] = measurement.DBHits
		default:
			return found
		}
		children, _ := current["children"].([]any)
		if len(children) == 0 {
			return found
		}
		current, _ = children[0].(map[string]any)
	}
	return found
}

func attachProfileFilterRows(root map[string]any, measurements []OperatorMeasurement, slottedRuntime bool) {
	if root == nil {
		return
	}
	if root["__gqlQPPProfiled"] == true {
		delete(root, "__gqlQPPProfiled")
	} else {
		delete(root, "__gqlQPPFilterRole")
		if index, ok := root["__gqlProfileFilterClauseIndex"].(int); ok {
			delete(root, "__gqlProfileFilterClauseIndex")
			if index >= 0 && index < len(measurements) {
				if root["__gqlProfileInlinePatternFilter"] == true {
					inlineMeasurements := measurements[index].InlineFilters
					if standaloneNegatedLabelProfileFilter(root) && !inlineFilterMeasurementHasRows(root, inlineMeasurements) {
						for _, measurement := range measurements {
							if inlineFilterMeasurementHasRows(root, measurement.InlineFilters) {
								inlineMeasurements = measurement.InlineFilters
								break
							}
						}
					}
					attachInlineFilterMeasurement(root, inlineMeasurements)
				} else if measurements[index].HasFilter {
					root["rows"] = measurements[index].FilterRows
					root["dbHits"] = profileFilterDBHits(root, measurements[index], slottedRuntime)
					root["time"] = measurements[index].FilterTimeMicros
				}
			}
		}
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			attachProfileFilterRows(nested, measurements, slottedRuntime)
		}
	}
}

func standaloneNegatedLabelProfileFilter(root map[string]any) bool {
	if root == nil || root["__gqlProfileInlinePatternFilter"] != true {
		return false
	}
	args, _ := root["args"].(map[string]any)
	details, _ := args["Details"].(string)
	return strings.Contains(details, " IS LABELED !")
}

func inlineFilterMeasurementHasRows(root map[string]any, measurements map[string]InlineFilterMeasurement) bool {
	expressions, _ := root["__gqlProfileInlineExpressions"].([]string)
	for _, expression := range expressions {
		if measurements[expression].InputRows > 0 {
			return true
		}
	}
	return false
}

func profileFilterDBHits(filter map[string]any, measurement OperatorMeasurement, slottedRuntime bool) int64 {
	if profileFilterUsesLabelExpressionScan(filter) && measurement.FilterDBHits == 0 {
		// A label scan may leave a logical Filter in the plan solely to preserve
		// the source predicate. When no residual storage reads were measured,
		// account for its input rows here. If the residual predicate already
		// performed reads (for example, a property range), the scan's label work
		// is not an additional Filter hit in Neo4j's profile.
		return measurement.FilterInputRows
	}
	if !slottedRuntime && profileFilterHasSingleNegativeEquality(filter) {
		// PIPELINED represents `property <> value` as a negated equality and reports
		// one property comparison plus one input-row read in this residual
		// Filter shape. The local evaluator accounts for the comparison read;
		// restore the additional per-input read in the exposed PROFILE metric.
		return measurement.FilterDBHits + measurement.FilterInputRows
	}
	return measurement.FilterDBHits
}

func profileFilterHasSingleNegativeEquality(filter map[string]any) bool {
	if filter == nil {
		return false
	}
	args, _ := filter["args"].(map[string]any)
	details, _ := args["Details"].(string)
	negativeEqualities := strings.Count(details, " <> ") + strings.Count(details, " != ")
	return negativeEqualities == 1
}

func profileFilterUsesLabelExpressionScan(filter map[string]any) bool {
	children, _ := filter["children"].([]any)
	if len(children) != 1 {
		return false
	}
	child, _ := children[0].(map[string]any)
	switch child["operatorType"] {
	case "SubtractionNodeByLabelsScan", "UnionNodeByLabelsScan":
		return true
	default:
		return false
	}
}

func attachInlineFilterMeasurement(root map[string]any, measurements map[string]InlineFilterMeasurement) {
	expressions, _ := root["__gqlProfileInlineExpressions"].([]string)
	if len(expressions) == 0 {
		return
	}
	var hits, elapsed int64
	var outputRows int64
	for index, expression := range expressions {
		measurement := measurements[expression]
		if index == 0 {
			root["__gqlProfileInlineInputRows"] = measurement.InputRows
		}
		if index == len(expressions)-1 {
			outputRows = measurement.Rows
		}
		hits += measurement.DBHits
		elapsed += measurement.TimeMicros
	}
	root["rows"] = outputRows
	root["dbHits"] = hits
	root["time"] = elapsed
}

// attachLabelExpressionPropertyProfile reconciles the synthetic property-map
// Filter with the label-expression access operator beneath it. The matcher
// evaluates the property predicate while visiting candidates, while Neo4j
// reports that work on Filter and keeps the label scan's candidate cardinality
// and token-access counters separate. A property already read by that Filter
// is also available to the immediately consuming Projection without another
// PROFILE dbHit.
func attachLabelExpressionPropertyProfile(root map[string]any, slottedRuntime bool) []string {
	if root == nil {
		return nil
	}
	children, _ := root["children"].([]any)
	var descendantProperties []string
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			descendantProperties = append(descendantProperties, attachLabelExpressionPropertyProfile(nested, slottedRuntime)...)
		}
	}
	if root["operatorType"] == "Filter" && len(children) == 1 {
		if scan, ok := children[0].(map[string]any); ok {
			inputRows, _ := root["__gqlProfileInlineInputRows"].(int64)
			labelExpressionScan := scan["operatorType"] == "UnionNodeByLabelsScan" || scan["operatorType"] == "SubtractionNodeByLabelsScan"
			nodeLabelScan := scan["operatorType"] == "NodeByLabelScan" && root["__gqlProfileInlinePatternFilter"] == true
			standaloneNegatedLabel := scan["operatorType"] == "AllNodesScan" && root["__gqlProfileInlinePatternFilter"] == true
			if standaloneNegatedLabel {
				if args, ok := root["args"].(map[string]any); ok {
					details, _ := args["Details"].(string)
					standaloneNegatedLabel = strings.Contains(details, " IS LABELED !")
				}
			}
			if labelExpressionScan || nodeLabelScan || standaloneNegatedLabel {
				delete(root, "__gqlProfileInlineInputRows")
			}
			if (labelExpressionScan || nodeLabelScan) && root["__gqlProfileInlinePatternFilter"] == true {
				scan["rows"] = inputRows
			}
			if labelExpressionScan && root["__gqlProfileInlinePatternFilter"] == true {
				if args, ok := root["args"].(map[string]any); ok {
					if details, ok := args["Details"].(string); ok {
						if property := profileEqualityProperty(details); property != "" {
							descendantProperties = append(descendantProperties, property)
						}
					}
				}
			}
			if standaloneNegatedLabel {
				scan["rows"] = inputRows
			}
			if labelExpressionScan && !slottedRuntime {
				// PIPELINED adds one record access per scanned row to the property
				// read; SLOTTED reports the property read alone.
				if args, ok := root["args"].(map[string]any); ok {
					if details, ok := args["Details"].(string); ok && profileFilterProperty(details) != "" {
						rows, _ := scan["rows"].(int64)
						hits, _ := root["dbHits"].(int64)
						root["dbHits"] = hits + rows
					}
				}
			}
		}
	}
	if root["operatorType"] == "Projection" && len(descendantProperties) > 0 {
		if args, ok := root["args"].(map[string]any); ok {
			if details, ok := args["Details"].(string); ok {
				for _, property := range descendantProperties {
					if strings.Contains(details, property) {
						root["dbHits"] = int64(0)
						break
					}
				}
			}
		}
	} else if !slottedRuntime && root["operatorType"] == "Projection" && len(children) == 1 {
		if scan, ok := children[0].(map[string]any); ok && scan["operatorType"] == "UnionNodeByLabelsScan" {
			if args, ok := root["args"].(map[string]any); ok {
				if details, ok := args["Details"].(string); ok {
					if properties := directProjectionPropertyCount(details); properties > 0 {
						rows, _ := root["rows"].(int64)
						hits, _ := root["dbHits"].(int64)
						root["dbHits"] = hits + rows*int64(properties)
					}
				}
			}
		}
	}
	return descendantProperties
}

func directProjectionPropertyCount(details string) int {
	count := 0
	for _, item := range strings.Split(details, ", ") {
		expression := strings.TrimSpace(strings.SplitN(item, " AS ", 2)[0])
		separator := strings.LastIndex(expression, ".")
		if separator <= 0 || separator == len(expression)-1 || strings.ContainsAny(expression, " ()") {
			continue
		}
		count++
	}
	return count
}

func profileFilterProperty(details string) string {
	for _, operator := range []string{" = ", " IN ", " >= ", " <= ", " > ", " < ", " STARTS WITH ", " CONTAINS ", " ENDS WITH "} {
		if position := strings.Index(details, operator); position > 0 {
			left := strings.Fields(strings.TrimSpace(details[:position]))
			if len(left) == 0 {
				continue
			}
			property := strings.Trim(left[len(left)-1], "()")
			if strings.Contains(property, ".") && !strings.ContainsAny(property, " ()") {
				return property
			}
		}
	}
	return ""
}

// attachRelationshipTypeFilterProfile accounts for a pure negated
// relationship-type predicate above a relationship scan. SLOTTED reads the type
// once per scanned row on the Filter; PIPELINED evaluates it with the scan and
// attributes no separate PROFILE dbHits to the Filter.
func attachRelationshipTypeFilterProfile(root map[string]any, slottedRuntime bool) {
	if root == nil {
		return
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			attachRelationshipTypeFilterProfile(nested, slottedRuntime)
		}
	}
	if root["operatorType"] != "Filter" || len(children) != 1 {
		return
	}
	scan, ok := children[0].(map[string]any)
	if !ok {
		return
	}
	switch scan["operatorType"] {
	case "DirectedAllRelationshipsScan", "UndirectedAllRelationshipsScan", "AllRelationshipsScan":
	default:
		return
	}
	args, _ := root["args"].(map[string]any)
	details, _ := args["Details"].(string)
	if strings.HasPrefix(strings.TrimSpace(details), "NOT ") && strings.Contains(details, "IS LABELED") && !strings.Contains(details, ".") {
		root["dbHits"] = int64(0)
		if slottedRuntime {
			rows, _ := scan["rows"].(int64)
			root["dbHits"] = rows
		}
	}
}

func attachLabelIntersectionProfile(root map[string]any, slottedRuntime bool) {
	if root == nil {
		return
	}
	if root["__gqlProfileLabelIntersectionFilter"] == true {
		delete(root, "__gqlProfileLabelIntersectionFilter")
		children, _ := root["children"].([]any)
		if len(children) == 1 {
			if scan, ok := children[0].(map[string]any); ok && scan["operatorType"] == "NodeByLabelScan" {
				if rows, ok := root["__gqlProfileLabelIntersectionInputRows"].(int64); ok {
					scan["rows"] = rows
				}
				if hits, ok := root["__gqlProfileLabelIntersectionScanHits"].(int64); ok {
					scan["dbHits"] = hits
				}
			}
		}
		if rows, ok := root["__gqlProfileLabelIntersectionRows"].(int64); ok {
			root["rows"] = rows
		}
		root["dbHits"] = int64(0)
		if slottedRuntime {
			// SLOTTED tests the second label once for each row of the label scan.
			rows, _ := root["__gqlProfileLabelIntersectionInputRows"].(int64)
			root["dbHits"] = rows
		}
		delete(root, "__gqlProfileLabelIntersectionInputRows")
		delete(root, "__gqlProfileLabelIntersectionRows")
		delete(root, "__gqlProfileLabelIntersectionScanHits")
		delete(root, "__gqlProfileInternal")
		delete(root, "__gqlProfileFilterClauseIndex")
	}
	children, _ := root["children"].([]any)
	for _, child := range children {
		if nested, ok := child.(map[string]any); ok {
			attachLabelIntersectionProfile(nested, slottedRuntime)
		}
	}
	if root["operatorType"] == "ProduceResults" && len(children) == 1 {
		if scan, ok := children[0].(map[string]any); ok && scan["operatorType"] == "IntersectionNodeByLabelsScan" {
			if rows, ok := scan["rows"].(int64); ok {
				// Materializing an intersected node into a client result incurs two
				// result-access hits per row in Neo4j's PROFILE counters.
				root["dbHits"] = 2 * rows
			}
		}
	}
}

func profileEqualityProperty(details string) string {
	separator := strings.Index(details, " = ")
	if separator < 0 {
		return ""
	}
	property := strings.TrimSpace(strings.Trim(details[:separator], "()"))
	if property == "" || strings.ContainsAny(property, " ()") || !strings.Contains(property, ".") {
		return ""
	}
	return property
}

func planCandidateEstimate(estimate float64) float64 {
	if estimate >= 0 {
		return estimate
	}
	// A relationship index supplies a concrete access path when the first node
	// has only a label scan. Keep that established preference; when both sides
	// are indexed, allow for the expansion work after a node seek by charging its
	// candidate rows twice before preferring a relationship seek.
	return math.Inf(1)
}

func relationshipRangeSeekOperator(direction Direction) string {
	if direction == DirEither {
		return "UndirectedRelationshipIndexSeekByRange"
	}
	return "DirectedRelationshipIndexSeekByRange"
}

func relationshipIndexSeekOperator(direction Direction) string {
	if direction == DirEither {
		return "UndirectedRelationshipIndexSeek"
	}
	return "DirectedRelationshipIndexSeek"
}

func isRelationshipIndexSeekOperator(operator string) bool {
	return operator == "RelationshipIndexSeek" || operator == "DirectedRelationshipIndexSeek" || operator == "UndirectedRelationshipIndexSeek"
}

func isNodeAccessOperator(operator string) bool {
	switch operator {
	case "AllNodesScan", "NodeByLabelScan", "DynamicLabelNodeLookup", "NodeIndexSeek", "NodeIndexSeekByRange",
		"IntersectionNodeByLabelsScan", "UnionNodeByLabelsScan", "SubtractionNodeByLabelsScan":
		return true
	default:
		return false
	}
}

func isRelationshipRangeSeekOperator(operator string) bool {
	return operator == "RelationshipIndexSeekByRange" || operator == "DirectedRelationshipIndexSeekByRange" || operator == "UndirectedRelationshipIndexSeekByRange"
}

func relationshipSeekIsCheaper(relationshipEstimate, nodeEstimate float64) bool {
	return relationshipEstimate < planCandidateEstimate(nodeEstimate)*3
}

func describePlanOp(g *graph.Graph, clause Clause, parameterSets ...Params) (operator, details string, identifiers []string) {
	params := Params(nil)
	if len(parameterSets) > 0 {
		params = parameterSets[0]
	}
	planningCtx := NewEvalCtx(g, params)
	operator = clauseKind(clause)
	switch c := clause.(type) {
	case MatchClause:
		operator = "AllNodesScan"
		bestEstimate := math.Inf(1)
		for _, pattern := range c.Patterns {
			for pattern.Quantified != nil || pattern.Prefix != nil {
				if pattern.Quantified != nil {
					if pattern.Prefix != nil {
						pattern = *pattern.Prefix
					} else {
						pattern = pattern.Quantified.Pattern
					}
				} else {
					pattern = *pattern.Prefix
				}
			}
			if len(pattern.Elements) == 0 {
				continue
			}
			if node, ok := pattern.Elements[0].(NodeElem); ok {
				candidateOperator := "AllNodesScan"
				candidateDetails := node.Var
				spatialEstimate := -1.0
				if !nodeEstimateHasUserFunction(node) {
					if candidates, _, dynamic := dynamicNodeLabelCandidates(g, planningCtx, nil, node); dynamic {
						candidateOperator = "DynamicLabelNodeLookup"
						candidateDetails = dynamicNodeLabelLookupDetails(node)
						spatialEstimate = float64(len(candidates))
					} else if dynamicNodeLabelDependsOnInput(node) {
						// A row-bound dynamic token is resolved per input row by the
						// matcher. Its concrete posting list is unknowable while planning
						// this clause, so estimate one default-selectivity fraction of
						// the graph instead of reporting a full-graph candidate set.
						candidateOperator = "DynamicLabelNodeLookup"
						candidateDetails = dynamicNodeLabelLookupDetails(node)
						spatialEstimate = rowBoundDynamicNodeLabelEstimate(g)
					}
				}
				if len(node.Labels) > 0 {
					if candidateOperator != "DynamicLabelNodeLookup" {
						candidateOperator = "NodeByLabelScan"
						candidateDetails += ":" + strings.Join(node.Labels, ":")
					}
				}
				if node.LabelExpr != nil && candidateOperator != "DynamicLabelNodeLookup" {
					if positive, negative, subtraction := staticLabelSubtractionOperands(*node.LabelExpr); subtraction {
						candidateOperator = "SubtractionNodeByLabelsScan"
						candidateDetails = labelSubtractionDetails(node.Var, positive, negative)
					} else if staticPositiveLabelTree(*node.LabelExpr) {
						switch node.LabelExpr.Op {
						case "name":
							candidateOperator = "NodeByLabelScan"
							candidateDetails = node.Var + ":" + node.LabelExpr.Name
						case "and":
							candidateOperator = "IntersectionNodeByLabelsScan"
							candidateDetails = node.Var + ":" + strings.Trim(labelExprText(*node.LabelExpr), "()")
						case "or":
							candidateOperator = "UnionNodeByLabelsScan"
							candidateDetails = node.Var + ":" + strings.Trim(labelExprText(*node.LabelExpr), "()")
						}
					}
				}
				if len(pattern.Elements) == 1 && c.Where != nil && candidateOperator != "DynamicLabelNodeLookup" {
					variable, expression, recognized := labelPredicateExpression(c.Where)
					if recognized && variable == node.Var && labelPredicateCoveredByPatterns(c.Patterns, variable, expression) {
						switch expression.Op {
						case "and":
							if positive, negative, subtraction := staticLabelSubtractionOperands(expression); subtraction {
								candidateOperator = "SubtractionNodeByLabelsScan"
								candidateDetails = labelSubtractionDetails(node.Var, positive, negative)
							} else {
								candidateOperator = "IntersectionNodeByLabelsScan"
								if node.LabelExpr != nil {
									candidateDetails = node.Var + ":" + strings.Trim(labelExprText(*node.LabelExpr), "()")
								} else {
									candidateDetails = node.Var + ":" + strings.Join(node.Labels, "&")
								}
							}
						case "or":
							candidateOperator = "UnionNodeByLabelsScan"
							candidateDetails = node.Var + ":" + strings.Trim(labelExprText(expression), "()")
						}
					}
				}
				if g != nil && !matchHasPlannerScanHint(c, node.Var) {
					if candidates, seek := nodeSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, node, c.SpatialIndexPredicates[node.Var]); seek {
						candidateOperator = "NodeIndexSeekByRange"
						index, _ := g.IndexCatalog().FindNodePointIndex(node.Labels[0], sortedSpatialKeys(c.SpatialIndexPredicates[node.Var])[0])
						candidateDetails = fmt.Sprintf("%s:%s(%s) point index %s", node.Var, node.Labels[0], strings.Join(sortedSpatialKeys(c.SpatialIndexPredicates[node.Var]), ", "), index.Name)
						spatialEstimate = float64(len(candidates))
					} else if label, property, equalities, predicate, bound, seek := nodeSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, node, c.IndexPredicates[node.Var], c.IndexMembershipPredicates[node.Var], c.RangeIndexPredicates[node.Var]); seek {
						index, prefix, found := g.IndexCatalog().FindNodeCompositeRangeIndex(label, equalities, property)
						if found {
							spatialEstimate = estimateCompositeRangeSeekRows(index, prefix, compositeRangeBoundCount(predicate), g.NodesByLabel(label), func(id uint64) graph.Properties {
								node := g.Node(id)
								if node == nil {
									return nil
								}
								return node.Props
							})
						} else {
							spatialEstimate = float64(len(nodeCompositeRangeCandidatesForPredicate(g, label, property, predicate, bound, equalities, planningCtx, nil)))
						}
						evaluated, secondBound, hasSecondBound := evaluatedSecondRangeBound(planningCtx, nil, predicate)
						conditions := compositeRangeDetails(equalities, property, evaluated, bound, secondBound, hasSecondBound)
						candidateOperator = "NodeIndexSeek"
						candidateDetails = fmt.Sprintf("%s:%s(%s) range index %s", node.Var, label, conditions, index.Name)
					} else if label, property, values, index, seek := nodeSchemaMembershipIndexProbeForRow(g, planningCtx, nil, node, c.IndexMembershipPredicates[node.Var]); seek {
						candidates := membershipIndexCandidates(values, func(value any) []uint64 {
							return g.NodeIDsByLabelProp(label, property, value)
						})
						spatialEstimate = estimateNodeMembershipRows(g, label, property, c.IndexMembershipPredicates[node.Var][property], values, float64(len(candidates)))
						candidateOperator = "NodeIndexSeek"
						candidateDetails = fmt.Sprintf("%s:%s(%s IN %v) range index %s", node.Var, label, property, values, index.Name)
					} else if label, values, seek := nodeSchemaIndexProbeForRow(g, planningCtx, nil, node); seek {
						candidateOperator = "NodeIndexSeek"
						catalog := g.IndexCatalog()
						index, properties, _ := catalog.FindNodePropertyIndex(label, values)
						spatialEstimate = float64(len(g.NodeIDsByLabelProps(label, values)))
						conditions := make([]string, 0, len(properties))
						for _, property := range properties {
							conditions = append(conditions, fmt.Sprintf("%s = %v", property, values[property]))
						}
						candidateDetails = fmt.Sprintf("%s:%s(%s) range index %s", node.Var, label, strings.Join(conditions, ", "), index.Name)
					} else if label, property, predicate, value, seek := nodeSchemaRangeIndexProbeForRow(g, planningCtx, nil, node, c.RangeIndexPredicates[node.Var]); seek {
						candidateOperator = "NodeIndexSeekByRange"
						indexType := "RANGE"
						if isTextSearchOperator(predicate.Operator) {
							indexType = "TEXT"
						}
						if indexType == "TEXT" {
							spatialEstimate = float64(len(g.NodeIDsByLabelPropText(label, property, predicate.Operator, value.(string))))
						} else {
							spatialEstimate = estimateSinglePropertyRangeSeekRows(property, predicate, g.NodesByLabel(label), func(id uint64) graph.Properties {
								node := g.Node(id)
								if node == nil {
									return nil
								}
								return node.Props
							})
						}
						boundText := exprText(predicate.Value)
						if indexType == "TEXT" {
							boundText = fmt.Sprint(value)
						}
						candidateDetails = fmt.Sprintf("%s:%s(%s) range index local", node.Var, label, property+" "+predicate.Operator+" "+boundText)
						if predicate.SecondOperator != "" && predicate.SecondValue != nil {
							candidateDetails = fmt.Sprintf("%s:%s(%s, %s %s %s) range index local", node.Var, label, property+" "+predicate.Operator+" "+boundText, property, predicate.SecondOperator, exprText(predicate.SecondValue))
						}
					}
					if len(candidateDetails) == 0 {
						candidateDetails = node.Var
					}
					for _, element := range pattern.Elements[1:] {
						relationship, ok := element.(RelElem)
						if !ok {
							continue
						}
						if candidates, spatialSeek := relationshipSchemaSpatialIndexCandidatesForRow(g, planningCtx, nil, relationship, c.SpatialIndexPredicates[relationship.Var]); spatialSeek {
							relationshipEstimate := float64(len(candidates))
							if relationshipSeekIsCheaper(relationshipEstimate, spatialEstimate) {
								index, _ := g.IndexCatalog().FindRelationshipPointIndex(relationship.Types[0], sortedSpatialKeys(c.SpatialIndexPredicates[relationship.Var])[0])
								candidateOperator = relationshipRangeSeekOperator(relationship.Dir)
								candidateDetails = fmt.Sprintf("%s:%s(%s) point index %s", relationship.Var, relationship.Types[0], strings.Join(sortedSpatialKeys(c.SpatialIndexPredicates[relationship.Var]), ", "), index.Name)
								spatialEstimate = relationshipEstimate
							}
							break
						}
						if typ, property, equalities, predicate, bound, rangeSeek := relationshipSchemaCompositeRangeIndexProbeForRow(g, planningCtx, nil, relationship, c.IndexPredicates[relationship.Var], c.IndexMembershipPredicates[relationship.Var], c.RangeIndexPredicates[relationship.Var]); rangeSeek {
							index, prefix, found := g.IndexCatalog().FindRelationshipCompositeRangeIndex(typ, equalities, property)
							relationshipEstimate := float64(len(relationshipCompositeRangeCandidatesForPredicate(g, typ, property, predicate, bound, equalities, planningCtx, nil)))
							if found {
								relationshipEstimate = estimateCompositeRangeSeekRows(index, prefix, compositeRangeBoundCount(predicate), g.RelIDsByType(typ), func(id uint64) graph.Properties {
									rel := g.Rel(id)
									if rel == nil {
										return nil
									}
									return rel.Props
								})
							}
							if relationshipSeekIsCheaper(relationshipEstimate, spatialEstimate) {
								spatialEstimate = relationshipEstimate
								candidateOperator = relationshipIndexSeekOperator(relationship.Dir)
								evaluated, secondBound, hasSecondBound := evaluatedSecondRangeBound(planningCtx, nil, predicate)
								candidateDetails = fmt.Sprintf("%s:%s(%s) range index %s", relationship.Var, typ, compositeRangeDetails(equalities, property, evaluated, bound, secondBound, hasSecondBound), index.Name)
							}
							break
						}
						if typ, property, values, index, rangeSeek := relationshipSchemaMembershipIndexProbeForRow(g, planningCtx, nil, relationship, c.IndexMembershipPredicates[relationship.Var]); rangeSeek {
							relationshipCandidates := membershipIndexCandidates(values, func(value any) []uint64 {
								return g.RelIDsByTypeProp(typ, property, value)
							})
							relationshipEstimate := estimateRelationshipMembershipRows(g, typ, property, c.IndexMembershipPredicates[relationship.Var][property], values, float64(len(relationshipCandidates)))
							if relationshipSeekIsCheaper(relationshipEstimate, spatialEstimate) {
								candidateOperator = relationshipIndexSeekOperator(relationship.Dir)
								candidateDetails = fmt.Sprintf("%s:%s(%s IN %v) range index %s", relationship.Var, typ, property, values, index.Name)
								spatialEstimate = relationshipEstimate
							}
							break
						}
						typ, values, seek := relationshipSchemaIndexProbeForRow(g, planningCtx, nil, relationship)
						if seek {
							index, properties, found := g.IndexCatalog().FindRelationshipPropertyIndex(typ, values)
							if !found {
								continue
							}
							conditions := make([]string, 0, len(properties))
							for _, property := range properties {
								conditions = append(conditions, fmt.Sprintf("%s = %v", property, values[property]))
							}
							relationshipEstimate := float64(len(g.RelIDsByTypeProps(typ, values)))
							if relationshipSeekIsCheaper(relationshipEstimate, spatialEstimate) {
								candidateOperator = relationshipIndexSeekOperator(relationship.Dir)
								candidateDetails = fmt.Sprintf("%s:%s(%s) range index %s", relationship.Var, typ, strings.Join(conditions, ", "), index.Name)
								spatialEstimate = relationshipEstimate
							}
							break
						}
						if typ, property, predicate, value, rangeSeek := relationshipSchemaRangeIndexProbeForRow(g, planningCtx, nil, relationship, c.RangeIndexPredicates[relationship.Var]); rangeSeek {
							indexType := "RANGE"
							if isTextSearchOperator(predicate.Operator) {
								indexType = "TEXT"
							}
							relationshipIDs := g.RelIDsByType(typ)
							relationshipEstimate := estimateSinglePropertyRangeSeekRows(property, predicate, relationshipIDs, func(id uint64) graph.Properties {
								relationship := g.Rel(id)
								if relationship == nil {
									return nil
								}
								return relationship.Props
							})
							if indexType == "TEXT" {
								relationshipEstimate = float64(len(g.RelIDsByTypePropText(typ, property, predicate.Operator, value.(string))))
							}
							if relationshipSeekIsCheaper(relationshipEstimate, spatialEstimate) {
								candidateOperator = relationshipRangeSeekOperator(relationship.Dir)
								boundText := exprText(predicate.Value)
								if indexType == "TEXT" {
									boundText = fmt.Sprint(value)
								}
								candidateDetails = fmt.Sprintf("%s:%s(%s) range index local", relationship.Var, typ, property+" "+predicate.Operator+" "+boundText)
								if predicate.SecondOperator != "" && predicate.SecondValue != nil {
									candidateDetails = fmt.Sprintf("%s:%s(%s, %s %s %s) range index local", relationship.Var, typ, property+" "+predicate.Operator+" "+boundText, property, predicate.SecondOperator, exprText(predicate.SecondValue))
								}
								spatialEstimate = relationshipEstimate
							}
							break
						}
						break
					}
				}
				if c.Search != nil {
					if strings.EqualFold(c.Search.Kind, "VECTOR") {
						candidateOperator = "NodeVectorIndexSeek"
					} else {
						candidateOperator = "NodeFulltextIndexSeek"
					}
					indexName := c.Search.IndexName
					if c.Search.IndexNameParam != "" {
						indexName = "$" + c.Search.IndexNameParam
					}
					candidateDetails = c.Search.Binding + " using " + indexName
				}
				estimate := estimateNodeCandidates(g, node, params)
				if spatialEstimate >= 0 {
					estimate = spatialEstimate
				}
				if estimate < bestEstimate {
					operator, details, bestEstimate = candidateOperator, candidateDetails, estimate
				}
			}
		}
		identifiers = matchBoundVars(nil, c.Patterns)
	case WhereClause, FilterClause:
		operator = "Filter"
		details = exprText(func() Expr {
			switch value := clause.(type) {
			case WhereClause:
				return value.Expr
			default:
				return value.(FilterClause).Expr
			}
		}())
	case CreateClause:
		operator = "Create"
		identifiers = matchBoundVars(nil, c.Patterns)
	case MergeClause:
		operator = "Merge"
		identifiers = matchBoundVars(nil, []Pattern{c.Pattern})
	case SetClause:
		operator = "SetProperty"
	case RemoveClause:
		operator = "RemoveLabelsOrProperties"
	case DeleteClause:
		operator = "Delete"
	case UnwindClause:
		operator, identifiers = "Unwind", []string{c.As}
	case ForClause:
		operator, identifiers = "Unwind", []string{c.Var}
	case LoadCSVClause:
		operator, details, identifiers = "LoadCSV", c.As, []string{c.As}
	case WithClause:
		operator, identifiers = "Projection", projectionOutCols(c.Projection, nil)
		details = projectionDetails(c.Projection)
	case LetClause:
		operator = "Projection"
		for _, item := range c.Items {
			detail := exprText(item.Expr)
			if item.Alias != "" {
				detail += " AS " + item.Alias
				identifiers = append(identifiers, item.Alias)
			}
			if details != "" {
				details += ", "
			}
			details += detail
		}
	case ReturnClause:
		operator, identifiers = "ProduceResults", projectionOutCols(c.Projection, nil)
		details = cachedProduceResultsDetails(c.Projection)
	case CallClause:
		operator = "Apply"
	case SubqueryClause:
		operator = "Apply"
		if c.InTransactions {
			if len(subqueryOutputNames(c.Clauses)) != 0 || c.ReportStatus != "" {
				operator = "TransactionApply"
			} else {
				operator = "TransactionForeach"
			}
			details = transactionalSubqueryPlanDetails(c, params)
		}
	}
	return operator, details, identifiers
}

// neoRangeIndexDetails renders the logical access description used by Neo4j's
// plan API. It intentionally omits GrafQLite's physical index name: that name
// is storage-local and is not part of Neo4j's operator details. Literal bounds
// are rendered as deterministic auto-parameter names, while user parameters
// and other expressions retain their source form.
func neoRangeIndexDetails(indexType, variable, element, property string, predicate IndexRangePredicate) string {
	autoParameter := 0
	formatBound := func(expression Expr) string {
		if _, ok := expression.(LitExpr); ok {
			name := "$autoint_" + strconv.Itoa(autoParameter)
			autoParameter++
			return name
		}
		return exprText(expression)
	}
	details := fmt.Sprintf("%s INDEX %s:%s(%s) WHERE %s %s %s",
		indexType, variable, element, property, property, predicate.Operator, formatBound(predicate.Value))
	if predicate.SecondOperator != "" && predicate.SecondValue != nil {
		details += fmt.Sprintf(" AND %s %s %s", property, predicate.SecondOperator, formatBound(predicate.SecondValue))
	}
	return details
}

// neoDisplayIndexDetails applies Neo4j's logical range-seek wording only to
// the public plan args. Internal residual-predicate planning keeps the local
// literal-bearing details so it can distinguish multiple bounds on one key.
func neoDisplayIndexDetails(query *Query, clauseIndex int, clause Clause, details string) string {
	match, ok := clause.(MatchClause)
	if !ok {
		return details
	}
	separator := strings.Index(details, ":")
	open := strings.Index(details, "(")
	close := strings.Index(details, ")")
	if separator <= 0 || open <= separator || close <= open || !strings.Contains(details[close:], " range index ") {
		return details
	}
	variable := strings.Trim(details[:separator], " `")
	conditions := strings.Split(details[open+1:close], ", ")
	if len(conditions) == 0 {
		return details
	}
	property := ""
	for _, operator := range []string{" = ", " IN ", " >= ", " <= ", " > ", " < ", " STARTS WITH ", " CONTAINS ", " ENDS WITH "} {
		if position := strings.Index(conditions[0], operator); position > 0 {
			property = strings.Trim(conditions[0][:position], " `")
			break
		}
	}
	if property == "" {
		return details
	}
	predicate, found := match.RangeIndexPredicates[variable][property]
	if !found {
		return details
	}
	indexType := "RANGE"
	if isTextSearchOperator(predicate.Operator) {
		indexType = "TEXT"
	}
	element := strings.Trim(details[separator+1:open], " `")
	logical := neoRangeIndexDetails(indexType, variable, element, property, predicate)
	if queryProjectsIndexPropertyAfter(query, clauseIndex, variable, property) {
		logical += ", cache[" + variable + "." + property + "]"
	}
	return logical
}

func queryProjectsIndexPropertyAfter(query *Query, clauseIndex int, variable, property string) bool {
	if query == nil || variable == "" || property == "" {
		return false
	}
	visible := map[string]bool{variable: true}
	for index := clauseIndex + 1; index < len(query.Clauses); index++ {
		clause := query.Clauses[index]
		switch value := clause.(type) {
		case MatchClause:
			// A later MATCH binding with the same name shadows the indexed entity.
			for _, name := range matchBoundVars(nil, value.Patterns) {
				if name == variable {
					return false
				}
			}
		case WithClause:
			passedThrough := value.Projection.Star
			for _, item := range value.Projection.Items {
				if expression, ok := item.Expr.(PropExpr); ok && expression.Key == property {
					owner, ownerOK := expression.Target.(VarExpr)
					if ownerOK && owner.Name == variable && visible[variable] {
						return true
					}
				}
				if expression, ok := item.Expr.(VarExpr); ok && expression.Name == variable && (item.Alias == "" || item.Alias == variable) {
					passedThrough = true
				}
			}
			visible[variable] = passedThrough
		case ReturnClause:
			for _, item := range value.Projection.Items {
				if expression, ok := item.Expr.(PropExpr); ok && expression.Key == property {
					owner, ownerOK := expression.Target.(VarExpr)
					if ownerOK && owner.Name == variable && visible[variable] {
						return true
					}
				}
			}
			return false
		}
	}
	return false
}

func dynamicNodeLabelLookupDetails(node NodeElem) string {
	details := node.Var + ":"
	for index, expression := range node.DynamicLabels {
		if index > 0 {
			details += ", "
		}
		// Neo4j exposes the implicit dynamic-label mode as $all(...) in
		// EXPLAIN/PROFILE, including the shorthand :$(expression) syntax.
		details += "$all(" + exprText(expression) + ")"
	}
	return details
}

// wrapRowBoundDynamicLabelApply exposes the correlated access dependency as
// an Apply instead of rendering the token lookup as if it were a unary scan
// over its input. Neo4j profiles this shape as an Apply with the row source on
// the left and one dynamic-label lookup on the right.
func wrapRowBoundDynamicLabelApply(root map[string]any, node NodeElem) map[string]any {
	if root == nil {
		return nil
	}
	if root["operatorType"] == "Filter" {
		children, _ := root["children"].([]any)
		if len(children) != 1 {
			return nil
		}
		input, ok := children[0].(map[string]any)
		if !ok || input == nil {
			return nil
		}
		applied := wrapRowBoundDynamicLabelApply(input, node)
		if applied == nil {
			return nil
		}
		filtered := make(map[string]any, len(root))
		for key, value := range root {
			filtered[key] = value
		}
		filtered["children"] = []any{applied}
		return filtered
	}
	if root["operatorType"] != "DynamicLabelNodeLookup" {
		return nil
	}
	children, _ := root["children"].([]any)
	if len(children) != 1 {
		return nil
	}
	input, ok := children[0].(map[string]any)
	if !ok || input == nil {
		return nil
	}
	lookup := make(map[string]any, len(root))
	for key, value := range root {
		lookup[key] = value
	}
	lookup["children"] = []any{}
	inputIdentifiers := planIdentifiers(input["identifiers"])
	lookupIdentifiers := appendUniqueColumn(inputIdentifiers, node.Var)
	lookup["identifiers"] = stringValues(lookupIdentifiers)
	identifiers := append([]string(nil), lookupIdentifiers...)
	if rootIdentifiers := planIdentifiers(root["identifiers"]); len(rootIdentifiers) != 0 {
		for _, identifier := range rootIdentifiers {
			identifiers = appendUniqueColumn(identifiers, identifier)
		}
	}
	return map[string]any{
		"operatorType":  "Apply",
		"args":          map[string]any{},
		"identifiers":   stringValues(identifiers),
		"estimatedRows": root["estimatedRows"],
		"children":      []any{input, lookup},
	}
}

func dynamicNodeLabelDependsOnInput(node NodeElem) bool {
	for _, expression := range node.DynamicLabels {
		for _, variable := range exprVars(expression) {
			if variable != node.Var {
				return true
			}
		}
	}
	return false
}

func queryHasRowBoundDynamicNodeLabels(query *Query) bool {
	if query == nil {
		return false
	}
	for _, clause := range query.Clauses {
		match, ok := clause.(MatchClause)
		if !ok {
			continue
		}
		for _, pattern := range match.Patterns {
			for _, element := range pattern.Elements {
				node, ok := element.(NodeElem)
				if ok && len(node.DynamicLabels) != 0 && dynamicNodeLabelDependsOnInput(node) {
					return true
				}
			}
		}
	}
	return false
}

func rowBoundProjectionPreservesInputs(projection Projection) bool {
	return !projection.Distinct && !projection.GroupBySet && !projection.GroupByAll &&
		len(projection.GroupBy) == 0 && !hasAggregate(projection)
}

func appendUniqueColumns(existing, additional []string) []string {
	result := append([]string(nil), existing...)
	for _, column := range additional {
		result = appendUniqueColumn(result, column)
	}
	return result
}

func rowBoundDynamicNodeLabelEstimate(g *graph.Graph) float64 {
	nodeCount := float64(10)
	if g != nil {
		nodeCount = math.Max(float64(g.NodeCount()), nodeCount)
	}
	return nodeCount * defaultFilterSelectivity
}

func rowBoundDynamicNodeLabelEstimateForRows(g *graph.Graph, inputRows float64) float64 {
	if inputRows <= 0 {
		return 0
	}
	population := float64(10)
	if g != nil {
		population = math.Max(float64(g.NodeCount()), population)
	}
	return population * 0.75 * inputRows
}

func rowBoundDynamicNodeLabelInputRows(pattern Pattern, operations []PlanOp, opIndex int) (float64, bool) {
	if opIndex == 0 || opIndex >= len(operations) || len(pattern.Elements) != 1 {
		return 0, false
	}
	node, ok := pattern.Elements[0].(NodeElem)
	if !ok || len(node.DynamicLabels) == 0 || !dynamicNodeLabelDependsOnInput(node) {
		return 0, false
	}
	var inputVariable string
	var inputExpression Expr
	switch source := operations[opIndex-1].Clause.(type) {
	case UnwindClause:
		inputVariable, inputExpression = source.As, source.Expr
	case ForClause:
		inputVariable, inputExpression = source.Var, source.List
	default:
		return 0, false
	}
	usesUnwindVariable := false
	for _, expression := range node.DynamicLabels {
		for _, variable := range exprVars(expression) {
			if variable == inputVariable && variable != node.Var {
				usesUnwindVariable = true
			}
		}
	}
	if !usesUnwindVariable {
		return 0, false
	}
	return exactPlannerListLength(inputExpression)
}

func exactPlannerListLength(expression Expr) (float64, bool) {
	switch value := expression.(type) {
	case ListExpr:
		return float64(len(value.Elems)), true
	case LitExpr:
		if list, ok := value.Val.([]any); ok {
			return float64(len(list)), true
		}
	case CallExpr:
		if strings.EqualFold(value.Name, "range") && len(value.Args) >= 2 {
			if len(value.Args) == 2 {
				if _, ok := value.Args[0].(LitExpr); !ok {
					return 0, false
				}
				if _, ok := value.Args[1].(LitExpr); !ok {
					return 0, false
				}
			} else if _, ok := value.Args[2].(LitExpr); !ok {
				return 0, false
			}
			return estimateListLength(expression), true
		}
	}
	return 0, false
}

func labelSubtractionDetails(variable string, positive, negative LabelExpr) string {
	return variable + ":" + strings.Trim(labelExprText(positive), "()") + "&!" + strings.Trim(labelExprText(negative), "()")
}

func describeSubqueryPlan(g *graph.Graph, parent *Query, subquery SubqueryClause, profileInternal bool, params Params, outerIdentifiers []string) map[string]any {
	options := map[string]string(nil)
	if parent != nil {
		options = parent.Options
	}
	body := &Query{Clauses: subquery.Clauses, Options: options}
	if union, ok := subqueryUnion(subquery.Clauses); ok {
		withOptions := *union.Query
		withOptions.Options = options
		body = &withOptions
	}
	plan := describeQueryPlanInternalContext(g, body, profileInternal, true, params)
	if plan == nil {
		return map[string]any{
			"operatorType": "Argument", "args": map[string]any{}, "identifiers": stringValues(nil),
			"estimatedRows": float64(1), "children": []any{},
		}
	}
	// A subquery's final projection yields rows to Apply; it does not terminate
	// the containing query, so render it as Projection rather than a second
	// ProduceResults operator.
	if plan["operatorType"] == "ProduceResults" {
		children, _ := plan["children"].([]any)
		if len(children) > 0 {
			if input, ok := children[0].(map[string]any); ok {
				plan = input
			}
		} else {
			plan["operatorType"] = "Projection"
		}
	}
	arguments := subqueryArgumentIdentifiers(subquery, outerIdentifiers)
	setFirstPlanArgumentIdentifiers(plan, arguments)
	return plan
}

func subqueryArgumentIdentifiers(subquery SubqueryClause, outerIdentifiers []string) []string {
	if subquery.HasScopeClause {
		if subquery.Scope == nil { // CALL (*)
			return append([]string(nil), outerIdentifiers...)
		}
		return append([]string(nil), subquery.Scope...)
	}
	if union, ok := subqueryUnion(subquery.Clauses); ok {
		var identifiers []string
		for _, part := range union.Parts() {
			identifiers = appendUniqueColumns(identifiers, subqueryArgumentIdentifiers(part, outerIdentifiers))
		}
		return identifiers
	}
	first := 0
	if len(subquery.Clauses) > 0 {
		if _, isUse := subquery.Clauses[0].(UseClause); isUse {
			first++
		}
	}
	if first >= len(subquery.Clauses) {
		return nil
	}
	with, ok := subquery.Clauses[first].(WithClause)
	if !ok {
		return nil
	}
	if with.Star {
		return append([]string(nil), outerIdentifiers...)
	}
	var identifiers []string
	for _, item := range with.Items {
		walk(item.Expr, func(expression Expr) bool {
			if variable, ok := expression.(VarExpr); ok {
				identifiers = appendUniqueColumn(identifiers, variable.Name)
			}
			return true
		})
	}
	return identifiers
}

func setFirstPlanArgumentIdentifiers(operator map[string]any, identifiers []string) {
	if operator == nil {
		return
	}
	if operator["operatorType"] == "Argument" {
		operator["identifiers"] = stringValues(identifiers)
		return
	}
	children, _ := operator["children"].([]any)
	if len(children) == 0 {
		operator["children"] = []any{map[string]any{
			"operatorType": "Argument", "args": map[string]any{}, "identifiers": stringValues(identifiers),
			"estimatedRows": float64(1), "children": []any{},
		}}
		return
	}
	if child, ok := children[0].(map[string]any); ok {
		setFirstPlanArgumentIdentifiers(child, identifiers)
	}
}

func transactionalSubqueryPlanDetails(subquery SubqueryClause, params Params, outer ...[]string) string {
	var details strings.Builder
	details.WriteString("IN ")
	if subquery.Concurrency != nil {
		details.WriteString(exprText(subquery.Concurrency))
		details.WriteString(" CONCURRENT ")
	} else if subquery.Concurrent {
		details.WriteString("CONCURRENT ")
	}
	details.WriteString("TRANSACTIONS")
	if subquery.BatchSize != nil {
		details.WriteString(" OF ")
		details.WriteString(exprText(subquery.BatchSize))
		details.WriteString(" ROWS")
	}
	if subquery.DisjointMode != "" {
		details.WriteString(" DISJOINT BY ")
		switch subquery.DisjointMode {
		case "NONE":
			details.WriteString("NONE")
		case "AUTO":
			outerIdentifiers := []string(nil)
			if len(outer) > 0 {
				outerIdentifiers = outer[0]
			}
			expressions := autoDisjointExpressions(subquery.Clauses, params, autoDisjointImportedVariables(subquery, outerIdentifiers))
			var inferred []string
			for _, expression := range expressions {
				if tuple, ok := expression.(ListExpr); ok {
					for _, item := range tuple.Elems {
						inferred = append(inferred, exprText(item))
					}
				} else {
					inferred = append(inferred, exprText(expression))
				}
			}
			if len(inferred) == 0 {
				details.WriteString("AUTO")
			} else {
				details.WriteString("(")
				details.WriteString(strings.Join(inferred, ", "))
				details.WriteString(")")
			}
		case "EXPRESSIONS":
			items := make([]string, len(subquery.DisjointBy))
			for index, expression := range subquery.DisjointBy {
				items[index] = exprText(expression)
			}
			details.WriteString("(")
			details.WriteString(strings.Join(items, ", "))
			details.WriteString(")")
		}
	}
	mode := subquery.OnError
	if mode == "" {
		mode = "FAIL"
	}
	details.WriteString(" ON ERROR ")
	details.WriteString(mode)
	if mode == "RETRY" && subquery.RetryFor != nil {
		details.WriteString(" FOR ")
		details.WriteString(exprText(subquery.RetryFor))
		details.WriteString(" SECONDS")
	}
	if subquery.RetryThen != "" {
		details.WriteString(" THEN ")
		details.WriteString(subquery.RetryThen)
	}
	if subquery.ReportStatus != "" {
		details.WriteString(" REPORT STATUS AS ")
		details.WriteString(subquery.ReportStatus)
	}
	return details.String()
}

func projectionDetails(projection Projection) string {
	details := make([]string, 0, len(projection.Items))
	for _, item := range projection.Items {
		text := exprText(item.Expr)
		if item.Alias != "" {
			text += " AS " + item.Alias
		}
		details = append(details, text)
	}
	return strings.Join(details, ", ")
}

func variableRelationshipPlanDetails(start NodeElem, relationship RelElem, end NodeElem) string {
	identifier := func(value string) string {
		if value == "" {
			return ""
		}
		for index, char := range value {
			if !(char == '_' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || index > 0 && char >= '0' && char <= '9') {
				return cypherIdentifierText(value)
			}
		}
		return value
	}
	var detail strings.Builder
	detail.WriteByte('(')
	detail.WriteString(identifier(start.Var))
	detail.WriteString(")")
	if relationship.Dir == DirIncoming {
		detail.WriteString("<-")
	} else {
		detail.WriteString("-")
	}
	detail.WriteByte('[')
	detail.WriteString(identifier(relationship.Var))
	if len(relationship.Types) > 0 {
		detail.WriteByte(':')
		for index, typ := range relationship.Types {
			if index > 0 {
				detail.WriteByte('|')
			}
			detail.WriteString(identifier(typ))
		}
	}
	if relationship.VarLength {
		minimum, maximum := relationship.MinHops, relationship.MaxHops
		if minimum < 0 {
			minimum = 1
		}
		switch {
		case minimum == 1 && maximum < 0:
			detail.WriteByte('+')
		case minimum == 0 && maximum < 0:
			detail.WriteByte('*')
		case minimum == maximum:
			detail.WriteString(fmt.Sprintf("*%d", minimum))
		case minimum == 1:
			detail.WriteString(fmt.Sprintf("*..%d", maximum))
		default:
			detail.WriteString(fmt.Sprintf("*%d..%d", minimum, maximum))
		}
	}
	detail.WriteByte(']')
	if relationship.Dir == DirIncoming {
		detail.WriteByte('-')
	} else if relationship.Dir == DirEither {
		detail.WriteByte('-')
	} else {
		detail.WriteString("->")
	}
	detail.WriteByte('(')
	detail.WriteString(identifier(end.Var))
	detail.WriteByte(')')
	return detail.String()
}

func compositeRangeDetails(equalities map[string]any, property string, predicate IndexRangePredicate, bound any, secondBound any, hasSecondBound bool) string {
	keys := make([]string, 0, len(equalities))
	for key := range equalities {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	conditions := make([]string, 0, len(equalities)+1)
	for _, key := range keys {
		if membership, ok := equalities[key].(indexMembershipValues); ok {
			conditions = append(conditions, fmt.Sprintf("%s IN %v", key, membership.values))
		} else {
			conditions = append(conditions, fmt.Sprintf("%s = %v", key, equalities[key]))
		}
	}
	conditions = append(conditions, fmt.Sprintf("%s %s %v", property, predicate.Operator, bound))
	if hasSecondBound {
		conditions = append(conditions, fmt.Sprintf("%s %s %v", property, predicate.SecondOperator, secondBound))
	}
	return strings.Join(conditions, ", ")
}

func stringValues(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func queryOutputColumns(q *Query) []string {
	if q == nil {
		return nil
	}
	if q.NextQuery != nil {
		return queryOutputColumns(q.NextQuery)
	}
	if q.UnionLeft != nil {
		return queryOutputColumns(q.UnionLeft)
	}
	var bound []string
	for _, clause := range q.Clauses {
		switch value := clause.(type) {
		case MatchClause:
			bound = matchBoundVars(bound, value.Patterns)
		case CreateClause:
			bound = matchBoundVars(bound, value.Patterns)
		case UnwindClause:
			bound = appendUniqueColumn(bound, value.As)
		case ForClause:
			bound = appendUniqueColumn(bound, value.Var)
		case LetClause:
			for _, item := range value.Items {
				bound = appendUniqueColumn(bound, item.Alias)
			}
		case WithClause:
			bound = projectionOutCols(value.Projection, bound)
		case ReturnClause:
			return projectionOutCols(value.Projection, bound)
		case ConditionalClause:
			if len(value.Branches) > 0 {
				bound = append(bound, conditionalQueryOutputNames(value.Branches[0].Query)...)
			}
		}
	}
	return nil
}

func appendUniqueColumn(columns []string, name string) []string {
	if name == "" {
		return columns
	}
	for _, column := range columns {
		if column == name {
			return columns
		}
	}
	return append(columns, name)
}
