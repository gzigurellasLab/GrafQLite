package cypher

import (
	"fmt"
	"strings"
)

// skipAdmin consumes an admin statement (CREATE INDEX, SHOW, DROP ...) until
// the next clause boundary, returning a no-op clause.
func (p *parser) skipAdmin() (Clause, error) {
	// The cursor is on the trigger keyword (CREATE/DROP/SHOW); consume it so
	// the skip loop doesn't break immediately on it.
	p.pos++
	clauseStart := map[string]bool{
		"match": true, "optional": true, "where": true, "return": true,
		"create": true, "merge": true, "set": true, "remove": true,
		"delete": true, "detach": true, "with": true, "unwind": true,
		"foreach": true, "call": true, "union": true, "order": true,
		"limit": true, "skip": true, "yield": true, "drop": true, "show": true,
	}
	parenDepth, braceDepth, bracketDepth := 0, 0, 0
	for !p.atEOF() && !p.at(tSemi) {
		t := p.peek()
		if (t.kind == tRParen && parenDepth == 0) ||
			(t.kind == tRBrace && braceDepth == 0) ||
			(t.kind == tRBracket && bracketDepth == 0) {
			break
		}
		if parenDepth == 0 && braceDepth == 0 && bracketDepth == 0 && t.kind == tKeyword && clauseStart[t.text] {
			break
		}
		switch t.kind {
		case tLParen:
			parenDepth++
		case tRParen:
			parenDepth--
		case tLBrace:
			braceDepth++
		case tRBrace:
			braceDepth--
		case tLBracket:
			bracketDepth++
		case tRBracket:
			bracketDepth--
		}
		p.pos++
	}
	return NoopClause{}, nil
}

// parseCallClause parses CALL proc(args) [YIELD col [AS alias] ... | YIELD *]. When another
// clause follows (or a yield is given), the exposed columns are bound for later clauses;
// otherwise it is a standalone call and Parse appends an implicit RETURN of those columns.
func (p *parser) parseCallClause() (Clause, error) {
	first := p.clauseStart(p.pos - 1)
	optional := first < p.pos-1
	var scope []string
	if p.at(tLParen) {
		// Cypher 25: CALL (p, q) { ... }. Keep an explicit empty slice for
		// CALL () so semantic analysis can distinguish it from legacy CALL {}.
		scope = []string{}
		p.pos++
		if p.at(tStar) {
			p.pos++
			if !p.at(tRParen) {
				return nil, fmt.Errorf("cypher: '*' must be the only entry in a CALL scope clause")
			}
			scope = nil // (*) imports the complete outer scope.
		} else {
			seen := map[string]bool{}
			for !p.at(tRParen) {
				name, err := p.expectVariable()
				if err != nil {
					return nil, err
				}
				if seen[strings.ToLower(name)] {
					return nil, fmt.Errorf("cypher: variable %q is imported more than once in CALL scope clause", name)
				}
				seen[strings.ToLower(name)] = true
				scope = append(scope, name)
				if !p.at(tComma) {
					break
				}
				if err := p.skipListComma("an identifier"); err != nil {
					return nil, err
				}
			}
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return nil, err
		}
		open, err := p.expect(tLBrace, "'{'")
		if err != nil {
			return nil, err
		}
		clauses, err := p.parseSubqueryBody("CALL", scope, true)
		if err != nil {
			return nil, err
		}
		close, err := p.expect(tRBrace, "'}'")
		if err != nil {
			return nil, err
		}
		c := SubqueryClause{Clauses: clauses, Scope: scope, HasScopeClause: true, Source: p.subquerySource(open, close)}
		return p.parseSubquerySuffix(c)
	}
	if p.at(tLBrace) {
		open, err := p.expect(tLBrace, "'{'")
		if err != nil {
			return nil, err
		}
		clauses, err := p.parseSubqueryBody("CALL", nil, false)
		if err != nil {
			return nil, err
		}
		close, err := p.expect(tRBrace, "'}'")
		if err != nil {
			return nil, err
		}
		p.noteDeprecated(p.toks[first].start, deprecatedSubquery(clauses, optional))
		return p.parseSubquerySuffix(SubqueryClause{Clauses: clauses, Source: p.subquerySource(open, close)})
	}
	p.follow("'('", "'{'")
	namePart, err := p.expectName("an identifier")
	if err != nil {
		return nil, err
	}
	name := namePart
	for p.at(tDot) {
		p.pos++
		suffix, err := p.expectName("an identifier")
		if err != nil {
			return nil, err
		}
		name += "." + suffix
	}

	p.noteDeprecated(p.toks[first].start, deprecatedProcedure(name))
	var args []Expr
	argsProvided := false
	if p.at(tLParen) {
		argsProvided = true
		p.pos++
		for !p.at(tRParen) {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			args = append(args, e)
			if !p.at(tComma) {
				break
			}
			if err := p.skipListComma("an expression"); err != nil {
				return nil, err
			}
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return nil, err
		}
	}

	c := CallClause{Proc: name, Args: args, ArgsProvided: argsProvided, at: p.sourceOffset(first)}
	if p.atKw("yield") {
		p.pos++
		if p.at(tStar) {
			p.pos++
			c.YieldStar = true
		} else {
			p.follow("'*'")
		}
		for !c.YieldStar {
			column, err := p.expectVariable()
			if err != nil {
				return nil, err
			}
			at := p.sourceOffset(p.pos - 1)
			item := YieldItem{Col: column, at: at, variableAt: at}
			if p.atKw("as") {
				p.pos++
				if item.Alias, err = p.expectVariable(); err != nil {
					return nil, err
				}
				item.variableAt = p.sourceOffset(p.pos - 1)
			}
			c.Yields = append(c.Yields, item)
			if !p.at(tComma) {
				break
			}
			p.pos++
		}
	}

	// A call is "in query" when another clause keyword follows it.
	follows := false
	switch p.peek().kind {
	case tSemi:
		follows = false
	default:
		if !p.atEOF() && p.peek().kind == tKeyword {
			follows = true
		} else if !p.atEOF() && !p.at(tSemi) {
			follows = true
		}
	}
	c.InQuery = follows
	return c, nil
}

