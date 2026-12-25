package cypher

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const matchUsedRelationshipsBinding = "\x00gqlite.matchUsedRelationships"

func rememberMatchPatternRelationships(frames []matchFrame) {
	for index := range frames {
		used := make(map[uint64]struct{})
		if previous, ok := frames[index].r[matchUsedRelationshipsBinding].(map[uint64]struct{}); ok {
			for id := range previous {
				used[id] = struct{}{}
			}
		}
		for _, element := range frames[index].path {
			if relationship, ok := element.(*graph.Relationship); ok {
				used[relationship.ID] = struct{}{}
			}
		}
		frames[index].r[matchUsedRelationshipsBinding] = used
	}
}

func stripMatchRelationshipState(rows []row) []row {
	for _, bindings := range rows {
		delete(bindings, matchUsedRelationshipsBinding)
	}
	return rows
}

func optionalMatchRows(g *graph.Graph, ctx *EvalCtx, rows []row, pat Pattern, where Expr) ([]row, error) {
	var out []row
	for _, r := range rows {
		input := cloneRow(r)
		frames, handled, err := matchPathThroughBoundInteriorPair(g, ctx, input, pat)
		if err != nil {
			return nil, err
		}
		if !handled {
			frames, err = matchPattern(g, ctx, []row{input}, pat)
		}
		if err != nil {
			return nil, err
		}
		recordOptionalVariableLengthMiss(ctx, frames, pat)
		if pat.PathVar != "" {
			for i := range frames {
				frames[i].r[pat.PathVar] = PathValue(append([]any(nil), frames[i].path...))
			}
		}
		if ctx.matchPatternHits != nil && ctx.matchPatternHits.MatchedRows == 0 {
			ctx.matchPatternHits.MatchedRows += int64(len(frames))
		}
		if where != nil {
			var kept []matchFrame
			for i := range frames {
				v, err := evalExpr(frames[i].r, ctx, where)
				if err != nil {
					return nil, err
				}
				b, err := boolVal(v)
				if err != nil {
					return nil, err
				}
				if b {
					kept = append(kept, frames[i])
				}
			}
			frames = kept
		}
		if len(frames) > 0 {
			for i := range frames {
				out = append(out, frames[i].r)
			}
			continue
		}
		sub := cloneRow(r)
		nullUnboundPatternVars(sub, pat)
		for _, e := range pat.Elements {
			if ne, ok := e.(NodeElem); ok && ne.Var != "" {
				// Keep already-bound variables; only null the new ones.
				if _, bound := sub[ne.Var]; !bound {
					sub[ne.Var] = nil
				}
			}
			if re, ok := e.(RelElem); ok && re.Var != "" {
				if _, bound := sub[re.Var]; !bound {
					sub[re.Var] = nil
				}
			}
		}
		if pat.PathVar != "" {
			if _, bound := sub[pat.PathVar]; !bound {
				sub[pat.PathVar] = nil
			}
		}
		out = append(out, sub)
	}
	return out, nil
}

func recordOptionalVariableLengthMiss(ctx *EvalCtx, frames []matchFrame, pattern Pattern) {
	if ctx == nil || ctx.matchPatternHits == nil || len(frames) != 0 || !patternHasVariableLengthExpansion(pattern) {
		return
	}
	// PROFILE models the failed OPTIONAL variable-length expansion as one
	// empty adjacency probe for the whole correlated input row. Do not charge
	// every exhausted branch in a successful traversal.
	ctx.recordDBHits(1)
}

// matchIndependentStaticNodePattern avoids rescanning a static label scan for
// every already-produced outer row when the pattern binds a fresh variable.
// It is deliberately limited to a single named node with no predicates,
// dynamic tokens, or property expressions so evaluating it once cannot change
// correlated or volatile-expression semantics.
func matchIndependentStaticNodePattern(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern) ([]matchFrame, bool, error) {
	if len(rows) < 2 || pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) != 1 {
		return nil, false, nil
	}
	node, ok := pattern.Elements[0].(NodeElem)
	if !ok || node.Var == "" || node.Where != nil || node.LabelExpr != nil ||
		len(node.DynamicLabels) != 0 || len(node.Props) != 0 {
		return nil, false, nil
	}
	for _, input := range rows {
		if _, alreadyBound := input[node.Var]; alreadyBound {
			return nil, false, nil
		}
	}
	matched, err := matchPattern(g, ctx, []row{{}}, pattern)
	if err != nil {
		return nil, true, err
	}
	frames := make([]matchFrame, 0, len(rows)*len(matched))
	for _, input := range rows {
		for _, candidate := range matched {
			merged := cloneRow(input)
			for name, value := range candidate.r {
				merged[name] = value
			}
			frames = append(frames, matchFrame{r: merged, path: candidate.path})
		}
	}
	return frames, true, nil
}

func patternHasVariableLengthExpansion(pattern Pattern) bool {
	if pattern.Prefix != nil && patternHasVariableLengthExpansion(*pattern.Prefix) {
		return true
	}
	if pattern.Quantified != nil {
		return true
	}
	for _, element := range pattern.Elements {
		if relationship, ok := element.(RelElem); ok && relationship.VarLength {
			return true
		}
	}
	return false
}

