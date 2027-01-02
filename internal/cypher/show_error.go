package cypher

import (
	"slices"
	"strings"
)

// showWords has the words that can follow SHOW, and those that can follow some
// of them, as Neo4j lists them. A word without an entry ends the check.
var showWords = map[string][]string{
	"SHOW": quotedWords("ALIAS,ALIASES,ALL,CONSTRAINT,CONSTRAINTS,DATABASE,DEFAULT DATABASE,HOME DATABASE,DATABASES,EXIST,EXISTENCE," +
		"FULLTEXT,FUNCTION,FUNCTIONS,BUILT IN,INDEX,INDEXES,KEY,LOOKUP,NODE,POINT,POPULATED,PRIVILEGE,PRIVILEGES,PROCEDURE,PROCEDURES," +
		"PROPERTY,RANGE,REL,RELATIONSHIP,ROLE,ROLES,SERVER,SERVERS,SETTING,SETTINGS,SUPPORTED,TEXT,TRANSACTION,TRANSACTIONS," +
		"UNIQUE,UNIQUENESS,USER,USERS,VECTOR"),
	"ALL":      quotedWords("CONSTRAINT,CONSTRAINTS,FUNCTION,FUNCTIONS,INDEX,INDEXES,PRIVILEGE,PRIVILEGES,ROLE,ROLES"),
	"BUILT":    quotedWords("IN"),
	"IN":       quotedWords("FUNCTION,FUNCTIONS"),
	"NODE":     quotedWords("EXIST,EXISTENCE,KEY,PROPERTY,UNIQUE,UNIQUENESS"),
	"PROPERTY": quotedWords("EXIST,EXISTENCE,TYPE"),
}

func init() {
	showWords["REL"], showWords["RELATIONSHIP"] = showWords["NODE"], showWords["NODE"]
	for _, kind := range []string{"BTREE", "FULLTEXT", "LOOKUP", "POINT", "RANGE", "TEXT", "VECTOR"} {
		showWords[kind] = quotedWords("INDEX,INDEXES")
	}
	for _, kind := range []string{"EXIST", "EXISTENCE", "EXISTS", "KEY", "TYPE", "UNIQUE", "UNIQUENESS"} {
		showWords[kind] = quotedWords("CONSTRAINT,CONSTRAINTS")
	}
}

// showWordsAfter returns the words that can follow one of the words of a SHOW
// command.
func (p *parser) showWordsAfter(word string) []string {
	words := showWords[word]
	var more []string
	switch {
	case word == "SHOW" && p.cypherVersion == "25":
		more = quotedWords("AUTH,CURRENT")
	case word == "SHOW":
		more = quotedWords("BTREE,CURRENT USER,EXISTS")
	case word == "CURRENT" && p.cypherVersion == "25":
		more = quotedWords("GRAPH TYPE,USER")
	case word == "CURRENT":
		more = quotedWords("USER")
	case word == "PROPERTY" && p.cypherVersion == "25":
		more = quotedWords("UNIQUE,UNIQUENESS")
	case (word == "NODE" || word == "RELATIONSHIP") && p.cypherVersion != "25":
		more = quotedWords("EXISTS")
	}
	return slices.Concat(words, more)
}

// ShowCommandError returns the error of a SHOW command that no handler knows,
// or nil if the command looks right. The version is that of a query without one.
func ShowCommandError(query, version string) error {
	tokens, err := lex(query)
	if err != nil {
		return nil
	}
	p := newParser(query, tokens)
	if p.parsePrefixes(&Query{}) != nil {
		return nil
	}
	if p.cypherVersion == "" {
		p.cypherVersion = version
	}
	if p.atKw("use") {
		p.pos++
		if _, err := p.parseUse(); err != nil {
			return nil
		}
	}
	if !p.atWord("show") {
		return nil
	}
	err = p.checkShowCommand()
	if placed, ok := err.(*placedError); ok {
		placed.text = query
	}
	return syntaxError(err)
}

