package cypher

import (
	"fmt"
	"math"
	"sort"

	"graphdb/internal/graph"
)

// projRow is one projected output row plus the source binding used to
// evaluate ORDER BY expressions.
type projRow struct {
	vals   []any
	src    row
	aggCtx *EvalCtx // per-group aggregate resolver for ORDER BY (aggregation projections)
}

// project evaluates a RETURN projection into a final Result.
func project(ctx *EvalCtx, rows []row, proj Projection) (*Result, error) {
	cols, out, err := projectCore(ctx, rows, proj)
	if err != nil {
		return nil, err
	}
	res := &Result{Columns: cols}
	for _, p := range out {
		rendered := make([]any, len(p.vals))
		for i := range p.vals {
			rendered[i] = render(p.vals[i])
		}
		res.Rows = append(res.Rows, rendered)
	}
	return res, nil
}

// projectRows evaluates a WITH projection into new binding rows for the next
// pipeline stage.
func projectRows(ctx *EvalCtx, rows []row, proj Projection) ([]row, error) {
	cols, out, err := projectCore(ctx, rows, proj)
	if err != nil {
		return nil, err
	}
	var result []row
	for _, p := range out {
		nr := make(row, len(cols))
		for i, c := range cols {
			nr[c] = p.vals[i]
		}
		if proj.Where != nil {
			// WITH ... WHERE may reference pre-projection variables too, so
			// evaluate the predicate against a row merged with the source.
			merged := cloneRow(p.src)
			for k, v := range nr {
				if _, exists := merged[k]; !exists {
					merged[k] = v
				}
			}
			v, err := evalExpr(merged, ctx, proj.Where)
			if err != nil {
				return nil, err
			}
			b, err := boolVal(v)
			if err != nil {
				return nil, err
			}
			if !b {
				continue
			}
		}
		result = append(result, nr)
	}
	return result, nil
}

// matchBoundVars appends any variables newly introduced by the given patterns to
// boundCols (returning the updated slice), so a RETURN/WITH * can name them even
// when no rows matched.
func matchBoundVars(bound []string, pats []Pattern) []string {
	existing := map[string]bool{}
	for _, k := range bound {
		existing[k] = true
	}
	add := func(name string) {
		if name != "" && !existing[name] {
			existing[name] = true
			bound = append(bound, name)
		}
	}
	for _, p := range pats {
		for _, el := range p.Elements {
			switch e := el.(type) {
			case NodeElem:
				add(e.Var)
			case RelElem:
				add(e.Var)
			}
		}
		add(p.PathVar)
	}
	return bound
}

// projectionOutCols returns the column names a projection stage binds: its item
// names for an explicit list, or the incoming binding unchanged for *.
func projectionOutCols(proj Projection, in []string) []string {
	if proj.Star {
		return in
	}
	cols := make([]string, 0, len(proj.Items))
	for _, it := range proj.Items {
		cols = append(cols, colName(it))
	}
	return cols
}

func projectCore(ctx *EvalCtx, rows []row, proj Projection) ([]string, []projRow, error) {
	// Determine columns.
	var cols []string
	if proj.Star {
		seen := map[string]bool{}
		for _, r := range rows {
			for k := range r {
				seen[k] = true
			}
		}
		for k := range seen {
			cols = append(cols, k)
		}
		if len(cols) == 0 && ctx.boundCols != nil {
			// No rows to observe (e.g. an aggregate over empty input); use the known
			// binding schema so * still declares its columns.
			cols = append([]string{}, ctx.boundCols...)
		} else {
			sort.Strings(cols)
		}
	} else {
		for _, item := range proj.Items {
			cols = append(cols, colName(item))
		}
	}

	var out []projRow
	var err error
	if !proj.Star && hasAggregate(proj) {
		out, err = projectAggregate(ctx, rows, proj, cols)
	} else if proj.Star {
		out, err = projectStar(ctx, rows, proj, cols)
	} else {
		out, err = projectPlain(ctx, rows, proj, cols)
	}
	if err != nil {
		return nil, nil, err
	}

	// DISTINCT on projected values.
	if proj.Distinct {
		seen := map[string]bool{}
		uniq := out[:0]
		for _, p := range out {
			key := sortKeysString(p.vals)
			if seen[key] {
				continue
			}
			seen[key] = true
			uniq = append(uniq, p)
		}
		out = uniq
	}

	// ORDER BY.
	if proj.Order != nil {
		if err := sortProjected(ctx, out, proj.Order, cols); err != nil {
			return nil, nil, err
		}
	}

	// SKIP / LIMIT (may be parameters or literals).
	skip := 0
	if proj.Skip != nil {
		skip, err = evalBound(ctx, rows, proj.Skip)
		if err != nil {
			return nil, nil, err
		}
	}
	limit := -1 // -1 = unbounded
	if proj.Limit != nil {
		limit, err = evalBound(ctx, rows, proj.Limit)
		if err != nil {
			return nil, nil, err
		}
	}
	if skip > 0 {
		if skip >= len(out) {
			out = nil
		} else {
			out = out[skip:]
		}
	}
	if limit >= 0 && limit < len(out) {
		out = out[:limit]
	}
	return cols, out, nil
}