// execMatch binds pattern variables to graph elements.
func execMatch(g *graph.Graph, rows []row, c MatchClause, p Params) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	ctx.repeatableElements = c.RepeatableElements
	ctx.indexPredicates = c.IndexPredicates
	ctx.indexMembershipPredicates = c.IndexMembershipPredicates
	ctx.rangeIndexPredicates = c.RangeIndexPredicates
	ctx.rangeIndexOrder = c.RangeIndexOrder
	if c.PreservedInputOrder != nil {
		ctx.orderedPathNodeIDs = orderedNodeIDTieBreakers(c.PreservedInputOrder.NodeIDOrder)
	} else if c.RangeIndexOrder != nil {
		ctx.orderedPathNodeIDs = orderedNodeIDTieBreakers(c.RangeIndexOrder.NodeIDOrder)
	}
	ctx.matchOutputLimit = c.OrderedOutputLimit
	ctx.probeOrderedOutputLimitGroup = c.OrderedOutputLimitProbeGroup
	ctx.probeOrderedOutputLimitReadAhead = c.OrderedOutputLimitProbeReadAhead
	ctx.spatialIndexPredicates = c.SpatialIndexPredicates
	ctx.scanHintVariables = plannerScanHintVariables(c)
	ctx.scanHintRelationshipVars = plannerRelationshipScanHintVariables(c)
	ctx.quantifiedPruneWhere = c.QuantifiedPruneWhere
	if ctx.quantifiedPruneWhere == nil {
		ctx.quantifiedPruneWhere = c.Where
	}
	if len(rows) > 0 {
		for _, pattern := range c.Patterns {
			interiorOrderFound := false
			if prefixFirst, ok := runtimeInteriorPrefixFirst(g, p, c, pattern, rows[0]); ok {
				ctx.interiorPrefixFirst = prefixFirst
				ctx.interiorPrefixFirstSet = true
				interiorOrderFound = true
			}
			if anchors, bound := boundAdjacentInteriorAnchorPair(rows[0], pattern); bound && len(anchors) == 2 {
				interiorOrderFound = true
				if profilePlan, ok := p[profilePlanForMatchExecutionParam].(map[string]any); ok {
					ctx.interiorRelationshipRanks = interiorRelationshipRanksFromProfilePlan(profilePlan, pattern)
					if between, prefixFirst, middleFirst, found := interiorMiddleOrderFromProfilePlan(profilePlan, pattern, anchors); found {
						ctx.interiorMiddleBetweenEndpoints = between
						ctx.interiorMiddlePrefixFirst = prefixFirst
						ctx.interiorMiddleFirst = middleFirst
					} else {
						ctx.interiorMiddleBetweenEndpoints, ctx.interiorMiddlePrefixFirst = runtimeInteriorMiddleOrder(g, pattern, rows[0], anchors)
						ctx.interiorMiddleFirst = false
					}
				} else {
					ctx.interiorMiddleBetweenEndpoints, ctx.interiorMiddlePrefixFirst = runtimeInteriorMiddleOrder(g, pattern, rows[0], anchors)
					ctx.interiorMiddleFirst = false
				}
			}
			if interiorOrderFound {
				break
			}
		}
	}
	if c.Optional && c.Search != nil {
		matched, err := optionalSearchMatchRows(g, ctx, rows, c, p)
		return stripMatchRelationshipState(matched), err
	}
	var patternHits *[]MatchPatternHits
	if collector, ok := p[profileMatchPatternHitsParam].(*[]MatchPatternHits); ok {
		patternHits = collector
	}
	if c.Optional && len(c.Patterns) > 1 {
		matched, err := optionalMatchPatternsRows(g, ctx, rows, c.Patterns, c.Where, c.RepeatableElements, patternHits)
		return stripMatchRelationshipState(matched), err
	}
	previousRelationshipTypeScan := ctx.allowRelationshipTypeScan
	ctx.allowRelationshipTypeScan = len(c.Patterns) == 1 || patternsAreIndependent(c.Patterns)
	defer func() { ctx.allowRelationshipTypeScan = previousRelationshipTypeScan }()
	for _, pat := range c.Patterns {
		patternMeasurement := MatchPatternHits{}
		independentStaticNodeScan := false
		forcedHashJoinPattern := false
		patternHitsBefore := int64(0)
		if patternHits != nil {
			ctx.matchPatternHits = &patternMeasurement
			if ctx.dbHits != nil {
				patternHitsBefore = ctx.dbHits.Load()
			}
		}
		ctx.repeatableElements = c.RepeatableElements
		ctx.acyclic = pat.PathMode == "ACYCLIC"
		if !c.Optional {
			var frames []matchFrame
			var matchErr error
			if joinPattern, joinVariable, forced := plannerFixedPathHashJoinHint(c); forced &&
				len(c.Patterns) == 1 && reflect.DeepEqual(pat, joinPattern) {
				var handled bool
				frames, handled, matchErr = matchFixedPathByInteriorHashJoin(g, ctx, rows, pat, joinVariable)
				if !handled && matchErr == nil {
					frames, matchErr = matchPattern(g, ctx, rows, pat)
				}
			} else {
				var handled bool
				var targetScanHandled bool
				if len(pat.Elements) == 3 {
					frames, targetScanHandled, matchErr = matchFromBoundRelationshipTargetScan(g, ctx, rows, pat)
				}
				handled = targetScanHandled
				if !handled && matchErr == nil {
					frames, handled, matchErr = matchIndependentStaticNodePattern(g, ctx, rows, pat)
				}
				independentStaticNodeScan = handled
				if !handled && matchErr == nil {
					frames, matchErr = matchPattern(g, ctx, rows, pat)
				}
			}
			if matchErr != nil {
				return nil, matchErr
			}
			if pat.PathVar != "" {
				for i := range frames {
					frames[i].r[pat.PathVar] = PathValue(append([]any(nil), frames[i].path...))
				}
			}
			rememberMatchPatternRelationships(frames)
			rows = make([]row, len(frames))
			for i := range frames {
				rows[i] = frames[i].r
			}
			if ctx.matchPatternHits != nil && ctx.matchPatternHits.MatchedRows == 0 {
				ctx.matchPatternHits.MatchedRows += int64(len(frames))
			}
		} else {
			var err error
			if joinPattern, joinVariables, forced := plannerOptionalHashJoinHints(c); forced && len(c.Patterns) == 1 && reflect.DeepEqual(pat, joinPattern) && rowsHaveBoundNodes(rows, joinVariables) {
				forcedHashJoinPattern = true
				rows, err = optionalHashJoinRowsOnVariables(g, ctx, rows, pat, joinVariables)
			} else if joinPattern, joinVariables, forced := plannerOptionalHashJoinHints(c); forced && len(c.Patterns) == 1 && reflect.DeepEqual(pat, joinPattern) && plannerOptionalHashJoinGroupVariable(pat, joinVariables[0]) && rowsHaveBoundGroupVariables(rows, joinVariables) {
				forcedHashJoinPattern = true
				rows, err = optionalHashJoinRowsOnGroupVariables(g, ctx, rows, pat, joinVariables)
			} else {
				previousOptionalExpandProfile := ctx.optionalExpandAdjacencyProfile
				ctx.optionalExpandAdjacencyProfile = patternHits != nil && optionalExpandAdjacencyProfileApplicable(rows, pat)
				rows, err = optionalMatchRows(g, ctx, rows, pat, c.Where)
				ctx.optionalExpandAdjacencyProfile = previousOptionalExpandProfile
			}
			if err != nil {
				return nil, err
			}
		}
		if patternHits != nil {
			patternMeasurement.IndependentStaticNodeScan = independentStaticNodeScan
			var totalHits int64
			if ctx.dbHits != nil {
				totalHits = ctx.dbHits.Load() - patternHitsBefore
			}
			if forcedHashJoinPattern && patternMeasurement.TypeScanRows == 0 {
				// The independent RHS charges each scanned start candidate through
				// bound-node validation. Relationship-type scans already have their
				// own candidate/token/endpoint counters; do not misclassify those
				// reads as a node scan when reconciling the hash-join branch.
				patternMeasurement.NodeScan = max(int64(0), totalHits-patternMeasurement.Expand-patternMeasurement.Other)
			}
			patternMeasurement.Other = max(int64(0), totalHits-patternMeasurement.NodeScan-patternMeasurement.Expand)
			*patternHits = append(*patternHits, patternMeasurement)
			ctx.matchPatternHits = nil
		}
	}
	if c.Search != nil {
		var err error
		rows, err = execSearch(g, ctx, rows, c.Search, p)
		if err != nil {
			return nil, err
		}
	}
	if c.Where != nil && !c.Optional {
		if rowsCounter, ok := p[profileFilterInputRowsParam].(*atomic.Int64); ok {
			rowsCounter.Store(int64(len(rows)))
		}
		filterHitsBefore := int64(0)
		if ctx.dbHits != nil {
			filterHitsBefore = ctx.dbHits.Load()
		}
		filterStarted := time.Now()
		where := residualPredicateAfterCoveredLabels(c.Where, c.Patterns)
		if where != nil {
			var err error
			rows, err = execWhere(ctx, rows, where)
			if err != nil {
				return nil, err
			}
		}
		if filterHits, ok := p[profileFilterDBHitsParam].(*atomic.Int64); ok && ctx.dbHits != nil {
			filterHits.Store(ctx.dbHits.Load() - filterHitsBefore)
		}
		if filterTime, ok := p[profileFilterTimeParam].(*atomic.Int64); ok {
			filterTime.Store(time.Since(filterStarted).Microseconds())
		}
	}
	if c.RangeIndexOrder != nil {
		if err := sortMatchRowsByIndexOrder(rows, c.RangeIndexOrder); err != nil {
			return nil, err
		}
	}
	return stripMatchRelationshipState(rows), nil
}

