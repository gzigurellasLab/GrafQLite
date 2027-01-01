package cypher

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// GraphTypeCommand is ALTER CURRENT GRAPH TYPE. Cypher has several ways to write
// the same thing. Here, every rule for a key or for unique values is a
// constraint, and a relationship names its nodes by their labels.
type GraphTypeCommand struct {
	Action        string // SET, ADD, ALTER or DROP
	Nodes         []GraphElementType
	Relationships []GraphElementType
	Constraints   []GraphTypeConstraint
	// DroppedConstraints are the names after DROP.
	DroppedConstraints []string
	// References are the element types that the graph type must have already.
	References []GraphTypeReference

	text string
}

// GraphTypeReference names an element type.
type GraphTypeReference struct {
	Relationship bool
	Name         string
	at           sourceOffset
}

// GraphElementType is the type of the nodes with a label, or of the
// relationships with a type.
type GraphElementType struct {
	GraphTypeReference
	// Implied are the labels that the nodes have too. Source and Target are the
	// labels of the nodes of a relationship.
	Implied, Source, Target []string
	Properties              []GraphTypeProperty

	pattern, source, target graphTypePattern
	inline, required        []*GraphTypeConstraint // in the properties, and after REQUIRE
}

// GraphTypeProperty is a property of an element type.
type GraphTypeProperty struct {
	Name, Type string
	Required   bool

	at        sourceOffset
	wrongType error
}

// GraphTypeConstraint is a constraint of a graph type. Its Kind is that of a
// SchemaCommand.
type GraphTypeConstraint struct {
	Name         string
	Relationship bool
	Element      string
	Kind         string
	PropertyType string
	Properties   []string

	options                Expr
	at                     sourceOffset
	pattern                graphTypePattern
	variables, keys        []graphTypeName
	wrongType, wrongOption error
}

// graphTypeName is a name with its place.
type graphTypeName struct {
	text string
	at   sourceOffset
}

// graphTypePattern is (variable:Name) or the same for a relationship.
type graphTypePattern struct {
	variable, name graphTypeName
	// identifying marks (:Name =>), the name of an element type.
	identifying bool
	implied     []graphTypeName
	at          sourceOffset
}

// Command returns the command that creates the constraint on its own.
func (c *GraphTypeConstraint) Command() *SchemaCommand {
	return &SchemaCommand{
		Constraint: true, Kind: c.Kind, Name: c.Name, Named: c.Name != "", Relationship: c.Relationship,
		Tokens: []string{c.Element}, Properties: c.Properties, PropertyType: c.PropertyType, Options: c.options,
	}
}

// Options returns the map after OPTIONS, which is nil without it.
func (c *GraphTypeConstraint) Options(params Params) (map[string]any, error) {
	return commandMap("OPTIONS", c.options, params)
}

type graphTypeParser struct {
	*parser
	c           *GraphTypeCommand
	elements    []*GraphElementType
	constraints []*GraphTypeConstraint
	brace       sourceOffset
}

// ParseGraphTypeCommand reads ALTER CURRENT GRAPH TYPE, without the prefix of
// the query. The result is nil for any other query.
func ParseGraphTypeCommand(query string) (*GraphTypeCommand, error) {
	toks, err := lex(query)
	if len(toks) == 0 {
		return nil, nil
	}
	p := &graphTypeParser{parser: newParser(query, toks), c: &GraphTypeCommand{text: query}}
	if !p.takeWords("alter", "current", "graph", "type") {
		return nil, nil
	}
	if err != nil {
		return nil, syntaxError(err)
	}
	p.cypherVersion = "25"
	if err = p.parseCommand(); err == nil {
		err = p.check()
	}
	if err != nil {
		err = p.inVersion(err)
		placeIn(err, query)
		return nil, syntaxError(err)
	}
	p.finish()
	return p.c, nil
}

func (p *graphTypeParser) parseCommand() (err error) {
	if p.c.Action, err = p.expectOneOf("SET", "ADD", "ALTER", "DROP"); err != nil {
		return err
	}
	p.brace = p.sourceOffset(p.pos)
	if err := p.take(tLBrace, "'{'"); err != nil {
		return err
	}
	if p.at(tRBrace) {
		p.pos++
		return p.parseEnd()
	}
	p.follow("'}'")
	for {
		switch {
		case p.at(tLParen):
			err = p.parseElement()
		case p.wordAt(0, "constraint"):
			err = p.parseConstraint()
		default:
			err = p.wrongInput("'('", "'CONSTRAINT'")
		}
		if err != nil {
			return err
		}
		if p.at(tRBrace) {
			p.pos++
			return p.parseEnd()
		}
		if !p.at(tComma) {
			return p.wrongInput("','", "'}'")
		}
		p.pos++
	}
}

