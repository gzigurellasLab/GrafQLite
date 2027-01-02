package cypher

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// UserCommand is a command that changes users.
type UserCommand struct {
	Verb  string // CREATE, ALTER, ALTER CURRENT, DROP or RENAME
	Names []CommandText
	// Several is set for ALTER USERS.
	Several     bool
	Replace     bool
	Conditional bool // IF [NOT] EXISTS
	NewName     CommandText
	// OldPassword is set for ALTER CURRENT USER.
	OldPassword *CommandText

	Password       *CommandText
	Encrypted      bool // the password is given in encrypted form
	ChangeRequired *bool
	// NativeAuth is set if SET AUTH 'native' has the password clauses.
	NativeAuth    bool
	Auth          []UserAuth // of the other providers
	RemoveAllAuth bool
	removeAuth    []Expr
	Suspended     *bool
	HomeDatabase  *CommandText
	RemoveHome    bool
	Tags          []UserTags
}

// UserAuth is the identity of a user for an external auth provider.
type UserAuth struct {
	Provider string
	ID       CommandText
}

// UserTags is one change of the tags of a user.
type UserTags struct {
	Verb  string // SET, ADD, REMOVE or REMOVE ALL
	value Expr
}

// Values returns the tags of the clause.
func (t UserTags) Values(params Params) (any, error) {
	if t.value == nil {
		return []any{}, nil
	}
	return commandValue(t.value, params)
}

// RemovesAuth reports whether the command removes auth providers.
func (c *UserCommand) RemovesAuth() bool { return c.RemoveAllAuth || len(c.removeAuth) > 0 }

// RemovedAuth returns the names of the auth providers to remove, for each
// clause a text or a list.
func (c *UserCommand) RemovedAuth(params Params) ([]any, error) {
	values := make([]any, len(c.removeAuth))
	for i, clause := range c.removeAuth {
		value, err := commandValue(clause, params)
		if err != nil {
			return nil, err
		}
		values[i] = value
	}
	return values, nil
}

// commandValue evaluates an expression of a command, which can use parameters.
func commandValue(expression Expr, params Params) (any, error) {
	value, _, err := commandValues(expression, params)
	return value, err
}

// commandValues also returns the value with the types that it has in Cypher,
// such as DateTimeValue.
func commandValues(expression Expr, params Params) (value, typed any, err error) {
	projection := ReturnClause{Projection{Items: []ReturnItem{{Expr: expression, Alias: "value"}}}}
	query := &Query{Clauses: []Clause{projection}}
	if err := AnalyzeQuery(query); err != nil {
		return nil, nil, err
	}
	result, err := ExecParams(graph.New(), query, params)
	if err != nil {
		return nil, nil, err
	}
	return result.Rows[0][0], result.RawRows[0][0], nil
}

// ParseUserCommand reads a command that changes users, without its prefix. The
// result is nil for any other query.
func ParseUserCommand(query string) (*UserCommand, error) {
	words := strings.Fields(query)
	if len(words) < 2 || !slices.ContainsFunc([]string{"create", "alter", "drop", "rename"}, func(verb string) bool { return strings.EqualFold(verb, words[0]) }) {
		return nil, nil
	}
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	p, c := newParser(query, toks), &UserCommand{}
	switch {
	case p.takeWords("create", "or", "replace", "user"):
		c.Verb, c.Replace = "CREATE", true
	case p.takeWords("create", "user"):
		c.Verb = "CREATE"
	case p.takeWords("alter", "current", "user"):
		c.Verb = "ALTER CURRENT"
	case p.takeWords("alter", "users"):
		c.Verb, c.Several = "ALTER", true
	case p.takeWords("alter", "user"):
		c.Verb = "ALTER"
	case p.takeWords("drop", "user"):
		c.Verb = "DROP"
	case p.takeWords("rename", "user"):
		c.Verb = "RENAME"
	}
	if c.Verb == "" || c.Verb == "CREATE" && p.at(tEq) { // a path with the name user
		return nil, nil
	}
	if err := p.parseUserCommand(c); err != nil {
		placeIn(err, query)
		return nil, syntaxError(err)
	}
	return c, nil
}

func (p *parser) endsCommand() bool { return p.atEOF() || p.at(tSemi) && p.peekN(1).kind == tEOF }

