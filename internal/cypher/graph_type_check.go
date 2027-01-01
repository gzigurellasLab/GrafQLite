package cypher

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// graphTypePhase is a step of the analysis of a graph type. Neo4j reports the
// first mistake of the first step that finds one.
type graphTypePhase int

const (
	endpointPhase graphTypePhase = iota
	constraintPatternPhase
	conflictPhase
	elementPhase
	unsupportedPhase
	constraintTypePhase
	constraintVariablePhase
	optionPhase
	repeatedKeyPhase
	tokenPhase
	bindingPhase
	namePhase
	graphTypePhases
)

type graphTypeProblems [graphTypePhases]error

func (p *graphTypeProblems) report(phase graphTypePhase, err error) {
	if p[phase] == nil {
		p[phase] = err
	}
}

// check finds what the syntax allows but not the graph type. It also replaces
// the variables of element types by their names.
func (p *graphTypeParser) check() error {
	var problems graphTypeProblems
	p.resolve(&problems)
	p.checkConstraints(&problems)
	p.checkElements(&problems)
	p.checkNames(&problems)
	for _, problem := range problems {
		if problem != nil {
			return problem
		}
	}
	return nil
}

func graphTypeNotFound(at sourceOffset, relationship bool, reference, end string) error {
	entity := "node"
	if relationship {
		entity = "relationship"
	}
	return errorAt(at, "22NC5", []any{entity, reference}, "graph type element referenced by '"+reference+"' not found"+end)
}

// String writes the reference as in a graph type.
func (r GraphTypeReference) String() string {
	name := "`" + strings.ReplaceAll(r.Name, "`", "``") + "`"
	if r.Relationship {
		return "()-[:" + name + " =>]->()"
	}
	return "(:" + name + " =>)"
}

// NotFound is the error for an element type that the graph type does not have.
func (c *GraphTypeCommand) NotFound(r GraphTypeReference) error {
	err := graphTypeNotFound(r.at, r.Relationship, r.String(), "")
	placeIn(err, c.text)
	return syntaxError(err)
}

// element returns the element type of the command for which the condition holds.
func (p *graphTypeParser) element(relationship bool, condition func(*GraphElementType) bool) *GraphElementType {
	for _, e := range p.elements {
		if e.Relationship == relationship && condition(e) {
			return e
		}
	}
	return nil
}

func (p *graphTypeParser) elementNamed(relationship bool, name string) *GraphElementType {
	return p.element(relationship, func(e *GraphElementType) bool { return e.Name == name })
}

// nameOf returns the name that a pattern refers to.
func (p *graphTypeParser) nameOf(pattern graphTypePattern, relationship bool) (string, error) {
	variable, name := pattern.variable.text, pattern.name.text
	if name == "" && variable == "" {
		return "", nil
	}
	if name == "" {
		e := p.element(relationship, func(e *GraphElementType) bool { return e.pattern.variable.text == variable })
		if e == nil {
			return "", graphTypeNotFound(pattern.at, relationship, variable, "")
		}
		return e.Name, nil
	}
	if pattern.identifying && pattern.implied == nil && p.elementNamed(relationship, name) == nil {
		reference := GraphTypeReference{relationship, name, pattern.at}
		if p.c.Action == "SET" {
			return "", graphTypeNotFound(pattern.at, relationship, reference.String(), "")
		}
		p.c.References = append(p.c.References, reference)
	}
	return name, nil
}

func (p *graphTypeParser) resolve(problems *graphTypeProblems) {
	for _, e := range p.elements {
		e.Name, e.at = e.pattern.name.text, e.pattern.at
		for _, label := range e.pattern.implied {
			if !slices.Contains(e.Implied, label.text) {
				e.Implied = append(e.Implied, label.text)
			}
		}
	}
	for _, e := range p.elements {
		if !e.Relationship {
			continue
		}
		for _, end := range []struct {
			pattern graphTypePattern
			labels  *[]string
		}{{e.source, &e.Source}, {e.target, &e.Target}} {
			name, err := p.nameOf(end.pattern, false)
			problems.report(endpointPhase, err)
			if name != "" {
				*end.labels = []string{name}
			}
			for _, label := range end.pattern.implied {
				if !slices.Contains(*end.labels, label.text) {
					*end.labels = append(*end.labels, label.text)
				}
			}
		}
	}
	for _, c := range p.constraints {
		var err error
		c.Element, err = p.nameOf(c.pattern, c.Relationship)
		problems.report(constraintPatternPhase, err)
	}
}