// parseSubqueryBody parses the clauses between the braces of a subquery.
func (p *parser) parseSubqueryBody(kind string, scope []string, hasScopeClause bool) ([]Clause, error) {
	start := tokenStart(p.peek())
	clauses, err := p.parseClauses()
	if err != nil {
		return nil, err
	}
	if len(clauses) == 0 {
		if p.cypherVersion == "25" {
			p.follow("'WHEN'")
		}
		return nil, p.wrongClause(true, false)
	}
	if !p.atKw("union") {
		return clauses, nil
	}
	first := &Query{}
	for last := first; ; {
		for _, clause := range clauses {
			if _, next := clause.(NextClause); next {
				return nil, fmt.Errorf("cypher: NEXT cannot be combined with UNION in a subquery")
			}
		}
		last.Clauses = clauses
		if end := tokenStart(p.peek()); start >= 0 && start <= end && end <= len(p.src) {
			last.Source = strings.TrimSpace(p.src[start:end])
		}
		if !p.atKw("union") {
			return []Clause{UnionClause{Query: first, Scope: scope, HasScopeClause: hasScopeClause}}, nil
		}
		last.unionAt = p.sourceOffset(p.pos)
		p.pos++
		if p.atKw("all") {
			p.pos++
			last.UnionAll = true
		} else if p.atKw("distinct") {
			p.pos++
		}
		start = tokenStart(p.peek())
		if clauses, err = p.parseClauses(); err != nil {
			return nil, err
		}
		if len(clauses) == 0 {
			return nil, p.wrongClause(true, false)
		}
		last.Union = &Query{}
		last = last.Union
	}
}

func (p *parser) subquerySource(open, close token) string {
	start, end := open.pos+1, close.pos
	if start < 0 || end < start || end > len(p.src) {
		return ""
	}
	return strings.TrimSpace(p.src[start:end])
}

