package cypher

import (
	"maps"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// matchFromRelationship matches a pattern with one relationship that an
// identifier or an index finds, before its nodes.
func matchFromRelationship(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, pattern Pattern) ([]matchFrame, bool, error) {
	if !startsAtRelationship(pattern) {
		return nil, false, nil
	}
	start := pattern.Elements[0].(NodeElem)
	relationship := pattern.Elements[1].(RelElem)
	end := pattern.Elements[2].(NodeElem)
	candidates := make([][]uint64, len(frames))
	for i, frame := range frames {
		for _, name := range matchBoundVars(nil, []Pattern{pattern}) {
			if _, bound := frame.r[name]; bound {
				return nil, false, nil
			}
		}
		ids, known := relationshipCandidates(g, ctx, frame.r, start, relationship)
		if !known {
			return nil, false, nil
		}
		candidates[i] = ids
	}
	var matched []matchFrame
	for i, frame := range frames {
		if _, byID := ctx.idPredicates[relationship.Var]; !byID {
			ctx.recordDBHits(1) // for the lookup in the index
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.RelationshipIndexDBHits++
			}
		}
		for _, id := range candidates[i] {
			if err := ctx.checkCancelled(); err != nil {
				return nil, true, err
			}
			rel := g.Rel(id)
			ctx.recordDBHits(1)
			if ctx.matchPatternHits != nil {
				ctx.matchPatternHits.RelationshipIndexDBHits++
			}
			if rel == nil || !relMatches(rel, relationship, frame.r, ctx) {
				continue
			}
			ends := [][2]uint64{{rel.Start, rel.End}}
			if relationship.Dir == DirIncoming {
				ends[0] = [2]uint64{rel.End, rel.Start}
			} else if relationship.Dir == DirEither && rel.Start != rel.End {
				ends = append(ends, [2]uint64{rel.End, rel.Start})
			}
			for _, nodes := range ends {
				from, to := g.Node(nodes[0]), g.Node(nodes[1])
				if from == nil || to == nil {
					continue
				}
				bindings := maps.Clone(frame.r)
				if bindings == nil {
					bindings = row{}
				}
				if relationship.Var != "" {
					bindings[relationship.Var] = rel
				}
				if start.Var != "" {
					bindings[start.Var] = from
				}
				if end.Var != "" {
					bindings[end.Var] = to
				}
				if !nodeMatches(from, start, bindings, ctx) || !nodeMatches(to, end, bindings, ctx) {
					continue
				}
				matched = append(matched, matchFrame{r: bindings, path: append(slices.Clone(frame.path), from, rel, to)})
				if ctx.matchPatternHits != nil {
					ctx.matchPatternHits.RelationshipIndexRows++
				}
			}
		}
	}
	return matched, true, nil
}

func startsAtRelationship(pattern Pattern) bool {
	if len(pattern.Elements) != 3 || pattern.PathSelector != "" || pattern.Quantified != nil || pattern.Prefix != nil ||
		!uniquePatternBindings(pattern) || elementsReferToOthers(pattern) {
		return false
	}
	relationship, ok := pattern.Elements[1].(RelElem)
	return ok && !relationship.VarLength
}

// relationshipCandidates returns the relationships that an identifier or an
// index finds for a row, unless an index finds no more nodes for the start of
// the pattern.
func relationshipCandidates(g *graph.Graph, ctx *EvalCtx, r row, start NodeElem, relationship RelElem) ([]uint64, bool) {
	if ids, known := ctx.idsOf(relationship.Var, r); known {
		return ids, true
	}
	if ctx.scanHintRelationshipVars[relationship.Var] {
		return nil, false
	}
	if ctx.comparesWithNull(r, relationship.Props, ctx.indexPredicates[relationship.Var]) {
		return nil, true
	}
	nodeSeek := nodeHasUsableIndexAccessForRow(g, ctx, r, start)
	if name, values, indexed := relationshipSchemaIndexProbeForRow(g, ctx, r, relationship, ctx.indexPredicates[relationship.Var]); indexed {
		ids := g.RelIDsByTypeProps(name, values)
		if nodeSeek {
			label, values, exact := nodeSchemaIndexProbeForRow(g, ctx, r, start, ctx.indexPredicates[start.Var])
			if !exact || len(g.NodeIDsByLabelProps(label, values)) <= len(ids) {
				return nil, false
			}
		}
		countEqualityReads(g, "RELATIONSHIP", name, values, 1)
		return slices.Sorted(slices.Values(ids)), true
	}
	if nodeSeek {
		return nil, false
	}
	if name, property, values, _, indexed := relationshipSchemaMembershipIndexProbeForRow(g, ctx, r, relationship, ctx.indexMembershipPredicates[relationship.Var]); indexed {
		countMembershipReads(g, "RELATIONSHIP", name, property, values)
		return membershipIndexCandidates(values, func(value any) []uint64 { return g.RelIDsByTypeProp(name, property, value) }), true
	}
	if !ctx.candidatesDependOnRow(relationship.Var) {
		return nil, false // matchSingleRelationshipRangeIndexSeek reads the range once.
	}
	name, property, predicate, bound, indexed := relationshipSchemaRangeIndexProbeForRow(g, ctx, r, relationship, ctx.rangeIndexPredicates[relationship.Var])
	if !indexed || predicate.TextIndex {
		return nil, false
	}
	countRangeRead(g, "RELATIONSHIP", name, property, nil, false)
	return slices.Sorted(slices.Values(g.RelIDsInRange(name, property, propertyRange(ctx, r, predicate, bound)))), true
}