func (p *parser) parseUserCommand(c *UserCommand) error {
	if c.Verb == "ALTER CURRENT" {
		if err := p.parseOwnPassword(c); err != nil {
			return err
		}
	} else if err := p.parseUserNames(c); err != nil {
		return err
	}
	var err error
	switch c.Verb {
	case "CREATE":
		err = p.parseNewUser(c)
	case "ALTER":
		err = p.parseUserChanges(c)
	case "DROP":
		c.Conditional = p.takeWords("if", "exists")
	case "RENAME":
		if c.Conditional = p.takeWords("if", "exists"); !p.wordAt(0, "to") {
			if c.Conditional {
				return p.wrongInput("'TO'")
			}
			return p.wrongInput("'IF EXISTS'", "'TO'")
		}
		p.pos++
		c.NewName, err = p.userName()
	}
	if err == nil && !p.endsCommand() {
		if c.Verb == "DROP" && !c.Conditional {
			return p.wrongInput("'IF EXISTS'", "<EOF>")
		}
		return p.wrongInput("<EOF>")
	}
	return err
}

// parseOwnPassword reads SET PASSWORD FROM 'old' TO 'new'.
func (p *parser) parseOwnPassword(c *UserCommand) (err error) {
	for _, word := range []string{"SET", "PASSWORD", "FROM"} {
		if err := p.expectWord(word); err != nil {
			return err
		}
	}
	if c.OldPassword, err = p.password(); err != nil {
		return err
	}
	if err := p.expectWord("TO"); err != nil {
		return err
	}
	c.Password, err = p.password()
	return err
}

func (p *parser) password() (*CommandText, error) {
	password, err := p.commandString()
	password.of = "password "
	return &password, err
}

func (p *parser) userName() (CommandText, error) {
	if p.at(tParam) {
		return CommandText{parameter: p.next().text}, nil
	}
	if !p.atName(0) {
		return CommandText{}, p.wrongInput("a parameter", "an identifier")
	}
	return CommandText{text: p.next().text}, nil
}

func (p *parser) parseUserNames(c *UserCommand) error {
	if c.Verb == "CREATE" && !p.at(tParam) && !p.atName(0) {
		return p.wrongInput("a graph pattern", "a parameter", "an identifier")
	}
	for {
		name, err := p.userName()
		if err != nil {
			return err
		}
		if c.Names = append(c.Names, name); !c.Several || !p.at(tComma) {
			return nil
		}
		p.pos++
	}
}

func (p *parser) parseNewUser(c *UserCommand) error {
	if c.Conditional = p.takeWords("if", "not", "exists"); c.Conditional && c.Replace {
		return errorAt(p.sourceOffset(0), "42N14", []any{"OR REPLACE", "IF NOT EXISTS"},
			"Failed to create the specified user '"+c.Names[0].text+"': cannot have both `OR REPLACE` and `IF NOT EXISTS`.")
	}
	if !c.Conditional && p.takeWords("if") {
		return p.wrongInput("'NOT EXISTS'")
	}
	if !p.wordAt(0, "set") {
		if c.Conditional {
			return p.wrongInput("'SET'")
		}
		return p.wrongInput("'IF NOT EXISTS'", "'SET'")
	}
	clauses := &userClauses{UserCommand: c}
	for !p.endsCommand() {
		if err := p.expectWord("SET"); err != nil {
			return p.wrongInput("'SET'", "<EOF>")
		}
		if err := p.parseUserSetting(clauses); err != nil {
			return err
		}
	}
	if clauses.change != 0 && c.Password == nil {
		return missingAuthClause(clauses.change, "SET PASSWORD", "native")
	}
	if c.Password == nil && len(c.Auth) == 0 {
		return statusAt(p.sourceOffset(0), "No auth given for user.", "22N06", "Auth provider")
	}
	return clauses.checkSyntax()
}

// userClauses is a command with the places of its clauses for a password
// outside of SET AUTH.
type userClauses struct {
	*UserCommand
	password, change sourceOffset
}

func (c *userClauses) checkSyntax() error {
	if at := max(c.password, c.change); c.NativeAuth && at != 0 {
		return statusAt(at, "Cannot combine old and new auth syntax for the same auth provider.", "42N92")
	}
	return nil
}

