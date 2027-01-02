package cypher

import (
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func execRemove(ctx *EvalCtx, g *graph.Graph, rows []row, c RemoveClause) error {
	for _, r := range rows {
		for _, it := range c.Items {
			tv, err := evalExpr(r, ctx, it.Target)
			if err != nil {
				return err
			}
			if err := checkOwner(g, tv); err != nil {
				return err
			}
			if tv == nil || it.RemoveProp && ignoresProperties(g, tv) {
				continue
			}
			if it.RemoveProp {
				key, err := updatedKey(ctx, r, it.Key, it.DynamicKey)
				if err != nil {
					return err
				}
				switch t := tv.(type) {
				case *graph.Node:
					if err := checkNodeWrite(ctx.params, "REMOVE PROPERTY", t.Labels, key); err != nil {
						return err
					}
					if _, exists := t.Props[key]; exists {
						RecordQueryProgress(ctx.params, "propertiesSet", 1)
					}
					g.RemoveNodeProp(t.ID, key)
					ctx.recordDBHits(1)
				case *graph.Relationship:
					if err := checkRelWrite(ctx.params, "REMOVE PROPERTY", t.Type, key); err != nil {
						return err
					}
					if _, exists := t.Props[key]; exists {
						RecordQueryProgress(ctx.params, "propertiesSet", 1)
					}
					g.RemoveRelProp(t.ID, key)
					ctx.recordDBHits(1)
				default:
					return notAnEntity(it.Target, tv)
				}
			} else {
				n, ok := tv.(*graph.Node)
				if !ok {
					return notANode(tv)
				}
				if err := checkNodeExists(g, n); err != nil {
					return err
				}
				if err := checkNodeWrite(ctx.params, "REMOVE LABEL", n.Labels, it.Labels...); err != nil {
					return err
				}
				var removedLabels int64
				seenRemoved := make(map[string]bool)
				for _, l := range it.Labels {
					if hasNodeLabel(n, l) && !seenRemoved[l] {
						removedLabels++
						seenRemoved[l] = true
					}
					g.RemoveNodeLabel(n.ID, l)
					ctx.recordDBHits(1)
				}
				dynamic, err := evalDynamicLabels(r, ctx, it.DynamicLabels)
				if err != nil {
					return err
				}
				if err := checkNodeWrite(ctx.params, "REMOVE LABEL", n.Labels, dynamic...); err != nil {
					return err
				}
				for _, l := range dynamic {
					if hasNodeLabel(n, l) && !seenRemoved[l] {
						removedLabels++
						seenRemoved[l] = true
					}
					g.RemoveNodeLabel(n.ID, l)
					ctx.recordDBHits(1)
				}
				RecordQueryProgress(ctx.params, "labelsRemoved", removedLabels)
			}
		}
	}
	return nil
}

func execDelete(ctx *EvalCtx, g *graph.Graph, rows []row, c DeleteClause) error {
	// Collect every node and relationship named across all items first so deletion is
	// atomic: shared nodes whose in-set relationships are also deleted succeed even when
	// processed together (Neo4j DETACH/DELETE semantics).
	nodeSet := map[uint64]bool{}
	relSet := map[uint64]bool{}
	for _, r := range rows {
		for _, item := range c.Items {
			v, err := evalExpr(r, ctx, item)
			if err != nil {
				return err
			}
			if err := collectDeletables(g, v, nodeSet, relSet); err != nil {
				return err
			}
		}
	}
	for id := range relSet {
		if g.Rel(id) == nil {
			continue
		}
		if err := checkRelDelete(ctx.params, g, id); err != nil {
			return err
		}
		g.DeleteRel(id)
		ctx.recordDBHits(1)
		RecordQueryProgress(ctx.params, "relationshipsDeleted", 1)
	}
	for id := range nodeSet {
		node := g.Node(id)
		if node == nil || node.Deleted && !c.Detach {
			continue
		}
		counted := node.Deleted // by a DELETE that left its relationships
		if err := checkNodeDelete(ctx.params, g, id, c.Detach); err != nil {
			return err
		}
		if c.Detach {
			detached := int64(len(g.Neighbors(id, graph.Either, "")))
			RecordQueryProgress(ctx.params, "relationshipsDeleted", detached)
		}
		if err := g.DeleteNode(id, c.Detach); err != nil {
			return err
		}
		ctx.recordDBHits(1)
		if !counted {
			RecordQueryProgress(ctx.params, "nodesDeleted", 1)
		}
	}
	return nil
}

// collectDeletables flattens a deletion target into the sets of nodes and
// relationships to remove without mutating the graph.
func collectDeletables(g *graph.Graph, v any, nodeSet map[uint64]bool, relSet map[uint64]bool) error {
	if err := checkOwner(g, v); err != nil {
		return err
	}
	switch t := v.(type) {
	case nil:
	case *graph.Node:
		nodeSet[t.ID] = true
	case *graph.Relationship:
		relSet[t.ID] = true
	case []any:
		for _, e := range t {
			if err := collectDeletables(g, e, nodeSet, relSet); err != nil {
				return err
			}
		}
	case PathValue:
		return collectDeletables(g, []any(t), nodeSet, relSet)
	default:
		return wrongValueType(v, "NODE, RELATIONSHIP or PATH", "Expected a Node, Relationship or Path, but got %s", ValueText(v))
	}
	return nil
}

// execCall runs a built-in procedure, producing one row per output value.
