package cypher

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// matchSingleRelationshipRangeIndexSeek uses the relationship range index as
// the driving access path when a simple one-hop pattern has no endpoint
// selectors and its relationship predicate is an indexed inequality. This
// avoids repeating the same global range lookup once for every graph node.
func matchSingleRelationshipRangeIndexSeek(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, pattern Pattern) ([]matchFrame, bool, error) {
	if g == nil || ctx == nil || pattern.PathSelector != "" || pattern.Quantified != nil || pattern.Prefix != nil || len(pattern.Elements) != 3 || len(frames) == 0 {
		return nil, false, nil
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || relationship.VarLength || relationship.Var == "" || relationship.Where != nil ||
		len(start.DynamicLabels) != 0 || len(start.Props) != 0 || start.Where != nil ||
		len(end.DynamicLabels) != 0 || len(end.Props) != 0 || end.Where != nil || !uniquePatternBindings(pattern) {
		return nil, false, nil
	}
	for _, expression := range relationship.Props {
		if len(exprVars(expression)) != 0 {
			return nil, false, nil
		}
		if _, constant := literalOrRowValue(ctx, frames[0].r, expression); !constant {
			return nil, false, nil
		}
	}
	for _, predicates := range []map[string]Expr{
		ctx.indexPredicates[relationship.Var],
		ctx.indexMembershipPredicates[relationship.Var],
	} {
		for _, expression := range predicates {
			if len(exprVars(expression)) != 0 {
				return nil, false, nil
			}
		}
	}
	for _, frame := range frames {
		for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
			if _, bound := frame.r[name]; bound {
				return nil, false, nil
			}
		}
	}
	var typ, key string
	var predicate IndexRangePredicate
	var bound any
	var ids []uint64
	var postingWork int64
	compositeType, compositeKey, equalities, compositePredicate, compositeBound, indexed := relationshipSchemaCompositeRangeIndexProbeForRow(
		g,
		ctx,
		frames[0].r,
		relationship,
		ctx.indexPredicates[relationship.Var],
		ctx.indexMembershipPredicates[relationship.Var],
		ctx.rangeIndexPredicates[relationship.Var],
	)
	if indexed {
		typ, key, predicate, bound = compositeType, compositeKey, compositePredicate, compositeBound
		ids = relationshipCompositeRangeCandidatesForPredicate(g, typ, key, predicate, bound, equalities, ctx, frames[0].r)
	} else {
		typ, key, predicate, bound, indexed = relationshipSchemaRangeIndexProbeForRow(g, ctx, frames[0].r, relationship, ctx.rangeIndexPredicates[relationship.Var])
		if indexed {
			ids = g.RelIDsByTypePropRange(typ, key, predicate.Operator, bound)
			if predicate.SecondOperator != "" {
				if second, err := evalExpr(frames[0].r, ctx, predicate.SecondValue); err == nil && second != nil {
					ids = intersectRangeCandidates(ids, g.RelIDsByTypePropRange(typ, key, predicate.SecondOperator, second))
				}
			}
		}
	}
	// Composite range probing can also select a text-index-backed access path
	// for a prefix predicate. Regardless of which probe selected the index,
	// use text postings for text operators and account their measured work.
	if indexed && isTextSearchOperator(predicate.Operator) {
		if needle, ok := bound.(string); ok {
			ids, postingWork, _ = g.RelIDsByTypePropTextWithWork(typ, key, predicate.Operator, needle)
		}
	}
	if !indexed || len(exprVars(predicate.Value)) != 0 || len(exprVars(predicate.SecondValue)) != 0 {
		return nil, false, nil
	}
	if order := ctx.rangeIndexOrder; len(frames) == 1 && order != nil && order.Variable == relationship.Var &&
		order.EarlyStopAfter > 0 && relationship.Dir != DirEither && !isTextSearchOperator(predicate.Operator) {
		if order.Desc {
			reverseIDs(ids)
		}
		if len(ids) > order.EarlyStopAfter {
			ids = ids[:order.EarlyStopAfter]
		}
	}
	// Candidate generation is global for this uncorrelated access path, so
	// account its measured posting work once, independently of the input frames.
	ctx.recordDBHits(postingWork)
	var matched []matchFrame
	for _, frame := range frames {
		ctx.recordDBHits(1)
		for _, id := range ids {
			rel := g.Rel(id)
			ctx.recordDBHits(1)
			if rel == nil || !relMatches(rel, relationship, frame.r, ctx) {
				continue
			}
			orientations := [][2]uint64{{rel.Start, rel.End}}
			if relationship.Dir == DirIncoming {
				orientations[0] = [2]uint64{rel.End, rel.Start}
			} else if relationship.Dir == DirEither && rel.Start != rel.End {
				orientations = append(orientations, [2]uint64{rel.End, rel.Start})
			}
			for _, endpoints := range orientations {
				from, to := g.Node(endpoints[0]), g.Node(endpoints[1])
				if from == nil || to == nil {
					continue
				}
				bindings := cloneRow(frame.r)
				if start.Var != "" {
					bindings[start.Var] = from
				}
				bindings[relationship.Var] = rel
				if end.Var != "" {
					bindings[end.Var] = to
				}
				if !nodeMatches(from, start, bindings, ctx) || !nodeMatches(to, end, bindings, ctx) {
					continue
				}
				matched = append(matched, matchFrame{r: bindings, path: []any{from, rel, to}})
				if ctx.matchPatternHits != nil {
					ctx.matchPatternHits.RelationshipIndexRows++
				}
			}
		}
	}
	if ctx.matchPatternHits != nil {
		ctx.matchPatternHits.RelationshipIndexDBHits += postingWork + int64(len(frames))*int64(len(ids)+1)
	}
	return matched, true, nil
}