// evalBound evaluates a SKIP/LIMIT expression (caller checks nil first).
func evalBound(ctx *EvalCtx, rows []row, e Expr) (int, error) {
	// Evaluate against the first row (params and constants).
	var base row
	if len(rows) > 0 {
		base = rows[0]
	}
	v, err := evalExpr(base, ctx, e)
	if err != nil {
		return 0, err
	}
	if v == nil {
		return 0, nil
	}
	i, ok := v.(int64)
	if !ok {
		return 0, fmt.Errorf("cypher: LIMIT/SKIP must evaluate to an integer")
	}
	if i < 0 {
		return 0, fmt.Errorf("cypher: LIMIT/SKIP cannot be negative")
	}
	return int(i), nil
}

func projectStar(ctx *EvalCtx, rows []row, proj Projection, cols []string) ([]projRow, error) {
	var out []projRow
	for _, r := range rows {
		vals := make([]any, len(cols))
		for i, c := range cols {
			vals[i] = r[c]
		}
		out = append(out, projRow{vals: vals, src: r})
	}
	return out, nil
}

func projectPlain(ctx *EvalCtx, rows []row, proj Projection, cols []string) ([]projRow, error) {
	var out []projRow
	for _, r := range rows {
		vals := make([]any, len(proj.Items))
		for i, item := range proj.Items {
			v, err := evalExpr(r, ctx, item.Expr)
			if err != nil {
				return nil, err
			}
			vals[i] = v
		}
		out = append(out, projRow{vals: vals, src: r})
	}
	return out, nil
}

