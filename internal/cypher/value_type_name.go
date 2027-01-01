package cypher

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// cypherType is the most precise type of a value.
type cypherType struct {
	name     string // without NOT NULL; "LIST" and "VECTOR" have more fields
	nullable bool
	elements []cypherType // of a LIST: the union, in the order of cypherTypeNames

	coordinateType string // of a VECTOR
	dimension      int    // of a VECTOR
}

// cypherTypeNames has the order in which Neo4j writes the types of a union.
var cypherTypeNames = []string{
	"NOTHING", "NULL", "BOOLEAN", "STRING", "UUID", "INTEGER", "FLOAT", "DATE",
	"LOCAL TIME", "ZONED TIME", "LOCAL DATETIME", "ZONED DATETIME", "DURATION",
	"POINT", "NODE", "RELATIONSHIP", "VECTOR", "MAP", "LIST", "PATH", "ANY",
}

var vectorCoordinateNames = []string{"INTEGER8", "INTEGER16", "INTEGER32", "INTEGER64", "FLOAT32", "FLOAT64"}

// valueTypeName returns the result of valueType().
func valueTypeName(value any) string {
	return typeOfValue(value).String()
}

func (t cypherType) String() string {
	name := t.name
	switch name {
	case "NOTHING", "NULL":
		return name
	case "VECTOR":
		name = fmt.Sprintf("VECTOR<%s NOT NULL>(%d)", strings.TrimSuffix(t.coordinateType, "64"), t.dimension)
	case "LIST":
		elements := make([]string, len(t.elements))
		for i, element := range t.elements {
			elements[i] = element.String()
		}
		name = "LIST<" + strings.Join(elements, " | ") + ">"
	}
	if t.nullable {
		return name
	}
	return name + " NOT NULL"
}

func typeOfValue(value any) cypherType {
	switch value := value.(type) {
	case nil:
		return cypherType{name: "NULL", nullable: true}
	case bool:
		return cypherType{name: "BOOLEAN"}
	case int64:
		return cypherType{name: "INTEGER"}
	case float64:
		return cypherType{name: "FLOAT"}
	case string:
		return cypherType{name: "STRING"}
	case UUIDValue:
		return cypherType{name: "UUID"}
	case DateValue:
		return cypherType{name: "DATE"}
	case LocalTimeValue:
		return cypherType{name: "LOCAL TIME"}
	case TimeValue:
		return cypherType{name: "ZONED TIME"}
	case LocalDateTimeValue:
		return cypherType{name: "LOCAL DATETIME"}
	case DateTimeValue:
		return cypherType{name: "ZONED DATETIME"}
	case DurationValue:
		return cypherType{name: "DURATION"}
	case PointValue:
		return cypherType{name: "POINT"}
	case *graph.Node:
		return cypherType{name: "NODE"}
	case *graph.Relationship:
		return cypherType{name: "RELATIONSHIP"}
	case PathValue:
		return cypherType{name: "PATH"}
	case map[string]any:
		return cypherType{name: "MAP"}
	case graph.Vector:
		return cypherType{name: "VECTOR", coordinateType: value.CoordinateType(), dimension: len(value.Coordinates())}
	case graph.Float32List:
		return cypherType{name: "LIST", elements: []cypherType{{name: "FLOAT"}}}
	case graph.ByteArray:
		return cypherType{name: "LIST", elements: []cypherType{{name: "INTEGER"}}}
	case []any:
		return cypherType{name: "LIST", elements: unionOfValueTypes(value)}
	default:
		return cypherType{name: "ANY"}
	}
}

// unionOfValueTypes returns the types of the values without repetitions and
// without types that another one includes. A null makes all types nullable.
func unionOfValueTypes(values []any) []cypherType {
	if len(values) == 0 {
		return []cypherType{{name: "NOTHING", nullable: true}}
	}
	var types []cypherType
	hasNull := false
	for _, value := range values {
		if value == nil {
			hasNull = true
			continue
		}
		candidate := typeOfValue(value)
		if slices.ContainsFunc(types, candidate.isIncludedIn) {
			continue
		}
		types = slices.DeleteFunc(types, func(known cypherType) bool { return known.isIncludedIn(candidate) })
		types = append(types, candidate)
	}
	if len(types) == 0 {
		return []cypherType{{name: "NULL", nullable: true}}
	}
	slices.SortFunc(types, compareCypherTypes)
	for i := range types {
		types[i].nullable = hasNull
	}
	return types
}

func (t cypherType) isIncludedIn(other cypherType) bool {
	if t.nullable && !other.nullable {
		return false
	}
	switch t.name {
	case "NOTHING", "NULL":
		return true
	case "VECTOR":
		return other.name == "VECTOR" && t.coordinateType == other.coordinateType && t.dimension == other.dimension
	case "LIST":
		if other.name != "LIST" {
			return false
		}
		for _, element := range t.elements {
			if element.name != "NOTHING" && !slices.ContainsFunc(other.elements, element.isIncludedIn) {
				return false
			}
		}
		return true
	default:
		return t.name == other.name
	}
}

// compareCypherTypes gives the order of a union. Lists with fewer types come
// first, and a type comes before its nullable form.
func compareCypherTypes(a, b cypherType) int {
	return cmp.Or(
		cmp.Compare(slices.Index(cypherTypeNames, a.name), slices.Index(cypherTypeNames, b.name)),
		cmp.Compare(len(a.elements), len(b.elements)),
		slices.CompareFunc(a.elements, b.elements, compareCypherTypes),
		cmp.Compare(slices.Index(vectorCoordinateNames, a.coordinateType), slices.Index(vectorCoordinateNames, b.coordinateType)),
		cmp.Compare(a.coordinateType, b.coordinateType),
		cmp.Compare(a.dimension, b.dimension),
		compareBools(a.nullable, b.nullable),
	)
}

func compareBools(a, b bool) int {
	switch {
	case a == b:
		return 0
	case b:
		return -1
	default:
		return 1
	}
}
