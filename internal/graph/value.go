package graph

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Temporal is implemented by temporal/point property values (dates, times, durations, points) so the codec can serialize
// them canonically and validation can accept them as first-class property values. The Cypher package's DateValue,
// DateTimeValue, TimeValue, DurationValue, PointValue, etc. all satisfy this via their TemporalString() method.
type Temporal interface {
	TemporalString() string
}

// UUID is implemented by first-class UUID property values without coupling
// graph storage to the Cypher package.
type UUID interface {
	UUIDBytes() [16]byte
}

// Float32List preserves Neo4j's FloatArray vector-property representation.
// It is encoded as a numeric property list over Bolt while retaining its
// element width for schema introspection and persistence.
type Float32List []float32

// ByteArray is a list of bytes that a driver sent. Queries see it as a list of
// the integers from -128 to 127, as Neo4j does, and the driver gets it back as
// bytes.
type ByteArray []byte

// Elements returns the list that queries see.
func (l Float32List) Elements() []any {
	out := make([]any, len(l))
	for i, item := range l {
		out[i] = float64(item)
	}
	return out
}

// Elements returns the list that queries see.
func (b ByteArray) Elements() []any {
	out := make([]any, len(b))
	for i, item := range b {
		out[i] = int64(int8(item))
	}
	return out
}

// String returns the list that queries see.
func (b ByteArray) String() string {
	return strings.ReplaceAll(fmt.Sprint(b.Elements()), " ", ", ")
}

// MarshalJSON writes the list that queries see.
func (b ByteArray) MarshalJSON() ([]byte, error) { return json.Marshal(b.Elements()) }

// Expand returns the list of a Float32List or a ByteArray, and any other value
// as it is.
func Expand(value any) any {
	switch value := value.(type) {
	case Float32List:
		return value.Elements()
	case ByteArray:
		return value.Elements()
	}
	return value
}

// Vector keeps a vector property's declared coordinate type alongside its
// coordinates. Unlike a Cypher list, the value remains distinguishable after
// storage and can therefore participate in VECTOR type predicates.
type Vector struct {
	coordinateType string
	coordinates    []any
}

// NewVector constructs an immutable typed vector. The caller's coordinate
// slice is copied so graph snapshots cannot be mutated through aliases.
func NewVector(coordinateType string, coordinates []any) Vector {
	return Vector{coordinateType: strings.ToUpper(strings.TrimSpace(coordinateType)), coordinates: append([]any(nil), coordinates...)}
}

func (v Vector) CoordinateType() string { return v.coordinateType }

func (v Vector) Coordinates() []any { return append([]any(nil), v.coordinates...) }

// UnstorableError is the error for a value that no property can have.
type UnstorableError struct {
	// Value is the wrong value, or the list if it has nulls or lists.
	Value  any
	Reason UnstorableReason
}

type UnstorableReason int

const (
	UnsupportedType UnstorableReason = iota
	MixedList
	NullInList
	NestedList
)

func (e *UnstorableError) Error() string {
	switch e.Reason {
	case MixedList:
		return fmt.Sprintf("graph: a list with a value of type %T can only have values of that type", e.Value)
	case NullInList:
		return "graph: a list with null values cannot be stored"
	case NestedList:
		return "graph: a list of lists cannot be stored"
	}
	return fmt.Sprintf("graph: a value of type %T cannot be stored", e.Value)
}

// ValidateValue reports whether v is a storable graph property value. Lists
// stored as properties must be flat, non-null, and homogeneous; integer and
// floating-point elements share Neo4j's numeric-list representation, and
// vectors of any type and size go together. Anything else — including nested lists, maps, or other struct
// types — is rejected so storage remains compatible and decodable.
func ValidateValue(v any) error {
	switch value := v.(type) {
	case nil:
		return nil
	case bool, int64, float64, string, Temporal, UUID:
		return nil
	case []any:
		return validateStorablePropertyList(value)
	case Float32List, ByteArray:
		return nil
	case Vector:
		if err := validateVector(value); err != nil {
			return err
		}
		return nil
	default:
		return &UnstorableError{v, UnsupportedType}
	}
}

