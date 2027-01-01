package cypher

import (
	"slices"
	"strings"
)

// PrivilegeCommand is GRANT, DENY or REVOKE of a privilege.
type PrivilegeCommand struct {
	Verb      string // GRANT, DENY or REVOKE
	Effect    string // of the privileges that REVOKE takes back: GRANT, DENY or "" for both
	Immutable bool

	Action     string   // in its normal form, such as SHOW TRANSACTION
	Names      []string // patterns for procedures, functions or settings, as written
	Properties []string
	Labels     []string      // of SET LABEL and REMOVE LABEL
	Users      []CommandText // of privileges on transactions and IMPERSONATE
	AllUsers   bool

	Scope string        // GRAPH, DATABASE, DBMS or FILE
	Home  bool          // the home graph or database
	On    []CommandText // names of graphs or databases, nil for *
	CIDR  *CommandText  // of LOAD, nil for ALL DATA

	Entity   string // NODE, RELATIONSHIP, ELEMENT or ""
	Elements []string
	Pattern  string // the text after FOR

	Roles []CommandText
}

// privilegeAction describes what can follow the words of a privilege.
type privilegeAction struct {
	name   string
	scopes []string // the first one is for GRANT ALL ON
	takes  string   // properties, labels, users or names
}

// privilegeWords are the words that can come next, with what follows each.
type privilegeWords struct {
	next   map[string]*privilegeWords
	shown  []string // for errors
	action *privilegeAction
}

var (
	graphScope     = []string{"GRAPH"}
	databaseScope  = []string{"DATABASE"}
	dbmsScope      = []string{"DBMS"}
	databaseOrDBMS = []string{"DATABASE", "DBMS"}
)

