package cypher

import (
	"fmt"
	"maps"
	"slices"
)

// projectAggregate groups rows by non-aggregate items, feeds one accumulator state per group, and renders the grouped
// values back into projection rows. The smaller helpers below keep each phase explicit without changing evaluation order.
func projectAggregate(ctx *EvalCtx, rows []row, proj Projection, cols []string) ([]projRow, error) {
	aggCalls := collectProjectionAggregates(proj)
	groups := &rowGroups{states: map[string]*groupState{}}
	more := ctx.moreRows
	ctx.moreRows = nil
	for {
		if err := groups.add(ctx, rows, proj, aggCalls); err != nil {
			return nil, err
		}
		if more == nil {
			break
		}
		var err error
		if rows, err = more.block(); err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
	}
	order := groups.order
	if len(order) == 0 {
		if hasGroupingKey(proj, aggCalls) {
			return nil, nil // no rows, no groups
		}
		order = []string{""}
		empty := &groupState{src: ctx.outer, nonAgg: map[int]any{}, aggs: map[int]*aggAccum{}}
		for index, item := range proj.Items {
			if len(aggCalls[index]) != 0 || len(exprVars(item.Expr)) != 0 {
				continue
			}
			value, err := evalStored(nil, ctx, item.Expr)
			if err != nil {
				return nil, err
			}
			empty.nonAgg[index] = value
		}
		groups.states[""] = empty
	}
	return renderAggregateGroups(ctx, proj, cols, aggCalls, groups.states, order)
}

// collectProjectionAggregates returns the aggregates of each item, and after
// them those of ORDER BY and WHERE.
func collectProjectionAggregates(proj Projection) [][]*CallExpr {
	all := make([][]*CallExpr, len(proj.Items))
	for i, item := range proj.Items {
		all[i] = collectAggregates(item.Expr)
	}
	return append(all, proj.aggregatesOfSubclauses()...)
}

type rowGroups struct {
	states map[string]*groupState
	order  []string // the keys, in the order of their first rows
}

func (g *rowGroups) add(ctx *EvalCtx, rows []row, proj Projection, aggCalls [][]*CallExpr) error {
	var explicitKeys []Expr
	if proj.GroupBySet && !proj.GroupByAll {
		var err error
		explicitKeys, err = resolveProjectionGroupKeys(proj)
		if err != nil {
			return err
		}
	}
	for _, r := range rows {
		state := &groupState{nonAgg: map[int]any{}, aggs: map[int]*aggAccum{}, reads: ctx.newProfiledPropertyRow()}
		restoreRow := ctx.profilePropertyRow(state.reads)
		var keyParts []any
		for _, expression := range explicitKeys {
			value, err := evalStored(r, ctx, expression)
			if err != nil {
				return err
			}
			keyParts = append(keyParts, value)
		}
		for i := range proj.Items {
			if err := accumulateProjectionItem(ctx, state, i, r, proj.Items[i].Expr, aggCalls[i]); err != nil {
				return err
			}
			if len(aggCalls[i]) == 0 && (!proj.GroupBySet || proj.GroupByAll) {
				keyParts = append(keyParts, state.nonAgg[i])
			}
		}
		for i := len(proj.Items); i < len(aggCalls); i++ {
			if err := accumulateAggregateCalls(ctx, state, i, aggCalls[i], r); err != nil {
				return err
			}
		}
		restoreRow()
		state.src = r
		key := groupingKey(keyParts)
		if existing, ok := g.states[key]; ok {
			existing.merge(state)
		} else {
			g.states[key] = state
			g.order = append(g.order, key)
		}
	}
	return nil
}

func accumulateProjectionItem(ctx *EvalCtx, state *groupState, item int, r row, expr Expr, calls []*CallExpr) error {
	if len(calls) == 0 {
		value, err := evalStored(r, ctx, expr)
		if err != nil {
			return err
		}
		state.nonAgg[item] = value
		return nil
	}
	if len(calls) == 1 && isTopLevelAggregate(expr) {
		return accumulateAggregateCall(ctx, state, item, calls[0], r)
	}
	return accumulateAggregateCalls(ctx, state, item, calls, r)
}

func accumulateAggregateCalls(ctx *EvalCtx, state *groupState, item int, calls []*CallExpr, r row) error {
	for callIndex, call := range calls {
		key := nestKey(item, callIndex)
		acc := state.aggs[key]
		if acc == nil {
			acc = &aggAccum{}
			state.aggs[key] = acc
		}
		if err := acc.add(ctx, call, r); err != nil {
			return err
		}
	}
	return nil
}

func accumulateAggregateCall(ctx *EvalCtx, state *groupState, item int, call *CallExpr, r row) error {
	acc := &aggAccum{}
	state.aggs[item] = acc
	return acc.add(ctx, call, r)
}

