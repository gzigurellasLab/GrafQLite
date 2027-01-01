package cypher

import (
	"slices"
	"strings"
)

// AuthRuleCommand is a command that changes an auth rule.
type AuthRuleCommand struct {
	Verb string // CREATE, ALTER, DROP or RENAME
	Name CommandText

	Replace     bool
	Conditional bool // IF [NOT] EXISTS
	NewName     CommandText

	// Condition is the text of the expression, "" without SET CONDITION.
	Condition string
	Enabled   *bool
}

// ParseAuthRuleCommand reads a command that changes an auth rule, without its
// prefix. The result is nil for any other query.
func ParseAuthRuleCommand(query string) (*AuthRuleCommand, error) {
	words := strings.Fields(query)
	if len(words) < 2 || !slices.Contains([]string{"CREATE", "ALTER", "DROP", "RENAME"}, strings.ToUpper(words[0])) {
		return nil, nil
	}
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	p, c := newParser(query, toks), &AuthRuleCommand{}
	p.cypherVersion = "25"
	switch {
	case p.takeWords("create", "or", "replace", "auth"):
		c.Verb, c.Replace = "CREATE", true
	case p.takeWords("create", "auth", "rule"):
		c.Verb = "CREATE"
		p.pos--
	case p.takeWords("alter", "auth"):
		c.Verb = "ALTER"
	case p.takeWords("drop", "auth"):
		c.Verb = "DROP"
	case p.takeWords("rename", "auth"):
		c.Verb = "RENAME"
	default:
		return nil, nil
	}
	if err := p.parseAuthRuleCommand(c); err != nil {
		placeIn(err, query)
		return nil, syntaxError(err)
	}
	return c, nil
}

func (p *parser) parseAuthRuleCommand(c *AuthRuleCommand) (err error) {
	if !p.takeWords("rule") {
		return p.wrongInput("'RULE'")
	}
	if c.Name, err = p.userName(); err != nil {
		return err
	}
	words := []string{"IF", "EXISTS"}
	if c.Verb == "CREATE" {
		words = []string{"IF", "NOT", "EXISTS"}
	}
	if c.Conditional, err = p.takePhrase(words...); err != nil {
		return err
	}
	switch c.Verb {
	case "DROP":
		if p.endsCommand() {
			return nil
		}
		if c.Conditional {
			return p.wrongInput("<EOF>")
		}
		return p.wrongInput("'IF EXISTS'", "<EOF>")
	case "RENAME":
		if !p.takeWords("to") {
			if c.Conditional {
				return p.wrongInput("'TO'")
			}
			return p.wrongInput("'IF EXISTS'", "'TO'")
		}
		if c.NewName, err = p.userName(); err == nil && !p.endsCommand() {
			err = p.wrongInput("<EOF>")
		}
		return err
	}
	if c.Conditional && c.Replace {
		return errorAt(p.sourceOffset(0), "42N14", []any{"OR REPLACE", "IF NOT EXISTS"},
			"Failed to create the specified auth rule '"+c.Name.written()+"': cannot have both `OR REPLACE` and `IF NOT EXISTS`.")
	}
	return p.parseAuthRuleSettings(c)
}

// parseAuthRuleSettings reads SET CONDITION and SET ENABLED, in any order.
func (p *parser) parseAuthRuleSettings(c *AuthRuleCommand) error {
	if !p.wordAt(0, "set") {
		return p.wrongInput("'SET'")
	}
	for p.wordAt(0, "set") {
		at := p.sourceOffset(p.pos)
		p.pos++
		clause, err := p.expectOneOf("CONDITION", "ENABLED")
		if err != nil {
			return err
		}
		if clause == "CONDITION" && c.Condition != "" || clause == "ENABLED" && c.Enabled != nil {
			return errorAt(at, "42N19", []any{"SET " + clause}, "Duplicate SET "+clause+" clause")
		}
		if clause == "ENABLED" {
			value, err := p.expectOneOf("FALSE", "TRUE")
			if err != nil {
				return err
			}
			enabled := value == "TRUE"
			c.Enabled = &enabled
			if !p.endsCommand() && !p.wordAt(0, "set") {
				return p.wrongInput("'SET'", "<EOF>")
			}
			continue
		}
		start := p.peek().start
		if _, err := p.parseExpr(); err != nil {
			return err
		}
		c.Condition = p.src[start:p.toks[p.pos-1].end]
		if !p.endsCommand() && !p.wordAt(0, "set") {
			return p.wrongInput("an expression", "'SET'", "<EOF>")
		}
	}
	if c.Verb == "CREATE" && c.Condition == "" {
		return errorAt(0, "22N06", []any{"SET CONDITION"}, "Invalid input. 'SET CONDITION' needs to be specified.")
	}
	return nil
}

// written is the name as the command has it, without backticks.
func (t CommandText) written() string {
	if t.parameter != "" {
		return "$" + t.parameter
	}
	return t.text
}
