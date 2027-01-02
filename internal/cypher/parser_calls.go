package cypher

import (
	"slices"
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
		"limit": true, "skip": true, "yield": true, "drop": true, "show": true, "terminate": true,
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
			scope = nil // (*) imports the complete outer scope.
		} else {
			p.follow("')'", "'*'")
			for expected := "a variable name"; !p.at(tRParen); {
				name, err := p.expectName(expected)
				if err != nil {
					return nil, err
				}
				scope = appendUniqueColumn(scope, variableName(token{kind: tIdent, text: name}))
				if !p.at(tComma) {
					break
				}
				if p.cypherVersion != "25" {
					expected = "an identifier"
				}
				if err := p.skipListComma(expected); err != nil {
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
		c := SubqueryClause{Clauses: clauses, Scope: scope, HasScopeClause: true, Source: p.subquerySource(open, close), firstUses: p.firstUses(open.start, close.start)}
		if optional {
			p.noteOptional(p.toks[first].start, redundantOptionalSubquery(clauses))
		}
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
		if optional {
			p.noteOptional(p.toks[first].start, redundantOptionalSubquery(clauses))
		}
		return p.parseSubquerySuffix(SubqueryClause{Clauses: clauses, Source: p.subquerySource(open, close), firstUses: p.firstUses(open.start, close.start)})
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
	if optional {
		p.noteOptional(p.toks[first].start, redundantOptionalProcedure(name))
	}
	var args []Expr
	argsProvided := false
	if p.at(tLParen) {
		argsProvided = true
		p.pos++
		p.follow("')'")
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
	p.follow("'YIELD'")
	if p.atKw("yield") {
		if err := p.parseYield(&c); err != nil {
			return nil, err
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

// parseYield parses YIELD and the columns after it.
func (p *parser) parseYield(c *CallClause) error {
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
			return err
		}
		at := p.sourceOffset(p.pos - 1)
		item := YieldItem{Col: column, at: at, variableAt: at}
		if p.atKw("as") {
			p.pos++
			if item.Alias, err = p.expectVariable(); err != nil {
				return err
			}
			item.variableAt = p.sourceOffset(p.pos - 1)
		}
		c.Yields = append(c.Yields, item)
		if !p.at(tComma) {
			break
		}
		p.pos++
	}
	return nil
}

// parseSubqueryBody parses the clauses between the braces of a subquery.
func (p *parser) parseSubqueryBody(kind string, scope []string, hasScopeClause bool) ([]Clause, error) {
	at := p.sourceOffset(p.pos)
	start := tokenStart(p.peek())
	clauses, err := p.parseUnionPart(kind, hasScopeClause)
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
		return p.joinClauses(clauses), nil
	}
	if err := p.checkNextInSubquery(at, clauses, hasScopeClause); err != nil {
		return nil, err
	}
	// NEXT before a UNION gives its rows to each part, and NEXT after a UNION
	// gets the rows of all parts.
	var done []Clause
	first := &Query{}
	last := first
	startUnion := func(clauses []Clause) {
		before := 0
		for i := len(clauses) - 1; i >= 0 && before == 0; i-- {
			if next, ok := clauses[i].(NextClause); ok {
				before, start = i+1, next.end
			}
		}
		done = p.joinClauses(done, clauses[:before])
		first = &Query{Clauses: p.joinClauses(clauses[before:])}
		last = first
	}
	startUnion(clauses)
	endAt := func(part *Query, end int) {
		part.firstUses = p.firstUses(start, end)
		if start >= 0 && start <= end && end <= len(p.src) {
			part.Source = p.sourceBetween(start, end)
		}
	}
	for p.atKw("union") {
		endAt(last, tokenStart(p.peek()))
		last.unionAt = p.sourceOffset(p.pos)
		p.pos++
		if p.atKw("all") {
			p.pos++
			last.UnionAll = true
		} else if p.atKw("distinct") {
			p.pos++
		}
		start = tokenStart(p.peek())
		if clauses, err = p.parseUnionPart(kind, hasScopeClause); err != nil {
			return nil, err
		}
		if len(clauses) == 0 {
			return nil, p.wrongClause(true, false)
		}
		if err := p.checkNextInSubquery(at, clauses, hasScopeClause); err != nil {
			return nil, err
		}
		last.Union = &Query{}
		last = last.Union
		i := slices.IndexFunc(clauses, isNext)
		if i < 0 {
			last.Clauses = p.joinClauses(clauses)
			continue
		}
		next := clauses[i].(NextClause)
		last.Clauses = p.joinClauses(clauses[:i])
		endAt(last, next.start)
		done = p.joinClauses(done, unionOfTable(first), clauses[i:i+1])
		start = next.end
		if !p.atKw("union") {
			return p.joinClauses(done, clauses[i+1:]), nil
		}
		startUnion(clauses[i+1:])
	}
	endAt(last, tokenStart(p.peek()))
	if len(done) != 0 {
		return p.joinClauses(done, unionOfTable(first)), nil
	}
	return []Clause{UnionClause{Query: first, Scope: scope, HasScopeClause: hasScopeClause}}, nil
}

// groupClause is a query between braces that is a part of another one. The
// parser puts its clauses in its place once it knows where the parts end.
type groupClause struct{ clauses []Clause }

func (groupClause) isClause() {}

// parseUnionPart parses the clauses up to a UNION, or to the end. Each query
// before or after a NEXT can be a group.
func (p *parser) parseUnionPart(kind string, hasScopeClause bool) ([]Clause, error) {
	var part []Clause
	for {
		if !p.at(tLBrace) {
			first := p.pos
			clauses, err := p.parseClauses()
			if err != nil {
				return nil, err
			}
			if len(part) == 0 {
				if err := p.putUseFirst(first, clauses, kind, hasScopeClause); err != nil {
					return nil, err
				}
			}
			if part = p.joinParts(part, clauses); !p.at(tLBrace) || len(clauses) == 0 {
				if len(clauses) == 0 && len(part) != 0 {
					return nil, p.wrongClause(true, false)
				}
				return part, nil
			}
		}
		if !hasScopeClause {
			const message = "42N3C: Not possible to enclose { ... } in 'CALL { ... }'. Use 'CALL () { ... }' instead."
			return nil, errorAt(p.sourceOffset(p.pos), "42N3C", nil, message)
		}
		group, err := p.parseGroup()
		if err != nil {
			return nil, err
		}
		part = append(part, groupClause{group})
		if !p.atKw("next") {
			return part, nil
		}
		next, err := p.parseOneClause()
		if err != nil {
			return nil, err
		}
		part = append(part, next)
	}
}

// parseGroup parses a query between braces that can have UNION and NEXT.
func (p *parser) parseGroup() ([]Clause, error) {
	p.pos++
	p.requiresCypher25, p.wholeQuery = true, false
	clauses, err := p.parseSubqueryBody("", nil, true)
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return nil, err
	}
	if union, ok := subqueryUnion(clauses); ok {
		return unionOfTable(union.Query), nil
	}
	return clauses, nil
}

// joinClauses returns the clauses of all lists, with those of groups in their
// place.
func (p *parser) joinClauses(lists ...[]Clause) []Clause {
	joined := p.joinParts(lists...)
	for i, clause := range joined {
		if group, ok := clause.(groupClause); ok {
			return p.joinClauses(joined[:i], group.clauses, joined[i+1:])
		}
	}
	return joined
}

// joinParts returns the clauses of all lists, for which errors have a place.
func (p *parser) joinParts(lists ...[]Clause) []Clause {
	joined := slices.Concat(lists...)
	if p.clauseStarts == nil {
		return joined
	}
	i := 0
	for _, list := range lists {
		for j := range list {
			if start, ok := p.clauseStarts[&list[j]]; ok {
				p.clauseStarts[&joined[i]] = start
			}
			i++
		}
	}
	return joined
}

// startsGroup reports whether a { after the clause starts a group.
func startsGroup(clause Clause) bool {
	_, use := clause.(UseClause)
	return use || isNext(clause)
}

func isNext(clause Clause) bool {
	_, next := clause.(NextClause)
	return next
}

// checkNextInSubquery rejects NEXT beside UNION in CALL { }.
func (p *parser) checkNextInSubquery(at sourceOffset, clauses []Clause, hasScopeClause bool) error {
	if hasScopeClause || !slices.ContainsFunc(clauses, isNext) {
		return nil
	}
	const message = "Not possible to enclose NEXT in 'CALL { ... }'. Use 'CALL () { ... }' instead."
	return errorAt(at, "42N3C", nil, "42N3C: "+message)
}

// unionOfTable returns the clauses for a UNION beside NEXT in a subquery.
func unionOfTable(union *Query) []Clause {
	body := []Clause{UnionClause{Query: union, HasScopeClause: true, wholeTable: true}}
	clauses := []Clause{SubqueryClause{Clauses: body, HasScopeClause: true, unionAt: union.unionAt}}
	if returnsStar(union.Clauses) {
		return append(clauses, ReturnClause{Projection{Star: true}})
	}
	var items []ReturnItem
	for _, name := range subqueryOutputNames(union.Clauses) {
		items = append(items, ReturnItem{Expr: VarExpr{Name: name}, Alias: name})
	}
	if len(items) == 0 {
		return clauses
	}
	return append(clauses, ReturnClause{Projection{Items: items}})
}

func (p *parser) subquerySource(open, close token) string {
	start, end := open.pos+1, close.pos
	if start < 0 || end < start || end > len(p.src) {
		return ""
	}
	return p.sourceBetween(start, end)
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
		names = nil // every column
		procedure, known := lookupProcedureForVersion(c.Proc, p.cypherVersion)
		if !known { // in this version
			procedure, known = lookupProcedure(c.Proc)
		}
		if known {
			for _, out := range procedure.Outs {
				names = append(names, out.Name)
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
