package db

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

const syntaxErrorCode = "Neo.ClientError.Statement.SyntaxError"

// graphTypeError is the error for a command that does not go with the current
// graph type. Without a message of its own it has that of the status.
func graphTypeError(message, code string, args ...any) error {
	status := gqlstatus.New("42001").Because(code, args...)
	if message == "" {
		message = status.Cause.Message
	}
	return commandErrorf(syntaxErrorCode, "%s", message).with(status)
}

// queryGraphTypeStatement runs the commands for the graph type, and reports
// whether the query is one.
func (d *DB) queryGraphTypeStatement(query string, params cypher.Params) (result *cypher.Result, handled bool, err error) {
	prefix, text, err := cypher.SplitPrefix(query)
	if err != nil {
		return nil, false, nil // the parser of queries has this error
	}
	command, err := cypher.ParseGraphTypeCommand(text)
	show, tail := []string(nil), ""
	if command == nil && err == nil {
		withoutComments, commentError := cypher.StripComments(text)
		withoutComments = strings.TrimSuffix(strings.TrimSpace(withoutComments), ";")
		if show = showCurrentGraphTypeRE.FindStringSubmatch(withoutComments); show == nil {
			return nil, false, nil
		}
		tail, err = strings.TrimSpace(show[2]), commentError
	}
	version, _ := params[cypher.CypherVersionParam].(string)
	if prefix.Version != "" {
		version = prefix.Version
		params = maps.Clone(params)
		params[cypher.CypherVersionParam] = version
	}
	if version = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(version)), "CYPHER "); version != "" && version != "25" {
		return nil, true, errors.New("cypher: graph type commands are only available in Cypher 25")
	}
	if err != nil {
		return nil, true, err
	}
	if show != nil {
		planMode := ""
		switch {
		case prefix.Explain:
			planMode = "EXPLAIN"
		case prefix.Profile:
			planMode = "PROFILE"
		}
		result, err = d.showCurrentGraphType(show[1] != "", tail, planMode, params)
		return result, true, err
	}
	result = &cypher.Result{}
	if prefix.Explain {
		result.Plan, err = graphTypePlan(command, params)
		return result, true, err
	}
	started := time.Now()
	if err := d.alterGraphType(command, params); err != nil {
		return nil, true, err
	}
	if prefix.Profile {
		// There is no count of the records that the command read.
		result.Profile, err = graphTypePlan(command, params)
		result.Profile["rows"], result.Profile["time"] = int64(0), time.Since(started).Microseconds()
	}
	return result, true, err
}

func graphTypePlan(command *cypher.GraphTypeCommand, params cypher.Params) (map[string]any, error) {
	described, err := graphTypeOf(command, params)
	if err != nil {
		return nil, err
	}
	details := canonicalGraphTypeSpecification(described, nil)
	if len(command.DroppedConstraints) > 0 {
		lines := graphTypeElementLines(described)
		for _, name := range command.DroppedConstraints {
			lines = append(lines, "CONSTRAINT "+quoteGraphTypeIdentifier(name))
		}
		details = graphTypeText(lines)
	}
	return map[string]any{
		"operatorType": "AlterCurrentGraphType" + command.Action[:1] + strings.ToLower(command.Action[1:]),
		"args":         map[string]any{"Details": details, "planner": "ADMINISTRATION", "runtime": "SCHEMA"},
		"identifiers":  []any{},
		"children":     []any{},
	}, nil
}

