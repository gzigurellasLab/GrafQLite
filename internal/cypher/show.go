package cypher

import (
	"errors"
	"slices"
	"strings"
)

// ShowQuery returns the query that a SHOW command runs on the rows of its
// table: SHOW … YIELD a, b AS c WHERE … is WITH a, b AS c WHERE … RETURN a, c.
// It reports false when the command has neither YIELD nor WHERE.
func ShowQuery(command string) (string, bool) {
	command, err := DecodeUnicodeEscapes(command)
	if err != nil {
		return "", false
	}
	toks, err := lex(command)
	if err != nil {
		return "", false
	}
	depth := 0
	for _, token := range toks {
		switch token.kind {
		case tLParen, tLBrace, tLBracket:
			depth++
		case tRParen, tRBrace, tRBracket:
			depth--
		case tIdent, tKeyword:
			if depth != 0 || token.quoted {
				continue
			}
			switch strings.ToLower(token.text) {
			case "yield":
				view, err := ShowSource{}.View(command[token.end:])
				return view.Query, err == nil
			case "where":
				view, err := ShowSource{}.View("* " + command[token.start:])
				return view.Query, err == nil
			}
		}
	}
	return "", false
}

// ShowSource is the table that a SHOW command returns without YIELD and WHERE.
type ShowSource struct {
	Columns []string // nil if they are not known. Then a star stays in the query
	Version string   // of the command
	// Administration is set for commands about users, roles, privileges, servers
	// and aliases. For Neo4j, their columns are variables.
	Administration bool
}

// endOfPredicate closes the brackets around the condition of a SHOW command. The
// condition can end with a comment.
const endOfPredicate = "\n)"

// ShowView is a query on the rows of a table.
type ShowView struct {
	Query   string
	Columns []string // those of the table that it can use

	text       string // what stands after YIELD
	start, end int    // where the text and the query continue after the columns of YIELD
}

// Locate gives an error of the query its place in the SHOW command.
func (v ShowView) Locate(err error) error {
	var placed *placedError
	if !errors.As(err, &placed) {
		return err
	}
	query := strings.Index(placed.text, v.Query)
	offset := placed.offset - query - v.end
	if query < 0 || offset < 0 || v.start+offset > len(v.text) {
		return err
	}
	if part := v.text[v.start : v.start+offset]; strings.HasPrefix(v.Query[v.end:], part) {
		// What CanonicalShowCommand adds is not in the command.
		placed.place = place{text: strings.TrimSuffix(v.text, endOfPredicate), offset: v.start + offset}
	}
	return err
}

func (t ShowSource) unknownColumn(at sourceOffset, name string) error {
	if t.Administration {
		return undefinedVariableAt(at, name)
	}
	return unknownShowColumn(at, name, t.Columns)
}

// View returns the query for the text after YIELD in a SHOW command.
func (t ShowSource) View(text string) (view ShowView, err error) {
	defer func() { err = syntaxError(err) }()
	text, err = DecodeUnicodeEscapes(text)
	if err != nil {
		return view, err
	}
	toks, err := lex(text)
	if err != nil {
		return view, err
	}
	p := newParser(text, toks)
	p.cypherVersion = t.Version
	view, err = t.view(p)
	if placed, ok := err.(*placedError); ok && placed.text == "" {
		placed.text = text
	}
	return view, err
}

