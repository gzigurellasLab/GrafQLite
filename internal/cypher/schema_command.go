package cypher

import (
	"cmp"
	"fmt"
	"strings"
)

// SchemaCommand is a parsed command that creates or drops an index or a
// constraint. The database runs it. It is the only clause of its query, apart
// from USE.
type SchemaCommand struct {
	Drop       bool
	Constraint bool
	// Kind is the type of the index, such as RANGE, or what the constraint
	// requires: UNIQUE, KEY, NOT NULL or TYPED. DROP need not name it.
	Kind string
	// PropertyType is the type of a TYPED constraint.
	PropertyType string
	// A command without a name has neither Name nor NameParameter.
	Name          string
	Named         bool
	NameParameter string
	// Conditional marks IF NOT EXISTS, or IF EXISTS for DROP.
	Conditional  bool
	Relationship bool
	// Variable is the name in the pattern of a constraint.
	Variable string
	// Tokens are the labels or the relationship types.
	Tokens     []string
	Properties []string
	// FilterProperties are those of WITH.
	FilterProperties []string
	// Options is a map or a parameter. It is nil without OPTIONS.
	Options Expr

	// The errors that depend on the version of Cypher.
	invalidInCypher5  error
	invalidInCypher25 error
	schemaProblems
	places schemaPlaces
}

// schemaPlaces are the places of a schema command that its errors name. Only the
// parser needs them.
type schemaPlaces struct {
	command, pattern, options sourceOffset
	secondProperty, secondDot sourceOffset
}

// schemaProblems are the errors of a schema command with a valid syntax. The
// first one counts.
type schemaProblems struct {
	kind, replace                 *versionedError
	option                        versionedError
	propertyType, unknownVariable error
}

func (c *SchemaCommand) findProblems() {
	for _, problem := range []*versionedError{
		c.kind, c.replace, &c.option, {c.propertyType, c.propertyType}, {c.unknownVariable, c.unknownVariable},
	} {
		if problem != nil {
			c.invalidInCypher5 = cmp.Or(c.invalidInCypher5, problem.cypher5)
			c.invalidInCypher25 = cmp.Or(c.invalidInCypher25, problem.cypher25)
		}
	}
}

func (c *SchemaCommand) wrongKind(err error) { c.kind = &versionedError{err, err} }

func (c *SchemaCommand) rejectReplace(subject5, subject25 string) {
	command := "CREATE INDEX"
	if c.Constraint {
		command = "CREATE CONSTRAINT"
	}
	reject := func(subject string) error {
		return errorAt(c.places.command, "42N14", []any{"OR REPLACE", command},
			"Failed to create "+subject+": `OR REPLACE` cannot be used together with this command.")
	}
	c.replace = &versionedError{reject(subject5), reject(subject25)}
}

// oldSyntax is the error for a command that Neo4j 5 has removed.
func oldSyntax(at sourceOffset, message string) error {
	return errorAt(at, "42I52", []any{message}, message)
}

// invalidOption is InvalidOption for an option in the text of the command.
func (c *SchemaCommand) invalidOption(name, version string) error {
	at, valid := c.places.command, "'indexProvider' or 'indexConfig'"
	if version == "25" {
		at, valid = c.places.options, "'indexConfig'"
	}
	message := strings.TrimPrefix(c.InvalidOption(name, version, true).Error(), "cypher: ")
	return errorAt(at, "22N04", []any{name, "'OPTIONS'", valid}, message)
}

func (*SchemaCommand) isClause() {}

// SchemaCommand returns the schema command that the query consists of, or nil.
func (q *Query) SchemaCommand() *SchemaCommand {
	if q == nil || len(q.Clauses) == 0 {
		return nil
	}
	command, _ := q.Clauses[len(q.Clauses)-1].(*SchemaCommand)
	return command
}

// check reports what the version of Cypher rejects.
func (c *SchemaCommand) check(version string) error {
	if version == "25" {
		return c.invalidInCypher25
	}
	return c.invalidInCypher5
}

// Subject names in error messages what the command creates. An error of the
// syntax tells nodes from relationships for each kind of index.
func (c *SchemaCommand) Subject(version string, inSyntax bool) string {
	kind, entity := strings.ToLower(c.Kind), "node"
	if c.Relationship {
		entity = "relationship"
	}
	switch {
	case kind == "unique" && version == "25":
		return entity + " property uniqueness constraint"
	case kind == "unique" && !c.Relationship:
		return "uniqueness constraint"
	case kind == "unique":
		return "relationship uniqueness constraint"
	case kind == "key":
		return entity + " key constraint"
	case kind == "not null":
		return entity + " property existence constraint"
	case kind == "typed":
		return entity + " property type constraint"
	case kind == "lookup":
		return "token lookup index"
	case kind == "range":
		return "range " + entity + " property index"
	case inSyntax:
		return kind + " " + entity + " index"
	default:
		return kind + " index"
	}
}