func interiorRelationshipRanksFromProfilePlan(plan map[string]any, pattern Pattern) map[int]int {
	ranks := make(map[int]int)
	position := 0
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		kind, _ := operator["operatorType"].(string)
		index, hasIndex := operator["__gqlProfileRelationshipIndex"].(int)
		if hasIndex && index > 0 && index < len(pattern.Elements) && index%2 == 1 &&
			(kind == "Expand(All)" || kind == "Expand(Into)" || kind == "DirectedRelationshipTypeScan" || kind == "DirectedUnionRelationshipTypesScan") {
			if relationship, ok := pattern.Elements[index].(RelElem); ok {
				details := ""
				if args, ok := operator["args"].(map[string]any); ok {
					details, _ = args["Details"].(string)
				}
				for _, relationshipType := range relationship.Types {
					if profileDetailsHasRelationshipType(details, relationshipType) {
						ranks[index] = position
						position++
						break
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
	visit(plan)
	return ranks
}

func boundInteriorNodeCount(input row, pattern Pattern) int {
	count := 0
	for index := 0; index < len(pattern.Elements); index += 2 {
		node, ok := pattern.Elements[index].(NodeElem)
		if !ok {
			continue
		}
		if value, ok := input[node.Var].(*graph.Node); ok && value != nil && !value.Deleted {
			count++
		}
	}
	return count
}

func runtimeInteriorMiddleOrder(g *graph.Graph, pattern Pattern, input row, anchors []int) (between, prefixFirst bool) {
	if len(anchors) != 2 || anchors[0] < 2 || anchors[1] != anchors[0]+2 || anchors[1]+2 >= len(pattern.Elements) {
		return false, false
	}
	anchor := anchors[0]
	prefix := reverseFixedPattern(Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchor+1]...)})
	suffix := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchor+2:]...)}
	boundLabels := make(map[string][]string)
	for name, value := range input {
		if node, ok := value.(*graph.Node); ok && node != nil && !node.Deleted {
			boundLabels[name] = append([]string(nil), node.Labels...)
		}
	}
	interleave, prefixFirst, _ := interiorMiddleInterleaveByFanout(g, prefix, suffix, boundLabels, len(pattern.Elements) == 7)
	return interleave, prefixFirst
}

// interiorMiddleOrderFromProfilePlan recovers the execution order implied by
// the plan tree. PROFILE trees are assembled bottom-up, so the first endpoint
// operator in preorder is the last branch executed. Do not independently
// re-run the raw-fanout heuristic here: it can choose an interleaved runtime
// path after the planner deliberately placed Expand(Into) outside both arms.
func interiorMiddleOrderFromProfilePlan(plan map[string]any, pattern Pattern, anchors []int) (between, prefixFirst, middleFirst, found bool) {
	if plan == nil || len(anchors) != 2 || anchors[0] < 2 || anchors[1] != anchors[0]+2 || anchors[1]+2 >= len(pattern.Elements) {
		return false, false, false, false
	}
	prefixIndex, suffixIndex, middleIndex := 1, len(pattern.Elements)-2, anchors[0]+1
	positions := make(map[int]int, 3)
	position := 0
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		kind, _ := operator["operatorType"].(string)
		index, hasIndex := operator["__gqlProfileRelationshipIndex"].(int)
		if hasIndex && (((kind == "Expand(All)" || kind == "Expand(Into)") && (index == prefixIndex || index == suffixIndex)) ||
			(kind == "Expand(Into)" && index == middleIndex)) {
			positions[index] = position
			position++
		}
		children, _ := operator["children"].([]any)
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(plan)
	prefixPosition, prefixOK := positions[prefixIndex]
	suffixPosition, suffixOK := positions[suffixIndex]
	middlePosition, middleOK := positions[middleIndex]
	if !prefixOK || !suffixOK || !middleOK {
		return false, false, false, false
	}
	between = middlePosition > min(prefixPosition, suffixPosition) && middlePosition < max(prefixPosition, suffixPosition)
	prefixFirst = prefixPosition > suffixPosition
	// Preorder visits outer operators first. If Expand(Into) is deeper than
	// both endpoint expansions, it is the inner input and must be evaluated
	// before either endpoint arm to avoid repeating the bound-pair join for
	// every row produced by a fan-out arm.
	middleFirst = middlePosition > max(prefixPosition, suffixPosition)
	return between, prefixFirst, middleFirst, true
}

