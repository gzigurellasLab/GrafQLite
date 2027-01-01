package cypher

import (
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// NameAccessFilter tells if a user may know a label (kind NODE) or a
// relationship type. Without a filter, the user may know all of them.
type NameAccessFilter func(kind, name string) bool

const NameAccessFilterParam = "__gql.nameAccessFilter"

// readAccess has the filters for what a procedure shows to its caller. A
// filter is nil if the caller may see everything.
type readAccess struct {
	entity   EntityAccessFilter
	property EntityPropertyAccessFilter
	name     NameAccessFilter
}

func readAccessOf(params Params) readAccess {
	var access readAccess
	access.entity, _ = params[EntityAccessFilterParam].(EntityAccessFilter)
	access.property, _ = params[EntityPropertyAccessFilterParam].(EntityPropertyAccessFilter)
	access.name, _ = params[NameAccessFilterParam].(NameAccessFilter)
	return access
}

// boostedParams returns the parameters of a procedure that runs with all
// privileges.
func boostedParams(params Params) Params {
	params = maps.Clone(params)
	for _, filter := range []string{EntityAccessFilterParam, EntityPropertyAccessFilterParam, NameAccessFilterParam, WriteAccessFilterParam} {
		delete(params, filter)
	}
	return params
}

func isBoosted(procedure string, params Params) bool {
	boosts, _ := params[ProcedureBoostsParam].(map[string]bool)
	return boosts[strings.ToLower(procedure)]
}

func entityKind(entity any) string {
	if _, isRelationship := entity.(*graph.Relationship); isRelationship {
		return "RELATIONSHIP"
	}
	return "NODE"
}

// shows reports whether the caller may see an entity and all the named
// properties. The names of an index belong here even if the entity does not
// have all the properties: a hit must not tell anything about hidden ones.
func (t *Tx) shows(entity any, properties ...string) bool {
	kind := entityKind(entity)
	check := func(allowed bool, err error) bool {
		if err != nil && t.failed == nil {
			t.failed = err
		}
		return allowed && err == nil
	}
	if t.access.entity != nil && !check(t.access.entity(kind, entity, t.g)) {
		return false
	}
	return t.access.property == nil || !slices.ContainsFunc(properties, func(name string) bool {
		return !check(t.access.property(kind, entity, name, t.g))
	})
}

func visibleEntities[E any](t *Tx, entities []E) []E {
	if t.access.entity == nil {
		return entities
	}
	var visible []E
	for _, entity := range entities {
		if t.shows(entity) {
			visible = append(visible, entity)
		}
	}
	return visible
}

func (t *Tx) visibleNames(kind string, names []string) []string {
	if t.access.name == nil {
		return names
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !t.access.name(kind, name) })
}

// visibleHits returns the best hits of an index, without the ones that the
// caller may not see.
func visibleHits[H any](t *Tx, hits []H, limit int, properties []string, entity func(H) any) []H {
	if t.access.entity != nil || t.access.property != nil {
		var visible []H
		for _, hit := range hits {
			if len(visible) >= limit {
				break
			}
			if t.shows(entity(hit), properties...) {
				visible = append(visible, hit)
			}
		}
		hits = visible
	}
	return hits[:min(limit, len(hits))]
}