func (t ShowSource) view(p *parser) (view ShowView, err error) {
	text, toks, columns := p.src, p.toks, t.Columns
	var used []string
	with, names := "*", "*"
	if p.at(tStar) {
		p.pos++
		if columns != nil {
			with = quotedNames(columns)
			names, used = with, columns
		}
	} else {
		if kind := p.peek().kind; kind != tIdent && kind != tKeyword {
			return view, p.wrongInput("a variable name", "'*'")
		}
		var aliases, items []string
		for {
			at := p.sourceOffset(p.pos)
			source, err := p.expectVariable()
			if err != nil {
				return view, err
			}
			if columns != nil && !slices.Contains(columns, source) {
				return view, t.unknownColumn(at, source)
			}
			alias, item := source, quotedNames([]string{source})
			p.follow("','", "'AS'")
			if p.atKw("as") {
				p.pos++
				at = p.sourceOffset(p.pos)
				if alias, err = p.expectVariable(); err != nil {
					return view, err
				}
				p.follow("','")
				item += " AS " + quotedNames([]string{alias})
			}
			if index := slices.Index(aliases, alias); index >= 0 {
				if items[index] == item && p.at(tComma) {
					p.pos++
					continue
				}
				if items[index] == item {
					break
				}
				return view, sameColumnNames(at)
			}
			aliases, items = append(aliases, alias), append(items, item)
			if !slices.Contains(used, source) {
				used = append(used, source)
			}
			if !p.at(tComma) {
				break
			}
			p.pos++
		}
		with, names = strings.Join(items, ", "), quotedNames(aliases)
	}
	query := "WITH " + with
	view = ShowView{Columns: used, text: text, start: p.peek().start, end: len(query) + 1}
	if !p.at(tEOF) && !p.at(tSemi) {
		if !p.continuesYield() {
			if p.cypherVersion == "25" {
				p.followClause()
			}
			return view, p.wrongInput("'ORDER BY'", "'LIMIT'", "'OFFSET'", "'RETURN'", "'SKIP'", "'WHERE'", "<EOF>")
		}
		rest := p.pos
		tail := text[p.peek().start:]
		// A star has the columns in the order of YIELD, not sorted by name.
		if parsed, err := Parse(query + " " + tail); err == nil && len(parsed.Clauses) == 2 {
			if projection, ok := parsed.Clauses[1].(ReturnClause); ok && projection.Star {
				star := rest
				for index := rest; index < len(toks); index++ {
					if toks[index].kind == tStar && (p.keywordAt(index-1, "return") || p.keywordAt(index-1, "distinct") && p.keywordAt(index-2, "return")) {
						star = index
					}
				}
				tail = text[p.peek().start:toks[star].start] + names + text[toks[star].end:]
			}
		}
		query += " " + tail
	}
	// YIELD without another clause returns its columns.
	returned := strings.TrimSuffix(strings.TrimSpace(query), ";") + "\nRETURN " + names
	if parsed, err := Parse(returned); err == nil && len(parsed.Clauses) == 2 && parsed.Union == nil && parsed.NextQuery == nil {
		view.Query = returned
		return view, nil
	}
	view.Query = query
	if _, err = Parse(query); err != nil && p.cypherVersion == "25" {
		if _, now := Parse("CYPHER 25 " + query); now != nil {
			err = now // it names what can stand there in this version
		}
	}
	return view, view.Locate(err)
}

// continuesYield reports whether the next token can stand after the columns of
// YIELD. All clauses can, also in Cypher 5.
func (p *parser) continuesYield() bool {
	word := "'" + strings.ToUpper(p.peek().text) + "'"
	return !p.peek().quoted && (p.atWord("order") || p.atWord("limit") || p.atWord("offset") || p.atWord("skip") || p.atWord("where") ||
		p.atWord("union") || p.atWord("next") || p.atWord("load") || slices.Contains(clauseWords, word) || slices.Contains(newClauses, word))
}

func (p *parser) keywordAt(index int, word string) bool {
	return index >= 0 && p.toks[index].kind == tKeyword && strings.EqualFold(p.toks[index].text, word)
}

func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return strings.Join(quoted, ", ")
}

// showDefaultColumns has the columns of the SHOW commands that have others
// behind YIELD *.
var showDefaultColumns = map[string][]string{
	"FUNCTIONS":    {"name", "category", "description"},
	"PROCEDURES":   {"name", "description", "mode", "worksOnSystem"},
	"INDEXES":      {"id", "name", "state", "populationPercent", "type", "entityType", "labelsOrTypes", "properties", "indexProvider", "owningConstraint", "lastRead", "readCount"},
	"CONSTRAINTS":  {"id", "name", "type", "entityType", "labelsOrTypes", "properties", "ownedIndex", "propertyType"},
	"TRANSACTIONS": {"database", "transactionId", "currentQueryId", "connectionId", "clientAddress", "username", "currentQuery", "startTime", "status", "elapsedTime"},
	"DATABASES":    {"name", "type", "aliases", "access", "address", "role", "writer", "requestedStatus", "currentStatus", "statusMessage", "default", "home", "constituents"},
	"CURRENT USER": {"user", "roles", "passwordChangeRequired", "suspended", "home"},
	// SHOW DEFAULT DATABASE and SHOW HOME DATABASE
	"SCOPED DATABASE": {"name", "type", "aliases", "access", "address", "role", "writer", "requestedStatus", "currentStatus", "statusMessage", "constituents"},
	"SETTINGS":        {"name", "value", "isDynamic", "defaultValue", "description"},
}

