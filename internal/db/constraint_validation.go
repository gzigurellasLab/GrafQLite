package db

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const (
	constraintViolated       = "Neo.ClientError.Schema.ConstraintValidationFailed"
	constraintCreationFailed = "Neo.DatabaseError.Schema.ConstraintCreationFailed"
)

// constrained is a node or a relationship that a constraint applies to.
type constrained struct {
	id         uint64
	properties graph.Properties
}

// violation tells which element breaks a constraint. The kind of the problem
// is that of the constraint, but missing is set when a property is not there,
// which also breaks a key.
type violation struct {
	constraint uniqueConstraint
	element    constrained
	equal      constrained // the other element with the same values
	missing    bool
}

// validateConstraints returns the error of a write that breaks a constraint.
func validateConstraints(g *graph.Graph, constraints []uniqueConstraint) error {
	for _, constraint := range constraints {
		// NaN is not equal to itself, so that a write can repeat it.
		if found := constraint.violation(constraint.elements(g), false); found != nil {
			message, status := found.report(false)
			return commandErrorf(constraintViolated, "%s", message).with(status)
		}
	}
	return nil
}

// validateNewConstraint returns the error of creating a constraint that the
// graph breaks already.
func validateNewConstraint(g *graph.Graph, constraint uniqueConstraint, version string) error {
	elements := constraint.elements(g)
	slices.SortFunc(elements, func(a, b constrained) int { return cmp.Compare(a.id, b.id) })
	found := constraint.violation(elements, true)
	if found == nil {
		return nil
	}
	message, cause := found.report(true)
	head := fmt.Sprintf("name='%s', ", constraint.Name)
	if constraint.commandKind() == "NOT NULL" {
		head = ""
	}
	status := gqlstatus.New("50N11", constraintCreationDisplayName(constraint))
	status.Cause = cause
	return commandErrorf(constraintCreationFailed, "Unable to create %s:\n%s. Note that only the first found violation is shown.",
		constraint.describe(head, "", version), strings.TrimSuffix(message, ".")).with(status)
}

func (c uniqueConstraint) onRelationships() bool {
	return normalizedConstraintEntity(c.EntityType) == "RELATIONSHIP" || strings.HasPrefix(c.Kind, "RELATIONSHIP_")
}

// elements returns what the constraint applies to, in no particular order.
func (c uniqueConstraint) elements(g *graph.Graph) []constrained {
	var elements []constrained
	if c.onRelationships() {
		for _, relationship := range g.Rels() {
			if !relationship.Deleted && relationship.Type == c.Label {
				elements = append(elements, constrained{relationship.ID, relationship.Props})
			}
		}
		return elements
	}
	for _, node := range g.Nodes() {
		if !node.Deleted && slices.Contains(node.Labels, c.Label) {
			elements = append(elements, constrained{node.ID, node.Props})
		}
	}
	return elements
}

func (c uniqueConstraint) violation(elements []constrained, equalNaN bool) *violation {
	kind, properties := c.commandKind(), constraintProperties(c)
	required := kind == "KEY" || kind == "NOT NULL" || c.Required
	seen := make(map[string]constrained)
	for _, element := range elements {
		incomplete := slices.ContainsFunc(properties, func(name string) bool { return element.properties[name] == nil })
		if incomplete {
			if required {
				return &violation{constraint: c, element: element, missing: true}
			}
			continue
		}
		switch kind {
		case "TYPED":
			if !propertyMatchesType(element.properties[c.Property], c.ValueType) {
				return &violation{constraint: c, element: element}
			}
		case "UNIQUE", "KEY":
			key, comparable := uniqueKey(element.properties, properties, equalNaN)
			if !comparable {
				continue
			}
			if other, exists := seen[key]; exists {
				if element.id < other.id {
					element, other = other, element
				}
				return &violation{constraint: c, element: element, equal: other}
			}
			seen[key] = element
		}
	}
	return nil
}

// report describes the violation. For an existing graph, it names both of the
// elements with equal values.
func (v *violation) report(existing bool) (message string, status *gqlstatus.Status) {
	c, properties := v.constraint, constraintProperties(v.constraint)
	entity, selector := "Node", "label"
	if c.onRelationships() {
		entity, selector = "Relationship", "type"
	}
	name := quoteConstraintProperty(c.Label)
	element := fmt.Sprintf("%s(%d) with %s %s", entity, v.element.id, selector, name)
	formal := fmt.Sprintf("%s (%d) with %s '%s' must have the ", strings.ToUpper(entity), v.element.id, selector, c.Label)
	switch {
	case v.missing:
		required := "property " + quoteConstraintProperties(properties)
		if len(properties) > 1 {
			required = "properties (" + quoteConstraintProperties(properties) + ")"
		}
		return element + " must have the " + required,
			gqlstatus.New("22N77", formal+"following properties: "+quoteConstraintProperties(properties)+".")
	case c.commandKind() == "TYPED":
		property, valueType := quoteConstraintProperty(c.Property), graphTypeNeo4jTypeName(c.ValueType)
		return fmt.Sprintf("%s required the property %s to be of type `%s`, but was of type `%s`.",
				element, property, valueType, graphTypeRuntimeTypeName(v.element.properties[c.Property])),
			gqlstatus.New("22N78", formal+"property "+property+" with value type "+valueType+".")
	}
	values := formatConstraintProperties(v.element.properties, properties)
	message = fmt.Sprintf("%s(%d) already exists with %s %s and %s", entity, v.equal.id, selector, name, values)
	if existing {
		message = fmt.Sprintf("Both %s(%d) and %s(%d) have the %s %s and %s", entity, v.equal.id, entity, v.element.id, selector, name, values)
	}
	return message, gqlstatus.New("22N79", message).Because("22N80", message)
}

func quoteConstraintProperty(property string) string {
	return "`" + strings.ReplaceAll(property, "`", "``") + "`"
}

func quoteConstraintProperties(properties []string) string {
	quoted := make([]string, len(properties))
	for i, property := range properties {
		quoted[i] = quoteConstraintProperty(property)
	}
	return strings.Join(quoted, ", ")
}

func formatConstraintProperties(properties graph.Properties, names []string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = quoteConstraintProperty(name) + " = " + cypher.PropertyValueText(properties[name])
	}
	if len(parts) == 1 {
		return "property " + parts[0]
	}
	return "properties " + strings.Join(parts, ", ")
}

// uniqueKey returns a key that only equal property values have in common. The
// values are not comparable if one is missing, or NaN unless equalNaN is set.
func uniqueKey(properties graph.Properties, names []string, equalNaN bool) (key string, comparable bool) {
	var buf []byte
	for _, name := range names {
		value := properties[name]
		if number, float := value.(float64); value == nil || float && math.IsNaN(number) && !equalNaN {
			return "", false
		}
		buf = appendComparable(buf, value)
	}
	return string(buf), true
}

// appendComparable encodes a value like graph.AppendValue, but a float with the
// value of an integer becomes that integer. Neo4j tells -0.0 from 0.
func appendComparable(buf []byte, value any) []byte {
	switch value := value.(type) {
	case float64:
		negativeZero := value == 0 && math.Signbit(value)
		if value == math.Trunc(value) && value >= math.MinInt64 && value < math.MaxInt64 && !negativeZero {
			return graph.AppendValue(buf, int64(value))
		}
	case []any:
		// The type list keeps [1] apart from 1.
		buf = append(graph.AppendValue(buf, []any{}), binary.BigEndian.AppendUint32(nil, uint32(len(value)))...)
		for _, item := range value {
			buf = appendComparable(buf, item)
		}
		return buf
	}
	return graph.AppendValue(buf, value)
}
