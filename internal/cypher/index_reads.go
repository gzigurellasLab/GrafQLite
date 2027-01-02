package cypher

import "github.com/gzigurellasLab/GrafQLite/internal/graph"

// countEqualityReads notes that a query seeks the elements with these values in
// an index a number of times.
func countEqualityReads(g *graph.Graph, entity, token string, values map[string]any, times int) {
	find := g.IndexCatalog().FindNodePropertyIndex
	if entity == "RELATIONSHIP" {
		find = g.IndexCatalog().FindRelationshipPropertyIndex
	}
	for _, value := range values {
		if value == nil {
			return // nothing is equal to null
		}
	}
	if index, _, found := find(token, values); found {
		g.IndexCatalog().CountReads(index.Name, times)
	}
}

// countMembershipReads is countEqualityReads for each of several values of a
// property.
func countMembershipReads(g *graph.Graph, entity, token, property string, values []any) {
	for _, value := range values {
		if value != nil {
			countEqualityReads(g, entity, token, map[string]any{property: value}, int(distinctIndexMembershipProbeCount(values)))
			return
		}
	}
}

// countPointRead notes that a query looks for points in an area.
func countPointRead(g *graph.Graph, entity, token string, predicates map[string]SpatialIndexPredicate) {
	find := g.IndexCatalog().FindNodePointIndex
	if entity == "RELATIONSHIP" {
		find = g.IndexCatalog().FindRelationshipPointIndex
	}
	for _, property := range sortedSpatialKeys(predicates) {
		if index, found := find(token, property); found {
			g.IndexCatalog().CountReads(index.Name, 1)
			return
		}
	}
}

// countRangeRead notes that a query reads a part of an index in its order.
// Equalities are about the other properties of a composite index.
func countRangeRead(g *graph.Graph, entity, token, property string, equalities map[string]any, text bool) {
	catalog := g.IndexCatalog()
	relationship := entity == "RELATIONSHIP"
	var index graph.PropertyIndex
	var found bool
	switch {
	case text:
		index, found = catalog.FindPropertyIndexByHint(entity, token, []string{property}, "TEXT")
	case len(equalities) != 0 && relationship:
		index, _, found = catalog.FindRelationshipCompositeRangeIndex(token, equalities, property)
	case len(equalities) != 0:
		index, _, found = catalog.FindNodeCompositeRangeIndex(token, equalities, property)
	case relationship:
		index, found = catalog.FindRelationshipPropertyRangeIndex(token, property)
	default:
		index, found = catalog.FindNodePropertyRangeIndex(token, property)
	}
	if found {
		catalog.CountReads(index.Name, 1)
	}
}
