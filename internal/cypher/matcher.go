package cypher

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// matchFrame is one intermediate match: the variable bindings plus the
// concrete nodes/relationships traversed so far (for path construction).
type matchFrame struct {
	r                   row
	path                []any // alternating node, rel, node, ...
	deferredInlineWhere []Expr
}

// matchPattern expands each input row by matching a path pattern against the
// graph, producing all satisfying frames with concrete paths.
func matchPattern(g *graph.Graph, ctx *EvalCtx, rows []row, pat Pattern) ([]matchFrame, error) {
	if ctx != nil && ctx.inlinePatternScopeVars == nil {
		ctx.inlinePatternScopeVars = patternVariablesInScope(pat)
		defer func() { ctx.inlinePatternScopeVars = nil }()
	}
	if pat.PathSelector != "" {
		plain := pat
		plain.PathSelector = ""
		plain.PathSelectorCount = 0
		plain.PathSelectorCountExpr = nil
		var selected []matchFrame
		for _, input := range rows {
			count := pat.PathSelectorCount
			if pat.PathSelectorCountExpr != nil {
				value, err := evalExpr(input, ctx, pat.PathSelectorCountExpr)
				if err != nil {
					return nil, err
				}
				integer, ok := value.(int64)
				if !ok || integer < 1 || uint64(integer) > uint64(^uint(0)>>1) {
					return nil, fmt.Errorf("cypher: SHORTEST count must evaluate to a positive integer")
				}
				count = int(integer)
			}
			previousSelector, previousCount := ctx.pathSelector, ctx.pathSelectorCount
			previousBoundTarget, previousGraphShortest := ctx.pathSelectorBoundTarget, ctx.pathSelectorGraphShortest
			previousDeduplicate := ctx.pathSelectorDeduplicateShortest
			ctx.pathSelector, ctx.pathSelectorCount = pat.PathSelector, count
			ctx.pathSelectorBoundTarget, ctx.pathSelectorGraphShortest, ctx.pathSelectorDeduplicateShortest = pathSelectorSearchModes(pat, input, count)
			frames, err := func() ([]matchFrame, error) {
				defer func() {
					ctx.pathSelector, ctx.pathSelectorCount = previousSelector, previousCount
					ctx.pathSelectorBoundTarget, ctx.pathSelectorGraphShortest = previousBoundTarget, previousGraphShortest
					ctx.pathSelectorDeduplicateShortest = previousDeduplicate
				}()
				return matchPattern(g, ctx, []row{input}, plain)
			}()
			if err != nil {
				return nil, err
			}
			frames, err = filterDeferredInlinePatternPredicates(ctx, frames)
			if err != nil {
				return nil, err
			}
			selected = append(selected, selectPathFrames(frames, pat.PathSelector, count)...)
		}
		return selected, nil
	}
	if pat.Quantified != nil {
		return matchQuantifiedPattern(g, ctx, rows, pat)
	}
	if pat.Prefix != nil {
		prefixFrames, err := matchPattern(g, ctx, rows, *pat.Prefix)
		if err != nil {
			return nil, err
		}
		frames, err := matchPatternFromPathEndpoint(g, ctx, prefixFrames, pat)
		if err != nil {
			return nil, err
		}
		return filterDeferredInlinePatternPredicates(ctx, frames)
	}
	// A selected relationship-type scan must run before bound-pair expansion.
	// The planner can expose the former for a fixed one-hop pattern whose
	// endpoints were bound by an earlier MATCH; handling the bound pair first
	// would execute a different operator tree than EXPLAIN/PROFILE reports.
	if ctx != nil && ctx.allowRelationshipTypeScan && patternHasRepeatedSelfLoopVariable(pat) {
		input := make([]matchFrame, 0, len(rows))
		for _, r := range rows {
			input = append(input, matchFrame{r: r})
		}
		if frames, eligible, err := matchSingleRelationshipRangeIndexSeek(g, ctx, input, pat); eligible {
			if err != nil {
				return nil, err
			}
			return filterDeferredInlinePatternPredicates(ctx, frames)
		}
		if frames, eligible, err := matchSingleRelationshipTypeScan(g, ctx, input, pat); eligible {
			if err != nil {
				return nil, err
			}
			return filterDeferredInlinePatternPredicates(ctx, frames)
		}
	}
	if !ctx.matchingInteriorFixedPattern {
		if frames, handled, err := matchRequiredPathThroughBoundInteriorPair(g, ctx, rows, pat); err != nil || handled {
			return frames, err
		}
	}
	if !ctx.matchingInteriorFixedPattern && (!ctx.profilePlanExecution || ctx.plannerHashJoinScanVar != "") {
		if frames, handled, err := matchFromBoundInteriorFixedNode(g, ctx, rows, pat); err != nil || handled {
			return frames, err
		}
	}
	cur := make([]matchFrame, 0, len(rows))
	for _, r := range rows {
		cur = append(cur, matchFrame{r: r})
	}
	frames, err := matchPatternElements(g, ctx, cur, pat, 0)
	if err != nil {
		return nil, err
	}
	return filterDeferredInlinePatternPredicates(ctx, frames)
}

func matchFromBoundRelationshipTargetScan(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern) ([]matchFrame, bool, error) {
	if g == nil || ctx == nil || len(pattern.Elements) != 3 {
		return nil, false, nil
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || start.Var == "" || len(end.Labels) == 0 ||
		end.LabelExpr != nil || len(end.DynamicLabels) != 0 || end.Where != nil || len(end.Props) != 0 {
		return nil, false, nil
	}
	// This endpoint-pair optimization materializes candidate starts from label
	// scans. Preserve a usable node seek (including IN/membership) so execution
	// follows the selected plan and reports the corresponding expansion work.
	if len(rows) > 0 && plannerSchemaIndexAllowed(ctx, start.Var) && !ctx.scanHintRelationshipVars[relationship.Var] &&
		nodeHasUsableIndexAccessForRow(g, ctx, rows[0], start) {
		return nil, false, nil
	}
	var sources []*graph.Node
	var sourceRows []row
	sourceScannedRows := int64(0)
	seenSources := make(map[uint64]struct{}, len(rows))
	for _, input := range rows {
		source, ok := input[start.Var].(*graph.Node)
		if ok && source != nil {
			if !nodeMatchesStaticLabels(source, start.Labels) {
				continue
			}
			if _, duplicate := seenSources[source.ID]; !duplicate {
				seenSources[source.ID] = struct{}{}
				sources = append(sources, source)
			}
			sourceRows = append(sourceRows, input)
			continue
		}
		// In a fused MATCH such as MATCH (b:Companion)-[:R]->(:Target),
		// the initial row does not bind b yet. Materialize its static label
		// scan here so the runtime can still use the planned endpoint-pair
		// expansion instead of reverting to adjacency expansion.
		if len(start.Labels) == 0 || start.LabelExpr != nil || len(start.DynamicLabels) != 0 || start.Where != nil || len(start.Props) != 0 {
			return nil, false, nil
		}
		startIDs := g.NodesByLabel(start.Labels[0])
		for _, id := range startIDs {
			node := g.Node(id)
			if node == nil || !nodeMatchesStaticLabels(node, start.Labels) {
				continue
			}
			if _, duplicate := seenSources[node.ID]; !duplicate {
				seenSources[node.ID] = struct{}{}
				sources = append(sources, node)
			}
			bindings := cloneRow(input)
			bindings[start.Var] = node
			sourceRows = append(sourceRows, bindings)
			sourceScannedRows++
		}
	}
	ids := g.NodesByLabel(end.Labels[0])
	targets := make([]*graph.Node, 0, len(ids))
	for _, id := range ids {
		if target := g.Node(id); target != nil && nodeMatchesStaticLabels(target, end.Labels) {
			targets = append(targets, target)
		}
	}
	if ctx.profilePlanExecution && ctx.profileDependentMatchAfterWith && ctx.profileBoundRelationshipInputs[start.Var] {
		// The source variable was produced by an earlier relationship expansion.
		// In this fused dependent-MATCH shape the physical plan remains Expand(All);
		// endpoint-pair probing here would execute a different access path than the
		// one PROFILE is describing. Keep the selected adjacency expansion instead.
		return nil, false, nil
	}
	if !preferBoundRelationshipTargetLabelScanWithInputRows(pattern, sources, targets, g, ctx.boundedTargetLabelScanAfterLimit, float64(len(sourceRows))) {
		return nil, false, nil
	}
	probeSource := sources[0]
	probeType := relationship.Types[0]
	probeDirection := graph.Outgoing
	if relationship.Dir == DirIncoming {
		probeDirection = graph.Incoming
	}
	if _, indexed := g.RelationshipsBetweenNodes(probeSource.ID, targets[0].ID, probeDirection, probeType); !indexed {
		return nil, false, nil
	}
	if sourceScannedRows > 0 {
		ctx.recordDBHits(sourceScannedRows + 1) // candidate records plus label-token lookup
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.NodeRows += sourceScannedRows
			ctx.matchPatternHits.NodeScan += sourceScannedRows + 1
		}
	}
	if ctx != nil {
		// The token lookup and each candidate entity are the work of the
		// independent NodeByLabelScan branch in the selected plan.
		ctx.recordDBHits(1)
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.NodeScan++
			ctx.matchPatternHits.BoundTargetLabelDBHits++
		}
	}
	for range targets {
		if ctx != nil {
			ctx.recordDBHits(1)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.NodeRows++
				ctx.matchPatternHits.BoundTargetLabelRows++
				ctx.matchPatternHits.NodeScan++
				ctx.matchPatternHits.BoundTargetLabelDBHits++
			}
		}
	}
	var frames []matchFrame
	type endpointPair struct {
		source uint64
		target uint64
	}
	probedPairs := make(map[endpointPair][]*graph.Relationship, len(sources)*len(targets))
	for _, input := range sourceRows {
		source := input[start.Var].(*graph.Node)
		for _, target := range targets {
			if err := ctx.checkCancelled(); err != nil {
				return nil, true, err
			}
			pair := endpointPair{source: source.ID, target: target.ID}
			relationships, probed := probedPairs[pair]
			if !probed {
				seenRelationships := make(map[uint64]struct{})
				for _, typ := range relationship.Types {
					candidates, _ := g.RelationshipsBetweenNodes(source.ID, target.ID, probeDirection, typ)
					for _, candidate := range candidates {
						if candidate != nil {
							if _, duplicate := seenRelationships[candidate.ID]; !duplicate {
								seenRelationships[candidate.ID] = struct{}{}
								relationships = append(relationships, candidate)
							}
						}
					}
				}
				probedPairs[pair] = relationships
			}
			// PROFILE accounts for the logical endpoint-pair probe per input
			// row, including duplicate rows, even when the relationship list
			// can be reused from the local result cache.
			hits := int64(1 + len(relationships))
			ctx.recordDBHits(hits)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.Expand += hits
				if ctx.matchPatternHits.RelationshipExpansions == nil {
					ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
				}
				measurement := ctx.matchPatternHits.RelationshipExpansions[1]
				measurement.DBHits += hits
				ctx.matchPatternHits.BoundTargetExpandDBHits += hits
				ctx.matchPatternHits.RelationshipExpansions[1] = measurement
			}
			if ctx.matchPatternHits != nil {
				if ctx.matchPatternHits.RelationshipExpansions == nil {
					ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
				}
				measurement := ctx.matchPatternHits.RelationshipExpansions[1]
				measurement.InputRows++
				measurement.Rows += int64(len(relationships))
				if len(relationships) != 0 {
					measurement.MatchedInputRows++
				}
				ctx.matchPatternHits.RelationshipExpansions[1] = measurement
			}
			for _, matched := range relationships {
				bindings := cloneRow(input)
				if end.Var != "" {
					bindings[end.Var] = target
				}
				frames = append(frames, matchFrame{r: bindings, path: []any{source, matched, target}})
			}
		}
	}
	return frames, true, nil
}

func patternVariablesInScope(pattern Pattern) map[string]bool {
	variables := make(map[string]bool)
	if pattern.Prefix != nil {
		for name := range patternVariablesInScope(*pattern.Prefix) {
			variables[name] = true
		}
	}
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			if value.Var != "" {
				variables[value.Var] = true
			}
		case RelElem:
			if value.Var != "" {
				variables[value.Var] = true
			}
		}
	}
	return variables
}

func inlinePredicateHasUnboundPatternVariable(bindings row, ctx *EvalCtx, expression Expr) bool {
	if ctx == nil || len(ctx.inlinePatternScopeVars) == 0 || expression == nil {
		return false
	}
	for name := range referencedVariables(expression) {
		if !ctx.inlinePatternScopeVars[name] {
			continue
		}
		if _, exists := bindings[name]; !exists {
			return true
		}
	}
	return false
}

func filterDeferredInlinePatternPredicates(ctx *EvalCtx, frames []matchFrame) ([]matchFrame, error) {
	if len(frames) == 0 {
		return frames, nil
	}
	filtered := frames[:0]
	for _, frame := range frames {
		matches := true
		for _, predicate := range frame.deferredInlineWhere {
			matched, err := evalInlinePatternPredicate(frame.r, ctx, predicate)
			if err != nil {
				return nil, err
			}
			if !matched {
				matches = false
				break
			}
		}
		if matches {
			filtered = append(filtered, frame)
		}
	}
	return filtered, nil
}

func nodeInlinePredicateIsDeferred(bindings row, ctx *EvalCtx, node NodeElem, candidate *graph.Node) bool {
	if node.Where == nil {
		return false
	}
	if node.Var != "" {
		bindings = cloneRow(bindings)
		bindings[node.Var] = candidate
	}
	return inlinePredicateHasUnboundPatternVariable(bindings, ctx, node.Where)
}

func relationshipInlinePredicateIsDeferred(bindings row, ctx *EvalCtx, relationship RelElem, candidate *graph.Relationship) bool {
	if relationship.Where == nil {
		return false
	}
	if relationship.Var != "" {
		bindings = cloneRow(bindings)
		bindings[relationship.Var] = candidate
	}
	return inlinePredicateHasUnboundPatternVariable(bindings, ctx, relationship.Where)
}

// matchFixedPathByInteriorHashJoin executes a fixed path by independently
// matching branches split at the hinted interior node. The planner hint gate
// excludes correlated scopes, inline predicates, and repeated named bindings.
func matchFixedPathByInteriorHashJoin(g *graph.Graph, ctx *EvalCtx, inputs []row, pattern Pattern, joinVariable string) ([]matchFrame, bool, error) {
	if g == nil || ctx == nil || joinVariable == "" {
		return nil, false, nil
	}
	anchorIndex := fixedPathHashJoinAnchorIndex(pattern, joinVariable)
	if anchorIndex < 0 {
		return nil, false, nil
	}
	if len(inputs) == 0 {
		return nil, true, nil
	}
	if len(inputs) != 1 || len(inputs[0]) != 0 {
		return nil, false, nil
	}
	for _, input := range inputs {
		for _, element := range pattern.Elements {
			name := ""
			switch value := element.(type) {
			case NodeElem:
				name = value.Var
			case RelElem:
				name = value.Var
			}
			if name != "" {
				if _, alreadyBound := input[name]; alreadyBound {
					return nil, false, nil
				}
			}
		}
	}

	left := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchorIndex+1]...)}
	left = reverseFixedPattern(left)
	right := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchorIndex:]...)}
	previousGuard := ctx.matchingInteriorFixedPattern
	ctx.matchingInteriorFixedPattern = true
	defer func() { ctx.matchingInteriorFixedPattern = previousGuard }()
	previousIndexes := ctx.matchPatternRelationshipIndexes
	defer func() { ctx.matchPatternRelationshipIndexes = previousIndexes }()

	leftRelationshipIndexes := make(map[int]int, anchorIndex/2)
	for index, originalIndex := 1, anchorIndex-1; index < len(left.Elements); index, originalIndex = index+2, originalIndex-2 {
		leftRelationshipIndexes[index] = originalIndex
	}
	ctx.matchPatternRelationshipIndexes = leftRelationshipIndexes
	leftFrames, err := matchPattern(g, ctx, []row{{}}, left)
	if err != nil {
		return nil, true, err
	}
	rightRelationshipIndexes := make(map[int]int, (len(pattern.Elements)-anchorIndex)/2)
	for index, originalIndex := 1, anchorIndex+1; index < len(right.Elements); index, originalIndex = index+2, originalIndex+2 {
		rightRelationshipIndexes[index] = originalIndex
	}
	ctx.matchPatternRelationshipIndexes = rightRelationshipIndexes
	rightFrames, err := matchPattern(g, ctx, []row{{}}, right)
	if err != nil {
		return nil, true, err
	}

	byAnchor := make(map[uint64][]matchFrame, len(rightFrames))
	for _, frame := range rightFrames {
		node, ok := frame.r[joinVariable].(*graph.Node)
		if ok && node != nil {
			byAnchor[node.ID] = append(byAnchor[node.ID], frame)
		}
	}
	var output []matchFrame
	for _, input := range inputs {
		for _, leftFrame := range leftFrames {
			node, ok := leftFrame.r[joinVariable].(*graph.Node)
			if !ok || node == nil {
				continue
			}
			for _, rightFrame := range byAnchor[node.ID] {
				if !ctx.repeatableElements && fixedPathSegmentsShareRelationship(leftFrame.path, rightFrame.path) {
					continue
				}
				merged, compatible := mergeHashJoinRows(input, leftFrame.r)
				if !compatible {
					continue
				}
				merged, compatible = mergeHashJoinRows(merged, rightFrame.r)
				if !compatible {
					continue
				}
				output = append(output, matchFrame{r: merged})
			}
		}
	}
	if ctx.matchPatternHits != nil {
		ctx.matchPatternHits.MatchedRows += int64(len(output))
	}
	return output, true, nil
}

// matchRequiredPathThroughBoundInteriorPair applies the same anchor-outward
// traversal used by OPTIONAL MATCH to required patterns when every input has
// the supported adjacent pair of bound interior nodes. It preflights all rows
// before doing work so mixed scopes fall back without double-counting PROFILE.
func matchRequiredPathThroughBoundInteriorPair(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern) ([]matchFrame, bool, error) {
	if g == nil || ctx == nil || len(rows) == 0 || !fixedPathSupportsInteriorPair(pattern) {
		return nil, false, nil
	}
	for _, input := range rows {
		if _, ok := boundAdjacentInteriorAnchorPair(input, pattern); !ok {
			return nil, false, nil
		}
	}
	var output []matchFrame
	for _, input := range rows {
		// The full pattern and all row bindings were preflighted above, so the
		// per-row helper cannot decline this shape after profile work begins.
		frames, _, err := matchPathThroughBoundInteriorPair(g, ctx, input, pattern)
		if err != nil {
			return nil, true, err
		}
		output = append(output, frames...)
	}
	return output, true, nil
}