// privilegeTree holds the words of all privileges. Those shown in errors have
// the order of Neo4j's.
var privilegeTree = func() *privilegeWords {
	root := &privilegeWords{}
	add := func(shown bool, words, name string, scopes []string, takes string) {
		node := root
		for word := range strings.FieldsSeq(words) {
			word = strings.ReplaceAll(word, "_", " ")
			if node.next == nil {
				node.next = map[string]*privilegeWords{}
			}
			if node.next[word] == nil {
				node.next[word] = &privilegeWords{}
			}
			if quoted := "'" + word + "'"; shown && word != "DEFINED" && !slices.Contains(node.shown, quoted) {
				node.shown = append(node.shown, quoted)
			}
			node = node.next[word]
		}
		if name == "" {
			name = strings.ReplaceAll(words, "_", " ")
		}
		node.action = &privilegeAction{name, scopes, takes}
		if !shown {
			return
		}
		switch on := "'ON'"; takes {
		case "properties":
			node.shown = append(node.shown, "'{'")
		case "labels":
			node.shown = append(node.shown, "an identifier", "'*'")
		case "names":
			node.shown = append(node.shown, "an identifier", "'*'", "'.'", "'?'")
		default:
			if slices.Equal(scopes, dbmsScope) || strings.HasPrefix(words, "SET DATABASE") {
				on = "'ON DBMS'"
			}
			if takes == "users" {
				node.shown = slices.Insert(node.shown, 0, "'('")
			}
			node.shown = append(node.shown, on)
		}
	}
	several := func(words, name string, scopes []string, takes string) { // also with a plural
		add(true, words, name, scopes, takes)
		if prefix, isIndex := strings.CutSuffix(words, "INDEX"); isIndex {
			add(true, prefix+"INDEXES", name, scopes, takes)
			return
		}
		add(true, words+"S", name, scopes, takes)
	}

	add(true, "ACCESS", "", databaseScope, "")
	add(true, "ALIAS MANAGEMENT", "", dbmsScope, "")
	add(true, "ALL DATABASE PRIVILEGES", "", databaseScope, "")
	add(true, "ALL DBMS PRIVILEGES", "", dbmsScope, "")
	add(true, "ALL GRAPH PRIVILEGES", "", graphScope, "")
	add(true, "ALL", "", []string{"GRAPH", "DATABASE", "DBMS"}, "")
	add(true, "ALL PRIVILEGES", "ALL", []string{"GRAPH", "DATABASE", "DBMS"}, "")
	add(true, "ALTER ALIAS", "", dbmsScope, "")
	add(true, "ALTER COMPOSITE DATABASE", "", databaseOrDBMS, "")
	add(true, "ALTER DATABASE", "", databaseOrDBMS, "")
	add(true, "ALTER AUTH_RULE", "", dbmsScope, "")
	add(true, "ALTER USER", "", dbmsScope, "")
	add(true, "ASSIGN PRIVILEGE", "", dbmsScope, "")
	add(true, "ASSIGN ROLE", "", dbmsScope, "")
	add(true, "COMPOSITE DATABASE MANAGEMENT", "", dbmsScope, "")
	for _, kind := range []string{"CONSTRAINT", "CONSTRAINTS"} {
		add(true, kind+" MANAGEMENT", "CONSTRAINT MANAGEMENT", databaseScope, "")
		add(true, kind, "CONSTRAINT MANAGEMENT", databaseScope, "")
	}
	add(true, "CREATE ALIAS", "", dbmsScope, "")
	add(true, "CREATE COMPOSITE DATABASE", "", dbmsScope, "")
	several("CREATE CONSTRAINT", "CREATE CONSTRAINT", databaseScope, "")
	add(true, "CREATE DATABASE", "", dbmsScope, "")
	several("CREATE INDEX", "CREATE INDEX", databaseScope, "")
	several("CREATE NEW LABEL", "CREATE NEW LABEL", databaseScope, "")
	several("CREATE NEW NAME", "CREATE NEW NAME", databaseScope, "")
	several("CREATE NEW NODE LABEL", "CREATE NEW LABEL", databaseScope, "")
	several("CREATE NEW PROPERTY NAME", "CREATE NEW NAME", databaseScope, "")
	several("CREATE NEW RELATIONSHIP TYPE", "CREATE NEW TYPE", databaseScope, "")
	several("CREATE NEW TYPE", "CREATE NEW TYPE", databaseScope, "")
	add(true, "CREATE", "", graphScope, "")
	add(true, "CREATE ROLE", "", dbmsScope, "")
	add(true, "CREATE AUTH_RULE", "", dbmsScope, "")
	add(true, "CREATE USER", "", dbmsScope, "")
	add(true, "DATABASE MANAGEMENT", "", dbmsScope, "")
	add(true, "DELETE", "", graphScope, "")
	add(true, "DROP ALIAS", "", dbmsScope, "")
	add(true, "DROP COMPOSITE DATABASE", "", dbmsScope, "")
	several("DROP CONSTRAINT", "DROP CONSTRAINT", databaseScope, "")
	add(true, "DROP DATABASE", "", dbmsScope, "")
	several("DROP INDEX", "DROP INDEX", databaseScope, "")
	add(true, "DROP ROLE", "", dbmsScope, "")
	add(true, "DROP AUTH_RULE", "", dbmsScope, "")
	add(true, "DROP USER", "", dbmsScope, "")
	add(true, "EXECUTE ADMIN PROCEDURES", "", dbmsScope, "")
	add(true, "EXECUTE ADMINISTRATOR PROCEDURES", "EXECUTE ADMIN PROCEDURES", dbmsScope, "")
	for _, execute := range []string{"EXECUTE BOOSTED", "EXECUTE"} {
		several(execute+" FUNCTION", execute+" USER DEFINED FUNCTION", dbmsScope, "names")
		several(execute+" PROCEDURE", execute+" PROCEDURE", dbmsScope, "names")
		several(execute+" USER FUNCTION", execute+" USER DEFINED FUNCTION", dbmsScope, "names")
		several(execute+" USER DEFINED FUNCTION", execute+" USER DEFINED FUNCTION", dbmsScope, "names")
	}
	add(true, "IMPERSONATE", "", dbmsScope, "users")
	for _, kind := range []string{"INDEX", "INDEXES"} {
		add(true, kind+" MANAGEMENT", "INDEX MANAGEMENT", databaseScope, "")
		add(true, kind, "INDEX MANAGEMENT", databaseScope, "")
	}
	add(true, "MATCH", "", graphScope, "properties")
	add(true, "MERGE", "", graphScope, "properties")
	add(true, "NAME MANAGEMENT", "", databaseScope, "")
	add(true, "NAME", "NAME MANAGEMENT", databaseScope, "")
	add(true, "LOAD", "", []string{"FILE"}, "")
	add(true, "PRIVILEGE MANAGEMENT", "", dbmsScope, "")
	add(true, "READ", "", graphScope, "properties")
	add(true, "REMOVE LABEL", "", graphScope, "labels")
	add(true, "REMOVE PRIVILEGE", "", dbmsScope, "")
	add(true, "REMOVE ROLE", "", dbmsScope, "")
	add(true, "RENAME ROLE", "", dbmsScope, "")
	add(true, "RENAME AUTH_RULE", "", dbmsScope, "")
	add(true, "RENAME USER", "", dbmsScope, "")
	add(true, "ROLE MANAGEMENT", "", dbmsScope, "")
	add(true, "AUTH_RULE MANAGEMENT", "", dbmsScope, "")
	add(true, "SERVER MANAGEMENT", "", dbmsScope, "")
	add(true, "SET AUTH", "", dbmsScope, "")
	add(true, "SET DATABASE ACCESS", "", databaseOrDBMS, "")
	add(true, "SET DATABASE DEFAULT_LANGUAGE", "", databaseOrDBMS, "")
	add(true, "SET LABEL", "", graphScope, "labels")
	several("SET PASSWORD", "SET PASSWORDS", dbmsScope, "")
	add(true, "SET PROPERTY", "", graphScope, "properties")
	add(true, "SET USER HOME_DATABASE", "", dbmsScope, "")
	add(true, "SET USER METADATA", "", dbmsScope, "")
	add(true, "SET USER STATUS", "", dbmsScope, "")
	add(true, "SHOW ALIAS", "", dbmsScope, "")
	several("SHOW CONSTRAINT", "SHOW CONSTRAINT", databaseScope, "")
	several("SHOW INDEX", "SHOW INDEX", databaseScope, "")
	add(true, "SHOW PRIVILEGE", "", dbmsScope, "")
	add(true, "SHOW ROLE", "", dbmsScope, "")
	add(true, "SHOW AUTH_RULE", "", dbmsScope, "")
	several("SHOW SERVER", "SHOW SERVERS", dbmsScope, "")
	several("SHOW SETTING", "SHOW SETTING", dbmsScope, "names")
	several("SHOW TRANSACTION", "SHOW TRANSACTION", databaseScope, "users")
	add(true, "SHOW USER CREDENTIALS", "", dbmsScope, "")
	add(true, "SHOW USER", "", dbmsScope, "")
	add(true, "SHOW USER METADATA", "", dbmsScope, "")
	add(true, "START", "", databaseScope, "")
	add(true, "STOP", "", databaseScope, "")
	several("TERMINATE TRANSACTION", "TERMINATE TRANSACTION", databaseScope, "users")
	add(true, "TRANSACTION MANAGEMENT", "", databaseScope, "users")
	add(true, "TRANSACTION", "TRANSACTION MANAGEMENT", databaseScope, "users")
	add(true, "TRAVERSE", "", graphScope, "")
	add(true, "USER MANAGEMENT", "", dbmsScope, "")
	add(true, "USER METADATA MANAGEMENT", "", dbmsScope, "")
	add(true, "WRITE", "", graphScope, "")

	// Neo4j 2026.12 has it. Its list of expected words is not known.
	add(false, "DEBUG", "", dbmsScope, "")

	// Ours.
	add(false, "EXECUTE ADMIN PROCEDURE", "EXECUTE ADMIN PROCEDURES", dbmsScope, "")
	add(false, "REMOVE PROPERTY", "", graphScope, "properties")
	add(false, "SET HOME_DATABASE", "SET USER HOME DATABASE", dbmsScope, "")
	add(false, "SHOW DATABASE", "", dbmsScope, "")
	add(false, "SHOW USER CREDENTIAL", "SHOW USER CREDENTIALS", dbmsScope, "")
	add(false, "READ SECRETS", "", dbmsScope, "properties")
	for _, words := range []string{"SHOW SECRETS", "WRITE SECRETS", "SECRETS MANAGEMENT",
		"CREATE SERVER", "ENABLE SERVER", "ALTER SERVER", "DROP SERVER", "RENAME SERVER"} {
		add(false, words, "", dbmsScope, "")
	}
	for _, words := range []string{"REALLOCATE DATABASE", "DEALLOCATE DATABASE"} {
		add(false, words, words, dbmsScope, "")
		add(false, words+"S", words, dbmsScope, "")
	}
	return root
}()