// projectAggregate groups rows by the non-aggregate items and computes
// aggregates per group.
func projectAggregate(ctx *EvalCtx, rows []row, proj Projection, cols []string) ([]projRow, error) {
	// Precompute per-item aggregate specs.
	// For each item, the list of aggregate calls it contains (in order).
	aggCalls := make([][]*CallExpr, len(proj.Items))
	for i, item := range proj.Items {
		aggCalls[i] = collectAggregates(item.Expr)
	}

	// (groupState is hoisted to package level; see below.)
	groups := map[string]*groupState{}
	order := []string{}

	accumItem := func(gs *groupState, i int, r row) error {
		calls := aggCalls[i]
		if len(calls) == 0 {
			v, err := evalExpr(r, ctx, proj.Items[i].Expr)
			if err != nil {
				return err
			}
			gs.nonAgg[i] = v
			return nil
		}
		if len(calls) == 1 && isTopLevelAggregate(proj.Items[i].Expr) {
			acc := &aggAccum{rows: 1}
			if !calls[0].Star && len(calls[0].Args) > 0 {
				av, err := evalExpr(r, ctx, calls[0].Args[0])
				if err != nil {
					return err
				}
				if av != nil {
					acc.values = []any{av}
				}
			}
			gs.aggs[i] = acc
			return nil
		}
		// Nested aggregates: accumulate each call's argument separately.
		for c, call := range calls {
			acc := gs.aggs[nestKey(i, c)]
			if acc == nil {
				acc = &aggAccum{rows: 1}
				gs.aggs[nestKey(i, c)] = acc
			} else {
				acc.rows++
			}
			if !call.Star && len(call.Args) > 0 {
				av, err := evalExpr(r, ctx, call.Args[0])
				if err != nil {
					return err
				}
				if av != nil {
					acc.values = append(acc.values, av)
				}
			}
		}
		return nil
	}

	for _, r := range rows {
		var keyParts []any
		gs := &groupState{nonAgg: map[int]any{}, aggs: map[int]*aggAccum{}}
		for i := range proj.Items {
			if err := accumItem(gs, i, r); err != nil {
				return nil, err
			}
			if len(aggCalls[i]) == 0 {
				keyParts = append(keyParts, gs.nonAgg[i]) // grouping-key values drive the group identity.
			}
		}
		gs.src = r // representative source row for nested-agg / ORDER BY resolution (set before merging).
		key := sortKeysString(keyParts)
		if existing, ok := groups[key]; ok {
			existing.merge(gs)
			continue
		}
		groups[key] = gs
		order = append(order, key)
	}

	if len(order) == 0 {
		// With zero input rows, emit a single row only when the projection has no
		// variable-referencing grouping key; otherwise there are no groups to report.
		for i := range proj.Items {
			if len(aggCalls[i]) == 0 && len(exprVars(proj.Items[i].Expr)) > 0 {
				return nil, nil
			}
		}
		order = []string{""}
		groups[""] = &groupState{nonAgg: map[int]any{}, aggs: map[int]*aggAccum{}}
	}
	// A grouped projection carries the representative source row so ORDER BY can
	// reference pre-projection variables (functionally dependent on the group key).
	hasGroupingKey := false
	for i := range proj.Items {
		if len(aggCalls[i]) == 0 {
			hasGroupingKey = true
			break
		}
	}
	var out []projRow
	for _, key := range order {
		gs := groups[key]
		vals := make([]any, len(proj.Items))
		src := make(row)
		if hasGroupingKey && gs.src != nil {
			src = cloneRow(gs.src)
		}
		for i := range proj.Items {
			calls := aggCalls[i]
			if len(calls) == 0 {
				vals[i] = gs.nonAgg[i]
			} else if len(calls) == 1 && isTopLevelAggregate(proj.Items[i].Expr) {
				acc := gs.aggs[i]
				if acc == nil {
					acc = &aggAccum{}
				}
				v, err := computeAggregate(ctx, calls[0], acc)
				if err != nil {
					return nil, err
				}
				vals[i] = v
			} else {
				// Nested: evaluate the expression with aggregate calls
				// resolved against this group's accumulators.
				sub := NewEvalCtx(ctx.g, ctx.params)
				sub.aggResolver = func(call CallExpr) (any, error) {
					idx := -1
					for c, ca := range calls {
						if sameCall(*ca, call) {
							idx = c
							break
						}
					}
					if idx < 0 {
						return nil, fmt.Errorf("cypher: unresolved aggregate %s()", call.Name)
					}
					acc := gs.aggs[nestKey(i, idx)]
					if acc == nil {
						acc = &aggAccum{}
					}
					return computeAggregate(sub, &call, acc)
				}
				// Bind non-aggregate group keys by their column/variable names
				// so the nested expression can reference them, seeded with a
				// representative source row so pre-projection variables (e.g.
				// a MATCH-bound node) remain resolvable.
				base := cloneRow(gs.src)
				for j, it := range proj.Items {
					if len(aggCalls[j]) != 0 {
						continue
					}
					base[colName(it)] = gs.nonAgg[j]
					if ve, ok := it.Expr.(VarExpr); ok {
						base[ve.Name] = gs.nonAgg[j]
					}
				}
				v, err := evalExpr(base, sub, proj.Items[i].Expr)
				if err != nil {
					return nil, err
				}
				vals[i] = v
			}
			src[cols[i]] = vals[i]
		}
		pctx := NewEvalCtx(ctx.g, ctx.params)
		pctx.aggResolver = func(call CallExpr) (any, error) {
			for i := range proj.Items {
				itemCalls := aggCalls[i]
				if len(itemCalls) == 0 {
					continue
				}
				for c, ca := range itemCalls {
					if !sameCall(*ca, call) {
						continue
					}
					key := nestKey(i, c)
					if len(itemCalls) == 1 && isTopLevelAggregate(proj.Items[i].Expr) {
						key = i
					}
					acc := gs.aggs[key]
					if acc == nil {
						acc = &aggAccum{}
					}
					return computeAggregate(pctx, ca, acc)
				}
			}
			return nil, fmt.Errorf("cypher: aggregate function %s() is only valid in RETURN/WITH", call.Name)
		}
		out = append(out, projRow{vals: vals, src: src, aggCtx: pctx})
	}
	return out, nil
}