// optionalHashJoinRows builds the independent fixed-pattern RHS once, hashes
// it by the hinted endpoint, then probes it for each input row. The planner
// gate guarantees that the pattern contains no correlated expressions.
func runtimeInteriorPrefixFirst(g *graph.Graph, params Params, clause MatchClause, pattern Pattern, input row) (bool, bool) {
	anchors, ok := boundAdjacentInteriorAnchorPair(input, pattern)
	if !ok {
		return false, false
	}
	if profilePlan, ok := params[profilePlanForMatchExecutionParam].(map[string]any); ok {
		if rightFirst, found := interiorRuntimeRightFirstFromPlan(profilePlan, pattern, anchors); found {
			return rightFirst, true
		}
	}
	bound := make(map[string]bool)
	boundLabels := make(map[string][]string)
	for name, value := range input {
		if node, ok := value.(*graph.Node); ok && node != nil && !node.Deleted {
			bound[name] = true
			boundLabels[name] = append([]string(nil), node.Labels...)
		}
	}
	// Runtime order must reflect the endpoint labels present on the bound input
	// row when the parsed clause has no planner-only label annotations.
	clause.plannerBoundNodeLabels = boundLabels
	anchor := anchors[0]
	prefix := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchor+1]...)}
	prefix = reverseFixedPattern(prefix)
	suffix := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchor+2:]...)}
	middle := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchor:anchor+3]...)}
	if len(prefix.Elements) < 3 || len(prefix.Elements)%2 == 0 ||
		len(suffix.Elements) < 3 || len(suffix.Elements)%2 == 0 || len(middle.Elements) != 3 {
		return false, false
	}
	first, _ := interiorTwoAnchorPrefixFirst(g, params, clause, prefix, suffix, middle, bound)
	return first, true
}

// interiorRuntimeRightFirstFromPlan uses the cardinality estimates attached
// to the two endpoint Expand(All) operators in the exact plan PROFILE will
// report. The planner's prefix-first flag is a bottom-up tree-order decision;
// it is not always the runtime's correlated outer-arm choice when graph-wide
// statistics reorder estimated branch cardinalities.
func interiorRuntimeRightFirstFromPlan(plan map[string]any, pattern Pattern, anchors []int) (bool, bool) {
	if plan == nil || len(pattern.Elements) < 7 || len(pattern.Elements)%2 == 0 ||
		len(anchors) != 2 || anchors[0] < 2 || anchors[1] != anchors[0]+2 || anchors[1]+2 >= len(pattern.Elements) {
		return false, false
	}
	// The outermost relationship operator on each endpoint branch carries the
	// estimate for that branch's output, even when several fixed edges lead from
	// the bound interior pair to the endpoints.
	prefixIndex, suffixIndex := 1, len(pattern.Elements)-2
	prefixRelationship, prefixOK := pattern.Elements[prefixIndex].(RelElem)
	suffixRelationship, suffixOK := pattern.Elements[suffixIndex].(RelElem)
	if !prefixOK || !suffixOK || len(prefixRelationship.Types) == 0 || len(suffixRelationship.Types) == 0 {
		return false, false
	}
	var prefixEstimate, suffixEstimate float64
	var prefixFound, suffixFound bool
	var visit func(map[string]any)
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		if operator["operatorType"] == "Expand(All)" {
			position, hasPosition := operator["__gqlProfileRelationshipIndex"].(int)
			details := ""
			if args, ok := operator["args"].(map[string]any); ok {
				details, _ = args["Details"].(string)
			}
			if hasPosition && profileDetailsHasRelationshipType(details, prefixRelationship.Types[0]) && position == prefixIndex {
				if estimate, ok := operator["estimatedRows"].(float64); ok {
					prefixEstimate, prefixFound = estimate, true
				}
			}
			if hasPosition && profileDetailsHasRelationshipType(details, suffixRelationship.Types[0]) && position == suffixIndex {
				if estimate, ok := operator["estimatedRows"].(float64); ok {
					suffixEstimate, suffixFound = estimate, true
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
	visit(plan)
	if !prefixFound || !suffixFound {
		return false, false
	}
	return prefixEstimate < suffixEstimate, true
}

func profileDetailsHasRelationshipType(details, relationshipType string) bool {
	for _, marker := range []string{":" + relationshipType, ":`" + relationshipType + "`"} {
		for offset := 0; offset < len(details); {
			index := strings.Index(details[offset:], marker)
			if index < 0 {
				break
			}
			index += offset + len(marker)
			if index == len(details) || details[index] == ']' || details[index] == '|' {
				return true
			}
			offset = index
		}
	}
	return false
}

func optionalHashJoinRows(g *graph.Graph, ctx *EvalCtx, inputs []row, pattern Pattern, joinVariable string) ([]row, error) {
	return optionalHashJoinRowsOnVariables(g, ctx, inputs, pattern, []string{joinVariable})
}

func optionalHashJoinRowsOnVariables(g *graph.Graph, ctx *EvalCtx, inputs []row, pattern Pattern, joinVariables []string) ([]row, error) {
	if g == nil || ctx == nil || len(joinVariables) == 0 || joinVariables[0] == "" {
		return nil, fmt.Errorf("cypher: optional hash join requires a graph and join variable")
	}
	if rows, handled, err := optionalHashJoinRowsFromRelationshipTypeScan(g, ctx, inputs, pattern, joinVariables); handled || err != nil {
		return rows, err
	}
	if rows, handled, err := optionalHashJoinRowsFromSelectiveFirstRelationship(g, ctx, inputs, pattern, joinVariables); handled || err != nil {
		return rows, err
	}
	joinVariable := joinVariables[0]
	scanVariable := joinVariable
	if scanNode, ok := plannerOptionalHashJoinVariableLengthScanNode(pattern, joinVariables); ok {
		scanVariable = scanNode.Var
	}
	previousScanVar := ctx.plannerHashJoinScanVar
	ctx.plannerHashJoinScanVar = scanVariable
	defer func() { ctx.plannerHashJoinScanVar = previousScanVar }()
	previousProfiledAdjacency := ctx.profiledOptionalHashJoinAdjacency
	ctx.profiledOptionalHashJoinAdjacency = make(map[uint64]struct{})
	defer func() { ctx.profiledOptionalHashJoinAdjacency = previousProfiledAdjacency }()

	byKey := make(map[string][]row)
	candidates := g.Nodes()
	if anchor, ok := plannerOptionalHashJoinAnchor(pattern, scanVariable); ok && len(anchor.Labels) > 0 {
		// Keep the physical access path honest with the NodeByLabelScan shown
		// in EXPLAIN. matchPattern still checks the full anchor node pattern.
		ids := g.NodesByLabel(anchor.Labels[0])
		if patternHasVariableLengthExpansion(pattern) && len(ids) > 0 && ctx.dbHits != nil {
			// A NodeByLabelScan pays once for the label token lookup in addition
			// to the bound-node records visited below.
			ctx.recordDBHits(1)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.NodeScan++
			}
		}
		candidates = make([]*graph.Node, 0, len(ids))
		for _, id := range ids {
			if candidate := g.Node(id); candidate != nil {
				candidates = append(candidates, candidate)
			}
		}
	}
	for _, candidate := range candidates {
		previousIndexes := ctx.matchPatternRelationshipIndexes
		matchPatternValue := pattern
		if pattern.Quantified == nil && len(pattern.Elements) > 0 {
			last, ok := pattern.Elements[len(pattern.Elements)-1].(NodeElem)
			if ok && last.Var == joinVariable && scanVariable == joinVariable {
				matchPatternValue = reverseFixedPattern(pattern)
				ctx.matchPatternRelationshipIndexes = make(map[int]int, (len(pattern.Elements)-1)/2)
				for index := 1; index < len(matchPatternValue.Elements); index += 2 {
					ctx.matchPatternRelationshipIndexes[index] = len(pattern.Elements) - 1 - index
				}
			}
		}
		previousEndpointLabelProfile := ctx.optionalHashJoinPrefixLabelProfile
		if patternHasVariableLengthExpansion(matchPatternValue) {
			ctx.optionalHashJoinPrefixLabelProfile = true
		}
		frames, err := matchPattern(g, ctx, []row{{scanVariable: candidate}}, matchPatternValue)
		ctx.optionalHashJoinPrefixLabelProfile = previousEndpointLabelProfile
		ctx.matchPatternRelationshipIndexes = previousIndexes
		if err != nil {
			return nil, err
		}
		if pattern.PathVar != "" {
			for index := range frames {
				frames[index].r[pattern.PathVar] = PathValue(append([]any(nil), frames[index].path...))
			}
		}
		rememberMatchPatternRelationships(frames)
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.MatchedRows += int64(len(frames))
		}
		for _, frame := range frames {
			key, ok := hashJoinNodeTuple(frame.r, joinVariables)
			if !ok {
				continue
			}
			byKey[key] = append(byKey[key], frame.r)
		}
	}

	var output []row
	for _, input := range inputs {
		key, ok := hashJoinNodeTuple(input, joinVariables)
		var matches []row
		if ok {
			matches = byKey[key]
		}
		appended := false
		for _, right := range matches {
			merged, compatible := mergeHashJoinRows(input, right)
			if !compatible {
				continue
			}
			output = append(output, merged)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.OptionalJoinMatchedRows++
			}
			appended = true
		}
		if !appended {
			nullExtended := cloneRow(input)
			nullUnboundPatternVars(nullExtended, pattern)
			output = append(output, nullExtended)
		}
	}
	return output, nil
}