// ParsePrivilegeCommand reads GRANT, DENY or REVOKE of a privilege, without
// its prefix. The result is nil for any other query, so also for GRANT ROLE.
func ParsePrivilegeCommand(query string) (*PrivilegeCommand, error) {
	words := strings.Fields(query)
	if len(words) == 0 {
		return nil, nil
	}
	verb := strings.ToUpper(words[0])
	if !slices.Contains([]string{"GRANT", "DENY", "REVOKE"}, verb) {
		return nil, nil
	}
	toks, err := lex(query)
	if err != nil {
		return nil, nil
	}
	if command, err := ParseRoleCommand(query); command != nil || err != nil {
		return nil, nil
	}
	p, c := newParser(query, toks), &PrivilegeCommand{Verb: verb}
	p.pos++
	if err := p.parsePrivilegeCommand(c); err != nil {
		placeIn(err, query)
		return nil, syntaxError(err)
	}
	return c, nil
}

func (p *parser) parsePrivilegeCommand(c *PrivilegeCommand) error {
	action, err := p.privilegeAction(c)
	if err != nil {
		return err
	}
	c.Action = action.name
	if c.Verb == "DENY" && c.Action == "MERGE" {
		return p.errorAtStart("`DENY MERGE` is not supported. Use `DENY SET PROPERTY` and `DENY CREATE` instead.")
	}
	if err := p.parsePrivilegeDetails(c, action); err != nil {
		return err
	}
	if err := p.parsePrivilegeScope(c, action); err != nil {
		return err
	}
	preposition := "TO"
	if c.Verb == "REVOKE" {
		preposition = "FROM"
	}
	if c.Scope == "GRAPH" {
		if err := p.parsePrivilegeElements(c, preposition); err != nil {
			return err
		}
	}
	if !p.atRoles(preposition) {
		return p.wrongInput("'" + preposition + "'")
	}
	p.pos++
	if c.Roles, err = p.nameList(); err == nil && !p.endsCommand() {
		err = p.wrongInput("','", "<EOF>")
	}
	return err
}