// graphTypeOf returns the element types and the constraints of the command.
func graphTypeOf(command *cypher.GraphTypeCommand, params cypher.Params) (graphTypeCatalog, error) {
	var catalog graphTypeCatalog
	for _, e := range command.Nodes {
		catalog.Nodes = append(catalog.Nodes, graphTypeElement{Name: e.Name, ImpliedLabels: e.Implied, Properties: graphTypePropertiesOf(e)})
	}
	for _, e := range command.Relationships {
		catalog.Relationships = append(catalog.Relationships, graphTypeElement{
			Name: e.Name, SourceLabels: e.Source, TargetLabels: e.Target, Properties: graphTypePropertiesOf(e),
		})
	}
	for _, c := range command.Constraints {
		constraint := graphTypeConstraint{
			Name: c.Name, EntityType: "NODE", Element: c.Element, Properties: c.Properties,
			Key: c.Kind == "KEY", Unique: c.Kind == "UNIQUE", Required: c.Kind == "NOT NULL",
		}
		if c.Relationship {
			constraint.EntityType = "RELATIONSHIP"
		}
		if c.PropertyType != "" {
			constraint.Type, constraint.Required = c.PropertyType, graphTypeTypeIsNonNull(c.PropertyType)
		}
		// The provider is an extension of GrafQLite.
		if _, _, err := indexConfig(c.Command(), "5", params); err != nil {
			return graphTypeCatalog{}, err
		}
		options, err := c.Options(params)
		if err != nil {
			return graphTypeCatalog{}, err
		}
		constraint.Options = options
		catalog.Constraints = append(catalog.Constraints, constraint)
	}
	return normalizeGraphType(catalog), nil
}

func graphTypePropertiesOf(e cypher.GraphElementType) (properties []graphTypeProperty) {
	for _, p := range e.Properties {
		properties = append(properties, graphTypeProperty{Name: p.Name, Type: p.Type, Required: p.Required})
	}
	return properties
}

// parseGraphTypeSpecification reads the text that SHOW CURRENT GRAPH TYPE has.
func parseGraphTypeSpecification(text string) (graphTypeCatalog, error) {
	_, catalog, err := readGraphTypeCommand("ALTER CURRENT GRAPH TYPE SET "+text, nil)
	return catalog, err
}

func (d *DB) alterGraphType(command *cypher.GraphTypeCommand, params cypher.Params) error {
	if err := d.ensureWritable(); err != nil {
		return err
	}
	requested, err := graphTypeOf(command, params)
	if err != nil {
		return err
	}
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next, constraints, err := d.changedGraphType(command, requested)
	if err != nil {
		return err
	}
	if err := validateGraphType(everythingIn(d.ds.Graph()), next); err != nil {
		return commandErrorf(constraintCreationFailed, "graph type schema creation failed: %v", err)
	}
	schema := d.schemaState()
	changed := schema
	changed.constraints, changed.graphType = constraints, next
	if err := saveSchemaChanges(d.schemaStore, schema, changed); err != nil {
		return err
	}
	d.graphType, d.constraints = next, constraints
	d.catalog.SetPropertyIndexes(propertyIndexesForCatalog(d.indexes, constraints))
	return nil
}

// changedGraphType returns the graph type and the other constraints after the
// command, which requests the elements. The caller holds constraintsMu.
func (d *DB) changedGraphType(command *cypher.GraphTypeCommand, requested graphTypeCatalog) (graphTypeCatalog, []uniqueConstraint, error) {
	next, constraints := cloneGraphType(d.graphType), slices.Clone(d.constraints)
	for _, reference := range command.References {
		if !next.has(reference) {
			return next, nil, command.NotFound(reference)
		}
	}
	var err error
	switch command.Action {
	case "SET": // also replaces the constraints that are not in the graph type
		if err := d.conflictWith(nil, requested.Constraints); err != nil {
			return next, nil, err
		}
		return requested, nil, nil
	case "ADD":
		err = d.addToGraphType(&next, requested)
	case "ALTER":
		err = alterElements(&next, command, requested)
	case "DROP":
		if err = dropElements(&next, command, requested); err == nil {
			constraints, err = dropGraphTypeConstraints(&next, constraints, command.DroppedConstraints)
		}
	}
	if err == nil && command.Action != "DROP" {
		err = checkGraphTypeNames(next, constraints, requested)
	}
	return next, constraints, err
}

func (c graphTypeCatalog) has(reference cypher.GraphTypeReference) bool {
	elements := c.Nodes
	if reference.Relationship {
		elements = c.Relationships
	}
	return hasGraphTypeElement(elements, reference.Name)
}

