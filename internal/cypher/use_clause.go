package cypher

import (
	"slices"
	"strings"
)

// parseUse parses what follows USE: a graph, which GRAPH can precede and
// parentheses can enclose.
func (p *parser) parseUse() (UseClause, error) {
	if p.atWord("graph") && !p.peek().quoted && p.graphFollows(1) {
		p.pos++
	}
	switch p.peek().kind {
	case tIdent, tKeyword, tLParen, tString, tParam:
	default:
		return UseClause{}, p.wrongInput("an identifier", "'('", "'GRAPH'")
	}
	graph, err := p.parsePostfix()
	return UseClause{Graph: graph}, err
}

// graphFollows reports whether the token at the offset starts the name of a
// graph and not a clause, before which GRAPH is itself the name.
func (p *parser) graphFollows(offset int) bool {
	token := p.peekN(offset)
	if token.kind != tKeyword || token.quoted {
		return token.kind == tIdent || token.kind == tLParen
	}
	return !slices.ContainsFunc(slices.Concat(clauseWords, newClauses, adminWords), func(words string) bool {
		first, _, _ := strings.Cut(strings.Trim(words, "'"), " ")
		return strings.EqualFold(first, token.text)
	})
}

// SplitUse splits a query at its leading USE clause: before has the execution
// prefix, and after the rest of the query. The rest need not be valid Cypher.
func SplitUse(query string) (before string, use UseClause, after string, found bool) {
	tokens, err := lex(query)
	if err != nil {
		tokens = append(tokens, token{kind: tEOF, start: len(query)})
	}
	p := newParser(query, tokens)
	if p.parsePrefixes(&Query{}) != nil || !p.atKw("use") {
		return query, UseClause{}, "", false
	}
	start := p.peek().start
	p.pos++
	use, err = p.parseUse()
	if err != nil || p.atEOF() {
		return query, UseClause{}, "", false
	}
	return query[:start], use, query[p.peek().start:], true
}

// Database returns the name of the graph.
func (c UseClause) Database(params Params) (string, error) {
	return resolveUseExpression(c.Graph, params)
}