// matchSingleRelationshipTypeScan handles the relationship-type scan access
// path for a simple one-hop typed pattern. A forced SCAN hint may correlate
// deterministic relationship filters with prior input rows; automatic scan
// selection remains limited to uncorrelated patterns. Richer path shapes use
// the ordinary matcher.
func matchSingleRelationshipTypeScan(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, pattern Pattern) ([]matchFrame, bool, error) {
	if g == nil || ctx == nil || !ctx.allowRelationshipTypeScan || pattern.PathSelector != "" || pattern.Quantified != nil || pattern.Prefix != nil || len(pattern.Elements) != 3 {
		return nil, false, nil
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relOK || !endOK || relationship.VarLength ||
		(relationship.Dir != DirOutgoing && relationship.Dir != DirIncoming && relationship.Dir != DirEither) {
		return nil, false, nil
	}
	forced := ctx.scanHintRelationshipVars[relationship.Var]
	compatibleEndpoints := relationshipScanCompatibleNode(start) && relationshipScanCompatibleNode(end)
	if ctx.optionalHashJoinRelTypeScan {
		compatibleEndpoints = optionalHashJoinRelationshipScanEndpointCompatibleNode(start) && optionalHashJoinRelationshipScanEndpointCompatibleNode(end)
	}
	if !compatibleEndpoints ||
		(!forced && !plannerRelationshipScanExpressionsSupported(relationship)) ||
		(forced && !plannerRelationshipScanHintExpressionsSupported(relationship, pattern)) {
		return nil, false, nil
	}
	selfLoopVariable := patternHasRepeatedSelfLoopVariable(pattern) && start.Var != relationship.Var
	if !selfLoopVariable {
		for _, frame := range frames {
			for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
				if _, bound := frame.r[name]; bound {
					return nil, false, nil
				}
			}
		}
	}
	if !forced && (len(relationship.Props) != 0 || relationship.Where != nil) {
		return nil, false, nil
	}
	if !uniquePatternBindings(pattern) && !selfLoopVariable {
		return nil, false, nil
	}
	if len(frames) == 0 {
		return []matchFrame{}, true, nil
	}
	types, eligible, noMatches := relationshipScanTypes(g, ctx, relationship)
	if !eligible {
		return nil, false, nil
	}
	types = distinctRelationshipTypes(types)
	if noMatches {
		return []matchFrame{}, true, nil
	}
	// Preserve a node-driven access path whenever a usable node index exists;
	// a relationship-type scan must not bypass the planner's selected seek,
	// especially when both candidates have equal estimated cost.
	probeRow := frames[0].r
	if !forced && plannerSchemaIndexAllowed(ctx, start.Var) && nodeHasUsableIndexAccessForRow(g, ctx, probeRow, start) {
		return nil, false, nil
	}
	ids := relationshipTypeScanIDs(g, types)
	if ctx.matchPatternHits != nil {
		ctx.matchPatternHits.TypeScanTokenHits += int64(len(types))
		if len(types) > 1 {
			if ctx.matchPatternHits.TypeScanByType == nil {
				ctx.matchPatternHits.TypeScanByType = make(map[string]RelationshipTypeScanProfile, len(types))
			}
			for _, typ := range types {
				ctx.matchPatternHits.TypeScanByType[typ] = RelationshipTypeScanProfile{DBHits: 1}
			}
		}
	}
	if !forced && !relationshipTypeScanCostCompetitive(g, pattern, types, relationship.Dir, ctx.params) {
		return nil, false, nil
	}
	if ctx.matchPatternHits != nil {
		ctx.matchPatternHits.RelationshipTypeSelfLoop = selfLoopVariable
	}
	// Resolve the requested type tokens once per scan, not once per row.
	recordRelationshipScanTypeTokenHits(ctx, len(types))
	var matched []matchFrame
	var patternRows int64
	var scanMatchedRows int64
	perInputRow := forced && plannerRelationshipScanExpressionsHaveOuterReferences(relationship, pattern)
	scanFrames := frames
	if !perInputRow {
		scanFrames = frames[:1]
	}
	for _, frame := range scanFrames {
		for _, id := range ids {
			if err := ctx.checkCancelled(); err != nil {
				return nil, true, err
			}
			rel := g.Rel(id)
			ctx.recordDBHits(1)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.Expand++
				if len(types) > 1 && rel != nil {
					profile := ctx.matchPatternHits.TypeScanByType[rel.Type]
					profile.DBHits++
					ctx.matchPatternHits.TypeScanByType[rel.Type] = profile
				}
			}
			if rel == nil {
				continue
			}
			if !relMatchesTypeAndAccess(rel, relationship, frame.r, ctx) {
				continue
			}
			orientations := [][2]uint64{{rel.Start, rel.End}}
			if relationship.Dir == DirIncoming {
				orientations[0] = [2]uint64{rel.End, rel.Start}
			} else if relationship.Dir == DirEither && rel.Start != rel.End {
				orientations = append(orientations, [2]uint64{rel.End, rel.Start})
			}
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.TypeScanRows += int64(len(orientations))
				if len(types) > 1 {
					for range orientations {
						profile := ctx.matchPatternHits.TypeScanByType[rel.Type]
						profile.Rows++
						ctx.matchPatternHits.TypeScanByType[rel.Type] = profile
					}
				}
			}
			if (len(relationship.Props) != 0 || relationship.Where != nil) && !relMatchesProperties(rel, relationship, frame.r, ctx) {
				continue
			}
			for _, endpoints := range orientations {
				from, to := g.Node(endpoints[0]), g.Node(endpoints[1])
				if from == nil || to == nil {
					continue
				}
				patternBindings := row{}
				compatiblePattern := true
				if start.Var != "" {
					patternBindings[start.Var] = from
				}
				if relationship.Var != "" {
					if previous, exists := patternBindings[relationship.Var]; exists && !sameRelationshipScanBinding(previous, rel) {
						compatiblePattern = false
					}
					patternBindings[relationship.Var] = rel
				}
				if end.Var != "" {
					if previous, exists := patternBindings[end.Var]; exists && !sameRelationshipScanBinding(previous, to) {
						compatiblePattern = false
					}
					patternBindings[end.Var] = to
				}
				if !compatiblePattern {
					continue
				}
				if ctx.matchPatternHits != nil && len(types) > 1 && selfLoopVariable {
					profile := ctx.matchPatternHits.TypeScanByType[rel.Type]
					profile.EqualityRows++
					ctx.matchPatternHits.TypeScanByType[rel.Type] = profile
				}
				outputFrames := []matchFrame{frame}
				if !perInputRow {
					outputFrames = frames
				}
				accepted := false
				for _, outputFrame := range outputFrames {
					bindings := cloneRow(outputFrame.r)
					compatible := true
					for name, value := range patternBindings {
						if bound, exists := bindings[name]; exists && !sameRelationshipScanBinding(bound, value) {
							compatible = false
							break
						}
						bindings[name] = value
					}
					if !compatible || !matchRelationshipScanEndpoint(from, start, bindings, ctx) || !matchRelationshipScanEndpoint(to, end, bindings, ctx) {
						if ctx.matchErr != nil {
							return nil, true, ctx.matchErr
						}
						continue
					}
					patternRows++
					accepted = true
					matched = append(matched, matchFrame{r: bindings, path: []any{from, rel, to}})
				}
				if accepted {
					scanMatchedRows++
				}
			}
		}
	}
	if ctx.matchPatternHits != nil {
		ctx.matchPatternHits.MatchedRows += patternRows
		ctx.matchPatternHits.TypeScanMatchedRows += scanMatchedRows
		ctx.matchPatternHits.TypeScanMatchedRowsRecorded = true
	}
	return matched, true, nil
}