func optionalHashJoinRowsFromRelationshipTypeScan(g *graph.Graph, ctx *EvalCtx, inputs []row, pattern Pattern, joinVariables []string) ([]row, bool, error) {
	if ctx == nil || !optionalHashJoinRelationshipTypeScan(g, ctx.params, pattern, joinVariables) {
		return nil, false, nil
	}
	previousRelationshipScan := ctx.allowRelationshipTypeScan
	previousRelationshipIndexes := ctx.matchPatternRelationshipIndexes
	previousOptionalHashJoinRelTypeScan := ctx.optionalHashJoinRelTypeScan
	ctx.allowRelationshipTypeScan = true
	ctx.optionalHashJoinRelTypeScan = true
	ctx.matchPatternRelationshipIndexes = nil
	frames, err := matchPattern(g, ctx, []row{{}}, pattern)
	ctx.allowRelationshipTypeScan = previousRelationshipScan
	ctx.optionalHashJoinRelTypeScan = previousOptionalHashJoinRelTypeScan
	ctx.matchPatternRelationshipIndexes = previousRelationshipIndexes
	if err != nil {
		return nil, true, err
	}
	byKey := make(map[string][]row)
	for _, frame := range frames {
		key, ok := hashJoinNodeTuple(frame.r, joinVariables)
		if ok {
			byKey[key] = append(byKey[key], frame.r)
		}
	}
	output := make([]row, 0, len(inputs))
	for _, input := range inputs {
		key, ok := hashJoinNodeTuple(input, joinVariables)
		var matches []row
		if ok {
			matches = byKey[key]
		}
		appended := false
		for _, right := range matches {
			merged, compatible := mergeHashJoinRows(input, right)
			if !compatible {
				continue
			}
			output = append(output, merged)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.OptionalJoinMatchedRows++
			}
			appended = true
		}
		if !appended {
			nullExtended := cloneRow(input)
			nullUnboundPatternVars(nullExtended, pattern)
			output = append(output, nullExtended)
		}
	}
	return output, true, nil
}