// conflictWith looks for what prevents the creation of the constraints next to
// the existing ones.
func (d *DB) conflictWith(existing []uniqueConstraint, wanted []graphTypeConstraint) error {
	for _, constraint := range wanted {
		if _, err := d.conflictAmong(existing, constraint.ordinary(), false, "25"); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) addToGraphType(next *graphTypeCatalog, added graphTypeCatalog) error {
	for _, element := range added.Nodes {
		if hasGraphTypeElement(next.Nodes, element.Name) {
			return graphTypeError("", "22NCA", element.Name)
		}
	}
	for _, element := range added.Relationships {
		if hasGraphTypeElement(next.Relationships, element.Name) {
			return graphTypeError("", "22NCB", element.Name)
		}
	}
	if err := d.conflictWith(d.allConstraints(), added.Constraints); err != nil {
		return err
	}
	next.Nodes = append(next.Nodes, added.Nodes...)
	next.Relationships = append(next.Relationships, added.Relationships...)
	next.Constraints = append(next.Constraints, added.Constraints...)
	return nil
}

// alterElements replaces the element types, but for keys and unique values.
func alterElements(next *graphTypeCatalog, command *cypher.GraphTypeCommand, altered graphTypeCatalog) error {
	replace := func(elements []graphTypeElement, types []cypher.GraphElementType, replacements []graphTypeElement) error {
		for i, replacement := range replacements {
			at := slices.IndexFunc(elements, func(e graphTypeElement) bool { return e.Name == replacement.Name })
			if at < 0 {
				return command.NotFound(types[i].GraphTypeReference)
			}
			elements[at] = replacement
		}
		return nil
	}
	return errors.Join(replace(next.Nodes, command.Nodes, altered.Nodes), replace(next.Relationships, command.Relationships, altered.Relationships))
}

// dropElements removes the element types. Their keys and unique values stay as
// constraints on the label or the relationship type.
func dropElements(next *graphTypeCatalog, command *cypher.GraphTypeCommand, dropped graphTypeCatalog) error {
	for i, element := range dropped.Nodes {
		at := slices.IndexFunc(next.Nodes, func(e graphTypeElement) bool { return e.Name == element.Name })
		if at < 0 {
			return command.NotFound(command.Nodes[i].GraphTypeReference)
		}
		if current := next.Nodes[at]; !element.onlyNamed() && !sameGraphTypeElementDefinition(current, element) {
			return graphTypeError("", "22NCC", canonicalNodeElement(current), element.Name, canonicalNodeElement(element))
		}
		next.Nodes = slices.Delete(next.Nodes, at, at+1)
	}
	for i, element := range dropped.Relationships {
		at := slices.IndexFunc(next.Relationships, func(e graphTypeElement) bool { return e.Name == element.Name })
		if at < 0 {
			return command.NotFound(command.Relationships[i].GraphTypeReference)
		}
		if current := next.Relationships[at]; !element.onlyNamed() && !sameGraphTypeElementDefinition(current, element) {
			return graphTypeError("", "22NCD", canonicalRelationshipElement(*next, current), element.Name, canonicalRelationshipElement(graphTypeCatalog{}, element))
		}
		next.Relationships = slices.Delete(next.Relationships, at, at+1)
	}
	for _, element := range dropped.Nodes {
		for _, relationship := range next.Relationships {
			if slices.Contains(relationship.SourceLabels, element.Name) || slices.Contains(relationship.TargetLabels, element.Name) {
				message := fmt.Sprintf("The node element type identified by the label `%s` is referenced in a relationship type and cannot be dropped.", element.Name)
				return graphTypeError(message, "22NCE", element.Name, cypher.GraphTypeReference{Relationship: true, Name: relationship.Name}.String())
			}
		}
	}
	return nil
}

// onlyNamed reports whether the element says nothing but its name.
func (e graphTypeElement) onlyNamed() bool {
	return len(e.ImpliedLabels)+len(e.SourceLabels)+len(e.TargetLabels)+len(e.Properties) == 0
}

func dropGraphTypeConstraints(next *graphTypeCatalog, constraints []uniqueConstraint, names []string) ([]uniqueConstraint, error) {
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		if dropped, err := next.dropConstraint(name); err != nil {
			return nil, err
		} else if dropped {
			continue
		}
		at := slices.IndexFunc(constraints, func(c uniqueConstraint) bool { return c.Name == name })
		if at < 0 {
			return nil, noSuchConstraint(name)
		}
		constraints = slices.Delete(constraints, at, at+1)
	}
	return constraints, nil
}

