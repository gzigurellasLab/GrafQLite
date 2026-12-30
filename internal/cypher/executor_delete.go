package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func execRemove(ctx *EvalCtx, g *graph.Graph, rows []row, c RemoveClause) error {
	for _, r := range rows {
		for _, it := range c.Items {
			tv, err := evalExpr(r, ctx, it.Target)
			if err != nil {
				return err
			}
			if tv == nil {
				continue
			}
			if it.RemoveProp {
				key, err := updatedKey(ctx, r, "REMOVE", it.Key, it.DynamicKey)
				if err != nil {
					return err
				}
				switch t := tv.(type) {
				case *graph.Node:
					if err := checkNodeWrite(ctx.params, "SET PROPERTY", t.Labels, key); err != nil {
						return err
					}
					if _, exists := t.Props[key]; exists {
						RecordQueryProgress(ctx.params, "propertiesSet", 1)
					}
					g.RemoveNodeProp(t.ID, key)
					ctx.recordDBHits(1)
				case *graph.Relationship:
					if err := checkRelWrite(ctx.params, "SET PROPERTY", t.Type, key); err != nil {
						return err
					}
					if _, exists := t.Props[key]; exists {
						RecordQueryProgress(ctx.params, "propertiesSet", 1)
					}
					g.RemoveRelProp(t.ID, key)
					ctx.recordDBHits(1)
				default:
					return fmt.Errorf("cypher: REMOVE property target must be a node or relationship, got %s", describe(tv))
				}
			} else {
				n, ok := tv.(*graph.Node)
				if !ok {
					return fmt.Errorf("cypher: REMOVE label target must be a node, got %s", describe(tv))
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
			collectDeletables(v, nodeSet, relSet)
		}
	}
	for id := range relSet {
		if err := checkRelDelete(ctx.params, g, id); err != nil {
			return err
		}
		g.DeleteRel(id)
		ctx.recordDBHits(1)
		RecordQueryProgress(ctx.params, "relationshipsDeleted", 1)
	}
	for id := range nodeSet {
		if err := checkNodeDelete(ctx.params, g, id, c.Detach); err != nil {
			return err
		}
		if c.Detach {
			var detached int64
			for _, relationship := range g.Rels() {
				if relationship.Start == id || relationship.End == id {
					detached++
				}
			}
			RecordQueryProgress(ctx.params, "relationshipsDeleted", detached)
		}
		if err := g.DeleteNode(id, c.Detach); err != nil {
			return err
		}
		ctx.recordDBHits(1)
		RecordQueryProgress(ctx.params, "nodesDeleted", 1)
	}
	return nil
}

// collectDeletables flattens a deletion target into the sets of nodes and
// relationships to remove without mutating the graph.
func collectDeletables(v any, nodeSet map[uint64]bool, relSet map[uint64]bool) {
	switch t := v.(type) {
	case *graph.Node:
		nodeSet[t.ID] = true
	case *graph.Relationship:
		relSet[t.ID] = true
	case []any:
		for _, e := range t {
			collectDeletables(e, nodeSet, relSet)
		}
	case PathValue:
		for _, e := range t {
			switch el := e.(type) {
			case *graph.Node:
				nodeSet[el.ID] = true
			case *graph.Relationship:
				relSet[el.ID] = true
			}
		}
	}
}

func deleteValue(g *graph.Graph, v any, detach bool) error {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case *graph.Node:
		return g.DeleteNode(t.ID, detach)
	case *graph.Relationship:
		g.DeleteRel(t.ID)
		return nil
	case []any:
		for _, e := range t {
			if err := deleteValue(g, e, detach); err != nil {
				return err
			}
		}
		return nil
	case PathValue:
		for i := 0; i < len(t); i++ {
			switch e := t[i].(type) {
			case *graph.Node:
				if err := g.DeleteNode(e.ID, detach); err != nil {
					return err
				}
			case *graph.Relationship:
				g.DeleteRel(e.ID)
			}
		}
		return nil
	}
	return fmt.Errorf("cypher: DELETE target must be a node or relationship, got %s", describe(v))
}

// execCall runs a built-in procedure, producing one row per output value.