// nodeHasUsableIndexAccessForRow keeps automatic relationship scans from
// bypassing an index access path selected for the starting node. Keep all
// supported node seek families in one predicate so specialized matchers use
// the same access-path precedence as ordinary expansion.
func nodeHasUsableIndexAccessForRow(g *graph.Graph, ctx *EvalCtx, r row, node NodeElem) bool {
	if _, indexed := nodeSchemaSpatialIndexCandidatesForRow(g, ctx, r, node, ctx.spatialIndexPredicates[node.Var]); indexed {
		return true
	}
	if _, _, _, _, _, indexed := nodeSchemaCompositeRangeIndexProbeForRow(g, ctx, r, node, ctx.indexPredicates[node.Var], ctx.indexMembershipPredicates[node.Var], ctx.rangeIndexPredicates[node.Var]); indexed {
		return true
	}
	if _, _, _, _, indexed := nodeSchemaMembershipIndexProbeForRow(g, ctx, r, node, ctx.indexMembershipPredicates[node.Var]); indexed {
		return true
	}
	if _, _, indexed := nodeSchemaIndexProbeForRow(g, ctx, r, node, ctx.indexPredicates[node.Var]); indexed {
		return true
	}
	_, _, _, _, indexed := nodeSchemaRangeIndexProbeForRow(g, ctx, r, node, ctx.rangeIndexPredicates[node.Var])
	return indexed
}