func (p *graphTypeParser) parseEnd() error {
	if !p.endsCommand() {
		return p.unexpected("<EOF>")
	}
	return nil
}

func (p *graphTypeParser) takeGraphName() (graphTypeName, error) {
	at := p.sourceOffset(p.pos)
	name, err := p.takeName("an identifier")
	return graphTypeName{name, at}, err
}

// takeImplies moves past => or IMPLIES.
func (p *graphTypeParser) takeImplies() (bool, error) {
	if p.at(tEq) {
		p.pos++
		return true, p.take(tGt, "'>'")
	}
	return p.takeWords("implies"), nil
}

// takeLabelSign moves past what is before a label. IS is an extension of
// GrafQLite.
func (p *graphTypeParser) takeLabelSign() bool {
	if p.at(tColon) {
		p.pos++
		return true
	}
	return p.atName(1) && p.takeWords("is")
}

// parseVariableAndName reads the variable and the name in a pattern. Either can
// be missing. The expected words are for the token after each of them.
func (p *graphTypeParser) parseVariableAndName(pattern *graphTypePattern, first, afterVariable string) error {
	pattern.at = p.sourceOffset(p.pos - 1)
	if p.atName(0) && !(p.wordAt(0, "is") && p.atName(1)) {
		pattern.variable = graphTypeName{at: p.sourceOffset(p.pos)}
		pattern.variable.text = p.takeVariable()
		first = afterVariable
	}
	if !p.takeLabelSign() {
		p.follow(strings.Split(first, "|")...)
		return nil
	}
	var err error
	pattern.name, err = p.takeGraphName()
	return err
}

// parseNodeReference reads what follows ( in the pattern for a node of a
// relationship or of a constraint.
func (p *graphTypeParser) parseNodeReference(pattern *graphTypePattern, labels bool) (err error) {
	if err := p.parseVariableAndName(pattern, "a variable name|':'", "':'"); err != nil {
		return err
	}
	if pattern.name.text != "" {
		if pattern.identifying, err = p.takeImplies(); err != nil {
			return err
		}
		if !pattern.identifying {
			p.follow("'='", "'IMPLIES'")
		} else if labels && p.takeLabelSign() { // an extension of GrafQLite
			if pattern.implied, err = p.parseImpliedLabels(); err != nil {
				return err
			}
		}
	}
	return p.expect(tRParen, "')'")
}

// expect is take with the words that could be there too.
func (p *graphTypeParser) expect(kind tokKind, expected string) error {
	if !p.at(kind) {
		return p.wrongInput(expected)
	}
	p.pos++
	return nil
}

func (p *graphTypeParser) parseImpliedLabels() (labels []graphTypeName, err error) {
	for {
		label, err := p.takeGraphName()
		if err != nil {
			return nil, err
		}
		labels = append(labels, label)
		if !p.at(tAmp) {
			p.follow("'&'")
			return labels, nil
		}
		p.pos++
		p.takeLabelSign() // an extension of GrafQLite
	}
}

// parseElement reads the type of nodes or of relationships.
func (p *graphTypeParser) parseElement() (err error) {
	p.pos++ // (
	e := &GraphElementType{}
	if err := p.parseVariableAndName(&e.pattern, "a variable name|':'", "':'"); err != nil {
		return err
	}
	if e.pattern.name.text != "" {
		if e.pattern.identifying, err = p.takeImplies(); err != nil {
			return err
		}
	}
	if !e.pattern.identifying {
		if e.pattern.name.text != "" {
			p.follow("'='", "'IMPLIES'")
		}
		if err := p.expect(tRParen, "')'"); err != nil {
			return err
		}
		return p.parseRelationship(e)
	}
	if p.takeLabelSign() {
		if e.pattern.implied, err = p.parseImpliedLabels(); err != nil {
			return err
		}
	} else {
		p.follow("':'")
	}
	withProperties := p.at(tLBrace)
	if withProperties {
		err = p.parseProperties(e)
	} else {
		p.follow("'{'")
	}
	if err != nil {
		return err
	}
	if err := p.expect(tRParen, "')'"); err != nil {
		return err
	}
	if p.at(tMinus) && (e.pattern.implied == nil || p.peekN(1).kind == tLBracket) && !withProperties {
		// Labels here are an extension of GrafQLite.
		return p.parseRelationship(e)
	}
	if !withProperties && e.pattern.implied == nil {
		p.follow("'-'")
	}
	p.elements = append(p.elements, e)
	return p.parseRequirements(e)
}

