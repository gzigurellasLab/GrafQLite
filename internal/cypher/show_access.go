package cypher

import "slices"

// ShowAccessCommand is a SHOW command about who can do what: users, roles,
// auth rules and privileges.
type ShowAccessCommand struct {
	Table string // USERS, CURRENT USER, ROLES, AUTH RULES, PRIVILEGES or SUPPORTED PRIVILEGES
	// Of is whose privileges the command shows: USERS, ROLES or AUTH RULES. It
	// is empty for all of them. Without Names it is the current user.
	Of        string
	Names     []CommandText
	Populated bool // POPULATED ROLES
	// These are WITH USERS, WITH AUTH RULES and WITH AUTH.
	WithUsers, WithAuthRules, WithAuth bool
	AsCommands, AsRevokeCommands       bool
	Rest                               string // from YIELD or WHERE on
}

// ParseShowAccess reads a SHOW command about users, roles, auth rules or
// privileges, without its prefix. The result is nil for any other query.
func ParseShowAccess(query string) (*ShowAccessCommand, error) {
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	p, c := newParser(query, toks), &ShowAccessCommand{}
	if !p.takeWords("show") || !p.takeAccessTable(c) {
		return nil, nil
	}
	if err := p.parseShowAccess(c); err != nil {
		return nil, syntaxError(err)
	}
	c.Rest = p.restOfCommand()
	return c, nil
}

// takeEither takes the word in the singular or the plural.
func (p *parser) takeEither(words ...string) bool {
	last := len(words) - 1
	plural := append(slices.Clone(words[:last]), words[last]+"s")
	return p.takeWords(words...) || p.takeWords(plural...)
}

func (p *parser) takeAccessTable(c *ShowAccessCommand) bool {
	switch {
	case p.takeWords("current", "user"):
		c.Table = "CURRENT USER"
	case p.wordAt(0, "user") && p.wordAt(1, "defined") && !p.wordAt(2, "privilege") && !p.wordAt(2, "privileges"):
		return false // USER DEFINED FUNCTIONS
	case p.takeEither("user"):
		c.Table = "USERS"
	case p.takeEither("supported", "privilege"):
		c.Table = "SUPPORTED PRIVILEGES"
	case p.takeEither("privilege"), p.takeEither("all", "privilege"):
		c.Table = "PRIVILEGES"
	case p.takeEither("auth", "rule"):
		c.Table = "AUTH RULES"
	case p.takeEither("role"), p.takeEither("all", "role"):
		c.Table = "ROLES"
	case p.takeEither("populated", "role"):
		c.Table, c.Populated = "ROLES", true
	default:
		return false
	}
	return true
}

func (p *parser) parseShowAccess(c *ShowAccessCommand) error {
	named := (c.Table == "USERS" || c.Table == "ROLES" || c.Table == "AUTH RULES") && !c.Populated
	switch {
	case named && !p.startsAccessOption(c):
		if err := p.parsePrivilegeOwners(c); err != nil {
			return err
		}
	case c.Table == "USERS" && p.takeWords("with", "auth"):
		c.WithAuth = true
	case c.Table == "ROLES" && p.takeWords("with"):
		switch {
		case p.takeEither("user"):
			c.WithUsers = true
		case p.takeEither("auth", "rule"):
			c.WithAuthRules = true
		default:
			return p.wrongInput("'AUTH RULE'", "'AUTH RULES'", "'USER'", "'USERS'")
		}
	}
	if c.Table != "CURRENT USER" && c.Table != "SUPPORTED PRIVILEGES" && p.takeWords("as") {
		c.AsCommands = true
		c.AsRevokeCommands = c.Table == "PRIVILEGES" && p.takeWords("revoke")
		if !p.takeEither("command") {
			return p.wrongInput("'COMMAND'", "'COMMANDS'")
		}
	}
	if !p.endsAccessCommand() {
		if !c.AsCommands && c.Table != "CURRENT USER" && c.Table != "SUPPORTED PRIVILEGES" {
			return p.wrongInput("'AS'", "'WHERE'", "'YIELD'", "<EOF>")
		}
		return p.wrongInput("'WHERE'", "'YIELD'", "<EOF>")
	}
	return nil
}

func (p *parser) endsAccessCommand() bool {
	return p.atEOF() || p.at(tSemi) || p.wordAt(0, "yield") || p.wordAt(0, "where")
}

// startsAccessOption reports whether no name follows. The words of the options
// can also be names, if PRIVILEGES or a comma follows them.
func (p *parser) startsAccessOption(c *ShowAccessCommand) bool {
	if p.at(tParam) {
		return false
	}
	if len(p.toks) > p.pos+1 && (p.toks[p.pos+1].kind == tComma || p.wordAt(1, "privilege") || p.wordAt(1, "privileges")) {
		return p.endsAccessCommand()
	}
	return p.endsAccessCommand() || p.wordAt(0, "as") || p.wordAt(0, "with") && c.Table != "AUTH RULES"
}

// parsePrivilegeOwners reads the names and PRIVILEGES. SHOW USER PRIVILEGES
// has no name.
func (p *parser) parsePrivilegeOwners(c *ShowAccessCommand) error {
	c.Of, c.Table = c.Table, "PRIVILEGES"
	isLast := func() bool {
		return !(p.pos+1 < len(p.toks) && p.toks[p.pos+1].kind == tComma) && !p.wordAt(1, "privilege") && !p.wordAt(1, "privileges")
	}
	if c.Of == "USERS" && isLast() && p.takeEither("privilege") {
		return nil
	}
	for {
		switch {
		case p.at(tParam):
			c.Names = append(c.Names, CommandText{parameter: p.next().text})
		case p.atName(0):
			c.Names = append(c.Names, CommandText{text: p.next().text})
		default:
			return p.wrongInput("a parameter", "an identifier")
		}
		if !p.at(tComma) {
			break
		}
		p.pos++
	}
	if !p.takeEither("privilege") {
		return p.wrongInput("','", "'PRIVILEGE'", "'PRIVILEGES'")
	}
	return nil
}