func sameRelationshipScanBinding(left, right any) bool {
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

func recordRelationshipScanTypeTokenHits(ctx *EvalCtx, typeCount int) {
	if ctx == nil || ctx.matchPatternHits == nil || typeCount <= 0 {
		return
	}
	ctx.recordDBHits(int64(typeCount))
}

func matchRelationshipScanEndpoint(node *graph.Node, pattern NodeElem, bindings row, ctx *EvalCtx) bool {
	if ctx == nil {
		return nodeMatches(node, pattern, bindings, &EvalCtx{})
	}
	previous := ctx.relationshipScanLabelProfile
	ctx.relationshipScanLabelProfile = ctx.matchPatternHits != nil
	matched := nodeMatches(node, pattern, bindings, ctx)
	ctx.relationshipScanLabelProfile = previous
	return matched
}

func relationshipScanCompatibleNode(node NodeElem) bool {
	return node.LabelExpr == nil && len(node.DynamicLabels) == 0
}

func uniquePatternBindings(pattern Pattern) bool {
	seen := map[string]struct{}{}
	for _, element := range pattern.Elements {
		var name string
		switch value := element.(type) {
		case NodeElem:
			name = value.Var
		case RelElem:
			name = value.Var
		}
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			return false
		}
		seen[name] = struct{}{}
	}
	return true
}

func patternHasRepeatedSelfLoopVariable(pattern Pattern) bool {
	if len(pattern.Elements) != 3 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	_, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	return startOK && relationshipOK && endOK && start.Var != "" && start.Var == end.Var
}

func relationshipScanCandidateCount(g *graph.Graph, node NodeElem, parameterSets ...Params) float64 {
	return estimateNodeCandidates(g, node, parameterSets...)
}

// relationshipTypeScanCostCompetitive compares a global typed scan with the
// node-driven expansion it would replace. When only one endpoint is labeled,
// the relationship scan must re-check that endpoint for every relationship;
// count those label checks against the cost of scanning the labeled start
// population. Without this term, a small increase in edge fan-out can make a
// typed scan look cheaper than it is and diverge from Neo4j's expansion plan.
func relationshipTypeScanCostCompetitive(g *graph.Graph, pattern Pattern, types []string, direction Direction, params Params, boundLabels ...map[string][]string) bool {
	if g == nil || len(pattern.Elements) != 3 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK {
		return false
	}
	var carriedLabels map[string][]string
	if len(boundLabels) > 0 {
		carriedLabels = boundLabels[0]
	}
	scanRows := relationshipTypeScanCardinality(g, types, direction)
	candidateRows := relationshipScanCandidateCount(g, start, params)
	if scanRows > candidateRows {
		return false
	}
	if len(types) == 0 || len(relationship.Types) == 0 || patternHasRepeatedSelfLoopVariable(pattern) {
		return true
	}
	startLabels := appendUniqueLabels(append([]string(nil), carriedLabels[start.Var]...), start.Labels)
	endLabels := appendUniqueLabels(append([]string(nil), carriedLabels[end.Var]...), end.Labels)
	startExplicitlyLabeled := len(startLabels) > 0 && start.LabelExpr == nil && len(start.DynamicLabels) == 0 && len(start.Props) == 0 && start.Where == nil
	endUnconstrained := len(endLabels) == 0 && end.LabelExpr == nil && len(end.DynamicLabels) == 0 && len(end.Props) == 0 && end.Where == nil
	if startExplicitlyLabeled && endUnconstrained && relationship.Dir == DirOutgoing {
		// A global relationship scan pays the endpoint predicate once for each
		// edge; node-driven expansion pays the start predicate once per node.
		// Two logical reads per edge/label (entity and token) versus one scan
		// read per start candidate gives a conservative break-even comparison.
		return 2*scanRows < candidateRows
	}
	endConstrained := len(endLabels) > 0 || end.LabelExpr != nil || len(end.DynamicLabels) > 0 ||
		len(end.Props) > 0 || end.Where != nil
	if startExplicitlyLabeled && endConstrained &&
		(relationship.Dir == DirIncoming || relationship.Dir == DirOutgoing) {
		// A typed scan applies both endpoint predicates to its relationship
		// candidates, while expansion pays for the starting label scan and then
		// checks the endpoint only on incident edges. The measured outgoing
		// crossover favors the scan when the constrained end population exceeds
		// the start population and the initial estimated scan rows (already
		// bounded by candidateRows above) remain competitive. Keep the stricter
		// expansion preference for equal/smaller end populations and incoming
		// patterns; those shapes have separate verified boundaries.
		if relationship.Dir == DirOutgoing {
			startPopulation, startExact := staticLabelCandidateCount(g, start)
			endPopulation, endExact := staticLabelCandidateCount(g, end)
			if startExact && endExact && endPopulation > startPopulation {
				return true
			}
		}
		return 2*scanRows < candidateRows
	}
	return true
}

