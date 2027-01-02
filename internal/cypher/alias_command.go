package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// AliasCommand is CREATE ALIAS, ALTER ALIAS or DROP ALIAS.
type AliasCommand struct {
	Verb                 string // CREATE, ALTER or DROP
	Replace, Conditional bool
	Name                 CommandText
	// These are nil if the command does not name them.
	Target, URL, User, Password *CommandText
	OIDC                        bool
	Language                    string
	driver, properties          Expr
}

// CommandText is a text in a command, or the name of the parameter with it.
type CommandText struct {
	text, parameter string
	of              string // what the text is, for errors
}

// Parameter returns the name of the parameter with the text, or "".
func (t CommandText) Parameter() string { return t.parameter }

// Value returns the text, if necessary from the parameters.
func (t CommandText) Value(params Params) (string, error) {
	if t.parameter == "" {
		return t.text, nil
	}
	value, given := params[t.parameter]
	if !given || value == nil && t.of != "" || strings.HasPrefix(t.parameter, "__gql.") {
		return "", NewMissingParameterError(params, t.parameter)
	}
	text, isText := value.(string)
	if !isText { // the message has no value, because it can be a password
		shown, kind := literalText(value), ValueText(value)
		if t.of != "" {
			shown = "******"
			if at := strings.IndexAny(kind, "({"); at > 0 {
				kind = kind[:at]
			}
		}
		status := gqlstatus.New("42N51", t.parameter)
		status.Because("22G03").Cause.Because("22N27", shown, "$`"+t.parameter+"`", "STRING")
		return "", &describedError{typeError("Expected %sparameter $%s to have type String but was %s", t.of, t.parameter, kind), status}
	}
	return text, nil
}

// IsRemote reports whether the command gives settings of a remote alias.
func (c *AliasCommand) IsRemote() bool {
	return c.URL != nil || c.User != nil || c.Password != nil || c.OIDC || c.driver != nil || c.Language != ""
}

// Driver returns the DRIVER settings, or nil without them.
func (c *AliasCommand) Driver(params Params) (map[string]any, error) {
	return commandMap("DRIVER", c.driver, params)
}

// Properties returns the PROPERTIES, or nil without them.
func (c *AliasCommand) Properties(params Params) (map[string]any, error) {
	return commandMap("PROPERTIES", c.properties, params)
}

func commandMap(name string, expression Expr, params Params) (map[string]any, error) {
	if expression == nil {
		return nil, nil
	}
	value, err := commandValue(expression, params)
	if err != nil {
		return nil, err
	}
	values, isMap := value.(map[string]any)
	if !isMap {
		return nil, fmt.Errorf("%s must be a map", name)
	}
	return values, nil
}

// ParseAliasCommand reads a command about an alias, without its prefix. The
// result is nil for any other query.
func ParseAliasCommand(query string) (*AliasCommand, error) {
	words := strings.Fields(query)
	if len(words) < 2 || !strings.EqualFold(words[1], "ALIAS") && (len(words) < 4 || !strings.EqualFold(words[3], "ALIAS")) {
		return nil, nil
	}
	toks, err := lex(query)
	if err != nil {
		return nil, err
	}
	p, c := newParser(query, toks), &AliasCommand{}
	for _, verb := range []string{"CREATE", "ALTER", "DROP"} {
		if p.takeWords(verb) {
			c.Verb = verb
			break
		}
	}
	c.Replace = c.Verb == "CREATE" && p.takeWords("or", "replace")
	if c.Verb == "" || !p.takeWords("alias") {
		return nil, nil
	}
	if err := p.parseAliasCommand(c); err != nil {
		return nil, syntaxError(err)
	}
	return c, nil
}

func (p *parser) aliasName() (CommandText, error) {
	if p.atEOF() {
		return CommandText{}, p.wrongInput("a database name", "a parameter")
	}
	return p.commandName()
}

func (p *parser) parseAliasCommand(c *AliasCommand) (err error) {
	if c.Name, err = p.aliasName(); err != nil {
		return err
	}
	switch {
	case c.Verb == "CREATE":
		c.Conditional = p.takeWords("if", "not", "exists")
		if c.Conditional && c.Replace {
			return argumentError("Failed to create the specified database alias '%s': cannot have both `OR REPLACE` and `IF NOT EXISTS`.", c.Name.text)
		}
		if err := p.expectWord("FOR"); err != nil {
			return err
		}
		if err := p.expectWord("DATABASE"); err != nil {
			return err
		}
		if c.Target, err = pointer(p.aliasName()); err != nil {
			return err
		}
		if p.takeWords("at") {
			if err := p.parseAliasConnection(c); err != nil {
				return err
			}
		}
	case c.Verb == "ALTER":
		c.Conditional = p.takeWords("if", "exists")
		if err := p.expectWord("SET"); err != nil {
			return err
		}
		if err := p.expectWord("DATABASE"); err != nil {
			return err
		}
	default:
		c.Conditional = p.takeWords("if", "exists")
		if p.takeWords("for") { // FOR DATABASE can be left out as an extension
			if err := p.expectWord("DATABASE"); err != nil {
				return err
			}
		}
	}
	changes := 0
	for c.Verb != "DROP" && !p.atEOF() && !p.at(tSemi) {
		if err := p.parseAliasSetting(c); err != nil {
			return err
		}
		changes++
	}
	if c.Verb == "ALTER" && changes == 0 {
		return p.wrongInput("'DEFAULT LANGUAGE CYPHER'", "'DRIVER'", "'PASSWORD'", "'PROPERTIES'", "'TARGET'", "'USER'")
	}
	if p.at(tSemi) {
		p.pos++
	}
	if !p.atEOF() {
		return p.wrongInput("<EOF>")
	}
	return nil
}

