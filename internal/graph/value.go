package graph

import "fmt"

// Temporal is implemented by temporal/point property values (dates, times, durations, points) so the codec can serialize
// them canonically and validation can accept them as first-class property values. The Cypher package's DateValue,
// DateTimeValue, TimeValue, DurationValue, PointValue, etc. all satisfy this via their TemporalString() method.
type Temporal interface {
	TemporalString() string
}

// Float32List preserves Neo4j's FloatArray vector-property representation.
// It is encoded as a numeric property list over Bolt while retaining its
// element width for schema introspection and persistence.
type Float32List []float32

// ValidateValue reports whether v is a storable graph property value. Allowed: nil, bool, int64, float64, string, a
// Temporal, and lists ([]any) of any of those (recursively). Anything else — including Go-native slices such as []byte,
// maps, or other struct types — is rejected so the on-disk format stays closed and decodable.
func ValidateValue(v any) error {
	switch v.(type) {
	case nil:
		return nil
	case bool, int64, float64, string, Temporal:
		return nil
	case []any:
		for i, el := range v.([]any) {
			if err := ValidateValue(el); err != nil {
				return fmt.Errorf("list element %d: %w", i, err)
			}
		}
		return nil
	case Float32List:
		return nil
	default:
		return fmt.Errorf("graph: unsupported property value type %T", v)
	}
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