func (p *graphTypeParser) checkElements(problems *graphTypeProblems) {
	for _, e := range p.elements {
		if p.c.Action != "DROP" && len(e.Implied)+len(e.Source)+len(e.Target)+len(e.Properties) == 0 {
			code, entity := "22NC2", "node"
			if e.Relationship {
				code, entity = "22NC3", "relationship"
			}
			problems.report(elementPhase, errorAt(e.at, code, []any{e.Name}, entity+" element type `"+e.Name+"` is empty"))
		}
		for _, property := range e.Properties {
			problems.report(elementPhase, property.wrongType)
		}
	}
}

// independent reports whether the constraint is not about keys or unique
// values, which an element type can have too.
func (c *GraphTypeConstraint) independent() bool { return c.Kind == "TYPED" || c.Kind == "NOT NULL" }

func (c *GraphTypeConstraint) sameProperties(other *GraphTypeConstraint) bool {
	return c.Relationship == other.Relationship && c.Element == other.Element && slices.Equal(c.Properties, other.Properties)
}

func (c *GraphTypeConstraint) same(other *GraphTypeConstraint) bool {
	return c.Kind == other.Kind && c.PropertyType == other.PropertyType && c.sameProperties(other)
}

// String describes the constraint as the messages of Neo4j do.
func (c *GraphTypeConstraint) String() string {
	name, entity, schema, propertyType := "", "NODE", "(:%s {%s})", ""
	if c.Name != "" {
		name = "name='" + c.Name + "', "
	}
	if c.Relationship {
		entity, schema = "RELATIONSHIP", "()-[:%s {%s}]-()"
	}
	if c.PropertyType != "" {
		propertyType = ", propertyType=" + c.PropertyType
	}
	kind := map[string]string{"KEY": "KEY", "UNIQUE": "PROPERTY UNIQUENESS", "NOT NULL": "PROPERTY EXISTENCE", "TYPED": "PROPERTY TYPE"}[c.Kind]
	return fmt.Sprintf("Constraint( %stype='%s %s', schema="+schema+"%s )",
		name, entity, kind, c.Element, strings.Join(c.Properties, ", "), propertyType)
}

func (p *graphTypeParser) checkConstraints(problems *graphTypeProblems) {
	places := [][]*GraphTypeConstraint{p.constraints}
	var first *GraphTypeConstraint // for ALTER and DROP
	for _, e := range p.elements {
		for _, c := range slices.Concat(e.required, e.inline) {
			c.Element, c.pattern.variable = e.Name, e.pattern.variable
			if first == nil {
				first = c
			}
		}
		places = append(places, e.inline, e.required)
	}
	if first == nil && len(p.constraints) > 0 {
		first = p.constraints[0]
	}
	if first != nil && (p.c.Action == "ALTER" || p.c.Action == "DROP") {
		problems.report(unsupportedPhase, errorAt(first.at, "22NCF", []any{p.c.Action},
			"Constraint definitions are not supported in the ALTER CURRENT GRAPH TYPE "+p.c.Action+" operation."))
	}
	var before []*GraphTypeConstraint
	for _, constraints := range places {
		for i, c := range constraints {
			for _, key := range c.keys {
				c.Properties = append(c.Properties, key.text)
			}
			p.checkConstraint(c, problems)
			same := func(earlier *GraphTypeConstraint) bool { return earlier.same(c) && earlier.Name == c.Name }
			if slices.ContainsFunc(constraints[:i], same) {
				continue // written twice in the same place
			}
			p.checkConflicts(c, slices.Concat(before, constraints[:i]), problems)
			p.c.Constraints = append(p.c.Constraints, *c)
		}
		before = append(before, constraints...)
	}
}

