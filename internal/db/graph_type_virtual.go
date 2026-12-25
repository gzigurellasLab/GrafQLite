package db

import (
	"fmt"
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// graphTypeVirtualValues builds the read-only virtual graph exposed by
// SHOW CURRENT GRAPH TYPE AS GRAPH. The returned entities use negative IDs and
// are never inserted into the database storage.
func graphTypeVirtualValues(catalog graphTypeCatalog, ordinary []uniqueConstraint) ([]any, []any) {
	if specification := graphTypeSpecificationWithConstraints(catalog, ordinary); strings.TrimSpace(specification) != "" {
		if combined, err := parseGraphTypeSpecification(specification); err == nil {
			catalog = combined
		}
	}

	nodes := make([]any, 0)
	rels := make([]any, 0)
	nextNodeID, nextRelID := int64(0), int64(0)
	newNode := func(labels []string, props graph.Properties) *graph.Node {
		nextNodeID++
		return &graph.Node{ID: uint64(-nextNodeID), Labels: labels, Props: props}
	}
	newRel := func(typ string, start, end *graph.Node, props graph.Properties) *graph.Relationship {
		nextRelID++
		return &graph.Relationship{
			ID: uint64(-nextRelID), Type: typ, Start: start.ID, End: end.ID, Props: props,
			VirtualStart: start, VirtualEnd: end,
		}
	}
	stringList := func(values []string) []any {
		out := make([]any, len(values))
		for i, value := range values {
			out[i] = value
		}
		return out
	}

	nodeTypes := map[string]*graph.Node{}
	labelNodes := map[string]*graph.Node{}
	for _, element := range catalog.Nodes {
		nodeTypes[element.Name] = nil
	}
	for _, element := range catalog.Relationships {
		for _, label := range append(append([]string(nil), element.SourceLabels...), element.TargetLabels...) {
			if _, isType := nodeTypes[label]; !isType {
				labelNodes[label] = nil
			}
		}
	}
	for _, element := range catalog.Nodes {
		for _, label := range element.ImpliedLabels {
			if _, isType := nodeTypes[label]; !isType {
				labelNodes[label] = nil
			}
		}
	}
	for _, constraint := range catalog.Constraints {
		if strings.EqualFold(constraint.EntityType, "NODE") {
			if _, isType := nodeTypes[constraint.Element]; !isType {
				labelNodes[constraint.Element] = nil
			}
		}
	}

	labels := make([]string, 0, len(labelNodes))
	for label := range labelNodes {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	for _, label := range labels {
		labelNodes[label] = newNode([]string{"NodeLabel"}, graph.Properties{
			"label":       label,
			"constraints": stringList(graphTypeVirtualConstraintTexts(catalog, "NODE", label)),
		})
	}

	nodeNames := make([]string, 0, len(catalog.Nodes))
	for _, element := range catalog.Nodes {
		nodeNames = append(nodeNames, element.Name)
	}
	sort.Strings(nodeNames)
	for _, name := range nodeNames {
		element := graphTypeNodeByName(catalog.Nodes, name)
		propertySpecs := graphTypeVirtualPropertySpecs(element.Properties)
		constraints := graphTypeVirtualConstraintTexts(catalog, "NODE", name)
		constraints = append(constraints, graphTypeVirtualPropertyConstraints(catalog, "NODE", name, element.Properties)...)
		sortGraphTypeVirtualConstraints(constraints)
		node := newNode([]string{"NodeElementType"}, graph.Properties{
			"label": name, "properties": stringList(propertySpecs), "constraints": stringList(constraints),
		})
		nodeTypes[name] = node
		nodes = append(nodes, node)
	}
	for _, label := range labels {
		nodes = append(nodes, labelNodes[label])
	}

	endpoint := func(label string) *graph.Node {
		if node, ok := nodeTypes[label]; ok && node != nil {
			return node
		}
		if node, ok := labelNodes[label]; ok && node != nil {
			return node
		}
		return nil
	}
	anyEndpoint := func() *graph.Node {
		node := newNode([]string{"AnyLabel"}, graph.Properties{})
		nodes = append(nodes, node)
		return node
	}

	for _, name := range nodeNames {
		element := graphTypeNodeByName(catalog.Nodes, name)
		from := nodeTypes[name]
		for _, label := range element.ImpliedLabels {
			to := endpoint(label)
			if to != nil {
				rels = append(rels, newRel("IMPLIES", from, to, graph.Properties{}))
			}
		}
	}

	relationshipNames := make([]string, 0, len(catalog.Relationships))
	for _, element := range catalog.Relationships {
		relationshipNames = append(relationshipNames, element.Name)
	}
	sort.Strings(relationshipNames)
	for _, name := range relationshipNames {
		element := graphTypeRelationshipByName(catalog.Relationships, name)
		sources := make([]*graph.Node, 0, len(element.SourceLabels))
		for _, label := range element.SourceLabels {
			if node := endpoint(label); node != nil {
				sources = append(sources, node)
			}
		}
		targets := make([]*graph.Node, 0, len(element.TargetLabels))
		for _, label := range element.TargetLabels {
			if node := endpoint(label); node != nil {
				targets = append(targets, node)
			}
		}
		if len(sources) == 0 || len(targets) == 0 {
			any := anyEndpoint()
			if len(sources) == 0 {
				sources = append(sources, any)
			}
			if len(targets) == 0 {
				targets = append(targets, any)
			}
		}
		properties := graphTypeVirtualPropertySpecs(element.Properties)
		constraints := graphTypeVirtualConstraintTexts(catalog, "RELATIONSHIP", name)
		constraints = append(constraints, graphTypeVirtualPropertyConstraints(catalog, "RELATIONSHIP", name, element.Properties)...)
		sortGraphTypeVirtualConstraints(constraints)
		for _, start := range sources {
			for _, end := range targets {
				rels = append(rels, newRel("RELATIONSHIP_ELEMENT_TYPE", start, end, graph.Properties{
					"relationshipType": name, "properties": stringList(properties), "constraints": stringList(constraints),
				}))
			}
		}
	}

	constraintRels := map[string][]string{}
	for _, constraint := range catalog.Constraints {
		if !strings.EqualFold(constraint.EntityType, "RELATIONSHIP") || graphTypeElementNamePresent(catalog.Relationships, constraint.Element) {
			continue
		}
		constraintRels[constraint.Element] = append(constraintRels[constraint.Element], graphTypeVirtualConstraintText(catalog, constraint))
	}
	constraintTypes := make([]string, 0, len(constraintRels))
	for typ := range constraintRels {
		constraintTypes = append(constraintTypes, typ)
	}
	sort.Strings(constraintTypes)
	for _, typ := range constraintTypes {
		start := anyEndpoint()
		end := start
		texts := constraintRels[typ]
		sortGraphTypeVirtualConstraints(texts)
		rels = append(rels, newRel("RELATIONSHIP_TYPE", start, end, graph.Properties{
			"relationshipType": typ, "constraints": stringList(texts),
		}))
	}
	return nodes, rels
}

func graphTypeNodeByName(elements []graphTypeElement, name string) graphTypeElement {
	for _, element := range elements {
		if element.Name == name {
			return element
		}
	}
	return graphTypeElement{}
}

func graphTypeRelationshipByName(elements []graphTypeElement, name string) graphTypeElement {
	return graphTypeNodeByName(elements, name)
}

func graphTypeElementNamePresent(elements []graphTypeElement, name string) bool {
	for _, element := range elements {
		if element.Name == name {
			return true
		}
	}
	return false
}

func graphTypeVirtualPropertySpecs(properties []graphTypeProperty) []string {
	out := make([]string, 0, len(properties))
	for _, property := range properties {
		spec := graphTypeVirtualIdentifier(property.Name) + " :: " + graphTypeVirtualTypeName(property.Type)
		if property.Required && !property.Key && !graphTypeTypeIsNonNull(property.Type) {
			spec += " NOT NULL"
		}
		out = append(out, spec)
	}
	sort.Strings(out)
	return out
}

// Neo4j exposes graph-type constraints in semantic kind order rather than
// generated-name order. In particular, KEY precedes UNIQUE even when the
// generated constraint name for UNIQUE sorts first lexically.
func sortGraphTypeVirtualConstraints(constraints []string) {
	constraintRank := func(text string) int {
		upper := strings.ToUpper(text)
		switch {
		case strings.Contains(upper, " IS KEY"):
			return 0
		case strings.Contains(upper, " IS UNIQUE"):
			return 1
		case strings.Contains(upper, " IS ::"):
			return 2
		case strings.Contains(upper, " IS NOT NULL"):
			return 3
		default:
			return 4
		}
	}
	sort.SliceStable(constraints, func(i, j int) bool {
		left, right := constraintRank(constraints[i]), constraintRank(constraints[j])
		if left != right {
			return left < right
		}
		return constraints[i] < constraints[j]
	})
}

func graphTypeVirtualPropertyConstraints(catalog graphTypeCatalog, entityType, element string, properties []graphTypeProperty) []string {
	var out []string
	rows := graphTypeConstraintRows(catalog)
	for _, property := range properties {
		if !property.Key && !property.Unique {
			continue
		}
		kind := "UNIQUE"
		rowKind := "NODE_PROPERTY_UNIQUENESS"
		if property.Key {
			kind = "KEY"
			rowKind = "NODE_KEY"
		}
		entity := "NODE"
		pattern := "(n:" + graphTypeVirtualIdentifier(element) + " =>)"
		alias := "n"
		if entityType == "RELATIONSHIP" {
			entity = "RELATIONSHIP"
			rowKind = "RELATIONSHIP_PROPERTY_UNIQUENESS"
			if property.Key {
				rowKind = "RELATIONSHIP_KEY"
			}
			pattern, alias = "()-[r:"+graphTypeVirtualIdentifier(element)+" =>]->()", "r"
		}
		name := ""
		for _, row := range rows {
			if row.kind == rowKind && strings.EqualFold(row.entityType, entity) && row.element == element && len(row.properties) == 1 && row.properties[0] == property.Name {
				name = row.name
				break
			}
		}
		requirement := graphTypeVirtualRequirement([]string{alias + "." + graphTypeVirtualIdentifier(property.Name)})
		out = append(out, fmt.Sprintf("CONSTRAINT %s FOR %s REQUIRE %s IS %s", graphTypeVirtualIdentifier(name), pattern, requirement, kind))
	}
	return out
}

func graphTypeVirtualTypeName(typ string) string {
	typ = normalizeGraphTypeName(typ)
	if match := graphTypeVectorTypeRE.FindStringSubmatch(typ); match != nil {
		return "VECTOR<" + match[1] + " NOT NULL>(" + match[2] + ")"
	}
	return typ
}

func graphTypeVirtualRequirement(properties []string) string {
	if len(properties) == 1 {
		return properties[0]
	}
	return "(" + strings.Join(properties, ", ") + ")"
}

func graphTypeVirtualIdentifier(name string) string {
	if name == "" {
		return ""
	}
	if graphTypeBareIdentifierRE.MatchString(name) {
		return name
	}
	return quoteGraphTypeIdentifier(name)
}

func graphTypeVirtualConstraintTexts(catalog graphTypeCatalog, entityType, element string) []string {
	var out []string
	for _, constraint := range catalog.Constraints {
		if !strings.EqualFold(constraint.EntityType, entityType) || constraint.Element != element {
			continue
		}
		out = append(out, graphTypeVirtualConstraintText(catalog, constraint))
	}
	sortGraphTypeVirtualConstraints(out)
	return out
}

func graphTypeVirtualConstraintText(catalog graphTypeCatalog, constraint graphTypeConstraint) string {
	alias, element := "n", graphTypeVirtualIdentifier(constraint.Element)
	pattern := "(n:" + element + ")"
	if graphTypeElementNamePresent(catalog.Nodes, constraint.Element) {
		pattern = "(n:" + element + " =>)"
	}
	if strings.EqualFold(constraint.EntityType, "RELATIONSHIP") {
		pattern = "()-[r:" + element + "]->()"
		if graphTypeElementNamePresent(catalog.Relationships, constraint.Element) {
			pattern = "()-[r:" + element + " =>]->()"
		}
		alias = "r"
	}
	refs := make([]string, len(constraint.Properties))
	for i, property := range constraint.Properties {
		refs[i] = alias + "." + graphTypeVirtualIdentifier(property)
	}
	requirement := graphTypeVirtualRequirement(refs)
	suffix := "IS NOT NULL"
	switch {
	case constraint.Key:
		suffix = "IS KEY"
	case constraint.Unique:
		suffix = "IS UNIQUE"
	case constraint.Type != "":
		suffix = "IS :: " + constraint.Type
		if constraint.Required && !strings.HasSuffix(strings.ToUpper(constraint.Type), " NOT NULL") {
			suffix += " NOT NULL"
		}
	}
	name := ""
	if constraint.Name != "" {
		name = " " + graphTypeVirtualIdentifier(constraint.Name)
	} else if generated := graphTypeVirtualGeneratedConstraintName(catalog, constraint); generated != "" {
		name = " " + graphTypeVirtualIdentifier(generated)
	}
	return fmt.Sprintf("CONSTRAINT%s FOR %s REQUIRE %s %s", name, pattern, requirement, suffix)
}

func graphTypeVirtualGeneratedConstraintName(catalog graphTypeCatalog, constraint graphTypeConstraint) string {
	wantKind := ""
	switch {
	case constraint.Key && strings.EqualFold(constraint.EntityType, "RELATIONSHIP"):
		wantKind = "RELATIONSHIP_KEY"
	case constraint.Key:
		wantKind = "NODE_KEY"
	case constraint.Unique && strings.EqualFold(constraint.EntityType, "RELATIONSHIP"):
		wantKind = "RELATIONSHIP_PROPERTY_UNIQUENESS"
	case constraint.Unique:
		wantKind = "NODE_PROPERTY_UNIQUENESS"
	case constraint.Type != "" && strings.EqualFold(constraint.EntityType, "RELATIONSHIP"):
		wantKind = "RELATIONSHIP_PROPERTY_TYPE"
	case constraint.Type != "":
		wantKind = "NODE_PROPERTY_TYPE"
	case constraint.Required && strings.EqualFold(constraint.EntityType, "RELATIONSHIP"):
		wantKind = "RELATIONSHIP_PROPERTY_EXISTENCE"
	case constraint.Required:
		wantKind = "NODE_PROPERTY_EXISTENCE"
	default:
		return ""
	}
	for _, row := range graphTypeConstraintRows(catalog) {
		if row.kind == wantKind && strings.EqualFold(row.entityType, constraint.EntityType) &&
			row.element == constraint.Element && sameGraphTypeNames(row.properties, constraint.Properties) &&
			strings.EqualFold(row.propertyType, constraint.Type) {
			return row.name
		}
	}
	return ""
}