// parseUserChanges reads the clauses of ALTER USER. Neo4j requires REMOVE
// before ADD before SET. Here this holds only for ALTER USERS.
func (p *parser) parseUserChanges(c *UserCommand) error {
	if c.Conditional = p.takeWords("if", "exists"); !c.Conditional && p.takeWords("if") {
		return p.wrongInput("'EXISTS'")
	}
	expected := []string{"'ADD'", "'REMOVE'", "'SET'", "<EOF>"}
	if !c.Conditional {
		expected = slices.Insert(expected, 1, "'IF EXISTS'")
	}
	clauses, last := &userClauses{UserCommand: c}, ""
	for !p.endsCommand() {
		var err error
		switch {
		case p.wordAt(0, "set"):
			last, expected = "SET", []string{"'SET'", "<EOF>"}
			p.pos++
			err = p.parseUserSetting(clauses)
		case p.wordAt(0, "add") && !(c.Several && last == "SET"):
			last, expected = "ADD", []string{"'ADD'", "'SET'", "<EOF>"}
			p.pos++
			err = p.parseUserTags(c, last)
		case p.wordAt(0, "remove") && !(c.Several && last != "" && last != "REMOVE"):
			last, expected = "REMOVE", []string{"'ADD'", "'REMOVE'", "'SET'", "<EOF>"}
			p.pos++
			err = p.parseUserRemoval(c)
		default:
			return p.wrongInput(expected...)
		}
		if err != nil {
			return err
		}
	}
	if last == "" {
		return statusAt(p.sourceOffset(0), "`ALTER USER` requires at least one clause.", "42N94")
	}
	return clauses.checkSyntax()
}

func (p *parser) parseUserTags(c *UserCommand, verb string) (err error) {
	at, tags := p.sourceOffset(p.pos), UserTags{Verb: verb}
	if !p.takeEither("tag") {
		return p.wrongInput("'TAG'", "'TAGS'")
	}
	if verb == "SET" && slices.ContainsFunc(c.Tags, func(other UserTags) bool { return other.Verb == "SET" }) {
		return errorAt(at, "42N19", []any{"SET TAGS"}, "Duplicate SET TAGS clause")
	}
	if verb != "REMOVE ALL" {
		start := p.pos
		if tags.value, err = p.parseExpr(); err != nil {
			p.pos = start
			return p.wrongInput("a parameter", "a string", "'['")
		}
		if err := p.checkNames(p.sourceOffset(start), verb+" TAGS", tags.value); err != nil {
			return err
		}
		p.following = mayFollow{pos: -1} // errors don't tell that this is an expression
	}
	c.Tags = append(c.Tags, tags)
	return nil
}

func (p *parser) parseUserRemoval(c *UserCommand) error {
	all := p.takeWords("all")
	switch {
	case p.wordAt(0, "tag") || p.wordAt(0, "tags"):
		if all {
			return p.parseUserTags(c, "REMOVE ALL")
		}
		return p.parseUserTags(c, "REMOVE")
	case p.takeWords("auth"):
		if !p.takeEither("provider") && !all && !p.at(tString) && !p.at(tParam) && !p.at(tLBracket) {
			return p.wrongInput("a parameter", "a string", "'PROVIDER'", "'PROVIDERS'", "'['")
		}
		if all {
			c.RemoveAllAuth = true
			return nil
		}
		for { // several names without brackets are an extension
			at := p.sourceOffset(p.pos)
			name, err := p.providerNames()
			if err == nil {
				err = p.checkNames(at, "REMOVE AUTH", name)
			}
			if err != nil {
				return err
			}
			if c.removeAuth = append(c.removeAuth, name); !p.at(tComma) {
				return nil
			}
			p.pos++
		}
	case !all && p.takeWords("home", "database"):
		c.RemoveHome = true
		return nil
	}
	if all {
		return p.wrongInput("'AUTH'", "'TAG'", "'TAGS'")
	}
	return p.wrongInput("'AUTH'", "'ALL AUTH'", "'HOME DATABASE'", "'TAG'", "'TAGS'")
}

// providerNames reads a name, a list of names or a parameter.
func (p *parser) providerNames() (Expr, error) {
	if !p.at(tParam) && !p.at(tString) && !p.at(tLBracket) {
		return nil, p.wrongInput("a parameter", "a string", "'['")
	}
	return p.parsePrimary()
}