func fixedPathSupportsInteriorPair(pattern Pattern) bool {
	if pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.PathSelectorCount != 0 || pattern.PathSelectorCountExpr != nil || pattern.Prefix != nil ||
		pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) < 7 || len(pattern.Elements)%2 == 0 {
		return false
	}
	for index, element := range pattern.Elements {
		if index%2 == 0 {
			node, ok := element.(NodeElem)
			if !ok || node.DynamicLabels != nil || node.LabelExpr != nil || !matchPropertyMapIsStable(node.Props) || node.Where != nil {
				return false
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || relationship.VarLength || len(relationship.DynamicTypes) != 0 || !matchPropertyMapIsStable(relationship.Props) || relationship.Where != nil {
			return false
		}
	}
	return true
}

func boundAdjacentInteriorAnchorPair(input row, pattern Pattern) ([]int, bool) {
	var boundAnchors []int
	for index := 0; index < len(pattern.Elements); index += 2 {
		node, ok := pattern.Elements[index].(NodeElem)
		if !ok || node.Var == "" {
			continue
		}
		boundNode, bound := input[node.Var].(*graph.Node)
		if bound && boundNode != nil && !boundNode.Deleted {
			boundAnchors = append(boundAnchors, index)
		}
	}
	// A row may bind more than two nodes in the path. The specialized matcher
	// only needs one adjacent interior pair: the remaining bound nodes stay in
	// the input row and are honored by the left/right pattern expansions.
	for index := 0; index+1 < len(boundAnchors); index++ {
		first, second := boundAnchors[index], boundAnchors[index+1]
		if first >= 2 && second == first+2 && second+2 < len(pattern.Elements) {
			return []int{first, second}, true
		}
	}
	return nil, false
}

// matchPathThroughBoundInteriorPair expands a fixed path outward from two
// adjacent bound interior nodes. It follows the planner's data-informed branch
// order, so the selected endpoint arm is repeated only when the displayed
// operator tree places it on the inner side of the join.
func matchPathThroughBoundInteriorPair(g *graph.Graph, ctx *EvalCtx, input row, pattern Pattern) ([]matchFrame, bool, error) {
	if g == nil || ctx == nil || !fixedPathSupportsInteriorPair(pattern) {
		return nil, false, nil
	}
	boundAnchors, ok := boundAdjacentInteriorAnchorPair(input, pattern)
	if !ok {
		return nil, false, nil
	}
	anchor := boundAnchors[0]

	leftPattern := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchor+1]...)}
	leftPattern = reverseFixedPattern(leftPattern)
	middlePattern := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchor:anchor+3]...)}
	rightPattern := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchor+2:]...)}
	previousGuard := ctx.matchingInteriorFixedPattern
	ctx.matchingInteriorFixedPattern = true
	defer func() { ctx.matchingInteriorFixedPattern = previousGuard }()
	previousIndexes := ctx.matchPatternRelationshipIndexes
	defer func() { ctx.matchPatternRelationshipIndexes = previousIndexes }()

	ctx.matchPatternRelationshipIndexes = make(map[int]int, anchor/2)
	for index := 1; index < len(leftPattern.Elements); index += 2 {
		ctx.matchPatternRelationshipIndexes[index] = anchor - index
	}
	var output []matchFrame
	appendJoinedFrames := func(leftFrame, rightFrame matchFrame, middleFrames []matchFrame) {
		if !ctx.repeatableElements && fixedPathSegmentsShareRelationship(leftFrame.path, rightFrame.path) {
			return
		}
		merged, compatible := mergeHashJoinRows(leftFrame.r, rightFrame.r)
		if !compatible {
			return
		}
		for _, middleFrame := range middleFrames {
			if !ctx.repeatableElements && (fixedPathSegmentsShareRelationship(leftFrame.path, middleFrame.path) ||
				fixedPathSegmentsShareRelationship(middleFrame.path, rightFrame.path)) {
				continue
			}
			joined, compatible := mergeHashJoinRows(merged, middleFrame.r)
			if !compatible {
				continue
			}
			path := make([]any, 0, len(leftFrame.path)+len(middleFrame.path)+len(rightFrame.path)-2)
			for index := len(leftFrame.path) - 1; index >= 0; index-- {
				path = append(path, leftFrame.path[index])
			}
			path = append(path, middleFrame.path[1:]...)
			path = append(path, rightFrame.path[1:]...)
			output = append(output, matchFrame{r: joined, path: path})
		}
	}
	joinFrames := func(leftFrame, rightFrame matchFrame) error {
		merged, compatible := mergeHashJoinRows(leftFrame.r, rightFrame.r)
		if !compatible {
			return nil
		}
		ctx.matchPatternRelationshipIndexes = map[int]int{1: anchor + 1}
		middleFrames, err := matchPattern(g, ctx, []row{merged}, middlePattern)
		if err != nil {
			return err
		}
		appendJoinedFrames(leftFrame, rightFrame, middleFrames)
		return nil
	}
	matchLeft := func(bindings row) ([]matchFrame, error) {
		ctx.matchPatternRelationshipIndexes = make(map[int]int, anchor/2)
		for index := 1; index < len(leftPattern.Elements); index += 2 {
			ctx.matchPatternRelationshipIndexes[index] = anchor - index
		}
		return matchPattern(g, ctx, []row{bindings}, leftPattern)
	}
	matchRight := func(bindings row) ([]matchFrame, error) {
		// Split at already-bound interior nodes so the PROFILE plan can choose
		// an order for these independently anchored path segments.
		chunkEnds := make([]int, 0, len(rightPattern.Elements)/2)
		for index := 2; index < len(rightPattern.Elements)-1; index += 2 {
			node, ok := rightPattern.Elements[index].(NodeElem)
			if !ok || node.Var == "" {
				continue
			}
			boundNode, bound := bindings[node.Var].(*graph.Node)
			if bound && boundNode != nil && !boundNode.Deleted {
				chunkEnds = append(chunkEnds, index)
			}
		}
		lastIndex := len(rightPattern.Elements) - 1
		if len(chunkEnds) == 0 || chunkEnds[len(chunkEnds)-1] != lastIndex {
			chunkEnds = append(chunkEnds, lastIndex)
		}
		type rightChunk struct {
			start, end int
			pattern    Pattern
		}
		chunks := make([]rightChunk, 0, len(chunkEnds))
		start := 0
		for _, end := range chunkEnds {
			chunks = append(chunks, rightChunk{
				start: start,
				end:   end,
				pattern: Pattern{Elements: append([]PatternElem(nil), rightPattern.Elements[start:end+1]...),
					PathVar: rightPattern.PathVar, PathMode: rightPattern.PathMode, PathSelector: rightPattern.PathSelector,
					PathSelectorCount: rightPattern.PathSelectorCount, PathSelectorCountExpr: rightPattern.PathSelectorCountExpr},
			})
			start = end
		}
		if rightPattern.PathVar != "" || rightPattern.PathMode != "" || rightPattern.PathSelector != "" ||
			rightPattern.PathSelectorCount != 0 || rightPattern.PathSelectorCountExpr != nil || len(chunks) < 2 {
			ctx.matchPatternRelationshipIndexes = make(map[int]int, (len(rightPattern.Elements)-1)/2)
			for index := 1; index < len(rightPattern.Elements); index += 2 {
				ctx.matchPatternRelationshipIndexes[index] = anchor + 2 + index
			}
			return matchPattern(g, ctx, []row{bindings}, rightPattern)
		}
		chunkOrder := make([]int, len(chunks))
		for index := range chunkOrder {
			chunkOrder[index] = index
		}
		chunkRank := func(chunkIndex int) (int, bool) {
			chunk := chunks[chunkIndex]
			rank, found := 0, false
			for index := 1; index < len(chunk.pattern.Elements); index += 2 {
				originalIndex := anchor + 2 + chunk.start + index
				if value, ok := ctx.interiorRelationshipRanks[originalIndex]; ok && (!found || value > rank) {
					rank, found = value, true
				}
			}
			return rank, found
		}
		hasPlanRanks := false
		for index := range chunkOrder {
			if _, found := chunkRank(index); found {
				hasPlanRanks = true
				break
			}
		}
		sort.SliceStable(chunkOrder, func(left, right int) bool {
			if hasPlanRanks {
				leftRank, leftFound := chunkRank(chunkOrder[left])
				rightRank, rightFound := chunkRank(chunkOrder[right])
				if leftFound && rightFound && leftRank != rightRank {
					return leftRank > rightRank
				}
			}
			return chunkOrder[left] > chunkOrder[right]
		})
		type partialRight struct {
			bindings row
			paths    [][]any
		}
		partials := []partialRight{{bindings: bindings, paths: make([][]any, len(chunks))}}
		for _, chunkIndex := range chunkOrder {
			chunk := chunks[chunkIndex]
			next := make([]partialRight, 0, len(partials))
			for _, partial := range partials {
				ctx.matchPatternRelationshipIndexes = make(map[int]int, (len(chunk.pattern.Elements)-1)/2)
				for index := 1; index < len(chunk.pattern.Elements); index += 2 {
					ctx.matchPatternRelationshipIndexes[index] = anchor + 2 + chunk.start + index
				}
				frames, err := matchPattern(g, ctx, []row{partial.bindings}, chunk.pattern)
				if err != nil {
					return nil, err
				}
				for _, frame := range frames {
					if !ctx.repeatableElements {
						sharesRelationship := false
						for _, existingPath := range partial.paths {
							if len(existingPath) == 0 {
								continue
							}
							if fixedPathSegmentsShareRelationship(existingPath, frame.path) {
								sharesRelationship = true
								break
							}
						}
						if sharesRelationship {
							continue
						}
					}
					merged, compatible := mergeHashJoinRows(partial.bindings, frame.r)
					if !compatible {
						continue
					}
					paths := append([][]any(nil), partial.paths...)
					paths[chunkIndex] = frame.path
					next = append(next, partialRight{bindings: merged, paths: paths})
				}
			}
			partials = next
		}
		frames := make([]matchFrame, 0, len(partials))
		for _, partial := range partials {
			var path []any
			for _, chunkPath := range partial.paths {
				if len(path) == 0 {
					path = append(path, chunkPath...)
					continue
				}
				path = append(path, chunkPath[1:]...)
			}
			frames = append(frames, matchFrame{r: partial.bindings, path: path})
		}
		return frames, nil
	}
	matchMiddle := func(bindings row) ([]matchFrame, error) {
		ctx.matchPatternRelationshipIndexes = map[int]int{1: anchor + 1}
		return matchPattern(g, ctx, []row{bindings}, middlePattern)
	}
	reuseMiddleFrames := boundInteriorNodeCount(input, pattern) >= 3
	if reuseMiddleFrames && len(ctx.interiorRelationshipRanks) != 0 {
		middleRank, ranked := ctx.interiorRelationshipRanks[anchor+1]
		if ranked {
			// An inner Expand(Into) can be shared by endpoint arms. If another
			// relationship whose endpoints are already bound appears below it in
			// preorder, that join feeds rows into the middle operator at runtime
			// and Neo4j executes the middle probe for each such row instead.
			for index := 1; index+1 < len(pattern.Elements); index += 2 {
				if index == anchor+1 {
					continue
				}
				leftNode, leftOK := pattern.Elements[index-1].(NodeElem)
				rightNode, rightOK := pattern.Elements[index+1].(NodeElem)
				if !leftOK || !rightOK || leftNode.Var == "" || rightNode.Var == "" {
					continue
				}
				_, leftBound := input[leftNode.Var].(*graph.Node)
				_, rightBound := input[rightNode.Var].(*graph.Node)
				if !leftBound || !rightBound {
					continue
				}
				if rank, ok := ctx.interiorRelationshipRanks[index]; ok && rank > middleRank {
					reuseMiddleFrames = false
					break
				}
			}
		}
	}
	appendCombined := func(leftFrame, middleFrame, rightFrame matchFrame) {
		if !ctx.repeatableElements && (fixedPathSegmentsShareRelationship(leftFrame.path, middleFrame.path) ||
			fixedPathSegmentsShareRelationship(middleFrame.path, rightFrame.path)) {
			return
		}
		merged, compatible := mergeHashJoinRows(leftFrame.r, middleFrame.r)
		if !compatible {
			return
		}
		merged, compatible = mergeHashJoinRows(merged, rightFrame.r)
		if !compatible {
			return
		}
		path := make([]any, 0, len(leftFrame.path)+len(middleFrame.path)+len(rightFrame.path)-2)
		for index := len(leftFrame.path) - 1; index >= 0; index-- {
			path = append(path, leftFrame.path[index])
		}
		path = append(path, middleFrame.path[1:]...)
		path = append(path, rightFrame.path[1:]...)
		output = append(output, matchFrame{r: merged, path: path})
	}
	if ctx.interiorMiddleBetweenEndpoints && !ctx.interiorMiddleFirst {
		if ctx.interiorMiddlePrefixFirst {
			leftFrames, err := matchLeft(input)
			if err != nil {
				return nil, true, err
			}
			for _, leftFrame := range leftFrames {
				middleFrames, err := matchMiddle(leftFrame.r)
				if err != nil {
					return nil, true, err
				}
				for _, middleFrame := range middleFrames {
					rightFrames, err := matchRight(middleFrame.r)
					if err != nil {
						return nil, true, err
					}
					for _, rightFrame := range rightFrames {
						appendCombined(leftFrame, middleFrame, rightFrame)
					}
				}
			}
		} else {
			rightFrames, err := matchRight(input)
			if err != nil {
				return nil, true, err
			}
			if reuseMiddleFrames {
				// With additional interior anchors, one bound-pair probe is shared
				// by the independently expanded arms for this input row.
				middleFrames, err := matchMiddle(input)
				if err != nil {
					return nil, true, err
				}
				for _, rightFrame := range rightFrames {
					for _, middleFrame := range middleFrames {
						bindings, compatible := mergeHashJoinRows(middleFrame.r, rightFrame.r)
						if !compatible {
							continue
						}
						leftFrames, err := matchLeft(bindings)
						if err != nil {
							return nil, true, err
						}
						for _, leftFrame := range leftFrames {
							appendCombined(leftFrame, middleFrame, rightFrame)
						}
					}
				}
			} else {
				// For the two-anchor plan, the displayed suffix frames are the
				// correlated input to Expand(Into); preserve one probe per frame.
				for _, rightFrame := range rightFrames {
					middleFrames, err := matchMiddle(rightFrame.r)
					if err != nil {
						return nil, true, err
					}
					for _, middleFrame := range middleFrames {
						leftFrames, err := matchLeft(middleFrame.r)
						if err != nil {
							return nil, true, err
						}
						for _, leftFrame := range leftFrames {
							appendCombined(leftFrame, middleFrame, rightFrame)
						}
					}
				}
			}
		}
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.MatchedRows += int64(len(output))
		}
		return output, true, nil
	}
	if ctx.interiorMiddleFirst {
		middleFrames, err := matchMiddle(input)
		if err != nil {
			return nil, true, err
		}
		for _, middleFrame := range middleFrames {
			leftFrames, err := matchLeft(middleFrame.r)
			if err != nil {
				return nil, true, err
			}
			rightFrames, err := matchRight(middleFrame.r)
			if err != nil {
				return nil, true, err
			}
			for _, leftFrame := range leftFrames {
				for _, rightFrame := range rightFrames {
					appendCombined(leftFrame, middleFrame, rightFrame)
				}
			}
		}
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.MatchedRows += int64(len(output))
		}
		return output, true, nil
	}
	// The plan is assembled bottom-up; the first appended endpoint becomes the
	// inner input. Runtime traversal starts from the opposite endpoint arm.
	if ctx.interiorPrefixFirstSet && ctx.interiorPrefixFirst {
		rightFrames, err := matchRight(input)
		if err != nil {
			return nil, true, err
		}
		if boundInteriorNodeCount(input, pattern) >= 3 {
			// With three or more bound anchors, the plan's interleaved
			// Expand(Into) joins produce the suffix input independently of the
			// endpoint prefix. Evaluate that prefix once per correlated row,
			// rather than once for every fan-out result from the suffix.
			leftFrames, err := matchLeft(input)
			if err != nil {
				return nil, true, err
			}
			if reuseMiddleFrames {
				middleFrames, err := matchMiddle(input)
				if err != nil {
					return nil, true, err
				}
				for _, rightFrame := range rightFrames {
					for _, leftFrame := range leftFrames {
						appendJoinedFrames(leftFrame, rightFrame, middleFrames)
					}
				}
			} else {
				for _, rightFrame := range rightFrames {
					for _, leftFrame := range leftFrames {
						if err := joinFrames(leftFrame, rightFrame); err != nil {
							return nil, true, err
						}
					}
				}
			}
		} else {
			for _, rightFrame := range rightFrames {
				leftFrames, err := matchLeft(input)
				if err != nil {
					return nil, true, err
				}
				for _, leftFrame := range leftFrames {
					if err := joinFrames(leftFrame, rightFrame); err != nil {
						return nil, true, err
					}
				}
			}
		}
	} else {
		leftFrames, err := matchLeft(input)
		if err != nil {
			return nil, true, err
		}
		if boundInteriorNodeCount(input, pattern) >= 3 {
			// Multi-anchor plans may join the two endpoint arms around the
			// already-bound interior pair. Reuse that pair's Expand(Into) result
			// per input row rather than evaluating it for every arm combination.
			var middleFrames []matchFrame
			if reuseMiddleFrames {
				middleFrames, err = matchMiddle(input)
				if err != nil {
					return nil, true, err
				}
			}
			for _, leftFrame := range leftFrames {
				rightFrames, err := matchRight(leftFrame.r)
				if err != nil {
					return nil, true, err
				}
				for _, rightFrame := range rightFrames {
					if reuseMiddleFrames {
						appendJoinedFrames(leftFrame, rightFrame, middleFrames)
					} else if err := joinFrames(leftFrame, rightFrame); err != nil {
						return nil, true, err
					}
				}
			}
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.MatchedRows += int64(len(output))
			}
			return output, true, nil
		}
		for _, leftFrame := range leftFrames {
			rightFrames, err := matchRight(leftFrame.r)
			if err != nil {
				return nil, true, err
			}
			for _, rightFrame := range rightFrames {
				if err := joinFrames(leftFrame, rightFrame); err != nil {
					return nil, true, err
				}
			}
		}
	}
	if ctx.matchPatternHits != nil {
		ctx.matchPatternHits.MatchedRows += int64(len(output))
	}
	return output, true, nil
}

// matchFromBoundInteriorFixedNode executes a conservative subset of fixed
// paths from an already-bound interior node. It permits property maps made
// only from literals and parameters, but excludes predicates and computed
// expressions whose scope or error order could change across path segments.
func matchFromBoundInteriorFixedNode(g *graph.Graph, ctx *EvalCtx, rows []row, pattern Pattern) ([]matchFrame, bool, error) {
	if len(rows) == 0 || pattern.PathVar != "" || pattern.PathMode != "" || pattern.PathSelector != "" ||
		pattern.PathSelectorCount != 0 || pattern.PathSelectorCountExpr != nil || pattern.Prefix != nil ||
		pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) < 5 || len(pattern.Elements)%2 == 0 {
		return nil, false, nil
	}
	for index, element := range pattern.Elements {
		if index%2 == 0 {
			node, ok := element.(NodeElem)
			if !ok || node.DynamicLabels != nil || node.LabelExpr != nil || !matchPropertyMapIsStable(node.Props) || node.Where != nil {
				return nil, false, nil
			}
			continue
		}
		relationship, ok := element.(RelElem)
		if !ok || relationship.VarLength || len(relationship.DynamicTypes) != 0 || !matchPropertyMapIsStable(relationship.Props) || relationship.Where != nil {
			return nil, false, nil
		}
	}

	// Keep this as an all-rows optimization. A mixed scope (some rows bound,
	// others not) uses the ordinary matcher so its row and error semantics are
	// uniform.
	anchors := make([]int, len(rows))
	for rowIndex, bindings := range rows {
		anchor := -1
		bestRadius := len(pattern.Elements)
		for index := 2; index < len(pattern.Elements)-2; index += 2 {
			node := pattern.Elements[index].(NodeElem)
			if node.Var == "" {
				continue
			}
			if ctx.plannerHashJoinScanVar != "" && node.Var != ctx.plannerHashJoinScanVar {
				continue
			}
			if _, bound := bindings[node.Var].(*graph.Node); !bound {
				continue
			}
			radius := max(index, len(pattern.Elements)-1-index)
			if radius < bestRadius {
				anchor, bestRadius = index, radius
			}
		}
		if anchor < 0 {
			return nil, false, nil
		}
		anchors[rowIndex] = anchor
	}

	previousGuard := ctx.matchingInteriorFixedPattern
	ctx.matchingInteriorFixedPattern = true
	defer func() { ctx.matchingInteriorFixedPattern = previousGuard }()
	previousIndexes := ctx.matchPatternRelationshipIndexes
	defer func() { ctx.matchPatternRelationshipIndexes = previousIndexes }()

	var output []matchFrame
	for rowIndex, bindings := range rows {
		anchor := anchors[rowIndex]
		leftPattern := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[:anchor+1]...)}
		leftPattern = reverseFixedPattern(leftPattern)
		rightPattern := Pattern{Elements: append([]PatternElem(nil), pattern.Elements[anchor:]...)}
		ctx.matchPatternRelationshipIndexes = make(map[int]int, anchor/2)
		for segmentIndex := 1; segmentIndex < len(leftPattern.Elements); segmentIndex += 2 {
			ctx.matchPatternRelationshipIndexes[segmentIndex] = anchor - segmentIndex
		}
		leftFrames, err := matchPattern(g, ctx, []row{bindings}, leftPattern)
		if err != nil {
			return nil, true, err
		}
		for _, leftFrame := range leftFrames {
			ctx.matchPatternRelationshipIndexes = make(map[int]int, (len(pattern.Elements)-anchor)/2)
			for segmentIndex := 1; segmentIndex < len(rightPattern.Elements); segmentIndex += 2 {
				ctx.matchPatternRelationshipIndexes[segmentIndex] = anchor + segmentIndex
			}
			rightFrames, err := matchPattern(g, ctx, []row{leftFrame.r}, rightPattern)
			if err != nil {
				return nil, true, err
			}
			for _, rightFrame := range rightFrames {
				merged, compatible := mergeHashJoinRows(leftFrame.r, rightFrame.r)
				if !compatible || (!ctx.repeatableElements && fixedPathSegmentsShareRelationship(leftFrame.path, rightFrame.path)) {
					continue
				}
				path := make([]any, 0, len(leftFrame.path)+len(rightFrame.path)-1)
				for index := len(leftFrame.path) - 1; index >= 0; index-- {
					path = append(path, leftFrame.path[index])
				}
				path = append(path, rightFrame.path[1:]...)
				output = append(output, matchFrame{r: merged, path: path})
			}
		}
	}
	return output, true, nil
}

func matchPropertyMapIsStable(properties map[string]Expr) bool {
	for _, expression := range properties {
		switch expression.(type) {
		case LitExpr, ParamExpr:
		default:
			return false
		}
	}
	return true
}

func fixedPathSegmentsShareRelationship(left, right []any) bool {
	seen := make(map[uint64]struct{}, len(left)/2)
	for _, element := range left {
		if relationship, ok := element.(*graph.Relationship); ok {
			seen[relationship.ID] = struct{}{}
		}
	}
	for _, element := range right {
		if relationship, ok := element.(*graph.Relationship); ok {
			if _, exists := seen[relationship.ID]; exists {
				return true
			}
		}
	}
	return false
}

