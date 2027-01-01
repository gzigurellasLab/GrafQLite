package db

import (
	"cmp"
	"maps"
	"reflect"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// cdcKeyConstraints lists the keys of nodes and relationships: the key
// constraints, and the uniqueness constraints whose properties must all exist.
// The caller holds constraintsMu.
func (d *DB) cdcKeyConstraints() []cdcKeyConstraint {
	rules := slices.Concat(d.constraints, d.graphType.rules())
	type property struct{ entity, token, name string }
	required := map[property]bool{}
	for _, rule := range rules {
		if kind := rule.commandKind(); kind == "NOT NULL" || kind == "TYPED" && rule.Required {
			for _, name := range constraintProperties(rule) {
				required[property{normalizedConstraintEntity(rule.EntityType), rule.Label, name}] = true
			}
		}
	}
	var keys []cdcKeyConstraint
	for _, rule := range rules {
		key := cdcKeyConstraint{
			Label: rule.Label, EntityType: normalizedConstraintEntity(rule.EntityType),
			Properties: slices.Sorted(slices.Values(constraintProperties(rule))),
		}
		optional := func(name string) bool { return !required[property{key.EntityType, key.Label, name}] }
		kind := rule.commandKind()
		if kind != "KEY" && (kind != "UNIQUE" || slices.ContainsFunc(key.Properties, optional)) {
			continue
		}
		if len(key.Properties) != 0 && !slices.ContainsFunc(keys, func(k cdcKeyConstraint) bool { return reflect.DeepEqual(k, key) }) {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b cdcKeyConstraint) int {
		return cmp.Or(cmp.Compare(a.EntityType, b.EntityType), cmp.Compare(a.Label, b.Label), slices.Compare(a.Properties, b.Properties))
	})
	return keys
}

// capturedChange is what one transaction changed: the elements that it touched,
// before and after it.
type capturedChange struct {
	database, mode string
	keys           []cdcKeyConstraint
	before, after  *graph.Graph
}

// changeEvent is a change of one element: the map that queries get, and what
// the map does not show in every mode, for the selectors.
type changeEvent struct {
	value               map[string]any
	changed             []string // names of properties
	element, start, end []elementVersion
}

// elementVersion is an element before or after a change.
type elementVersion struct {
	elementID string
	labels    []string
	keys      []any
}

// events describes the changes of elements in the order that Neo4j documents:
// created, changed, and deleted elements, nodes always before relationships.
func (c capturedChange) events() []changeEvent {
	var created, changed, deleted []changeEvent
	add := func(before, after bool, event changeEvent) {
		switch {
		case !before:
			event.value["operation"] = "c"
			created = append(created, event)
		case !after:
			event.value["operation"] = "d"
			deleted = append(deleted, event)
		default:
			event.value["operation"] = "u"
			changed = append(changed, event)
		}
	}
	for _, id := range unionCDCIDs(c.before.AllNodeIDs(), c.after.AllNodeIDs()) {
		before, after := c.before.Node(id), c.after.Node(id)
		if before == nil || after == nil || !reflect.DeepEqual(before.Labels, after.Labels) || !reflect.DeepEqual(before.Props, after.Props) {
			add(before != nil, after != nil, c.nodeEvent(before, after))
		}
	}
	for _, id := range unionCDCIDs(c.before.AllRelIDs(), c.after.AllRelIDs()) {
		before, after := c.before.Rel(id), c.after.Rel(id)
		if before == nil || after == nil || !reflect.DeepEqual(before.Props, after.Props) {
			add(before != nil, after != nil, c.relationshipEvent(before, after))
		}
	}
	return slices.Concat(created, changed, deleted)
}

func (c capturedChange) nodeEvent(before, after *graph.Node) changeEvent {
	first := cmp.Or(before, after)
	event := c.describeNode(first)
	event["eventType"] = "n"
	states := map[string]any{"before": nil, "after": nil}
	state := func(name string, node, other *graph.Node) {
		if node == nil {
			return
		}
		labels, properties := node.Labels, node.Props
		if c.mode == "DIFF" && other != nil {
			labels = slices.DeleteFunc(slices.Clone(labels), func(label string) bool { return slices.Contains(other.Labels, label) })
			properties = differentProperties(properties, other.Props)
		}
		states[name] = map[string]any{"labels": anyStrings(labels), "properties": copyProperties(properties)}
	}
	state("before", before, after)
	state("after", after, before)
	event["state"] = states
	return changeEvent{
		value: event, element: c.versions(first.ID),
		changed: changedProperties(cmp.Or(before, &graph.Node{}).Props, cmp.Or(after, &graph.Node{}).Props),
	}
}

func (c capturedChange) relationshipEvent(before, after *graph.Relationship) changeEvent {
	first := cmp.Or(before, after)
	states := map[string]any{"before": nil, "after": nil}
	state := func(name string, relationship, other *graph.Relationship) {
		if relationship == nil {
			return
		}
		properties := relationship.Props
		if c.mode == "DIFF" && other != nil {
			properties = differentProperties(properties, other.Props)
		}
		states[name] = map[string]any{"properties": copyProperties(properties)}
	}
	state("before", before, after)
	state("after", after, before)
	id := cypher.ElementID(c.database, first.ID)
	event := changeEvent{
		value: map[string]any{
			"elementId": id, "eventType": "r", "type": first.Type, "state": states,
			"start": c.endpoint(first.Start), "end": c.endpoint(first.End),
			"keys": keysOf("RELATIONSHIP", first.Type, first.Props, c.keys),
		},
		changed: changedProperties(cmp.Or(before, &graph.Relationship{}).Props, cmp.Or(after, &graph.Relationship{}).Props),
		start:   c.versions(first.Start), end: c.versions(first.End),
	}
	for _, relationship := range []*graph.Relationship{before, after} {
		if relationship != nil {
			event.element = append(event.element, elementVersion{id, nil, keysOf("RELATIONSHIP", first.Type, relationship.Props, c.keys)})
		}
	}
	return event
}

// versions returns a node before and after the transaction.
func (c capturedChange) versions(id uint64) []elementVersion {
	var versions []elementVersion
	for _, g := range []*graph.Graph{c.before, c.after} {
		if node := g.Node(id); node != nil {
			version := elementVersion{cypher.ElementID(c.database, id), node.Labels, nil}
			for _, label := range node.Labels {
				version.keys = append(version.keys, keysOf("NODE", label, node.Props, c.keys)...)
			}
			versions = append(versions, version)
		}
	}
	return versions
}

// endpoint describes the start or the end of a relationship as it was before
// the transaction, if it existed.
func (c capturedChange) endpoint(id uint64) map[string]any {
	node := cmp.Or(c.before.Node(id), c.after.Node(id))
	if node == nil {
		node = &graph.Node{ID: id}
	}
	return c.describeNode(node)
}

func (c capturedChange) describeNode(node *graph.Node) map[string]any {
	keys := map[string]any{}
	for _, label := range node.Labels {
		if found := keysOf("NODE", label, node.Props, c.keys); len(found) != 0 {
			keys[label] = found
		}
	}
	return map[string]any{
		"elementId": cypher.ElementID(c.database, node.ID), "labels": anyStrings(node.Labels), "keys": keys,
	}
}

// keysOf lists the values of the keys that the label or type demands.
func keysOf(entity, token string, properties map[string]any, constraints []cdcKeyConstraint) []any {
	keys := []any{}
next:
	for _, constraint := range constraints {
		if constraint.EntityType != entity || constraint.Label != token {
			continue
		}
		key := make(map[string]any, len(constraint.Properties))
		for _, name := range constraint.Properties {
			value, exists := properties[name]
			if !exists {
				continue next
			}
			key[name] = value
		}
		keys = append(keys, key)
	}
	return keys
}

// differentProperties returns the properties that other lacks or has with
// another value.
func differentProperties(properties, other map[string]any) map[string]any {
	different := maps.Clone(properties)
	maps.DeleteFunc(different, func(name string, value any) bool {
		old, exists := other[name]
		return exists && reflect.DeepEqual(old, value)
	})
	return different
}

// changedProperties names the properties that differ.
func changedProperties(before, after map[string]any) []string {
	return slices.Concat(slices.Collect(maps.Keys(differentProperties(before, after))), slices.Collect(maps.Keys(differentProperties(after, before))))
}

func copyProperties(properties map[string]any) map[string]any {
	result := make(map[string]any, len(properties))
	maps.Copy(result, properties)
	return result
}

func unionCDCIDs(a, b []uint64) []uint64 {
	ids := slices.Concat(a, b)
	slices.Sort(ids)
	return slices.Compact(ids)
}
