package cypher

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// projRow is one projected output row plus the source binding used to
// evaluate ORDER BY expressions.
type projRow struct {
	vals   []any
	src    row
	aggCtx *EvalCtx // per-group aggregate resolver for ORDER BY (aggregation projections)
	reads  map[profiledPropertyRead]struct{}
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
			value, err := sanitizeVisibleValue(ctx, p.vals[i])
			if err != nil {
				return nil, err
			}
			p.vals[i] = value
			rendered[i] = render(value)
		}
		res.Rows = append(res.Rows, rendered)
		wire := make([]any, len(p.vals))
		for i, value := range p.vals {
			wire[i] = wireValue(value)
		}
		res.RawRows = append(res.RawRows, wire)
		if _, read := p.src[csvPlaceKey]; read && p.aggCtx == nil {
			place := row{}
			copyCSVPlace(place, p.src)
			res.csvPlaces = append(res.csvPlaces, place)
		}
	}
	return res, nil
}

func sanitizeVisibleValue(ctx *EvalCtx, value any) (any, error) {
	if ctx == nil || ctx.entityPropertyAccessFilter == nil || ctx.innerRows {
		return value, nil
	}
	switch v := value.(type) {
	case *graph.Node:
		props, err := visibleEntityProperties(ctx, v)
		if err != nil {
			return nil, err
		}
		copy := *v
		copy.Labels = append([]string(nil), v.Labels...)
		copy.Props = props
		return &copy, nil
	case *graph.Relationship:
		props, err := visibleEntityProperties(ctx, v)
		if err != nil {
			return nil, err
		}
		copy := *v
		copy.Props = props
		return &copy, nil
	case PathValue:
		out := make(PathValue, len(v))
		for i, item := range v {
			clean, err := sanitizeVisibleValue(ctx, item)
			if err != nil {
				return nil, err
			}
			out[i] = clean
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			clean, err := sanitizeVisibleValue(ctx, item)
			if err != nil {
				return nil, err
			}
			out[i] = clean
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			clean, err := sanitizeVisibleValue(ctx, item)
			if err != nil {
				return nil, err
			}
			out[key] = clean
		}
		return out, nil
	default:
		return value, nil
	}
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
	var forgotten forgottenVariables
	if proj.Where != nil && len(out) > 0 {
		forgotten = forgottenAtRunTime(ctx, out[0].src, proj, cols, proj.Where)
	}
	var result []row
	for _, p := range out {
		nr := make(row, len(cols))
		for i, c := range cols {
			nr[c] = p.vals[i]
		}
		if p.aggCtx == nil {
			copyCSVPlace(nr, p.src)
		}
		if proj.Where != nil {
			filterStart := time.Now()
			filterDBHitsBefore := int64(0)
			if ctx.dbHits != nil {
				filterDBHitsBefore = ctx.dbHits.Load()
			}
			// WITH ... WHERE may reference pre-projection variables too, so
			// evaluate the predicate against a row merged with the source. An
			// alias hides a variable of the same name.
			merged := cloneRow(p.src)
			maps.Copy(merged, nr)
			previousFilterState := ctx.profileFilterEvaluation
			ctx.profileFilterEvaluation = true
			previousResolver := ctx.aggResolver
			if p.aggCtx != nil {
				ctx.aggResolver = p.aggCtx.aggResolver
			}
			ctx.forgotten = forgotten
			v, err := evalExpr(merged, ctx, proj.Where)
			ctx.forgotten = nil
			ctx.profileFilterEvaluation, ctx.aggResolver = previousFilterState, previousResolver
			if err != nil {
				return nil, err
			}
			b, err := boolVal(v)
			if err != nil {
				return nil, err
			}
			if ctx.projectionStats != nil {
				ctx.projectionStats.HasFilter = true
				ctx.projectionStats.FilterInputRows++
				ctx.projectionStats.FilterTimeMicros += time.Since(filterStart).Microseconds()
				if ctx.dbHits != nil {
					ctx.projectionStats.FilterDBHits += ctx.dbHits.Load() - filterDBHitsBefore
				}
			}
			if !b {
				continue
			}
		}
		result = append(result, nr)
	}
	if ctx.projectionStats != nil && proj.Where != nil {
		ctx.projectionStats.FilterRows = int64(len(result))
	}
	if proj.watched != nil {
		if err := (watchClause{proj.watched.watch, proj.watched.after}).show(ctx, result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// projectRowsForNext projects a RETURN into the table consumed by the next
// Cypher 25 query part. Unlike WITH, NEXT exposes only returned columns.
func projectRowsForNext(ctx *EvalCtx, rows []row, proj Projection) ([]row, error) {
	cols, out, err := projectCore(ctx, rows, proj)
	if err != nil {
		return nil, err
	}
	result := make([]row, 0, len(out))
	for _, projected := range out {
		next := make(row, len(cols))
		for index, column := range cols {
			next[column] = projected.vals[index]
		}
		if projected.aggCtx == nil {
			copyCSVPlace(next, projected.src)
		}
		result = append(result, next)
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
		if name != "" && !existing[name] && !isUnnamed(name) {
			existing[name] = true
			bound = append(bound, name)
		}
	}
	for _, p := range pats {
		if p.Quantified != nil {
			if p.Prefix != nil {
				bound = matchBoundVars(bound, []Pattern{*p.Prefix})
			}
			bound = matchBoundVars(bound, []Pattern{p.Quantified.Pattern})
			add(p.PathVar)
			add(p.SubpathVar)
			continue
		}
		if p.Prefix != nil {
			bound = matchBoundVars(bound, []Pattern{*p.Prefix})
		}
		for _, el := range p.Elements {
			switch e := el.(type) {
			case NodeElem:
				add(e.Var)
			case RelElem:
				add(e.Var)
			}
		}
		add(p.PathVar)
		add(p.SubpathVar)
	}
	return bound
}

// projectionOutCols returns the column names a projection stage binds: its item
// names for an explicit list, or the incoming binding unchanged for *.
func projectionOutCols(proj Projection, in []string) []string {
	if proj.Star {
		if len(proj.Items) == 0 {
			return in
		}
		proj = withStarItems(proj, in)
	}
	cols := make([]string, 0, len(proj.Items))
	for _, it := range proj.Items {
		cols = append(cols, colName(it))
	}
	return cols
}

// starColumns returns the names in the order that * gives them.
func (p Projection) starColumns(names []string) []string {
	var columns, shown []string
	for _, name := range slices.Sorted(slices.Values(names)) {
		if !slices.Contains(p.shown, name) {
			columns = append(columns, name)
		}
	}
	for _, name := range p.shown {
		if slices.Contains(names, name) {
			shown = append(shown, name)
		}
	}
	return append(columns, shown...)
}

// withStarItems replaces the star of a projection such as *, a AS b with one
// item for each name that no other item has.
func withStarItems(projection Projection, names []string) Projection {
	written := make(map[string]bool, len(projection.Items))
	for _, item := range projection.Items {
		written[colName(item)] = true
	}
	items := make([]ReturnItem, 0, len(names)+len(projection.Items))
	for _, name := range projection.starColumns(names) {
		if !written[name] {
			items = append(items, ReturnItem{Expr: VarExpr{Name: name}, Alias: name})
		}
	}
	projection.Star = false
	projection.Items = append(items, projection.Items...)
	return projection
}

func projectionPlanIdentifiers(projection Projection, incoming []string) []string {
	var identifiers []string
	if projection.Star {
		identifiers = append(identifiers, incoming...)
	}
	for _, item := range projection.Items {
		name := item.Alias
		if name == "" {
			name = colName(item)
		}
		identifiers = appendUniqueColumn(identifiers, name)
	}
	return identifiers
}

func projectCore(ctx *EvalCtx, rows []row, proj Projection) ([]string, []projRow, error) {
	if proj.GroupBySet && !isCypher25Language(ctx) {
		return nil, nil, fmt.Errorf("cypher: GROUP BY is only available in Cypher 25")
	}
	if proj.Distinct && !proj.GroupBySet && !hasAggregate(proj) && len(proj.aggregatesOfSubclauses()) > 0 {
		proj.GroupBySet, proj.GroupByAll = true, true
	}
	// Determine columns.
	var cols []string
	if proj.Star {
		seen := map[string]bool{}
		for _, r := range rows {
			for k := range r {
				if !isUnnamed(k) {
					seen[k] = true
				}
			}
		}
		for k := range seen {
			cols = append(cols, k)
		}
		if len(cols) == 0 && ctx.boundCols != nil {
			// No rows to observe (e.g. an aggregate over empty input); use the known
			// binding schema so * still declares its columns.
			cols = append(cols, ctx.boundCols...)
		}
		cols = proj.starColumns(cols)
		if len(proj.Items) != 0 || proj.GroupBySet {
			proj = withStarItems(proj, cols)
			cols = cols[:0]
		}
	}
	if !proj.Star {
		for _, item := range proj.Items {
			cols = append(cols, colName(item))
		}
	}

	var out []projRow
	var err error
	if !proj.Star && (hasAggregate(proj) || proj.GroupBySet) {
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
			key := groupingKey(p.vals)
			if seen[key] {
				continue
			}
			seen[key] = true
			uniq = append(uniq, p)
		}
		out = uniq
	}
	if proj.watched != nil {
		if err := proj.watched.showProjected(ctx, proj.watched.projected, cols, out, !proj.Distinct); err != nil {
			return nil, nil, err
		}
	}

	// SKIP / LIMIT (may be parameters or literals).
	skip := 0
	if proj.Skip != nil {
		skip, err = numberOfRows(ctx, rows, skipBound(proj))
		if err != nil {
			return nil, nil, err
		}
	}
	limit := -1 // -1 = unbounded
	if proj.Limit != nil {
		limit, err = numberOfRows(ctx, rows, limitBound(proj))
		if err != nil {
			return nil, nil, err
		}
	}
	// A sorted LIMIT can retain only the best LIMIT+SKIP candidates while
	// preserving the full projected-row count for PROFILE accounting.
	topK := -1
	if proj.Order != nil && limit >= 0 && proj.watched == nil {
		if skip > len(out)-min(limit, len(out)) {
			topK = len(out)
		} else {
			topK = skip + limit
			if topK > len(out) {
				topK = len(out)
			}
		}
	}
	// ORDER BY.
	if proj.Order != nil {
		sortPropertyHitsBefore := int64(0)
		measureSortPropertyHits := ctx != nil && ctx.dbHits != nil && ctx.projectionStats != nil
		if measureSortPropertyHits {
			sortPropertyHitsBefore = ctx.dbHits.Load()
		}
		if err := sortProjected(ctx, out, proj, cols, topK); err != nil {
			return nil, nil, err
		}
		if measureSortPropertyHits {
			// ORDER BY expressions are materialized before Top/PartialTop. Keep
			// their reads separate from returned-column reads so the physical
			// projections can receive the correct PROFILE attribution.
			sortPropertyHits := ctx.dbHits.Load() - sortPropertyHitsBefore
			ctx.projectionStats.ProjectionPropertyDBHits += sortPropertyHits
			ctx.projectionStats.SortPropertyDBHits += sortPropertyHits
		}
		if proj.watched != nil {
			if err := proj.watched.showProjected(ctx, proj.watched.sorted, cols, out, false); err != nil {
				return nil, nil, err
			}
		}
	}
	if ctx.projectionStats != nil {
		ctx.projectionStats.ProjectionRows = int64(len(out))
		if topK >= 0 {
			ctx.projectionStats.OrderedTopRows = int64(min(topK, len(out)))
		}
	}

	if skip > 0 {
		if skip >= len(out) {
			out = nil
		} else {
			out = out[skip:]
		}
	}
	if ctx.projectionStats != nil {
		ctx.projectionStats.SkipRows = int64(len(out))
	}
	if limit >= 0 && limit < len(out) {
		out = out[:limit]
	}
	if ctx.projectionStats != nil {
		ctx.projectionStats.LimitRows = int64(len(out))
	}
	if proj.watched != nil {
		if err := proj.watched.showProjected(ctx, proj.watched.limited, cols, out, false); err != nil {
			return nil, nil, err
		}
	}
	ctx.keepProfiledPropertyRows(out)
	return cols, out, nil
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
		resetProfiledPropertyReadsForProjectionRow(ctx)
		reads := ctx.newProfiledPropertyRow()
		restoreRow := ctx.profilePropertyRow(reads)
		vals := make([]any, len(proj.Items))
		for i, item := range proj.Items {
			propertyHitsBefore := int64(0)
			measurePropertyHits := ctx != nil && ctx.dbHits != nil && ctx.profiledPropertyReads != nil && ctx.projectionStats != nil
			if measurePropertyHits {
				propertyHitsBefore = ctx.dbHits.Load()
			}
			v, err := evalStored(r, ctx, item.Expr)
			if err != nil {
				return nil, err
			}
			if measurePropertyHits {
				if propertyHits := ctx.dbHits.Load() - propertyHitsBefore; propertyHits > 0 {
					// Keep this separate from total execution DBHits: PROFILE assigns
					// the additional record lookup to Projection, not to its child
					// scan/seek or to a filter that may have populated the cache.
					ctx.projectionStats.ProjectionPropertyDBHits += propertyHits
				}
			}
			vals[i] = v
		}
		restoreRow()
		out = append(out, projRow{vals: vals, src: r, reads: reads})
	}
	return out, nil
}

func resetProfiledPropertyReadsForProjectionRow(ctx *EvalCtx) {
	if ctx != nil && ctx.profiledPropertyReadsPerRow {
		ctx.resetProfiledPropertyReads()
	}
}

// groupState accumulates one aggregate group's per-item state across the input rows that share its key.
type groupState struct {
	nonAgg map[int]any       // evaluated non-aggregate (grouping-key) values, by item index
	aggs   map[int]*aggAccum // aggregate accumulators; top-level single-aggregate items use the raw item index as key
	reads  map[profiledPropertyRead]struct{}
	src    row // representative source row so nested-agg / ORDER BY can resolve pre-projection variables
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
		if len(e.values) == 0 {
			e.percentile = acc.percentile
		}
		e.counted += acc.counted
		e.values = append(e.values, acc.values...)
	}
	for k, v := range fresh.nonAgg {
		if _, seen := gs.nonAgg[k]; !seen {
			gs.nonAgg[k] = v
		}
	}
	if gs.src == nil {
		gs.src = fresh.src
	}
}

