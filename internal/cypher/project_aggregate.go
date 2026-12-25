package cypher

import "fmt"

// projectAggregate groups rows by non-aggregate items, feeds one accumulator state per group, and renders the grouped
// values back into projection rows. The smaller helpers below keep each phase explicit without changing evaluation order.
func projectAggregate(ctx *EvalCtx, rows []row, proj Projection, cols []string) ([]projRow, error) {
	aggCalls := collectProjectionAggregates(proj)
	groups, order, err := buildAggregateGroups(ctx, rows, proj, aggCalls)
	if err != nil {
		return nil, err
	}
	if len(order) == 0 {
		if proj.GroupBySet && !proj.GroupByAll && len(proj.GroupBy) > 0 {
			return nil, nil
		}
		if hasVariableGroupingKey(proj, aggCalls) {
			return nil, nil
		}
		order = []string{""}
		empty := &groupState{nonAgg: map[int]any{}, aggs: map[int]*aggAccum{}}
		for index, item := range proj.Items {
			if len(aggCalls[index]) != 0 || len(exprVars(item.Expr)) != 0 {
				continue
			}
			value, err := evalExpr(nil, ctx, item.Expr)
			if err != nil {
				return nil, err
			}
			empty.nonAgg[index] = value
		}
		groups[""] = empty
	}
	return renderAggregateGroups(ctx, proj, cols, aggCalls, groups, order)
}

func collectProjectionAggregates(proj Projection) [][]*CallExpr {
	all := make([][]*CallExpr, len(proj.Items))
	for i, item := range proj.Items {
		all[i] = collectAggregates(item.Expr)
	}
	return all
}

func buildAggregateGroups(ctx *EvalCtx, rows []row, proj Projection, aggCalls [][]*CallExpr) (map[string]*groupState, []string, error) {
	groups := map[string]*groupState{}
	order := []string{}
	var explicitKeys []Expr
	if proj.GroupBySet && !proj.GroupByAll {
		var err error
		explicitKeys, err = resolveProjectionGroupKeys(proj)
		if err != nil {
			return nil, nil, err
		}
	}
	for _, r := range rows {
		state := &groupState{nonAgg: map[int]any{}, aggs: map[int]*aggAccum{}, reads: ctx.newProfiledPropertyRow()}
		restoreRow := ctx.profilePropertyRow(state.reads)
		var keyParts []any
		for _, expression := range explicitKeys {
			value, err := evalExpr(r, ctx, expression)
			if err != nil {
				return nil, nil, err
			}
			keyParts = append(keyParts, value)
		}
		for i := range proj.Items {
			if err := accumulateProjectionItem(ctx, state, i, r, proj.Items[i].Expr, aggCalls[i]); err != nil {
				return nil, nil, err
			}
			if len(aggCalls[i]) == 0 && (!proj.GroupBySet || proj.GroupByAll) {
				keyParts = append(keyParts, state.nonAgg[i])
			}
		}
		restoreRow()
		state.src = r
		key := sortKeysString(keyParts)
		if existing, ok := groups[key]; ok {
			existing.merge(state)
		} else {
			groups[key] = state
			order = append(order, key)
		}
	}
	return groups, order, nil
}

func accumulateProjectionItem(ctx *EvalCtx, state *groupState, item int, r row, expr Expr, calls []*CallExpr) error {
	if len(calls) == 0 {
		value, err := evalExpr(r, ctx, expr)
		if err != nil {
			return err
		}
		state.nonAgg[item] = value
		return nil
	}
	if len(calls) == 1 && isTopLevelAggregate(expr) {
		return accumulateAggregateCall(ctx, state, item, calls[0], r)
	}
	for callIndex, call := range calls {
		key := nestKey(item, callIndex)
		acc := state.aggs[key]
		if acc == nil {
			acc = &aggAccum{rows: 1}
			state.aggs[key] = acc
		} else {
			acc.rows++
		}
		if !call.Star && len(call.Args) > 0 {
			if _, custom := lookupUserAggregateFunction(call.Name); custom {
				args, err := evalAggregateArguments(ctx, r, call.Args)
				if err != nil {
					return err
				}
				acc.values = append(acc.values, args)
				continue
			}
			value, err := evalExpr(r, ctx, call.Args[0])
			if err != nil {
				return err
			}
			if value != nil {
				acc.values = append(acc.values, value)
			}
		}
	}
	return nil
}