func (p *parser) checkShowCommand() error {
	start := p.pos
	var removed error // the first word that Cypher 5 no longer has
	bare := true      // no kind of index or constraint
	word := "SHOW"
	for next := p.showWordsAfter(word); len(next) != 0; next = p.showWordsAfter(word) {
		p.pos++
		word = strings.ToUpper(p.peek().text)
		if p.peek().quoted || !slices.ContainsFunc(next, func(known string) bool {
			first, _, _ := strings.Cut(strings.Trim(known, "'"), " ")
			return first == word
		}) {
			return p.wrongInput(next...)
		}
		if word == "EXISTS" && removed == nil {
			removed = p.removedSyntax(p.pos, "`SHOW CONSTRAINTS` no longer allows the `EXISTS` keyword, please use `EXIST` or `PROPERTY EXISTENCE` instead.")
		}
		bare = bare && (word == "BTREE" || word == "EXISTS" || !slices.Contains(showWords[word], "'INDEX'") && !slices.Contains(showWords[word], "'CONSTRAINT'"))
	}
	btree := start + 1
	p.pos++
	table := "SHOW " + strings.TrimSuffix(word, "S") + "S"
	switch word {
	case "INDEX", "INDEXES":
		table = "SHOW INDEXES"
		if removed == nil && strings.EqualFold(p.toks[btree].text, "btree") {
			removed = p.removedSyntax(btree, "Invalid index type b-tree, please omit the `BTREE` filter.")
		}
		fallthrough
	case "CONSTRAINT", "CONSTRAINTS":
		if p.cypherVersion == "25" || !bare {
			break
		}
		if !p.atWord("brief") && !p.atWord("verbose") {
			p.follow("'BRIEF'", "'VERBOSE'")
			break
		}
		if !strings.EqualFold(p.toks[btree].text, "exists") {
			removed = p.removedSyntax(p.pos, "`"+table+"` no longer allows the `BRIEF` and `VERBOSE` keywords,\nplease omit `BRIEF` and use `YIELD *` instead of `VERBOSE`.")
		}
		if p.pos++; p.atWord("output") {
			p.pos++
		}
	case "FUNCTION", "FUNCTIONS", "PROCEDURE", "PROCEDURES":
		if !p.atWord("executable") {
			p.follow("'EXECUTABLE'")
			break
		}
		if p.pos++; !p.atWord("by") {
			p.follow("'BY'")
			break
		}
		p.pos++
		switch kind := p.peek().kind; {
		case p.atWord("current") && strings.EqualFold(p.peekN(1).text, "user"):
			p.pos++
		case kind != tIdent && kind != tKeyword:
			return p.wrongInput("an identifier", "'CURRENT USER'")
		}
		p.pos++
	case "SERVER", "SERVERS":
		if !p.endsCommand() && !p.atKw("yield") && !p.atKw("where") {
			return p.wrongInput("'WHERE'", "'YIELD'", "<EOF>")
		}
	case "SETTING", "SETTINGS", "TRANSACTION", "TRANSACTIONS":
		if p.atEOF() || p.at(tSemi) || p.atKw("yield") || p.atKw("where") {
			return nil
		}
		text := p.at(tString)
		if _, err := p.parseShowSelector(); err != nil {
			return nil
		}
		p.follow("an expression")
		if text {
			p.follow("','")
		}
	case "USER", "USERS", "ROLE", "ROLES":
		if !p.atEOF() && p.peekN(1).kind == tEOF {
			yield, defined := p.atWord("yield"), p.atWord("defined")
			p.pos++
			switch {
			case yield:
				return p.wrongInput("a variable name", "'*'", "','", "'PRIVILEGE'", "'PRIVILEGES'")
			case defined:
				return p.wrongInput("','", "'FUNCTION'", "'FUNCTIONS'", "'PRIVILEGE'", "'PRIVILEGES'")
			}
			return p.wrongInput("'PRIVILEGE'", "'PRIVILEGES'")
		}
		return nil
	default:
		return nil
	}
	if p.atKw("where") && p.peekN(1).kind == tEOF {
		p.pos++
		return p.wrongInput("an expression")
	}
	if p.atEOF() || p.at(tSemi) || p.atKw("yield") || p.atKw("where") {
		return removed
	}
	if p.cypherVersion != "25" {
		return p.wrongInput("'SHOW'", "'TERMINATE'", "'WHERE'", "'YIELD'", "<EOF>")
	}
	if p.startsClause(0) {
		return unnamedColumns(CallClause{Proc: table, at: p.sourceOffset(start)})
	}
	p.followClause()
	return p.wrongInput("'WHERE'", "'YIELD'", "<EOF>")
}
