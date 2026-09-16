package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
)

func execSet(ctx *EvalCtx, g *graph.Graph, rows []row, c SetClause) error {
	for _, r := range rows {
		if err := applySetItems(ctx, g, r, c.Items); err != nil {
			return err
		}
	}
	return nil
}

// setPropItem applies a single SET prop = value assignment, deleting the property when the value is null and keeping any node's vector in sync.
func setPropItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil {
		return nil // SET on a null target is ignored (Neo4j behavior).
	}
	val, err := evalExpr(r, ctx, it.Value)
	if err != nil {
		return err
	}
	delta, additive := additivePropertyDelta(r, ctx, it)
	switch t := tv.(type) {
	case *graph.Node:
		if additive {
			g.RecordPropertyDelta("node", t.ID, it.Key, delta)
		} else {
			g.ClearPropertyDelta("node", t.ID, it.Key)
		}
		if val == nil {
			g.RemoveNodeProp(t.ID, it.Key) // SET prop = null deletes the property.
		} else if err := g.SetNodeProp(t.ID, it.Key, val); err != nil {
			return err
		}
		if it.Key == nodeVectorProp {
			syncNodeVector(g, t.ID) // SET prop = null deletes the property.
		}
	case *graph.Relationship:
		if additive {
			g.RecordPropertyDelta("rel", t.ID, it.Key, delta)
		} else {
			g.ClearPropertyDelta("rel", t.ID, it.Key)
		}
		if val == nil {
			g.RemoveRelProp(t.ID, it.Key)
		} else if err := g.SetRelProp(t.ID, it.Key, val); err != nil {
			return err
		}
	default:
		return fmt.Errorf("cypher: SET property target must be a node or relationship, got %s", describe(tv))
	}
	return nil
}

func additivePropertyDelta(r row, ctx *EvalCtx, it SetItem) (any, bool) {
	b, ok := it.Value.(BinExpr)
	if !ok || b.Op != "+" {
		return nil, false
	}
	var other Expr
	if p, ok := b.L.(PropExpr); ok && sameProperty(p, it.Target, it.Key) {
		other = b.R
	} else if p, ok := b.R.(PropExpr); ok && sameProperty(p, it.Target, it.Key) {
		other = b.L
	} else {
		return nil, false
	}
	d, err := evalExpr(r, ctx, other)
	if err != nil {
		return nil, false
	}
	switch d.(type) {
	case int64, int, float64, float32:
		return d, true
	}
	return nil, false
}

func sameProperty(p PropExpr, target Expr, key string) bool {
	if p.Key != key {
		return false
	}
	a, aok := p.Target.(VarExpr)
	b, bok := target.(VarExpr)
	return aok && bok && a.Name == b.Name
}

// setAllPropsItem applies SET n = {map}: it replaces the whole property map of a node or relationship (a null value drops the key) and keeps any node's vector in sync. A null target is ignored (Neo4j behavior).
func setAllPropsItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil {
		return nil // SET on a null target is ignored (Neo4j behavior).
	}
	val, err := evalExpr(r, ctx, it.Value)
	if err != nil {
		return err
	}
	m, ok := propertiesForSetAll(val)
	if !ok {
		return fmt.Errorf("cypher: SET = requires a map, got %s", describe(val))
	}
	cleaned := make(graph.Properties, len(m))
	for k, v := range m {
		if v == nil {
			continue // null values drop the property.
		}
		cleaned[k] = v
	}
	switch t := tv.(type) {
	case *graph.Node:
		if err := g.ReplaceNodeProps(t.ID, cleaned); err != nil {
			return err
		}
		syncNodeVector(g, t.ID) // SET = may add/drop the embedding property wholesale.
	case *graph.Relationship:
		if err := g.ReplaceRelProps(t.ID, cleaned); err != nil {
			return err
		}
	default:
		return fmt.Errorf("cypher: SET target must be a node or relationship, got %s", describe(tv))
	}
	return nil
}

// propertiesForSetAll normalizes the two equivalent Cypher RHS forms accepted by SET =:
// a literal/map expression or another node/relationship whose properties are copied.
func propertiesForSetAll(value any) (map[string]any, bool) {
	switch v := value.(type) {
	case map[string]any:
		return v, true
	case *graph.Node:
		return map[string]any(v.Props), true
	case *graph.Relationship:
		return map[string]any(v.Props), true
	default:
		return nil, false
	}
}

// addNodeLabelsItem applies SET n += labels (or SET labels(n) = ...): it adds each label to the target node. A null target is ignored (Neo4j behavior).
func addNodeLabelsItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil { // SET labels on a null target is ignored (Neo4j behavior).
		return nil
	}
	n, ok := tv.(*graph.Node)
	if !ok {
		return fmt.Errorf("cypher: SET labels target must be a node, got %s", describe(tv))
	}
	for _, l := range it.Labels {
		g.AddNodeLabel(n.ID, l)
	}
	dynamic, err := evalDynamicLabels(r, ctx, it.DynamicLabels)
	if err != nil {
		return err
	}
	for _, l := range dynamic {
		g.AddNodeLabel(n.ID, l)
	}
	return nil
}

// mergePropsItem applies SET n += {map}: it merges the map into a node's or relationship's properties (a null value removes that key), keeping any node's vector in sync. A null target is ignored (Neo4j behavior).
func mergePropsItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil {
		return nil // SET += on a null target is ignored (Neo4j behavior).
	}
	val, err := evalExpr(r, ctx, it.Value)
	if err != nil {
		return err
	}
	m, ok := val.(map[string]any)
	if !ok {
		return fmt.Errorf("cypher: SET += requires a map, got %s", describe(val))
	}
	switch t := tv.(type) {
	case *graph.Node:
		for k, v := range m {
			if v == nil {
				g.RemoveNodeProp(t.ID, k)
				continue
			}
			if err := g.SetNodeProp(t.ID, k, v); err != nil {
				return err
			}
		}
		syncNodeVector(g, t.ID) // SET += may add/update the embedding property.
	case *graph.Relationship:
		for k, v := range m {
			if v == nil {
				g.RemoveRelProp(t.ID, k)
				continue
			}
			if err := g.SetRelProp(t.ID, k, v); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("cypher: SET target must be a node or relationship, got %s", describe(tv))
	}
	return nil
}
func applySetItems(ctx *EvalCtx, g *graph.Graph, r row, items []SetItem) error {
	for _, it := range items {
		switch it.Kind {
		case SetProp:
			if err := setPropItem(ctx, g, r, it); err != nil {
				return err
			}
		case SetAllProps:
			if err := setAllPropsItem(ctx, g, r, it); err != nil {
				return err
			}
		case SetAddLabels:
			if err := addNodeLabelsItem(ctx, g, r, it); err != nil {
				return err
			}
		case SetMergeProps:
			if err := mergePropsItem(ctx, g, r, it); err != nil {
				return err
			}
		}
	}
	return nil
}