// nestKey derives a unique accumulator key for (itemIdx, callIdx). Top-level
// single-aggregate items use the raw item index as their key, so nested keys are
// offset well clear of any realistic item count to avoid collisions.
func nestKey(item, call int) int { return 1_000_000 + item*1000 + call }

// sameCall compares the syntax trees. Their rendering is not enough: '1' and 1
// look the same, and so do all pattern comprehensions and subqueries.
func sameCall(a, b CallExpr) bool { return reflect.DeepEqual(a, b) }

// collectAggregates returns all aggregate CallExpr nodes in e, in order.
func collectAggregates(e Expr) []*CallExpr {
	var out []*CallExpr
	walk(e, func(ee Expr) bool {
		if call, ok := ee.(CallExpr); ok && isAggregateFunction(call.Name) {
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
	return ok && isAggregateFunction(call.Name)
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
	case MapCompExpr:
		walk(v.In, fn)
		walk(v.Where, fn)
		walk(v.Key, fn)
		walk(v.Value, fn)
	case CaseExpr:
		walk(v.Operand, fn)
		for _, w := range v.Whens {
			walk(w.When, fn)
			for _, comparison := range w.Comparisons {
				walk(comparison.Value, fn)
			}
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
	case TypePredicate:
		walk(v.Value, fn)
	case LabeledExpr:
		walk(v.Value, fn)
	case ReduceExpr:
		walk(v.Init, fn)
		walk(v.List, fn)
		walk(v.Body, fn)
	case AllReduceExpr:
		walk(v.Init, fn)
		walk(v.List, fn)
		walk(v.Step, fn)
		walk(v.Predicate, fn)
	case PredCallExpr:
		walk(v.List, fn)
		walk(v.Where, fn)
	}
}

// aggAccum accumulates values for one aggregate expression across a group.
type aggAccum struct {
	rows       int
	counted    int // values of a count() that it does not have to keep
	values     []any
	percentile any // of a percentile function, from the row of the first value
}

// add folds the row r into the accumulator.
func (acc *aggAccum) add(ctx *EvalCtx, call *CallExpr, r row) error {
	acc.rows++
	if call.Star || len(call.Args) == 0 {
		return nil
	}
	if _, custom := lookupUserAggregateFunction(call.Name); custom {
		args, err := evalAggregateArguments(ctx, r, call.Args)
		if err != nil {
			return err
		}
		acc.values = append(acc.values, args)
		ctx.memory.keep(args)
		return nil
	}
	value, err := evalStored(r, ctx, call.Args[0])
	if err != nil || value == nil {
		return err
	}
	if call.Name == "count" && !call.Distinct {
		acc.counted++
		return nil
	}
	if len(acc.values) == 0 && isPercentileFunction(call.Name) {
		if acc.percentile, err = evalExpr(r, ctx, call.Args[1]); err != nil {
			return err
		}
	}
	acc.values = append(acc.values, value)
	ctx.memory.keep(value)
	return ctx.memory.err()
}

// computeAggregate reduces an accumulator for an aggregate call.
func computeAggregate(ctx *EvalCtx, call *CallExpr, acc *aggAccum) (any, error) {
	if aggregate, exists := lookupUserAggregateFunction(call.Name); exists {
		state := aggregate.initial()
		for _, value := range acc.values {
			args, ok := value.([]any)
			if !ok {
				return nil, fmt.Errorf("cypher: invalid input accumulator for user aggregate %s()", call.Name)
			}
			arguments := make([]any, len(args))
			boosted := userFunctionBoosted(ctx, call.Name)
			for index, argument := range args {
				sanitized, err := sanitizeLegacyUserFunctionValue(ctx, argument, boosted)
				if err != nil {
					return nil, err
				}
				arguments[index] = sanitized
			}
			var err error
			state, err = aggregate.step(state, arguments)
			if err != nil {
				return nil, err
			}
		}
		return aggregate.result(state)
	}
	if call.Star && call.Name == "count" {
		return int64(acc.rows), nil
	}
	// count(DISTINCT x): dedup values.
	if call.Distinct {
		seen := map[string]bool{}
		var vals []any
		for _, v := range acc.values {
			k := groupingKey([]any{v})
			if seen[k] {
				continue
			}
			seen[k] = true
			vals = append(vals, v)
		}
		acc.values = vals
	}
	return aggregateValues(call, acc)
}

func aggregateValues(call *CallExpr, acc *aggAccum) (any, error) {
	switch call.Name {
	case "count":
		return int64(acc.counted + len(acc.values)), nil
	case "collect", "collectlist", "collect_list":
		out := make([]any, len(acc.values))
		copy(out, acc.values)
		return out, nil
	case "sum":
		if duration, _, isDuration, err := aggregateDurationValues(call.Name, acc.values); err != nil {
			return nil, err
		} else if isDuration {
			return duration, nil
		}
		nums, allIntegers, err := expandNumericTyped(call.Name, acc.values)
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
		if duration, count, isDuration, err := aggregateDurationValues(call.Name, acc.values); err != nil {
			return nil, err
		} else if isDuration {
			if count == 0 {
				return nil, nil
			}
			scaled, _, err := durationScale(duration, int64(count), true)
			average, ok := scaled.(DurationValue)
			if err != nil || !ok {
				return scaled, err
			}
			if average.Seconds > 0 { // Neo4j leaves negative seconds as they are
				average.Days += average.Seconds / secondsPerDay
				average.Seconds %= secondsPerDay
			}
			return average, nil
		}
		nums, err := expandNumeric(call.Name, acc.values)
		if err != nil {
			return nil, err
		}
		if len(nums) == 0 {
			return nil, nil
		}
		return meanOf(nums), nil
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
	case "stdev", "stdevp", "stdev_samp", "stdev_pop", "stddev_samp", "stddev_pop":
		nums, err := expandNumeric(call.Name, acc.values)
		if err != nil {
			return nil, err
		}
		if len(nums) == 0 {
			return nil, nil
		}
		if len(nums) == 1 {
			return 0.0, nil // also for an infinite number
		}
		sumSq := squaredDifferences(nums)
		// stdev = sample (n-1), stdevp = population (n).
		denom := len(nums)
		if call.Name == "stdev" || call.Name == "stdev_samp" || call.Name == "stddev_samp" {
			denom = max(denom-1, 1)
		}
		return math.Sqrt(sumSq / float64(denom)), nil
	case "percentilecont", "percentile_cont", "percentiledisc", "percentile_disc":
		if _, err := expandNumeric(call.Name, acc.values); err != nil || len(acc.values) == 0 {
			return nil, err
		}
		return percentile(call, acc.values, acc.percentile)
	}
	return nil, fmt.Errorf("cypher: unknown aggregate %q()", call.Name)
}

// aggregateDurationValues recognizes homogeneous DURATION aggregate input,
// sums each duration with Cypher's temporal arithmetic, and reports its count
// for avg(). A non-duration first value leaves numeric handling to the caller;
// mixing numeric values and durations is rejected.
func aggregateDurationValues(function string, values []any) (DurationValue, int, bool, error) {
	var total DurationValue
	count, foundDuration := 0, false
	for _, value := range values {
		if value == nil {
			continue
		}
		duration, ok := value.(DurationValue)
		if !ok {
			if foundDuration {
				return DurationValue{}, count, true, notSummable(function, value, true)
			}
			return DurationValue{}, 0, false, nil
		}
		foundDuration = true
		if count == 0 {
			total = duration
		} else {
			var err error
			if total, err = addDurations(total, duration, false); err != nil {
				return DurationValue{}, count, true, err
			}
		}
		count++
	}
	return total, count, foundDuration, nil
}

// meanOf returns the mean of the numbers. It updates the mean with each number,
// as Neo4j does, so the results have the same digits and the sum of large
// numbers does not overflow.
func meanOf(numbers []float64) float64 {
	var mean float64
	for i, number := range numbers {
		count := float64(i + 1)
		difference := number - mean
		switch {
		case math.IsInf(mean, 0):
			mean += number
		case math.IsInf(difference, 0) && !math.IsInf(number, 0):
			mean += number/count - mean/count
		default:
			mean += float64(difference / count)
		}
	}
	return mean
}

// squaredDifferences returns the sum of the squared differences from the mean.
func squaredDifferences(numbers []float64) float64 {
	var mean, squares float64
	for i, number := range numbers {
		difference := number - mean
		mean += float64(difference / float64(i+1))
		squares += float64(difference * (number - mean))
	}
	return squares
}

// expandNumeric converts the values of an aggregate to float64.
func expandNumeric(function string, values []any) ([]float64, error) {
	nums, _, err := expandNumericTyped(function, values)
	return nums, err
}

func expandNumericTyped(function string, values []any) ([]float64, bool, error) {
	var out []float64
	allIntegers := true
	for _, v := range values {
		if integer, ok := v.(int64); ok {
			out = append(out, float64(integer))
			continue
		}
		f, ok := v.(float64)
		if !ok {
			return nil, false, notSummable(function, v, false)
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
func sortProjected(ctx *EvalCtx, out []projRow, proj Projection, cols []string, topK int) error {
	order := proj.Order
	sortStarted := time.Now()
	// Pair each row with its precomputed sort keys so indices stay aligned
	// during the sort.
	type sortable struct {
		p       projRow
		keys    []any
		ordinal int
	}
	var forgotten forgottenVariables
	if len(out) > 0 {
		forgotten = forgottenAtRunTime(ctx, out[0].src, proj, cols, order.expressions()...)
	}
	rows := make([]sortable, len(out))
	for i, p := range out {
		effCtx := ctx
		if p.aggCtx != nil {
			effCtx = p.aggCtx
		}
		if p.reads == nil {
			p.reads = ctx.newProfiledPropertyRow()
		}
		restoreRow := ctx.profilePropertyRow(p.reads)
		keys := make([]any, len(order.Items))
		for j, oi := range order.Items {
			effCtx.forgotten = forgotten
			v, err := evalOrderKey(effCtx, p.src, oi.Expr, proj.Items, cols, p.vals)
			effCtx.forgotten = nil
			if err != nil {
				return err
			}
			keys[j] = v
		}
		restoreRow()
		rows[i] = sortable{p: p, keys: keys, ordinal: i}
	}
	// A selective ordered index can feed rows directly into projection. Verify
	// that guarantee (rather than trusting a plan annotation) and avoid an
	// O(n log n) sort when the input is already in the requested order.
	alreadyOrdered := true
	for i := 1; i < len(rows) && alreadyOrdered; i++ {
		for key, item := range order.Items {
			comparison, err := compareTotal(rows[i-1].keys[key], rows[i].keys[key])
			if err != nil {
				return err
			}
			if (item.Desc && comparison < 0) || (!item.Desc && comparison > 0) {
				alreadyOrdered = false
				break
			}
			if comparison != 0 {
				break
			}
		}
	}
	if alreadyOrdered {
		return nil
	}
	var sortErr error
	comesBefore := func(a, b sortable) bool {
		if sortErr != nil {
			return false
		}
		for j := range order.Items {
			cmp, err := compareTotal(a.keys[j], b.keys[j])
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
		return a.ordinal < b.ordinal
	}
	partialPrefix := len(order.Items)
	for index := 1; index < len(rows) && partialPrefix > 0; index++ {
		for key := 0; key < partialPrefix; key++ {
			comparison, err := compareTotal(rows[index-1].keys[key], rows[index].keys[key])
			if err != nil {
				return err
			}
			if comparison == 0 {
				continue
			}
			inversion := !order.Items[key].Desc && comparison > 0 || order.Items[key].Desc && comparison < 0
			if inversion && key < partialPrefix {
				partialPrefix = key
			}
			break
		}
	}
	if topK > 0 && topK < len(rows) {
		heap := append([]sortable(nil), rows[:topK]...)
		var siftDown func(int, int)
		siftDown = func(root, size int) {
			for {
				worst := root
				left := root*2 + 1
				right := left + 1
				if left < size && comesBefore(heap[worst], heap[left]) {
					worst = left
				}
				if right < size && comesBefore(heap[worst], heap[right]) {
					worst = right
				}
				if worst == root || sortErr != nil {
					return
				}
				heap[root], heap[worst] = heap[worst], heap[root]
				root = worst
			}
		}
		for root := topK/2 - 1; root >= 0; root-- {
			siftDown(root, topK)
		}
		for _, candidate := range rows[topK:] {
			if comesBefore(candidate, heap[0]) {
				heap[0] = candidate
				siftDown(0, topK)
			}
		}
		if sortErr == nil {
			sort.SliceStable(heap, func(a, b int) bool { return comesBefore(heap[a], heap[b]) })
		}
		if sortErr == nil {
			selected := make(map[int]bool, topK)
			for i := range heap {
				selected[heap[i].ordinal] = true
				rows[i] = heap[i]
			}
			position := topK
			for _, candidate := range rows {
				if !selected[candidate.ordinal] {
					rows[position] = candidate
					position++
				}
			}
		}
	} else if partialPrefix > 0 && partialPrefix < len(order.Items) {
		// If the input is already ordered by a leading key prefix, equal-prefix
		// rows are contiguous. Sort only within those groups; this is equivalent
		// to a full lexicographic sort while doing less work for selective groups.
		for start := 0; start < len(rows); {
			end := start + 1
			for end < len(rows) {
				equal := true
				for key := 0; key < partialPrefix; key++ {
					comparison, err := compareTotal(rows[start].keys[key], rows[end].keys[key])
					if err != nil {
						return err
					}
					if comparison != 0 {
						equal = false
						break
					}
				}
				if !equal {
					break
				}
				end++
			}
			sort.SliceStable(rows[start:end], func(a, b int) bool { return comesBefore(rows[start+a], rows[start+b]) })
			start = end
		}
	} else {
		sort.SliceStable(rows, func(a, b int) bool { return comesBefore(rows[a], rows[b]) })
	}
	if sortErr != nil {
		return sortErr
	}
	if ctx.sortTimeMicros != nil {
		ctx.sortTimeMicros.Add(time.Since(sortStarted).Microseconds())
	}
	for i := range rows {
		out[i] = rows[i].p
	}
	return nil
}

// evalOrderKey evaluates an ORDER BY expression, preferring a projected
// column value when the expression is a bare variable naming one.
func evalOrderKey(ctx *EvalCtx, src row, e Expr, items []ReturnItem, cols []string, vals []any) (any, error) {
	// ORDER BY may reference either source variables or projected aliases.
	// Merge them into a single row so arbitrary expressions resolve both.
	m := cloneRow(src)
	for i, c := range cols {
		// Projected aliases shadow any source variable of the same name.
		m[c] = vals[i]
	}
	// If the ORDER BY expression is exactly a projected expression, use the
	// already-computed projected value (e.g. ORDER BY n.name matching RETURN
	// n.name in a grouped query), even when an alias hides one of its variables.
	for i, item := range items {
		if _, variable := e.(VarExpr); !variable && reflect.DeepEqual(item.Expr, e) {
			return vals[i], nil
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
