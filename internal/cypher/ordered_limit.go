package cypher

import (
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

const orderedLimitGroupTrackerParam = "__gql.orderedLimitGroupTracker"

const (
	neo4jPipelinedPartialTopPrefetch = 10
	neo4jPipelinedBatchSize          = 128
)

// neo4jPipelinedPartialTopDemand captures the bounded source prefix measured
// for direct, unique-key PartialTop probes. Neo4j's PIPELINED runtime is
// push-based and morsel-buffered, so this is not a general per-row pull model;
// grouped keys and fused expansions require their own physical-pipeline model.
func neo4jPipelinedPartialTopDemand(orderedWindow int) (int, bool) {
	if orderedWindow < 0 {
		return 0, false
	}
	if orderedWindow < neo4jPipelinedPartialTopPrefetch {
		return neo4jPipelinedPartialTopPrefetch, true
	}
	maxInt := int(^uint(0) >> 1)
	if orderedWindow >= maxInt-neo4jPipelinedPartialTopPrefetch {
		return 0, false
	}
	demand := orderedWindow + neo4jPipelinedPartialTopPrefetch
	if demand < neo4jPipelinedPartialTopPrefetch {
		demand = neo4jPipelinedPartialTopPrefetch
	}
	// Neo4j 2026.09 reports a PIPELINED batch size of 128. Direct range-seek
	// differentials show PartialTop pulling at most one batch plus its 10-row
	// prefetch when the requested window is within that bound, but still one
	// boundary row when the window itself is larger. This caps over-read without
	// changing the logical LIMIT. Fused expansion demand is not modeled here.
	batchDemand := neo4jPipelinedBatchSize + neo4jPipelinedPartialTopPrefetch
	if demand > batchDemand {
		demand = batchDemand
	}
	minimumBoundaryDemand := orderedWindow + 1
	if demand < minimumBoundaryDemand {
		demand = minimumBoundaryDemand
	}
	return demand, true
}

// orderedLimitGroupTracker captures complete terminal expansion groups during
// a disposable probe pass. The ordered LIMIT path uses it to distinguish a
// limit reached between source rows from one reached inside a source row's
// fan-out group.
type orderedLimitGroupTracker struct {
	groups []int64
}

func (tracker *orderedLimitGroupTracker) record(rows int64) {
	if tracker != nil {
		tracker.groups = append(tracker.groups, rows)
	}
}

func (tracker *orderedLimitGroupTracker) reachesBoundary(limit int64) bool {
	if tracker == nil || limit <= 0 {
		return false
	}
	var total int64
	for _, groupRows := range tracker.groups {
		if groupRows < 0 || groupRows > maxInt64()-total {
			return false
		}
		total += groupRows
	}
	if total <= limit {
		return false
	}
	var rows int64
	for _, groupRows := range tracker.groups {
		rows += groupRows
		if rows == limit {
			return true
		}
		if rows > limit {
			return false
		}
	}
	return false
}

// executeAdaptiveOrderedLimit reruns only a deterministic, read-only prefix of
// a query while widening the ordered range seek. This lets downstream MATCH
// clauses stop after they have supplied the WITH ... LIMIT window, instead of
// eagerly expanding every source row. The final prefix pass is the only one
// whose PROFILE measurements are retained.
func executeAdaptiveOrderedLimit(g *graph.Graph, q *Query, p Params, input []row) (*Result, bool, error) {
	if g == nil || q == nil || q.Union != nil || q.UnionLeft != nil || q.NextQuery != nil ||
		len(input) != 1 || len(input[0]) != 0 {
		return nil, false, nil
	}
	matchIndex, withIndex, _, limit, ok := adaptiveOrderedLimitPrefix(g, q, p)
	if !ok {
		return nil, false, nil
	}
	order := q.Clauses[matchIndex].(MatchClause).RangeIndexOrder
	partialTopOrder := order != nil && (len(order.NodeIDOrder) != 0 || order.PartialTop)
	if partialTopOrder {
		return executeAdaptivePartialTopOrderedLimit(g, q, p, input, matchIndex, withIndex, limit)
	}
	slottedRuntime := effectiveQueryRuntime(q) == "slotted"
	maxCandidates := g.NodeCount()
	if maxCandidates < 1 {
		maxCandidates = 1
	}
	candidateCap := 1
	for {
		collector := &subqueryProfileCollector{}
		prefixClauses := append([]Clause(nil), q.Clauses[:withIndex+1]...)
		match := prefixClauses[matchIndex].(MatchClause)
		orderCopy := *match.RangeIndexOrder
		orderCopy.EarlyStopAfter = candidateCap
		orderCopy.ProbeBeyondEarlyStop = slottedRuntime
		match.RangeIndexOrder = &orderCopy
		prefixClauses[matchIndex] = match
		lastMatchIndex := withIndex - 1
		lastMatch := prefixClauses[lastMatchIndex].(MatchClause)
		projection := q.Clauses[withIndex].(WithClause).Projection
		readAhead := limit
		if projection.Skip != nil {
			skip, err := evalBound(NewEvalCtx(g, p), nil, projection.Skip)
			if err != nil || skip < 0 || skip >= int(^uint(0)>>1)-limit {
				return nil, false, nil
			}
			readAhead += skip
		}
		if readAhead >= int(^uint(0)>>1) {
			return nil, false, nil
		}
		if partialTopOrder {
			// A partial top must see complete groups of the range-index order key
			// before it can select the node-ID tie-breakers. Cap source candidates
			// below, but do not truncate a relationship group's output at LIMIT+1.
			lastMatch.OrderedOutputLimit = 0
			lastMatch.OrderedOutputLimitReadAhead = 0
			lastMatch.OrderedOutputLimitProbeGroup = false
		} else if slottedRuntime {
			// SLOTTED stops the terminal MATCH at the logical output boundary.
			// Its post-cap iterator pull is measured separately, rather than
			// materializing LIMIT+1 as an extra relationship row.
			lastMatch.OrderedOutputLimit = readAhead
			lastMatch.OrderedOutputLimitReadAhead = 0
			lastMatch.OrderedOutputLimitProbeGroup = false
			lastMatch.OrderedOutputLimitProbeReadAhead = true
		} else {
			lastMatch.OrderedOutputLimit = readAhead + 1
			lastMatch.OrderedOutputLimitReadAhead = 1
			lastMatch.OrderedOutputLimitProbeGroup = orderedLimitTerminalMatchGroupProbeSupported(lastMatch)
			lastMatch.OrderedOutputLimitProbeReadAhead = false
		}
		prefixClauses[lastMatchIndex] = lastMatch

		prefixParams := make(Params, len(p)+1)
		for key, value := range p {
			prefixParams[key] = value
		}
		prefixParams[profileSubqueryCollectorParam] = collector
		var groupTracker *orderedLimitGroupTracker
		if lastMatch.OrderedOutputLimitProbeGroup {
			groupTracker = &orderedLimitGroupTracker{}
			prefixParams[orderedLimitGroupTrackerParam] = groupTracker
		}
		if profiled, _ := p[profileMeasurementsParam].(bool); profiled {
			prefixParams[profileDBHitsParam] = &atomic.Int64{}
			prefixParams[profiledPropertyReadsParam] = &profiledPropertyReadTracker{seen: make(map[profiledPropertyRead]struct{})}
		}

		rows, _, err := runClauses(g, prefixClauses, prefixParams, input)
		if err != nil {
			return nil, false, err
		}
		measurements := collector.snapshot()
		if len(rows) >= limit && lastMatch.OrderedOutputLimitProbeGroup {
			outputLimit := readAhead + 1
			readAheadRows := 1
			if groupTracker.reachesBoundary(int64(readAhead)) {
				outputLimit = readAhead
				readAheadRows = 0
			}
			finalClauses := append([]Clause(nil), prefixClauses...)
			finalMatch := finalClauses[lastMatchIndex].(MatchClause)
			finalMatch.OrderedOutputLimit = outputLimit
			finalMatch.OrderedOutputLimitReadAhead = readAheadRows
			finalMatch.OrderedOutputLimitProbeGroup = false
			finalClauses[lastMatchIndex] = finalMatch
			finalCollector := &subqueryProfileCollector{}
			finalParams := make(Params, len(prefixParams))
			for key, value := range prefixParams {
				finalParams[key] = value
			}
			finalParams[profileSubqueryCollectorParam] = finalCollector
			delete(finalParams, orderedLimitGroupTrackerParam)
			finalRows, _, finalErr := runClauses(g, finalClauses, finalParams, input)
			if finalErr != nil {
				return nil, true, finalErr
			}
			if len(finalRows) >= limit {
				rows = finalRows
				collector = finalCollector
				prefixClauses = finalClauses
			}
			measurements = collector.snapshot()
		}
		if len(rows) >= limit && partialTopOrder {
			if completeCap, groupMeasured := orderedRangeValueGroupCandidateCap(g, q.Clauses[matchIndex].(MatchClause), p, candidateCap); groupMeasured && completeCap > candidateCap {
				candidateCap = completeCap
				continue
			}
		}
		if len(rows) >= limit && lastMatchIndex > 0 {
			if consumed, measured := orderedLimitUpstreamCandidateCap(measurements, lastMatchIndex); measured {
				if previousMatch, ok := prefixClauses[lastMatchIndex-1].(MatchClause); ok && previousMatch.OrderedOutputLimit == 0 {
					boundedClauses := append([]Clause(nil), prefixClauses...)
					previousMatch.OrderedOutputLimit = consumed
					boundedClauses[lastMatchIndex-1] = previousMatch
					terminalMatch, terminalMatchOK := prefixClauses[lastMatchIndex].(MatchClause)
					if matchIndex+2 == lastMatchIndex && terminalMatchOK &&
						(terminalMatch.OrderedOutputLimitReadAhead > 0 || terminalMatch.OrderedOutputLimitProbeReadAhead) {
						if sourceMatch, ok := boundedClauses[matchIndex].(MatchClause); ok && sourceMatch.RangeIndexOrder != nil {
							orderCopy := *sourceMatch.RangeIndexOrder
							if orderCopy.EarlyStopAfter == 0 || consumed < orderCopy.EarlyStopAfter {
								orderCopy.EarlyStopAfter = consumed
							}
							orderCopy.ProbeBeyondEarlyStop = slottedRuntime
							sourceMatch.RangeIndexOrder = &orderCopy
							boundedClauses[matchIndex] = sourceMatch
						}
					}
					boundedCollector := &subqueryProfileCollector{}
					boundedParams := make(Params, len(prefixParams))
					for key, value := range prefixParams {
						boundedParams[key] = value
					}
					boundedParams[profileSubqueryCollectorParam] = boundedCollector
					if profiled, _ := p[profileMeasurementsParam].(bool); profiled {
						boundedParams[profileDBHitsParam] = &atomic.Int64{}
						boundedParams[profiledPropertyReadsParam] = &profiledPropertyReadTracker{seen: make(map[profiledPropertyRead]struct{})}
					}
					boundedRows, _, boundedErr := runClauses(g, boundedClauses, boundedParams, input)
					if boundedErr != nil {
						return nil, true, boundedErr
					}
					if len(boundedRows) >= limit {
						rows = boundedRows
						collector = boundedCollector
					}
				}
			}
			measurements = collector.snapshot()
		}
		if len(rows) >= limit || candidateCap >= maxCandidates {
			if outer, ok := p[profileSubqueryCollectorParam].(*subqueryProfileCollector); ok {
				outer.add(measurements)
			}
			suffix := *q
			suffix.Clauses = q.Clauses[withIndex+1:]
			result, err := execOnFrom(g, &suffix, p, rows)
			if err != nil {
				return nil, true, err
			}
			result.OperatorMeasurements = append(measurements, result.OperatorMeasurements...)
			return result, true, nil
		}
		if candidateCap >= maxCandidates {
			break
		}
		if candidateCap > maxCandidates/2 {
			candidateCap = maxCandidates
		} else {
			candidateCap *= 2
		}
	}
	return nil, false, nil
}

type adaptivePartialTopPass struct {
	rows         []row
	measurements []OperatorMeasurement
	clauses      []Clause
}

// executeAdaptivePartialTopOrderedLimit consumes a complete range-key group
// at a time until PartialTop has enough candidates, then pulls only the first
// row from the next group. This is the pull-based Slotted behavior: it avoids
// skipping candidate groups with geometric caps and avoids draining the whole
// next group merely to establish the ordering boundary.
func executeAdaptivePartialTopOrderedLimit(g *graph.Graph, q *Query, p Params, input []row, matchIndex, withIndex, limit int) (*Result, bool, error) {
	orderClause, ok := q.Clauses[matchIndex].(MatchClause)
	if !ok || orderClause.RangeIndexOrder == nil ||
		len(orderClause.RangeIndexOrder.NodeIDOrder) == 0 && !orderClause.RangeIndexOrder.PartialTop {
		return nil, false, nil
	}
	maxCandidates := g.NodeCount()
	if maxCandidates < 1 {
		maxCandidates = 1
	}
	lastMatchIndex := withIndex - 1
	if lastMatchIndex <= matchIndex {
		return nil, false, nil
	}
	runPass := func(candidateCap, outputLimit, upstreamLimitIndex, upstreamLimit int, probeOutputCandidate bool) (*adaptivePartialTopPass, error) {
		clauses := append([]Clause(nil), q.Clauses[:withIndex+1]...)
		sourceMatch, isMatch := clauses[matchIndex].(MatchClause)
		if !isMatch || sourceMatch.RangeIndexOrder == nil {
			return nil, nil
		}
		ordered := *sourceMatch.RangeIndexOrder
		ordered.EarlyStopAfter = candidateCap
		runtime := effectiveQueryRuntime(q)
		// PartialTop's source cap already includes its ordered-boundary read-ahead.
		// Do not charge a second cursor probe beyond that cap.
		ordered.ProbeBeyondEarlyStop = false
		sourceMatch.RangeIndexOrder = &ordered
		clauses[matchIndex] = sourceMatch
		terminalMatch, isMatch := clauses[lastMatchIndex].(MatchClause)
		if !isMatch {
			return nil, nil
		}
		terminalMatch.OrderedOutputLimit = outputLimit
		terminalMatch.OrderedOutputLimitReadAhead = 0
		terminalMatch.OrderedOutputLimitProbeGroup = false
		terminalMatch.OrderedOutputLimitProbeReadAhead = runtime == "slotted" &&
			orderedLimitTerminalMatchGroupProbeSupported(terminalMatch)
		clauses[lastMatchIndex] = terminalMatch
		if upstreamLimitIndex >= 0 && upstreamLimit > 0 {
			upstreamMatch, isMatch := clauses[upstreamLimitIndex].(MatchClause)
			if !isMatch {
				return nil, nil
			}
			upstreamMatch.OrderedOutputLimit = upstreamLimit
			upstreamMatch.OrderedOutputLimitReadAhead = 0
			upstreamMatch.OrderedOutputLimitProbeGroup = false
			upstreamMatch.OrderedOutputLimitProbeReadAhead = probeOutputCandidate
			clauses[upstreamLimitIndex] = upstreamMatch
		}
		collector := &subqueryProfileCollector{}
		passParams := make(Params, len(p)+1)
		for key, value := range p {
			passParams[key] = value
		}
		passParams[profileSubqueryCollectorParam] = collector
		if profiled, _ := p[profileMeasurementsParam].(bool); profiled {
			passParams[profileDBHitsParam] = &atomic.Int64{}
			passParams[profiledPropertyReadsParam] = &profiledPropertyReadTracker{seen: make(map[profiledPropertyRead]struct{})}
		}
		rows, _, err := runClauses(g, clauses, passParams, input)
		if err != nil {
			return nil, err
		}
		return &adaptivePartialTopPass{rows: rows, measurements: collector.snapshot(), clauses: clauses}, nil
	}
	projectionRows := func(pass *adaptivePartialTopPass) int64 {
		if pass == nil || withIndex < 0 || withIndex >= len(pass.measurements) {
			return 0
		}
		return pass.measurements[withIndex].ProjectionRows
	}

	// Exponential discovery followed by binary refinement finds the smallest
	// source prefix that fills LIMIT without O(n) reruns on a large index.
	low, high := 0, 1
	pass, err := runPass(high, 0, -1, 0, false)
	if err != nil {
		return nil, true, err
	}
	if pass == nil {
		return nil, false, nil
	}
	for projectionRows(pass) < int64(limit) && high < maxCandidates {
		low = high
		if high > maxCandidates/2 {
			high = maxCandidates
		} else {
			high *= 2
		}
		pass, err = runPass(high, 0, -1, 0, false)
		if err != nil {
			return nil, true, err
		}
	}
	if projectionRows(pass) < int64(limit) {
		return nil, false, nil
	}
	for high-low > 1 {
		middle := low + (high-low)/2
		candidatePass, runErr := runPass(middle, 0, -1, 0, false)
		if runErr != nil {
			return nil, true, runErr
		}
		if projectionRows(candidatePass) >= int64(limit) {
			high, pass = middle, candidatePass
		} else {
			low = middle
		}
	}
	candidateCap := high
	completeCap, measurable := orderedRangeValueGroupCandidateCap(g, orderClause, p, candidateCap)
	if !measurable {
		return nil, false, nil
	}
	if completeCap > candidateCap {
		candidateCap = completeCap
		pass, err = runPass(candidateCap, 0, -1, 0, false)
		if err != nil {
			return nil, true, err
		}
	}
	if projectionRows(pass) < int64(limit) {
		return nil, false, nil
	}
	targetRows := projectionRows(pass) + 1
	lookaheadPass := pass
	lookaheadCap := candidateCap
	lookaheadFound := false
	initialLookahead, runErr := runPass(lookaheadCap, int(targetRows), -1, 0, false)
	if runErr != nil {
		return nil, true, runErr
	}
	if projectionRows(initialLookahead) >= targetRows {
		lookaheadPass, lookaheadFound = initialLookahead, true
	} else if lookaheadCap < maxCandidates {
		low, high = lookaheadCap, lookaheadCap+1
		for {
			candidatePass, runErr := runPass(high, int(targetRows), -1, 0, false)
			if runErr != nil {
				return nil, true, runErr
			}
			if projectionRows(candidatePass) >= targetRows {
				lookaheadPass, lookaheadCap, lookaheadFound = candidatePass, high, true
				break
			}
			low = high
			if high >= maxCandidates {
				lookaheadPass, lookaheadCap = candidatePass, high
				break
			}
			step := high - candidateCap
			if step > maxCandidates/2 {
				high = maxCandidates
			} else {
				high = min(maxCandidates, candidateCap+step*2)
			}
		}
		if lookaheadFound && lookaheadCap > candidateCap {
			for high-low > 1 {
				middle := low + (high-low)/2
				candidatePass, runErr := runPass(middle, int(targetRows), -1, 0, false)
				if runErr != nil {
					return nil, true, runErr
				}
				if projectionRows(candidatePass) >= targetRows {
					high, lookaheadPass, lookaheadCap = middle, candidatePass, middle
				} else {
					low = middle
				}
			}
		}
	}
	pass = lookaheadPass
	candidateCap = lookaheadCap

	if consumed, measured := orderedLimitUpstreamCandidateCap(pass.measurements, lastMatchIndex); measured {
		if previousMatch, isMatch := pass.clauses[lastMatchIndex-1].(MatchClause); isMatch && previousMatch.OrderedOutputLimit == 0 {
			boundedPass, runErr := runPass(candidateCap, int(targetRows), lastMatchIndex-1, consumed, true)
			if runErr != nil {
				return nil, true, runErr
			}
			if boundedPass != nil && len(boundedPass.rows) >= limit {
				pass = boundedPass
			}
		}
	}
	if len(pass.rows) < limit {
		return nil, false, nil
	}
	if outer, ok := p[profileSubqueryCollectorParam].(*subqueryProfileCollector); ok {
		outer.add(pass.measurements)
	}
	suffix := *q
	suffix.Clauses = q.Clauses[withIndex+1:]
	result, err := execOnFrom(g, &suffix, p, pass.rows)
	if err != nil {
		return nil, true, err
	}
	result.OperatorMeasurements = append(pass.measurements, result.OperatorMeasurements...)
	return result, true, nil
}

// orderedRangeValueGroupCandidateCap extends a source seek cap through every
// candidate sharing the final range-index value. PartialTop can choose its
// node-ID tie-breakers only after seeing the complete primary-key group.
// Unsupported pattern/index shapes return false so callers keep the ordinary
// conservative ordered-limit path.
func orderedRangeValueGroupCandidateCap(g *graph.Graph, clause MatchClause, params Params, candidateCap int) (int, bool) {
	if candidateCap < 1 {
		return candidateCap, false
	}
	ids, property, ok := orderedRangeValueGroupCandidates(g, clause, params)
	if !ok {
		return candidateCap, false
	}
	if candidateCap >= len(ids) {
		return len(ids), true
	}
	last := g.Node(ids[candidateCap-1])
	if last == nil {
		return candidateCap, false
	}
	lastValue := last.Props[property]
	for candidateCap < len(ids) {
		next := g.Node(ids[candidateCap])
		if next == nil {
			return candidateCap, false
		}
		comparison, comparable := graph.CompareIndexValues(lastValue, next.Props[property])
		if !comparable || comparison != 0 {
			break
		}
		candidateCap++
	}
	return candidateCap, true
}

func orderedRangeValueGroupCandidates(g *graph.Graph, clause MatchClause, params Params) ([]uint64, string, bool) {
	if g == nil || clause.RangeIndexOrder == nil ||
		len(clause.RangeIndexOrder.NodeIDOrder) == 0 && !clause.RangeIndexOrder.PartialTop ||
		len(clause.Patterns) != 1 || len(clause.RangeIndexOrder.Properties) > 1 {
		return nil, "", false
	}
	pattern := clause.Patterns[0]
	if len(pattern.Elements) != 1 || pattern.Where != nil || pattern.PathVar != "" || pattern.Quantified != nil {
		return nil, "", false
	}
	node, ok := pattern.Elements[0].(NodeElem)
	if !ok || node.Var != clause.RangeIndexOrder.Variable || len(node.Labels) != 1 || len(node.DynamicLabels) != 0 ||
		node.LabelExpr != nil || len(node.Props) != 0 {
		return nil, "", false
	}
	predicate, found := clause.RangeIndexPredicates[node.Var][clause.RangeIndexOrder.Property]
	if !found {
		return nil, "", false
	}
	ctx := NewEvalCtx(g, params)
	label, property, evaluated, bound, indexed := nodeSchemaRangeIndexProbeForRow(
		g, ctx, nil, node, map[string]IndexRangePredicate{clause.RangeIndexOrder.Property: predicate},
	)
	if !indexed || property != clause.RangeIndexOrder.Property {
		return nil, "", false
	}
	ids := g.NodeIDsByLabelPropRange(label, property, evaluated.Operator, bound)
	if evaluated.SecondOperator != "" {
		second, err := evalExpr(nil, ctx, evaluated.SecondValue)
		if err != nil || second == nil {
			return nil, "", false
		}
		ids = intersectRangeCandidates(ids, g.NodeIDsByLabelPropRange(label, property, evaluated.SecondOperator, second))
	}
	if clause.RangeIndexOrder.Desc {
		reverseIDs(ids)
	}
	return ids, property, true
}

// orderedRangeSlottedPartialTopDemand lets SLOTTED PartialTop see a complete
// indexed-value group at its logical cutoff, then one row from the next group
// to establish the ordering boundary. A tie group after the cutoff is not
// drained: its first row is already enough to prove that it sorts later.
func orderedRangeSlottedPartialTopDemand(g *graph.Graph, clause MatchClause, params Params, projectionClause Clause, demand int, runtime string) int {
	if demand < 2 || !strings.EqualFold(runtime, "slotted") || clause.RangeIndexOrder == nil ||
		len(clause.RangeIndexOrder.NodeIDOrder) == 0 && !clause.RangeIndexOrder.PartialTop {
		return demand
	}
	projection, ok := planProjection(projectionClause)
	if !ok || projection.Limit == nil {
		return demand
	}
	window, err := evalBound(NewEvalCtx(g, params), nil, projection.Limit)
	if err != nil || window <= 0 || window >= int(^uint(0)>>1) {
		return demand
	}
	if projection.Skip != nil {
		skip, skipErr := evalBound(NewEvalCtx(g, params), nil, projection.Skip)
		if skipErr != nil || skip < 0 || skip >= int(^uint(0)>>1)-window {
			return demand
		}
		window += skip
	}
	completeGroup, measurable := orderedRangeValueGroupCandidateCap(g, clause, params, window)
	if !measurable || completeGroup <= window {
		return demand
	}
	if completeGroup < int(^uint(0)>>1) {
		return completeGroup + 1
	}
	return completeGroup
}

// orderedLimitUpstreamCandidateCap returns a conservative cap from the
// terminal expansion's observed matched inputs. The caller accepts this
// shorter prefix only if it still supplies the complete WITH LIMIT window;
// otherwise it retains the uncapped execution.
func orderedLimitUpstreamCandidateCap(measurements []OperatorMeasurement, matchIndex int) (int, bool) {
	if matchIndex < 0 || matchIndex >= len(measurements) {
		return 0, false
	}
	measurement := measurements[matchIndex]
	if measurement.OrderedOutputLimit <= 1 || len(measurement.MatchPatternHits) != 1 {
		return 0, false
	}
	expansions := measurement.MatchPatternHits[0].RelationshipExpansions
	if len(expansions) != 1 {
		return 0, false
	}
	for _, expansion := range expansions {
		if expansion.Rows != measurement.OrderedOutputLimit || expansion.InputRowsConsumed <= 0 ||
			expansion.InputRowsConsumed >= expansion.InputRows || expansion.InputRows <= 0 {
			return 0, false
		}
		if expansion.InputRowsConsumed > int64(^uint(0)>>1) {
			return 0, false
		}
		return int(expansion.InputRowsConsumed), true
	}
	return 0, false
}

func adaptiveOrderedLimitPrefix(g *graph.Graph, q *Query, params Params) (matchIndex, withIndex int, order *IndexOrder, limit int, ok bool) {
	for index, clause := range q.Clauses {
		match, isMatch := clause.(MatchClause)
		if !isMatch || match.Optional || match.Search != nil || match.RangeIndexOrder == nil ||
			len(match.Patterns) != 1 {
			continue
		}
		order = match.RangeIndexOrder
		matchIndex = index
		knownVariables := patternVars(match.Patterns[0])
		matchCount := 1
		for nextIndex := index + 1; nextIndex < len(q.Clauses); nextIndex++ {
			next := q.Clauses[nextIndex]
			switch clause := next.(type) {
			case MatchClause:
				preservesOrder := false
				for variable := range knownVariables {
					if matchPreservesInputOrderForVariable(clause, variable) {
						preservesOrder = true
						break
					}
				}
				if clause.Optional || clause.Search != nil || !preservesOrder {
					return 0, 0, nil, 0, false
				}
				for _, pattern := range clause.Patterns {
					for variable := range patternVars(pattern) {
						knownVariables[variable] = struct{}{}
					}
				}
				matchCount++
			case WhereClause, FilterClause:
			case WithClause:
				projection := clause.Projection
				if matchCount < 2 || projection.Distinct || projection.GroupBySet || projection.GroupByAll ||
					len(projection.GroupBy) != 0 || projection.Where != nil || projection.Limit == nil ||
					!directReadProjection(projection) || !projectionOrderProvidedByRangeIndex(next, order, params) ||
					nextIndex == index+1 || !orderedLimitTerminalMatchSupported(q.Clauses[nextIndex-1]) {
					return 0, 0, nil, 0, false
				}
				bounded, err := evalBound(NewEvalCtx(g, params), nil, projection.Limit)
				if err != nil || bounded <= 0 || bounded >= int(^uint(0)>>1) {
					return 0, 0, nil, 0, false
				}
				return matchIndex, nextIndex, order, bounded, !prefixContainsFunctionCall(q.Clauses[matchIndex : nextIndex+1])
			default:
				return 0, 0, nil, 0, false
			}
		}
		return 0, 0, nil, 0, false
	}
	return 0, 0, nil, 0, false
}

func orderedLimitTerminalMatchSupported(clause Clause) bool {
	match, ok := clause.(MatchClause)
	if !ok || match.Optional || match.Search != nil || len(match.Patterns) != 1 {
		return false
	}
	pattern := match.Patterns[0]
	if pattern.PathVar != "" || pattern.PathSelector != "" || pattern.PathMode != "" || pattern.Quantified != nil ||
		pattern.Prefix != nil || pattern.Where != nil || len(pattern.Elements) != 3 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	return startOK && relationshipOK && endOK && start.Where == nil && relationship.Where == nil && end.Where == nil
}

func orderedLimitTerminalMatchGroupProbeSupported(clause Clause) bool {
	if !orderedLimitTerminalMatchSupported(clause) {
		return false
	}
	match := clause.(MatchClause)
	relationship := match.Patterns[0].Elements[1].(RelElem)
	return !relationship.VarLength
}

func prefixContainsFunctionCall(clauses []Clause) bool {
	callType := reflect.TypeOf(CallExpr{})
	var contains func(reflect.Value) bool
	contains = func(value reflect.Value) bool {
		if !value.IsValid() {
			return false
		}
		if value.Type() == callType {
			if value.CanInterface() {
				call := value.Interface().(CallExpr)
				if strings.EqualFold(strings.TrimSpace(call.Name), "id") && !call.Distinct && !call.Star && len(call.Args) == 1 {
					if _, entityVariable := call.Args[0].(VarExpr); entityVariable {
						// id(entity) is deterministic and side-effect-free, and is
						// commonly used to make an ordered LIMIT tie-break total.
						return false
					}
				}
			}
			return true
		}
		switch value.Kind() {
		case reflect.Interface, reflect.Pointer:
			return !value.IsNil() && contains(value.Elem())
		case reflect.Struct:
			for index := 0; index < value.NumField(); index++ {
				if value.Field(index).CanInterface() && contains(value.Field(index)) {
					return true
				}
			}
		case reflect.Slice, reflect.Array:
			for index := 0; index < value.Len(); index++ {
				if contains(value.Index(index)) {
					return true
				}
			}
		case reflect.Map:
			iterator := value.MapRange()
			for iterator.Next() {
				if contains(iterator.Value()) {
					return true
				}
			}
		}
		return false
	}
	for _, clause := range clauses {
		if contains(reflect.ValueOf(clause)) {
			return true
		}
	}
	return false
}