func (p *parser) parseSubquerySuffix(c SubqueryClause) (Clause, error) {
	if !p.atKw("in") {
		return c, nil
	}
	p.pos++
	c.InTransactions = true
	if !p.atKw("concurrent") && !p.atKw("transactions") {
		concurrency, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Concurrency = concurrency
		if err := p.expectKw("concurrent"); err != nil {
			return nil, err
		}
		c.Concurrent = true
	} else if p.atKw("concurrent") {
		p.pos++
		c.Concurrent = true
	}
	if err := p.expectKw("transactions"); err != nil {
		return nil, err
	}
	if p.atKw("of") {
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.BatchSize = e
		word, err := p.expectName("'ROW' or 'ROWS'")
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(word, "row") && !strings.EqualFold(word, "rows") {
			return nil, fmt.Errorf("cypher: expected ROW or ROWS, got %q", word)
		}
	}
	sawOnError, sawReportStatus := false, false
	for p.atKw("on") || p.atKw("report") || p.atKw("disjoint") {
		if p.atKw("disjoint") {
			// DISJOINT BY batch scheduling was introduced with Cypher 25.
			p.requiresCypher25 = true
			if c.DisjointMode != "" || len(c.DisjointBy) != 0 {
				return nil, fmt.Errorf("cypher: DISJOINT BY may only be specified once")
			}
			p.pos++
			if err := p.expectKw("by"); err != nil {
				return nil, err
			}
			if p.atKw("none") || p.atKw("auto") {
				c.DisjointMode = strings.ToUpper(p.next().text)
				continue
			}
			if _, err := p.expect(tLParen, "'('"); err != nil {
				return nil, err
			}
			for {
				expression, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				c.DisjointBy = append(c.DisjointBy, expression)
				if !p.at(tComma) {
					break
				}
				p.pos++
			}
			if _, err := p.expect(tRParen, "')'"); err != nil {
				return nil, err
			}
			if len(c.DisjointBy) == 0 {
				return nil, fmt.Errorf("cypher: DISJOINT BY requires at least one expression")
			}
			c.DisjointMode = "EXPRESSIONS"
			continue
		}
		if p.atKw("report") {
			if sawReportStatus {
				return nil, fmt.Errorf("cypher: REPORT STATUS may only be specified once")
			}
			sawReportStatus = true
			p.pos++
			if err := p.expectKw("status"); err != nil {
				return nil, err
			}
			if err := p.expectKw("as"); err != nil {
				return nil, err
			}
			name, err := p.expectVariable()
			if err != nil {
				return nil, err
			}
			c.ReportStatus = name
			continue
		}
		if sawOnError {
			return nil, fmt.Errorf("cypher: ON ERROR may only be specified once")
		}
		sawOnError = true
		p.pos++
		if err := p.expectKw("error"); err != nil {
			return nil, err
		}
		mode, err := p.expectName("'BREAK', 'CONTINUE', 'FAIL' or 'RETRY'")
		if err != nil {
			return nil, err
		}
		c.OnError = strings.ToUpper(mode)
		switch c.OnError {
		case "CONTINUE", "BREAK", "FAIL":
		case "RETRY":
			hasFor := false
			if p.atKw("for") {
				p.pos++
				hasFor = true
			}
			// The timeout is a Cypher value expression, not just a number or
			// parameter. Do not consume the following error/report options when
			// no timeout was supplied.
			startsRetryDuration := p.retryDurationExpressionMayStart()
			if hasFor || startsRetryDuration {
				duration, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				unit, err := p.expectName("an identifier")
				if err != nil {
					return nil, err
				}
				if !strings.EqualFold(unit, "sec") && !strings.EqualFold(unit, "second") && !strings.EqualFold(unit, "seconds") {
					return nil, fmt.Errorf("cypher: retry duration unit must be seconds")
				}
				c.RetryFor = duration
			}
			if p.atKw("then") {
				p.pos++
				fallback, err := p.expectName("'BREAK', 'CONTINUE' or 'FAIL'")
				if err != nil {
					return nil, err
				}
				c.RetryThen = strings.ToUpper(fallback)
				if c.RetryThen != "CONTINUE" && c.RetryThen != "BREAK" && c.RetryThen != "FAIL" {
					return nil, fmt.Errorf("cypher: invalid retry fallback mode %q", fallback)
				}
			}
		default:
			return nil, fmt.Errorf("cypher: invalid ON ERROR mode %q", mode)
		}
	}
	return c, nil
}

func (p *parser) retryDurationExpressionMayStart() bool {
	token := p.peek()
	switch token.kind {
	case tNumber, tParam, tIdent, tString, tInterpolatedString, tLParen, tLBracket, tLBrace, tPlus, tMinus:
		return true
	case tKeyword:
		switch strings.ToLower(token.text) {
		case "then", "report", "on", "disjoint",
			"return", "with", "match", "optional", "unwind", "call", "create", "merge",
			"set", "remove", "delete", "detach", "foreach", "load", "use", "finish",
			"insert", "filter", "let", "for", "offset", "skip", "limit", "order", "yield",
			"next", "search", "show", "drop", "alter", "grant", "deny", "revoke", "start",
			"stop", "terminate":
			return false
		default:
			// TRUE/FALSE/NULL, CASE, NOT, and expression keywords are valid
			// starts; the evaluator performs the numeric-duration check.
			return true
		}
	default:
		return false
	}
}

// synthesizeStandaloneCall appends an implicit RETURN of the call's exposed columns (in order)
// when a procedure call is the entire query.
func (p *parser) synthesizeStandaloneCall(q *Query) {
	if !isOnlyClause(q.Clauses) {
		return
	}
	last := len(q.Clauses) - 1
	c, ok := q.Clauses[last].(CallClause)
	if !ok || c.InQuery {
		return
	}
	c.Standalone = true
	q.Clauses[last] = c
	names := make([]string, 0, len(c.Yields))
	for _, y := range c.Yields {
		nm := y.Col
		if y.Alias != "" {
			nm = y.Alias
		}
		names = append(names, nm)
	}
	if len(names) == 0 || c.YieldStar {
		if outs, ok2 := procOutputs(c.Proc); ok2 {
			// For YIELD * (or no explicit yield), expose every declared output column in order.
			if c.YieldStar || len(names) == 0 {
				names = append([]string(nil), outs...)
			} else {
				_ = outs
			}
		}
	}
	items := make([]ReturnItem, 0, len(names))
	for _, n := range names {
		items = append(items, ReturnItem{Expr: VarExpr{Name: n}, Alias: n})
	}
	if len(items) == 0 {
		return
	}
	q.Clauses = append(q.Clauses, ReturnClause{Projection: Projection{Items: items}})
}

// clauseStart returns the position of the first word of the clause whose main
// word is at the given one: OPTIONAL belongs to the clause.
func (p *parser) clauseStart(at int) int {
	if at > 0 && p.toks[at-1].kind == tKeyword && strings.EqualFold(p.toks[at-1].text, "optional") {
		return at - 1
	}
	return at
}