func validateStorablePropertyList(values []any) error {
	listType := ""
	for _, value := range values {
		if value == nil {
			return &UnstorableError{values, NullInList}
		}
		if _, nested := Expand(value).([]any); nested {
			return &UnstorableError{values, NestedList}
		}
		if vector, ok := value.(Vector); ok {
			if err := validateVector(vector); err != nil {
				return err
			}
		}
		elementType, numeric, ok := propertyListElementType(value)
		if !ok {
			if listType != "" {
				return &UnstorableError{value, MixedList}
			}
			return &UnstorableError{value, UnsupportedType}
		}
		if numeric {
			elementType = "NUMBER"
		}
		if listType == "" {
			listType = elementType
			continue
		}
		if elementType != listType {
			return &UnstorableError{value, MixedList}
		}
	}
	return nil
}

func propertyListElementType(value any) (elementType string, numeric, ok bool) {
	switch value.(type) {
	case bool:
		return "BOOLEAN", false, true
	case int64:
		return "NUMBER", true, true
	case float64:
		return "NUMBER", true, true
	case string:
		return "STRING", false, true
	case Temporal:
		return fmt.Sprintf("TEMPORAL:%T", value), false, true
	case UUID:
		return fmt.Sprintf("UUID:%T", value), false, true
	case Vector:
		return "VECTOR", false, true
	default:
		return "", false, false
	}
}

func normalizeStoredPropertyValue(value any) any {
	values, ok := value.([]any)
	if !ok {
		return value
	}
	normalized := make([]any, len(values))
	copy(normalized, values)
	containsFloat := false
	for _, item := range normalized {
		if _, ok := item.(float64); ok {
			containsFloat = true
			break
		}
	}
	if containsFloat {
		for index, item := range normalized {
			if integer, ok := item.(int64); ok {
				normalized[index] = float64(integer)
			}
		}
	}
	return normalized
}

func validateVector(vector Vector) error {
	if len(vector.coordinates) == 0 || len(vector.coordinates) > 4096 {
		return fmt.Errorf("vector dimension must be between 1 and 4096")
	}
	integerBits := map[string]int{"INTEGER8": 8, "INTEGER16": 16, "INTEGER32": 32, "INTEGER64": 64}
	for index, coordinate := range vector.coordinates {
		switch vector.coordinateType {
		case "FLOAT32":
			number, ok := coordinate.(float64)
			if value, isFloat32 := coordinate.(float32); isFloat32 {
				number, ok = float64(value), true
			}
			if !ok || math.IsNaN(number) || math.IsInf(number, 0) || math.Abs(number) > math.MaxFloat32 {
				return fmt.Errorf("coordinate %d is not a finite %s value", index, vector.coordinateType)
			}
		case "FLOAT64":
			number, ok := coordinate.(float64)
			if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
				return fmt.Errorf("coordinate %d is not a finite %s value", index, vector.coordinateType)
			}
		case "INTEGER8", "INTEGER16", "INTEGER32", "INTEGER64":
			number, ok := coordinate.(int64)
			if !ok {
				return fmt.Errorf("coordinate %d is not an integer", index)
			}
			if bits := integerBits[vector.coordinateType]; bits < 64 {
				limit := int64(1) << (bits - 1)
				if number < -limit || number >= limit {
					return fmt.Errorf("coordinate %d is outside %s range", index, vector.coordinateType)
				}
			}
		default:
			return fmt.Errorf("unsupported vector coordinate type %q", vector.coordinateType)
		}
	}
	return nil
}

// ValidateValueMap validates every key/value pair in a property map: keys must be non-empty and values storable. It is the
// entry point used by node/relationship setters before any mutation is applied.
func ValidateValueMap(p map[string]any) error {
	if p == nil {
		return nil
	}
	for k, v := range p {
		if k == "" {
			return fmt.Errorf("property key must be non-empty")
		}
		if err := ValidateValue(v); err != nil {
			return fmt.Errorf("key %q: %w", k, err)
		}
	}
	return nil
}