// preferBoundRelationshipTargetLabelScan matches Neo4j's measured access-path
// crossover for a bound source and a very selective, statically labelled end.
// Below five complete PIPELINED batches, direct adjacency expansion is kept;
// above that boundary, scanning the small endpoint set and probing each bound
// pair avoids enumerating a high-fanout adjacency list.
func preferBoundRelationshipTargetLabelScan(pattern Pattern, sourceNodes, targetNodes []*graph.Node, g *graph.Graph) bool {
	return preferBoundRelationshipTargetLabelScanAtBound(pattern, sourceNodes, targetNodes, g, false)
}

func preferBoundRelationshipTargetLabelScanAtBound(pattern Pattern, sourceNodes, targetNodes []*graph.Node, g *graph.Graph, afterLimit bool) bool {
	return preferBoundRelationshipTargetLabelScanWithInputRows(pattern, sourceNodes, targetNodes, g, afterLimit, float64(len(sourceNodes)))
}

func preferBoundRelationshipTargetLabelScanWithInputRows(pattern Pattern, sourceNodes, targetNodes []*graph.Node, g *graph.Graph, afterLimit bool, inputRows float64) bool {
	if g == nil || len(pattern.Elements) != 3 || pattern.PathSelector != "" || pattern.PathVar != "" || pattern.PathMode != "" ||
		pattern.Prefix != nil || pattern.Quantified != nil || pattern.Where != nil ||
		len(sourceNodes) == 0 || len(targetNodes) == 0 || len(targetNodes) > 10 {
		return false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relOK || !endOK || relationship.VarLength || relationship.Dir == DirEither ||
		relationship.Var != "" || relationship.Where != nil || len(relationship.Props) != 0 || len(relationship.Types) == 0 ||
		start.LabelExpr != nil || len(start.DynamicLabels) != 0 || start.Where != nil || len(start.Props) != 0 ||
		len(end.Labels) == 0 || end.LabelExpr != nil || len(end.DynamicLabels) != 0 || end.Where != nil || len(end.Props) != 0 {
		return false
	}
	sources := make(map[uint64]struct{}, len(sourceNodes))
	for _, node := range sourceNodes {
		if node != nil {
			sources[node.ID] = struct{}{}
		}
	}
	targets := make(map[uint64]struct{}, len(targetNodes))
	for _, node := range targetNodes {
		if node != nil && nodeMatchesStaticLabels(node, end.Labels) {
			targets[node.ID] = struct{}{}
		}
	}
	if len(sources) == 0 || len(targets) == 0 {
		return false
	}
	seen := make(map[uint64]struct{})
	var matchingRows int64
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
			left, right := rel.Start, rel.End
			if relationship.Dir == DirIncoming {
				left, right = right, left
			}
			if _, source := sources[left]; source {
				if _, target := targets[right]; target {
					matchingRows++
				}
			}
		}
	}
	minimumRows := int64(5 * neo4jPipelinedProfileBatchSize)
	if afterLimit || inputRows > float64(len(sources)) {
		// Neo4j keeps adjacency expansion through 720 relationships after a
		// row-multiplying boundary (LIMIT or duplicate input), then switches to
		// endpoint-pair probing. The extra input rows must not scale this
		// relationship-count threshold: the strict 642/780-edge differential
		// stays on adjacency at 642 and selects Expand(Into) at 780 for both
		// two- and three-copy UNWIND inputs.
		minimumRows = neo4jBoundTargetDuplicateInputCrossover
	}
	return matchingRows > minimumRows
}

// staticLabelCandidateCount uses the graph's exact token counts only when a
// node is constrained solely by one or more static labels. More complex
// predicates stay on the selectivity estimator so this planner shortcut does
// not pretend to evaluate arbitrary WHERE/property conditions.
func staticLabelCandidateCount(g *graph.Graph, node NodeElem) (float64, bool) {
	if g == nil || len(node.Labels) == 0 || node.LabelExpr != nil || len(node.DynamicLabels) > 0 ||
		len(node.Props) > 0 || node.Where != nil {
		return 0, false
	}
	candidates := g.NodesByLabel(node.Labels[0])
	if len(node.Labels) == 1 {
		return float64(len(candidates)), true
	}
	count := 0
	for _, id := range candidates {
		candidate := g.Node(id)
		if candidate == nil || candidate.Deleted {
			continue
		}
		matches := true
		for _, required := range node.Labels[1:] {
			found := false
			for _, actual := range candidate.Labels {
				if actual == required {
					found = true
					break
				}
			}
			if !found {
				matches = false
				break
			}
		}
		if matches {
			count++
		}
	}
	return float64(count), true
}