// parseAliasConnection reads what follows AT.
func (p *parser) parseAliasConnection(c *AliasCommand) (err error) {
	if c.URL, err = pointer(p.commandString()); err != nil {
		return err
	}
	if p.takeWords("oidc", "credential", "forwarding") {
		c.OIDC = true
		return nil
	}
	if err := p.expectWord("USER", "OIDC CREDENTIAL FORWARDING"); err != nil {
		return err
	}
	if c.User, err = pointer(p.commandName()); err != nil {
		return err
	}
	if err := p.expectWord("PASSWORD"); err != nil {
		return err
	}
	c.Password, err = pointer(p.commandString())
	return err
}

// parseAliasSetting reads one of the settings, which come in any order.
func (p *parser) parseAliasSetting(c *AliasCommand) (err error) {
	altered := c.Verb == "ALTER"
	isRemote := altered || c.URL != nil
	switch {
	case altered && c.Target == nil && p.takeWords("target"):
		if c.Target, err = pointer(p.commandName()); err == nil && p.takeWords("at") {
			c.URL, err = pointer(p.commandString())
		}
	case altered && c.User == nil && p.takeWords("user"):
		c.User, err = pointer(p.commandName())
	case altered && c.Password == nil && p.takeWords("password"):
		c.Password, err = pointer(p.commandString())
	case isRemote && c.driver == nil && p.takeWords("driver"):
		c.driver, err = p.commandMapExpression()
	case isRemote && c.Language == "" && p.takeWords("default", "language", "cypher"):
		if text := p.peek().text; text != "5" && text != "25" {
			return p.wrongInput("'5'", "'25'")
		}
		c.Language = p.next().text
	case c.properties == nil && p.takeWords("properties"):
		c.properties, err = p.commandMapExpression()
	default:
		return p.wrongInput("'PROPERTIES'", "<EOF>")
	}
	return err
}

func (p *parser) commandMapExpression() (Expr, error) {
	if !p.at(tLBrace) && !p.at(tParam) {
		return nil, p.wrongInput("a parameter", "'{'")
	}
	return p.parsePrimary()
}

// commandName reads a name, which can have parts, or a parameter.
func (p *parser) commandName() (CommandText, error) {
	if p.at(tParam) {
		return CommandText{parameter: p.next().text}, nil
	}
	if !p.atName(0) {
		return CommandText{}, p.wrongInput("a parameter", "an identifier")
	}
	name := p.next().text
	for p.at(tDot) && p.atName(1) {
		p.pos++
		name += "." + p.next().text
	}
	return CommandText{text: name}, nil
}

// commandString reads a text between quotes, or a parameter. A doubled quote
// stands for one, as an extension.
func (p *parser) commandString() (CommandText, error) {
	if p.at(tParam) {
		return CommandText{parameter: p.next().text}, nil
	}
	if !p.at(tString) {
		return CommandText{}, p.wrongInput("a parameter", "a string")
	}
	first := p.next()
	text, quote, end := first.val.(string), p.src[first.start], first.end
	for p.at(tString) && p.peek().start == end && p.src[end] == quote {
		next := p.next()
		text, end = text+string(quote)+next.val.(string), next.end
	}
	return CommandText{text: text}, nil
}

func pointer[T any](value T, err error) (*T, error) { return &value, err }

// ShowAliasesCommand is SHOW ALIASES, for one alias if Name is not nil. Rest
// has the clauses after it.
type ShowAliasesCommand struct {
	Name *CommandText
	Rest string
}

// ParseShowAliases reads SHOW ALIASES, without its prefix. The result is nil
// for any other query.
func ParseShowAliases(query string) (*ShowAliasesCommand, error) {
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	p, c := newParser(query, toks), &ShowAliasesCommand{}
	if !p.takeWords("show", "aliases") && !p.takeWords("show", "alias") {
		return nil, nil
	}
	forDatabase := func() bool {
		return p.takeWords("for", "database") || p.takeWords("for", "databases")
	}
	ends := func() bool {
		return p.atEOF() || p.at(tSemi) || p.wordAt(0, "yield") || p.wordAt(0, "where")
	}
	if !forDatabase() && !ends() { // FOR DATABASE can be left out as an extension
		if c.Name, err = pointer(p.commandName()); err != nil {
			return nil, syntaxError(err)
		}
		forDatabase()
	}
	if !ends() {
		return nil, syntaxError(p.wrongInput("'WHERE'", "'YIELD'", "<EOF>"))
	}
	c.Rest = p.restOfCommand()
	return c, nil
}