// optionalHashJoinRowsFromSelectiveFirstRelationship builds the RHS of a
// simple two-hop hinted OPTIONAL MATCH from its first relationship when that
// typed relationship scan is smaller than scanning the join node label. It is
// deliberately limited to static, directed, predicate-free shapes; all other
// queries retain the general bound-node hash-join implementation below.
func optionalHashJoinRowsFromSelectiveFirstRelationship(g *graph.Graph, ctx *EvalCtx, inputs []row, pattern Pattern, joinVariables []string) ([]row, bool, error) {
	if ctx == nil || !optionalHashJoinSelectiveFirstRelationship(g, pattern, joinVariables) {
		return nil, false, nil
	}
	seedPattern := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[2:]...)}
	start := pattern.Elements[0].(NodeElem)
	middle := pattern.Elements[2].(NodeElem)
	firstRelationship := pattern.Elements[1].(RelElem)
	switch firstRelationship.Dir {
	case DirOutgoing:
		firstRelationship.Dir = DirIncoming
	case DirIncoming:
		firstRelationship.Dir = DirOutgoing
	}
	prefixPattern := Pattern{Elements: []PatternElem{middle, firstRelationship, start}}
	previousScan := ctx.allowRelationshipTypeScan
	previousIndexes := ctx.matchPatternRelationshipIndexes
	previousMatchedRows := int64(0)
	if ctx.matchPatternHits != nil {
		previousMatchedRows = ctx.matchPatternHits.MatchedRows
	}
	ctx.allowRelationshipTypeScan = true
	ctx.matchPatternRelationshipIndexes = map[int]int{1: 3}
	firstFrames, err := matchPattern(g, ctx, []row{{}}, seedPattern)
	ctx.allowRelationshipTypeScan = previousScan
	if err != nil {
		ctx.matchPatternRelationshipIndexes = previousIndexes
		return nil, true, err
	}

	complete := make([]matchFrame, 0, len(firstFrames))
	for _, firstFrame := range firstFrames {
		ctx.matchPatternRelationshipIndexes = map[int]int{1: 1}
		previousPrefixLabelProfile := ctx.optionalHashJoinPrefixLabelProfile
		ctx.optionalHashJoinPrefixLabelProfile = true
		frames, matchErr := matchPattern(g, ctx, []row{firstFrame.r}, prefixPattern)
		ctx.optionalHashJoinPrefixLabelProfile = previousPrefixLabelProfile
		if matchErr != nil {
			ctx.matchPatternRelationshipIndexes = previousIndexes
			return nil, true, matchErr
		}
		complete = append(complete, frames...)
	}
	ctx.matchPatternRelationshipIndexes = previousIndexes
	if ctx.matchPatternHits != nil {
		// The one-hop seed scan's candidate rows are an intermediate stream, not
		// the output rows of the independently built optional branch.
		ctx.matchPatternHits.MatchedRows = previousMatchedRows + int64(len(complete))
	}
	rememberMatchPatternRelationships(complete)

	byKey := make(map[string][]row)
	for _, frame := range complete {
		key, ok := hashJoinNodeTuple(frame.r, joinVariables)
		if ok {
			byKey[key] = append(byKey[key], frame.r)
		}
	}
	output := make([]row, 0, len(inputs))
	for _, input := range inputs {
		key, ok := hashJoinNodeTuple(input, joinVariables)
		var matches []row
		if ok {
			matches = byKey[key]
		}
		appended := false
		for _, right := range matches {
			merged, compatible := mergeHashJoinRows(input, right)
			if !compatible {
				continue
			}
			output = append(output, merged)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.OptionalJoinMatchedRows++
			}
			appended = true
		}
		if !appended {
			nullExtended := cloneRow(input)
			nullUnboundPatternVars(nullExtended, pattern)
			output = append(output, nullExtended)
		}
	}
	return output, true, nil
}

func hashJoinNodeTuple(bindings row, variables []string) (string, bool) {
	encoded := make([]byte, 8*len(variables))
	for index, variable := range variables {
		node, ok := bindings[variable].(*graph.Node)
		if !ok || node == nil {
			return "", false
		}
		binary.LittleEndian.PutUint64(encoded[index*8:], node.ID)
	}
	return string(encoded), true
}

func hashJoinGroupTuple(bindings row, variables []string) (string, bool) {
	encoded := make([]byte, 0)
	var size [8]byte
	for _, variable := range variables {
		group, ok := bindings[variable].([]any)
		if !ok || group == nil {
			return "", false
		}
		binary.LittleEndian.PutUint64(size[:], uint64(len(group)))
		encoded = append(encoded, size[:]...)
		for _, element := range group {
			switch value := element.(type) {
			case *graph.Node:
				if value == nil {
					return "", false
				}
				encoded = append(encoded, 'N')
				binary.LittleEndian.PutUint64(size[:], value.ID)
			case *graph.Relationship:
				if value == nil {
					return "", false
				}
				encoded = append(encoded, 'R')
				binary.LittleEndian.PutUint64(size[:], value.ID)
			default:
				return "", false
			}
			encoded = append(encoded, size[:]...)
		}
	}
	return string(encoded), true
}

func rowsHaveBoundGroupVariables(rows []row, variables []string) bool {
	if len(rows) == 0 || len(variables) == 0 {
		return false
	}
	for _, bindings := range rows {
		if _, ok := hashJoinGroupTuple(bindings, variables); !ok {
			return false
		}
	}
	return true
}

func optionalHashJoinRowsOnGroupVariables(g *graph.Graph, ctx *EvalCtx, inputs []row, pattern Pattern, joinVariables []string) ([]row, error) {
	if g == nil || ctx == nil || !plannerOptionalHashJoinGroupVariables(pattern, joinVariables) {
		return nil, fmt.Errorf("cypher: optional group hash join requires quantified group variables")
	}
	anchor := pattern.Prefix.Elements[0].(NodeElem)
	if anchor.Var == "" {
		return nil, fmt.Errorf("cypher: optional group hash join requires a named prefix node")
	}
	candidates := g.Nodes()
	if len(anchor.Labels) > 0 {
		ids := g.NodesByLabel(anchor.Labels[0])
		candidates = make([]*graph.Node, 0, len(ids))
		for _, id := range ids {
			if candidate := g.Node(id); candidate != nil {
				candidates = append(candidates, candidate)
			}
		}
	}
	byKey := make(map[string][]row)
	previousScanVar := ctx.plannerHashJoinScanVar
	ctx.plannerHashJoinScanVar = anchor.Var
	defer func() { ctx.plannerHashJoinScanVar = previousScanVar }()
	for _, candidate := range candidates {
		frames, err := matchPattern(g, ctx, []row{{anchor.Var: candidate}}, pattern)
		if err != nil {
			return nil, err
		}
		if pattern.PathVar != "" {
			for index := range frames {
				frames[index].r[pattern.PathVar] = PathValue(append([]any(nil), frames[index].path...))
			}
		}
		rememberMatchPatternRelationships(frames)
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.MatchedRows += int64(len(frames))
		}
		for _, frame := range frames {
			key, valid := hashJoinGroupTuple(frame.r, joinVariables)
			if valid {
				byKey[key] = append(byKey[key], frame.r)
			}
		}
	}
	var output []row
	for _, input := range inputs {
		key, valid := hashJoinGroupTuple(input, joinVariables)
		var matches []row
		if valid {
			matches = byKey[key]
		}
		matched := false
		for _, right := range matches {
			merged, compatible := mergeHashJoinRows(input, right)
			if !compatible {
				continue
			}
			output = append(output, merged)
			matched = true
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.OptionalJoinMatchedRows++
			}
		}
		if !matched {
			nullExtended := cloneRow(input)
			nullUnboundPatternVars(nullExtended, pattern)
			output = append(output, nullExtended)
		}
	}
	return output, nil
}

