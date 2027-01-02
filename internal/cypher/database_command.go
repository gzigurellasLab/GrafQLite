package cypher

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// DatabaseCommand is CREATE, DROP, ALTER, START or STOP DATABASE.
type DatabaseCommand struct {
	Verb                            string // the first word
	Replace, Composite, Conditional bool
	Replica                         bool // CREATE REPLICA DATABASE
	Name                            CommandText
	Language                        string // 5, 25 or empty
	Access                          string // READ ONLY, READ WRITE or empty
	Removed                         []string
	Cascade                         bool   // CASCADE ALIASES
	Data                            string // DUMP, DESTROY or empty
	// Wait is the time limit of WAIT in seconds. It is nil without WAIT.
	Wait   *int64
	NoWait bool

	primaries, secondaries Expr
	options                Expr            // the map of CREATE
	set                    map[string]Expr // the options of ALTER
}

const defaultDatabaseWait = 300

// ParseDatabaseCommand reads a command that changes databases, without its
// prefix. The result is nil for any other query.
func ParseDatabaseCommand(query string) (*DatabaseCommand, error) {
	words := strings.Fields(query)
	if len(words) < 2 || !slices.Contains([]string{"CREATE", "DROP", "ALTER", "START", "STOP"}, strings.ToUpper(words[0])) {
		return nil, nil
	}
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	p, c := newParser(query, toks), &DatabaseCommand{}
	verb := p.next().text
	c.Verb = strings.ToUpper(verb)
	c.Replace = c.Verb == "CREATE" && p.takeWords("or", "replace")
	c.Composite = (c.Verb == "CREATE" || c.Verb == "DROP") && p.takeWords("composite")
	c.Replica = c.Verb == "CREATE" && !c.Replace && !c.Composite && p.takeWords("replica")
	if !p.takeWords("database") || p.at(tEq) { // = follows the name of a path
		return nil, nil
	}
	if err := p.parseDatabaseCommand(c); err != nil {
		placeIn(err, query)
		return nil, syntaxError(err)
	}
	return c, nil
}

func (p *parser) parseDatabaseCommand(c *DatabaseCommand) (err error) {
	if !p.at(tParam) && !p.atName(0) {
		return p.wrongInput("a database name", "a parameter")
	}
	if c.Name, err = p.commandName(); err != nil {
		return err
	}
	c.Name.of = ""
	if c.Name.parameter == "" {
		p.follow("a database name") // another part
	}
	switch c.Verb {
	case "CREATE":
		err = p.parseNewDatabase(c)
	case "DROP":
		err = p.parseDroppedDatabase(c)
	case "ALTER":
		err = p.parseDatabaseChanges(c)
	}
	if err != nil {
		return err
	}
	if p.takeWords("nowait") {
		c.NoWait = true
	} else if p.takeWords("wait") {
		if err := p.parseWaitTime(c); err != nil {
			return err
		}
	} else {
		p.follow("'NOWAIT'", "'WAIT'")
	}
	if !p.endsCommand() {
		return p.wrongInput("<EOF>")
	}
	return nil
}

func (p *parser) parseWaitTime(c *DatabaseCommand) error {
	c.Wait = new(int64(defaultDatabaseWait))
	if !p.at(tNumber) {
		p.follow("an integer value")
		return nil
	}
	seconds, isInteger := p.peek().val.(int64)
	if !isInteger {
		return p.wrongInput("an integer value", "<EOF>")
	}
	p.pos++
	c.Wait = &seconds
	if !p.takeWords("sec") && !p.takeEither("second") {
		p.follow("'SEC'", "'SECOND'", "'SECONDS'")
	}
	return nil
}