func relationshipScanTypes(g *graph.Graph, ctx *EvalCtx, relationship RelElem) ([]string, bool, bool) {
	types := append([]string(nil), relationship.Types...)
	if len(relationship.DynamicTypes) == 0 {
		if len(types) == 0 {
			// A nil type set denotes an unrestricted relationship scan.
			return nil, true, false
		}
		return types, true, false
	}
	if len(relationship.DynamicTypes) != 1 {
		return nil, false, false
	}
	// Constant expressions can be resolved before choosing an access path.
	// EvaluateConstantExpression deliberately rejects row variables, graph
	// functions, non-deterministic functions, and user callbacks, so planning
	// never observes a value that can vary between rows or invoke user code.
	value, constant, err := EvaluateConstantExpression(relationship.DynamicTypes[0], ctx.params)
	if !constant || err != nil {
		return nil, false, false
	}
	dynamic := make([]string, 0, 1)
	switch token := value.(type) {
	case string:
		if token == "" {
			return nil, false, false
		}
		dynamic = append(dynamic, token)
	case []string:
		for _, name := range token {
			if name == "" {
				return nil, false, false
			}
			dynamic = append(dynamic, name)
		}
	case []any:
		for _, item := range token {
			name, ok := item.(string)
			if !ok || name == "" {
				return nil, false, false
			}
			dynamic = append(dynamic, name)
		}
	default:
		return nil, false, false
	}
	if len(dynamic) != 1 {
		// A dynamic relationship type list with zero or multiple values is an
		// unsatisfiable relationship-type conjunction, not a query error.
		return nil, true, true
	}
	types = append(types, dynamic[0])
	return types, true, false
}