// parseRelationship reads the rest of the type of a relationship. The element
// has the pattern of its first node.
func (p *graphTypeParser) parseRelationship(e *GraphElementType) (err error) {
	at := e.pattern.at
	e.Relationship, e.source, e.pattern = true, e.pattern, graphTypePattern{}
	if err := p.takeOpeningDash("'-'"); err != nil {
		return err
	}
	if err := p.parseVariableAndName(&e.pattern, "':'", "':'"); err != nil {
		return err
	}
	if e.pattern.name.text == "" {
		return p.wrongInput()
	}
	e.pattern.at = at
	if e.pattern.identifying, err = p.takeImplies(); err != nil {
		return err
	}
	if !e.pattern.identifying {
		return p.unexpected("'=' or 'IMPLIES'")
	}
	if p.at(tLBrace) {
		if err := p.parseProperties(e); err != nil {
			return err
		}
	} else {
		p.follow("'{'")
	}
	if err := p.expect(tRBracket, "']'"); err != nil {
		return err
	}
	if err := p.takeArrow(false); err != nil {
		return err
	}
	if err := p.take(tLParen, "'('"); err != nil {
		return err
	}
	if err := p.parseNodeReference(&e.target, true); err != nil {
		return err
	}
	p.elements = append(p.elements, e)
	return p.parseRequirements(e)
}

// takeOpeningDash moves past -[
func (p *graphTypeParser) takeOpeningDash(expected string) error {
	switch {
	case p.at(tArrowL):
		return p.unexpectedAt(p.peek().start, "<", expected)
	case p.at(tArrowR):
		return p.unexpectedAt(p.peek().start+1, ">", "'['")
	}
	if err := p.take(tMinus, expected); err != nil {
		return err
	}
	return p.take(tLBracket, "'['")
}

// takeArrow moves past ->
func (p *graphTypeParser) takeArrow(orDash bool) error {
	if p.at(tArrowR) {
		p.pos++
		return nil
	}
	if err := p.take(tMinus, "'-'"); err != nil || orDash && p.at(tLParen) {
		return err
	}
	return p.take(tGt, "'>'")
}

func (p *graphTypeParser) parseProperties(e *GraphElementType) error {
	p.pos++ // {
	if p.at(tRBrace) {
		p.pos++
		return nil
	}
	p.follow("'}'")
	var repeated error
	seen := map[string]bool{}
	for {
		if !p.atName(0) {
			return p.wrongInput("an identifier")
		}
		at := p.sourceOffset(p.pos)
		if err := p.parseProperty(e); err != nil {
			return err
		}
		if name := e.Properties[len(e.Properties)-1].Name; repeated == nil && seen[name] {
			repeated = errorAt(at, "22NC1", []any{name}, "duplicate property key `"+name+"`")
		} else {
			seen[name] = true
		}
		if p.at(tRBrace) && repeated != nil {
			return repeated
		}
		if p.at(tRBrace) {
			p.pos++
			return nil
		}
		if !p.at(tComma) {
			return p.wrongInput("','", "'}'")
		}
		p.pos++
	}
}

func (p *graphTypeParser) parseProperty(e *GraphElementType) error {
	property := GraphTypeProperty{at: p.sourceOffset(p.pos)}
	name, err := p.takeToken(PropertyToken)
	if err != nil {
		return err
	}
	property.Name = name
	if p.wordAt(0, "is") && (p.wordAt(1, "typed") || p.peekN(1).kind == tColon) { // an extension of GrafQLite
		p.pos++
	}
	if !p.takeTypeColons() {
		p.takeWords("typed")
	}
	at := p.sourceOffset(p.pos)
	alternatives, err := p.parsePropertyType("'!', ',', 'ARRAY', 'IS', 'LIST', 'NOT NULL', '|' or '}'")
	if err != nil {
		return err
	}
	property.Type, property.Required = graphTypeOf(alternatives)
	if !property.Required || property.Type != "ANY" {
		property.wrongType = wrongGraphTypeProperty(at, alternatives, false)
	}
	e.Properties = append(e.Properties, property)
	if !p.wordAt(0, "is") {
		p.follow("'!'", "'ARRAY'", "'IS'", "'LIST'", "'NOT NULL'", "'|'")
		return nil
	}
	c := &GraphTypeConstraint{at: p.sourceOffset(p.pos), keys: []graphTypeName{{name, property.at}}}
	p.pos++
	if !p.wordAt(0, "key") && !p.wordAt(0, "node") && !p.wordAt(0, "rel") && !p.wordAt(0, "relationship") && !p.wordAt(0, "unique") {
		return p.unexpected("'KEY', 'NODE', 'REL', 'RELATIONSHIP' or 'UNIQUE'")
	}
	p.pos--
	if err := p.parseKey(c, e, "type property"); err != nil {
		return err
	}
	e.inline = append(e.inline, c)
	return nil
}