var showQualifiers = strings.Fields("ALL BUILT IN USER DEFINED FULLTEXT LOOKUP POINT RANGE TEXT VECTOR NODE RELATIONSHIP REL PROPERTY UNIQUE UNIQUENESS EXIST EXISTENCE TYPE KEY")

// readShowHead reads the start of a SHOW command. The head is its one form, such
// as SHOW RANGE INDEXES, and the noun is INDEXES. It reports false for the
// commands that have no table in showDefaultColumns.
func (p *parser) readShowHead() (head, noun string, ok bool) {
	if !p.atWord("show") {
		return "", "", false
	}
	p.pos++
	if p.atWord("database") || p.atWord("databases") {
		return "", "", false // see ParseShowDatabases
	}
	if p.atWord("all") {
		p.pos++
	}
	var words []string
	for noun == "" {
		if !p.atName(0) || p.peek().quoted {
			return "", "", false
		}
		word := strings.ToUpper(p.next().text)
		for _, plural := range []string{word, word + "S", word + "ES"} {
			if _, ok := showDefaultColumns[plural]; ok {
				noun, word = plural, plural
				break
			}
		}
		// SHOW USER index PRIVILEGES has a user with the name index.
		if noun == "" && !slices.Contains(showQualifiers, word) || word == "USER" && !p.atWord("defined") {
			return "", "", false
		}
		words = append(words, word)
	}
	return "SHOW " + strings.Join(words, " "), noun, true
}

// namesAllUsers reports whether the command starts with SHOW USER and not with
// the name of a user after it, as SHOW USER ada PRIVILEGES does.
func (p *parser) namesAllUsers() bool {
	user := p.peekN(1)
	if user.quoted || !strings.EqualFold(user.text, "user") {
		return false
	}
	after := p.peekN(2)
	if after.kind == tEOF || after.kind == tSemi {
		return true
	}
	next := p.peekN(3)
	return !after.quoted && slices.ContainsFunc([]string{"yield", "where", "with", "as"}, func(word string) bool {
		return strings.EqualFold(after.text, word)
	}) && !strings.EqualFold(next.text, "privilege") && !strings.EqualFold(next.text, "privileges") && next.kind != tComma
}

// CanonicalShowCommand writes a SHOW command in the one form that its handlers
// know: SHOW ALL INDEX WHERE … is SHOW INDEXES YIELD * WHERE (…). It returns
// other queries unchanged. The columns depend on the version of Cypher.
func CanonicalShowCommand(command, version string) string {
	toks, err := lex(command)
	if err != nil {
		return command
	}
	p := &parser{toks: toks, src: command}
	if p.atWord("show") && p.namesAllUsers() {
		return "SHOW USERS" + command[toks[1].end:]
	}
	head, noun, ok := p.readShowHead()
	if !ok {
		return command
	}
	start, depth := p.peek().start, 0
	for ; !p.at(tEOF); p.pos++ {
		switch p.peek().kind {
		case tLParen, tLBrace, tLBracket:
			depth++
		case tRParen, tRBrace, tRBracket:
			depth--
		}
		if depth != 0 || p.peek().quoted || p.peekN(1).kind == tEOF || !p.atWord("yield") && !p.atWord("where") {
			continue
		}
		if selector := strings.TrimSpace(command[start:p.peek().start]); selector != "" {
			head += " " + selector
		}
		if p.atWord("yield") {
			return head + " YIELD " + strings.TrimSpace(command[p.peek().end:])
		}
		columns := quotedNames(ShowDefaultColumns(noun, version))
		predicate := strings.TrimSuffix(strings.TrimSpace(command[p.peek().end:]), ";")
		// In brackets, because no other clause can follow without YIELD.
		return head + " YIELD " + columns + " WHERE (" + predicate + endOfPredicate
	}
	if start == 0 {
		return head
	}
	return strings.TrimSpace(head + " " + strings.TrimSpace(command[start:]))
}

// ShowDefaultColumns returns the columns of a SHOW command without YIELD, for
// a table such as INDEXES that has others too.
func ShowDefaultColumns(noun, version string) []string {
	columns := slices.Clone(showDefaultColumns[noun])
	if noun == "CONSTRAINTS" && version == "25" {
		columns = slices.Insert(columns, slices.Index(columns, "ownedIndex"), "enforcedLabel")
	}
	return columns
}