// atRoles reports whether the word before the roles comes next. REVOKE … TO is
// an extension.
func (p *parser) atRoles(preposition string) bool {
	return p.wordAt(0, preposition) || preposition == "FROM" && p.wordAt(0, "to")
}

func (p *parser) errorAtStart(message string) error {
	return errorAt(p.sourceOffset(0), "42N14", nil, message)
}

// privilegeAction reads the words that name the privilege, and those before
// them.
func (p *parser) privilegeAction(c *PrivilegeCommand) (*privilegeAction, error) {
	first := p.pos
	c.Immutable = p.takeWords("immutable")
	if c.Verb == "REVOKE" {
		switch {
		case p.takeWords("grant"):
			c.Effect = "GRANT"
		case p.takeWords("deny"):
			c.Effect = "DENY"
		}
		c.Immutable = p.takeWords("immutable") || c.Immutable
	}
	node, start := privilegeTree, p.pos
	for {
		next, err := p.nextPrivilegeWord(node)
		if err != nil {
			return nil, err
		}
		if next == nil {
			break
		}
		node = next
	}
	if node.action != nil {
		return node.action, nil
	}
	shown := node.shown
	if p.pos == start { // other commands and words can stand here, too
		shown = slices.Clone(shown)
		insert := func(before string, words ...string) {
			shown = slices.Insert(shown, slices.Index(shown, before), words...)
		}
		shown[slices.Index(shown, "'LOAD'")] = "'LOAD ON'"
		if p.pos == first && c.Verb != "DENY" {
			insert("'IMPERSONATE'", "'IMMUTABLE'")
			insert("'AUTH RULE'", "'ROLES'")
			if c.Verb == "REVOKE" {
				insert("'DROP'", "'DENY'")
				insert("'IMMUTABLE'", "'GRANT'")
			}
		}
	}
	return nil, p.wrongInput(shown...)
}

