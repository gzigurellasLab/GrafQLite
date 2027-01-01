package cypher

import (
	"fmt"
	"reflect"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func execSet(ctx *EvalCtx, g *graph.Graph, rows []row, c SetClause) error {
	for _, r := range rows {
		ctx.startRow(r)
		if err := applySetItems(ctx, g, r, c.Items); err != nil {
			return err
		}
	}
	return nil
}

// setPropItems applies consecutive assignments to properties of one target. All
// values are computed before the first property changes, like in Neo4j; a null
// value deletes the property.
func setPropItems(ctx *EvalCtx, g *graph.Graph, r row, items []SetItem) error {
	target, err := evalExpr(r, ctx, items[0].Target)
	if err != nil {
		return err
	}
	if target == nil {
		return nil // SET on a null target is ignored (Neo4j behavior).
	}
	if !isEntity(target) {
		return notAnEntity(items[0].Target, target)
	}
	type assignment struct{ value, delta any }
	assignments := make([]assignment, len(items))
	for i, item := range items {
		if assignments[i].value, err = evalStored(r, ctx, item.Value); err != nil {
			return err
		}
		assignments[i].delta, _ = additivePropertyDelta(r, ctx, item)
	}
	written := make(map[string]bool, len(items))
	unchanged := false // the last assignment
	for i, item := range items {
		key, err := updatedKey(ctx, r, item.Key, item.DynamicKey)
		if err != nil {
			return err
		}
		delta := assignments[i].delta
		if written[key] {
			delta = nil // it replaces the value that was just written
		}
		written[key] = true
		unchanged = assignments[i].value == nil && !hasProperty(target, key)
		if err := setProp(ctx, g, target, key, assignments[i].value, delta); err != nil {
			return err
		}
	}
	// Neo4j counts a null for a property that is not there only beside others.
	if (len(items) > 1 || !unchanged) && !ignoresProperties(g, target) {
		RecordQueryProgress(ctx.params, "propertiesSet", int64(len(written)))
	}
	return nil
}

func hasProperty(entity any, key string) bool {
	var properties graph.Properties
	switch v := entity.(type) {
	case *graph.Node:
		properties = v.Props
	case *graph.Relationship:
		properties = v.Props
	}
	_, exists := properties[key]
	return exists
}

// setProp writes one property and keeps any node's vector in sync. The delta is
// the number that the assignment adds to the property, or nil.
func setProp(ctx *EvalCtx, g *graph.Graph, target any, key string, val, delta any) error {
	if !validTokenName(key) && val != nil {
		return &TokenNameError{key, PropertyToken}
	}
	if ignoresProperties(g, target) {
		return nil // as in Neo4j
	}
	switch t := target.(type) {
	case *graph.Node:
		if err := checkNodeWrite(ctx.params, "SET PROPERTY", t.Labels, key); err != nil {
			return err
		}
		if delta != nil {
			g.RecordPropertyDelta("node", t.ID, key, delta)
		} else {
			g.ClearPropertyDelta("node", t.ID, key)
		}
		if val == nil {
			g.RemoveNodeProp(t.ID, key) // SET prop = null deletes the property.
		} else if err := g.SetNodeProp(t.ID, key, val); err != nil {
			return err
		} else {
			ctx.recordEntityPropertyWrite("NODE", t, key)
		}
		ctx.recordDBHits(1)
		if key == nodeVectorProp {
			syncNodeVector(g, t.ID) // SET prop = null deletes the property.
		}
	case *graph.Relationship:
		if err := checkRelWrite(ctx.params, "SET PROPERTY", t.Type, key); err != nil {
			return err
		}
		if delta != nil {
			g.RecordPropertyDelta("rel", t.ID, key, delta)
		} else {
			g.ClearPropertyDelta("rel", t.ID, key)
		}
		if val == nil {
			g.RemoveRelProp(t.ID, key)
		} else if err := g.SetRelProp(t.ID, key, val); err != nil {
			return err
		} else {
			ctx.recordEntityPropertyWrite("RELATIONSHIP", t, key)
		}
		ctx.recordDBHits(1)
	default:
		return fmt.Errorf("cypher: %s has no properties", describe(target)) // the callers have checked it
	}
	return nil
}

// additivePropertyDelta returns the number that SET n.k = n.k + number adds.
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

// checkPropertyNames checks the names of the properties that a map writes.
func checkPropertyNames(values map[string]any) error {
	for name, value := range values {
		if value != nil && !validTokenName(name) {
			return &TokenNameError{name, PropertyToken}
		}
	}
	return nil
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
	val, err := evalStored(r, ctx, it.Value)
	if err != nil {
		return err
	}
	m, err := copiedProperties(val)
	if err != nil {
		return err
	}
	if err := checkPropertyNames(m); err != nil {
		return err
	}
	cleaned := make(graph.Properties, len(m))
	for k, v := range m {
		if v == nil {
			continue // null values drop the property.
		}
		cleaned[k] = v
	}
	if ignoresProperties(g, tv) {
		return nil
	}
	switch t := tv.(type) {
	case *graph.Node:
		propertyChanges := propertyKeyUnionSize(t.Props, m)
		if err := checkNodeWrite(ctx.params, "SET PROPERTY", t.Labels, propertyNames(t.Props, cleaned)...); err != nil {
			return err
		}
		if err := g.ReplaceNodeProps(t.ID, cleaned); err != nil {
			return err
		}
		for key := range cleaned {
			ctx.recordEntityPropertyWrite("NODE", t, key)
		}
		RecordQueryProgress(ctx.params, "propertiesSet", int64(propertyChanges))
		syncNodeVector(g, t.ID) // SET = may add/drop the embedding property wholesale.
	case *graph.Relationship:
		propertyChanges := propertyKeyUnionSize(t.Props, m)
		if err := checkRelWrite(ctx.params, "SET PROPERTY", t.Type, propertyNames(t.Props, cleaned)...); err != nil {
			return err
		}
		if err := g.ReplaceRelProps(t.ID, cleaned); err != nil {
			return err
		}
		for key := range cleaned {
			ctx.recordEntityPropertyWrite("RELATIONSHIP", t, key)
		}
		RecordQueryProgress(ctx.params, "propertiesSet", int64(propertyChanges))
	default:
		return notAnEntity(it.Target, tv)
	}
	return nil
}

func propertyKeyUnionSize(current, replacement graph.Properties) int {
	keys := make(map[string]struct{}, len(current)+len(replacement))
	for key := range current {
		keys[key] = struct{}{}
	}
	for key := range replacement {
		keys[key] = struct{}{}
	}
	return len(keys)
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
		return notANode(tv)
	}
	if err := checkNodeExists(g, n); err != nil {
		return err
	}
	addedLabels := int64(0)
	seenLabels := make(map[string]bool, len(n.Labels)+len(it.Labels))
	for _, label := range n.Labels {
		seenLabels[label] = true
	}
	if err := checkNodeWrite(ctx.params, "SET LABEL", n.Labels, it.Labels...); err != nil {
		return err
	}
	for _, l := range it.Labels {
		if !seenLabels[l] {
			addedLabels++
		}
		seenLabels[l] = true
		g.AddNodeLabel(n.ID, l)
	}
	dynamic, err := evalDynamicLabels(r, ctx, it.DynamicLabels)
	if err != nil {
		return err
	}
	if err := checkNodeWrite(ctx.params, "SET LABEL", n.Labels, dynamic...); err != nil {
		return err
	}
	for _, l := range dynamic {
		if !seenLabels[l] {
			addedLabels++
		}
		seenLabels[l] = true
		g.AddNodeLabel(n.ID, l)
	}
	RecordQueryProgress(ctx.params, "labelsAdded", addedLabels)
	return nil
}