func rowsHaveBoundNode(rows []row, variable string) bool {
	if len(rows) == 0 || variable == "" {
		return false
	}
	for _, input := range rows {
		node, ok := input[variable].(*graph.Node)
		if !ok || node == nil {
			return false
		}
	}
	return true
}

func rowsHaveBoundNodes(rows []row, variables []string) bool {
	if len(rows) == 0 || len(variables) == 0 {
		return false
	}
	for _, bindings := range rows {
		if _, ok := hashJoinNodeTuple(bindings, variables); !ok {
			return false
		}
	}
	return true
}

func mergeHashJoinRows(left, right row) (row, bool) {
	merged := cloneRow(left)
	for key, rightValue := range right {
		if key == matchUsedRelationshipsBinding {
			continue
		}
		if leftValue, exists := merged[key]; exists {
			if !hashJoinValuesEqual(leftValue, rightValue) {
				return nil, false
			}
			continue
		}
		merged[key] = rightValue
	}
	return merged, true
}

func hashJoinValuesEqual(left, right any) bool {
	switch leftValue := left.(type) {
	case *graph.Node:
		rightValue, ok := right.(*graph.Node)
		return ok && leftValue != nil && rightValue != nil && leftValue.ID == rightValue.ID
	case *graph.Relationship:
		rightValue, ok := right.(*graph.Relationship)
		return ok && leftValue != nil && rightValue != nil && leftValue.ID == rightValue.ID
	default:
		return reflect.DeepEqual(left, right)
	}
}

func sortMatchRowsByIndexOrder(rows []row, order *IndexOrder) error {
	if order == nil || len(rows) < 2 {
		return nil
	}
	properties := order.Properties
	if len(properties) == 0 && order.Property != "" {
		properties = []string{order.Property}
	}
	directions := indexOrderDirections(order)
	orderedIDs := orderedEntityIDPrefixForRows(rows, order.NodeIDOrder)
	for _, tieBreaker := range orderedIDs {
		directions = append(directions, tieBreaker.Desc)
	}
	values := make([][]any, len(rows))
	for rowIndex, bindings := range rows {
		entity := bindings[order.Variable]
		values[rowIndex] = make([]any, len(properties), len(properties)+len(orderedIDs))
		for propertyIndex, property := range properties {
			switch value := entity.(type) {
			case *graph.Node:
				values[rowIndex][propertyIndex] = value.Props[property]
			case *graph.Relationship:
				values[rowIndex][propertyIndex] = value.Props[property]
			default:
				return nil
			}
		}
		for _, tieBreaker := range orderedIDs {
			switch entity := bindings[tieBreaker.Variable].(type) {
			case *graph.Node:
				values[rowIndex] = append(values[rowIndex], entity.ID)
			case *graph.Relationship:
				values[rowIndex] = append(values[rowIndex], entity.ID)
			default:
				return nil
			}
		}
	}
	var sortErr error
	sort.SliceStable(rows, func(left, right int) bool {
		if sortErr != nil {
			return false
		}
		for propertyIndex := range properties {
			comparison, err := compareTotal(values[left][propertyIndex], values[right][propertyIndex])
			if err != nil {
				sortErr = err
				return false
			}
			if comparison != 0 {
				return comparison < 0 != directions[propertyIndex]
			}
		}
		return false
	})
	return sortErr
}

func orderedNodeIDPrefixForRows(rows []row, order []IndexOrderTieBreaker) []IndexOrderTieBreaker {
	if len(rows) == 0 {
		return nil
	}
	var prefix []IndexOrderTieBreaker
	for _, tieBreaker := range order {
		available := true
		for _, bindings := range rows {
			node, ok := bindings[tieBreaker.Variable].(*graph.Node)
			if !ok || node == nil {
				available = false
				break
			}
		}
		if !available {
			break
		}
		prefix = append(prefix, tieBreaker)
	}
	return prefix
}

func orderedEntityIDPrefixForRows(rows []row, order []IndexOrderTieBreaker) []IndexOrderTieBreaker {
	if len(rows) == 0 {
		return nil
	}
	var prefix []IndexOrderTieBreaker
	for _, tieBreaker := range order {
		available := true
		for _, bindings := range rows {
			switch entity := bindings[tieBreaker.Variable].(type) {
			case *graph.Node:
				available = available && !tieBreaker.Relationship && entity != nil
			case *graph.Relationship:
				available = available && tieBreaker.Relationship && entity != nil
			default:
				available = false
			}
			if !available {
				break
			}
		}
		if !available {
			break
		}
		prefix = append(prefix, tieBreaker)
	}
	return prefix
}

func orderedNodeIDTieBreakers(order []IndexOrderTieBreaker) []IndexOrderTieBreaker {
	var nodes []IndexOrderTieBreaker
	for _, tieBreaker := range order {
		if !tieBreaker.Relationship {
			nodes = append(nodes, tieBreaker)
		}
	}
	return nodes
}

func patternsAreIndependent(patterns []Pattern) bool {
	seen := map[string]bool{}
	for _, pattern := range patterns {
		for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
			if seen[name] {
				return false
			}
			seen[name] = true
		}
	}
	return len(patterns) > 1
}