// nextPrivilegeWord reads the next word of a privilege. The result is nil if
// there is none.
func (p *parser) nextPrivilegeWord(node *privilegeWords) (*privilegeWords, error) {
	if !p.atName(0) || p.peek().quoted {
		return nil, nil
	}
	word := strings.ToUpper(p.peek().text)
	if next := node.next[word]; next != nil {
		p.pos++
		return next, nil
	}
	for words, next := range node.next {
		first, rest, isPair := strings.Cut(words, " ")
		if !isPair || first != word {
			continue
		}
		if p.pos++; !p.takeWords(strings.ToLower(rest)) {
			return nil, p.wrongInput("'" + rest + "'")
		}
		return next, nil
	}
	return nil, nil
}

// parsePrivilegeDetails reads what stands between the privilege and ON.
func (p *parser) parsePrivilegeDetails(c *PrivilegeCommand, action *privilegeAction) (err error) {
	switch action.takes {
	case "properties":
		if !p.at(tLBrace) {
			if c.Action != "READ SECRETS" && p.wordAt(0, "on") {
				return nil // all properties, as an extension
			}
			return p.wrongInput("'{'")
		}
		p.pos++
		if c.Properties, err = p.privilegeNames("'}'"); err != nil {
			return err
		}
		if !p.at(tRBrace) {
			return p.wrongInput("'}'")
		}
		p.pos++
	case "labels":
		if p.wordAt(0, "on") && (p.wordAt(1, "graph") || p.wordAt(1, "graphs") || p.wordAt(1, "home")) {
			return nil // all labels, as an extension
		}
		c.Labels, err = p.privilegeNames("'ON'")
		return err
	case "users":
		if !p.at(tLParen) {
			return nil
		}
		if p.pos++; p.at(tStar) {
			p.pos++
			c.AllUsers = true
		} else if !p.at(tParam) && !p.atName(0) {
			return p.wrongInput("a parameter", "an identifier", "'*'")
		} else if c.Users, err = p.nameList(); err != nil {
			return err
		}
		if !p.at(tRParen) {
			if c.AllUsers {
				return p.wrongInput("')'")
			}
			return p.wrongInput("')'", "','")
		}
		p.pos++
	case "names":
		if c.Action == "SHOW SETTING" && p.takesAllNames() {
			c.Names = []string{"*"} // as an extension
			return nil
		}
		return p.parseNamePatterns(c)
	}
	return nil
}

// privilegeNames reads names of properties, labels or types, or * for all.
// After is what can come after the names.
func (p *parser) privilegeNames(after string) ([]string, error) {
	if p.at(tStar) {
		p.pos++
		return []string{"*"}, nil
	}
	var names []string
	for {
		if !p.atName(0) {
			if names == nil {
				return nil, p.wrongInput("an identifier", "'*'")
			}
			return nil, p.wrongInput("an identifier")
		}
		if p.peekN(1).kind == tMinus { // as an extension, without backticks
			names = append(names, p.namePart())
		} else {
			names = append(names, p.next().text)
		}
		if !p.at(tComma) {
			break
		}
		p.pos++
	}
	if after == "'}'" && p.at(tRBrace) || p.atRoles(strings.Trim(after, "'")) {
		return names, nil
	}
	return nil, p.wrongInput("','", after)
}

func (p *parser) atDBMS() bool { return p.wordAt(0, "on") && p.wordAt(1, "dbms") }

func (p *parser) takesAllNames() bool {
	return p.atDBMS() && (p.wordAt(2, "to") || p.wordAt(2, "from"))
}

// parseNamePatterns reads names with wildcards, such as db.*, up to ON DBMS.
// Spaces within a name have no meaning.
func (p *parser) parseNamePatterns(c *PrivilegeCommand) error {
	words := []string{"an identifier", "'*'", "'.'", "'?'"}
	name := ""
	for {
		token := p.peek()
		part := p.src[token.start:token.end]
		switch {
		case name != "" && p.atDBMS():
			c.Names = append(c.Names, name)
			return nil
		case name != "" && token.kind == tComma:
			c.Names, name = append(c.Names, name), ""
		case p.atName(0), token.kind == tStar, token.kind == tDot, token.kind == tDotDot, token.kind == tNumber,
			token.kind == tMinus, part == "?":
			name += part
		case name == "":
			return p.wrongInput(words...)
		default:
			return p.wrongInput("an identifier", "'*'", "','", "'.'", "'?'", "'ON DBMS'")
		}
		p.pos++
	}
}