// InvalidOption is the error for an option that the version does not have.
func (c *SchemaCommand) InvalidOption(name, version string, inSyntax bool) error {
	if version == "25" {
		return fmt.Errorf("cypher: Invalid input '%s' for 'OPTIONS'. Expected 'indexConfig'.", name)
	}
	return fmt.Errorf("cypher: Failed to create %s: Invalid option provided, valid options are `indexProvider` and `indexConfig`.", c.Subject(version, inSyntax))
}

// ValidOption reports whether the version has the option.
func ValidOption(name, version string) bool {
	return strings.EqualFold(name, "indexConfig") || version != "25" && strings.EqualFold(name, "indexProvider")
}

var indexKinds = map[string]bool{
	"RANGE": true, "TEXT": true, "POINT": true, "LOOKUP": true, "FULLTEXT": true, "VECTOR": true,
	"BTREE": true, // which Neo4j 5 has removed
}

// atSchemaCommand reports whether CREATE or DROP starts a command for an index
// or a constraint here. In CREATE INDEX = (n), INDEX is the name of a path.
func (p *parser) atSchemaCommand() bool {
	next := 1
	if !p.atKw("create") && !p.atKw("drop") {
		return false
	}
	if p.wordAt(1, "or") && p.wordAt(2, "replace") {
		next = 3
	}
	if indexKinds[strings.ToUpper(p.peekN(next).text)] && p.wordAt(next+1, "index") {
		return true
	}
	return (p.wordAt(next, "index") || p.wordAt(next, "constraint")) && p.peekN(next+1).kind != tEq
}

// onlyUse reports whether the clauses are all USE.
func onlyUse(clauses []Clause) bool {
	for _, clause := range clauses {
		if _, use := clause.(UseClause); !use {
			return false
		}
	}
	return true
}

func (p *parser) wordAt(offset int, word string) bool {
	t := p.peekN(offset)
	return (t.kind == tIdent || t.kind == tKeyword) && !t.quoted && strings.EqualFold(t.text, word)
}

// takeWords moves past the words if they all come next.
func (p *parser) takeWords(words ...string) bool {
	for offset, word := range words {
		if !p.wordAt(offset, word) {
			return false
		}
	}
	p.pos += len(words)
	return true
}

// unexpected is the error for the next token, with what could stand there.
func (p *parser) take(kind tokKind, expected string) error {
	if !p.at(kind) {
		return p.unexpected(expected)
	}
	p.pos++
	return nil
}

func (p *parser) takeName(expected string) (string, error) {
	if !p.atName(0) {
		return "", p.unexpected(expected)
	}
	return p.next().text, nil
}

func (p *parser) takeToken(kind TokenKind) (string, error) {
	name, err := p.takeName("an identifier")
	if err == nil && !validTokenName(name) {
		err = &TokenNameError{name, kind}
	}
	return name, err
}

// versionedError is an error of a schema command that each version words in its
// own way, or that only one version has.
type versionedError struct{ cypher5, cypher25 error }

func (e *versionedError) Error() string { return e.cypher5.Error() }

// inVersion chooses the text for the version of the query.
func (p *parser) inVersion(err error) error {
	versioned, ok := err.(*versionedError)
	switch {
	case !ok:
		return err
	case p.cypherVersion == "25":
		return versioned.cypher25
	}
	return versioned.cypher5
}

func (p *parser) parseSchemaCommand() (Clause, error) {
	c := &SchemaCommand{Drop: p.atKw("drop")}
	c.places.command = p.sourceOffset(p.pos)
	start := p.peek().start
	err := p.readSchemaCommand(c)
	versioned, ok := err.(*versionedError)
	if err != nil && !ok {
		return nil, err
	}
	if err != nil {
		// The analysis of the query knows the version and reports the error.
		p.pos = len(p.toks) - 1
		return &SchemaCommand{invalidInCypher5: versioned.cypher5, invalidInCypher25: versioned.cypher25}, nil
	}
	c.findProblems()
	c.places = schemaPlaces{} // the errors have them now
	if c.Kind == "TEXT" && c.hasOldTextProvider() {
		p.noteDeprecated(start, oldTextProvider)
	}
	return c, nil
}

