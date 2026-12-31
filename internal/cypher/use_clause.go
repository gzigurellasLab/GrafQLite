package cypher

import (
	"slices"
	"strings"
)

// parseUse parses what follows USE: a graph, which GRAPH can precede and
// parentheses can enclose.
func (p *parser) parseUse() (UseClause, error) {
	at := p.sourceOffset(p.pos - 1)
	if p.atWord("graph") && !p.peek().quoted && p.graphFollows(1) {
		p.pos++
	}
	switch p.peek().kind {
	case tIdent, tKeyword, tLParen, tString, tParam:
	default:
		return UseClause{}, p.wrongInput("an identifier", "'('", "'GRAPH'")
	}
	p.afterUse = p.pos + 1
	graph, err := p.parsePostfix()
	return UseClause{Graph: graph, at: at}, err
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

// checkUnionGraphs checks the USE of the later parts of a UNION, if the first
// part has none and so runs on the database of the query.
func checkUnionGraphs(q *Query, params Params) error {
	current, _ := params[ResolvedDatabaseParam].(string)
	if _, selected := firstUse(q); selected || current == "" {
		return nil
	}
	for part := q.Union; part != nil; part = part.Union {
		if use, selected := firstUse(part); selected {
			if err := validateLocalUseTarget(params, use, nil, current); err != nil {
				return err
			}
		}
	}
	return nil
}

func firstUse(q *Query) (UseClause, bool) {
	if len(q.Clauses) == 0 {
		return UseClause{}, false
	}
	use, ok := q.Clauses[0].(UseClause)
	return use, ok
}

func misplacedUse(use UseClause) error {
	return errorAt(use.at, "42N73", nil, "USE clause must be either the first clause in a (sub-)query or preceded by an importing WITH clause in a sub-query.")
}

// checkGraphAfterNext checks that the USE after a NEXT names the database that
// the query runs on: what follows is a part of the same transaction.
func checkGraphAfterNext(params Params, next NextClause) error {
	current, _ := params[ResolvedDatabaseParam].(string)
	if next.use == nil || current == "" {
		return nil
	}
	name, err := resolveUseExpression(next.use, params)
	if err != nil || isCurrentDatabase(params, name, current) {
		return err
	}
	return notInSubquery(name)
}

// followsUseSystem reports whether the clauses start with USE system in Cypher 25. A
// SHOW command after it is a clause, also SHOW DATABASES and SHOW CURRENT USER.
func (p *parser) followsUseSystem(clauses []Clause) bool {
	if len(clauses) == 0 || !strings.EqualFold(p.cypherVersion, "25") {
		return false
	}
	use, ok := clauses[0].(UseClause)
	if !ok {
		return false
	}
	name, ok := use.Graph.(VarExpr)
	return ok && strings.EqualFold(name.Name, "system")
}