// groupState accumulates one aggregate group's per-item state across the input rows that share its key.
type groupState struct {
	nonAgg map[int]any       // evaluated non-aggregate (grouping-key) values, by item index
	aggs   map[int]*aggAccum // aggregate accumulators; top-level single-aggregate items use the raw item index as key
	src    row               // representative source row so nested-agg / ORDER BY can resolve pre-projection variables
}

// merge folds a freshly accumulated per-row group state into an existing group, combining its accumulators and non-aggregate
// key values. It is invoked once for each input row that lands on an already-seen group key.
func (gs *groupState) merge(fresh *groupState) {
	for k, acc := range fresh.aggs {
		e := gs.aggs[k]
		if e == nil {
			e = &aggAccum{rows: 1}
			gs.aggs[k] = e
		} else {
			e.rows += acc.rows
		}
		e.values = append(e.values, acc.values...)
	}
	for k, v := range fresh.nonAgg {
		gs.nonAgg[k] = v
	}
	if gs.src == nil {
		gs.src = fresh.src
	}
}

// nestKey derives a unique accumulator key for (itemIdx, callIdx). Top-level
// single-aggregate items use the raw item index as their key, so nested keys are
// offset well clear of any realistic item count to avoid collisions.
func nestKey(item, call int) int { return 1_000_000 + item*1000 + call }

func sameCall(a, b CallExpr) bool {
	if a.Name != b.Name || a.Star != b.Star || a.Distinct != b.Distinct || len(a.Args) != len(b.Args) {
		return false
	}
	for i := range a.Args {
		if exprText(a.Args[i]) != exprText(b.Args[i]) {
			return false
		}
	}
	return true
}

// collectAggregates returns all aggregate CallExpr nodes in e, in order.
func collectAggregates(e Expr) []*CallExpr {
	var out []*CallExpr
	walk(e, func(ee Expr) bool {
		if call, ok := ee.(CallExpr); ok && aggFunctions[call.Name] {
			cp := call
			out = append(out, &cp)
			return false // don't descend into aggregate args (no nested aggs allowed)
		}
		return true
	})
	return out
}

// isTopLevelAggregate reports whether e is exactly an aggregate call.
func isTopLevelAggregate(e Expr) bool {
	call, ok := e.(CallExpr)
	return ok && aggFunctions[call.Name]
}

// walk visits e and its children, calling fn; returns false to stop descent.
func walk(e Expr, fn func(Expr) bool) {
	if e == nil || !fn(e) {
		return
	}
	switch v := e.(type) {
	case PropExpr:
		walk(v.Target, fn)
	case IndexExpr:
		walk(v.Target, fn)
		walk(v.Index, fn)
	case SliceExpr:
		walk(v.Target, fn)
		walk(v.From, fn)
		walk(v.To, fn)
	case ListExpr:
		for _, el := range v.Elems {
			walk(el, fn)
		}
	case MapExpr:
		for _, el := range v.Vals {
			walk(el, fn)
		}
	case ListCompExpr:
		walk(v.In, fn)
		walk(v.Where, fn)
		walk(v.Result, fn)
	case CaseExpr:
		walk(v.Operand, fn)
		for _, w := range v.Whens {
			walk(w.When, fn)
			walk(w.Then, fn)
		}
		walk(v.Else, fn)
	case BinExpr:
		walk(v.L, fn)
		walk(v.R, fn)
	case UnExpr:
		walk(v.X, fn)
	case CallExpr:
		for _, a := range v.Args {
			walk(a, fn)
		}
	case ExistsExpr:
		walk(v.Arg, fn)
	case PredCallExpr:
		walk(v.List, fn)
		walk(v.Where, fn)
	}
}