// hasOldTextProvider reports whether the options name text-1.0. Neo4j does not
// look at parameters for it.
func (c *SchemaCommand) hasOldTextProvider() bool {
	options, _ := c.Options.(MapExpr)
	for i, name := range options.Keys {
		if literal, ok := options.Vals[i].(LitExpr); ok && strings.EqualFold(name, "indexProvider") {
			provider, _ := literal.Val.(string)
			return strings.EqualFold(provider, "text-1.0")
		}
	}
	return false
}

func oldTextProvider(string) map[string]any {
	return replacedStatus("text-1.0", "text-2.0", "The `text-1.0` provider for text indexes is deprecated and will be removed in a future version. "+
		"Please use `text-2.0` instead.")
}

func (p *parser) readSchemaCommand(c *SchemaCommand) error {
	p.pos++ // CREATE or DROP
	replace := !c.Drop && p.takeWords("or", "replace")
	c.Constraint = p.wordAt(0, "constraint")
	switch {
	case c.Drop && c.Constraint:
		p.pos++
		return p.parseDropConstraint(c)
	case c.Drop:
		return p.parseDropIndex(c)
	case c.Constraint:
		return p.parseCreateConstraint(c, replace)
	}
	return p.parseCreateIndex(c, replace)
}

func (p *parser) parseCreateIndex(c *SchemaCommand, replace bool) error {
	c.Kind = "RANGE"
	if !p.wordAt(0, "index") {
		c.Kind = strings.ToUpper(p.next().text)
	}
	if c.Kind == "BTREE" {
		return &versionedError{
			oldSyntax(p.sourceOffset(p.pos-1), "Invalid index type b-tree, use range, point or text index instead."), p.unexpected("a graph pattern"),
		}
	}
	p.pos++ // INDEX
	if p.wordAt(0, "on") && p.peekN(1).kind == tColon {
		p.pos++
		return &versionedError{
			oldSyntax(p.sourceOffset(p.pos-1), "Invalid create index syntax, use `CREATE INDEX FOR ...` instead."), p.unexpected("'IF NOT EXISTS' or 'FOR'"),
		}
	}
	if err := p.parseSchemaName(c, "a graph pattern, a parameter, an identifier, 'IF NOT EXISTS' or 'FOR'"); err != nil {
		return err
	}
	if err := p.parseIfNotExists(c); err != nil {
		return err
	}
	if !p.takeWords("for") {
		return p.unexpected("'IF NOT EXISTS' or 'FOR'")
	}
	variable, err := p.parseSchemaPattern(c)
	if err != nil {
		return err
	}
	if !p.takeWords("on") {
		return p.unexpected("'ON'")
	}
	switch c.Kind {
	case "LOOKUP":
		err = p.parseLookupFunction(c, variable)
	case "FULLTEXT":
		if !p.takeWords("each") {
			return p.unexpected("'EACH'")
		}
		c.Properties, err = p.parsePropertyList(c, variable, tLBracket, tRBracket, "'['", "',' or ']'")
	default:
		c.Properties, err = p.parseIndexedProperties(c, variable)
	}
	if err != nil {
		return err
	}
	if len(c.Properties) > 1 && (c.Kind == "TEXT" || c.Kind == "POINT" || c.Kind == "VECTOR") {
		indexes := "property " + strings.ToLower(c.Kind) + " indexes"
		c.wrongKind(errorAt(c.places.secondProperty, "42N16", []any{indexes}, "Only single "+indexes+" are supported"))
	}
	if c.Kind == "VECTOR" && p.wordAt(0, "with") {
		p.pos++
		if c.FilterProperties, err = p.parsePropertyList(c, variable, tLBracket, tRBracket, "'['", "',' or ']'"); err != nil {
			return err
		}
	}
	if err := p.parseSchemaOptions(c); err != nil {
		return err
	}
	if replace {
		c.rejectReplace("index", "index")
	}
	return p.endOfSchemaCommand(c)
}

func (p *parser) parseIfNotExists(c *SchemaCommand) error {
	switch {
	case p.takeWords("if", "not"):
		if !p.takeWords("exists") {
			return p.unexpected("'EXISTS'")
		}
		c.Conditional = true
	case p.takeWords("if"):
		return p.unexpected("'NOT EXISTS'")
	}
	return nil
}