// parsePrivilegeScope reads ON and the graphs, databases or sources of data.
func (p *parser) parsePrivilegeScope(c *PrivilegeCommand, action *privilegeAction) error {
	if !p.takeWords("on") {
		switch {
		case action.takes == "users" && p.src[p.toks[p.pos-1].start] != ')', action.takes == "":
			return p.wrongInput(p.afterPrivilege(action)...)
		case slices.Equal(action.scopes, dbmsScope):
			return p.wrongInput("'ON DBMS'")
		}
		return p.wrongInput("'ON'")
	}
	isAll, home := strings.HasPrefix(c.Action, "ALL"), p.takeWords("home")
	var kinds []string // as in errors
	if isAll {
		kinds = []string{"'DATABASE'", "'DATABASES'", "'DBMS'", "'GRAPH'", "'GRAPHS'", "'HOME'"}
		if home {
			kinds = []string{"'DATABASE'", "'GRAPH'"}
		}
	} else if home {
		kinds = []string{"'" + action.scopes[0] + "'"}
	} else {
		for _, scope := range action.scopes {
			if scope == "DBMS" {
				kinds = append(kinds, "'DBMS'")
			} else {
				kinds = append(kinds, "'"+scope+"'", "'HOME "+scope+"'", "'"+scope+"S'")
			}
		}
	}
	switch {
	case action.scopes[0] == "FILE":
		if home {
			p.pos--
		}
		return p.parseSourceOfData(c)
	case p.wordAt(0, "graph"), p.wordAt(0, "graphs") && !home:
		c.Scope = "GRAPH"
	case p.wordAt(0, "database"), p.wordAt(0, "databases") && !home:
		c.Scope = "DATABASE"
	case p.wordAt(0, "dbms") && !home:
		c.Scope = "DBMS"
	}
	if c.Scope == "" || home && c.Scope == "DBMS" || !isAll && !slices.Contains(action.scopes, c.Scope) {
		if home && slices.Equal(action.scopes, dbmsScope) {
			p.pos--
			kinds = []string{"'DBMS'"}
		}
		return p.wrongInput(kinds...)
	}
	if !slices.Contains(action.scopes, c.Scope) {
		return p.wrongInput(`"` + action.scopes[0] + `"`)
	}
	p.pos++
	if c.Action == "ALL" {
		c.Action = "ALL " + c.Scope + " PRIVILEGES"
	}
	if c.Home = home; home || c.Scope == "DBMS" {
		return nil
	}
	return p.parseNamesInScope(c)
}

// afterPrivilege returns what can follow the words of a privilege.
func (p *parser) afterPrivilege(action *privilegeAction) []string {
	var find func(node *privilegeWords) []string
	find = func(node *privilegeWords) []string {
		if node.action == action {
			return node.shown
		}
		for _, next := range node.next {
			if words := find(next); words != nil {
				return words
			}
		}
		return nil
	}
	if words := find(privilegeTree); words != nil {
		return words
	}
	return []string{"'ON'"}
}

// parseNamesInScope reads the names of graphs or databases.
func (p *parser) parseNamesInScope(c *PrivilegeCommand) error {
	if p.at(tStar) && !p.continuesName(1) {
		p.pos++
		return nil
	}
	for {
		name, err := p.graphName(c.On == nil)
		if err != nil {
			return err
		}
		if c.On = append(c.On, name); !p.at(tComma) {
			p.follow("','")
			return nil
		}
		p.pos++
	}
}

func (p *parser) graphName(first bool) (CommandText, error) {
	if p.at(tParam) {
		return CommandText{parameter: p.next().text}, nil
	}
	if !p.atName(0) && !(p.at(tStar) && p.continuesName(1)) {
		if first {
			return CommandText{}, p.wrongInput("a database name", "a parameter", "'*'")
		}
		return CommandText{}, p.wrongInput("a database name", "a parameter")
	}
	name := p.namePart()
	for p.at(tDot) {
		if p.pos++; !p.atName(0) {
			return CommandText{}, p.wrongInput("an identifier")
		}
		name += "." + p.namePart()
	}
	p.follow("a database name")
	return CommandText{text: name}, nil
}