func optionalMatchPatternsRows(g *graph.Graph, ctx *EvalCtx, inputs []row, patterns []Pattern, where Expr, repeatable bool, hits *[]MatchPatternHits) ([]row, error) {
	var out []row
	for _, input := range inputs {
		frames := []matchFrame{{r: cloneRow(input)}}
		for _, pattern := range patterns {
			measurement := MatchPatternHits{}
			var hitsBefore int64
			if hits != nil {
				ctx.matchPatternHits = &measurement
				if ctx.dbHits != nil {
					hitsBefore = ctx.dbHits.Load()
				}
			}
			ctx.repeatableElements = repeatable
			ctx.acyclic = pattern.PathMode == "ACYCLIC"
			previousOptionalExpandProfile := ctx.optionalExpandAdjacencyProfile
			ctx.optionalExpandAdjacencyProfile = hits != nil && optionalExpandAdjacencyProfileApplicable(framesToRows(frames), pattern)
			matched, err := matchPattern(g, ctx, framesToRows(frames), pattern)
			ctx.optionalExpandAdjacencyProfile = previousOptionalExpandProfile
			if err != nil {
				ctx.matchPatternHits = nil
				return nil, err
			}
			if pattern.PathVar != "" {
				for i := range matched {
					matched[i].r[pattern.PathVar] = PathValue(append([]any(nil), matched[i].path...))
				}
			}
			rememberMatchPatternRelationships(matched)
			if ctx.matchPatternHits != nil {
				measurement.MatchedRows += int64(len(matched))
				if ctx.dbHits != nil {
					total := ctx.dbHits.Load() - hitsBefore
					measurement.Other = max(int64(0), total-measurement.NodeScan-measurement.Expand)
				}
				*hits = append(*hits, measurement)
				ctx.matchPatternHits = nil
			}
			frames = matched
		}
		if where != nil {
			kept := make([]matchFrame, 0, len(frames))
			for _, frame := range frames {
				value, err := evalExpr(frame.r, ctx, where)
				if err != nil {
					return nil, err
				}
				matches, err := boolVal(value)
				if err != nil {
					return nil, err
				}
				if matches {
					kept = append(kept, frame)
				}
			}
			frames = kept
		}
		if len(frames) > 0 {
			out = append(out, framesToRows(frames)...)
			continue
		}
		optional := cloneRow(input)
		for _, pattern := range patterns {
			nullUnboundPatternVars(optional, pattern)
		}
		out = append(out, optional)
	}
	return out, nil
}

// optionalExpandAdjacencyProfileApplicable selects the bound, single-hop
// optional shape whose adjacency cursor work is collected inside expandRel.
func optionalExpandAdjacencyProfileApplicable(rows []row, pattern Pattern) bool {
	if len(rows) == 0 || len(pattern.Elements) != 3 {
		return false
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if !ok || start.Var == "" {
		return false
	}
	if _, ok := pattern.Elements[1].(RelElem); !ok {
		return false
	}
	for _, input := range rows {
		node, ok := input[start.Var].(*graph.Node)
		if !ok || node == nil {
			return false
		}
	}
	return true
}

func optionalSearchMatchRows(g *graph.Graph, ctx *EvalCtx, inputs []row, clause MatchClause, params Params) ([]row, error) {
	var out []row
	for _, input := range inputs {
		frames := []matchFrame{{r: cloneRow(input)}}
		for _, pattern := range clause.Patterns {
			var err error
			frames, err = matchPattern(g, ctx, framesToRows(frames), pattern)
			if err != nil {
				return nil, err
			}
			if pattern.PathVar != "" {
				for i := range frames {
					frames[i].r[pattern.PathVar] = PathValue(append([]any(nil), frames[i].path...))
				}
			}
			rememberMatchPatternRelationships(frames)
		}
		matched := make([]row, len(frames))
		for i := range frames {
			matched[i] = frames[i].r
		}
		searched, err := execSearch(g, ctx, matched, clause.Search, params)
		if err != nil {
			return nil, err
		}
		if clause.Where != nil {
			searched, err = execWhere(ctx, searched, clause.Where)
			if err != nil {
				return nil, err
			}
		}
		if len(searched) > 0 {
			out = append(out, searched...)
			continue
		}
		optional := cloneRow(input)
		for _, pattern := range clause.Patterns {
			nullUnboundPatternVars(optional, pattern)
			for _, element := range pattern.Elements {
				switch value := element.(type) {
				case NodeElem:
					if value.Var != "" {
						if _, alreadyBound := optional[value.Var]; !alreadyBound {
							optional[value.Var] = nil
						}
					}
				case RelElem:
					if value.Var != "" {
						if _, alreadyBound := optional[value.Var]; !alreadyBound {
							optional[value.Var] = nil
						}
					}
				}
			}
			if pattern.PathVar != "" {
				if _, alreadyBound := optional[pattern.PathVar]; !alreadyBound {
					optional[pattern.PathVar] = nil
				}
			}
		}
		if clause.Search.ScoreAlias != "" {
			optional[clause.Search.ScoreAlias] = nil
		}
		out = append(out, optional)
	}
	return stripMatchRelationshipState(out), nil
}

func nullUnboundPatternVars(bindings row, pattern Pattern) {
	if pattern.Prefix != nil {
		nullUnboundPatternVars(bindings, *pattern.Prefix)
	}
	if pattern.Quantified != nil {
		nullUnboundPatternVars(bindings, pattern.Quantified.Pattern)
	}
	if pattern.PathVar != "" {
		if _, bound := bindings[pattern.PathVar]; !bound {
			bindings[pattern.PathVar] = nil
		}
	}
	for _, element := range pattern.Elements {
		var name string
		switch value := element.(type) {
		case NodeElem:
			name = value.Var
		case RelElem:
			name = value.Var
		}
		if name != "" {
			if _, bound := bindings[name]; !bound {
				bindings[name] = nil
			}
		}
	}
}

func framesToRows(frames []matchFrame) []row {
	rows := make([]row, len(frames))
	for i := range frames {
		rows[i] = frames[i].r
	}
	return rows
}

func execWhere(ctx *EvalCtx, rows []row, expr Expr) ([]row, error) {
	previousFilterState := false
	if ctx != nil {
		previousFilterState = ctx.profileFilterEvaluation
		ctx.profileFilterEvaluation = true
		defer func() { ctx.profileFilterEvaluation = previousFilterState }()
	}
	var out []row
	for _, r := range rows {
		v, err := evalExpr(r, ctx, expr)
		if err != nil {
			return nil, err
		}
		b, err := boolVal(v)
		if err != nil {
			return nil, err
		}
		if b {
			out = append(out, r)
		}
	}
	return out, nil
}

// execCreate creates elements for each row, binding new variables.