func (p *parser) parseDropIndex(c *SchemaCommand) error {
	// The kind is an extension of GrafQLite.
	if kind := strings.ToUpper(p.peek().text); indexKinds[kind] && kind != "BTREE" && p.wordAt(1, "index") {
		c.Kind = kind
		p.pos++
	}
	if !p.takeWords("index") {
		return &versionedError{
			p.unexpected("'ALIAS', 'COMPOSITE', 'CONSTRAINT', 'DATABASE', 'INDEX', 'ROLE', 'SERVER' or 'USER'"),
			p.unexpected("'ALIAS', 'COMPOSITE', 'CONSTRAINT', 'DATABASE', 'INDEX', 'ROLE', 'AUTH RULE', 'SECRET', 'SERVER' or 'USER'"),
		}
	}
	if p.wordAt(0, "on") && p.peekN(1).kind == tColon {
		p.pos++
		return &versionedError{
			oldSyntax(p.sourceOffset(p.pos-1), "Indexes cannot be dropped by schema, please drop by name instead: DROP INDEX index_name. The index name can be found using SHOW INDEXES."),
			p.unexpected("'IF EXISTS' or <EOF>"),
		}
	}
	if !p.atName(0) && !p.at(tParam) {
		return p.unexpected("a parameter, an identifier or 'ON'")
	}
	return p.parseDroppedName(c)
}

// parseDroppedName reads the name and the rest of a command that drops it.
func (p *parser) parseDroppedName(c *SchemaCommand) error {
	if err := p.parseSchemaName(c, ""); err != nil {
		return err
	}
	if p.takeWords("if") {
		if !p.takeWords("exists") {
			return p.unexpected("'EXISTS'")
		}
		c.Conditional = true
	}
	return p.endOfSchemaCommand(c)
}

func (p *parser) endOfSchemaCommand(c *SchemaCommand) error {
	switch {
	case p.atEOF() || p.at(tSemi):
		return nil
	case c.Options != nil || c.Drop && c.Conditional:
		return p.unexpected("<EOF>")
	case c.Drop:
		return p.unexpected("'IF EXISTS' or <EOF>")
	case c.Kind == "TYPED":
		return p.unexpected(afterType)
	default:
		return p.unexpected("'OPTIONS' or <EOF>")
	}
}

// parseSchemaName reads the name of an index, if there is one. The words of the
// next clause can be a name too: CREATE INDEX for FOR (n:A) ON (n.b).
func (p *parser) parseSchemaName(c *SchemaCommand, expected string) error {
	switch {
	case p.at(tParam):
		c.NameParameter = p.next().text
	case !c.Drop && p.wordAt(0, "if") && p.wordAt(1, "not"), !c.Drop && p.wordAt(0, "for") && p.peekN(1).kind == tLParen:
	case p.atName(0):
		c.Name, c.Named = p.next().text, true
	default:
		return p.unexpected(expected)
	}
	return nil
}

// parseSchemaPattern reads (n:Label) or ()-[r:TYPE]-() and returns the variable.
func (p *parser) parseSchemaPattern(c *SchemaCommand) (variable string, err error) {
	c.places.pattern = p.sourceOffset(p.pos)
	if err := p.take(tLParen, "'('"); err != nil {
		return "", err
	}
	closing, expected := tRParen, "')'"
	if p.at(tRParen) {
		p.pos++
		c.Relationship = true
		closing, expected = tRBracket, "']'"
		if err := p.takeDash(tArrowL); err != nil {
			return "", err
		}
		if err := p.take(tLBracket, "'['"); err != nil {
			return "", err
		}
		variable, err = p.takeName("a variable name")
	} else {
		variable, err = p.takeName("a variable name or ')'")
	}
	if err != nil {
		return "", err
	}
	if c.Kind != "LOOKUP" {
		if err := p.take(tColon, "':'"); err != nil {
			return "", err
		}
		if err := p.parseSchemaTokens(c, expected); err != nil {
			return "", err
		}
	}
	if err := p.take(closing, expected); err != nil || !c.Relationship {
		return variable, err
	}
	if err := p.takeDash(tArrowR); err != nil {
		return "", err
	}
	if err := p.take(tLParen, "'('"); err != nil {
		return "", err
	}
	return variable, p.take(tRParen, "')'")
}

// takeDash moves past a dash that can have an arrow head.
func (p *parser) takeDash(arrow tokKind) error {
	if p.at(arrow) {
		p.pos++
		return nil
	}
	return p.take(tMinus, "'-'")
}