// graphTypeOf returns how the graph type writes the type, and whether the
// property has to exist.
func graphTypeOf(alternatives []propertyType) (text string, required bool) {
	required = !slices.ContainsFunc(alternatives, func(t propertyType) bool { return !t.notNull })
	if required && len(alternatives) == 1 {
		alternatives = []propertyType{alternatives[0]}
		alternatives[0].notNull = false
	}
	return typeText(alternatives), required
}

// wrongGraphTypeProperty is the error for a type that no property can have.
func wrongGraphTypeProperty(at sourceOffset, alternatives []propertyType, inConstraint bool) error {
	plain := slices.Clone(alternatives)
	if _, required := graphTypeOf(alternatives); required {
		for i := range plain {
			plain[i].notNull = false
		}
	}
	err := checkPropertyType(at, "graph type constraint", typeText(alternatives), plain)
	if placed, isPlaced := err.(*placedError); isPlaced && !inConstraint && mixesNullability(alternatives) {
		placed.reason = gqlstatus.New("42N63")
	}
	return err
}

// parseKey reads what a constraint inside of an element type requires, which
// can only be a key or unique values. What is the part of the element type.
func (p *graphTypeParser) parseKey(c *GraphTypeConstraint, e *GraphElementType, what string) error {
	command := SchemaCommand{Relationship: e.Relationship, Properties: make([]string, len(c.keys))}
	if len(c.keys) > 1 {
		command.places.secondDot = c.keys[1].at - 1
	}
	kindAt := p.sourceOffset(p.pos + 1)
	if err := p.parseRequirement(&command); err != nil {
		return err
	}
	c.Kind, c.Relationship = command.Kind, e.Relationship
	entity, element, has, other := "node", "node", "NODE", "RELATIONSHIP"
	if e.Relationship {
		entity, element, has, other = "relationship", "edge", other, has
	}
	switch c.Kind {
	case "KEY", "UNIQUE":
		if command.kind == nil {
			return nil
		}
		element += " element " + what
		kind := " " + c.Kind + "'"
		return errorAt(kindAt, "22N04", []any{"IS " + other + " " + c.Kind, element, "'IS " + has + kind}, element+" does not allow 'IS "+other+kind)
	}
	if command.kind != nil {
		return command.kind.cypher25
	}
	rule := map[string]string{"NOT NULL": "existence", "TYPED": "type"}[c.Kind]
	return errorAt(c.at, "22NC9", []any{entity, rule, entity}, "Property "+rule+" constraints cannot be specified inline of a "+entity+" element type")
}

// parseRequirements reads the constraints after an element type.
func (p *graphTypeParser) parseRequirements(e *GraphElementType) error {
	for p.wordAt(0, "require") {
		c := &GraphTypeConstraint{at: p.sourceOffset(p.pos)}
		p.pos++
		if err := p.parseConstraintProperties(c); err != nil {
			return err
		}
		if err := p.parseKey(c, e, "type"); err != nil {
			return err
		}
		if err := p.parseConstraintOptions(c); err != nil {
			return err
		}
		e.required = append(e.required, c)
	}
	p.follow("'REQUIRE'")
	return nil
}

func (p *graphTypeParser) parseConstraintOptions(c *GraphTypeConstraint) error {
	if !p.wordAt(0, "options") {
		p.follow("'OPTIONS'")
		return nil
	}
	command := SchemaCommand{}
	if err := p.parseSchemaOptions(&command); err != nil {
		return err
	}
	c.options = command.Options
	if command.option.cypher5 != nil { // indexProvider is an extension of GrafQLite
		c.wrongOption = command.option.cypher25
	}
	return nil
}