func pathSelectorSearchModes(pattern Pattern, input row, count int) (boundTarget, graphShortest, deduplicate bool) {
	if pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil || len(pattern.Elements) != 3 {
		return false, false, false
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	if !ok || !relationship.VarLength {
		return false, false, false
	}
	if relationship.Var != "" {
		if _, exactSequence := input[relationship.Var].([]any); exactSequence {
			return false, false, false
		}
	}
	target, ok := pattern.Elements[2].(NodeElem)
	if !ok || target.Var == "" {
		return false, false, false
	}
	_, boundTarget = input[target.Var].(*graph.Node)
	if boundTarget {
		return true, false, false
	}
	if target.Where != nil {
		return false, false, false
	}
	minHops := relationship.MinHops
	if minHops < 0 {
		minHops = 1
	}
	graphShortest = count == 1 && minHops <= 1 && (pattern.PathSelector == "ANY" || pattern.PathSelector == "ANY_SHORTEST" || pattern.PathSelector == "SHORTEST" || pattern.PathSelector == "ALL_SHORTEST" || pattern.PathSelector == "SHORTEST_GROUPS")
	deduplicate = graphShortest && pattern.PathSelector != "ALL_SHORTEST" && pattern.PathSelector != "SHORTEST_GROUPS"
	return false, graphShortest, deduplicate
}

// expandRankedShortestToUnboundTargets avoids enumerating paths beyond each
// endpoint's requested rank for SHORTEST k and SHORTEST k GROUPS. It first
// discovers reachable endpoints, then enumerates paths breadth-first until
// each endpoint has reached its cutoff. Predicates and compound patterns fall
// back to the general matcher because they need the full candidate context.
func expandRankedShortestToUnboundTargets(g *graph.Graph, ctx *EvalCtx, fr matchFrame, start *graph.Node, re RelElem, next NodeElem, minH, maxH int) ([]matchFrame, bool, error) {
	if ctx.pathSelectorCount < 2 || minH > 1 || re.Where != nil || next.Where != nil || next.Var == "" ||
		(ctx.pathSelector != "SHORTEST" && ctx.pathSelector != "SHORTEST_GROUPS") {
		return nil, false, nil
	}
	// On compact graphs a single general traversal is cheaper than building
	// the endpoint set and running a reverse guide for each endpoint.
	if g.NodeCount() < 16 {
		return nil, false, nil
	}
	if start == nil || !nodeMatches(start, NodeElem{}, fr.r, ctx) {
		return []matchFrame{}, true, nil
	}
	lookupType := relationshipTypeForLookup(re, relTypeLookupForRow(ctx, fr.r, re))
	type endpointState struct {
		node  *graph.Node
		depth int
	}
	blockedRelationships := make(map[uint64]bool)
	blockedNodes := make(map[uint64]bool)
	for _, element := range fr.path {
		if relationship, ok := element.(*graph.Relationship); ok && !ctx.repeatableElements {
			blockedRelationships[relationship.ID] = true
		}
		if node, ok := element.(*graph.Node); ok && node.ID != start.ID && ctx.acyclic {
			blockedNodes[node.ID] = true
		}
	}
	direction := graph.Either
	switch re.Dir {
	case DirOutgoing:
		direction = graph.Outgoing
	case DirIncoming:
		direction = graph.Incoming
	}
	queue := []endpointState{{node: start}}
	shortestDepth := map[uint64]int{start.ID: 0}
	endpoints := make([]*graph.Node, 0)
	if minH == 0 && nodeMatches(start, next, fr.r, ctx) {
		endpoints = append(endpoints, start)
	}
	for len(queue) > 0 {
		if err := ctx.checkCancelled(); err != nil {
			return nil, true, err
		}
		current := queue[0]
		queue = queue[1:]
		if maxH >= 0 && current.depth >= maxH {
			continue
		}
		candidates := g.Neighbors(current.node.ID, direction, lookupType)
		ctx.recordDBHits(int64(len(candidates)))
		for _, relationship := range candidates {
			if blockedRelationships[relationship.ID] || !orientationOk(relationship, current.node.ID, re.Dir) ||
				!relMatches(relationship, re, fr.r, ctx) {
				continue
			}
			other := relationship.End
			if other == current.node.ID {
				other = relationship.Start
			}
			if blockedNodes[other] {
				continue
			}
			depth := current.depth + 1
			if previous, seen := shortestDepth[other]; seen && previous <= depth {
				continue
			}
			node := g.Node(other)
			ctx.recordDBHits(1)
			if node == nil {
				continue
			}
			shortestDepth[other] = depth
			if depth >= minH && nodeMatches(node, next, fr.r, ctx) {
				endpoints = append(endpoints, node)
			}
			queue = append(queue, endpointState{node: node, depth: depth})
		}
	}
	endpointIDs := make(map[uint64]bool, len(endpoints))
	for _, endpoint := range endpoints {
		endpointIDs[endpoint.ID] = true
	}
	type pathState struct {
		node  *graph.Node
		rels  []*graph.Relationship
		nodes []*graph.Node
		seen  map[uint64]bool
	}
	seed := make(map[uint64]bool, len(blockedRelationships))
	for id := range blockedRelationships {
		seed[id] = true
	}
	paths := []pathState{{node: start, seen: seed}}
	cutoffs := make(map[uint64]int, len(endpoints))
	groupLengths := make(map[uint64]map[int]bool, len(endpoints))
	counts := make(map[uint64]int, len(endpoints))
	frames := make([]matchFrame, 0)
	for len(paths) > 0 {
		if err := ctx.checkCancelled(); err != nil {
			return nil, true, err
		}
		current := paths[0]
		paths = paths[1:]
		depth := len(current.rels)
		if maxCutoff, allDone := maximumEndpointCutoff(cutoffs, endpoints); allDone && depth > maxCutoff {
			break
		}
		if endpointIDs[current.node.ID] && depth >= minH && nodeMatches(current.node, next, fr.r, ctx) {
			cutoff, done := cutoffs[current.node.ID]
			if !done || depth <= cutoff {
				bindings := cloneRow(fr.r)
				if re.Var != "" {
					relationships := make([]any, len(current.rels))
					for index, relationship := range current.rels {
						relationships[index] = relationship
					}
					bindings[re.Var] = relationships
				}
				bindings[next.Var] = current.node
				path := append(PathValue(nil), fr.path...)
				for index, relationship := range current.rels {
					path = append(path, relationship, current.nodes[index])
				}
				frames = append(frames, matchFrame{r: bindings, path: path})
				counts[current.node.ID]++
				if ctx.pathSelector == "SHORTEST" && counts[current.node.ID] >= ctx.pathSelectorCount {
					cutoffs[current.node.ID] = depth
				} else if ctx.pathSelector == "SHORTEST_GROUPS" {
					if groupLengths[current.node.ID] == nil {
						groupLengths[current.node.ID] = make(map[int]bool)
					}
					groupLengths[current.node.ID][depth] = true
					if len(groupLengths[current.node.ID]) >= ctx.pathSelectorCount {
						cutoffs[current.node.ID] = depth
					}
				}
			}
		}
		if maxH >= 0 && depth >= maxH {
			continue
		}
		if maxCutoff, allDone := maximumEndpointCutoff(cutoffs, endpoints); allDone && depth >= maxCutoff {
			continue
		}
		candidates := g.Neighbors(current.node.ID, direction, lookupType)
		ctx.recordDBHits(int64(len(candidates)))
		for _, relationship := range candidates {
			if !ctx.repeatableElements && current.seen[relationship.ID] ||
				!orientationOk(relationship, current.node.ID, re.Dir) || !relMatches(relationship, re, fr.r, ctx) {
				continue
			}
			other := relationship.End
			if other == current.node.ID {
				other = relationship.Start
			}
			if blockedNodes[other] || ctx.acyclic && (other == start.ID || nodeSequenceUsed(current.nodes, other)) {
				continue
			}
			node := g.Node(other)
			ctx.recordDBHits(1)
			if node == nil {
				continue
			}
			rels := append(append([]*graph.Relationship(nil), current.rels...), relationship)
			nodes := append(append([]*graph.Node(nil), current.nodes...), node)
			seen := make(map[uint64]bool, len(current.seen)+1)
			for id := range current.seen {
				seen[id] = true
			}
			seen[relationship.ID] = true
			paths = append(paths, pathState{node: node, rels: rels, nodes: nodes, seen: seen})
		}
	}
	return frames, true, nil
}

func maximumEndpointCutoff(cutoffs map[uint64]int, endpoints []*graph.Node) (int, bool) {
	maximum := -1
	for _, endpoint := range endpoints {
		cutoff, done := cutoffs[endpoint.ID]
		if !done {
			return -1, false
		}
		if cutoff > maximum {
			maximum = cutoff
		}
	}
	return maximum, len(endpoints) > 0
}

func selectPathFrames(frames []matchFrame, selector string, count int) []matchFrame {
	if len(frames) < 2 || selector == "" {
		return frames
	}
	if selector == "ALL" {
		return frames
	}
	if count < 1 {
		count = 1
	}
	partitions := make(map[[2]uint64][]matchFrame)
	partitionOrder := make([][2]uint64, 0)
	for _, frame := range frames {
		if len(frame.path) == 0 {
			continue
		}
		start, startOK := frame.path[0].(*graph.Node)
		end, endOK := frame.path[len(frame.path)-1].(*graph.Node)
		if !startOK || !endOK || start == nil || end == nil {
			continue
		}
		key := [2]uint64{start.ID, end.ID}
		if _, exists := partitions[key]; !exists {
			partitionOrder = append(partitionOrder, key)
		}
		partitions[key] = append(partitions[key], frame)
	}
	selected := make([]matchFrame, 0, len(frames))
	for _, key := range partitionOrder {
		partition := partitions[key]
		switch selector {
		case "ANY":
			selected = append(selected, partition[:min(count, len(partition))]...)
		case "ALL_SHORTEST", "ANY_SHORTEST":
			shortest := minPathLength(partition)
			for _, frame := range partition {
				if matchFramePathLength(frame) == shortest {
					selected = append(selected, frame)
					if selector == "ANY_SHORTEST" {
						break
					}
				}
			}
		case "SHORTEST", "SHORTEST_GROUPS":
			if selector == "SHORTEST" {
				ordered := append([]matchFrame(nil), partition...)
				sort.SliceStable(ordered, func(i, j int) bool {
					return matchFramePathLength(ordered[i]) < matchFramePathLength(ordered[j])
				})
				selected = append(selected, ordered[:min(count, len(ordered))]...)
			} else {
				lengths := make([]int, 0, len(partition))
				seen := make(map[int]bool)
				for _, frame := range partition {
					length := matchFramePathLength(frame)
					if !seen[length] {
						seen[length] = true
						lengths = append(lengths, length)
					}
				}
				sort.Ints(lengths)
				if len(lengths) == 0 {
					continue
				}
				threshold := lengths[min(count, len(lengths))-1]
				for _, frame := range partition {
					if matchFramePathLength(frame) <= threshold {
						selected = append(selected, frame)
					}
				}
			}
		}
	}
	return selected
}

func matchFramePathLength(frame matchFrame) int {
	if len(frame.path) < 1 {
		return 0
	}
	return (len(frame.path) - 1) / 2
}

func minPathLength(frames []matchFrame) int {
	shortest := int(^uint(0) >> 1)
	for _, frame := range frames {
		if length := matchFramePathLength(frame); length < shortest {
			shortest = length
		}
	}
	if shortest == int(^uint(0)>>1) {
		return -1
	}
	return shortest
}

func matchPatternFromPathEndpoint(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, pat Pattern) ([]matchFrame, error) {
	if len(pat.Elements) == 0 {
		return frames, nil
	}
	startPattern, ok := pat.Elements[0].(NodeElem)
	if !ok {
		return nil, fmt.Errorf("cypher: path continuation must start with a node")
	}
	anchored := make([]matchFrame, 0, len(frames))
	for _, frame := range frames {
		if len(frame.path) == 0 {
			continue
		}
		start, ok := frame.path[len(frame.path)-1].(*graph.Node)
		if !ok || start == nil || start.Deleted {
			continue
		}
		next := cloneRow(frame.r)
		if startPattern.Var != "" {
			if bound, exists := next[startPattern.Var]; exists {
				boundNode, ok := bound.(*graph.Node)
				if !ok || boundNode == nil || boundNode.ID != start.ID {
					continue
				}
			} else {
				next[startPattern.Var] = start
			}
		}
		if !nodeMatches(start, startPattern, next, ctx) {
			if ctx.matchErr != nil {
				return nil, ctx.matchErr
			}
			continue
		}
		anchored = append(anchored, matchFrame{r: next, path: frame.path})
	}
	return matchPatternElements(g, ctx, anchored, pat, 1)
}

func matchPatternElements(g *graph.Graph, ctx *EvalCtx, cur []matchFrame, pat Pattern, startIndex int) ([]matchFrame, error) {
	if startIndex == 0 {
		forceRelationshipScan := false
		for _, element := range pat.Elements {
			if relationship, ok := element.(RelElem); ok && ctx != nil && ctx.scanHintRelationshipVars[relationship.Var] {
				forceRelationshipScan = true
				break
			}
		}
		if forceRelationshipScan {
			if scanned, eligible, err := matchSingleRelationshipTypeScan(g, ctx, cur, pat); eligible {
				return scanned, err
			} else if matched, rangeEligible, rangeErr := matchSingleRelationshipRangeIndexSeek(g, ctx, cur, pat); rangeEligible {
				return matched, rangeErr
			}
		} else if matched, eligible, err := matchSingleRelationshipRangeIndexSeek(g, ctx, cur, pat); eligible {
			if err != nil {
				return nil, err
			}
			cur = matched
			startIndex = len(pat.Elements)
		} else if scanned, eligible, err := matchSingleRelationshipTypeScan(g, ctx, cur, pat); eligible {
			if err != nil {
				return nil, err
			}
			cur = scanned
			startIndex = len(pat.Elements)
		}
	}
	for i := startIndex; i < len(pat.Elements); i++ {
		switch e := pat.Elements[i].(type) {
		case NodeElem:
			inputRows := int64(len(cur))
			hitsBefore := matchOperatorDBHits(ctx)
			var err error
			cur, err = expandNode(g, ctx, cur, e)
			recordMatchPatternHits(ctx, false, hitsBefore, -1, inputRows, int64(len(cur)), 0, 0, 0, 0)
			if err != nil {
				return nil, err
			}
			if ctx.matchErr != nil {
				return nil, ctx.matchErr
			}
		case RelElem:
			next := pat.Elements[i+1].(NodeElem)
			inputRows := int64(len(cur))
			var boundInputRows int64
			if i == 1 && ctx != nil && len(ctx.profileBoundRelationshipInputs) != 0 {
				start := pat.Elements[0].(NodeElem)
				if start.Var != "" && ctx.profileBoundRelationshipInputs[start.Var] {
					for _, candidate := range cur {
						if _, bound := candidate.r[start.Var]; bound {
							boundInputRows++
						}
					}
				}
			}
			hitsBefore := matchOperatorDBHits(ctx)
			var distinctInputNodes int64
			distinctInputNodeIDs := make(map[uint64]struct{}, len(cur))
			if ctx != nil && ctx.dbHits != nil && ctx.matchPatternHits != nil {
				relationshipStart := pat.Elements[i-1].(NodeElem)
				for _, input := range cur {
					if node, ok := input.r[relationshipStart.Var].(*graph.Node); relationshipStart.Var != "" && ok {
						distinctInputNodeIDs[node.ID] = struct{}{}
					} else if len(input.path) != 0 {
						if node, ok := input.path[len(input.path)-1].(*graph.Node); ok {
							distinctInputNodeIDs[node.ID] = struct{}{}
						}
					}
				}
				distinctInputNodes = int64(len(distinctInputNodeIDs))
			}
			endpointNodeHitsBefore := int64(0)
			labelHitsBefore := int64(0)
			previousLabelProfile := false
			if ctx != nil {
				endpointNodeHitsBefore = ctx.relationshipEndpointNodeDBHits
				labelHitsBefore = ctx.relationshipExpansionLabelHits
				previousLabelProfile = ctx.relationshipExpansionLabelProfile
				ctx.relationshipExpansionLabelProfile = ctx.matchPatternHits != nil &&
					(ctx.optionalHashJoinPrefixLabelProfile || ctx.matchingInteriorFixedPattern)
			}
			var err error
			var matchedInputRows int64
			var consumedInputRows int64
			cur, matchedInputRows, consumedInputRows, err = expandRel(g, ctx, cur, e, next, i)
			var endpointLabelHits int64
			if ctx != nil {
				ctx.relationshipExpansionLabelProfile = previousLabelProfile
				endpointLabelHits = ctx.relationshipExpansionLabelHits - labelHitsBefore
			}
			endpointNodeHits := int64(0)
			if ctx != nil {
				endpointNodeHits = ctx.relationshipEndpointNodeDBHits - endpointNodeHitsBefore
			}
			recordMatchPatternHits(ctx, true, hitsBefore, i, inputRows, int64(len(cur)), matchedInputRows, consumedInputRows, endpointNodeHits, endpointLabelHits)
			if distinctInputNodes > 0 && ctx != nil && ctx.dbHits != nil && ctx.matchPatternHits != nil {
				patternIndex := i
				if originalIndex, ok := ctx.matchPatternRelationshipIndexes[i]; ok {
					patternIndex = originalIndex
				}
				if ctx.matchPatternHits.RelationshipExpansions == nil {
					ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
				}
				measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
				measurement.DistinctInputNodes += distinctInputNodes
				ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
			}
			if boundInputRows > 0 && ctx != nil && ctx.matchPatternHits != nil {
				patternIndex := i
				if originalIndex, ok := ctx.matchPatternRelationshipIndexes[i]; ok {
					patternIndex = originalIndex
				}
				measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
				measurement.BoundInputRows += boundInputRows
				ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
			}
			if endpointLabelHits > 0 && ctx != nil && ctx.matchPatternHits != nil {
				patternIndex := i
				if originalIndex, ok := ctx.matchPatternRelationshipIndexes[i]; ok {
					patternIndex = originalIndex
				}
				measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
				measurement.EndpointLabelHits += endpointLabelHits
				ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
			}
			if err != nil {
				return nil, err
			}
			if ctx.matchErr != nil {
				return nil, ctx.matchErr
			}
			i++ // next node handled inside expandRel
		}
	}
	if pat.Where != nil {
		filtered := cur[:0]
		for _, candidate := range cur {
			previous, hadPrevious := candidate.r[pat.SubpathVar]
			if pat.SubpathVar != "" {
				candidate.r[pat.SubpathVar] = PathValue(append([]any(nil), candidate.path...))
			}
			value, err := evalExpr(candidate.r, ctx, pat.Where)
			if pat.SubpathVar != "" {
				if hadPrevious {
					candidate.r[pat.SubpathVar] = previous
				} else {
					delete(candidate.r, pat.SubpathVar)
				}
			}
			if err != nil {
				return nil, err
			}
			matches, err := boolVal(value)
			if err != nil {
				return nil, err
			}
			if matches {
				filtered = append(filtered, candidate)
			}
		}
		cur = filtered
	}
	if err := sortMatchFramesByIndexOrder(cur, ctx.rangeIndexOrder); err != nil {
		return nil, err
	}
	return cur, nil
}

func matchOperatorDBHits(ctx *EvalCtx) int64 {
	if ctx == nil || ctx.dbHits == nil || ctx.matchPatternHits == nil {
		return 0
	}
	return ctx.dbHits.Load()
}

func recordMatchPatternHits(ctx *EvalCtx, relationshipExpansion bool, before int64, patternIndex int, inputRows, outputRows, matchedInputRows, consumedInputRows, endpointNodeHits, endpointLabelHits int64) {
	if ctx == nil || ctx.dbHits == nil || ctx.matchPatternHits == nil {
		return
	}
	if originalIndex, ok := ctx.matchPatternRelationshipIndexes[patternIndex]; ok {
		patternIndex = originalIndex
	}
	hits := ctx.dbHits.Load() - before
	if relationshipExpansion {
		hits = max(int64(0), hits)
		ctx.matchPatternHits.Expand += hits
		if ctx.matchPatternHits.RelationshipExpansions == nil {
			ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
		}
		measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
		measurement.Rows += outputRows
		measurement.DBHits += hits
		measurement.InputRows += inputRows
		measurement.InputRowsConsumed += consumedInputRows
		measurement.MatchedInputRows += matchedInputRows
		measurement.EndpointNodeRecordHits += endpointNodeHits
		ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
	} else if hits > 0 {
		ctx.matchPatternHits.NodeScan += hits
	}
}

func recordRelationshipCandidateVisits(ctx *EvalCtx, patternIndex int, candidates int64) {
	if ctx == nil || ctx.matchPatternHits == nil || patternIndex < 0 || candidates < 0 {
		return
	}
	if originalIndex, ok := ctx.matchPatternRelationshipIndexes[patternIndex]; ok {
		patternIndex = originalIndex
	}
	if ctx.matchPatternHits.RelationshipExpansions == nil {
		ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
	}
	measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
	measurement.CandidateRelationships += candidates
	ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
}

func recordOrderedOutputLimitProbe(ctx *EvalCtx, patternIndex int) {
	if ctx == nil || ctx.matchPatternHits == nil || patternIndex < 0 {
		return
	}
	if originalIndex, ok := ctx.matchPatternRelationshipIndexes[patternIndex]; ok {
		patternIndex = originalIndex
	}
	if ctx.matchPatternHits.RelationshipExpansions == nil {
		ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
	}
	measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
	measurement.OrderedOutputLimitProbeHits++
	ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
}

// sortMatchFramesByIndexOrder restores the global posting order after pattern
// expansion. Relationship range postings are visited once per start row, so
// concatenating those per-start streams is not globally ordered when a label
// matches multiple start nodes. The planner only installs this hint when the
// range index can satisfy the requested order.
func sortMatchFramesByIndexOrder(frames []matchFrame, order *IndexOrder) error {
	if order == nil || order.Variable == "" {
		return nil
	}
	properties := order.Properties
	if len(properties) == 0 && order.Property != "" {
		properties = []string{order.Property}
	}
	if len(properties) == 0 {
		return nil
	}
	directions := indexOrderDirections(order)
	orderedIDs := orderedEntityIDPrefixForFrames(frames, order.NodeIDOrder)
	for _, tieBreaker := range orderedIDs {
		directions = append(directions, tieBreaker.Desc)
	}
	type orderedFrame struct {
		frame matchFrame
		keys  []any
	}
	ordered := make([]orderedFrame, len(frames))
	for index, frame := range frames {
		var propertiesMap map[string]any
		switch entity := frame.r[order.Variable].(type) {
		case *graph.Node:
			propertiesMap = entity.Props
		case *graph.Relationship:
			propertiesMap = entity.Props
		}
		keys := make([]any, len(properties), len(properties)+len(orderedIDs))
		for propertyIndex, property := range properties {
			keys[propertyIndex] = propertiesMap[property]
		}
		for _, tieBreaker := range orderedIDs {
			switch entity := frame.r[tieBreaker.Variable].(type) {
			case *graph.Node:
				keys = append(keys, entity.ID)
			case *graph.Relationship:
				keys = append(keys, entity.ID)
			default:
				return nil
			}
		}
		ordered[index] = orderedFrame{frame: frame, keys: keys}
	}
	var sortErr error
	sort.SliceStable(ordered, func(left, right int) bool {
		if sortErr != nil {
			return false
		}
		for keyIndex := range ordered[left].keys {
			comparison, err := compareTotal(ordered[left].keys[keyIndex], ordered[right].keys[keyIndex])
			if err != nil {
				sortErr = err
				return false
			}
			if comparison != 0 {
				if keyIndex < len(directions) && directions[keyIndex] {
					return comparison > 0
				}
				return comparison < 0
			}
		}
		return false
	})
	if sortErr != nil {
		return sortErr
	}
	for index := range frames {
		frames[index] = ordered[index].frame
	}
	return nil
}

func orderedNodeIDPrefixForFrames(frames []matchFrame, order []IndexOrderTieBreaker) []IndexOrderTieBreaker {
	if len(frames) == 0 {
		return nil
	}
	var prefix []IndexOrderTieBreaker
	for _, tieBreaker := range order {
		available := true
		for _, frame := range frames {
			node, ok := frame.r[tieBreaker.Variable].(*graph.Node)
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

func orderedEntityIDPrefixForFrames(frames []matchFrame, order []IndexOrderTieBreaker) []IndexOrderTieBreaker {
	if len(frames) == 0 {
		return nil
	}
	var prefix []IndexOrderTieBreaker
	for _, tieBreaker := range order {
		available := true
		for _, frame := range frames {
			switch entity := frame.r[tieBreaker.Variable].(type) {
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

// matchQuantifiedPattern expands an entire parenthesized path for every
// repetition. Variables declared inside the repeated group are accumulated as
// lists, which is the observable group-variable behavior of Cypher quantified
// path patterns. Relationship uniqueness is enforced across the complete path,
// not merely within one repeated copy.
func matchQuantifiedPattern(g *graph.Graph, ctx *EvalCtx, rows []row, pat Pattern) ([]matchFrame, error) {
	q := pat.Quantified
	if q == nil {
		return nil, fmt.Errorf("cypher: missing quantified path")
	}
	if q.Min < 0 || (q.Max >= 0 && q.Max < q.Min) {
		return nil, fmt.Errorf("cypher: invalid quantified path bounds")
	}
	if len(q.Pattern.Elements) < 3 || len(q.Pattern.Elements)%2 == 0 {
		return nil, fmt.Errorf("cypher: quantified path must contain at least one relationship")
	}
	for i, el := range q.Pattern.Elements {
		if i%2 == 0 {
			if _, ok := el.(NodeElem); !ok {
				return nil, fmt.Errorf("cypher: quantified path must alternate nodes and relationships")
			}
		} else {
			rel, ok := el.(RelElem)
			if !ok || rel.VarLength {
				return nil, fmt.Errorf("cypher: nested variable-length relationships in quantified paths are not supported")
			}
		}
	}
	var out []matchFrame
	for _, r := range rows {
		initialGroups := quantifiedGroupNames(q.Pattern)
		bases := []matchFrame{{r: cloneRow(r)}}
		if pat.Prefix != nil {
			var err error
			bases, err = matchPattern(g, ctx, []row{cloneRow(r)}, *pat.Prefix)
			if err != nil {
				return nil, err
			}
		}
		for _, base := range bases {
			startFrames := []matchFrame{base}
			startAlreadyMatched := false
			if pat.Prefix != nil {
				if len(base.path) == 0 {
					continue
				}
				if _, ok := base.path[len(base.path)-1].(*graph.Node); !ok {
					continue
				}
			} else {
				startElem := q.Pattern.Elements[0].(NodeElem)
				expectedGroups := quantifiedExpectedGroups(base.r, initialGroups)
				if expected, boundAsGroup := expectedGroups[startElem.Var]; startElem.Var != "" && boundAsGroup {
					startFrames = nil
					if len(expected) > 0 {
						if node, ok := expected[0].(*graph.Node); ok && node != nil {
							startBindings := cloneRow(base.r)
							startBindings[startElem.Var] = node
							startFrames = []matchFrame{{r: startBindings, path: []any{node}}}
						}
					}
				} else {
					var err error
					startFrames, err = matchPattern(g, ctx, []row{cloneRow(base.r)}, Pattern{
						Elements: []PatternElem{startElem},
					})
					if err != nil {
						return nil, err
					}
					startAlreadyMatched = true
				}
			}
			expectedGroups := quantifiedExpectedGroups(base.r, initialGroups)
			for _, startFrame := range startFrames {
				startRow := startFrame.r
				startPath := startFrame.path
				var start *graph.Node
				if pat.Prefix != nil {
					start, _ = base.path[len(base.path)-1].(*graph.Node)
				} else if startElem := q.Pattern.Elements[0].(NodeElem); startElem.Var != "" {
					start, _ = startRow[startElem.Var].(*graph.Node)
				}
				if start == nil && len(startPath) > 0 {
					start, _ = startPath[len(startPath)-1].(*graph.Node)
				}
				if start == nil {
					return nil, fmt.Errorf("cypher: quantified path start did not bind a node")
				}
				if start.Deleted {
					continue
				}
				if err := quantifiedRepeat(g, ctx, startFrame, start, q.Pattern, q.Where, q.Min, q.Max, 0, initialGroups, expectedGroups, pat.PathVar, startAlreadyMatched, &out); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

func quantifiedGroupNames(inner Pattern) map[string][]any {
	groups := map[string][]any{}
	for _, element := range inner.Elements {
		switch value := element.(type) {
		case NodeElem:
			if value.Var != "" {
				groups[value.Var] = nil
			}
		case RelElem:
			if value.Var != "" {
				groups[value.Var] = nil
			}
		}
	}
	return groups
}

func quantifiedExpectedGroups(bindings row, groups map[string][]any) map[string][]any {
	var expected map[string][]any
	for name := range groups {
		values, ok := bindings[name].([]any)
		if !ok {
			continue
		}
		if expected == nil {
			expected = make(map[string][]any)
		}
		expected[name] = append([]any(nil), values...)
	}
	return expected
}

func quantifiedGroupsMatchExpected(groups, expected map[string][]any, complete bool) bool {
	for name, wanted := range expected {
		got, exists := groups[name]
		if !exists || len(got) > len(wanted) || complete && len(got) != len(wanted) {
			return false
		}
		for index := range got {
			if !sameQuantifiedGroupValue(got[index], wanted[index]) {
				return false
			}
		}
	}
	return true
}

func sameQuantifiedGroupValue(left, right any) bool {
	switch leftValue := left.(type) {
	case *graph.Node:
		rightValue, ok := right.(*graph.Node)
		return ok && leftValue != nil && rightValue != nil && leftValue.ID == rightValue.ID
	case *graph.Relationship:
		rightValue, ok := right.(*graph.Relationship)
		return ok && leftValue != nil && rightValue != nil && leftValue.ID == rightValue.ID
	default:
		return valuesEqual(left, right)
	}
}

func quantifiedRepeat(g *graph.Graph, ctx *EvalCtx, fr matchFrame, current *graph.Node, inner Pattern, where Expr, min, max, depth int, groups, expected map[string][]any, pathVar string, startAlreadyMatched bool, out *[]matchFrame) error {
	if err := ctx.checkCancelled(); err != nil {
		return err
	}
	if !quantifiedGroupsMatchExpected(groups, expected, false) {
		return nil
	}
	if depth >= min && quantifiedGroupsMatchExpected(groups, expected, true) {
		nr := cloneRow(fr.r)
		for name, values := range groups {
			nr[name] = append([]any(nil), values...)
		}
		if pathVar != "" {
			nr[pathVar] = PathValue(append([]any(nil), fr.path...))
		}
		*out = append(*out, matchFrame{r: nr, path: append([]any(nil), fr.path...), deferredInlineWhere: fr.deferredInlineWhere})
	}
	if max >= 0 && depth >= max {
		return nil
	}
	nextFrames, err := quantifiedIteration(g, ctx, fr, current, inner, where, groups, startAlreadyMatched)
	if err != nil {
		return err
	}
	for _, next := range nextFrames {
		if quantifiedAllReduceRejectsPrefix(ctx, next.frame.r, next.groups) {
			continue
		}
		if err := quantifiedRepeat(g, ctx, next.frame, next.end, inner, where, min, max, depth+1, next.groups, expected, pathVar, false, out); err != nil {
			return err
		}
	}
	return nil
}

// quantifiedAllReduceRejectsPrefix applies only the monotone, safe part of
// allReduce pruning: a false result over a prefix remains false after appending
// more list items. We extract direct conjuncts only, so an enclosing OR cannot
// make pruning unsound. Errors and null results are left to normal MATCH
// evaluation after the complete path has been produced.
func quantifiedAllReduceRejectsPrefix(ctx *EvalCtx, bindings row, groups map[string][]any) bool {
	if ctx == nil || ctx.quantifiedPruneWhere == nil || len(groups) == 0 {
		return false
	}
	// Re-evaluating a prefix predicate is only a valid pruning proof for stable
	// expressions. Do not push expressions using Cypher's nondeterministic
	// functions; the normal complete-path evaluation still handles them.
	whereText := strings.ToLower(exprText(ctx.quantifiedPruneWhere))
	if strings.Contains(whereText, "rand(") || strings.Contains(whereText, "randomuuid(") {
		return false
	}
	var reductions []AllReduceExpr
	var collect func(Expr)
	collect = func(expression Expr) {
		switch value := expression.(type) {
		case BinExpr:
			if strings.EqualFold(value.Op, "AND") {
				collect(value.L)
				collect(value.R)
			}
		case AllReduceExpr:
			if variable, ok := value.List.(VarExpr); ok {
				if _, isGroup := groups[variable.Name]; isGroup {
					reductions = append(reductions, value)
				}
			}
		}
	}
	collect(ctx.quantifiedPruneWhere)
	if len(reductions) == 0 {
		return false
	}
	partial := cloneRow(bindings)
	for name, values := range groups {
		partial[name] = append([]any(nil), values...)
	}
	for _, reduction := range reductions {
		result, err := evalAllReduce(partial, ctx, reduction)
		if err != nil || result != false {
			continue
		}
		return true
	}
	return false
}

type quantifiedIterationFrame struct {
	frame  matchFrame
	end    *graph.Node
	groups map[string][]any
}

func quantifiedIteration(g *graph.Graph, ctx *EvalCtx, fr matchFrame, start *graph.Node, inner Pattern, where Expr, groups map[string][]any, startAlreadyMatched bool) ([]quantifiedIterationFrame, error) {
	startElem := inner.Elements[0].(NodeElem)
	startBindings := cloneRow(fr.r)
	if startElem.Var != "" {
		startBindings[startElem.Var] = start
	}
	if !startAlreadyMatched && !nodeMatchesQuantifiedIteration(start, startElem, startBindings, ctx) {
		if ctx.matchErr != nil {
			return nil, ctx.matchErr
		}
		return nil, nil
	}
	path := append([]any(nil), fr.path...)
	if len(path) == 0 {
		path = append(path, start)
	}
	groupCopy := cloneQuantifiedGroups(groups)
	if startElem.Var != "" {
		groupCopy[startElem.Var] = append(groupCopy[startElem.Var], start)
	}
	frames := []quantifiedIterationFrame{{frame: matchFrame{r: startBindings, path: path}, end: start, groups: groupCopy}}
	for i := 1; i < len(inner.Elements); i += 2 {
		relElem := inner.Elements[i].(RelElem)
		nodeElem := inner.Elements[i+1].(NodeElem)
		repeatsNode := declaresNode(inner.Elements[:i], nodeElem.Var)
		var next []quantifiedIterationFrame
		inputRows := int64(len(frames))
		var expansionHits, adjacencyReads int64
		for _, candidate := range frames {
			dir := graph.Either
			switch relElem.Dir {
			case DirOutgoing:
				dir = graph.Outgoing
			case DirIncoming:
				dir = graph.Incoming
			}
			dynamicType := relTypeLookupForRow(ctx, candidate.frame.r, relElem)
			relCandidates := g.Neighbors(candidate.end.ID, dir, relationshipTypeForLookup(relElem, dynamicType))
			candidateHits := int64(len(relCandidates))
			expansionHits += candidateHits
			if ctx.matchPatternHits == nil {
				ctx.recordDBHits(candidateHits)
			} else {
				adjacencyReads += slottedAdjacencyReads(g, candidate.end.ID, dir, relationshipTypesForAdjacency(relElem, dynamicType))
			}
			for _, rel := range relCandidates {
				if (!ctx.repeatableElements && relUsed(candidate.frame.path, rel.ID)) || !orientationOk(rel, candidate.end.ID, relElem.Dir) {
					continue
				}
				relBindings := cloneRow(candidate.frame.r)
				if relElem.Var != "" {
					relBindings[relElem.Var] = rel
				}
				if !relMatches(rel, relElem, relBindings, ctx) {
					continue
				}
				other := rel.End
				if other == candidate.end.ID {
					other = rel.Start
				}
				// Resolve the adjacent node only after relationship-level trail,
				// orientation, type, and property predicates have accepted this
				// candidate. This avoids graph lookups for rejected relationships.
				node := g.Node(other)
				expansionHits++
				if ctx.matchPatternHits == nil {
					ctx.recordDBHits(1)
				}
				if node == nil || (ctx.acyclic && nodeUsed(candidate.frame.path, node.ID)) {
					continue
				}
				nodeBindings := relBindings
				if repeatsNode && !sameElement(nodeBindings[nodeElem.Var], node) {
					continue
				}
				if nodeElem.Var != "" {
					nodeBindings[nodeElem.Var] = node
				}
				if !nodeMatchesQuantifiedIteration(node, nodeElem, nodeBindings, ctx) {
					continue
				}
				nr := cloneRow(nodeBindings)
				ng := cloneQuantifiedGroups(candidate.groups)
				if relElem.Var != "" {
					ng[relElem.Var] = append(ng[relElem.Var], rel)
				}
				if nodeElem.Var != "" && !repeatsNode {
					ng[nodeElem.Var] = append(ng[nodeElem.Var], node)
				}
				np := append(append([]any(nil), candidate.frame.path...), rel, node)
				next = append(next, quantifiedIterationFrame{frame: matchFrame{r: nr, path: np}, end: node, groups: ng})
			}
		}
		if ctx.matchPatternHits != nil {
			ctx.recordDBHits(expansionHits)
		}
		recordQuantifiedRelationshipExpansion(ctx, i, inputRows, int64(len(next)), expansionHits, adjacencyReads)
		frames = next
		if ctx.matchErr != nil {
			return nil, ctx.matchErr
		}
		if len(frames) == 0 {
			break
		}
	}
	if where != nil {
		filtered := frames[:0]
		for _, candidate := range frames {
			value, err := evalExpr(candidate.frame.r, ctx, where)
			if err != nil {
				return nil, err
			}
			matches, err := boolVal(value)
			if err != nil {
				return nil, err
			}
			if matches {
				filtered = append(filtered, candidate)
			}
		}
		frames = filtered
	}
	return frames, nil
}

func nodeMatchesQuantifiedIteration(node *graph.Node, pattern NodeElem, bindings row, ctx *EvalCtx) bool {
	if ctx == nil {
		return nodeMatches(node, pattern, bindings, &EvalCtx{})
	}
	previous := ctx.quantifiedInlineLabelProfile
	ctx.quantifiedInlineLabelProfile = true
	matched := nodeMatches(node, pattern, bindings, ctx)
	ctx.quantifiedInlineLabelProfile = previous
	return matched
}

func recordQuantifiedRelationshipExpansion(ctx *EvalCtx, patternIndex int, inputRows, rows, dbHits, adjacencyReads int64) {
	if ctx == nil || ctx.matchPatternHits == nil {
		return
	}
	if originalIndex, ok := ctx.matchPatternRelationshipIndexes[patternIndex]; ok {
		patternIndex = originalIndex
	}
	if ctx.matchPatternHits.RelationshipExpansions == nil {
		ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
	}
	measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
	measurement.InputRows += inputRows
	measurement.Rows += rows
	measurement.DBHits += dbHits
	measurement.AdjacencyReads += adjacencyReads
	ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
	ctx.matchPatternHits.Expand += dbHits
}

func cloneQuantifiedGroups(in map[string][]any) map[string][]any {
	out := make(map[string][]any, len(in))
	for key, values := range in {
		out[key] = append([]any(nil), values...)
	}
	return out
}

// nodeIndexProbe extracts a static (label,key,value) equality probe from a node pattern when exactly one
// label and at least one literal property constraint are present. It lets expandNode narrow candidates via
// the secondary index instead of scanning the whole label. Among usable constraints it consults index
// cardinality to probe the most selective one first, so planning benefits directly from the stats. Only
// literal values are usable, since any other expression depends on the per-row bindings.
func nodeIndexProbe(g *graph.Graph, ne NodeElem) (string, string, any, bool) {
	return nodeIndexProbeForRow(g, nil, nil, ne)
}

// nodeIndexProbeForRow is the row-aware form used during execution. Literal
// properties are always eligible; a per-row expression (for example
// {id: row.id} after UNWIND) is also eligible once it has been evaluated.
func nodeIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, ne NodeElem) (string, string, any, bool) {
	if len(ne.Labels) != 1 || len(ne.DynamicLabels) > 0 || len(ne.Props) == 0 {
		return "", "", nil, false
	}
	label := ne.Labels[0]
	keys := make([]string, 0, len(ne.Props))
	for k := range ne.Props {
		value, ok := literalOrRowValue(ctx, r, ne.Props[k])
		if ok && value != nil {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "", "", nil, false
	}
	sort.Strings(keys) // deterministic tie-break on equal cardinality
	bestKey := keys[0]
	bestValue, _ := literalOrRowValue(ctx, r, ne.Props[bestKey])
	bestCount := g.PropPointCount(label, bestKey, bestValue)
	for _, k := range keys[1:] {
		value, _ := literalOrRowValue(ctx, r, ne.Props[k])
		if c := g.PropPointCount(label, k, value); c < bestCount {
			bestKey, bestCount, bestValue = k, c, value
		}
	}
	return label, bestKey, bestValue, true
}

func literalOrRowValue(ctx *EvalCtx, r row, expr Expr) (any, bool) {
	if lit, ok := expr.(LitExpr); ok {
		return lit.Val, lit.Val != nil
	}
	if ctx == nil {
		return nil, false
	}
	v, err := evalExpr(r, ctx, expr)
	return v, err == nil && v != nil
}

func nodeSchemaIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, ne NodeElem, wherePredicates ...map[string]Expr) (string, map[string]any, bool) {
	if len(ne.Labels) != 1 || len(ne.DynamicLabels) > 0 || g.IndexCatalog() == nil {
		return "", nil, false
	}
	values := make(map[string]any, len(ne.Props))
	for key, expression := range ne.Props {
		if value, ok := literalOrRowValue(ctx, r, expression); ok {
			values[key] = value
		}
	}
	if len(wherePredicates) > 0 {
		for key, expression := range wherePredicates[0] {
			if _, constrainedByPattern := ne.Props[key]; constrainedByPattern {
				continue
			}
			if value, ok := literalOrRowValue(ctx, r, expression); ok {
				values[key] = value
			}
		}
	}
	if len(values) == 0 {
		return "", nil, false
	}
	_, properties, ok := g.IndexCatalog().FindNodePropertyIndex(ne.Labels[0], values)
	if !ok {
		return "", nil, false
	}
	indexedValues := make(map[string]any, len(properties))
	for _, property := range properties {
		indexedValues[property] = values[property]
	}
	return ne.Labels[0], indexedValues, true
}

func relationshipSchemaIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, re RelElem, wherePredicates ...map[string]Expr) (string, map[string]any, bool) {
	if len(re.Types) != 1 || len(re.DynamicTypes) > 0 || re.VarLength || g.IndexCatalog() == nil {
		return "", nil, false
	}
	values := make(map[string]any, len(re.Props))
	for key, expression := range re.Props {
		if value, ok := literalOrRowValue(ctx, r, expression); ok {
			values[key] = value
		}
	}
	if len(wherePredicates) > 0 {
		for key, expression := range wherePredicates[0] {
			if _, constrainedByPattern := re.Props[key]; constrainedByPattern {
				continue
			}
			if value, ok := literalOrRowValue(ctx, r, expression); ok {
				values[key] = value
			}
		}
	}
	if len(values) == 0 {
		return "", nil, false
	}
	_, properties, ok := g.IndexCatalog().FindRelationshipPropertyIndex(re.Types[0], values)
	if !ok {
		return "", nil, false
	}
	indexedValues := make(map[string]any, len(properties))
	for _, property := range properties {
		indexedValues[property] = values[property]
	}
	return re.Types[0], indexedValues, true
}

type indexMembershipValues struct{ values []any }

// indexMembershipInExpr preserves the distinction between IN predicates and
// equality disjunctions for planner selectivity. Neo4j estimates an unknown
// IN-list using its default list cardinality rather than its literal length.
type indexMembershipInExpr struct{ expression Expr }

func (indexMembershipInExpr) isExpr() {}

func nodeSchemaCompositeRangeIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, ne NodeElem, equalityPredicates, membershipPredicates map[string]Expr, rangePredicates map[string]IndexRangePredicate) (string, string, map[string]any, IndexRangePredicate, any, bool) {
	if !supportsOrderedPropertyRanges(g) || len(ne.Labels) != 1 || len(ne.DynamicLabels) > 0 || g.IndexCatalog() == nil {
		return "", "", nil, IndexRangePredicate{}, nil, false
	}
	equalities := map[string]any{}
	for property, expression := range ne.Props {
		if value, ok := literalOrRowValue(ctx, r, expression); ok {
			equalities[property] = value
		}
	}
	for property, expression := range equalityPredicates {
		if _, constrainedByPattern := ne.Props[property]; constrainedByPattern {
			continue
		}
		if value, ok := literalOrRowValue(ctx, r, expression); ok {
			equalities[property] = value
		}
	}
	for property, expression := range membershipPredicates {
		value, err := evalExpr(r, ctx, expression)
		if err != nil {
			return "", "", nil, IndexRangePredicate{}, nil, false
		}
		values, ok := indexMembershipList(value)
		if ok {
			equalities[property] = indexMembershipValues{values: values}
		}
	}
	keys := make([]string, 0, len(rangePredicates))
	for property := range rangePredicates {
		keys = append(keys, property)
	}
	sort.Strings(keys)
	for _, property := range keys {
		predicate := rangePredicates[property]
		if isTextSearchOperator(predicate.Operator) && predicate.Operator != "STARTS WITH" {
			continue
		}
		index, prefix, ok := g.IndexCatalog().FindNodeCompositeRangeIndex(ne.Labels[0], equalities, property)
		if !ok {
			continue
		}
		value, err := evalExpr(r, ctx, predicate.Value)
		if err != nil || value == nil {
			continue
		}
		if predicate.Operator == "STARTS WITH" {
			if _, text := value.(string); !text {
				continue
			}
		}
		if _, comparable := graph.CompareIndexValues(value, value); !comparable {
			continue
		}
		prefixValues := make(map[string]any, len(prefix))
		for _, key := range prefix {
			prefixValues[key] = equalities[key]
		}
		predicate, _, _ = evaluatedSecondRangeBound(ctx, r, predicate)
		return ne.Labels[0], property, prefixValues, predicate, value, index.Name != ""
	}
	return "", "", nil, IndexRangePredicate{}, nil, false
}

func relationshipSchemaCompositeRangeIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, re RelElem, equalityPredicates, membershipPredicates map[string]Expr, rangePredicates map[string]IndexRangePredicate) (string, string, map[string]any, IndexRangePredicate, any, bool) {
	if !supportsOrderedPropertyRanges(g) || len(re.Types) != 1 || len(re.DynamicTypes) > 0 || re.VarLength || g.IndexCatalog() == nil {
		return "", "", nil, IndexRangePredicate{}, nil, false
	}
	equalities := map[string]any{}
	for property, expression := range re.Props {
		if value, ok := literalOrRowValue(ctx, r, expression); ok {
			equalities[property] = value
		}
	}
	for property, expression := range equalityPredicates {
		if _, constrainedByPattern := re.Props[property]; constrainedByPattern {
			continue
		}
		if value, ok := literalOrRowValue(ctx, r, expression); ok {
			equalities[property] = value
		}
	}
	for property, expression := range membershipPredicates {
		value, err := evalExpr(r, ctx, expression)
		if err != nil {
			return "", "", nil, IndexRangePredicate{}, nil, false
		}
		values, ok := indexMembershipList(value)
		if ok {
			equalities[property] = indexMembershipValues{values: values}
		}
	}
	keys := make([]string, 0, len(rangePredicates))
	for property := range rangePredicates {
		keys = append(keys, property)
	}
	sort.Strings(keys)
	for _, property := range keys {
		predicate := rangePredicates[property]
		if isTextSearchOperator(predicate.Operator) && predicate.Operator != "STARTS WITH" {
			continue
		}
		index, prefix, ok := g.IndexCatalog().FindRelationshipCompositeRangeIndex(re.Types[0], equalities, property)
		if !ok {
			continue
		}
		value, err := evalExpr(r, ctx, predicate.Value)
		if err != nil || value == nil {
			continue
		}
		if predicate.Operator == "STARTS WITH" {
			if _, text := value.(string); !text {
				continue
			}
		}
		if _, comparable := graph.CompareIndexValues(value, value); !comparable {
			continue
		}
		prefixValues := make(map[string]any, len(prefix))
		for _, key := range prefix {
			prefixValues[key] = equalities[key]
		}
		predicate, _, _ = evaluatedSecondRangeBound(ctx, r, predicate)
		return re.Types[0], property, prefixValues, predicate, value, index.Name != ""
	}
	return "", "", nil, IndexRangePredicate{}, nil, false
}

func intersectRangeAndEqualityCandidates(rangeIDs, equalityIDs []uint64) []uint64 {
	if len(rangeIDs) == 0 || len(equalityIDs) == 0 {
		// An empty exact-equality posting list is not conclusive: Cypher numeric
		// equality can match values with different point-index encodings.
		return rangeIDs
	}
	set := make(map[uint64]struct{}, len(equalityIDs))
	for _, id := range equalityIDs {
		set[id] = struct{}{}
	}
	result := make([]uint64, 0, len(rangeIDs))
	for _, id := range rangeIDs {
		if _, ok := set[id]; ok {
			result = append(result, id)
		}
	}
	return result
}

func intersectRangeCandidates(first, second []uint64) []uint64 {
	if len(first) == 0 || len(second) == 0 {
		return nil
	}
	allowed := make(map[uint64]struct{}, len(second))
	for _, id := range second {
		allowed[id] = struct{}{}
	}
	out := make([]uint64, 0, min(len(first), len(second)))
	for _, id := range first {
		if _, ok := allowed[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

func evaluatedSecondRangeBound(ctx *EvalCtx, r row, predicate IndexRangePredicate) (IndexRangePredicate, any, bool) {
	if predicate.SecondOperator == "" {
		return predicate, nil, false
	}
	value, err := evalExpr(r, ctx, predicate.SecondValue)
	if err != nil || value == nil {
		predicate.SecondOperator, predicate.SecondValue = "", nil
		return predicate, nil, false
	}
	if _, comparable := graph.CompareIndexValues(value, value); !comparable {
		predicate.SecondOperator, predicate.SecondValue = "", nil
		return predicate, nil, false
	}
	return predicate, value, true
}

func indexMembershipList(value any) ([]any, bool) {
	raw := reflect.ValueOf(value)
	if !raw.IsValid() || raw.Kind() != reflect.Slice || raw.Type().Elem().Kind() == reflect.Uint8 {
		return nil, false
	}
	values := make([]any, raw.Len())
	for index := range values {
		values[index] = raw.Index(index).Interface()
	}
	return values, true
}

func nodeSchemaMembershipIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, node NodeElem, predicates map[string]Expr) (string, string, []any, graph.PropertyIndex, bool) {
	if len(node.Labels) != 1 || len(node.DynamicLabels) != 0 || g.IndexCatalog() == nil {
		return "", "", nil, graph.PropertyIndex{}, false
	}
	keys := make([]string, 0, len(predicates))
	for property := range predicates {
		if _, patternEquality := node.Props[property]; !patternEquality {
			keys = append(keys, property)
		}
	}
	sort.Strings(keys)
	for _, property := range keys {
		index, indexed := g.IndexCatalog().FindNodePropertyRangeIndex(node.Labels[0], property)
		if !indexed {
			continue
		}
		value, err := evalExpr(r, ctx, predicates[property])
		if err != nil {
			continue
		}
		values, ok := indexMembershipList(value)
		if !ok {
			continue
		}
		return node.Labels[0], property, values, index, true
	}
	return "", "", nil, graph.PropertyIndex{}, false
}

func relationshipSchemaMembershipIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, relationship RelElem, predicates map[string]Expr) (string, string, []any, graph.PropertyIndex, bool) {
	if len(relationship.Types) != 1 || len(relationship.DynamicTypes) != 0 || relationship.VarLength || g.IndexCatalog() == nil {
		return "", "", nil, graph.PropertyIndex{}, false
	}
	keys := make([]string, 0, len(predicates))
	for property := range predicates {
		if _, patternEquality := relationship.Props[property]; !patternEquality {
			keys = append(keys, property)
		}
	}
	sort.Strings(keys)
	for _, property := range keys {
		index, indexed := g.IndexCatalog().FindRelationshipPropertyRangeIndex(relationship.Types[0], property)
		if !indexed {
			continue
		}
		value, err := evalExpr(r, ctx, predicates[property])
		if err != nil {
			continue
		}
		values, ok := indexMembershipList(value)
		if !ok {
			continue
		}
		return relationship.Types[0], property, values, index, true
	}
	return "", "", nil, graph.PropertyIndex{}, false
}

func membershipIndexCandidates(values []any, lookup func(any) []uint64) []uint64 {
	seen := make(map[uint64]struct{})
	var candidates []uint64
	for _, value := range values {
		if value == nil {
			continue
		}
		for _, id := range lookup(value) {
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			candidates = append(candidates, id)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })
	return candidates
}

func membershipContainsNumeric(values []any) bool {
	for _, value := range values {
		switch value.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			return true
		}
	}
	return false
}

func intersectCompositePrefixCandidates(rangeIDs []uint64, prefix map[string]any, lookup func(map[string]any) []uint64) []uint64 {
	candidates := rangeIDs
	keys := make([]string, 0, len(prefix))
	for property := range prefix {
		keys = append(keys, property)
	}
	sort.Strings(keys)
	for _, property := range keys {
		value := prefix[property]
		var matches []uint64
		if membership, isMembership := value.(indexMembershipValues); isMembership {
			if len(membership.values) == 0 {
				return nil
			}
			seen := map[uint64]struct{}{}
			for _, item := range membership.values {
				for _, id := range lookup(map[string]any{property: item}) {
					if _, exists := seen[id]; !exists {
						seen[id] = struct{}{}
						matches = append(matches, id)
					}
				}
			}
			if len(matches) == 0 && hasNumericEqualityValue(map[string]any{property: membership}) {
				// Neo4j/Cypher numeric equality is cross-representation (e.g. 1
				// equals 1.0), while encoded postings can distinguish the values.
				// Keep the range candidates and let the original predicate decide.
				continue
			}
		} else {
			matches = lookup(map[string]any{property: value})
		}
		candidates = intersectRangeAndEqualityCandidates(candidates, matches)
	}
	return candidates
}

func nodeCompositeRangeCandidates(g *graph.Graph, label, property, operator string, bound any, prefix map[string]any) []uint64 {
	rangeIDs := g.NodeIDsByLabelPropRange(label, property, operator, bound)
	return intersectCompositePrefixCandidates(rangeIDs, prefix, func(values map[string]any) []uint64 {
		return g.NodeIDsByLabelProps(label, values)
	})
}

func nodeCompositeRangeCandidatesForPredicate(g *graph.Graph, label, property string, predicate IndexRangePredicate, bound any, prefix map[string]any, ctx *EvalCtx, r row) []uint64 {
	ids := nodeCompositeRangeCandidates(g, label, property, predicate.Operator, bound, prefix)
	if predicate.SecondOperator != "" {
		if second, err := evalExpr(r, ctx, predicate.SecondValue); err == nil && second != nil {
			if _, comparable := graph.CompareIndexValues(second, second); comparable {
				ids = intersectRangeCandidates(ids, g.NodeIDsByLabelPropRange(label, property, predicate.SecondOperator, second))
			}
		}
	}
	return ids
}

func relationshipCompositeRangeCandidates(g *graph.Graph, typ, property, operator string, bound any, prefix map[string]any) []uint64 {
	rangeIDs := g.RelIDsByTypePropRange(typ, property, operator, bound)
	return intersectCompositePrefixCandidates(rangeIDs, prefix, func(values map[string]any) []uint64 {
		return g.RelIDsByTypeProps(typ, values)
	})
}

func relationshipCompositeRangeCandidatesForPredicate(g *graph.Graph, typ, property string, predicate IndexRangePredicate, bound any, prefix map[string]any, ctx *EvalCtx, r row) []uint64 {
	ids := relationshipCompositeRangeCandidates(g, typ, property, predicate.Operator, bound, prefix)
	if predicate.SecondOperator != "" {
		if second, err := evalExpr(r, ctx, predicate.SecondValue); err == nil && second != nil {
			if _, comparable := graph.CompareIndexValues(second, second); comparable {
				ids = intersectRangeCandidates(ids, g.RelIDsByTypePropRange(typ, property, predicate.SecondOperator, second))
			}
		}
	}
	return ids
}

func isTextSearchOperator(operator string) bool {
	return operator == "STARTS WITH" || operator == "ENDS WITH" || operator == "CONTAINS"
}

func nodeSchemaRangeIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, ne NodeElem, predicates map[string]IndexRangePredicate) (string, string, IndexRangePredicate, any, bool) {
	if !supportsOrderedPropertyRanges(g) || len(ne.Labels) != 1 || len(ne.DynamicLabels) > 0 || g.IndexCatalog() == nil {
		return "", "", IndexRangePredicate{}, nil, false
	}
	keys := make([]string, 0, len(predicates))
	for key := range predicates {
		if _, patternEquality := ne.Props[key]; !patternEquality {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		predicate := predicates[key]
		indexType := "RANGE"
		if isTextSearchOperator(predicate.Operator) {
			indexType = "TEXT"
		}
		if _, ok := g.IndexCatalog().FindPropertyIndexByHint("NODE", ne.Labels[0], []string{key}, indexType); !ok {
			continue
		}
		value, err := evalExpr(r, ctx, predicate.Value)
		if err != nil || value == nil {
			continue
		}
		if isTextSearchOperator(predicate.Operator) {
			if _, text := value.(string); !text {
				continue
			}
		}
		if _, comparable := graph.CompareIndexValues(value, value); !comparable {
			continue // avoid pruning valid temporal/spatial/list comparisons we cannot order here
		}
		predicate, _, _ = evaluatedSecondRangeBound(ctx, r, predicate)
		return ne.Labels[0], key, predicate, value, true
	}
	return "", "", IndexRangePredicate{}, nil, false
}

func nodeSchemaSpatialIndexCandidatesForRow(g *graph.Graph, ctx *EvalCtx, r row, ne NodeElem, predicates map[string]SpatialIndexPredicate) ([]uint64, bool) {
	if len(ne.Labels) != 1 || len(ne.DynamicLabels) > 0 || g.IndexCatalog() == nil {
		return nil, false
	}
	for _, key := range sortedSpatialKeys(predicates) {
		if _, ok := g.IndexCatalog().FindNodePointIndex(ne.Labels[0], key); !ok {
			continue
		}
		box, ok := spatialBoxForRow(ctx, r, predicates[key])
		if !ok {
			continue
		}
		candidates, supported := spatialIndexCandidates(g, "NODE", ne.Labels[0], key, box)
		if supported {
			return candidates, true
		}
	}
	return nil, false
}

func relationshipSchemaSpatialIndexCandidatesForRow(g *graph.Graph, ctx *EvalCtx, r row, re RelElem, predicates map[string]SpatialIndexPredicate) ([]uint64, bool) {
	if len(re.Types) != 1 || len(re.DynamicTypes) > 0 || re.VarLength || g.IndexCatalog() == nil {
		return nil, false
	}
	for _, key := range sortedSpatialKeys(predicates) {
		if _, ok := g.IndexCatalog().FindRelationshipPointIndex(re.Types[0], key); !ok {
			continue
		}
		box, ok := spatialBoxForRow(ctx, r, predicates[key])
		if !ok {
			continue
		}
		candidates, supported := spatialIndexCandidates(g, "RELATIONSHIP", re.Types[0], key, box)
		if supported {
			return candidates, true
		}
	}
	return nil, false
}

type spatialCandidateBox struct {
	center                 PointValue
	minX, maxX, minY, maxY float64
	minZ, maxZ             float64
	empty                  bool
}

func spatialBoxForRow(ctx *EvalCtx, r row, predicate SpatialIndexPredicate) (spatialCandidateBox, bool) {
	var box spatialCandidateBox
	switch predicate.Kind {
	case "equality":
		pointValue, err := evalExpr(r, ctx, predicate.Point)
		if err != nil {
			return box, false
		}
		center, ok := pointValue.(PointValue)
		if !ok {
			return box, false
		}
		box.center = center
		box.minX, box.maxX = center.X, center.X
		box.minY, box.maxY = center.Y, center.Y
		box.minZ, box.maxZ = center.Z, center.Z
	case "bbox":
		lowerValue, err := evalExpr(r, ctx, predicate.LowerLeft)
		if err != nil {
			return box, false
		}
		upperValue, err := evalExpr(r, ctx, predicate.UpperRight)
		if err != nil {
			return box, false
		}
		lower, lowerOK := lowerValue.(PointValue)
		upper, upperOK := upperValue.(PointValue)
		if !lowerOK || !upperOK || lower.SRID != upper.SRID || lower.HasZ != upper.HasZ {
			return box, false
		}
		box.center = lower
		box.minX, box.maxX, box.minY, box.maxY = lower.X, upper.X, lower.Y, upper.Y
		box.minZ, box.maxZ = lower.Z, upper.Z
		box.empty = lower.Y > upper.Y
	case "distance":
		pointValue, err := evalExpr(r, ctx, predicate.Point)
		if err != nil {
			return box, false
		}
		center, ok := pointValue.(PointValue)
		if !ok {
			return box, false
		}
		radiusValue, err := evalExpr(r, ctx, predicate.Radius)
		if err != nil {
			return box, false
		}
		radius, ok := toFloat(radiusValue)
		if !ok || math.IsNaN(radius) || math.IsInf(radius, 0) {
			return box, false
		}
		box.center = center
		if radius < 0 {
			box.empty = true
		} else {
			box.minX, box.maxX, box.minY, box.maxY, box.minZ, box.maxZ = pointDistanceBounds(center, radius)
		}
	default:
		return box, false
	}
	return box, true
}

func spatialIndexCandidates(g *graph.Graph, entity, token, property string, box spatialCandidateBox) ([]uint64, bool) {
	if box.empty {
		return []uint64{}, true
	}
	query := func(minX, maxX float64) ([]uint64, bool) {
		if entity == "NODE" {
			return g.NodeIDsByLabelPropSpatialBox(token, property, box.center.SRID, box.center.HasZ, minX, maxX, box.minY, box.maxY, box.minZ, box.maxZ)
		}
		return g.RelIDsByTypePropSpatialBox(token, property, box.center.SRID, box.center.HasZ, minX, maxX, box.minY, box.maxY, box.minZ, box.maxZ)
	}
	if (box.center.SRID == 4326 || box.center.SRID == 4979) && box.minX > box.maxX {
		left, leftSupported := query(box.minX, 180)
		right, rightSupported := query(-180, box.maxX)
		if !leftSupported || !rightSupported {
			return nil, false
		}
		candidates := append(left, right...)
		sort.Slice(candidates, func(i, j int) bool { return candidates[i] < candidates[j] })
		return compactUint64(candidates), true
	}
	return query(box.minX, box.maxX)
}

func compactUint64(values []uint64) []uint64 {
	if len(values) < 2 {
		return values
	}
	out := values[:1]
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

func pointDistanceBounds(center PointValue, radius float64) (minX, maxX, minY, maxY, minZ, maxZ float64) {
	const epsilon = 1e-6
	radius += epsilon
	switch center.SRID {
	case 4326:
		const earthRadius = 6378139.0 // slightly below the distance kernel's radius, yielding a conservative box
		angular := radius / earthRadius
		lat := center.Y * math.Pi / 180
		latDelta := angular * 180 / math.Pi
		minY = math.Max(-90, center.Y-latDelta)
		maxY = math.Min(90, center.Y+latDelta)
		if angular >= math.Pi || center.Y-latDelta <= -90 || center.Y+latDelta >= 90 {
			minX, maxX = -180, 180
		} else {
			longitudeRatio := math.Sin(angular) / math.Cos(lat)
			if longitudeRatio >= 1 {
				minX, maxX = -180, 180
			} else {
				longitudeDelta := math.Asin(math.Max(-1, longitudeRatio)) * 180 / math.Pi
				minX, maxX = center.X-longitudeDelta, center.X+longitudeDelta
				if minX < -180 || maxX > 180 {
					minX, maxX = -180, 180
				}
			}
		}
	case 4979:
		// Vertical distance is exact and bounds Z. Use the full surface extent
		// to remain conservative for every supported altitude.
		minX, maxX, minY, maxY = -180, 180, -90, 90
		minZ, maxZ = center.Z-radius, center.Z+radius
		return
	default:
		minX, maxX = center.X-radius, center.X+radius
		minY, maxY = center.Y-radius, center.Y+radius
		if center.HasZ {
			minZ, maxZ = center.Z-radius, center.Z+radius
		}
	}
	return
}

func relationshipSchemaRangeIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, re RelElem, predicates map[string]IndexRangePredicate) (string, string, IndexRangePredicate, any, bool) {
	if !supportsOrderedPropertyRanges(g) || len(re.Types) != 1 || len(re.DynamicTypes) > 0 || re.VarLength || g.IndexCatalog() == nil {
		return "", "", IndexRangePredicate{}, nil, false
	}
	keys := make([]string, 0, len(predicates))
	for key := range predicates {
		if _, patternEquality := re.Props[key]; !patternEquality {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		predicate := predicates[key]
		indexType := "RANGE"
		if isTextSearchOperator(predicate.Operator) {
			indexType = "TEXT"
		}
		if _, ok := g.IndexCatalog().FindPropertyIndexByHint("RELATIONSHIP", re.Types[0], []string{key}, indexType); !ok {
			continue
		}
		value, err := evalExpr(r, ctx, predicate.Value)
		if err != nil || value == nil {
			continue
		}
		if isTextSearchOperator(predicate.Operator) {
			if _, text := value.(string); !text {
				continue
			}
		}
		if _, comparable := graph.CompareIndexValues(value, value); !comparable {
			continue // keep unsupported ordered types on the ordinary traversal path
		}
		predicate, _, _ = evaluatedSecondRangeBound(ctx, r, predicate)
		return re.Types[0], key, predicate, value, true
	}
	return "", "", IndexRangePredicate{}, nil, false
}

func supportsOrderedPropertyRanges(g *graph.Graph) bool {
	if g == nil {
		return false
	}
	indexer, ok := g.Engine().(interface{ SupportsOrderedPropertyRanges() bool })
	return ok && indexer.SupportsOrderedPropertyRanges()
}

func visitMatchPatternPredicates(patterns []Pattern, predicate Expr, visit func(Expr)) {
	if predicate != nil {
		visit(predicate)
	}
	var walk func(Pattern)
	walk = func(pattern Pattern) {
		if pattern.Where != nil {
			visit(pattern.Where)
		}
		if pattern.Prefix != nil {
			walk(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			if pattern.Quantified.Where != nil {
				visit(pattern.Quantified.Where)
			}
			walk(pattern.Quantified.Pattern)
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Where != nil {
					visit(value.Where)
				}
			case RelElem:
				if value.Where != nil {
					visit(value.Where)
				}
			}
		}
	}
	for _, pattern := range patterns {
		walk(pattern)
	}
}

// extractIndexEqualityPredicates finds constant/parameter equalities for
// matched node and relationship properties in a WHERE clause. The predicate
// remains in the query and is evaluated normally; these expressions only
// narrow indexed candidates.
func extractIndexEqualityPredicates(patterns []Pattern, predicate Expr) map[string]map[string]Expr {
	patternVariables := map[string]bool{}
	var collect func(Pattern)
	collect = func(pattern Pattern) {
		if pattern.Prefix != nil {
			collect(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			collect(pattern.Quantified.Pattern)
			return
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			case RelElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			}
		}
	}
	for _, pattern := range patterns {
		collect(pattern)
	}
	result := map[string]map[string]Expr{}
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
		if binary.Op != "=" {
			return
		}
		add := func(property, value Expr) {
			prop, ok := property.(PropExpr)
			if !ok || !authorizationConstantExpr(value) {
				return
			}
			variable, ok := prop.Target.(VarExpr)
			if !ok || !patternVariables[variable.Name] {
				return
			}
			if result[variable.Name] == nil {
				result[variable.Name] = map[string]Expr{}
			}
			result[variable.Name][prop.Key] = value
		}
		add(binary.L, binary.R)
		add(binary.R, binary.L)
	}
	visitMatchPatternPredicates(patterns, predicate, visit)
	return result
}

// extractIndexMembershipPredicates finds property IN constant-list predicates
// and same-property ORs of constant equality predicates. Membership candidates
// are kept separate from scalar equality probes because a list is a set of
// candidate values here, not a property value to compare directly.
func extractIndexMembershipPredicates(patterns []Pattern, predicate Expr) map[string]map[string]Expr {
	patternVariables := map[string]bool{}
	var collect func(Pattern)
	collect = func(pattern Pattern) {
		if pattern.Prefix != nil {
			collect(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			collect(pattern.Quantified.Pattern)
			return
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			case RelElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			}
		}
	}
	for _, pattern := range patterns {
		collect(pattern)
	}
	result := map[string]map[string]Expr{}
	type membership struct {
		variable string
		property string
		values   []Expr
	}
	propertyEquality := func(expression Expr) (membership, bool) {
		binary, ok := expression.(BinExpr)
		if !ok || binary.Op != "=" {
			return membership{}, false
		}
		add := func(property, value Expr) (membership, bool) {
			prop, ok := property.(PropExpr)
			if !ok || !authorizationConstantExpr(value) {
				return membership{}, false
			}
			variable, ok := prop.Target.(VarExpr)
			if !ok || !patternVariables[variable.Name] {
				return membership{}, false
			}
			return membership{variable: variable.Name, property: prop.Key, values: []Expr{value}}, true
		}
		if result, ok := add(binary.L, binary.R); ok {
			return result, true
		}
		return add(binary.R, binary.L)
	}
	var equalityDisjunction func(Expr) (membership, bool)
	equalityDisjunction = func(expression Expr) (membership, bool) {
		binary, ok := expression.(BinExpr)
		if !ok {
			return membership{}, false
		}
		if strings.EqualFold(binary.Op, "OR") {
			left, leftOK := equalityDisjunction(binary.L)
			right, rightOK := equalityDisjunction(binary.R)
			if !leftOK || !rightOK || !strings.EqualFold(left.variable, right.variable) || !strings.EqualFold(left.property, right.property) {
				return membership{}, false
			}
			left.values = append(left.values, right.values...)
			return left, true
		}
		return propertyEquality(expression)
	}
	add := func(variable, property string, expression Expr) {
		if result[variable] == nil {
			result[variable] = map[string]Expr{}
		}
		result[variable][property] = expression
	}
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
		if strings.EqualFold(binary.Op, "OR") {
			if disjunction, ok := equalityDisjunction(expression); ok && len(disjunction.values) > 1 {
				add(disjunction.variable, disjunction.property, ListExpr{Elems: disjunction.values})
			}
			return
		}
		if !strings.EqualFold(binary.Op, "IN") || !authorizationConstantExpr(binary.R) {
			return
		}
		property, ok := binary.L.(PropExpr)
		if !ok {
			return
		}
		variable, ok := property.Target.(VarExpr)
		if !ok || !patternVariables[variable.Name] {
			return
		}
		add(variable.Name, property.Key, indexMembershipInExpr{expression: binary.R})
	}
	visitMatchPatternPredicates(patterns, predicate, visit)
	return result
}

func extractIndexRangePredicates(patterns []Pattern, predicate Expr) map[string]map[string]IndexRangePredicate {
	patternVariables := map[string]bool{}
	var collect func(Pattern)
	collect = func(pattern Pattern) {
		if pattern.Prefix != nil {
			collect(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			collect(pattern.Quantified.Pattern)
			return
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			case RelElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			}
		}
	}
	for _, pattern := range patterns {
		collect(pattern)
	}
	result := map[string]map[string]IndexRangePredicate{}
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
		if operator != "<" && operator != "<=" && operator != ">" && operator != ">=" &&
			operator != "STARTS WITH" && operator != "ENDS WITH" && operator != "CONTAINS" {
			return
		}
		add := func(property, value Expr, op string) {
			prop, ok := property.(PropExpr)
			if !ok || !authorizationConstantExpr(value) {
				return
			}
			variable, ok := prop.Target.(VarExpr)
			if !ok || !patternVariables[variable.Name] {
				return
			}
			if result[variable.Name] == nil {
				result[variable.Name] = map[string]IndexRangePredicate{}
			}
			predicate, already := result[variable.Name][prop.Key]
			if !already {
				result[variable.Name][prop.Key] = IndexRangePredicate{Operator: op, Value: value}
			} else if predicate.SecondOperator == "" && (predicate.Operator[0] != op[0]) {
				predicate.SecondOperator, predicate.SecondValue = op, value
				result[variable.Name][prop.Key] = predicate
			}
		}
		add(binary.L, binary.R, operator)
		reversed := map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}[operator]
		add(binary.R, binary.L, reversed)
	}
	visitMatchPatternPredicates(patterns, predicate, visit)
	return result
}

func extractSpatialIndexPredicates(patterns []Pattern, predicate Expr) map[string]map[string]SpatialIndexPredicate {
	patternVariables := map[string]bool{}
	var collectPattern func(Pattern)
	collectPattern = func(pattern Pattern) {
		if pattern.Prefix != nil {
			collectPattern(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			collectPattern(pattern.Quantified.Pattern)
			return
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			case RelElem:
				if value.Var != "" {
					patternVariables[value.Var] = true
				}
			}
		}
	}
	for _, pattern := range patterns {
		collectPattern(pattern)
	}
	result := map[string]map[string]SpatialIndexPredicate{}
	add := func(propertyExpr Expr, predicate SpatialIndexPredicate, constants ...Expr) {
		property, ok := propertyExpr.(PropExpr)
		if !ok {
			return
		}
		variable, ok := property.Target.(VarExpr)
		if !ok || !patternVariables[variable.Name] {
			return
		}
		for _, expression := range constants {
			if !authorizationConstantExpr(expression) {
				return
			}
		}
		if result[variable.Name] == nil {
			result[variable.Name] = map[string]SpatialIndexPredicate{}
		}
		if _, already := result[variable.Name][property.Key]; !already {
			result[variable.Name][property.Key] = predicate
		}
	}
	var visit func(Expr)
	visit = func(expression Expr) {
		switch value := expression.(type) {
		case BinExpr:
			if strings.EqualFold(value.Op, "AND") {
				visit(value.L)
				visit(value.R)
				return
			}
			if value.Op == "=" {
				add(value.L, SpatialIndexPredicate{Kind: "equality", Point: value.R}, value.R)
				add(value.R, SpatialIndexPredicate{Kind: "equality", Point: value.L}, value.L)
			}
			leftCall, leftIsCall := value.L.(CallExpr)
			rightCall, rightIsCall := value.R.(CallExpr)
			if leftIsCall && (strings.EqualFold(leftCall.Name, "distance") || strings.EqualFold(leftCall.Name, "point.distance")) && len(leftCall.Args) == 2 {
				if value.Op == "<" || value.Op == "<=" {
					add(leftCall.Args[0], SpatialIndexPredicate{Kind: "distance", Operator: value.Op, Point: leftCall.Args[1], Radius: value.R}, leftCall.Args[1], value.R)
				}
			}
			if rightIsCall && (strings.EqualFold(rightCall.Name, "distance") || strings.EqualFold(rightCall.Name, "point.distance")) && len(rightCall.Args) == 2 {
				if value.Op == ">" || value.Op == ">=" {
					add(rightCall.Args[0], SpatialIndexPredicate{Kind: "distance", Operator: map[string]string{">": "<", ">=": "<="}[value.Op], Point: rightCall.Args[1], Radius: value.L}, rightCall.Args[1], value.L)
				}
			}
		case CallExpr:
			if (strings.EqualFold(value.Name, "withinbbox") || strings.EqualFold(value.Name, "point.withinbbox")) && len(value.Args) == 3 {
				add(value.Args[0], SpatialIndexPredicate{Kind: "bbox", Point: value.Args[0], LowerLeft: value.Args[1], UpperRight: value.Args[2]}, value.Args[1], value.Args[2])
			}
		}
	}
	visitMatchPatternPredicates(patterns, predicate, visit)
	return result
}

func sortedSpatialKeys(predicates map[string]SpatialIndexPredicate) []string {
	keys := make([]string, 0, len(predicates))
	for key := range predicates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func patternsWithIndexPredicates(patterns []Pattern, predicates map[string]map[string]Expr) []Pattern {
	if len(predicates) == 0 {
		return patterns
	}
	result := make([]Pattern, len(patterns))
	for i, pattern := range patterns {
		if pattern.Quantified != nil {
			copy := pattern
			copy.Quantified = &QuantifiedPattern{Pattern: patternsWithIndexPredicates([]Pattern{pattern.Quantified.Pattern}, predicates)[0], Min: pattern.Quantified.Min, Max: pattern.Quantified.Max, Where: pattern.Quantified.Where}
			result[i] = copy
			continue
		}
		copy := pattern
		copy.Elements = append([]PatternElem(nil), pattern.Elements...)
		for j, element := range copy.Elements {
			switch value := element.(type) {
			case NodeElem:
				if len(predicates[value.Var]) == 0 {
					continue
				}
				value.Props = mergeIndexPredicates(value.Props, predicates[value.Var])
				copy.Elements[j] = value
			case RelElem:
				if len(predicates[value.Var]) == 0 {
					continue
				}
				value.Props = mergeIndexPredicates(value.Props, predicates[value.Var])
				copy.Elements[j] = value
			}
		}
		result[i] = copy
	}
	return result
}

func mergeIndexPredicates(properties map[string]Expr, predicates map[string]Expr) map[string]Expr {
	merged := make(map[string]Expr, len(properties)+len(predicates))
	for key, expression := range properties {
		merged[key] = expression
	}
	for key, expression := range predicates {
		if _, exists := merged[key]; !exists {
			merged[key] = expression
		}
	}
	return merged
}

// hasNumericEqualityValue indicates whether an empty exact posting lookup must
// fall back to equality verification for Cypher's cross-numeric comparisons.
// Lists and maps are recursive property values, so nested INTEGER/FLOAT pairs
// also require the fallback.
func hasNumericEqualityValue(values map[string]any) bool {
	for _, value := range values {
		if containsNumericEqualityValue(value) {
			return true
		}
	}
	return false
}

func containsNumericEqualityValue(value any) bool {
	switch item := value.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	case []any:
		for _, child := range item {
			if containsNumericEqualityValue(child) {
				return true
			}
		}
	case indexMembershipValues:
		for _, child := range item.values {
			if containsNumericEqualityValue(child) {
				return true
			}
		}
	case map[string]any:
		for _, child := range item {
			if containsNumericEqualityValue(child) {
				return true
			}
		}
	case []int64:
		return len(item) > 0
	case []float64:
		return len(item) > 0
	case []float32:
		return len(item) > 0
	}
	return false
}

func expandNode(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, ne NodeElem) ([]matchFrame, error) {
	var out []matchFrame
	for _, fr := range frames {
		if bound, ok := fr.r[ne.Var]; ok && ne.Var != "" {
			n, isNode := bound.(*graph.Node)
			if isNode {
				ctx.recordDBHits(1)
				if ctx.matchPatternHits != nil {
					ctx.matchPatternHits.NodeRows++
					if ctx.plannerHashJoinScanVar == ne.Var {
						ctx.matchPatternHits.NodeScan++
					}
				}
			}
			if isNode && nodeMatches(n, ne, fr.r, ctx) {
				if nodeInlinePredicateIsDeferred(fr.r, ctx, ne, n) {
					fr.deferredInlineWhere = append(fr.deferredInlineWhere, ne.Where)
				}
				fr.path = append(fr.path, n)
				out = append(out, fr)
			}
			continue
		}
		var ids []uint64
		allNodeScan := false
		var coveredIndexProperties []string
		indexProbed := false
		indexProbeReads := int64(1)
		modeledLabelProfileHits := false
		var resolvedDynamicLabels []string
		dynamicLabelsResolved := false
		if plannerSchemaIndexAllowed(ctx, ne.Var) {
			if candidates, indexed := nodeSchemaSpatialIndexCandidatesForRow(g, ctx, fr.r, ne, ctx.spatialIndexPredicates[ne.Var]); indexed {
				indexProbed = true
				ids = candidates
			} else if label, key, equalities, predicate, bound, indexed := nodeSchemaCompositeRangeIndexProbeForRow(g, ctx, fr.r, ne, ctx.indexPredicates[ne.Var], ctx.indexMembershipPredicates[ne.Var], ctx.rangeIndexPredicates[ne.Var]); indexed {
				indexProbed = true
				ids = nodeCompositeRangeCandidatesForPredicate(g, label, key, predicate, bound, equalities, ctx, fr.r)
				if len(ids) > 0 {
					if index, _, found := g.IndexCatalog().FindNodeCompositeRangeIndex(label, equalities, key); found {
						coveredIndexProperties = append([]string(nil), index.Properties...)
					}
				}
				if len(ids) == 0 && hasNumericEqualityValue(equalities) {
					ids = g.NodesByLabel(label)
					coveredIndexProperties = nil
				}
				if order := ctx.rangeIndexOrder; order != nil && order.Variable == ne.Var && order.Property == key {
					if len(order.Properties) > 1 {
						if err := sortIDsByProperties(ids, order.Properties, indexOrderDirections(order), func(id uint64, property string) any {
							if node := g.Node(id); node != nil {
								return node.Props[property]
							}
							return nil
						}); err != nil {
							return nil, err
						}
					}
					if order.Desc && len(order.Properties) <= 1 {
						reverseIDs(ids)
					}
					if order.EarlyStopAfter > 0 && len(ids) > order.EarlyStopAfter {
						if order.ProbeBeyondEarlyStop {
							ctx.recordDBHits(1)
							if order.ProfileProbeRow && ctx.matchPatternHits != nil {
								ctx.matchPatternHits.NodeIndexProbeRows++
							}
						}
						ids = ids[:order.EarlyStopAfter]
					}
				}
			} else if label, key, values, _, indexed := nodeSchemaMembershipIndexProbeForRow(g, ctx, fr.r, ne, ctx.indexMembershipPredicates[ne.Var]); indexed {
				indexProbed = true
				indexProbeReads = max(int64(1), distinctIndexMembershipProbeCount(values))
				ids = membershipIndexCandidates(values, func(value any) []uint64 {
					return g.NodeIDsByLabelProp(label, key, value)
				})
				if len(ids) == 0 && membershipContainsNumeric(values) {
					// Indexed numeric encodings can differ despite Cypher numeric
					// equality; preserve semantics if every exact posting misses.
					ids = g.NodesByLabel(label)
				}
			} else if label, values, ok := nodeSchemaIndexProbeForRow(g, ctx, fr.r, ne, ctx.indexPredicates[ne.Var]); ok {
				indexProbed = true
				if candidates := g.NodeIDsByLabelProps(label, values); len(candidates) > 0 {
					ids = candidates
				} else if hasNumericEqualityValue(values) {
					// Numeric equality can equate integer and float values whose point
					// index encodings differ, so an empty posting list is only a miss
					// when verified against the label scan. Non-numeric misses do not
					// need a fallback scan.
					ids = g.NodesByLabel(label)
				}
			} else if label, key, predicate, value, ok := nodeSchemaRangeIndexProbeForRow(g, ctx, fr.r, ne, ctx.rangeIndexPredicates[ne.Var]); ok {
				indexProbed = true
				if isTextSearchOperator(predicate.Operator) {
					if text, ok := value.(string); ok {
						var postingWork int64
						var measured bool
						ids, postingWork, measured = g.NodeIDsByLabelPropTextWithWork(label, key, predicate.Operator, text)
						if measured {
							ctx.recordDBHits(postingWork)
						}
					}
				} else {
					ids = g.NodeIDsByLabelPropRange(label, key, predicate.Operator, value)
				}
				if predicate.SecondOperator != "" {
					if second, err := evalExpr(fr.r, ctx, predicate.SecondValue); err == nil && second != nil {
						ids = intersectRangeCandidates(ids, g.NodeIDsByLabelPropRange(label, key, predicate.SecondOperator, second))
					}
				}
				if order := ctx.rangeIndexOrder; order != nil && order.Variable == ne.Var && order.Property == key {
					if len(order.Properties) > 1 {
						if err := sortIDsByProperties(ids, order.Properties, indexOrderDirections(order), func(id uint64, property string) any {
							if node := g.Node(id); node != nil {
								return node.Props[property]
							}
							return nil
						}); err != nil {
							return nil, err
						}
					}
					if order.Desc && len(order.Properties) <= 1 {
						reverseIDs(ids)
					}
					if order.EarlyStopAfter > 0 && len(ids) > order.EarlyStopAfter {
						if order.ProbeBeyondEarlyStop {
							ctx.recordDBHits(1)
							if order.ProfileProbeRow && ctx.matchPatternHits != nil {
								ctx.matchPatternHits.NodeIndexProbeRows++
							}
						}
						ids = ids[:order.EarlyStopAfter]
					}
				}
			} else if label, key, value, ok := nodeIndexProbeForRow(g, ctx, fr.r, ne); ok { // implies exactly one label
				indexProbed = true
				// A point lookup narrows candidates via the secondary index; nodeMatches below still verifies
				// every constraint. An empty result is not proof of no match — value equality can coerce across
				// numeric types while index keys are exact — so fall back to scanning that single label.
				if cand := g.NodeIDsByLabelProp(label, key, value); len(cand) > 0 {
					ids = cand
				} else if hasNumericEqualityValue(map[string]any{key: value}) {
					ids = g.NodesByLabel(label)
				}
			}
		}
		if !indexProbed && !modeledLabelProfileHits {
			if ne.LabelExpr != nil && staticLabelNegationOnly(*ne.LabelExpr) && ctx.dbHits != nil {
				all := g.Nodes()
				ids = make([]uint64, len(all))
				for j, n := range all {
					ids[j] = n.ID
				}
				allNodeScan = true
			} else if candidates, ok := staticLabelExpressionCandidateIDs(g, ne.LabelExpr); ok {
				ids = candidates
				if ctx.dbHits != nil {
					if profiledIDs, hits, supported := staticNodePatternLabelExpressionProfile(g, ne.LabelExpr); supported {
						ids = profiledIDs
						ctx.recordDBHits(hits)
						modeledLabelProfileHits = true
					}
				}
			} else if len(ne.DynamicLabels) > 0 && !dynamicNodeLabelsHaveRegisteredUserFunction(ne) {
				if candidates, labels, ok := dynamicNodeLabelCandidates(g, ctx, fr.r, ne); ok {
					ids = candidates
					resolvedDynamicLabels = labels
					dynamicLabelsResolved = true
				} else {
					all := g.Nodes()
					ids = make([]uint64, len(all))
					for j, n := range all {
						ids[j] = n.ID
					}
				}
			} else if len(ne.Labels) > 0 {
				if len(ne.Labels) == 1 && ctx.dbHits != nil {
					// Neo4j charges one lookup in addition to the rows yielded by a
					// static NodeByLabelScan, also when the label has no nodes.
					ctx.recordDBHits(1)
				}
				// Multiple static labels are an intersection. Scan the smallest label
				// posting list and let nodeMatches verify the remaining labels instead
				// of materializing the entire graph.
				if len(ne.Labels) == 2 && ctx.dbHits != nil {
					expression := LabelExpr{
						Op:    "and",
						Left:  &LabelExpr{Op: "name", Name: ne.Labels[0]},
						Right: &LabelExpr{Op: "name", Name: ne.Labels[1]},
					}
					if profiledIDs, hits, supported := staticLabelExpressionProfile(g, &expression); supported {
						ids = profiledIDs
						ctx.recordDBHits(hits)
						modeledLabelProfileHits = true
					}
				}
				rarest := ne.Labels[0]
				for _, label := range ne.Labels[1:] {
					if g.NodeCountByLabel(label) < g.NodeCountByLabel(rarest) {
						rarest = label
					}
				}
				if !modeledLabelProfileHits {
					ids = g.NodesByLabel(rarest)
				}
			} else {
				all := g.Nodes()
				ids = make([]uint64, len(all))
				for j, n := range all {
					ids[j] = n.ID
				}
				allNodeScan = true
			}
		}
		if allNodeScan && ne.LabelExpr != nil && staticLabelNegationOnly(*ne.LabelExpr) {
			// The all-node pipeline visits every candidate; the filter below owns
			// the per-node negated-label membership work.
			ctx.recordDBHits(1)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.NodeScan += int64(len(ids)) + 1
			}
		} else if allNodeScan {
			// Neo4j charges one iterator-open hit in addition to the node records
			// visited by an AllNodesScan.
			ctx.recordDBHits(1)
		}
		if indexProbed {
			// Point seeks perform one probe. Membership seeks perform one probe
			// per distinct non-null lookup value; returned entity records are
			// counted separately in the candidate loop below.
			ctx.recordDBHits(indexProbeReads)
		}
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.NodeRows += int64(len(ids))
		}
		for _, id := range ids {
			if err := ctx.checkCancelled(); err != nil {
				return nil, err
			}
			n := g.Node(id)
			if !modeledLabelProfileHits {
				ctx.recordDBHits(1)
			}
			if len(coveredIndexProperties) > 0 {
				ctx.markEntityPropertiesCovered(n, coveredIndexProperties)
			}
			matched := false
			if dynamicLabelsResolved {
				matched = nodeMatchesWithDynamicLabels(n, ne, fr.r, ctx, resolvedDynamicLabels)
			} else {
				matched = nodeMatches(n, ne, fr.r, ctx)
			}
			if allNodeScan && ne.LabelExpr != nil && staticLabelNegationOnly(*ne.LabelExpr) && ctx.inlineFilterProfile != nil && ne.Var != "" {
				ctx.recordDBHits(1)
				ctx.inlineFilterProfile.record(exprText(LabeledExpr{Value: VarExpr{Name: ne.Var}, Expr: *ne.LabelExpr}), 1, boolInt64(matched), 1, 0)
			}
			if !matched {
				continue
			}
			nr := cloneRow(fr.r)
			if ne.Var != "" {
				nr[ne.Var] = n
			}
			path := append(append([]any(nil), fr.path...), n)
			deferred := append([]Expr(nil), fr.deferredInlineWhere...)
			if nodeInlinePredicateIsDeferred(fr.r, ctx, ne, n) {
				deferred = append(deferred, ne.Where)
			}
			out = append(out, matchFrame{r: nr, path: path, deferredInlineWhere: deferred})
		}
	}
	return out, nil
}

func distinctIndexMembershipProbeCount(values []any) int64 {
	var unique []any
	for _, value := range values {
		if value == nil {
			continue
		}
		duplicate := false
		for _, prior := range unique {
			if valuesEqual(value, prior) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			unique = append(unique, value)
		}
	}
	return int64(len(unique))
}

// dynamicNodeLabelCandidates uses a dynamic label as a token-lookup anchor.
// Dynamic and static labels are conjunctive in a node pattern, so scanning the
// rarest requested label is complete; nodeMatches verifies every remaining
// pattern predicate before returning a row.
func dynamicNodeLabelCandidates(g *graph.Graph, ctx *EvalCtx, r row, node NodeElem) ([]uint64, []string, bool) {
	if g == nil || ctx == nil || len(node.DynamicLabels) == 0 {
		return nil, nil, false
	}
	labels, err := evalDynamicLabels(r, ctx, node.DynamicLabels)
	if err != nil {
		// Leave validation/error reporting to nodeMatches so malformed dynamic
		// token values retain the normal matching error path.
		return nil, nil, false
	}
	if len(labels) == 0 {
		return []uint64{}, labels, true
	}
	anchor := labels[0]
	for _, label := range labels[1:] {
		if g.NodeCountByLabel(label) < g.NodeCountByLabel(anchor) {
			anchor = label
		}
	}
	for _, label := range node.Labels {
		if g.NodeCountByLabel(label) < g.NodeCountByLabel(anchor) {
			anchor = label
		}
	}
	return g.NodesByLabel(anchor), labels, true
}

func dynamicNodeLabelsHaveRegisteredUserFunction(node NodeElem) bool {
	for _, expression := range node.DynamicLabels {
		if expressionHasRegisteredUserFunction(expression) {
			return true
		}
	}
	return false
}

// staticLabelExpressionProfile provides Neo4j's operator-level dbHits for the
// direct static label intersection and union operators. The evaluator still
// verifies each candidate with nodeMatches; PROFILE accounts the storage work
// represented by the chosen operator, not those in-memory verification steps.
func staticLabelExpressionProfile(g *graph.Graph, expression *LabelExpr) ([]uint64, int64, bool) {
	if g == nil || expression == nil || expression.Left == nil || expression.Right == nil {
		return nil, 0, false
	}
	if positive, negative, ok := staticLabelSubtractionOperands(*expression); ok {
		positiveIDs, _ := staticLabelExpressionCandidateIDs(g, &positive)
		negativeIDs, _ := staticLabelExpressionCandidateIDs(g, &negative)
		ids, _ := staticLabelExpressionCandidateIDs(g, expression)
		return ids, labelSubtractionScanHits(positiveIDs, negativeIDs), true
	}
	left, leftOK := staticLabelExpressionCandidateIDs(g, expression.Left)
	right, rightOK := staticLabelExpressionCandidateIDs(g, expression.Right)
	if !leftOK || !rightOK || expression.Left.Op != "name" || expression.Right.Op != "name" {
		return nil, 0, false
	}
	switch expression.Op {
	case "and":
		rightSet := make(map[uint64]struct{}, len(right))
		for _, id := range right {
			rightSet[id] = struct{}{}
		}
		intersection := make([]uint64, 0)
		for _, id := range left {
			if _, exists := rightSet[id]; exists {
				intersection = append(intersection, id)
			}
		}
		return intersection, labelIntersectionScanHits(left, right), true
	case "or":
		ids, _ := staticLabelExpressionCandidateIDs(g, expression)
		hits := int64(len(left) + len(right) + 2)
		return ids, hits, true
	default:
		return nil, 0, false
	}
}

// labelIntersectionScanHits returns the PROFILE hits of an ordered merge over
// two label postings. Opening each posting is one hit and so is every node a
// cursor lands on; a cursor that falls behind seeks straight to the other one.
// Both ID lists must be in ascending order.
func labelIntersectionScanHits(left, right []uint64) int64 {
	hits := int64(2)
	if len(left) == 0 || len(right) == 0 {
		return hits + int64(min(len(left), 1))
	}
	hits += 2
	i, j := 0, 0
	for {
		switch {
		case left[i] == right[j]:
			if i++; i == len(left) {
				return hits
			}
			hits++
			if j++; j == len(right) {
				return hits
			}
			hits++
		case left[i] < right[j]:
			if i = seekPosting(left, i+1, right[j]); i == len(left) {
				return hits
			}
			hits++
		default:
			if j = seekPosting(right, j+1, left[i]); j == len(right) {
				return hits
			}
			hits++
		}
	}
}

// labelSubtractionScanHits is the counterpart of labelIntersectionScanHits for
// positive&!negative: every positive node is read, and the negative cursor moves
// only as far as needed to decide each of them.
func labelSubtractionScanHits(positive, negative []uint64) int64 {
	hits := int64(2 + len(positive))
	if len(positive) == 0 || len(negative) == 0 {
		return hits
	}
	hits++
	j, matched := 0, false
	for _, id := range positive {
		if matched {
			if j++; j == len(negative) {
				return hits
			}
			hits++
		}
		if negative[j] < id {
			if j = seekPosting(negative, j+1, id); j == len(negative) {
				return hits
			}
			hits++
		}
		matched = negative[j] == id
	}
	return hits
}

func seekPosting(ids []uint64, from int, target uint64) int {
	return from + sort.Search(len(ids)-from, func(offset int) bool { return ids[from+offset] >= target })
}

func staticNodePatternLabelExpressionProfile(g *graph.Graph, expression *LabelExpr) ([]uint64, int64, bool) {
	return staticLabelExpressionProfile(g, expression)
}

func staticLabelExpressionCandidateIDs(g *graph.Graph, expression *LabelExpr) ([]uint64, bool) {
	if g == nil || expression == nil {
		return nil, false
	}
	switch expression.Op {
	case "name":
		if expression.Name == "" {
			return nil, false
		}
		return g.NodesByLabel(expression.Name), true
	case "and":
		if expression.Left == nil || expression.Right == nil {
			return nil, false
		}
		if positive, negative, subtraction := staticLabelSubtractionOperands(*expression); subtraction {
			positiveIDs, positiveOK := staticLabelExpressionCandidateIDs(g, &positive)
			negativeIDs, negativeOK := staticLabelExpressionCandidateIDs(g, &negative)
			if !positiveOK || !negativeOK {
				return nil, false
			}
			negativeSet := make(map[uint64]struct{}, len(negativeIDs))
			for _, id := range negativeIDs {
				negativeSet[id] = struct{}{}
			}
			remaining := make([]uint64, 0, len(positiveIDs))
			for _, id := range positiveIDs {
				if _, excluded := negativeSet[id]; !excluded {
					remaining = append(remaining, id)
				}
			}
			return remaining, true
		}
		left, leftOK := staticLabelExpressionCandidateIDs(g, expression.Left)
		right, rightOK := staticLabelExpressionCandidateIDs(g, expression.Right)
		if !leftOK {
			return right, rightOK
		}
		if !rightOK || len(left) <= len(right) {
			return left, true
		}
		return right, true
	case "or":
		if expression.Left == nil || expression.Right == nil {
			return nil, false
		}
		left, leftOK := staticLabelExpressionCandidateIDs(g, expression.Left)
		right, rightOK := staticLabelExpressionCandidateIDs(g, expression.Right)
		if !leftOK || !rightOK {
			return nil, false
		}
		seen := make(map[uint64]struct{}, len(left)+len(right))
		union := make([]uint64, 0, len(left)+len(right))
		for _, id := range left {
			if _, exists := seen[id]; !exists {
				seen[id] = struct{}{}
				union = append(union, id)
			}
		}
		for _, id := range right {
			if _, exists := seen[id]; !exists {
				seen[id] = struct{}{}
				union = append(union, id)
			}
		}
		sort.Slice(union, func(i, j int) bool { return union[i] < union[j] })
		return union, true
	case "not":
		if expression.Left == nil {
			return nil, false
		}
		excluded, ok := staticLabelExpressionCandidateIDs(g, expression.Left)
		if !ok {
			return nil, false
		}
		excludedSet := make(map[uint64]struct{}, len(excluded))
		for _, id := range excluded {
			excludedSet[id] = struct{}{}
		}
		all := g.Nodes()
		remaining := make([]uint64, 0, len(all)-len(excluded))
		for _, node := range all {
			if _, isExcluded := excludedSet[node.ID]; !isExcluded {
				remaining = append(remaining, node.ID)
			}
		}
		return remaining, true
	default:
		return nil, false
	}
}

func staticLabelSubtractionOperands(expression LabelExpr) (positive, negative LabelExpr, ok bool) {
	if expression.Op != "and" || expression.Left == nil || expression.Right == nil {
		return LabelExpr{}, LabelExpr{}, false
	}
	if expression.Left.Op == "not" && expression.Left.Left != nil && staticPositiveLabelTree(*expression.Left.Left) && staticPositiveLabelTree(*expression.Right) {
		return *expression.Right, *expression.Left.Left, true
	}
	if expression.Right.Op == "not" && expression.Right.Left != nil && staticPositiveLabelTree(*expression.Right.Left) && staticPositiveLabelTree(*expression.Left) {
		return *expression.Left, *expression.Right.Left, true
	}
	return LabelExpr{}, LabelExpr{}, false
}

func staticPositiveLabelTree(expression LabelExpr) bool {
	switch expression.Op {
	case "name":
		return expression.Name != ""
	case "and", "or":
		return expression.Left != nil && expression.Right != nil &&
			staticPositiveLabelTree(*expression.Left) && staticPositiveLabelTree(*expression.Right)
	default:
		return false
	}
}

func staticLabelExpressionTree(expression LabelExpr) bool {
	switch expression.Op {
	case "name":
		return expression.Name != ""
	case "and", "or":
		return expression.Left != nil && expression.Right != nil &&
			staticLabelExpressionTree(*expression.Left) && staticLabelExpressionTree(*expression.Right)
	case "not":
		return expression.Left != nil && staticPositiveLabelTree(*expression.Left)
	default:
		return false
	}
}

func reverseIDs(ids []uint64) {
	for left, right := 0, len(ids)-1; left < right; left, right = left+1, right-1 {
		ids[left], ids[right] = ids[right], ids[left]
	}
}

func sortIDsByProperties(ids []uint64, properties []string, directions []bool, value func(uint64, string) any) error {
	type keyedID struct {
		id   uint64
		keys []any
	}
	ordered := make([]keyedID, len(ids))
	for index, id := range ids {
		keys := make([]any, len(properties))
		for keyIndex, property := range properties {
			keys[keyIndex] = value(id, property)
		}
		ordered[index] = keyedID{id: id, keys: keys}
	}
	var sortErr error
	sort.SliceStable(ordered, func(left, right int) bool {
		if sortErr != nil {
			return false
		}
		for keyIndex := range ordered[left].keys {
			comparison, err := compareTotal(ordered[left].keys[keyIndex], ordered[right].keys[keyIndex])
			if err != nil {
				sortErr = err
				return false
			}
			if comparison != 0 {
				if keyIndex < len(directions) && directions[keyIndex] {
					return comparison > 0
				}
				return comparison < 0
			}
		}
		return false
	})
	if sortErr != nil {
		return sortErr
	}
	for index := range ids {
		ids[index] = ordered[index].id
	}
	return nil
}

func expandRel(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, re RelElem, next NodeElem, patternIndexes ...int) ([]matchFrame, int64, int64, error) {
	var out []matchFrame
	var matchedInputRows int64
	var consumedInputRows int64
	patternIndex := -1
	if len(patternIndexes) > 0 {
		patternIndex = patternIndexes[0]
	}
	seenBoundPairs := make(map[profiledBoundPair]int64)
	seenBoundPairPriorGroups := make(map[profiledBoundPair]int64)
	seenInputNodesWithPriorGroups := make(map[uint64]struct{})
	var distinctExpansionEndpoints int64
	var relationshipGroupProbes int64
	var adjacencyReads int64
	partialAdjacency := false
	defer func() {
		if ctx == nil || ctx.matchPatternHits == nil || patternIndex < 0 ||
			(len(seenBoundPairs) == 0 && distinctExpansionEndpoints == 0 && relationshipGroupProbes == 0 && adjacencyReads == 0) {
			return
		}
		if originalIndex, ok := ctx.matchPatternRelationshipIndexes[patternIndex]; ok {
			patternIndex = originalIndex
		}
		if ctx.matchPatternHits.RelationshipExpansions == nil {
			ctx.matchPatternHits.RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement)
		}
		measurement := ctx.matchPatternHits.RelationshipExpansions[patternIndex]
		measurement.DistinctExpansionEndpoints += distinctExpansionEndpoints
		measurement.RelationshipGroupProbes += relationshipGroupProbes
		measurement.AdjacencyReads += adjacencyReads
		measurement.PartialAdjacency = measurement.PartialAdjacency || partialAdjacency
		measurement.DistinctInputNodesWithPriorRelationshipGroups += int64(len(seenInputNodesWithPriorGroups))
		if ctx.matchPatternHits.distinctBoundPairsByPattern == nil {
			ctx.matchPatternHits.distinctBoundPairsByPattern = make(map[int]map[profiledBoundPair]int64)
		}
		globalPairs := ctx.matchPatternHits.distinctBoundPairsByPattern[patternIndex]
		if globalPairs == nil {
			globalPairs = make(map[profiledBoundPair]int64)
			ctx.matchPatternHits.distinctBoundPairsByPattern[patternIndex] = globalPairs
		}
		for pair, relationshipCount := range seenBoundPairs {
			if _, alreadyMeasured := globalPairs[pair]; alreadyMeasured {
				continue
			}
			globalPairs[pair] = relationshipCount
			measurement.DistinctBoundPairs++
			measurement.DistinctBoundPairRelations += relationshipCount
			if seenBoundPairPriorGroups[pair] > 0 {
				measurement.DistinctBoundPairsWithPriorRelationshipGroups++
			}
		}
		ctx.matchPatternHits.RelationshipExpansions[patternIndex] = measurement
	}()
	for _, fr := range frames {
		inputOutputStart := len(out)
		// The current node is the last element of the concrete path (works
		// for both named and anonymous node patterns).
		pv, ok := fr.path[len(fr.path)-1].(*graph.Node)
		if !ok {
			continue
		}
		consumedInputRows++
		// Handle variable-length relationships.
		if re.VarLength {
			frames, err := expandVarLength(g, ctx, fr, pv, re, next)
			if err != nil {
				return nil, 0, consumedInputRows, err
			}
			out = append(out, frames...)
			if len(out) > inputOutputStart {
				matchedInputRows++
			}
			continue
		}
		var dir graph.Direction
		switch re.Dir {
		case DirOutgoing:
			dir = graph.Outgoing
		case DirIncoming:
			dir = graph.Incoming
		default:
			dir = graph.Either
		}
		dynamicTypeAnchor := relTypeLookupForRow(ctx, fr.r, re)
		var inputPriorRelationshipGroupProbes int64
		if ctx.matchPatternHits != nil {
			if relationshipType := relationshipTypeForLookup(re, dynamicTypeAnchor); relationshipType != "" {
				inputPriorRelationshipGroupProbes = g.RelationshipTypeGroupsBefore(pv.ID, relationshipType)
				relationshipGroupProbes += inputPriorRelationshipGroupProbes
				if inputPriorRelationshipGroupProbes > 0 {
					seenInputNodesWithPriorGroups[pv.ID] = struct{}{}
				}
			}
		}
		var rels []*graph.Relationship
		var coveredIndexProperties []string
		indexedLookup := false
		indexedRangeLookup := false
		indexProbed := false
		var relationshipIndexDBHits int64
		if ids, indexed := relationshipSchemaSpatialIndexCandidatesForRow(g, ctx, fr.r, re, ctx.spatialIndexPredicates[re.Var]); indexed {
			indexedLookup = true
			indexProbed = true
			rels = make([]*graph.Relationship, 0, len(ids))
			for _, id := range ids {
				if rel := g.Rel(id); rel != nil {
					ctx.recordDBHits(1)
					rels = append(rels, rel)
				}
			}
		} else if typ, key, equalities, predicate, bound, indexed := relationshipSchemaCompositeRangeIndexProbeForRow(g, ctx, fr.r, re, ctx.indexPredicates[re.Var], ctx.indexMembershipPredicates[re.Var], ctx.rangeIndexPredicates[re.Var]); indexed {
			indexedLookup = true
			indexedRangeLookup = true
			indexProbed = true
			ids := relationshipCompositeRangeCandidatesForPredicate(g, typ, key, predicate, bound, equalities, ctx, fr.r)
			if len(ids) > 0 {
				if index, _, found := g.IndexCatalog().FindRelationshipCompositeRangeIndex(typ, equalities, key); found {
					coveredIndexProperties = append([]string(nil), index.Properties...)
				}
			}
			if len(ids) == 0 && hasNumericEqualityValue(equalities) {
				rels = relationshipNeighborsForMatch(g, ctx, pv.ID, dir, relationshipTypeForLookup(re, dynamicTypeAnchor))
				indexedLookup = false
				coveredIndexProperties = nil
			}
			if order := ctx.rangeIndexOrder; order != nil && order.Variable == re.Var && order.Property == key {
				if len(order.Properties) > 1 {
					if err := sortIDsByProperties(ids, order.Properties, indexOrderDirections(order), func(id uint64, property string) any {
						if relationship := g.Rel(id); relationship != nil {
							return relationship.Props[property]
						}
						return nil
					}); err != nil {
						return nil, 0, consumedInputRows, err
					}
				}
				if order.Desc && len(order.Properties) <= 1 {
					reverseIDs(ids)
				}
			}
			if rels == nil {
				rels = make([]*graph.Relationship, 0, len(ids))
				for _, id := range ids {
					if rel := g.Rel(id); rel != nil {
						ctx.recordDBHits(1)
						rels = append(rels, rel)
					}
				}
			}
		} else if typ, key, values, _, indexed := relationshipSchemaMembershipIndexProbeForRow(g, ctx, fr.r, re, ctx.indexMembershipPredicates[re.Var]); indexed {
			indexedLookup = true
			indexProbed = true
			ids := membershipIndexCandidates(values, func(value any) []uint64 {
				return g.RelIDsByTypeProp(typ, key, value)
			})
			if len(ids) == 0 && membershipContainsNumeric(values) {
				// Keep the numeric cross-representation fallback used by scalar
				// index seeks; the MATCH predicate still verifies every candidate.
				rels = relationshipNeighborsForMatch(g, ctx, pv.ID, dir, relationshipTypeForLookup(re, dynamicTypeAnchor))
				indexedLookup = false
			}
			if rels == nil {
				rels = make([]*graph.Relationship, 0, len(ids))
				for _, id := range ids {
					if rel := g.Rel(id); rel != nil {
						ctx.recordDBHits(1)
						rels = append(rels, rel)
					}
				}
			}
		} else if typ, values, indexed := relationshipSchemaIndexProbeForRow(g, ctx, fr.r, re, ctx.indexPredicates[re.Var]); indexed {
			indexedLookup = true
			indexProbed = true
			ids := g.RelIDsByTypeProps(typ, values)
			rels = make([]*graph.Relationship, 0, len(ids))
			for _, id := range ids {
				if rel := g.Rel(id); rel != nil {
					ctx.recordDBHits(1)
					rels = append(rels, rel)
				}
			}
			if len(rels) == 0 && hasNumericEqualityValue(values) {
				// Preserve cross-numeric Cypher equality when exact posting
				// encodings differ; otherwise an empty seek remains empty.
				rels = relationshipNeighborsForMatch(g, ctx, pv.ID, dir, relationshipTypeForLookup(re, dynamicTypeAnchor))
				indexedLookup = false
			}
		} else if typ, key, predicate, value, indexed := relationshipSchemaRangeIndexProbeForRow(g, ctx, fr.r, re, ctx.rangeIndexPredicates[re.Var]); indexed {
			indexedLookup = true
			indexedRangeLookup = true
			indexProbed = true
			var ids []uint64
			if isTextSearchOperator(predicate.Operator) {
				if text, ok := value.(string); ok {
					postingIDs, postingWork, measured := g.RelIDsByTypePropTextWithWork(typ, key, predicate.Operator, text)
					ids = postingIDs
					if measured {
						ctx.recordDBHits(postingWork)
						relationshipIndexDBHits += postingWork
					}
				}
			} else {
				ids = g.RelIDsByTypePropRange(typ, key, predicate.Operator, value)
			}
			if predicate.SecondOperator != "" {
				if second, err := evalExpr(fr.r, ctx, predicate.SecondValue); err == nil && second != nil {
					ids = intersectRangeCandidates(ids, g.RelIDsByTypePropRange(typ, key, predicate.SecondOperator, second))
				}
			}
			if order := ctx.rangeIndexOrder; order != nil && order.Variable == re.Var && order.Property == key {
				if len(order.Properties) > 1 {
					if err := sortIDsByProperties(ids, order.Properties, indexOrderDirections(order), func(id uint64, property string) any {
						if relationship := g.Rel(id); relationship != nil {
							return relationship.Props[property]
						}
						return nil
					}); err != nil {
						return nil, 0, consumedInputRows, err
					}
				}
				if order.Desc && len(order.Properties) <= 1 {
					reverseIDs(ids)
				}
			}
			rels = make([]*graph.Relationship, 0, len(ids))
			for _, id := range ids {
				if rel := g.Rel(id); rel != nil {
					ctx.recordDBHits(1)
					relationshipIndexDBHits++
					rels = append(rels, rel)
				}
			}
		}
		if indexProbed {
			ctx.recordDBHits(1)
			if indexedRangeLookup {
				relationshipIndexDBHits++
			}
		}
		if relationshipIndexDBHits > 0 && ctx.matchPatternHits != nil {
			ctx.matchPatternHits.RelationshipIndexDBHits += relationshipIndexDBHits
			ctx.matchPatternHits.RelationshipIndexRows += int64(len(rels))
		}
		boundEndpointLookup := false
		if rels == nil && !indexedRangeLookup {
			if next.Var != "" {
				if bound, exists := fr.r[next.Var]; exists {
					if boundNode, ok := bound.(*graph.Node); ok && boundNode != nil {
						rels, boundEndpointLookup = g.RelationshipsBetweenNodes(pv.ID, boundNode.ID, dir, relationshipTypeForLookup(re, dynamicTypeAnchor))
					}
				}
			}
			if rels == nil {
				rels = relationshipNeighborsForMatch(g, ctx, pv.ID, dir, relationshipTypeForLookup(re, dynamicTypeAnchor))
			}
		}
		if ctx.matchPatternHits != nil && !boundEndpointLookup {
			adjacencyReads += slottedAdjacencyReads(g, pv.ID, dir, relationshipTypesForAdjacency(re, dynamicTypeAnchor))
		}
		if boundEndpointLookup && !indexedLookup {
			// Count the endpoint-pair index lookup even when no edge matches,
			// then count each relationship record fetched from the posting list.
			ctx.recordDBHits(1 + int64(len(rels)))
		}
		if boundEndpointLookup && next.Var != "" {
			if bound, exists := fr.r[next.Var]; exists {
				if boundNode, ok := bound.(*graph.Node); ok && boundNode != nil {
					pair := profiledBoundPair{
						start: pv.ID, end: boundNode.ID,
						typ: relationshipTypeForLookup(re, dynamicTypeAnchor), direction: int(re.Dir),
					}
					if _, seen := seenBoundPairs[pair]; !seen {
						seenBoundPairs[pair] = int64(len(rels))
						seenBoundPairPriorGroups[pair] = inputPriorRelationshipGroupProbes
					}
				}
			}
		}
		sortRelationshipCandidatesForOrderedTarget(rels, pv.ID, next.Var, ctx.orderedPathNodeIDs)
		recordRelationshipCandidateVisits(ctx, patternIndex, int64(len(rels)))
		var inputOutputRows int64
		var seenInputEndpoints map[uint64]struct{}
		if ctx.matchPatternHits != nil {
			seenInputEndpoints = make(map[uint64]struct{}, min(len(rels), 8))
		}
		limitReached := false
		for _, rel := range rels {
			if !indexedLookup && !boundEndpointLookup {
				ctx.recordDBHits(1)
			}
			if err := ctx.checkCancelled(); err != nil {
				return nil, 0, consumedInputRows, err
			}
			if rel.Start != pv.ID && rel.End != pv.ID {
				continue
			}
			if !orientationOk(rel, pv.ID, re.Dir) {
				continue
			}
			// A relationship may appear only once within a single path.
			if !ctx.repeatableElements && relUsed(fr.path, rel.ID) {
				continue
			}
			if len(coveredIndexProperties) > 0 {
				ctx.markEntityPropertiesCovered(rel, coveredIndexProperties)
			}
			// An already-bound relationship variable acts as a filter: only the
			// specific bound relationship satisfies the pattern element.
			if brv, rok := fr.r[re.Var]; rok && re.Var != "" {
				if brel, isRel := brv.(*graph.Relationship); isRel && rel.ID != brel.ID {
					continue
				}
			}
			if !relMatches(rel, re, fr.r, ctx) {
				continue
			}
			other := rel.End
			if other == pv.ID {
				other = rel.Start
			}
			var on *graph.Node
			if next.Var != "" {
				if bound, exists := fr.r[next.Var]; exists {
					boundNode, matches := boundRelationshipEndpoint(bound, other)
					if !matches {
						continue
					}
					// Expand(Into) already has the endpoint in the input row. Reuse
					// that entity instead of looking it up again by ID.
					on = boundNode
				}
			}
			if on == nil {
				on = g.Node(other)
				ctx.recordDBHits(1)
				ctx.relationshipEndpointNodeDBHits++
			}
			if on == nil {
				continue
			}
			if seenInputEndpoints != nil {
				if _, seen := seenInputEndpoints[on.ID]; !seen {
					seenInputEndpoints[on.ID] = struct{}{}
					distinctExpansionEndpoints++
				}
			}
			if ctx.acyclic && nodeUsed(fr.path, on.ID) {
				continue
			}
			nr := cloneRow(fr.r)
			if re.Var != "" {
				nr[re.Var] = rel
			}
			if next.Var != "" {
				nr[next.Var] = on
			}
			if !nodeMatches(on, next, nr, ctx) {
				continue
			}
			path := append(append([]any(nil), fr.path...), rel, on)
			deferred := append([]Expr(nil), fr.deferredInlineWhere...)
			if relationshipInlinePredicateIsDeferred(fr.r, ctx, re, rel) {
				deferred = append(deferred, re.Where)
			}
			if nodeInlinePredicateIsDeferred(nr, ctx, next, on) {
				deferred = append(deferred, next.Where)
			}
			inputOutputRows++
			if ctx.matchOutputLimit <= 0 || len(out) < ctx.matchOutputLimit {
				out = append(out, matchFrame{r: nr, path: path, deferredInlineWhere: deferred})
			}
			if ctx.matchOutputLimit > 0 && len(out) >= ctx.matchOutputLimit {
				if ctx.probeOrderedOutputLimitGroup && ctx.orderedLimitGroupTracker != nil {
					limitReached = true
					continue
				}
				if ctx.probeOrderedOutputLimitReadAhead && !indexedLookup && !boundEndpointLookup {
					// The pull after the cap is observable even when it discovers
					// end-of-stream rather than another relationship record.
					ctx.recordDBHits(1)
					if ctx.matchPatternHits != nil {
						ctx.matchPatternHits.OrderedOutputLimitProbeHits++
					}
					recordOrderedOutputLimitProbe(ctx, patternIndex)
				}
				if inputOutputRows > 0 {
					matchedInputRows++
				}
				partialAdjacency = true
				return out, matchedInputRows, consumedInputRows, nil
			}
		}
		if ctx.probeOrderedOutputLimitGroup && ctx.orderedLimitGroupTracker != nil {
			ctx.orderedLimitGroupTracker.record(inputOutputRows)
		}
		if inputOutputRows > 0 {
			matchedInputRows++
		}
		if limitReached {
			partialAdjacency = true
			return out, matchedInputRows, consumedInputRows, nil
		}
	}
	return out, matchedInputRows, consumedInputRows, nil
}

// sortRelationshipCandidatesForOrderedTarget preserves a proven nested-loop
// node-id order: for each already-ordered input row, visit newly bound target
// nodes by id, keeping parallel relationships to one target adjacent.
func sortRelationshipCandidatesForOrderedTarget(rels []*graph.Relationship, sourceID uint64, targetVariable string, order []IndexOrderTieBreaker) {
	if targetVariable == "" || len(rels) < 2 {
		return
	}
	var descending bool
	found := false
	for _, tieBreaker := range order {
		if tieBreaker.Variable == targetVariable {
			descending = tieBreaker.Desc
			found = true
			break
		}
	}
	if !found {
		return
	}
	sort.SliceStable(rels, func(left, right int) bool {
		leftTarget := relOtherEndpointID(rels[left], sourceID)
		rightTarget := relOtherEndpointID(rels[right], sourceID)
		if leftTarget != rightTarget {
			if descending {
				return leftTarget > rightTarget
			}
			return leftTarget < rightTarget
		}
		return rels[left].ID < rels[right].ID
	})
}

func relOtherEndpointID(relationship *graph.Relationship, sourceID uint64) uint64 {
	if relationship.End == sourceID {
		return relationship.Start
	}
	return relationship.End
}

func relationshipNeighborsForMatch(g *graph.Graph, ctx *EvalCtx, nodeID uint64, dir graph.Direction, typ string) []*graph.Relationship {
	if ctx != nil && ctx.optionalExpandAdjacencyProfile && ctx.matchPatternHits != nil {
		// An OptionalExpand adjacency cursor examines the node's whole adjacency
		// list before applying direction/type predicates. Neo4j attributes hits
		// only to candidates accepted by those access predicates, not to the
		// cursor-open operation or irrelevant incoming/outgoing relationships.
		relationships := g.Neighbors(nodeID, graph.Either, "")
		var candidates int64
		ctx.matchPatternHits.OptionalExpandProfiled = true
		for _, relationship := range relationships {
			if typ != "" && relationship.Type != typ {
				continue
			}
			switch dir {
			case graph.Outgoing:
				if relationship.Start == nodeID {
					candidates++
				}
			case graph.Incoming:
				if relationship.End == nodeID {
					candidates++
				}
			default:
				if relationship.Start == nodeID || relationship.End == nodeID {
					candidates++
				}
			}
		}
		ctx.matchPatternHits.OptionalExpandDBHits += candidates
		ctx.recordDBHits(1)
		return relationships
	}
	// Opening an in-memory adjacency cursor is not itself a PROFILE dbHit.
	// The expansion loop accounts for each relationship examined (and, when
	// needed, each endpoint node fetched), matching Neo4j's record-access
	// accounting instead of charging one synthetic hit per input row.
	return g.Neighbors(nodeID, dir, typ)
}

// denseNodeDegree is the relationship count above which Neo4j's record store
// groups a node's relationships by type (db.relationship_grouping_threshold).
const denseNodeDegree = 50

// slottedAdjacencyReads returns the dbHits Neo4j 5.26 SLOTTED charges to expand
// one node. A sparse node has a single relationship chain, so its record and
// the whole chain are read whatever the type and direction. A dense node reads
// its record, the group records in type order until one lies beyond the last
// requested type, and then only the matching relationships. While a requested
// type has no token yet, every type name is looked up again for each row.
func slottedAdjacencyReads(g *graph.Graph, nodeID uint64, dir graph.Direction, types []string) int64 {
	reads := int64(1)
	if len(types) != 0 {
		known := g.Types()
		if slices.ContainsFunc(types, func(typ string) bool { return !slices.Contains(known, typ) }) {
			reads += int64(len(types))
		}
	}
	relationships := g.Neighbors(nodeID, graph.Either, "")
	if len(relationships) <= denseNodeDegree {
		return reads + int64(len(relationships))
	}
	groups := make(map[string]struct{})
	var matching int64
	for _, relationship := range relationships {
		groups[relationship.Type] = struct{}{}
		if (len(types) == 0 || slices.Contains(types, relationship.Type)) &&
			(dir == graph.Either || dir == graph.Outgoing && relationship.Start == nodeID ||
				dir == graph.Incoming && relationship.End == nodeID) {
			matching++
		}
	}
	groupReads := int64(len(groups))
	if len(types) != 0 {
		var requested int64
		for _, typ := range types {
			through := g.RelationshipTypeGroupsBefore(nodeID, typ) + 1
			if _, present := groups[typ]; present {
				through++
			}
			requested = max(requested, through)
		}
		groupReads = min(groupReads, requested)
	}
	return reads + groupReads + matching
}

// relationshipTypesForAdjacency lists the types an expansion can restrict its
// relationship chains to. An empty list means that every type is read.
func relationshipTypesForAdjacency(re RelElem, dynamicTypeAnchor string) []string {
	if typ := relationshipTypeForLookup(re, dynamicTypeAnchor); typ != "" {
		return []string{typ}
	}
	return re.Types
}

// boundRelationshipEndpoint reports whether a row binding is a live node at
// the relationship endpoint. Keeping this check isolated makes the
// Expand(Into) reuse contract independently measurable and testable.
func boundRelationshipEndpoint(binding any, endpoint uint64) (*graph.Node, bool) {
	node, ok := binding.(*graph.Node)
	if !ok || node == nil || node.Deleted || node.ID != endpoint {
		return nil, false
	}
	return node, true
}

// expandVarLength matches a variable-length relationship [*min..max] between
// the previous node and a next node matching `next`. A breadth-first walk
// avoids infinite loops on cyclic graphs (each hop extends distinct paths).
// relUsed reports whether a relationship with the given id already appears in
// the concrete path (relationship uniqueness within a single path).
func relUsed(path []any, relID uint64) bool {
	for _, el := range path {
		if r, ok := el.(*graph.Relationship); ok && r.ID == relID {
			return true
		}
	}
	return false
}

func nodeUsed(path []any, nodeID uint64) bool {
	for _, el := range path {
		if node, ok := el.(*graph.Node); ok && node.ID == nodeID {
			return true
		}
	}
	return false
}

func expandVarLength(g *graph.Graph, ctx *EvalCtx, fr matchFrame, start *graph.Node, re RelElem, next NodeElem) ([]matchFrame, error) {
	minH, maxH := re.MinHops, re.MaxHops
	if minH < 0 {
		minH = 1 // bare * (or *..n) matches one or more
	}
	if maxH < 0 {
		maxH = -1 // unbounded
	}
	var out []matchFrame
	// A bound list of relationships drives the traversal: follow exactly those
	// relationships, in order (Neo4j's [rels*] construct).
	if re.Var != "" {
		if lst, isList := fr.r[re.Var].([]any); isList {
			return expandVarLengthFromList(g, ctx, fr, start, re, next, lst)
		}
	}
	if shortestPathCanUseTargetGuide(ctx, fr, re, next, minH) {
		frames, handled, err := expandShortestPathToBoundTarget(g, ctx, fr, start, re, next, minH, maxH)
		if err != nil || handled {
			return frames, err
		}
	}
	dynamicTypeAnchor := relTypeLookupForRow(ctx, fr.r, re)
	// BFS. Neo4j variable-length traversal never reuses a relationship
	// (which bounds the search and terminates on cycles while still allowing
	// node revisits). We track visited relationship IDs per path, seeded with
	// every relationship already present earlier in the concrete path so that a
	// later segment cannot reuse one bound by an earlier segment.
	type state struct {
		node  *graph.Node
		rels  []*graph.Relationship
		nodes []*graph.Node
		seen  map[uint64]bool
	}
	seed := make(map[uint64]bool)
	if !ctx.repeatableElements {
		for _, el := range fr.path {
			if r, ok := el.(*graph.Relationship); ok {
				seed[r.ID] = true
			}
		}
	}
	queue := []state{{node: start, seen: seed}}
	profiledEndpointNodes := map[uint64]struct{}{}
	shortestNodeDepth := map[uint64]int{}
	queuedShortestNodeDepth := map[[2]uint64]bool{}
	if ctx.pathSelectorGraphShortest {
		if minH == 0 {
			shortestNodeDepth[start.ID] = 0
		}
		if ctx.pathSelectorDeduplicateShortest {
			queuedShortestNodeDepth[[2]uint64{start.ID, 0}] = true
		}
	}
	stopAtDepth := -1
	shortestGroups := map[int]bool{}
	targetBound := ctx.pathSelectorBoundTarget && next.Var != "" && fr.r[next.Var] != nil
	if !targetBound {
		selected, handled, err := expandRankedShortestToUnboundTargets(g, ctx, fr, start, re, next, minH, maxH)
		if err != nil || handled {
			return selected, err
		}
	}
	for len(queue) > 0 {
		if err := ctx.checkCancelled(); err != nil {
			return nil, err
		}
		cur := queue[0]
		queue = queue[1:]
		h := len(cur.rels)
		if stopAtDepth >= 0 && h > stopAtDepth {
			break
		}
		if ctx.pathSelectorGraphShortest {
			if shortest, seen := shortestNodeDepth[cur.node.ID]; seen && h > shortest {
				continue
			}
			if _, seen := shortestNodeDepth[cur.node.ID]; !seen {
				shortestNodeDepth[cur.node.ID] = h
			}
		}
		endBindings := fr.r
		if next.Where != nil {
			endBindings = cloneRow(fr.r)
			if re.Var != "" {
				rels := make([]any, len(cur.rels))
				for i := range cur.rels {
					rels[i] = cur.rels[i]
				}
				endBindings[re.Var] = rels
			}
			if next.Var != "" {
				endBindings[next.Var] = cur.node
			}
		}
		if h >= minH && nodeMatchesVariablePathEndpoint(cur.node, next, endBindings, ctx) {
			// If the end node variable is already bound, the path must end there.
			endOk := true
			if bn, bound := fr.r[next.Var]; bound && next.Var != "" {
				if bn.(*graph.Node) != cur.node {
					endOk = false
				}
			}
			if endOk {
				// The start node is already the tail of fr.path; extend with
				// rel+node per hop.
				ext := make(PathValue, 0, 2*h)
				for i := range cur.rels {
					ext = append(ext, cur.rels[i], cur.nodes[i])
				}
				pval := append(append(PathValue(nil), fr.path...), ext...)
				nr := cloneRow(fr.r)
				if re.Var != "" {
					// A variable-length relationship variable binds to a list
					// of the relationships in the segment.
					rels := make([]any, len(cur.rels))
					for i := range cur.rels {
						rels[i] = cur.rels[i]
					}
					nr[re.Var] = rels
				}
				if next.Var != "" {
					nr[next.Var] = cur.node
				}
				deferred := append([]Expr(nil), fr.deferredInlineWhere...)
				if nodeInlinePredicateIsDeferred(nr, ctx, next, cur.node) {
					deferred = append(deferred, next.Where)
				}
				out = append(out, matchFrame{r: nr, path: pval, deferredInlineWhere: deferred})
				if targetBound {
					switch ctx.pathSelector {
					case "ANY":
						if len(out) >= ctx.pathSelectorCount {
							return out, nil
						}
					case "ANY_SHORTEST", "ALL_SHORTEST":
						stopAtDepth = h
					case "SHORTEST":
						if len(out) >= ctx.pathSelectorCount {
							stopAtDepth = h
						}
					case "SHORTEST_GROUPS":
						shortestGroups[h] = true
						if len(shortestGroups) >= ctx.pathSelectorCount {
							stopAtDepth = h
						}
					}
				}
			}
		}
		if stopAtDepth >= 0 && h >= stopAtDepth {
			continue
		}
		if maxH >= 0 && h >= maxH {
			continue
		}
		var dir graph.Direction
		switch re.Dir {
		case DirOutgoing:
			dir = graph.Outgoing
		case DirIncoming:
			dir = graph.Incoming
		default:
			dir = graph.Either
		}
		relCandidates := g.Neighbors(cur.node.ID, dir, relationshipTypeForLookup(re, dynamicTypeAnchor))
		recordVariableLengthAdjacencyHits(ctx, cur.node.ID, int64(len(relCandidates)))
		for _, rel := range relCandidates {
			if err := ctx.checkCancelled(); err != nil {
				return nil, err
			}
			if !ctx.repeatableElements && cur.seen[rel.ID] {
				continue // relationship already used in this path
			}
			if !orientationOk(rel, cur.node.ID, re.Dir) {
				continue
			}
			if !relMatches(rel, re, fr.r, ctx) {
				continue
			}
			other := rel.End
			if other == cur.node.ID {
				other = rel.Start
			}
			on := g.Node(other)
			recordVariableLengthEndpointHit(ctx, other, profiledEndpointNodes)
			if on == nil {
				continue
			}
			if ctx.acyclic {
				repeated := nodeUsed(fr.path, on.ID)
				for _, visited := range cur.nodes {
					if visited.ID == on.ID {
						repeated = true
						break
					}
				}
				if repeated {
					continue
				}
			}
			nrels := append(append([]*graph.Relationship(nil), cur.rels...), rel)
			nnodes := append(append([]*graph.Node(nil), cur.nodes...), on)
			nseen := make(map[uint64]bool, len(cur.seen)+1)
			for id := range cur.seen {
				nseen[id] = true
			}
			nseen[rel.ID] = true
			if ctx.pathSelectorGraphShortest {
				nextDepth := h + 1
				if shortest, seen := shortestNodeDepth[on.ID]; seen && nextDepth > shortest {
					continue
				}
				if _, seen := shortestNodeDepth[on.ID]; !seen {
					shortestNodeDepth[on.ID] = nextDepth
				}
				key := [2]uint64{on.ID, uint64(nextDepth)}
				if ctx.pathSelectorDeduplicateShortest && queuedShortestNodeDepth[key] {
					continue
				}
				queuedShortestNodeDepth[key] = true
			}
			queue = append(queue, state{node: on, rels: nrels, nodes: nnodes, seen: nseen})
		}
	}
	return out, nil
}

func recordVariableLengthAdjacencyHits(ctx *EvalCtx, nodeID uint64, relationshipCandidates int64) {
	ctx.recordDBHits(relationshipCandidates)
	if relationshipCandidates > 0 && ctx.optionalHashJoinPrefixLabelProfile {
		if ctx.profiledOptionalHashJoinAdjacency != nil {
			if _, seen := ctx.profiledOptionalHashJoinAdjacency[nodeID]; seen {
				return
			}
			ctx.profiledOptionalHashJoinAdjacency[nodeID] = struct{}{}
		}
		if ctx.matchPatternHits != nil {
			ctx.matchPatternHits.VariableLengthAdjacencyOpens++
		}
		// Opening a non-empty adjacency cursor is a separate storage read from
		// consuming the relationship records it yields. PROFILE reports both.
		ctx.recordDBHits(1)
	}
}

func recordVariableLengthEndpointHit(ctx *EvalCtx, nodeID uint64, profiledEndpointNodes map[uint64]struct{}) {
	if ctx.matchPatternHits == nil {
		ctx.recordDBHits(1)
		return
	}
	if _, seen := profiledEndpointNodes[nodeID]; seen {
		return
	}
	// A PROFILE operator reuses an endpoint node already materialized by
	// another path branch; count that node-record access once per variable-
	// length expansion, while still counting each relationship.
	profiledEndpointNodes[nodeID] = struct{}{}
	ctx.recordDBHits(1)
}

func nodeMatchesVariablePathEndpoint(node *graph.Node, pattern NodeElem, bindings row, ctx *EvalCtx) bool {
	profile := ctx != nil && ctx.inlineFilterProfile != nil && node != nil && pattern.Var != "" && len(pattern.Labels) > 0 &&
		pattern.LabelExpr == nil && len(pattern.DynamicLabels) == 0 && len(pattern.Props) == 0 && pattern.Where == nil
	if !profile {
		return nodeMatches(node, pattern, bindings, ctx)
	}
	before := int64(0)
	if ctx.dbHits != nil {
		before = ctx.dbHits.Load()
	}
	started := time.Now()
	matched := nodeMatches(node, pattern, bindings, ctx)
	hits := int64(0)
	if ctx.dbHits != nil {
		hits = ctx.dbHits.Load() - before
	}
	expression := HasLabelExpr{Var: pattern.Var, Labels: append([]string(nil), pattern.Labels...)}
	ctx.inlineFilterProfile.record(exprText(expression), 1, boolInt64(matched), hits, time.Since(started).Microseconds())
	return matched
}

func shortestPathCanUseTargetGuide(ctx *EvalCtx, fr matchFrame, re RelElem, next NodeElem, minH int) bool {
	if !ctx.pathSelectorBoundTarget || minH > 1 || re.Where != nil || next.Where != nil || re.Var != "" && fr.r[re.Var] != nil {
		return false
	}
	switch ctx.pathSelector {
	case "ANY_SHORTEST", "ALL_SHORTEST":
		return ctx.pathSelectorCount == 1
	case "SHORTEST", "SHORTEST_GROUPS":
		return ctx.pathSelectorCount > 0
	default:
		return false
	}
}

// expandShortestPathToBoundTarget first walks backwards from a bound end node
// to find its shortest distance map, then expands only forward edges that lie
// on a shortest route. This avoids enumerating dead-end paths and longer
// alternatives before selecting a shortest path. Predicates whose scope
// depends on the completed relationship list stay on the ordinary matcher.
func expandShortestPathToBoundTarget(g *graph.Graph, ctx *EvalCtx, fr matchFrame, start *graph.Node, re RelElem, next NodeElem, minH, maxH int) ([]matchFrame, bool, error) {
	target, ok := fr.r[next.Var].(*graph.Node)
	if !ok || target == nil || start == nil {
		return nil, false, nil
	}
	if start.ID == target.ID && (minH > 0 || ctx.pathSelectorCount > 1) {
		// A non-empty cycle may be the shortest admissible route back to the
		// same node; and ranked selectors may need non-empty paths after the
		// zero-length path. The ordinary matcher handles both cases.
		return nil, false, nil
	}
	if !nodeMatches(target, next, fr.r, ctx) {
		return []matchFrame{}, true, nil
	}
	if start.ID == target.ID {
		bindings := cloneRow(fr.r)
		if re.Var != "" {
			bindings[re.Var] = []any{}
		}
		bindings[next.Var] = target
		return []matchFrame{{r: bindings, path: append(PathValue(nil), fr.path...), deferredInlineWhere: fr.deferredInlineWhere}}, true, nil
	}
	// On very small graphs, building a reverse distance map can cost more than
	// the ordinary bounded BFS that already stops after the requested kth path
	// or length group. Keep that cheaper path for ranked selectors; the guide is
	// intended to avoid large dead-end regions, not add work to tiny graphs.
	if ctx.pathSelectorCount > 1 && g.NodeCount() < 16 {
		return nil, false, nil
	}
	types := relationshipTypeForLookup(re, relTypeLookupForRow(ctx, fr.r, re))
	blockedRelationships := make(map[uint64]bool)
	blockedNodes := make(map[uint64]bool)
	for _, element := range fr.path {
		if relationship, ok := element.(*graph.Relationship); ok && !ctx.repeatableElements {
			blockedRelationships[relationship.ID] = true
		}
		if node, ok := element.(*graph.Node); ok && node.ID != start.ID && ctx.acyclic {
			blockedNodes[node.ID] = true
		}
	}
	type queueEntry struct {
		node  uint64
		depth int
	}
	distance := map[uint64]int{target.ID: 0}
	queue := []queueEntry{{node: target.ID}}
	shortest := -1
	ranked := ctx.pathSelectorCount > 1
	for len(queue) > 0 {
		if err := ctx.checkCancelled(); err != nil {
			return nil, true, err
		}
		current := queue[0]
		queue = queue[1:]
		if !ranked && shortest >= 0 && current.depth >= shortest {
			continue
		}
		candidates := g.Neighbors(current.node, graph.Either, types)
		ctx.recordDBHits(int64(len(candidates)))
		for _, relationship := range candidates {
			if blockedRelationships[relationship.ID] || !relMatches(relationship, re, fr.r, ctx) {
				continue
			}
			previous := relationship.End
			if previous == current.node {
				previous = relationship.Start
			}
			if !orientationOk(relationship, previous, re.Dir) || blockedNodes[previous] {
				continue
			}
			if _, seen := distance[previous]; seen {
				continue
			}
			distance[previous] = current.depth + 1
			ctx.recordDBHits(1)
			if previous == start.ID {
				if shortest < 0 || current.depth+1 < shortest {
					shortest = current.depth + 1
				}
				continue
			}
			if maxH < 0 || current.depth+1 < maxH {
				queue = append(queue, queueEntry{node: previous, depth: current.depth + 1})
			}
		}
	}
	if shortest < 0 {
		return []matchFrame{}, true, nil
	}
	if shortest > maxH && maxH >= 0 || shortest < minH {
		return []matchFrame{}, true, nil
	}

	type pathState struct {
		node  *graph.Node
		rels  []*graph.Relationship
		nodes []*graph.Node
		seen  map[uint64]bool
	}
	seed := make(map[uint64]bool, len(blockedRelationships))
	for id := range blockedRelationships {
		seed[id] = true
	}
	queuePaths := []pathState{{node: start, seen: seed}}
	var out []matchFrame
	stopAfterOne := ctx.pathSelector == "ANY_SHORTEST" || ctx.pathSelector == "SHORTEST"
	cutoff := -1
	shortestGroups := make(map[int]bool)
	for len(queuePaths) > 0 {
		if err := ctx.checkCancelled(); err != nil {
			return nil, true, err
		}
		current := queuePaths[0]
		queuePaths = queuePaths[1:]
		depth := len(current.rels)
		if ranked && cutoff >= 0 && depth > cutoff {
			break
		}
		if !ranked && depth == shortest {
			if current.node.ID == target.ID && nodeMatches(current.node, next, fr.r, ctx) {
				path := append(PathValue(nil), fr.path...)
				for index, relationship := range current.rels {
					path = append(path, relationship, current.nodes[index])
				}
				bindings := cloneRow(fr.r)
				if re.Var != "" {
					relationships := make([]any, len(current.rels))
					for index, relationship := range current.rels {
						relationships[index] = relationship
					}
					bindings[re.Var] = relationships
				}
				bindings[next.Var] = target
				out = append(out, matchFrame{r: bindings, path: path, deferredInlineWhere: fr.deferredInlineWhere})
				if stopAfterOne {
					return out, true, nil
				}
			}
			continue
		}
		if ranked && depth > 0 && depth >= minH && current.node.ID == target.ID && nodeMatches(current.node, next, fr.r, ctx) {
			path := append(PathValue(nil), fr.path...)
			for index, relationship := range current.rels {
				path = append(path, relationship, current.nodes[index])
			}
			bindings := cloneRow(fr.r)
			if re.Var != "" {
				relationships := make([]any, len(current.rels))
				for index, relationship := range current.rels {
					relationships[index] = relationship
				}
				bindings[re.Var] = relationships
			}
			bindings[next.Var] = target
			out = append(out, matchFrame{r: bindings, path: path, deferredInlineWhere: fr.deferredInlineWhere})
			switch ctx.pathSelector {
			case "SHORTEST":
				if len(out) >= ctx.pathSelectorCount {
					cutoff = depth
				}
			case "SHORTEST_GROUPS":
				shortestGroups[depth] = true
				if len(shortestGroups) >= ctx.pathSelectorCount {
					cutoff = depth
				}
			}
			continue
		}
		if ranked && cutoff >= 0 && depth >= cutoff || maxH >= 0 && depth >= maxH {
			continue
		}
		candidates := g.Neighbors(current.node.ID, graph.Either, types)
		ctx.recordDBHits(int64(len(candidates)))
		for _, relationship := range candidates {
			if current.seen[relationship.ID] || !orientationOk(relationship, current.node.ID, re.Dir) || !relMatches(relationship, re, fr.r, ctx) {
				continue
			}
			other := relationship.End
			if other == current.node.ID {
				other = relationship.Start
			}
			remaining, reachesTarget := distance[other]
			if !reachesTarget || !ranked && remaining != shortest-depth-1 {
				continue
			}
			if ranked && maxH >= 0 && depth+1+remaining > maxH || ranked && cutoff >= 0 && depth+1+remaining > cutoff {
				continue
			}
			node := g.Node(other)
			ctx.recordDBHits(1)
			if node == nil || ctx.acyclic && (nodeUsed(fr.path, node.ID) || nodeSequenceUsed(current.nodes, node.ID)) {
				continue
			}
			relationships := append(append([]*graph.Relationship(nil), current.rels...), relationship)
			nodes := append(append([]*graph.Node(nil), current.nodes...), node)
			seen := make(map[uint64]bool, len(current.seen)+1)
			for id := range current.seen {
				seen[id] = true
			}
			seen[relationship.ID] = true
			queuePaths = append(queuePaths, pathState{node: node, rels: relationships, nodes: nodes, seen: seen})
		}
	}
	return out, true, nil
}

func nodeSequenceUsed(nodes []*graph.Node, id uint64) bool {
	for _, node := range nodes {
		if node != nil && node.ID == id {
			return true
		}
	}
	return false
}

// expandVarLengthFromList follows an explicit, already-bound list of relationships in order (Neo4j's [rels*] construct) and
// returns the single matching frame when the walk is valid and the terminal node matches. It never reuses a relationship from the
// bound list out of order, so at most one frame can result.
func expandVarLengthFromList(g *graph.Graph, ctx *EvalCtx, fr matchFrame, start *graph.Node, re RelElem, next NodeElem, lst []any) ([]matchFrame, error) {
	var out []matchFrame
	cur := start
	extR := make([]*graph.Relationship, 0, len(lst))
	extN := make([]*graph.Node, 0, len(lst))
	seen := make(map[uint64]bool)
	if !ctx.repeatableElements {
		for _, item := range fr.path {
			if relationship, ok := item.(*graph.Relationship); ok {
				seen[relationship.ID] = true
			}
		}
	}
	ok := true
	for _, item := range lst {
		if err := ctx.checkCancelled(); err != nil {
			return nil, err
		}
		rel, isRel := item.(*graph.Relationship)
		if !isRel || !orientationOk(rel, cur.ID, re.Dir) || (!ctx.repeatableElements && seen[rel.ID]) {
			ok = false
			break
		}
		seen[rel.ID] = true
		other := rel.End
		if other == cur.ID {
			other = rel.Start
		}
		on := g.Node(other)
		ctx.recordDBHits(1)
		if on == nil {
			ok = false
			break
		}
		if ctx.acyclic {
			repeated := nodeUsed(fr.path, on.ID)
			for _, visited := range extN {
				if visited.ID == on.ID {
					repeated = true
					break
				}
			}
			if repeated {
				ok = false
				break
			}
		}
		extR = append(extR, rel)
		extN = append(extN, on)
		cur = on
	}
	if !ok || !nodeMatches(cur, next, fr.r, ctx) {
		return out, nil
	}
	endOk := true
	if bn, bound := fr.r[next.Var]; bound && next.Var != "" {
		if bn.(*graph.Node) != cur {
			endOk = false
		}
	}
	if !endOk {
		return out, nil
	}
	pval := make([]any, 0, len(fr.path)+2*len(extR))
	pval = append(pval, fr.path...)
	for i := range extR {
		pval = append(pval, extR[i], extN[i])
	}
	nr := cloneRow(fr.r)
	if next.Var != "" {
		nr[next.Var] = cur
	}
	deferred := append([]Expr(nil), fr.deferredInlineWhere...)
	if nodeInlinePredicateIsDeferred(nr, ctx, next, cur) {
		deferred = append(deferred, next.Where)
	}
	out = append(out, matchFrame{r: nr, path: pval, deferredInlineWhere: deferred})
	return out, nil
}
func relTypes(re RelElem) string {
	// Neighbors takes a single type filter; when multiple types are listed we
	// must filter later in relMatches, so pass empty here.
	if len(re.Types) == 1 && len(re.DynamicTypes) == 0 {
		return re.Types[0]
	}
	return ""
}

// relTypeLookupForRow uses a pure, already-bound single dynamic type as an
// adjacency-list filter. More complex expressions retain the ordinary
// expansion path so that validation, disjunctions, and function-call
// semantics remain owned by relMatches.
func relTypeLookupForRow(ctx *EvalCtx, bindings row, relationship RelElem) string {
	if _, isExpression := relTypeExpression(relationship); isExpression || ctx == nil ||
		len(relationship.Types) != 0 || len(relationship.DynamicTypes) != 1 ||
		!dynamicTokenExpressionIsPure(relationship.DynamicTypes[0]) {
		return ""
	}
	for _, name := range exprVars(relationship.DynamicTypes[0]) {
		if name == relationship.Var {
			return ""
		}
		if _, bound := bindings[name]; !bound {
			return ""
		}
	}
	types, err := evalDynamicTokens(bindings, ctx, relationship.DynamicTypes)
	if err != nil || len(types) != 1 || types[0] == "" {
		return ""
	}
	return types[0]
}

func dynamicTokenExpressionIsPure(expression Expr) bool {
	pure := func(expressions ...Expr) bool {
		for _, expression := range expressions {
			if !dynamicTokenExpressionIsPure(expression) {
				return false
			}
		}
		return true
	}
	switch value := expression.(type) {
	case LitExpr, ParamExpr, VarExpr:
		return true
	case PropExpr:
		return pure(value.Target)
	case IndexExpr:
		return pure(value.Target, value.Index)
	case SliceExpr:
		parts := []Expr{value.Target}
		if value.From != nil {
			parts = append(parts, value.From)
		}
		if value.To != nil {
			parts = append(parts, value.To)
		}
		return pure(parts...)
	case ListExpr:
		return pure(value.Elems...)
	case MapExpr:
		return pure(value.Vals...)
	case BinExpr:
		return pure(value.L, value.R)
	case UnExpr:
		return pure(value.X)
	case CallExpr:
		// This whitelist excludes user callbacks and volatile built-ins such as
		// rand(), randomUUID(), and zero-argument clock constructors.
		switch strings.ToLower(value.Name) {
		case "tolower", "toupper", "trim", "ltrim", "rtrim", "tostring", "tointeger", "tofloat", "coalesce", "left", "right", "substring", "replace", "reverse":
			return pure(value.Args...)
		default:
			return false
		}
	default:
		return false
	}
}

func relationshipTypeForLookup(relationship RelElem, dynamicType string) string {
	if dynamicType != "" {
		return dynamicType
	}
	return relTypes(relationship)
}

func orientationOk(rel *graph.Relationship, from uint64, dir Direction) bool {
	switch dir {
	case DirOutgoing:
		return rel.Start == from
	case DirIncoming:
		return rel.End == from
	default:
		return true
	}
}

func nodeMatches(n *graph.Node, ne NodeElem, r row, ctx *EvalCtx) bool {
	return nodeMatchesInternal(n, ne, r, ctx, nil, false)
}

func nodeMatchesWithDynamicLabels(n *graph.Node, ne NodeElem, r row, ctx *EvalCtx, labels []string) bool {
	return nodeMatchesInternal(n, ne, r, ctx, labels, true)
}

func nodeMatchesInternal(n *graph.Node, ne NodeElem, r row, ctx *EvalCtx, resolvedLabels []string, labelsResolved bool) bool {
	if ne.LabelExpr != nil {
		if ctx != nil && ctx.relationshipScanLabelProfile {
			ctx.recordDBHits(1)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.TypeScanEndpointLabelHits++
			}
		}
		matched, err := evalLabelExpr(*ne.LabelExpr, n.Labels, r, ctx)
		if err != nil {
			ctx.recordMatchError(err)
			return false
		}
		if !matched {
			return false
		}
	}
	dynamic := resolvedLabels
	if !labelsResolved {
		var err error
		dynamic, err = evalDynamicLabels(r, ctx, ne.DynamicLabels)
		if err != nil {
			ctx.recordMatchError(err)
			return false
		}
	}
	staticLabelsMatch := true
	labelStarted := time.Now()
	labelHitsBefore := matchOperatorDBHits(ctx)
	if ctx != nil && ctx.quantifiedInlineLabelProfile && ctx.inlineFilterProfile != nil {
		// PROFILE models the label-token lookup and the per-node label membership
		// lookup separately for each static label predicate.
		ctx.recordDBHits(int64(2 * len(ne.Labels)))
	}
	for _, want := range ne.Labels {
		if ctx != nil && ctx.relationshipScanLabelProfile {
			// RelationshipTypeScan applies endpoint labels as a short-circuiting
			// residual predicate. The label-token lookup and per-node membership
			// check are separate hits, and only tests reached are charged.
			ctx.recordDBHits(2)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.TypeScanEndpointLabelHits += 2
				ctx.matchPatternHits.TypeScanEndpointLabelTokenHits++
			}
		}
		if ctx != nil && ctx.relationshipExpansionLabelProfile {
			ctx.recordDBHits(1)
			ctx.relationshipExpansionLabelHits++
		}
		found := false
		for _, have := range n.Labels {
			if have == want {
				found = true
				break
			}
		}
		if !found {
			staticLabelsMatch = false
			break
		}
	}
	if ctx != nil && ctx.quantifiedInlineLabelProfile && ctx.inlineFilterProfile != nil && ne.Var != "" && len(ne.Labels) > 0 {
		hits := int64(0)
		if ctx.dbHits != nil {
			hits = ctx.dbHits.Load() - labelHitsBefore
		}
		ctx.inlineFilterProfile.recordLabelTest(exprText(HasLabelExpr{Var: ne.Var, Labels: append([]string(nil), ne.Labels...)}), 1, boolInt64(staticLabelsMatch), hits, int64(len(ne.Labels)), time.Since(labelStarted).Microseconds())
	}
	if !staticLabelsMatch {
		return false
	}
	for _, want := range dynamic {
		found := false
		for _, have := range n.Labels {
			if have == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if ctx.entityAccessFilter != nil {
		allowed, err := ctx.entityAccessFilter("NODE", n, ctx.g)
		if err != nil {
			ctx.recordMatchError(err)
			return false
		}
		if !allowed {
			return false
		}
	}
	for k, e := range ne.Props {
		if !nodePropertyMapMatches(n, ne, r, ctx, k, e) {
			return false
		}
	}
	if ne.Where != nil {
		bindings := r
		if ne.Var != "" {
			bindings = cloneRow(r)
			bindings[ne.Var] = n
		}
		if !inlinePredicateHasUnboundPatternVariable(bindings, ctx, ne.Where) {
			matched, err := evalInlinePatternPredicate(bindings, ctx, ne.Where)
			if err != nil {
				ctx.recordMatchError(err)
				return false
			}
			if !matched {
				return false
			}
		}
	}
	return true
}

func nodePropertyMapMatches(n *graph.Node, node NodeElem, bindings row, ctx *EvalCtx, key string, expression Expr) bool {
	profile := ctx != nil && ctx.inlineFilterProfile != nil && node.Var != ""
	profileExpression := ""
	started := time.Time{}
	hitsBefore := int64(0)
	if profile {
		profileExpression = exprText(BinExpr{
			L: PropExpr{Target: VarExpr{Name: node.Var}, Key: key}, Op: "=", R: expression,
		})
		started = time.Now()
		hitsBefore = matchOperatorDBHits(ctx)
	}
	want, err := evalExpr(bindings, ctx, expression)
	if err != nil || want == nil {
		if profile {
			ctx.inlineFilterProfile.record(profileExpression, 1, 0,
				matchOperatorDBHits(ctx)-hitsBefore, time.Since(started).Microseconds())
		}
		return false
	}
	visible, visibilityErr := propertyVisible(ctx, n, key)
	if visibilityErr != nil {
		ctx.recordMatchError(visibilityErr)
		return false
	}
	if !visible {
		return false
	}
	ctx.recordEntityPropertyRead(n, key)
	have, ok := n.Props[key]
	matched := ok && valuesEqual(have, want)
	if profile {
		ctx.inlineFilterProfile.record(profileExpression, 1, boolInt64(matched),
			matchOperatorDBHits(ctx)-hitsBefore, time.Since(started).Microseconds())
	}
	return matched
}

func evalLabelExpr(expr LabelExpr, labels []string, r row, ctx *EvalCtx) (bool, error) {
	has := func(name string) bool {
		for _, label := range labels {
			if label == name {
				return true
			}
		}
		return false
	}
	switch expr.Op {
	case "name":
		if ctx != nil && ctx.relationshipLabelDBHits {
			ctx.recordDBHits(1)
		}
		return has(expr.Name), nil
	case "wildcard":
		return len(labels) > 0, nil
	case "dynamic":
		value, err := evalExpr(r, ctx, expr.Dynamic)
		if err != nil {
			return false, err
		}
		values, err := dynamicLabelList(value)
		if err != nil {
			return false, err
		}
		matches := 0
		for _, value := range values {
			if has(value) {
				matches++
			}
		}
		switch expr.DynamicMode {
		case "any":
			return matches > 0, nil
		case "all":
			return matches == len(values), nil
		default:
			if len(values) != 1 {
				return false, fmt.Errorf("cypher: dynamic label expression must evaluate to one label")
			}
			return matches == 1, nil
		}
	case "not":
		value, err := evalLabelExpr(*expr.Left, labels, r, ctx)
		return !value, err
	case "and", "or":
		left, err := evalLabelExpr(*expr.Left, labels, r, ctx)
		if err != nil {
			return false, err
		}
		right, err := evalLabelExpr(*expr.Right, labels, r, ctx)
		if err != nil {
			return false, err
		}
		if expr.Op == "and" {
			return left && right, nil
		}
		return left || right, nil
	default:
		return false, fmt.Errorf("cypher: unknown label expression %q", expr.Op)
	}
}

func dynamicLabelList(value any) ([]string, error) {
	var values []string
	switch value := value.(type) {
	case string:
		values = []string{value}
	case []string:
		values = append([]string(nil), value...)
	case []any:
		values = make([]string, len(value))
		for i, item := range value {
			label, ok := item.(string)
			if !ok || label == "" {
				return nil, fmt.Errorf("cypher: dynamic label predicate must evaluate to strings")
			}
			values[i] = label
		}
	default:
		return nil, fmt.Errorf("cypher: dynamic label predicate must evaluate to a string or list of strings")
	}
	for _, label := range values {
		if label == "" {
			return nil, fmt.Errorf("cypher: dynamic label predicate must evaluate to non-empty strings")
		}
	}
	return values, nil
}

func relMatches(r *graph.Relationship, re RelElem, row row, ctx *EvalCtx) bool {
	if !relMatchesTypeAndAccess(r, re, row, ctx) {
		return false
	}
	return relMatchesProperties(r, re, row, ctx)
}

func relMatchesTypeAndAccess(r *graph.Relationship, re RelElem, row row, ctx *EvalCtx) bool {
	if !ctx.repeatableElements {
		if used, ok := row[matchUsedRelationshipsBinding].(map[uint64]struct{}); ok {
			if _, exists := used[r.ID]; exists {
				return false
			}
		}
	}
	if re.Where != nil && re.Var != "" {
		row = cloneRow(row)
		row[re.Var] = r
	}
	types := append([]string(nil), re.Types...)
	var dynamic []string
	if expression, ok := relTypeExpression(re); ok {
		matched, err := evalLabelExpr(expression, []string{r.Type}, row, ctx)
		if err != nil {
			ctx.recordMatchError(err)
		}
		if err != nil || !matched {
			return false
		}
		dynamic = []string{r.Type}
	} else {
		var err error
		if dynamic, err = evalDynamicTokens(row, ctx, re.DynamicTypes); err != nil {
			ctx.recordMatchError(err)
			return false
		}
		slices.Sort(dynamic)
		dynamic = slices.Compact(dynamic)
	}
	// A dynamic relationship type expression may evaluate to a list. Neo4j
	// treats a single-item list as that type and a multi-item list as an
	// unsatisfiable conjunction: a relationship has exactly one type.
	if len(re.DynamicTypes) > 0 && len(dynamic) != 1 {
		return false
	}
	types = append(types, dynamic...)
	if len(types) > 0 {
		ok := false
		for _, t := range types {
			if r.Type == t {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if ctx.entityAccessFilter != nil {
		allowed, err := ctx.entityAccessFilter("RELATIONSHIP", r, ctx.g)
		if err != nil {
			ctx.recordMatchError(err)
			return false
		}
		if !allowed {
			return false
		}
	}
	return true
}

func relMatchesProperties(r *graph.Relationship, re RelElem, row row, ctx *EvalCtx) bool {
	if re.Where != nil && re.Var != "" {
		row = cloneRow(row)
		row[re.Var] = r
	}
	for k, e := range re.Props {
		want, err := evalExpr(row, ctx, e)
		if err != nil || want == nil {
			return false
		}
		visible, visibilityErr := propertyVisible(ctx, r, k)
		if visibilityErr != nil {
			ctx.recordMatchError(visibilityErr)
			return false
		}
		if !visible {
			return false
		}
		ctx.recordEntityPropertyRead(r, k)
		have, ok := r.Props[k]
		if !ok || !valuesEqual(have, want) {
			return false
		}
	}
	if re.Where != nil && !inlinePredicateHasUnboundPatternVariable(row, ctx, re.Where) {
		matched, err := evalInlinePatternPredicate(row, ctx, re.Where)
		if err != nil {
			ctx.recordMatchError(err)
			return false
		}
		if !matched {
			return false
		}
	}
	return true
}

func evalDynamicTokens(r row, ctx *EvalCtx, exprs []Expr) ([]string, error) {
	values := make([]string, 0, len(exprs))
	for _, expr := range exprs {
		value, err := evalExpr(r, ctx, expr)
		if err != nil {
			return nil, err
		}
		switch token := value.(type) {
		case string:
			if token == "" {
				return nil, fmt.Errorf("cypher: dynamic token must evaluate to a non-empty string")
			}
			values = append(values, token)
		case []any:
			for _, item := range token {
				name, ok := item.(string)
				if !ok || name == "" {
					return nil, fmt.Errorf("cypher: dynamic relationship type must evaluate to strings")
				}
				values = append(values, name)
			}
		case []string:
			for _, name := range token {
				if name == "" {
					return nil, fmt.Errorf("cypher: dynamic relationship type must evaluate to strings")
				}
				values = append(values, name)
			}
		default:
			return nil, fmt.Errorf("cypher: dynamic relationship type must evaluate to a string or list of strings")
		}
	}
	return values, nil
}

func evalDynamicLabels(r row, ctx *EvalCtx, exprs []Expr) ([]string, error) {
	labels := make([]string, 0, len(exprs))
	for _, expr := range exprs {
		value, err := evalExpr(r, ctx, expr)
		if err != nil {
			return nil, err
		}
		switch values := value.(type) {
		case string:
			if values == "" {
				return nil, fmt.Errorf("cypher: dynamic label must evaluate to a non-empty string")
			}
			labels = append(labels, values)
		case []any:
			for _, item := range values {
				label, ok := item.(string)
				if !ok || label == "" {
					return nil, fmt.Errorf("cypher: dynamic label must evaluate to strings")
				}
				labels = append(labels, label)
			}
		case []string:
			for _, label := range values {
				if label == "" {
					return nil, fmt.Errorf("cypher: dynamic label must evaluate to strings")
				}
				labels = append(labels, label)
			}
		default:
			return nil, fmt.Errorf("cypher: dynamic label must evaluate to a string or list of strings")
		}
	}
	return labels, nil
}

func cloneRow(r row) row {
	nr := make(row, len(r)+1)
	for k, v := range r {
		nr[k] = v
	}
	return nr
}
