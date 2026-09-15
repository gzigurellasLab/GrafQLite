package cypher

import (
	"fmt"
	"math"
	"sort"

	"github.com/gzigurella/GrafQLite/internal/graph"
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
		wire := make([]any, len(p.vals))
		for i, value := range p.vals {
			wire[i] = wireValue(value)
		}
		res.RawRows = append(res.RawRows, wire)
	}
	return res, nil
}

// wireValue preserves typed scalar and graph values for Bolt. Graph entities
// must remain typed here so the Bolt adapter can select the correct entity
// struct shape for the negotiated protocol generation.
func wireValue(v any) any {
	switch value := v.(type) {
	case *graph.Node, *graph.Relationship, PathValue:
		return value
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = wireValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[key] = wireValue(item)
		}
		return out
	default:
		return v
	}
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
	case MapProjectionExpr:
		walk(v.Source, fn)
		for _, entry := range v.Entries {
			walk(entry.Expr, fn)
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
		nums, allIntegers, err := expandNumericTyped(acc.values)
		if err != nil {
			return nil, err
		}
		if allIntegers {
			var sum int64
			overflow := false
			addInteger := func(value int64) {
				if (value > 0 && sum > math.MaxInt64-value) || (value < 0 && sum < math.MinInt64-value) {
					overflow = true
					return
				}
				sum += value
			}
			for _, value := range acc.values {
				addInteger(value.(int64))
			}
			if !overflow {
				return sum, nil
			}
		}
		var sum float64
		for _, f := range nums {
			sum += f
		}
		return sum, nil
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

// expandNumeric converts scalar numeric aggregate arguments to float64.
// Neo4j rejects list-valued arguments to sum()/avg() instead of flattening
// them, so list values are reported as a type error here.
func expandNumeric(values []any) ([]float64, error) {
	nums, _, err := expandNumericTyped(values)
	return nums, err
}

func expandNumericTyped(values []any) ([]float64, bool, error) {
	var out []float64
	allIntegers := true
	for _, v := range values {
		if _, ok := v.([]any); ok {
			return nil, false, fmt.Errorf("cypher: sum/avg require numeric values, got %s", describe(v))
		}
		if integer, ok := v.(int64); ok {
			out = append(out, float64(integer))
			continue
		}
		f, ok := v.(float64)
		if !ok {
			return nil, false, fmt.Errorf("cypher: sum/avg require numeric values, got %s", describe(v))
		}
		allIntegers = false
		out = append(out, f)
	}
	return out, allIntegers, nil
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