// dropConstraint removes the constraint with the name that SHOW CONSTRAINTS has,
// and reports whether there was one.
func (c *graphTypeCatalog) dropConstraint(name string) (bool, error) {
	for i, constraint := range c.Constraints {
		rows := graphTypeConstraintRows(graphTypeCatalog{Constraints: []graphTypeConstraint{constraint}})
		if len(rows) == 1 && rows[0].name == name {
			c.Constraints = slices.Delete(slices.Clone(c.Constraints), i, i+1)
			return true, nil
		}
	}
	if slices.ContainsFunc(graphTypeConstraintRows(*c), func(row graphTypeConstraintRow) bool { return row.name == name }) {
		status := gqlstatus.New("50N12", name).Because("22N68")
		return true, commandErrorf(constraintDropFailed, "Unable to drop constraint `%s`: %s", name, status.Cause.Message).with(status)
	}
	return false, nil
}

// dropNamedGraphTypeConstraint runs DROP CONSTRAINT for a constraint of the
// graph type.
func (d *DB) dropNamedGraphTypeConstraint(name string) (bool, error) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	next := d.graphType
	dropped, err := next.dropConstraint(name)
	if !dropped || err != nil {
		return dropped, err
	}
	if err := persistGraphTypeTo(d.schemaStore, next); err != nil {
		return true, err
	}
	d.graphType = next
	return true, nil
}

// checkGraphTypeNames looks for labels with two meanings. Only the requested
// elements can have brought them.
func checkGraphTypeNames(next graphTypeCatalog, constraints []uniqueConstraint, requested graphTypeCatalog) error {
	var both []string
	for _, element := range next.Nodes {
		for _, label := range element.ImpliedLabels {
			if hasGraphTypeElement(next.Nodes, label) && (hasGraphTypeElement(requested.Nodes, element.Name) || hasGraphTypeElement(requested.Nodes, label)) {
				both = append(both, quoteGraphTypeIdentifier(label))
			}
		}
	}
	if both != nil {
		slices.Sort(both)
		return graphTypeError("", "22NC4", strings.Join(slices.Compact(both), ", "))
	}
	if err := independentConstraintOnElement(requested, append(constraints, next.ordinaryConstraints()...)); err != nil {
		return err
	}
	return independentConstraintOnElement(next, requested.ordinaryConstraints())
}

// independentConstraintOnElement looks for a constraint on the existence or the
// type of a property that only the element type can have.
func independentConstraintOnElement(catalog graphTypeCatalog, constraints []uniqueConstraint) error {
	for _, constraint := range constraints {
		code, token, elements := "22NC6", "label", catalog.Nodes
		if normalizedConstraintEntity(constraint.EntityType) == "RELATIONSHIP" {
			code, token, elements = "22NC7", "relationship type", catalog.Relationships
		}
		if !constraint.ownsIndex() && hasGraphTypeElement(elements, constraint.Label) {
			message := fmt.Sprintf("Independent constraints cannot be defined on %s `%s`", token, constraint.Label)
			return graphTypeError(message, code, constraint.describe("", "", ""), constraint.Label)
		}
	}
	return nil
}

func (c graphTypeCatalog) ordinaryConstraints() (constraints []uniqueConstraint) {
	for _, constraint := range c.Constraints {
		constraints = append(constraints, constraint.ordinary())
	}
	return constraints
}

// ordinary returns the constraint as CREATE CONSTRAINT would store it.
func (c graphTypeConstraint) ordinary() uniqueConstraint {
	constraint := uniqueConstraint{Name: c.Name, EntityType: c.EntityType, Label: c.Element, Properties: c.Properties}
	kind := "TYPED"
	switch {
	case c.Key:
		kind = "KEY"
	case c.Unique:
		kind = "UNIQUE"
	case c.Type != "":
		constraint.ValueType, constraint.Required = c.Type, c.Required
	default:
		kind = "NOT NULL"
	}
	constraint.Kind = normalizedConstraintEntity(c.EntityType) + constraintKinds[kind]
	if constraint.Name == "" {
		constraint.Name = generatedConstraintName(constraint)
	}
	return constraint
}

