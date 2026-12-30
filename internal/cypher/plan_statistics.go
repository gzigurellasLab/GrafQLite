package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The functions here count elements for the planner. For a large graph they
// return an earlier count, so that planning does not read the graph each time.

// nodesWithLabels counts the nodes with all of the labels.
func nodesWithLabels(g *graph.Graph, labels []string) int {
	switch {
	case g == nil:
		return 0
	case len(labels) == 0:
		return g.NodeCount()
	case len(labels) == 1:
		return g.NodeCountByLabel(labels[0])
	}
	rarest := rarestLabel(g, labels)
	return graph.Statistic(g, g.NodeCountByLabel(rarest), func() int {
		count := 0
		for _, id := range g.NodesByLabel(rarest) {
			if nodeMatchesStaticLabels(g.Node(id), labels) {
				count++
			}
		}
		return count
	}, "nodes", slices.Sorted(slices.Values(labels)))
}

func rarestLabel(g *graph.Graph, labels []string) string {
	return slices.MinFunc(labels, func(a, b string) int { return g.NodeCountByLabel(a) - g.NodeCountByLabel(b) })
}

// relationshipsOfTypes counts the relationships of the types, or all of them
// without a type.
func relationshipsOfTypes(g *graph.Graph, types []string) int {
	if len(types) == 0 {
		return g.RelCount()
	}
	count := 0
	for _, typ := range distinctRelationshipTypes(types) {
		count += g.RelCountByType(typ)
	}
	return count
}

// relationshipStatistic returns the result of read, which reads the
// relationships of the types.
func relationshipStatistic[T any](g *graph.Graph, types []string, read func() T, key ...any) T {
	types = distinctRelationshipTypes(types)
	return graph.Statistic(g, relationshipsOfTypes(g, types), read, append([]any{types}, key...)...)
}

// eachRelationshipOfTypes visits the relationships of the types with the nodes
// at their ends in the direction of the pattern.
func eachRelationshipOfTypes(g *graph.Graph, types []string, direction Direction, visit func(rel *graph.Relationship, left, right *graph.Node)) {
	for _, id := range relationshipTypeScanIDs(g, types) {
		rel := g.Rel(id)
		if rel == nil {
			continue
		}
		left, right := g.Node(rel.Start), g.Node(rel.End)
		if direction == DirIncoming {
			left, right = right, left
		}
		if left != nil && right != nil {
			visit(rel, left, right)
		}
	}
}

// relationshipsBetweenLabels counts the matches of a relationship between nodes
// with these labels. Without a direction a relationship can match both ways.
func relationshipsBetweenLabels(g *graph.Graph, types []string, direction Direction, leftLabels, rightLabels []string) int {
	return relationshipStatistic(g, types, func() int {
		count := 0
		eachRelationshipOfTypes(g, types, direction, func(rel *graph.Relationship, left, right *graph.Node) {
			if nodeMatchesStaticLabels(left, leftLabels) && nodeMatchesStaticLabels(right, rightLabels) {
				count++
			}
			if direction == DirEither && rel.Start != rel.End && nodeMatchesStaticLabels(left, rightLabels) && nodeMatchesStaticLabels(right, leftLabels) {
				count++
			}
		})
		return count
	}, "between", direction, leftLabels, rightLabels)
}

// relationshipsPerPair returns how many relationships connect each pair of
// nodes with these labels that has one, or 1 if there is no such pair.
func relationshipsPerPair(g *graph.Graph, types []string, direction Direction, leftLabels, rightLabels []string) float64 {
	return relationshipStatistic(g, types, func() float64 {
		type pair struct{ left, right uint64 }
		pairs, count := map[pair]struct{}{}, 0
		eachRelationshipOfTypes(g, types, direction, func(_ *graph.Relationship, left, right *graph.Node) {
			if nodeMatchesStaticLabels(left, leftLabels) && nodeMatchesStaticLabels(right, rightLabels) {
				pairs[pair{left.ID, right.ID}] = struct{}{}
				count++
			}
		})
		if count == 0 {
			return 1
		}
		return float64(count) / float64(len(pairs))
	}, "per pair", direction, leftLabels, rightLabels)
}