func evalAggregateArguments(ctx *EvalCtx, r row, expressions []Expr) ([]any, error) {
	args := make([]any, len(expressions))
	for index, expression := range expressions {
		value, err := evalStored(r, ctx, expression)
		if err != nil {
			return nil, err
		}
		args[index] = value
	}
	return args, nil
}

// hasGroupingKey reports whether the projection groups its rows. A constant is
// a grouping key as well. GROUP BY () asks for one group.
func hasGroupingKey(proj Projection, aggCalls [][]*CallExpr) bool {
	if proj.GroupBySet && !proj.GroupByAll {
		return len(proj.GroupBy) > 0
	}
	for _, calls := range aggCalls {
		if len(calls) == 0 {
			return true
		}
	}
	return false
}

func renderAggregateGroups(ctx *EvalCtx, proj Projection, cols []string, aggCalls [][]*CallExpr, groups map[string]*groupState, order []string) ([]projRow, error) {
	keepSource := slices.ContainsFunc(aggCalls, func(calls []*CallExpr) bool { return len(calls) == 0 })
	out := make([]projRow, 0, len(order))
	for _, key := range order {
		state := groups[key]
		values, src, err := renderAggregateRow(ctx, proj, cols, aggCalls, state, keepSource)
		if err != nil {
			return nil, err
		}
		out = append(out, projRow{vals: values, src: src, aggCtx: aggregateContext(ctx, proj, aggCalls, state), reads: state.reads})
	}
	return out, nil
}

func renderAggregateRow(ctx *EvalCtx, proj Projection, cols []string, aggCalls [][]*CallExpr, state *groupState, keepSource bool) ([]any, row, error) {
	values := make([]any, len(proj.Items))
	src := maps.Clone(ctx.outer)
	if src == nil {
		src = make(row)
	}
	if keepSource && state.src != nil {
		src = cloneRow(state.src)
	}
	for i, item := range proj.Items {
		calls := aggCalls[i]
		if len(calls) == 0 {
			values[i] = state.nonAgg[i]
		} else if len(calls) == 1 && isTopLevelAggregate(item.Expr) {
			acc := state.aggs[i]
			if acc == nil {
				acc = &aggAccum{}
			}
			value, err := computeAggregate(ctx, calls[0], acc)
			if err != nil {
				return nil, nil, err
			}
			values[i] = value
		} else {
			value, err := renderNestedAggregate(ctx, proj, aggCalls, state, i, calls)
			if err != nil {
				return nil, nil, err
			}
			values[i] = value
		}
		src[cols[i]] = values[i]
	}
	return values, src, nil
}

// contextOfGroup returns a context for the values of a group, which come from
// many rows.
func contextOfGroup(ctx *EvalCtx) *EvalCtx {
	ctx.startRow(nil)
	group := NewEvalCtx(ctx.g, ctx.params)
	group.current = nil
	return group
}

func renderNestedAggregate(ctx *EvalCtx, proj Projection, aggCalls [][]*CallExpr, state *groupState, item int, calls []*CallExpr) (any, error) {
	sub := contextOfGroup(ctx)
	sub.aggResolver = func(call CallExpr) (any, error) {
		for callIndex, candidate := range calls {
			if sameCall(*candidate, call) {
				acc := state.aggs[nestKey(item, callIndex)]
				if acc == nil {
					acc = &aggAccum{}
				}
				return computeAggregate(sub, &call, acc)
			}
		}
		return nil, fmt.Errorf("cypher: unresolved aggregate %s()", call.Name)
	}
	base := cloneRow(state.src)
	for i, candidate := range proj.Items {
		if len(aggCalls[i]) != 0 {
			continue
		}
		base[colKey(candidate)] = state.nonAgg[i]
		if variable, ok := candidate.Expr.(VarExpr); ok {
			base[variable.Name] = state.nonAgg[i]
		}
	}
	return evalStored(base, sub, proj.Items[item].Expr)
}

func aggregateContext(ctx *EvalCtx, proj Projection, aggCalls [][]*CallExpr, state *groupState) *EvalCtx {
	pctx := contextOfGroup(ctx)
	pctx.aggResolver = func(call CallExpr) (any, error) {
		for i, itemCalls := range aggCalls {
			for callIndex, candidate := range itemCalls {
				if !sameCall(*candidate, call) {
					continue
				}
				key := nestKey(i, callIndex)
				if len(itemCalls) == 1 && i < len(proj.Items) && isTopLevelAggregate(proj.Items[i].Expr) {
					key = i
				}
				acc := state.aggs[key]
				if acc == nil {
					acc = &aggAccum{}
				}
				return computeAggregate(pctx, candidate, acc)
			}
		}
		return nil, fmt.Errorf("cypher: aggregate function %s() is only valid in RETURN/WITH", call.Name)
	}
	return pctx
}
