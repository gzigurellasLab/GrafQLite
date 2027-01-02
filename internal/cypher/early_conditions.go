package cypher

import (
	"maps"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// An earlyCondition is a part of the WHERE of a MATCH that can drop rows before
// all patterns are matched. The WHERE still checks the rows that remain.
type earlyCondition struct {
	expression Expr
	variables  map[string]bool
}

// earlyConditions returns the parts of a WHERE that read only properties,
// parameters and literals, so that a check more or less changes nothing.
func earlyConditions(where Expr) []earlyCondition {
	var conditions []earlyCondition
	for _, part := range conjuncts(where) {
		variables := map[string]bool{}
		if readsOnlyProperties(part, variables) && len(variables) > 0 {
			conditions = append(conditions, earlyCondition{part, variables})
		}
	}
	return conditions
}

// readsOnlyProperties adds the variables of the expression.
func readsOnlyProperties(expression Expr, variables map[string]bool) bool {
	switch value := expression.(type) {
	case LitExpr, ParamExpr:
		return true
	case VarExpr:
		variables[value.Name] = true
		return true
	case PropExpr:
		variable, ok := value.Target.(VarExpr)
		return ok && readsOnlyProperties(variable, variables)
	case HasLabelExpr:
		variables[value.Var] = true
		return true
	case BinExpr:
		return readsOnlyProperties(value.L, variables) && readsOnlyProperties(value.R, variables)
	case UnExpr:
		return readsOnlyProperties(value.X, variables)
	case ListExpr:
		for _, element := range value.Elems {
			if !readsOnlyProperties(element, variables) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (c earlyCondition) bound(r row) bool {
	for name := range c.variables {
		if _, bound := r[name]; !bound {
			return false
		}
	}
	return true
}

// allows reports whether the WHERE can accept the row. An error counts as
// true: the WHERE reports it if it gets that far.
func (c earlyCondition) allows(ctx *EvalCtx, r row) bool {
	value, err := evalExpr(r, ctx, c.expression)
	if err != nil {
		return true
	}
	truth, err := boolVal(value)
	return err != nil || truth
}

// filterEarly drops the rows that the WHERE cannot accept, by the conditions
// whose variables have a value now and had none in the earlier row.
func filterEarly(ctx *EvalCtx, conditions []earlyCondition, frames []matchFrame, earlier row) ([]matchFrame, error) {
	if len(frames) == 0 {
		return frames, nil
	}
	conditions = newlyBound(conditions, frames[0].r, earlier)
	if len(conditions) == 0 {
		return frames, nil
	}
	kept := frames[:0]
	for _, frame := range frames {
		if err := ctx.checkCancelled(); err != nil {
			return nil, err
		}
		if allAllow(ctx, conditions, frame.r) {
			kept = append(kept, frame)
		}
	}
	return kept, nil
}

// filterStep drops the rows of an unfinished pattern, and returns the conditions
// that need the variables of later elements.
func filterStep(ctx *EvalCtx, conditions []earlyCondition, frames []matchFrame) ([]matchFrame, []earlyCondition, error) {
	later := newlyBound(conditions, nil, frames[0].r)
	if len(later) == len(conditions) {
		return frames, later, nil
	}
	frames, err := filterEarly(ctx, conditions, frames, nil)
	return frames, later, err
}

// newlyBound returns the conditions that have all variables in one row, or in
// any case if it is nil, and not in the earlier row.
func newlyBound(conditions []earlyCondition, now, earlier row) []earlyCondition {
	var found []earlyCondition
	for _, condition := range conditions {
		if (now == nil || condition.bound(now)) && !condition.bound(earlier) {
			found = append(found, condition)
		}
	}
	return found
}

func allAllow(ctx *EvalCtx, conditions []earlyCondition, r row) bool {
	for _, condition := range conditions {
		if !condition.allows(ctx, r) {
			return false
		}
	}
	return true
}

// joinedNodes are the nodes of a pattern, and those of them for a row.
type joinedNodes struct {
	found    bool
	nodes    []matchFrame
	partners func(*EvalCtx, row) []matchFrame
}

// joinIndependentNode matches a pattern of one new node once for all rows, and
// combines the rows with the nodes by an equality of the WHERE if there is one.
func joinIndependentNode(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern, conditions []earlyCondition, kept *joinedNodes) ([]matchFrame, bool, error) {
	if len(rows) < 2 || pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) != 1 {
		return nil, false, nil
	}
	node, ok := pattern.Elements[0].(NodeElem)
	if !ok || node.Where != nil || len(node.DynamicLabels) != 0 || node.LabelExpr != nil && labelExprIsDynamic(*node.LabelExpr) {
		return nil, false, nil
	}
	for _, value := range node.Props {
		if !authorizationConstantExpr(value) {
			return nil, false, nil
		}
	}
	for _, input := range rows {
		if _, bound := input[node.Var]; bound {
			return nil, false, nil
		}
	}
	matchNodes := func() ([]matchFrame, error) { return matchPattern(g, ctx, []row{{}}, pattern) }
	if node.Var != "" && ctx.candidatesDependOnRow(node.Var) {
		if plannerSchemaIndexAllowed(ctx, node.Var) && nodeHasUsableIndexAccessForRow(g, ctx, rows[0], node) &&
			!(joinsByEquality(conditions, node.Var) && constantsFindNode(g, ctx, rows[0], node)) {
			return nil, false, nil
		}
		matchNodes = func() ([]matchFrame, error) {
			defer ctx.keepIndexValues(node.Var, true)()
			return matchPattern(g, ctx, []row{{}}, pattern)
		}
	}
	if kept == nil {
		kept = &joinedNodes{}
	}
	if !kept.found {
		nodes, err := matchNodes()
		if err != nil {
			return nil, true, err
		}
		if nodes, err = filterEarly(ctx, conditions, nodes, nil); err != nil {
			return nil, true, err
		}
		kept.nodes, kept.found = nodes, true
	}
	nodes := kept.nodes
	if len(nodes) == 0 {
		return nil, true, nil
	}
	combined := cloneRow(rows[0])
	maps.Copy(combined, nodes[0].r)
	conditions = newlyBound(conditions, combined, rows[0])
	conditions = newlyBound(conditions, combined, nodes[0].r)
	if kept.partners == nil {
		kept.partners = partnersByEquality(ctx, conditions, nodes, node.Var)
	}
	var frames []matchFrame // can be too many for the memory
	checked := 0
	for _, input := range rows {
		for _, candidate := range kept.partners(ctx, input) {
			if checked++; checked%100 == 1 {
				if err := ctx.checkCancelled(); err != nil {
					return nil, true, err
				}
			}
			merged := cloneRow(input)
			maps.Copy(merged, candidate.r)
			if allAllow(ctx, conditions, merged) {
				frames = append(frames, matchFrame{r: merged, path: candidate.path})
			}
		}
	}
	return frames, true, nil
}

// constantsFindNode reports whether an index finds a node by values that are the
// same for each row, and none finds it by the values of a row.
func constantsFindNode(g *graph.Graph, ctx *EvalCtx, r row, node NodeElem) bool {
	finds := func(constant bool) bool {
		defer ctx.keepIndexValues(node.Var, constant)()
		return nodeHasUsableIndexAccessForRow(g, ctx, r, node)
	}
	return finds(true) && !finds(false)
}

// joinsByEquality reports whether a condition compares a value of the variable
// with one of other variables.
func joinsByEquality(conditions []earlyCondition, variable string) bool {
	return slices.ContainsFunc(conditions, func(condition earlyCondition) bool {
		own, _ := ownSide(condition.expression, variable)
		return own != nil
	})
}

// ownSide returns the sides of an equality of which one has just this variable,
// that one first, or nil for other conditions.
func ownSide(condition Expr, variable string) (own, other Expr) {
	equality, ok := condition.(BinExpr)
	if !ok || equality.Op != "=" {
		return nil, nil
	}
	own, other = equality.L, equality.R
	if !referencedVariables(own)[variable] {
		own, other = other, own
	}
	if variables := referencedVariables(own); len(variables) != 1 || !variables[variable] || referencedVariables(other)[variable] {
		return nil, nil
	}
	return own, other
}

// partnersByEquality returns the function that finds the nodes for a row. It
// uses a condition such as node.x = other.y if all values are numbers, strings
// or booleans; otherwise every node can belong to every row.
func partnersByEquality(ctx *EvalCtx, conditions []earlyCondition, nodes []matchFrame, variable string) func(*EvalCtx, row) []matchFrame {
	all := func(*EvalCtx, row) []matchFrame { return nodes }
	for _, condition := range conditions {
		own, other := ownSide(condition.expression, variable)
		if own == nil {
			continue
		}
		table := map[any][]matchFrame{}
		simple := true
		for _, node := range nodes {
			key, ok := equalityKey(ctx, node.r, own)
			if !ok {
				simple = false
				break
			}
			if key != nil {
				table[key] = append(table[key], node)
			}
		}
		if !simple {
			continue
		}
		return func(ctx *EvalCtx, input row) []matchFrame {
			if key, ok := equalityKey(ctx, input, other); ok {
				return table[key]
			}
			return nodes
		}
	}
	return all
}

// equalityKey returns the same key for values that are equal, nil for null,
// and false for a value of another kind or an error.
func equalityKey(ctx *EvalCtx, r row, expression Expr) (key any, ok bool) {
	value, err := evalExpr(r, ctx, expression)
	if err != nil {
		return nil, false
	}
	switch value := value.(type) {
	case nil, bool, string, float64:
		return value, true
	case int64:
		return float64(value), true
	default:
		return nil, false
	}
}
