package cypher

import (
	"fmt"
	"strings"
)

// SchemaCommand is a parsed command that creates or drops an index. The
// database runs it. It is the only clause of its query, apart from USE.
type SchemaCommand struct {
	Drop bool
	// Kind is the type of the index, such as RANGE. DROP does not name it.
	Kind string
	// A command without a name has neither Name nor NameParameter.
	Name          string
	Named         bool
	NameParameter string
	// Conditional marks IF NOT EXISTS, or IF EXISTS for DROP.
	Conditional  bool
	Relationship bool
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
func (c *SchemaCommand) Subject(inSyntax bool) string {
	kind, entity := strings.ToLower(c.Kind), "node"
	if c.Relationship {
		entity = "relationship"
	}
	switch {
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
	return fmt.Errorf("cypher: Failed to create %s: Invalid option provided, valid options are `indexProvider` and `indexConfig`.", c.Subject(inSyntax))
}

// ValidOption reports whether the version has the option.
func ValidOption(name, version string) bool {
	return strings.EqualFold(name, "indexConfig") || version != "25" && strings.EqualFold(name, "indexProvider")
}

var indexKinds = map[string]bool{
	"RANGE": true, "TEXT": true, "POINT": true, "LOOKUP": true, "FULLTEXT": true, "VECTOR": true,
	"BTREE": true, // which Neo4j 5 has removed
}

// atIndexCommand reports whether CREATE or DROP INDEX starts here. In
// CREATE INDEX = (n), INDEX is the name of a path.
func (p *parser) atIndexCommand() bool {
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
	return p.wordAt(next, "index") && p.peekN(next+1).kind != tEq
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
func (p *parser) unexpected(expected string) error {
	t := p.peek()
	text := ""
	if t.kind != tEOF {
		text = p.src[t.start:t.end]
	}
	return fmt.Errorf("cypher: Invalid input '%s': expected %s", text, expected)
}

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

func (p *parser) takeToken() (string, error) {
	name, err := p.takeName("an identifier")
	if err == nil && !validTokenName(name) {
		err = &TokenNameError{name}
	}
	return name, err
}

// versionedError is an error of a schema command that each version words in its
// own way, or that only one version has.
type versionedError struct{ cypher5, cypher25 error }

func (e *versionedError) Error() string { return e.cypher5.Error() }

func (p *parser) parseIndexCommand() (Clause, error) {
	clause, err := p.readIndexCommand()
	if versioned, ok := err.(*versionedError); ok {
		// The analysis of the query knows the version and reports the error.
		p.pos = len(p.toks) - 1
		return &SchemaCommand{invalidInCypher5: versioned.cypher5, invalidInCypher25: versioned.cypher25}, nil
	}
	return clause, err
}

func (p *parser) readIndexCommand() (Clause, error) {
	if p.takeWords("drop") {
		return p.parseDropIndex()
	}
	p.pos++ // CREATE
	c := &SchemaCommand{Kind: "RANGE"}
	replace := p.takeWords("or", "replace")
	if !p.wordAt(0, "index") {
		c.Kind = strings.ToUpper(p.next().text)
	}
	if c.Kind == "BTREE" {
		return nil, &versionedError{
			fmt.Errorf("cypher: Invalid index type b-tree, use range, point or text index instead."), p.unexpected("a graph pattern"),
		}
	}
	p.pos++ // INDEX
	if p.wordAt(0, "on") && p.peekN(1).kind == tColon {
		p.pos++
		return nil, &versionedError{
			fmt.Errorf("cypher: Invalid create index syntax, use `CREATE INDEX FOR ...` instead."), p.unexpected("'IF NOT EXISTS' or 'FOR'"),
		}
	}
	if err := p.parseSchemaName(c, "a graph pattern, a parameter, an identifier, 'IF NOT EXISTS' or 'FOR'"); err != nil {
		return nil, err
	}
	switch {
	case p.takeWords("if", "not"):
		if !p.takeWords("exists") {
			return nil, p.unexpected("'EXISTS'")
		}
		c.Conditional = true
	case p.takeWords("if"):
		return nil, p.unexpected("'NOT EXISTS'")
	}
	if !p.takeWords("for") {
		return nil, p.unexpected("'IF NOT EXISTS' or 'FOR'")
	}
	variable, err := p.parseSchemaPattern(c)
	if err != nil {
		return nil, err
	}
	if !p.takeWords("on") {
		return nil, p.unexpected("'ON'")
	}
	switch c.Kind {
	case "LOOKUP":
		err = p.parseLookupFunction(c, variable)
	case "FULLTEXT":
		if !p.takeWords("each") {
			return nil, p.unexpected("'EACH'")
		}
		c.Properties, err = p.parsePropertyList(variable, tLBracket, tRBracket, "'['", "',' or ']'")
	default:
		c.Properties, err = p.parseIndexedProperties(variable)
	}
	if err != nil {
		return nil, err
	}
	if len(c.Properties) > 1 && (c.Kind == "TEXT" || c.Kind == "POINT" || c.Kind == "VECTOR") {
		return nil, fmt.Errorf("cypher: Only single property %s indexes are supported", strings.ToLower(c.Kind))
	}
	if c.Kind == "VECTOR" && p.wordAt(0, "with") {
		c.rejectInCypher5(p.unexpected("'OPTIONS' or <EOF>"))
		p.pos++
		if c.FilterProperties, err = p.parsePropertyList(variable, tLBracket, tRBracket, "'['", "',' or ']'"); err != nil {
			return nil, &versionedError{c.invalidInCypher5, err}
		}
	}
	if err := p.parseSchemaOptions(c); err != nil {
		return nil, err
	}
	if replace {
		return nil, fmt.Errorf("cypher: Failed to create index: `OR REPLACE` cannot be used together with this command.")
	}
	return c, p.endOfSchemaCommand(c)
}

func (p *parser) parseDropIndex() (Clause, error) {
	if !p.takeWords("index") {
		return nil, &versionedError{
			p.unexpected("'ALIAS', 'COMPOSITE', 'CONSTRAINT', 'DATABASE', 'INDEX', 'ROLE', 'SERVER' or 'USER'"),
			p.unexpected("'ALIAS', 'COMPOSITE', 'CONSTRAINT', 'DATABASE', 'INDEX', 'ROLE', 'AUTH RULE', 'SECRET', 'SERVER' or 'USER'"),
		}
	}
	c := &SchemaCommand{Drop: true}
	if p.wordAt(0, "on") && p.peekN(1).kind == tColon {
		p.pos++
		return nil, &versionedError{
			fmt.Errorf("cypher: Indexes cannot be dropped by schema, please drop by name instead: DROP INDEX index_name. The index name can be found using SHOW INDEXES."),
			p.unexpected("'IF EXISTS' or <EOF>"),
		}
	}
	if !p.atName(0) && !p.at(tParam) {
		return nil, p.unexpected("a parameter, an identifier or 'ON'")
	}
	if err := p.parseSchemaName(c, ""); err != nil {
		return nil, err
	}
	if p.takeWords("if") {
		if !p.takeWords("exists") {
			return nil, p.unexpected("'EXISTS'")
		}
		c.Conditional = true
	}
	return c, p.endOfSchemaCommand(c)
}

func (p *parser) endOfSchemaCommand(c *SchemaCommand) error {
	switch {
	case p.atEOF() || p.at(tSemi):
		return nil
	case c.Options != nil || c.Drop && c.Conditional:
		return p.unexpected("<EOF>")
	case c.Drop:
		return p.unexpected("'IF EXISTS' or <EOF>")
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
	for {
		name, err := p.takeToken()
		if err != nil {
			return err
		}
		c.Tokens = append(c.Tokens, name)
		switch {
		case !p.at(tPipe) && c.Kind == "FULLTEXT" && !p.at(tRParen) && !p.at(tRBracket):
			return p.unexpected(closing + " or '|'")
		case !p.at(tPipe), c.Kind != "FULLTEXT" && c.Kind != "VECTOR":
			return nil
		case c.Kind == "VECTOR":
			c.rejectInCypher5(p.unexpected(closing))
		}
		p.pos++
	}
}

func (c *SchemaCommand) rejectInCypher5(err error) {
	if c.invalidInCypher5 == nil {
		c.invalidInCypher5 = err
	}
}

// parseIndexedProperties reads n.a, (n.a) or (n.a, n.b).
func (p *parser) parseIndexedProperties(variable string) ([]string, error) {
	if p.at(tLParen) {
		return p.parsePropertyList(variable, tLParen, tRParen, "", "')' or ','")
	}
	if !p.atName(0) {
		return nil, p.unexpected("a variable name or '('")
	}
	property, err := p.parseSchemaProperty(variable)
	return []string{property}, err
}

func (p *parser) parsePropertyList(variable string, opening, closing tokKind, first, next string) ([]string, error) {
	if err := p.take(opening, first); err != nil {
		return nil, err
	}
	var properties []string
	for {
		property, err := p.parseSchemaProperty(variable)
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

func (p *parser) parseSchemaProperty(variable string) (string, error) {
	if !p.atName(0) {
		return "", &versionedError{p.unexpected("an identifier"), p.unexpected("a variable name")}
	}
	name := p.next().text
	if err := p.take(tDot, "'.'"); err != nil {
		return "", err
	}
	if name != variable {
		return "", fmt.Errorf("cypher: Variable `%s` not defined", name)
	}
	return p.takeToken()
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
		return fmt.Errorf("cypher: Failed to create %s lookup index: Function '%s' is not allowed, valid function is '%s'.", entity, function, valid)
	}
	if argument != variable {
		return fmt.Errorf("cypher: Variable `%s` not defined", argument)
	}
	return nil
}

func (p *parser) parseSchemaOptions(c *SchemaCommand) (err error) {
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
	if next := p.peekN(1); next.kind != tRBrace && !p.atName(1) {
		p.pos++
		return p.unexpected("an identifier or '}'")
	}
	if c.Options, err = p.parseMapExpr(); err != nil {
		return err
	}
	if options, ok := c.Options.(MapExpr); ok {
		for _, name := range options.Keys {
			if !ValidOption(name, "5") && c.invalidInCypher5 == nil {
				c.invalidInCypher5 = c.InvalidOption(name, "5", true)
			}
			if !ValidOption(name, "25") && c.invalidInCypher25 == nil {
				c.invalidInCypher25 = c.InvalidOption(name, "25", true)
			}
		}
	}
	return nil
}