func accumulateAggregateCall(ctx *EvalCtx, state *groupState, item int, call *CallExpr, r row) error {
	acc := &aggAccum{rows: 1}
	if !call.Star && len(call.Args) > 0 {
		if _, custom := lookupUserAggregateFunction(call.Name); custom {
			args, err := evalAggregateArguments(ctx, r, call.Args)
			if err != nil {
				return err
			}
			acc.values = []any{args}
			state.aggs[item] = acc
			return nil
		}
		value, err := evalExpr(r, ctx, call.Args[0])
		if err != nil {
			return err
		}
		if value != nil {
			acc.values = []any{value}
		}
	}
	state.aggs[item] = acc
	return nil
}

func evalAggregateArguments(ctx *EvalCtx, r row, expressions []Expr) ([]any, error) {
	args := make([]any, len(expressions))
	for index, expression := range expressions {
		value, err := evalExpr(r, ctx, expression)
		if err != nil {
			return nil, err
		}
		args[index] = value
	}
	return args, nil
}

func hasVariableGroupingKey(proj Projection, aggCalls [][]*CallExpr) bool {
	for i, item := range proj.Items {
		if len(aggCalls[i]) == 0 && len(exprVars(item.Expr)) > 0 {
			return true
		}
	}
	return false
}

func renderAggregateGroups(ctx *EvalCtx, proj Projection, cols []string, aggCalls [][]*CallExpr, groups map[string]*groupState, order []string) ([]projRow, error) {
	hasGroupingKey := false
	for _, calls := range aggCalls {
		if len(calls) == 0 {
			hasGroupingKey = true
			break
		}
	}
	out := make([]projRow, 0, len(order))
	for _, key := range order {
		state := groups[key]
		values, src, err := renderAggregateRow(ctx, proj, cols, aggCalls, state, hasGroupingKey)
		if err != nil {
			return nil, err
		}
		out = append(out, projRow{vals: values, src: src, aggCtx: aggregateContext(ctx, proj, aggCalls, state), reads: state.reads})
	}
	return out, nil
}

func renderAggregateRow(ctx *EvalCtx, proj Projection, cols []string, aggCalls [][]*CallExpr, state *groupState, hasGroupingKey bool) ([]any, row, error) {
	values := make([]any, len(proj.Items))
	src := make(row)
	if hasGroupingKey && state.src != nil {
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

func renderNestedAggregate(ctx *EvalCtx, proj Projection, aggCalls [][]*CallExpr, state *groupState, item int, calls []*CallExpr) (any, error) {
	sub := NewEvalCtx(ctx.g, ctx.params)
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
		base[colName(candidate)] = state.nonAgg[i]
		if variable, ok := candidate.Expr.(VarExpr); ok {
			base[variable.Name] = state.nonAgg[i]
		}
	}
	return evalExpr(base, sub, proj.Items[item].Expr)
}

func aggregateContext(ctx *EvalCtx, proj Projection, aggCalls [][]*CallExpr, state *groupState) *EvalCtx {
	pctx := NewEvalCtx(ctx.g, ctx.params)
	pctx.aggResolver = func(call CallExpr) (any, error) {
		for i, itemCalls := range aggCalls {
			for callIndex, candidate := range itemCalls {
				if !sameCall(*candidate, call) {
					continue
				}
				key := nestKey(i, callIndex)
				if len(itemCalls) == 1 && isTopLevelAggregate(proj.Items[i].Expr) {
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