func (p *parser) parseSchemaTokens(c *SchemaCommand, closing string) error {
	kind := LabelToken
	if c.Relationship {
		kind = RelationshipTypeToken
	}
	for {
		name, err := p.takeToken(kind)
		if err != nil {
			return err
		}
		c.Tokens = append(c.Tokens, name)
		switch {
		case !p.at(tPipe) && c.Kind == "FULLTEXT" && !p.at(tRParen) && !p.at(tRBracket):
			return p.unexpected(closing + " or '|'")
		case !p.at(tPipe), c.Kind != "FULLTEXT" && c.Kind != "VECTOR":
			return nil
		}
		p.pos++
	}
}

// parseIndexedProperties reads n.a, (n.a) or (n.a, n.b).
func (p *parser) parseIndexedProperties(c *SchemaCommand, variable string) ([]string, error) {
	if p.at(tLParen) {
		return p.parsePropertyList(c, variable, tLParen, tRParen, "", "')' or ','")
	}
	if !p.atName(0) {
		return nil, p.unexpected("a variable name or '('")
	}
	property, err := p.parseSchemaProperty(c, variable)
	return []string{property}, err
}

func (p *parser) parsePropertyList(c *SchemaCommand, variable string, opening, closing tokKind, first, next string) ([]string, error) {
	if err := p.take(opening, first); err != nil {
		return nil, err
	}
	var properties []string
	for {
		if len(properties) == 1 {
			c.places.secondProperty, c.places.secondDot = p.sourceOffset(p.pos), p.sourceOffset(p.pos+1)
		}
		property, err := p.parseSchemaProperty(c, variable)
		if err != nil {
			return nil, err
		}
		properties = append(properties, property)
		if p.at(closing) {
			p.pos++
			return properties, nil
		}
		if err := p.take(tComma, next); err != nil {
			return nil, err
		}
	}
}

func (p *parser) parseSchemaProperty(c *SchemaCommand, variable string) (string, error) {
	if !p.atName(0) {
		return "", &versionedError{p.unexpected("an identifier"), p.unexpected("a variable name")}
	}
	at := p.sourceOffset(p.pos)
	name := p.next().text
	if err := p.take(tDot, "'.'"); err != nil {
		return "", err
	}
	if name != variable && c.unknownVariable == nil {
		c.unknownVariable = undefinedVariableAt(at, name)
	}
	return p.takeToken(PropertyToken)
}

// parseLookupFunction reads EACH labels(n) or [EACH] type(r).
func (p *parser) parseLookupFunction(c *SchemaCommand, variable string) error {
	if !p.takeWords("each") && !(c.Relationship && p.atName(0)) {
		return p.unexpected("'EACH'")
	}
	function, err := p.takeName("an identifier")
	if err != nil {
		return err
	}
	if err := p.take(tLParen, "'('"); err != nil {
		return err
	}
	at := p.sourceOffset(p.pos)
	argument, err := p.takeName("a variable name")
	if err != nil {
		return err
	}
	if err := p.take(tRParen, "')'"); err != nil {
		return err
	}
	entity, valid := "node", "labels"
	if c.Relationship {
		entity, valid = "relationship", "type"
	}
	if !strings.EqualFold(function, valid) {
		index := entity + " lookup index"
		err := errorAt(c.places.command, "22N04", []any{function + "()", "function in " + index, "'" + valid + "()'"},
			fmt.Sprintf("Failed to create %s: Function '%s' is not allowed, valid function is '%s'.", index, function, valid))
		return &versionedError{err, err}
	}
	if argument != variable {
		err := undefinedVariableAt(at, argument)
		return &versionedError{err, err}
	}
	return nil
}

func (p *parser) parseSchemaOptions(c *SchemaCommand) (err error) {
	c.places.options = p.sourceOffset(p.pos)
	if !p.takeWords("options") {
		return nil
	}
	if p.at(tParam) {
		c.Options = ParamExpr{Name: p.next().text}
		return nil
	}
	if !p.at(tLBrace) {
		return p.unexpected("a parameter or '{'")
	}
	if next := p.peekN(1).kind; next != tRBrace && next != tString && !p.atName(1) {
		p.pos++
		return p.unexpected("an identifier or '}'")
	}
	p.textKeys = true // an extension of GrafQLite
	defer func() { p.textKeys = false }()
	if c.Options, err = p.parseMapExpr(); err != nil {
		return err
	}
	if options, ok := c.Options.(MapExpr); ok {
		for _, name := range options.Keys {
			if !ValidOption(name, "5") {
				c.option.cypher5 = cmp.Or(c.option.cypher5, c.invalidOption(name, "5"))
			}
			if !ValidOption(name, "25") {
				c.option.cypher25 = cmp.Or(c.option.cypher25, c.invalidOption(name, "25"))
			}
		}
	}
	return nil
}