// aggAccum accumulates values for one aggregate expression across a group.
type aggAccum struct {
	rows   int
	values []any
}

// computeAggregate reduces an accumulator for an aggregate call.
func computeAggregate(ctx *EvalCtx, call *CallExpr, acc *aggAccum) (any, error) {
	if call.Star && call.Name == "count" {
		return int64(acc.rows), nil
	}
	// count(DISTINCT x): dedup values.
	if call.Distinct {
		seen := map[string]bool{}
		var vals []any
		for _, v := range acc.values {
			k := sortKeysString([]any{v})
			if seen[k] {
				continue
			}
			seen[k] = true
			vals = append(vals, v)
		}
		acc.values = vals
	}
	switch call.Name {
	case "count":
		return int64(len(acc.values)), nil
	case "collect", "collectlist":
		out := make([]any, len(acc.values))
		copy(out, acc.values)
		return out, nil
	case "sum":
		nums, err := expandNumeric(acc.values)
		if err != nil {
			return nil, err
		}
		var sum float64
		for _, f := range nums {
			sum += f
		}
		return intOrFloat(sum, acc.values), nil
	case "avg":
		nums, err := expandNumeric(acc.values)
		if err != nil {
			return nil, err
		}
		if len(nums) == 0 {
			return nil, nil
		}
		var sum float64
		for _, f := range nums {
			sum += f
		}
		return sum / float64(len(nums)), nil
	case "min", "max":
		if len(acc.values) == 0 {
			return nil, nil
		}
		best := acc.values[0]
		for _, v := range acc.values[1:] {
			cmp, err := compareTotal(v, best)
			if err != nil {
				return nil, err
			}
			if (call.Name == "min" && cmp < 0) || (call.Name == "max" && cmp > 0) {
				best = v
			}
		}
		return best, nil
	case "stddev", "stddevp", "stdev", "stdevp":
		nums, err := expandNumeric(acc.values)
		if err != nil {
			return nil, err
		}
		if len(nums) == 0 {
			return nil, nil
		}
		var mean float64
		for _, f := range nums {
			mean += f
		}
		mean /= float64(len(nums))
		var sumSq float64
		for _, f := range nums {
			d := f - mean
			sumSq += d * d
		}
		// stddev/stdev = sample (n-1), stddevp/stdevp = population (n).
		denom := len(nums)
		if call.Name == "stddev" || call.Name == "stdev" {
			if denom <= 1 {
				return nil, nil
			}
			denom--
		}
		return math.Sqrt(sumSq / float64(denom)), nil
	case "percentilecont", "percentiledisc":
		nums, err := expandNumeric(acc.values)
		if err != nil {
			return nil, err
		}
		if len(nums) == 0 {
			return nil, nil
		}
		// The percentile argument is the last aggregate argument.
		pv, err := evalExpr(row{}, ctx, call.Args[len(call.Args)-1])
		if err != nil {
			return nil, err
		}
		p, _ := toFloat(pv)
		if p < 0 || p > 1 {
			return nil, fmt.Errorf("cypher: percentile must be between 0.0 and 1.0")
		}
		sort.Float64s(nums)
		idx := p * float64(len(nums)-1)
		lo := int(math.Floor(idx))
		hi := int(math.Ceil(idx))
		if call.Name == "percentiledisc" {
			return nums[lo], nil
		}
		frac := idx - float64(lo)
		return nums[lo]*(1-frac) + nums[hi]*frac, nil
	}
	return nil, fmt.Errorf("cypher: unknown aggregate %q()", call.Name)
}

