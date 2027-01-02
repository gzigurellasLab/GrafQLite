package db

import (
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

// written has the elements of a graph that a write can have changed. The other
// elements met all constraints before the write, and still do.
type written struct {
	graph *graph.Graph
	nodes []*graph.Node
	rels  []*graph.Relationship
	// partly is set if there are other elements in the graph.
	partly bool
	// indexes counts the reads to find equal values. It is nil if nobody is
	// interested.
	indexes *graph.IndexCatalog
	// unfinished is set if the transaction can still add what is missing.
	unfinished bool
}

func everythingIn(g *graph.Graph) written {
	return written{graph: g, nodes: g.Nodes(), rels: g.Rels()}
}

func writtenBetween(before, after *graph.Graph) written {
	nodes, rels, _, known := graph.ChangedElements(before, after)
	if !known {
		return everythingIn(after)
	}
	w := written{graph: after, partly: true, indexes: after.IndexCatalog()}
	for _, id := range nodes {
		if node := after.Node(id); node != nil {
			w.nodes = append(w.nodes, node)
		}
	}
	for _, id := range rels {
		if relationship := after.Rel(id); relationship != nil {
			w.rels = append(w.rels, relationship)
		}
	}
	return w
}

// validateWrite returns the error of a write that breaks a constraint or the
// graph type, or leaves relationships without a node.
func validateWrite(before, after *graph.Graph, constraints []uniqueConstraint, graphType graphTypeCatalog) error {
	if id, found := after.NodeWithRelationships(); found {
		return commandErrorf(constraintViolated, "Cannot delete node<%d>, because it still has relationships. "+
			"To delete this node, you must first delete its relationships.", id).with(gqlstatus.New("G1001"))
	}
	if len(constraints) == 0 && graphType.empty() {
		return nil
	}
	w := writtenBetween(before, after)
	if err := validateConstraints(w, constraints); err != nil {
		return err
	}
	return validateGraphType(w, graphType)
}

// validateConstraints returns the error of a write that breaks a constraint.
func validateConstraints(w written, constraints []uniqueConstraint) error {
	for _, constraint := range constraints {
		// NaN is not equal to itself, so that a write can repeat it.
		if found := constraint.violation(w, false); found != nil {
			message, status := found.report(false)
			return commandErrorf(constraintViolated, "%s", message).with(status)
		}
	}
	return nil
}

// repeatedValue returns the error of a query of a transaction that repeats a
// unique value. The commit finds what else breaks a constraint, because a later
// query can still add a property.
func (d *DB) repeatedValue(before, after *graph.Graph) error {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	if len(d.constraints) == 0 {
		return nil
	}
	w := writtenBetween(before, after)
	w.indexes, w.unfinished = nil, true
	return validateConstraints(w, d.constraints)
}

// validateNewConstraint returns the error of creating a constraint that the
// graph breaks already.
func validateNewConstraint(g *graph.Graph, constraint uniqueConstraint, version string) error {
	found := constraint.violation(everythingIn(g), true)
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

// elements returns the written elements that the constraint applies to, in the
// order of their IDs.
func (c uniqueConstraint) elements(w written) []constrained {
	var elements []constrained
	if c.onRelationships() {
		for _, relationship := range w.rels {
			if relationship.Type == c.Label {
				elements = append(elements, constrained{relationship.ID, relationship.Props})
			}
		}
		return elements
	}
	for _, node := range w.nodes {
		if slices.Contains(node.Labels, c.Label) {
			elements = append(elements, constrained{node.ID, node.Props})
		}
	}
	return elements
}

// duplicates finds elements with equal values.
type duplicates struct {
	written       written
	relationships bool
	token         string // the label or the type
	properties    []string
	equalNaN      bool
	seen          map[string]constrained
}

// of returns another element with the values of this one. In a graph that is
// not written as a whole, the property index finds it.
func (d *duplicates) of(element constrained) (constrained, bool) {
	key, comparable := uniqueKey(element.properties, d.properties, d.equalNaN)
	if !comparable {
		return constrained{}, false
	}
	if !d.written.partly {
		other, exists := d.seen[key]
		if d.seen == nil {
			d.seen = map[string]constrained{}
		}
		d.seen[key] = element
		return other, exists
	}
	g := d.written.graph
	for _, id := range g.IDsWithProperties(d.relationships, d.token, d.properties, element.properties) {
		if id == element.id {
			continue
		}
		other := constrained{id: id}
		if d.relationships {
			other.properties = g.Rel(id).Props
		} else {
			other.properties = g.Node(id).Props
		}
		if otherKey, _ := uniqueKey(other.properties, d.properties, d.equalNaN); otherKey == key {
			return other, true
		}
	}
	return constrained{}, false
}

func (c uniqueConstraint) violation(w written, equalNaN bool) *violation {
	kind, properties := c.commandKind(), constraintProperties(c)
	required := kind == "KEY" || kind == "NOT NULL" || c.Required
	equal := duplicates{written: w, relationships: c.onRelationships(), token: c.Label, properties: properties, equalNaN: equalNaN}
	for _, element := range c.elements(w) {
		incomplete := slices.ContainsFunc(properties, func(name string) bool { return element.properties[name] == nil })
		if incomplete {
			if required && !w.unfinished {
				return &violation{constraint: c, element: element, missing: true}
			}
			continue
		}
		switch kind {
		case "TYPED":
			if !w.unfinished && !propertyMatchesType(element.properties[properties[0]], c.ValueType) {
				return &violation{constraint: c, element: element}
			}
		case "UNIQUE", "KEY":
			w.indexes.CountReads(c.Name, 1)
			if other, exists := equal.of(element); exists {
				if element.id < other.id {
					element, other = other, element
				}
				return &violation{constraint: c, element: element, equal: other}
			}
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
		property, valueType := quoteConstraintProperty(properties[0]), graphTypeNeo4jTypeName(c.ValueType)
		return fmt.Sprintf("%s required the property %s to be of type `%s`, but was of type `%s`.",
				element, property, valueType, graphTypeRuntimeTypeName(v.element.properties[properties[0]])),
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
		buf = graph.AppendComparable(buf, value)
	}
	return string(buf), true
}
