package cypher

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// literalsRead has the literals that the parser has read by their place in the
// query, with the text that replaces them.
type literalsRead map[int]hiddenLiteral

type hiddenLiteral struct {
	end  int
	text string
}

// hide replaces the literals in a text.
func (l literalsRead) hide(src string) string {
	var text strings.Builder
	written := 0
	for _, start := range slices.Sorted(maps.Keys(l)) {
		if start < written {
			continue // a part of the previous one
		}
		text.WriteString(src[written:start])
		text.WriteString(l[start].text)
		written = l[start].end
	}
	text.WriteString(src[written:])
	return text.String()
}

// readLiteral notes the literal that begins at a token and ends before the
// current one, if somebody wants to hide it.
func (p *parser) readLiteral(start int) {
	if p.literals != nil {
		p.literals[p.toks[start].start] = hiddenLiteral{p.toks[p.pos-1].end, hiddenPassword}
	}
}

// parseRowCount reads the expression of SKIP or LIMIT. Its literals are never
// hidden, since they say nothing about the data.
func (p *parser) parseRowCount() (Expr, error) {
	defer func(literals literalsRead) { p.literals = literals }(p.literals)
	p.literals = nil
	return p.parseExpr()
}

var startsAdministration = regexp.MustCompile(`(?i)^\s*(ALTER|CREATE|DENY|DISABLE|DROP|DRYRUN|ENABLE|GRANT|REALLOCATE|RENAME|REVOKE|SHOW|START|STOP|TERMINATE)\b`)

// HideLiterals returns a query with ****** in place of its literals. It returns
// "" for a query with a mistake, because nobody knows what is a literal there.
func HideLiterals(query string) string {
	src, err := DecodeUnicodeEscapes(query)
	if err != nil {
		return ""
	}
	toks, err := lex(src)
	if err != nil {
		return ""
	}
	literals := literalsRead{}
	p := newParser(src, toks)
	p.literals = literals
	parsed, err := p.readStatement()
	if err == nil && !IsCommandPlaceholder(parsed) {
		return literals.hide(src)
	}
	_, command, err := SplitPrefix(src)
	if err != nil || !startsAdministration.MatchString(command) {
		if newer := "CYPHER 25 "; !hasPrefix(src) { // the default language can be 25
			return strings.TrimPrefix(HideLiterals(newer+src), newer)
		}
		return ""
	}
	// Names can be texts in administration commands, but so can secrets.
	clear(literals)
	for _, t := range toks {
		if t.start >= len(src)-len(command) && (t.kind == tString || t.kind == tNumber) {
			literals[t.start] = hiddenLiteral{t.end, hiddenPassword}
		}
	}
	return literals.hide(src)
}