func (p *parser) parseNewDatabase(c *DatabaseCommand) error {
	if p.takeWords("if") {
		if !p.takeWords("not", "exists") {
			return p.wrongInput("'NOT EXISTS'")
		}
		if c.Conditional = true; c.Replace {
			kind := "database"
			if c.Composite {
				kind = "composite database"
			}
			return errorAt(p.sourceOffset(0), "42N14", []any{"OR REPLACE", "IF NOT EXISTS"},
				fmt.Sprintf("Failed to create the specified %s '%s': cannot have both `OR REPLACE` and `IF NOT EXISTS`.", kind, c.Name.text))
		}
	} else {
		p.follow("'IF NOT EXISTS'")
	}
	// Neo4j has these clauses in this order only.
	for {
		set := p.takeWords("set")
		var next []string
		if c.Language == "" {
			next = append(next, "'DEFAULT LANGUAGE CYPHER'")
		}
		hasTopology := c.HasTopology()
		if !c.Composite && !hasTopology {
			next = append(next, "'TOPOLOGY'")
		}
		var err error
		switch {
		case c.Language == "" && p.wordAt(0, "default"):
			err = p.parseDefaultLanguage(c)
		case !c.Composite && !hasTopology && p.takeWords("topology"):
			err = p.parseTopology(c)
		case set:
			return p.wrongInput(next...)
		case c.options == nil && p.takeWords("options"):
			if !p.at(tLBrace) && !p.at(tParam) {
				return p.wrongInput("a parameter", "'{'")
			}
			c.options, err = p.parseExpr()
		default:
			if c.options != nil {
				return nil
			}
			if p.follow("'OPTIONS'"); hasTopology {
				return nil
			}
			p.follow(append(next, "'SET'")...)
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (p *parser) parseDefaultLanguage(c *DatabaseCommand) error {
	p.pos++
	if !p.takeWords("language", "cypher") {
		return p.wrongInput("'LANGUAGE CYPHER'")
	}
	version := p.peek().text
	if !p.at(tNumber) {
		return p.wrongInput("an integer value")
	}
	if version != "5" && version != "25" {
		return errorAt(p.sourceOffset(p.pos), "22N04", []any{version, "Cypher version", "'CYPHER 5' or 'CYPHER 25'"},
			fmt.Sprintf("Invalid Cypher version '%s'. Valid Cypher versions are: 5, 25", version))
	}
	p.pos++
	c.Language = version
	return nil
}

// parseTopology reads the numbers of copies, which come in any order.
func (p *parser) parseTopology(c *DatabaseCommand) error {
	for p.at(tNumber) || p.at(tParam) || c.primaries == nil && c.secondaries == nil {
		if _, isInteger := p.peek().val.(int64); !p.at(tParam) && !isInteger {
			return p.wrongInput("a parameter", "an integer value")
		}
		count, err := p.parsePrimary()
		if err != nil {
			return err
		}
		at := p.sourceOffset(p.pos - 1)
		word, err := p.expectOneOf("PRIMARIES", "PRIMARY", "SECONDARIES", "SECONDARY")
		if err != nil {
			return err
		}
		copies, kind := &c.primaries, "PRIMARY"
		if strings.HasPrefix(word, "SECONDAR") {
			copies, kind = &c.secondaries, "SECONDARY"
		}
		if *copies != nil {
			return errorAt(at, "42N19", []any{kind}, "Duplicate "+kind+" clause")
		}
		*copies = count
	}
	p.follow("a parameter", "an integer value")
	if literal, isLiteral := c.primaries.(LitExpr); isLiteral && literal.Val == int64(0) {
		secondaries := ""
		if literal, isLiteral := c.secondaries.(LitExpr); isLiteral {
			secondaries = fmt.Sprintf(" %v SECONDARIES", literal.Val)
		}
		return statusAt(p.sourceOffset(0), fmt.Sprintf("Failed to %s DATABASE with `TOPOLOGY 0 PRIMARIES%s`, PRIMARY must be greater than 0.", c.Verb, secondaries), "22003", 0)
	}
	return nil
}

func (p *parser) parseDroppedDatabase(c *DatabaseCommand) error {
	if p.takeWords("if") {
		if !p.takeWords("exists") {
			return p.wrongInput("'EXISTS'")
		}
		c.Conditional = true
	} else {
		p.follow("'IF EXISTS'")
	}
	if p.takeWords("cascade") {
		if !p.takeWords("alias") && !p.takeWords("aliases") {
			return p.wrongInput("'ALIAS'", "'ALIASES'")
		}
		c.Cascade = true
	} else if !p.takeWords("restrict") {
		p.follow("'CASCADE'", "'RESTRICT'")
	}
	for _, action := range []string{"DUMP", "DESTROY"} {
		if c.Data == "" && p.takeWords(action) {
			c.Data = action
			p.takeWords("data") // can be left out as an extension
		}
	}
	if c.Data == "" {
		p.follow("'DESTROY'", "'DUMP'")
	}
	return nil
}

func (p *parser) parseDatabaseChanges(c *DatabaseCommand) error {
	if p.takeWords("if") {
		if !p.takeWords("exists") {
			return p.wrongInput("'EXISTS'")
		}
		c.Conditional = true
	} else {
		p.follow("'IF EXISTS'")
	}
	if !p.wordAt(0, "set") && !p.wordAt(0, "remove") {
		return p.wrongInput("'REMOVE OPTION'", "'SET'")
	}
	if p.wordAt(0, "remove") {
		for p.takeWords("remove") {
			if err := p.expectWord("OPTION"); err != nil {
				return err
			}
			option, err := p.takeName("an identifier")
			if err != nil {
				return err
			}
			if slices.Contains(c.Removed, option) {
				return duplicateDatabaseClause(p.sourceOffset(p.pos-1), "'REMOVE OPTION "+option+"'")
			}
			c.Removed = append(c.Removed, option)
		}
		p.follow("'REMOVE OPTION'")
		return nil
	}
	for p.takeWords("set") {
		if err := p.parseDatabaseChange(c); err != nil {
			return err
		}
	}
	p.follow("'SET'")
	return nil
}

func duplicateDatabaseClause(at sourceOffset, clause string) error {
	return errorAt(at, "42N19", []any{clause}, "Duplicate "+clause+" clause")
}

// parseDatabaseChange reads what follows SET.
func (p *parser) parseDatabaseChange(c *DatabaseCommand) error {
	at := p.sourceOffset(p.pos)
	switch {
	case p.takeWords("access"):
		if c.Access != "" {
			return duplicateDatabaseClause(at, "ACCESS")
		}
		if err := p.expectWord("READ"); err != nil {
			return err
		}
		mode, err := p.expectOneOf("ONLY", "WRITE")
		c.Access = "READ " + mode
		return err
	case p.takeWords("topology"):
		if c.HasTopology() {
			return duplicateDatabaseClause(at, "TOPOLOGY")
		}
		return p.parseTopology(c)
	case p.wordAt(0, "default"):
		if c.Language != "" {
			return duplicateDatabaseClause(at, "DEFAULT LANGUAGE")
		}
		return p.parseDefaultLanguage(c)
	case p.takeWords("option"):
		option, err := p.takeName("an identifier")
		if err != nil {
			return err
		}
		if c.set[option] != nil {
			return duplicateDatabaseClause(at, "'SET OPTION "+option+"'")
		}
		value, err := p.parseExpr()
		if c.set == nil {
			c.set = map[string]Expr{}
		}
		c.set[option] = value
		return err
	}
	return p.wrongInput("'DEFAULT LANGUAGE CYPHER'", "'OPTION'", "'ACCESS READ'", "'TOPOLOGY'")
}

// Topology returns the numbers of copies of the database, -1 for one that the
// command does not give.
func (c *DatabaseCommand) Topology(params Params) (primaries, secondaries int, err error) {
	if primaries, err = copiesOf(c.primaries, params); err == nil {
		secondaries, err = copiesOf(c.secondaries, params)
	}
	return primaries, secondaries, err
}

func copiesOf(expression Expr, params Params) (int, error) {
	if expression == nil {
		return -1, nil
	}
	value, err := commandValue(expression, params)
	if err != nil {
		return 0, err
	}
	count, isInteger := value.(int64)
	if parameter, isParameter := expression.(ParamExpr); !isInteger && isParameter {
		return 0, typeError("Expected parameter $%s to have type Integer but was %s", parameter.Name, valueTypeName(value))
	}
	if count < 0 {
		return 0, argumentError("The number of copies of a database cannot be %d.", count)
	}
	return int(count), nil
}

// Options returns the options that CREATE or ALTER sets, or nil without any.
func (c *DatabaseCommand) Options(params Params) (map[string]any, error) {
	if c.options != nil {
		value, typed, err := commandValues(c.options, params)
		if err != nil {
			return nil, err
		}
		options, isMap := value.(map[string]any)
		if !isMap {
			return nil, errors.New("OPTIONS must be a map")
		}
		options = maps.Clone(options)
		if typed, isMap := typed.(map[string]any); isMap {
			for name, value := range typed {
				if at, isTime := value.(DateTimeValue); isTime {
					options[name] = at
				}
			}
		}
		return options, nil
	}
	if c.set == nil {
		return nil, nil
	}
	options := make(map[string]any, len(c.set))
	for option, expression := range c.set {
		value, err := commandValue(expression, params)
		if err != nil {
			return nil, err
		}
		options[option] = value
	}
	return options, nil
}

// HasTopology reports whether the command sets numbers of copies.
func (c *DatabaseCommand) HasTopology() bool { return c.primaries != nil || c.secondaries != nil }

// ChangesOptions reports whether ALTER sets or removes options.
func (c *DatabaseCommand) ChangesOptions() bool { return c.set != nil || c.Removed != nil }
