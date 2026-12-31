package cypher

import (
	"fmt"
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
				query, _, err := ShowYieldQuery(command[token.end:], nil)
				return query, err == nil
			case "where":
				query, _, err := ShowYieldQuery("* "+command[token.start:], nil)
				return query, err == nil
			}
		}
	}
	return "", false
}

// ShowYieldQuery returns the query for the text after YIELD in a SHOW command,
// and the columns of the table that it can use. Without columns to check
// against, a star stays in the query.
func ShowYieldQuery(text string, columns []string) (query string, used []string, err error) {
	defer func() { err = syntaxError(err) }()
	text, err = DecodeUnicodeEscapes(text)
	if err != nil {
		return "", nil, err
	}
	toks, err := lex(text)
	if err != nil {
		return "", nil, err
	}
	p := &parser{toks: toks, src: text}
	with, names := "*", "*"
	if p.at(tStar) {
		p.pos++
		if columns != nil {
			with = quotedNames(columns)
			names, used = with, columns
		}
	} else {
		var aliases, items []string
		for {
			source, err := p.expectVariable()
			if err != nil {
				return "", nil, err
			}
			if columns != nil && !slices.Contains(columns, source) {
				return "", nil, fmt.Errorf("cypher: trying to YIELD non-existing column: `%s`", source)
			}
			alias, item := source, quotedNames([]string{source})
			if p.atKw("as") {
				p.pos++
				if alias, err = p.expectVariable(); err != nil {
					return "", nil, err
				}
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
				return "", nil, fmt.Errorf("cypher: variable `%s` already declared", alias)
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
	query = "WITH " + with
	if !p.at(tEOF) && !p.at(tSemi) {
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
		return returned, used, nil
	}
	_, err = Parse(query)
	return query, used, err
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
		return head + " YIELD " + columns + " WHERE (" + predicate + "\n)"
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
