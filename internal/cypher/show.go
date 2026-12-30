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
			source, err := p.expectName("column name")
			if err != nil {
				return "", nil, err
			}
			if columns != nil && !slices.Contains(columns, source) {
				return "", nil, fmt.Errorf("cypher: trying to YIELD non-existing column: `%s`", source)
			}
			alias, item := source, quotedNames([]string{source})
			if p.atKw("as") {
				p.pos++
				if alias, err = p.expectName("alias"); err != nil {
					return "", nil, err
				}
				item += " AS " + quotedNames([]string{alias})
			}
			if slices.Contains(aliases, alias) {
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
