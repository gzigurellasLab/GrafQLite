package cypher

import (
	"fmt"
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
	for !p.atEOF() && !p.at(tSemi) {
		t := p.peek()
		if t.kind == tKeyword && clauseStart[t.text] {
			break
		}
		p.pos++
	}
	return NoopClause{}, nil
}

// parseCallClause parses CALL proc(args) [YIELD col [AS alias] ... | YIELD *]. When another
// clause follows (or a yield is given), the exposed columns are bound for later clauses;
// otherwise it is a standalone call and Parse appends an implicit RETURN of those columns.
func (p *parser) parseCallClause() (Clause, error) {
	if p.at(tLBrace) {
		p.pos++
		clauses, err := p.parseClauses()
		if err != nil {
			return nil, err
		}
		if len(clauses) == 0 {
			return nil, fmt.Errorf("cypher: empty CALL subquery")
		}
		if _, err := p.expect(tRBrace, "'}'"); err != nil {
			return nil, err
		}
		return SubqueryClause{Clauses: clauses}, nil
	}
	namePart, err := p.expectName("procedure name")
	if err != nil {
		return nil, err
	}
	name := namePart
	for p.at(tDot) {
		p.pos++
		suffix, err := p.expectName(".suffix")
		if err != nil {
			return nil, err
		}
		name += "." + suffix
	}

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
			p.pos++
		}
		if _, err := p.expect(tRParen, ")"); err != nil {
			return nil, err
		}
	}

	c := CallClause{Proc: name, Args: args, ArgsProvided: argsProvided}
	if p.atKw("yield") {
		p.pos++
		for {
			switch {
			case p.at(tStar):
				p.pos++
				c.YieldStar = true
			default:
				colTok, err := p.expect(tIdent, "YIELD column name")
				if err != nil {
					return nil, err
				}
				item := YieldItem{Col: colTok.text}
				if p.atKw("as") {
					p.pos++
					atok, err := p.expect(tIdent, "yield alias")
					if err != nil {
						return nil, err
					}
					item.Alias = atok.text
				}
				c.Yields = append(c.Yields, item)
			}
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

// synthesizeStandaloneCall appends an implicit RETURN of the call's exposed columns (in order)
// when a procedure call is the entire query.
func (p *parser) synthesizeStandaloneCall(q *Query) {
	if len(q.Clauses) != 1 {
		return
	}
	c, ok := q.Clauses[0].(CallClause)
	if !ok || c.InQuery {
		return
	}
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
