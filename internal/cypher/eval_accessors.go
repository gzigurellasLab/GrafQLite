package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"time"
)

func clampIndex(i, n int) int {
	if i < 0 {
		i += n
	}
	if i < 0 {
		return 0
	}
	if i > n {
		return n
	}
	return i
}

func indexValue(target, idx any) (any, error) {
	if target == nil || idx == nil {
		return nil, nil
	}
	switch t := target.(type) {
	case []any:
		i, ok := toInt64(idx)
		if !ok {
			return nil, fmt.Errorf("cypher: index must be an integer when indexing a list")
		}
		n := int(i)
		if n < 0 {
			n += len(t)
		}
		if n < 0 || n >= len(t) {
			return nil, nil
		}
		return t[n], nil
	case map[string]any:
		key, ok := idx.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: map key must be a string")
		}
		return t[key], nil
	case *graph.Node, *graph.Relationship:
		// Dynamic property access: n['name'] looks up the named property. A missing
		// property yields null (Neo4j behavior); a non-string key is an error.
		key, ok := idx.(string)
		if !ok {
			return nil, fmt.Errorf("cypher: cannot index a value of type %s", describe(target))
		}
		v, _ := propLookup(t, key)
		return v, nil
	case string:
		// Cypher does not allow element access on strings (Neo4j: "expected
		// List<T> but was String"); only lists and maps are indexable.
		return nil, fmt.Errorf("cypher: expected List<T> but was String")
	case DateValue, LocalDateTimeValue, DateTimeValue, TimeValue, LocalTimeValue, DurationValue:
		if name, ok := idx.(string); ok {
			return component(target, name)
		}
	}
	return nil, fmt.Errorf("cypher: cannot index a value of type %s", describe(target))
}

// isDeletedEntity reports whether el is a node or relationship that has been
// removed from the graph (access after deletion is an error in Neo4j).
func isDeletedEntity(el any) bool {
	switch v := el.(type) {
	case *graph.Node:
		return v.Deleted
	case *graph.Relationship:
		return v.Deleted
	}
	return false
}

func propValue(el any, key string) (any, error) {
	if el == nil {
		return nil, nil
	}
	switch el.(type) {
	case *graph.Node, *graph.Relationship, map[string]any:
		v, _ := propLookup(el, key)
		return v, nil
	case DateValue, LocalDateTimeValue, DateTimeValue, TimeValue, LocalTimeValue, DurationValue, PointValue:
		return component(el, key)
	default:
		return nil, fmt.Errorf("cypher: property access on %s is not supported", describe(el))
	}
}

func propertyVisible(ctx *EvalCtx, entity any, key string) (bool, error) {
	if ctx == nil || ctx.entityPropertyAccessFilter == nil {
		return true, nil
	}
	switch entity.(type) {
	case *graph.Node:
		return ctx.entityPropertyAccessFilter("NODE", entity, key, ctx.g)
	case *graph.Relationship:
		return ctx.entityPropertyAccessFilter("RELATIONSHIP", entity, key, ctx.g)
	default:
		return true, nil
	}
}

func visibleEntityProperties(ctx *EvalCtx, entity any) (map[string]any, error) {
	props, ok := graphEntityProperties(entity)
	if !ok {
		return nil, nil
	}
	visible := make(map[string]any, len(props))
	for key, value := range props {
		allowed, err := propertyVisible(ctx, entity, key)
		if err != nil {
			return nil, err
		}
		if allowed {
			visible[key] = cloneUserFunctionValue(value)
		}
	}
	return visible, nil
}

func graphEntityProperties(entity any) (map[string]any, bool) {
	switch value := entity.(type) {
	case *graph.Node:
		return value.Props, true
	case *graph.Relationship:
		return value.Props, true
	default:
		return nil, false
	}
}

func propLookup(el any, key string) (any, bool) {
	var props map[string]any
	switch v := el.(type) {
	case *graph.Node:
		props = v.Props
	case *graph.Relationship:
		props = v.Props
	case map[string]any:
		props = v
	}
	value, ok := props[key]
	return value, ok
}

// neo4jWeekDay maps a Go weekday to Neo4j's: Monday=1 ... Sunday=7.
func neo4jWeekDay(t time.Time) int {
	d := int(t.Weekday()) // 0=Sunday
	if d == 0 {
		return 7
	}
	return d
}