func hasNodeLabel(node *graph.Node, label string) bool {
	if node == nil {
		return false
	}
	for _, existing := range node.Labels {
		if existing == label {
			return true
		}
	}
	return false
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
	val, err := evalStored(r, ctx, it.Value)
	if err != nil {
		return err
	}
	m, err := copiedProperties(val)
	if err != nil {
		return err
	}
	if err := checkPropertyNames(m); err != nil {
		return err
	}
	if ignoresProperties(g, tv) {
		return nil
	}
	RecordQueryProgress(ctx.params, "propertiesSet", int64(len(m)))
	switch t := tv.(type) {
	case *graph.Node:
		if err := checkNodeWrite(ctx.params, "SET PROPERTY", t.Labels, propertyNames(m)...); err != nil {
			return err
		}
		for k, v := range m {
			if v == nil {
				g.RemoveNodeProp(t.ID, k)
				continue
			}
			if err := g.SetNodeProp(t.ID, k, v); err != nil {
				return err
			}
			ctx.recordEntityPropertyWrite("NODE", t, k)
		}
		syncNodeVector(g, t.ID) // SET += may add/update the embedding property.
	case *graph.Relationship:
		if err := checkRelWrite(ctx.params, "SET PROPERTY", t.Type, propertyNames(m)...); err != nil {
			return err
		}
		for k, v := range m {
			if v == nil {
				g.RemoveRelProp(t.ID, k)
				continue
			}
			if err := g.SetRelProp(t.ID, k, v); err != nil {
				return err
			}
			ctx.recordEntityPropertyWrite("RELATIONSHIP", t, k)
		}
	default:
		return notAnEntity(it.Target, tv)
	}
	return nil
}

func applySetItems(ctx *EvalCtx, g *graph.Graph, r row, items []SetItem) error {
	for len(items) > 0 {
		it, count := items[0], 1
		switch it.Kind {
		case SetProp:
			for count < len(items) && items[count].Kind == SetProp && reflect.DeepEqual(items[count].Target, it.Target) {
				count++
			}
			if err := setPropItems(ctx, g, r, items[:count]); err != nil {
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
		items = items[count:]
	}
	return nil
}