// parseConstraintProperties reads n.a, (n.a) or (n.a, n.b).
func (p *graphTypeParser) parseConstraintProperties(c *GraphTypeConstraint) error {
	several := p.at(tLParen)
	if several {
		p.pos++
	} else if !p.atName(0) {
		return p.unexpected("a variable name or '('")
	}
	for {
		if !p.atName(0) {
			return p.unexpected("a variable name")
		}
		variable := graphTypeName{at: p.sourceOffset(p.pos)}
		variable.text = p.takeVariable()
		if err := p.take(tDot, "'.'"); err != nil {
			return err
		}
		key := graphTypeName{at: p.sourceOffset(p.pos)}
		var err error
		if key.text, err = p.takeToken(PropertyToken); err != nil {
			return err
		}
		c.variables, c.keys = append(c.variables, variable), append(c.keys, key)
		if !several {
			return nil
		}
		if p.at(tRParen) {
			p.pos++
			return nil
		}
		if err := p.take(tComma, "')' or ','"); err != nil {
			return err
		}
	}
}

// parseConstraint reads CONSTRAINT with what follows it.
func (p *graphTypeParser) parseConstraint() error {
	c := &GraphTypeConstraint{at: p.sourceOffset(p.pos)}
	p.pos++
	if p.c.Action == "DROP" {
		name, err := p.takeName("an identifier")
		p.c.DroppedConstraints = append(p.c.DroppedConstraints, name)
		return err
	}
	expected := "'FOR'"
	if !p.wordAt(0, "for") || p.peekN(1).kind != tLParen {
		name, err := p.takeName("an identifier or 'FOR'")
		if err != nil {
			return err
		}
		c.Name = name
	}
	if !p.takeWords("for") {
		return p.unexpected(expected)
	}
	if err := p.parseConstraintPattern(c); err != nil {
		return err
	}
	if !p.takeWords("require") {
		return p.wrongInput("'REQUIRE'")
	}
	if err := p.parseConstraintProperties(c); err != nil {
		return err
	}
	if err := p.parseConstraintRule(c); err != nil {
		return err
	}
	p.constraints = append(p.constraints, c)
	return p.parseConstraintOptions(c)
}

func (p *graphTypeParser) parseConstraintPattern(c *GraphTypeConstraint) (err error) {
	if err := p.take(tLParen, "'('"); err != nil {
		return err
	}
	if err := p.parseNodeReference(&c.pattern, false); err != nil {
		return err
	}
	if c.pattern.variable.text != "" || c.pattern.name.text != "" {
		return nil
	}
	if p.wordAt(0, "require") {
		return nil
	}
	at := c.pattern.at
	c.Relationship, c.pattern = true, graphTypePattern{}
	if err := p.takeOpeningDash("'-' or 'REQUIRE'"); err != nil {
		return err
	}
	if err := p.parseVariableAndName(&c.pattern, "a variable name|':'", "':'|']'"); err != nil {
		return err
	}
	if c.pattern.name.text != "" {
		at = c.pattern.name.at - 1
		if c.pattern.identifying, err = p.takeImplies(); err != nil {
			return err
		}
		if !c.pattern.identifying {
			p.follow("'='", "'IMPLIES'")
		}
	} else if c.pattern.variable.text == "" {
		return p.wrongInput()
	}
	c.pattern.at = at
	if err := p.expect(tRBracket, "']'"); err != nil {
		return err
	}
	if err := p.takeArrow(true); err != nil {
		return err
	}
	if err := p.take(tLParen, "'('"); err != nil {
		return err
	}
	return p.take(tRParen, "')'")
}

// parseConstraintRule reads what the constraint requires.
func (p *graphTypeParser) parseConstraintRule(c *GraphTypeConstraint) error {
	command := SchemaCommand{Relationship: c.Relationship, Properties: make([]string, len(c.keys))}
	command.places.pattern = c.pattern.at
	if len(c.keys) > 1 {
		command.places.secondDot = c.keys[1].at - 1
	}
	start := p.pos
	p.takeWords("is")
	if p.takeTypeColons() || p.takeWords("typed") {
		at := p.sourceOffset(p.pos)
		alternatives, err := p.parsePropertyType("'!', ',', 'ARRAY', 'LIST', 'NOT NULL', 'OPTIONS', '|' or '}'")
		if err != nil {
			return err
		}
		c.Kind, c.PropertyType = "TYPED", typeText(alternatives)
		c.wrongType = wrongGraphTypeProperty(at, alternatives, true)
		p.follow("'!'", "'ARRAY'", "'LIST'", "'NOT NULL'", "'|'")
		command.Kind = c.Kind
		command.needsOneProperty()
	} else {
		p.pos = start
		if err := p.parseRequirement(&command); err != nil {
			return err
		}
		c.Kind = command.Kind
	}
	if command.kind != nil {
		return command.kind.cypher25
	}
	return nil
}