// expandNumeric flattens list values and converts each element to float64,
// for sum()/avg() over scalar or list arguments.
func expandNumeric(values []any) ([]float64, error) {
	var out []float64
	for _, v := range values {
		if list, ok := v.([]any); ok {
			for _, e := range list {
				f, ok := toFloat(e)
				if !ok {
					return nil, fmt.Errorf("cypher: sum/avg require numeric values, got %s", describe(e))
				}
				out = append(out, f)
			}
			continue
		}
		f, ok := toFloat(v)
		if !ok {
			return nil, fmt.Errorf("cypher: sum/avg require numeric values, got %s", describe(v))
		}
		out = append(out, f)
	}
	return out, nil
}

func intOrFloat(f float64, values []any) any {
	for _, v := range values {
		if _, ok := v.(int64); ok {
			return f
		}
	}
	return f
}

// hasAggregate reports whether any projection item contains an aggregate
// (including aggregates nested inside maps/lists/expressions).
func hasAggregate(proj Projection) bool {
	for _, item := range proj.Items {
		if len(collectAggregates(item.Expr)) > 0 {
			return true
		}
	}
	return false
}

// sortProjected orders projRows by the ORDER BY items, evaluating each key
// against the row's source binding (falling back to projected columns).
func sortProjected(ctx *EvalCtx, out []projRow, order *OrderClause, cols []string) error {
	// Pair each row with its precomputed sort keys so indices stay aligned
	// during the sort.
	type sortable struct {
		p    projRow
		keys []any
	}
	rows := make([]sortable, len(out))
	for i, p := range out {
		effCtx := ctx
		if p.aggCtx != nil {
			effCtx = p.aggCtx
		}
		keys := make([]any, len(order.Items))
		for j, oi := range order.Items {
			v, err := evalOrderKey(effCtx, p.src, oi.Expr, cols, p.vals)
			if err != nil {
				return err
			}
			keys[j] = v
		}
		rows[i] = sortable{p: p, keys: keys}
	}
	var sortErr error
	sort.SliceStable(rows, func(a, b int) bool {
		if sortErr != nil {
			return false
		}
		for j := range order.Items {
			cmp, err := compareTotal(rows[a].keys[j], rows[b].keys[j])
			if err != nil {
				sortErr = err
				return false
			}
			if cmp == 0 {
				continue
			}
			if order.Items[j].Desc {
				return cmp > 0
			}
			return cmp < 0
		}
		return false
	})
	if sortErr != nil {
		return sortErr
	}
	for i := range rows {
		out[i] = rows[i].p
	}
	return nil
}

// evalOrderKey evaluates an ORDER BY expression, preferring a projected
// column value when the expression is a bare variable naming one.
func evalOrderKey(ctx *EvalCtx, src row, e Expr, cols []string, vals []any) (any, error) {
	// ORDER BY may reference either source variables or projected aliases.
	// Merge them into a single row so arbitrary expressions resolve both.
	m := cloneRow(src)
	for i, c := range cols {
		// Projected aliases shadow any source variable of the same name.
		m[c] = vals[i]
	}
	// If the ORDER BY expression is exactly a projected expression (by text),
	// use the already-computed projected value (e.g. ORDER BY n.name matching
	// RETURN n.name in a grouped query).
	if et := exprText(e); et != "" {
		for i, c := range cols {
			if c == et {
				return vals[i], nil
			}
		}
	}
	v, err := evalExpr(m, ctx, e)
	if err != nil {
		return nil, err
	}
	return v, nil
}

// render converts a value into a JSON-friendly representation for results.
func render(v any) any {
	switch t := v.(type) {
	case *graph.Node:
		return map[string]any{
			"id":         int64(t.ID),
			"labels":     t.Labels,
			"properties": t.Props,
		}
	case *graph.Relationship:
		return map[string]any{
			"id":         int64(t.ID),
			"type":       t.Type,
			"start":      int64(t.Start),
			"end":        int64(t.End),
			"properties": t.Props,
		}
	case PathValue:
		out := make([]any, len(t))
		for i := range t {
			out[i] = render(t[i])
		}
		return out
	case DurationValue:
		return t.String()
	case DateValue, DateTimeValue, LocalDateTimeValue, TimeValue, LocalTimeValue, PointValue:
		return t.(interface{ String() string }).String()
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = render(t[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			out[k] = render(v)
		}
		return out
	default:
		return v
	}
}