func relationshipTypeScanIDs(g *graph.Graph, relationshipTypes []string) []uint64 {
	if g == nil {
		return nil
	}
	if len(relationshipTypes) == 0 {
		return g.AllRelIDs()
	}
	seen := make(map[uint64]struct{})
	ids := make([]uint64, 0)
	for _, relationshipType := range relationshipTypes {
		for _, id := range g.RelIDsByType(relationshipType) {
			if _, duplicate := seen[id]; duplicate {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func distinctRelationshipTypes(types []string) []string {
	seen := make(map[string]struct{}, len(types))
	result := make([]string, 0, len(types))
	for _, typ := range types {
		if _, exists := seen[typ]; exists {
			continue
		}
		seen[typ] = struct{}{}
		result = append(result, typ)
	}
	return result
}

func relationshipTypeScanCardinality(g *graph.Graph, relationshipTypes []string, direction Direction) float64 {
	count := 0
	for _, id := range relationshipTypeScanIDs(g, relationshipTypes) {
		relationship := g.Rel(id)
		if relationship == nil {
			continue
		}
		count++
		if direction == DirEither && relationship.Start != relationship.End {
			count++
		}
	}
	return float64(count)
}

// relationshipSelfLoopScanCardinality narrows a relationship-type scan when
// both endpoint positions refer to the same node variable. Such a pattern can
// only produce rows for self-loops; known and explicit static labels further
// constrain which loops survive the node predicate.
func relationshipSelfLoopScanCardinality(
	g *graph.Graph,
	pattern Pattern,
	relationshipTypes []string,
	boundNodeLabels map[string][]string,
) (float64, bool) {
	if g == nil || len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || start.Var == "" || start.Var != end.Var ||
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
	count := 0
	for _, id := range relationshipTypeScanIDs(g, relationshipTypes) {
		rel := g.Rel(id)
		if rel == nil || rel.Start != rel.End {
			continue
		}
		node := g.Node(rel.Start)
		if node != nil && nodeMatchesStaticLabels(node, labels) {
			count++
		}
	}
	return float64(count), true
}

func relationshipTypeScanEstimatedRows(g *graph.Graph, relationshipTypes []string, direction Direction) float64 {
	// Neo4j exposes a three-row estimate for sparse relationship-type scans,
	// even though local execution and access-path costing retain exact counts.
	return math.Max(3, relationshipTypeScanCardinality(g, relationshipTypes, direction))
}

// relationshipSelfLoopPlanEstimate applies the endpoint-equality selectivity
// observed in Neo4j EXPLAIN to a typed relationship scan whose endpoint
// variables are identical. The scan still exposes its normal estimate in the
// child operator; callers use this estimate for the filtered result.
func relationshipSelfLoopPlanEstimate(g *graph.Graph, pattern Pattern, relationshipTypes []string) (float64, bool) {
	if g == nil || len(pattern.Elements) != 3 {
		return 0, false
	}
	start, startOK := pattern.Elements[0].(NodeElem)
	relationship, relationshipOK := pattern.Elements[1].(RelElem)
	end, endOK := pattern.Elements[2].(NodeElem)
	if !startOK || !relationshipOK || !endOK || start.Var == "" || start.Var != end.Var ||
		relationship.VarLength || len(relationshipTypes) == 0 {
		return 0, false
	}
	rows := 0.0
	for _, typ := range distinctRelationshipTypes(relationshipTypes) {
		rows += relationshipTypeScanEstimatedRows(g, []string{typ}, relationship.Dir) * 0.1
	}
	return rows, true
}

func relationshipTypeScanPlan(g *graph.Graph, pattern Pattern, estimatedRows float64, profileInternal bool) map[string]any {
	start := pattern.Elements[0].(NodeElem)
	relationship := pattern.Elements[1].(RelElem)
	end := pattern.Elements[2].(NodeElem)
	identifiers := stringValues(matchBoundVars(nil, []Pattern{pattern}))
	types := distinctRelationshipTypes(relationship.Types)
	selfLoopRows, selfLoop := relationshipSelfLoopPlanEstimate(g, pattern, types)
	if selfLoop {
		estimatedRows = selfLoopRows
	}
	selfLoopRelationship, selfLoopEndpoint := "", ""
	if selfLoop {
		selfLoopRelationship, selfLoopEndpoint = relationshipSelfLoopAnonymousNames(pattern)
	}
	var scan map[string]any
	if len(types) > 1 && len(relationship.DynamicTypes) == 0 {
		branches := make([]any, 0, len(types))
		branchRowsTotal := 0.0
		for _, typ := range types {
			branchPattern := pattern
			branchPattern.Elements = append([]PatternElem(nil), pattern.Elements...)
			branchRelationship := relationship
			branchRelationship.Types = []string{typ}
			branchRows := relationshipTypeScanEstimatedRows(g, []string{typ}, relationship.Dir)
			if selfLoop {
				branchRelationship.Var = selfLoopRelationship
				branchEnd := end
				branchEnd.Var = selfLoopEndpoint
				branchPattern.Elements[2] = branchEnd
			}
			branchPattern.Elements[1] = branchRelationship
			branch := relationshipTypeScanLeaf(branchPattern, branchRows, profileInternal, typ)
			if selfLoop {
				branchEstimatedRows := branchRows * 0.1
				branch = relationshipSelfLoopEqualityFilter(branch, pattern, selfLoopRelationship, selfLoopEndpoint, branchEstimatedRows, profileInternal)
				branchRowsTotal += branchEstimatedRows
			}
			branches = append(branches, branch)
		}
		if selfLoop {
			estimatedRows = branchRowsTotal
		}
		union := map[string]any{
			"operatorType": "Union", "args": map[string]any{},
			"identifiers": identifiers, "estimatedRows": estimatedRows,
			"children": branches,
		}
		scan = map[string]any{
			"operatorType": "Distinct", "args": map[string]any{},
			"identifiers": identifiers, "estimatedRows": estimatedRows,
			"children": []any{union},
		}
	} else {
		if selfLoop {
			scanRows := relationshipTypeScanEstimatedRows(g, types, relationship.Dir)
			scanPattern := pattern
			scanPattern.Elements = append([]PatternElem(nil), pattern.Elements...)
			scanRelationship := relationship
			scanRelationship.Var = selfLoopRelationship
			scanPattern.Elements[1] = scanRelationship
			scanEnd := end
			scanEnd.Var = selfLoopEndpoint
			scanPattern.Elements[2] = scanEnd
			scan = relationshipTypeScanLeaf(scanPattern, scanRows, profileInternal, "")
			scan = relationshipSelfLoopEqualityFilter(scan, pattern, selfLoopRelationship, selfLoopEndpoint, estimatedRows, profileInternal)
		} else {
			scan = relationshipTypeScanLeaf(pattern, estimatedRows, profileInternal, "")
		}
	}
	filters := make([]string, 0, 8)
	for _, node := range []NodeElem{start, end} {
		for _, label := range node.Labels {
			filters = append(filters, node.Var+":"+label)
		}
		if node.LabelExpr != nil {
			filters = append(filters, node.Var+":"+labelExprText(*node.LabelExpr))
		}
		properties := make([]string, 0, len(node.Props))
		for property := range node.Props {
			properties = append(properties, property)
		}
		sort.Strings(properties)
		for _, property := range properties {
			left := exprText(PropExpr{Target: VarExpr{Name: node.Var}, Key: property})
			filters = append(filters, left+" = "+exprText(node.Props[property]))
		}
		if node.Where != nil {
			detail := exprText(node.Where)
			detail = strings.TrimSuffix(strings.TrimPrefix(detail, "("), ")")
			filters = append(filters, detail)
		}
	}
	properties := make([]string, 0, len(relationship.Props))
	for property := range relationship.Props {
		properties = append(properties, property)
	}
	sort.Strings(properties)
	for _, property := range properties {
		left := exprText(PropExpr{Target: VarExpr{Name: relationship.Var}, Key: property})
		filters = append(filters, left+" = "+exprText(relationship.Props[property]))
	}
	if relationship.Where != nil {
		detail := exprText(relationship.Where)
		detail = strings.TrimSuffix(strings.TrimPrefix(detail, "("), ")")
		filters = append(filters, detail)
	}
	filters = uniqueStringValues(filters)
	if len(filters) == 0 {
		return scan
	}
	filterDetails := strings.Join(filters, " AND ")
	if len(filters) > 1 {
		filterDetails = "(" + filterDetails + ")"
	}
	if selfLoop && scan["operatorType"] == "Filter" {
		args, _ := scan["args"].(map[string]any)
		if args != nil {
			filterDetails = args["Details"].(string) + " AND " + filterDetails
			args["Details"] = filterDetails
			scan["estimatedRows"] = estimatedRows
			return scan
		}
	}
	filter := map[string]any{
		"operatorType": "Filter", "args": map[string]any{"Details": filterDetails},
		"identifiers": identifiers, "estimatedRows": estimatedRows, "children": []any{scan},
	}
	if profileInternal {
		filter["__gqlProfileRelationshipTypeFilter"] = true
	}
	return filter
}

func uniqueStringValues(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	return unique
}

func relationshipSelfLoopEqualityFilter(
	input map[string]any,
	pattern Pattern,
	relationshipVariable, endpointVariable string,
	estimatedRows float64,
	profileInternal bool,
) map[string]any {
	start := pattern.Elements[0].(NodeElem)
	identifiers := append([]string(nil), matchBoundVars(nil, []Pattern{pattern})...)
	if relationshipVariable != "" && pattern.Elements[1].(RelElem).Var == "" {
		identifiers = appendUniqueColumn(identifiers, relationshipVariable)
	}
	filter := map[string]any{
		"operatorType": "Filter",
		"args":         map[string]any{"Details": start.Var + " = " + endpointVariable},
		"identifiers":  stringValues(identifiers), "estimatedRows": estimatedRows,
		"children": []any{input},
	}
	if profileInternal {
		filter["__gqlProfileRelationshipTypeFilter"] = true
		if typ, ok := input["__gqlProfileRelationshipTypeName"].(string); ok {
			filter["__gqlProfileRelationshipTypeName"] = typ
		}
	}
	return filter
}

func relationshipSelfLoopAnonymousNames(pattern Pattern) (string, string) {
	used := make(map[string]struct{})
	for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
		used[name] = struct{}{}
	}
	relationshipVariable := ""
	if relationship, ok := pattern.Elements[1].(RelElem); ok && relationship.Var != "" {
		relationshipVariable = relationship.Var
		used[relationship.Var] = struct{}{}
	}
	next := func() string {
		for index := 0; ; index++ {
			candidate := fmt.Sprintf("anon_%d", index)
			if _, exists := used[candidate]; !exists {
				used[candidate] = struct{}{}
				return candidate
			}
		}
	}
	if relationshipVariable == "" {
		relationshipVariable = next()
	}
	return relationshipVariable, next()
}

func relationshipTypeScanLeaf(pattern Pattern, estimatedRows float64, profileInternal bool, profileType string) map[string]any {
	start := pattern.Elements[0].(NodeElem)
	relationship := pattern.Elements[1].(RelElem)
	end := pattern.Elements[2].(NodeElem)
	scanStart, scanEnd := start, end
	if relationship.Dir == DirIncoming {
		scanStart, scanEnd = end, start
	}
	scanRelationship := relationship
	scanRelationship.Dir = DirOutgoing
	details := fixedRelationshipSegment(scanStart, scanRelationship, scanEnd)
	operator := "DirectedRelationshipTypeScan"
	if len(relationship.Types) == 0 && len(relationship.DynamicTypes) == 0 {
		operator = "DirectedAllRelationshipsScan"
	}
	if relationship.Dir == DirEither {
		operator = "UndirectedRelationshipTypeScan"
		if len(relationship.Types) == 0 && len(relationship.DynamicTypes) == 0 {
			operator = "UndirectedAllRelationshipsScan"
		}
		scanRelationship.Dir = DirEither
		details = fixedRelationshipSegment(start, scanRelationship, end)
	}
	scan := map[string]any{
		"operatorType": operator, "args": map[string]any{"Details": details},
		"identifiers": stringValues(matchBoundVars(nil, []Pattern{pattern})), "estimatedRows": estimatedRows, "children": []any{},
	}
	if profileInternal {
		scan["__gqlProfileRelationshipTypeScan"] = true
		if profileType != "" {
			scan["__gqlProfileRelationshipTypeName"] = profileType
		}
	}
	return scan
}