// labelsAcross returns the labels that all nodes at the other end of these
// relationships share: at the left end if the right one has labels.
func labelsAcross(g *graph.Graph, types []string, direction Direction, leftLabels, rightLabels []string) []string {
	return relationshipStatistic(g, types, func() []string {
		var common []string
		observed := false
		eachRelationshipOfTypes(g, types, direction, func(_ *graph.Relationship, left, right *graph.Node) {
			if !nodeMatchesStaticLabels(left, leftLabels) || !nodeMatchesStaticLabels(right, rightLabels) {
				return
			}
			labels := right.Labels
			if len(rightLabels) != 0 {
				labels = left.Labels
			}
			if !observed {
				common, observed = slices.Clone(labels), true
				return
			}
			common = slices.DeleteFunc(common, func(label string) bool { return !containsString(labels, label) })
		})
		return common
	}, "across", direction, leftLabels, rightLabels)
}

// selfRelationships counts the relationships of the types from a node with the
// labels to itself.
func selfRelationships(g *graph.Graph, types, labels []string) int {
	return relationshipStatistic(g, types, func() int {
		count := 0
		eachRelationshipOfTypes(g, types, DirOutgoing, func(rel *graph.Relationship, node, _ *graph.Node) {
			if rel.Start == rel.End && nodeMatchesStaticLabels(node, labels) {
				count++
			}
		})
		return count
	}, "self", labels)
}

// indexedValues tells how many elements an index has, and how many different
// values.
type indexedValues struct{ population, distinct int }

// indexedElements are the nodes with a label or the relationships of a type.
type indexedElements struct {
	graph         *graph.Graph
	entity, token string
	count         int
	ids           func() []uint64
	properties    func(id uint64) graph.Properties
}

func indexedNodes(g *graph.Graph, label string) indexedElements {
	return indexedElements{g, "NODE", label, g.NodeCountByLabel(label), func() []uint64 { return g.NodesByLabel(label) }, func(id uint64) graph.Properties {
		if node := g.Node(id); node != nil {
			return node.Props
		}
		return nil
	}}
}

func indexedRelationships(g *graph.Graph, typ string) indexedElements {
	return indexedElements{g, "RELATIONSHIP", typ, g.RelCountByType(typ), func() []uint64 { return g.RelIDsByType(typ) }, func(id uint64) graph.Properties {
		if relationship := g.Rel(id); relationship != nil {
			return relationship.Props
		}
		return nil
	}}
}

// valuesOf counts the elements that have a value for each of the properties,
// and the different combinations of these values.
func (e indexedElements) valuesOf(properties ...string) indexedValues {
	return graph.Statistic(e.graph, e.count, func() indexedValues {
		population, distinct := 0, map[string]struct{}{}
		for _, id := range e.ids() {
			if key, complete := indexedValueKey(e.properties(id), properties); complete {
				population++
				distinct[key] = struct{}{}
			}
		}
		return indexedValues{population, len(distinct)}
	}, "values", e.entity, e.token, properties)
}

func indexedValueKey(values graph.Properties, properties []string) (string, bool) {
	if len(properties) == 1 {
		return membershipStatisticKey(values[properties[0]])
	}
	var tuple strings.Builder
	for _, property := range properties {
		value := values[property]
		if value == nil {
			return "", false
		}
		encoded := graph.AppendValue(nil, value)
		fmt.Fprintf(&tuple, "%d:", len(encoded))
		tuple.Write(encoded)
	}
	return tuple.String(), true
}

// planningContext evaluates values for the index lookups of a match without its
// input rows.
func planningContext(g *graph.Graph, params Params, patterns []Pattern) *EvalCtx {
	ctx := NewEvalCtx(g, params)
	ctx.planning, ctx.planned = true, map[string]bool{}
	for _, name := range matchBoundVars(nil, patterns) {
		ctx.planned[name] = true
	}
	return ctx
}

// nodeSeekRows returns how many nodes an index finds for these values. For a
// value that differs between rows it is the average.
func nodeSeekRows(g *graph.Graph, label string, values map[string]any) float64 {
	if slices.ContainsFunc(slices.Collect(maps.Values(values)), isRowValue) {
		return indexedNodes(g, label).valuesOf(slices.Sorted(maps.Keys(values))...).average()
	}
	return float64(len(g.NodeIDsByLabelProps(label, values)))
}

func relationshipSeekRows(g *graph.Graph, relationshipType string, values map[string]any) float64 {
	if slices.ContainsFunc(slices.Collect(maps.Values(values)), isRowValue) {
		return indexedRelationships(g, relationshipType).valuesOf(slices.Sorted(maps.Keys(values))...).average()
	}
	return float64(len(g.RelIDsByTypeProps(relationshipType, values)))
}

func (v indexedValues) average() float64 {
	return float64(v.population) / float64(max(v.distinct, 1))
}