// checkNames refuses a literal that is not a name or a list of names. Other
// expressions are checked when the command runs.
func (p *parser) checkNames(at sourceOffset, clause string, value Expr) error {
	kind, elements := "List", []Expr{value}
	list, isList := value.(ListExpr)
	if isList {
		elements = list.Elems
	}
	empty := false
	if clause == "REMOVE AUTH" {
		kind, empty = "non-empty List", len(elements) == 0
	}
	texts := make([]string, len(elements))
	for i, element := range elements {
		literal, isLiteral := element.(LitExpr)
		if !isLiteral {
			return nil
		}
		text, isText := literal.Val.(string)
		if !isText {
			return wrongInputAt(int(at)-1, exprText(value), "a parameter, a string or '['")
		}
		texts[i], empty = `"`+text+`"`, empty || text == ""
	}
	if !empty {
		return nil
	}
	input := strings.Join(texts, ", ")
	if isList {
		input = "[" + input + "]"
	}
	return statusAt(at, "Expected a non-empty String, "+kind+" of non-empty Strings, or Parameter.",
		"22N04", input, clause, "'non-empty String', '"+kind+" of non-empty Strings' or 'Parameter'")
}

// statusAt is an error with this status, and not with 42001 above it.
func statusAt(at sourceOffset, message, status string, args ...any) error {
	return &placedError{place: place{offset: int(at) - 1}, message: message, status: status, args: args}
}

// parseUserSetting reads what follows SET.
func (p *parser) parseUserSetting(c *userClauses) error {
	at := p.sourceOffset(p.pos)
	duplicate := func(clause, message string) error { return errorAt(at, "42N19", []any{clause}, message) }
	switch {
	case p.wordAt(0, "tag") || p.wordAt(0, "tags"):
		return p.parseUserTags(c.UserCommand, "SET")
	case c.Several:
		return p.wrongInput("'TAG'", "'TAGS'")
	case p.takeWords("auth"):
		p.takeWords("provider")
		return p.parseUserAuth(c, at)
	case p.takeWords("status"):
		if c.Suspended != nil {
			return duplicate("SET STATUS {SUSPENDED|ACTIVE}", "Duplicate SET STATUS {SUSPENDED|ACTIVE} clause")
		}
		status, err := p.expectOneOf("ACTIVE", "SUSPENDED")
		suspended := status == "SUSPENDED"
		c.Suspended = &suspended
		return err
	case p.takeWords("home", "database"):
		if c.HomeDatabase != nil {
			return duplicate("SET HOME DATABASE", "Duplicate SET HOME DATABASE clause")
		}
		if !p.at(tParam) && !p.atName(0) {
			return p.wrongInput("a database name", "a parameter")
		}
		name, err := p.commandName()
		c.HomeDatabase = &name
		return err
	case p.wordAt(0, "password") || p.wordAt(0, "plaintext") || p.wordAt(0, "encrypted"):
		had := c.Password != nil
		change, err := p.parsePasswordClause(c.UserCommand, at)
		if change != 0 {
			c.change = change
		}
		if !had && c.Password != nil {
			c.password = at
		}
		if err == nil && change == 0 && p.wordAt(0, "change") {
			c.change = p.sourceOffset(p.pos)
			err = p.parsePasswordChange(c.UserCommand)
		}
		return err
	}
	return p.wrongInput("'AUTH'", "'HOME DATABASE'", "'ENCRYPTED'", "'PASSWORD'", "'PLAINTEXT'", "'STATUS'", "'TAG'", "'TAGS'")
}

// parsePasswordClause reads [PLAINTEXT | ENCRYPTED] PASSWORD 'password' or
// PASSWORD CHANGE [NOT] REQUIRED, and returns the place of the word CHANGE.
func (p *parser) parsePasswordClause(c *UserCommand, at sourceOffset) (change sourceOffset, err error) {
	encrypted := p.takeWords("encrypted")
	plain := !encrypted && p.takeWords("plaintext")
	if err := p.expectWord("PASSWORD"); err != nil {
		return 0, err
	}
	if !encrypted && !plain && p.wordAt(0, "change") {
		return p.sourceOffset(p.pos), p.parsePasswordChange(c)
	}
	if !p.at(tParam) && !p.at(tString) && !encrypted && !plain {
		return 0, p.wrongInput("a parameter", "a string", "'CHANGE'")
	}
	if c.Password != nil {
		return 0, errorAt(at, "42N19", []any{"SET PASSWORD"}, "Duplicate `SET PASSWORD` clause.")
	}
	c.Encrypted = encrypted
	c.Password, err = p.password()
	return 0, err
}

