package cypher

import (
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func cypherPredicateListItems(value any) ([]any, bool) {
	if items, ok := value.([]any); ok {
		return items, true
	}
	reflected := reflect.ValueOf(value)
	if !reflected.IsValid() || (reflected.Kind() != reflect.Slice && reflected.Kind() != reflect.Array) {
		return nil, false
	}
	// BYTEARRAY is a pass-through value in Cypher, not a LIST type.
	if reflected.Type().Elem().Kind() == reflect.Uint8 {
		return nil, false
	}
	items := make([]any, reflected.Len())
	for index := range items {
		items[index] = reflected.Index(index).Interface()
	}
	return items, true
}

func cypherPredicateInteger(value any) (int64, bool) {
	switch number := value.(type) {
	case int:
		return int64(number), true
	case int8:
		return int64(number), true
	case int16:
		return int64(number), true
	case int32:
		return int64(number), true
	case int64:
		return number, true
	case uint:
		if uint64(number) <= math.MaxInt64 {
			return int64(number), true
		}
	case uint8:
		return int64(number), true
	case uint16:
		return int64(number), true
	case uint32:
		return int64(number), true
	case uint64:
		if number <= math.MaxInt64 {
			return int64(number), true
		}
	}
	return 0, false
}

func matchesCypherPropertyValue(value any) bool {
	// Keep the Cypher predicate identical to the value rules enforced by graph
	// storage: property lists must be flat, non-null, and homogeneous.
	if list, ok := value.([]any); ok && len(list) > 0 {
		if _, ok := list[0].(graph.Vector); ok {
			return false // such a list can be stored, but Neo4j says no here
		}
	}
	return graph.ValidateValue(value) == nil
}

func matchesVectorType(value any, t propertyType) bool {
	values, ok := vectorCoordinates(value)
	if !ok || len(values) == 0 || t.dimension != "" && t.dimension != strconv.Itoa(len(values)) {
		return false
	}
	if t.coordinate == "" {
		return true
	}
	coordinate := ""
	if vector, isTyped := value.(graph.Vector); isTyped {
		coordinate = vector.CoordinateType()
	}
	if _, isFloat32 := value.(graph.Float32List); isFloat32 {
		coordinate = "FLOAT32"
	}
	if strings.TrimSuffix(coordinate, "64") != t.coordinate {
		return false
	}
	isFloat := strings.HasPrefix(coordinate, "FLOAT")
	return !slices.ContainsFunc(values, func(value any) bool {
		switch value.(type) {
		case float32, float64:
			return !isFloat
		case int64:
			return isFloat
		default:
			return true
		}
	})
}

func vectorCoordinates(value any) ([]any, bool) {
	switch vector := value.(type) {
	case graph.Float32List:
		values := make([]any, len(vector))
		for index, coordinate := range vector {
			values[index] = coordinate
		}
		return values, true
	case graph.Vector:
		return vector.Coordinates(), true
	default:
		return nil, false
	}
}