// continuesName reports whether the token at the offset belongs to the name
// before it. As an extension, names can have - and wildcards without backticks.
func (p *parser) continuesName(offset int) bool {
	token := p.peekN(offset)
	return token.start == p.peekN(offset-1).end &&
		(p.atName(offset) || token.kind == tStar || token.kind == tMinus || token.kind == tNumber || p.src[token.start:token.end] == "?")
}

func (p *parser) namePart() string {
	name := p.peek().text
	if p.at(tStar) {
		name = "*"
	}
	for ; p.continuesName(1); p.pos++ {
		token := p.peekN(1)
		name += p.src[token.start:token.end]
	}
	p.pos++
	return name
}

func (p *parser) parseSourceOfData(c *PrivilegeCommand) (err error) {
	c.Scope = "FILE"
	all, err := p.takePhrase("ALL", "DATA")
	switch {
	case err != nil || all:
		return err
	case p.takeWords("cidr"):
		c.CIDR, err = pointer(p.commandString())
		return err
	case p.takeWords("url"):
		if _, err = p.commandString(); err == nil {
			err = p.errorAtStart("LOAD privileges with a URL pattern are not currently supported")
		}
		return err
	}
	return p.wrongInput("'CIDR'", "'ALL DATA'", "'URL'")
}

// parsePrivilegeElements reads the nodes, relationships or the pattern of a
// privilege on a graph.
func (p *parser) parsePrivilegeElements(c *PrivilegeCommand, preposition string) (err error) {
	switch c.Action {
	case "WRITE", "ALL GRAPH PRIVILEGES":
		return nil
	case "SET LABEL", "REMOVE LABEL": // nodes are an extension
	default:
		p.follow("'ELEMENT'", "'ELEMENTS'", "'FOR'", "'NODE'", "'NODES'", "'RELATIONSHIP'", "'RELATIONSHIPS'")
	}
	for _, entity := range []string{"NODE", "RELATIONSHIP", "ELEMENT"} {
		if p.takeEither(strings.ToLower(entity)) {
			c.Entity = entity
		}
	}
	if c.Entity != "" {
		c.Elements, err = p.privilegeNames("'" + preposition + "'")
		return err
	}
	if !p.takeWords("for") {
		if p.atRoles(preposition) || slices.Contains([]string{"SET LABEL", "REMOVE LABEL"}, c.Action) {
			return nil
		}
		return p.wrongInput()
	}
	if !p.at(tLParen) {
		return p.wrongInput("'('")
	}
	start, open := p.peek().start, 0
	for ; !p.endsCommand(); p.pos++ {
		switch p.peek().kind {
		case tLParen, tLBracket, tLBrace:
			open++
		case tRParen, tRBracket, tRBrace:
			open--
		}
		if open > 0 || !p.atRoles(preposition) || p.toks[p.pos-1].kind == tDot || p.peekN(1).kind == tDot {
			continue
		}
		if p.toks[p.pos-1].kind != tRParen && p.wordAt(-1, "where") {
			return p.wrongInput("an expression")
		}
		c.Pattern = strings.TrimSpace(p.src[start:p.peek().start])
		if !slices.Contains([]string{"READ", "TRAVERSE", "MATCH"}, c.Action) {
			return p.errorAtStart(c.Action + " is not supported for property value access rules.")
		}
		return nil
	}
	return p.wrongInput("an expression", "'"+preposition+"'")
}

// PrivilegeAction returns the normal form of the words of a privilege, and
// where it applies. The form is "" if there is no such privilege.
func PrivilegeAction(words string) (action string, scopes []string) {
	toks, err := lex(words)
	if err != nil {
		return "", nil
	}
	p, node := newParser(words, toks), privilegeTree
	for next := node; next != nil; next, err = p.nextPrivilegeWord(node) {
		node = next
	}
	rest := strings.TrimSpace(words[p.peek().start:])
	switch {
	case err != nil || node.action == nil || rest != "" && node.action.takes != "names":
		return "", nil
	case rest != "":
		rest = " " + rest
	}
	return node.action.name + rest, node.action.scopes
}