func (p *parser) parsePasswordChange(c *UserCommand) error {
	if c.ChangeRequired != nil {
		const clause = "SET PASSWORD CHANGE [NOT] REQUIRED"
		return errorAt(p.sourceOffset(p.pos), "42N19", []any{clause}, "Duplicate `"+clause+"` clause.")
	}
	p.pos++ // CHANGE
	word, err := p.expectOneOf("NOT", "REQUIRED")
	if word == "NOT" {
		err = p.expectWord("REQUIRED")
	}
	required := word == "REQUIRED"
	c.ChangeRequired = &required
	return err
}

func missingAuthClause(at sourceOffset, clause, provider string) error {
	return statusAt(at, "Clause `"+clause+"` is mandatory for auth provider `"+provider+"`.", "42N97", clause, provider)
}

// parseUserAuth reads 'provider' { SET … }.
func (p *parser) parseUserAuth(c *userClauses, at sourceOffset) error {
	if !p.at(tString) {
		return p.wrongInput("a string")
	}
	name, err := p.commandString()
	if err != nil {
		return err
	}
	provider := name.text
	if provider == "" {
		return statusAt(at, "Invalid input. Auth provider is not allowed to be an empty string.", "22NB6", "Auth provider")
	}
	native := strings.EqualFold(provider, "native")
	if native && c.NativeAuth || slices.ContainsFunc(c.Auth, func(other UserAuth) bool { return strings.EqualFold(other.Provider, provider) }) {
		clause := "SET AUTH '" + provider + "'"
		return errorAt(at, "42N19", []any{clause}, "Duplicate `"+clause+"` clause.")
	}
	if !p.at(tLBrace) {
		return p.wrongInput("'{'")
	}
	p.pos++
	inside, id, wrong := &UserCommand{}, (*CommandText)(nil), error(nil)
	for first := true; first || !p.at(tRBrace); first = false {
		if !p.takeWords("set") {
			if first {
				return p.wrongInput("'SET'")
			}
			return p.wrongInput("'SET'", "'}'")
		}
		clauseAt, allowed := p.sourceOffset(p.pos), native
		clause := "SET ID"
		switch {
		case p.takeWords("id"):
			if allowed = !native; id != nil {
				return errorAt(clauseAt, "42N19", []any{clause}, "Duplicate `SET ID` clause.")
			}
			text, err := p.commandString()
			if err != nil {
				return err
			}
			id = &text
		case p.wordAt(0, "password") || p.wordAt(0, "plaintext") || p.wordAt(0, "encrypted"):
			clause = "SET PASSWORD"
			change, err := p.parsePasswordClause(inside, clauseAt)
			if err != nil {
				return err
			}
			if change != 0 {
				clause = "SET PASSWORD CHANGE [NOT] REQUIRED"
			}
		default:
			return p.wrongInput("'ENCRYPTED'", "'ID'", "'PASSWORD'", "'PLAINTEXT'")
		}
		if !allowed && wrong == nil {
			expected := "'SET ID'"
			if native {
				expected = "'SET PASSWORD' or 'SET PASSWORD CHANGE [NOT] REQUIRED'"
			}
			wrong = errorAt(clauseAt, "22N04", []any{clause, "auth provider '" + provider + "' attribute", expected},
				"Auth provider `"+provider+"` does not allow `"+clause+"` clause.")
		}
	}
	p.pos++ // the brace
	switch {
	case !native && id == nil:
		return missingAuthClause(at, "SET ID", provider)
	case native && inside.Password == nil && c.Verb == "CREATE":
		return missingAuthClause(at, "SET PASSWORD", provider)
	case wrong != nil:
		return wrong
	case !native:
		c.Auth = append(c.Auth, UserAuth{Provider: provider, ID: *id})
		return nil
	}
	if c.Password != nil || c.ChangeRequired != nil {
		c.NativeAuth = true
		return c.checkSyntax()
	}
	c.NativeAuth = true
	c.Password, c.Encrypted, c.ChangeRequired = inside.Password, inside.Encrypted, inside.ChangeRequired
	return nil
}
