package cypher

import (
	"errors"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// ValueType is the type in x IS :: TYPE. It has at least one alternative.
type ValueType struct {
	alternatives []propertyType
}

func (t *ValueType) String() string { return typeText(t.alternatives) }

// parseValueType reads the type of a type predicate, after ::.
func (p *parser) parseValueType() (*ValueType, error) {
	first, outer := p.pos, p.inTypePredicate
	p.inTypePredicate = true
	defer func() { p.inTypePredicate = outer }()
	alternatives, err := p.parsePropertyType(afterValueType)
	var versioned *versionedError
	if errors.As(err, &versioned) {
		err = versioned.cypher5
		if p.cypherVersion == "25" {
			err = versioned.cypher25
		}
	}
	if err != nil {
		return nil, err
	}
	// Neo4j has no type VECTOR in Cypher 5.
	if slices.ContainsFunc(p.toks[first:p.pos], func(t token) bool { return strings.EqualFold(t.text, "vector") }) {
		p.requiresCypher25 = true
	}
	return &ValueType{alternatives}, nil
}

func (t *ValueType) matches(value any) bool { return matchesOneType(value, t.alternatives) }

// rejectsNull reports whether null does not have the type.
func (t *ValueType) rejectsNull() bool { return !t.matches(nil) }

func matchesOneType(value any, alternatives []propertyType) bool {
	return slices.ContainsFunc(alternatives, func(t propertyType) bool { return matchesType(value, t) })
}

func matchesType(value any, t propertyType) bool {
	if value == nil {
		return !t.notNull && t.name != "NOTHING"
	}
	valid := false
	switch t.name {
	case "ANY":
		return true
	case "LIST":
		items, isList := cypherPredicateListItems(value)
		return isList && !slices.ContainsFunc(items, func(item any) bool { return !matchesOneType(item, t.elements) })
	case "VECTOR":
		return matchesVectorType(value, t)
	case "PROPERTY VALUE":
		return matchesCypherPropertyValue(value)
	case "INTEGER":
		_, valid = cypherPredicateInteger(value)
	case "FLOAT":
		switch value.(type) {
		case float32, float64:
			valid = true
		}
	case "STRING":
		_, valid = value.(string)
	case "BOOLEAN":
		_, valid = value.(bool)
	case "UUID":
		_, valid = value.(UUIDValue)
	case "MAP":
		_, valid = value.(map[string]any)
	case "NODE":
		_, valid = value.(*graph.Node)
	case "RELATIONSHIP":
		_, valid = value.(*graph.Relationship)
	case "PATH":
		_, valid = value.(PathValue)
	case "DATE":
		_, valid = value.(DateValue)
	case "LOCAL DATETIME":
		_, valid = value.(LocalDateTimeValue)
	case "ZONED DATETIME":
		_, valid = value.(DateTimeValue)
	case "LOCAL TIME":
		_, valid = value.(LocalTimeValue)
	case "ZONED TIME":
		_, valid = value.(TimeValue)
	case "DURATION":
		_, valid = value.(DurationValue)
	case "POINT":
		_, valid = value.(PointValue)
	}
	return valid
}
