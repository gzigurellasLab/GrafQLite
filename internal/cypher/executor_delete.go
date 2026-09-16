package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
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
				switch t := tv.(type) {
				case *graph.Node:
					g.RemoveNodeProp(t.ID, it.Key)
				case *graph.Relationship:
					g.RemoveRelProp(t.ID, it.Key)
				default:
					return fmt.Errorf("cypher: REMOVE property target must be a node or relationship, got %s", describe(tv))
				}
			} else {
				n, ok := tv.(*graph.Node)
				if !ok {
					return fmt.Errorf("cypher: REMOVE label target must be a node, got %s", describe(tv))
				}
				for _, l := range it.Labels {
					g.RemoveNodeLabel(n.ID, l)
				}
				dynamic, err := evalDynamicLabels(r, ctx, it.DynamicLabels)
				if err != nil {
					return err
				}
				for _, l := range dynamic {
					g.RemoveNodeLabel(n.ID, l)
				}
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
		g.DeleteRel(id)
	}
	for id := range nodeSet {
		if err := g.DeleteNode(id, c.Detach); err != nil {
			return err
		}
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