// GraphTypeRequiresDropConstraint reports whether an ALTER CURRENT GRAPH TYPE
// removes or replaces a constraint, which needs the privilege DROP CONSTRAINT.
func (d *DB) GraphTypeRequiresDropConstraint(query string, params cypher.Params) (bool, error) {
	command, requested, err := readGraphTypeCommand(query, params)
	if err != nil {
		return false, err
	}
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	switch command.Action {
	case "DROP":
		return true, nil
	case "ADD":
		return false, nil
	}
	next, constraints, err := d.changedGraphType(command, requested)
	return len(constraints) < len(d.constraints) || graphTypeConstraintsRemoved(d.graphType, next), err
}

func readGraphTypeCommand(query string, params cypher.Params) (*cypher.GraphTypeCommand, graphTypeCatalog, error) {
	command, err := cypher.ParseGraphTypeCommand(query)
	if err != nil {
		return nil, graphTypeCatalog{}, err
	}
	if command == nil {
		return nil, graphTypeCatalog{}, errors.New("invalid ALTER CURRENT GRAPH TYPE statement")
	}
	requested, err := graphTypeOf(command, params)
	return command, requested, err
}

// graphTypeNames are the names that a graph type uses.
type graphTypeNames struct{ labels, relationshipTypes, properties []string }

func (c graphTypeCatalog) names() (names graphTypeNames) {
	for _, element := range c.Nodes {
		names.labels = append(append(names.labels, element.Name), element.ImpliedLabels...)
	}
	for _, element := range c.Relationships {
		names.relationshipTypes = append(names.relationshipTypes, element.Name)
		names.labels = append(append(names.labels, element.SourceLabels...), element.TargetLabels...)
	}
	for _, element := range slices.Concat(c.Nodes, c.Relationships) {
		for _, property := range element.Properties {
			names.properties = append(names.properties, property.Name)
		}
	}
	for _, constraint := range c.ordinaryConstraints() {
		names.add(constraint.EntityType, []string{constraint.Label}, constraintProperties(constraint))
	}
	return names
}

func (n *graphTypeNames) add(entity string, tokens, properties []string) {
	if normalizedConstraintEntity(entity) == "RELATIONSHIP" {
		n.relationshipTypes = append(n.relationshipTypes, tokens...)
	} else {
		n.labels = append(n.labels, tokens...)
	}
	n.properties = append(n.properties, properties...)
}

// GraphTypeRequiresNameManagement reports whether an ALTER CURRENT GRAPH TYPE
// uses a name that the database does not have, which needs the privilege NAME
// MANAGEMENT.
func (d *DB) GraphTypeRequiresNameManagement(query string, params cypher.Params) (bool, error) {
	command, requested, err := readGraphTypeCommand(query, params)
	if err != nil || command.Action == "DROP" {
		return false, err
	}
	labels, relationshipTypes, properties := d.SchemaTokens()
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	known := d.graphType.names()
	known.labels = append(known.labels, labels...)
	known.relationshipTypes = append(known.relationshipTypes, relationshipTypes...)
	known.properties = append(known.properties, properties...)
	for _, constraint := range d.constraints {
		known.add(constraint.EntityType, []string{constraint.Label}, constraintProperties(constraint))
	}
	for _, index := range d.indexEntries() {
		known.add(index.entityType, index.tokens, index.properties)
	}
	unknown := func(names, known []string) bool {
		existing := stringSet(known)
		return slices.ContainsFunc(names, func(name string) bool { return !existing[name] })
	}
	wanted := requested.names()
	return unknown(wanted.labels, known.labels) || unknown(wanted.relationshipTypes, known.relationshipTypes) ||
		unknown(wanted.properties, known.properties), nil
}