func (p *graphTypeParser) checkConflicts(c *GraphTypeConstraint, earlier []*GraphTypeConstraint, problems *graphTypeProblems) {
	description := c.String()
	for _, other := range earlier {
		switch {
		case other.same(c):
			problems.report(conflictPhase, errorAt(c.at, "22N65", []any{description}, "An equivalent constraint already exists, '"+description+"'"))
		case other.sameProperties(c) && (!other.independent() && !c.independent() || other.Kind == "TYPED" && c.Kind == "TYPED"):
			problems.report(conflictPhase, errorAt(c.at, "22N66", []any{description}, "Conflicting constraint already exists: '"+description+"'"))
		case other.Name == c.Name && c.Name != "":
			problems.report(namePhase, errorAt(p.brace, "22N67", []any{c.Name}, "There already exists a constraint called `"+c.Name+"`."))
		}
	}
}

func (p *graphTypeParser) checkConstraint(c *GraphTypeConstraint, problems *graphTypeProblems) {
	problems.report(constraintTypePhase, c.wrongType)
	problems.report(optionPhase, c.wrongOption)
	for _, variable := range c.variables {
		if variable.text != c.pattern.variable.text {
			problems.report(constraintVariablePhase, graphTypeNotFound(variable.at, c.Relationship, variable.text, "."))
		}
	}
	for i, key := range c.keys {
		if slices.ContainsFunc(c.keys[:i], func(earlier graphTypeName) bool { return earlier.text == key.text }) {
			problems.report(repeatedKeyPhase, errorAt(key.at, "22N75", []any{c.String(), key.text}, "duplicate property key `"+key.text+"`"))
		}
	}
	if c.independent() && p.elementNamed(c.Relationship, c.Element) != nil {
		code, what := "22NC6", "label"
		if c.Relationship {
			code, what = "22NC7", "relationship type"
		}
		problems.report(bindingPhase, errorAt(c.pattern.at, code, []any{c.String(), c.Element},
			"Independent constraints cannot be defined on "+what+" `"+c.Element+"`"))
	}
}

// equal reports whether two element types are the same but for their order.
func (e *GraphElementType) equal(other *GraphElementType) bool {
	set := func(e *GraphElementType) map[any]bool {
		members := map[any]bool{}
		for _, label := range e.Implied {
			members[label] = true
		}
		for _, property := range e.Properties {
			members[[3]any{property.Name, property.Type, property.Required}] = true
		}
		return members
	}
	return e.Relationship == other.Relationship && e.Name == other.Name && e.pattern.variable.text == other.pattern.variable.text &&
		slices.Equal(e.Source, other.Source) && slices.Equal(e.Target, other.Target) && reflect.DeepEqual(set(e), set(other))
}

// checkNames looks for names with two meanings.
func (p *graphTypeParser) checkNames(problems *graphTypeProblems) {
	used := map[string]bool{}
	use := func(name graphTypeName) {
		if name.text != "" && used[name.text] {
			problems.report(tokenPhase, errorAt(name.at, "22NC8", []any{name.text}, "graph type contains duplicated tokens '"+name.text+"'"))
		}
		used[name.text] = true
	}
	for i, e := range p.elements {
		if slices.ContainsFunc(p.elements[:i], e.equal) {
			continue
		}
		use(e.pattern.variable)
		use(e.pattern.name)
		var both []string
		var at sourceOffset
		for _, label := range e.pattern.implied {
			name := "`" + label.text + "`"
			if p.elementNamed(false, label.text) == nil || slices.Contains(both, name) {
				continue
			}
			if both == nil {
				at = label.at
			}
			both = append(both, name)
		}
		if both != nil {
			labels := strings.Join(both, ", ")
			problems.report(tokenPhase, errorAt(at, "22NC4", []any{labels}, "The label(s) "+labels+" are defined as both identifying and implied."))
		}
	}
}

// finish gives the command its element types, each of them once.
func (p *graphTypeParser) finish() {
	for i, e := range p.elements {
		switch {
		case slices.ContainsFunc(p.elements[:i], e.equal):
		case e.Relationship:
			p.c.Relationships = append(p.c.Relationships, *e)
		default:
			p.c.Nodes = append(p.c.Nodes, *e)
		}
	}
}
