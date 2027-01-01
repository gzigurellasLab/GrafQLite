package cypher

import (
	"slices"
	"strings"
)

// RoleCommand is a command that changes roles, or who has them.
type RoleCommand struct {
	Verb  string // CREATE, DROP, RENAME, GRANT or REVOKE
	Names []CommandText

	Replace     bool
	Immutable   bool
	Conditional bool         // IF [NOT] EXISTS
	Source      *CommandText // of AS COPY OF, nil without it
	NewName     CommandText

	// Targets are the users, or the auth rules, of GRANT and REVOKE.
	Targets   []CommandText
	AuthRules bool
}

// ParseRoleCommand reads a command that changes roles, without its prefix. The
// result is nil for any other query.
func ParseRoleCommand(query string) (*RoleCommand, error) {
	words := strings.Fields(query)
	if len(words) < 2 || !slices.Contains([]string{"CREATE", "DROP", "RENAME", "GRANT", "REVOKE"}, strings.ToUpper(words[0])) {
		return nil, nil
	}
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	p, c := newParser(query, toks), &RoleCommand{}
	switch {
	case p.takeWords("create", "or", "replace", "immutable", "role"):
		c.Verb, c.Replace, c.Immutable = "CREATE", true, true
	case p.takeWords("create", "or", "replace", "role"):
		c.Verb, c.Replace = "CREATE", true
	case p.takeWords("create", "immutable", "role"):
		c.Verb, c.Immutable = "CREATE", true
	case p.takeWords("create", "role"):
		c.Verb = "CREATE"
	case p.takeWords("drop", "role"):
		c.Verb = "DROP"
	case p.takeWords("rename", "role"):
		c.Verb = "RENAME"
	case p.takeWords("grant", "role"), p.takeWords("grant", "roles"):
		c.Verb = "GRANT"
	case p.takeWords("revoke", "role"), p.takeWords("revoke", "roles"):
		c.Verb = "REVOKE"
	}
	switch {
	case c.Verb == "", c.Verb == "CREATE" && p.at(tEq): // a path with the name role
		return nil, nil
	case (c.Verb == "GRANT" || c.Verb == "REVOKE") && p.wordAt(0, "management") && p.wordAt(1, "on"): // a privilege
		return nil, nil
	}
	if err := p.parseRoleCommand(c); err != nil {
		placeIn(err, query)
		return nil, syntaxError(err)
	}
	return c, nil
}

func (p *parser) parseRoleCommand(c *RoleCommand) (err error) {
	if c.Verb == "GRANT" || c.Verb == "REVOKE" {
		return p.parseRoleAssignment(c)
	}
	if c.Verb == "CREATE" && !c.Replace && !p.at(tParam) && !p.atName(0) {
		return p.wrongInput("a graph pattern", "a parameter", "an identifier")
	}
	name, err := p.userName()
	if err != nil {
		return err
	}
	c.Names = []CommandText{name}
	switch c.Verb {
	case "CREATE":
		return p.parseNewRole(c)
	case "DROP":
		if c.Conditional, err = p.takePhrase("IF", "EXISTS"); err != nil {
			return err
		}
		if !p.endsCommand() {
			if c.Conditional {
				return p.wrongInput("<EOF>")
			}
			return p.wrongInput("'IF EXISTS'", "<EOF>")
		}
		return nil
	}
	if c.Conditional, err = p.takePhrase("IF", "EXISTS"); err != nil {
		return err
	}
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

func (p *parser) parseNewRole(c *RoleCommand) (err error) {
	if c.Conditional, err = p.takePhrase("IF", "NOT", "EXISTS"); err != nil {
		return err
	}
	if c.Conditional && c.Replace {
		name := c.Names[0].text
		if parameter := c.Names[0].parameter; parameter != "" {
			name = "$" + parameter
		}
		return errorAt(p.sourceOffset(0), "42N14", []any{"OR REPLACE", "IF NOT EXISTS"},
			"Failed to create the specified role '"+name+"': cannot have both `OR REPLACE` and `IF NOT EXISTS`.")
	}
	isCopy, err := p.takePhrase("AS", "COPY", "OF")
	if err != nil {
		return err
	}
	if isCopy {
		source, err := p.userName()
		if err != nil {
			return err
		}
		if c.Source = &source; p.endsCommand() {
			return nil
		}
		return p.wrongInput("<EOF>")
	}
	switch {
	case p.endsCommand():
		return nil
	case c.Conditional || c.Replace:
		return p.wrongInput("'AS COPY OF'", "<EOF>")
	}
	return p.wrongInput("'IF NOT EXISTS'", "'AS COPY OF'", "<EOF>")
}

// parseRoleAssignment reads the roles and the users or auth rules of GRANT and
// REVOKE.
func (p *parser) parseRoleAssignment(c *RoleCommand) (err error) {
	if !p.at(tParam) && !p.atName(0) {
		return p.wrongInput("a parameter", "an identifier", "'MANAGEMENT'")
	}
	if c.Names, err = p.nameList(); err != nil {
		return err
	}
	preposition := "TO"
	if c.Verb == "REVOKE" {
		preposition = "FROM"
	}
	if !p.takeWords(strings.ToLower(preposition)) {
		return p.wrongInput("','", "'"+preposition+"'")
	}
	isName := func() bool { return p.endsCommand() || p.at(tComma) } // after the word
	switch {
	case p.takeWords("auth", "rule"), p.takeWords("auth", "rules"):
		c.AuthRules = true
	case p.takeEither("user"):
		if isName() {
			p.pos--
		}
	case !p.at(tParam) && !p.atName(0):
		return p.wrongInput("a parameter", "an identifier", "'AUTH'", "'USER'", "'USERS'")
	}
	auth := p.wordAt(0, "auth")
	if c.Targets, err = p.nameList(); err != nil || p.endsCommand() {
		return err
	}
	if auth && len(c.Targets) == 1 {
		return p.wrongInput("','", "'RULE'", "'RULES'", "<EOF>")
	}
	return p.wrongInput("','", "<EOF>")
}

func (p *parser) nameList() ([]CommandText, error) {
	var names []CommandText
	for {
		name, err := p.userName()
		if err != nil {
			return nil, err
		}
		if names = append(names, name); !p.at(tComma) {
			return names, nil
		}
		p.pos++
	}
}

// takePhrase reads words that belong together. After the first one, the others
// have to follow.
func (p *parser) takePhrase(words ...string) (bool, error) {
	if !p.wordAt(0, strings.ToLower(words[0])) {
		return false, nil
	}
	for i, word := range words {
		if !p.takeWords(strings.ToLower(word)) {
			return false, p.wrongInput("'" + strings.Join(words[i:], " ") + "'")
		}
	}
	return true, nil
}
