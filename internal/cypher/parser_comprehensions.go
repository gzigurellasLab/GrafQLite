package cypher

import (
	"fmt"
	"slices"
	"strings"
)

// tryPatternPredicate detects a pattern predicate at the current '(' and
// returns a PatternExpr when the parenthesized content is followed by a
// relationship arrow. On no-match it returns ok=false without advancing.
func (p *parser) tryPatternPredicate() (Expr, bool, error) {
	start := p.pos
	// parseNodePattern consumes the opening '(' itself.
	if _, err := p.parseNodePattern(); err != nil {
		p.pos = start
		return nil, false, nil
	}
	if p.at(tMinus) || p.at(tArrowL) {
		p.pos = start
		pat, err := p.parsePattern()
		if err != nil {
			return nil, false, err
		}
		return PatternExpr{Pattern: pat}, true, nil
	}
	p.pos = start
	return nil, false, nil
}

// parseSubquery parses EXISTS { clauses } / COUNT { clauses }. The '{' is
// next in the stream.
func (p *parser) parseSubquery(kind string) (Expr, error) {
	if _, err := p.expect(tLBrace, "'{'"); err != nil {
		return nil, err
	}
	var clauses []Clause
	var err error
	if kind != "collect" && p.atGraphPattern() {
		// The body may leave out MATCH: EXISTS { (n)-->() WHERE ... }.
		var match Clause
		if match, err = p.parseMatch(false); err != nil {
			return nil, err
		}
		clauses = []Clause{match}
	} else {
		clauses, err = p.parseSubqueryBody(strings.ToUpper(kind), nil, true)
		if err != nil {
			return nil, err
		}
	}
	if len(clauses) == 0 {
		return nil, fmt.Errorf("cypher: empty %s subquery", kind)
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return nil, err
	}
	if endsInFinish(clauses) {
		return nil, fmt.Errorf("cypher: %s subquery cannot end with FINISH", kind)
	}
	return SubqueryExpr{Kind: kind, Clauses: clauses}, nil
}

// atGraphPattern reports whether the pattern of a MATCH is next, and not a clause.
func (p *parser) atGraphPattern() bool {
	if p.at(tLParen) || p.at(tIdent) && p.peekN(1).kind == tEq {
		return true
	}
	if _, ok := p.legacyShortestPathSelector(); ok {
		return true
	}
	return slices.ContainsFunc([]string{
		"any", "all", "shortest", // path selectors
		"acyclic", "trail", "walk", // path modes
		"different", "repeatable", // match modes
	}, p.atKw)
}

// parseReduce parses reduce(acc = init, x IN list | expr). The opening '('
// has already been consumed.
func (p *parser) parseReduce() (Expr, error) {
	acc, err := p.expect(tIdent, "accumulator variable")
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tEq, "'='"); err != nil {
		return nil, err
	}
	init, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tComma, "','"); err != nil {
		return nil, err
	}
	lv, err := p.expect(tIdent, "list variable")
	if err != nil {
		return nil, err
	}
	if err := p.expectKw("in"); err != nil {
		return nil, err
	}
	list, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tPipe, "'|'"); err != nil {
		return nil, err
	}
	body, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return ReduceExpr{AccVar: acc.text, Init: init, ListVar: lv.text, List: list, Body: body}, nil
}

// parseAllReduce parses allReduce(acc = init, x IN list | step, predicate).
func (p *parser) parseAllReduce() (Expr, error) {
	acc, err := p.expect(tIdent, "accumulator variable")
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tEq, "'='"); err != nil {
		return nil, err
	}
	init, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tComma, "','"); err != nil {
		return nil, err
	}
	stepVar, err := p.expect(tIdent, "step variable")
	if err != nil {
		return nil, err
	}
	if err := p.expectKw("in"); err != nil {
		return nil, err
	}
	list, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tPipe, "'|'"); err != nil {
		return nil, err
	}
	step, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tComma, "','"); err != nil {
		return nil, err
	}
	predicate, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return AllReduceExpr{AccVar: acc.text, Init: init, ListVar: stepVar.text, List: list, Step: step, Predicate: predicate}, nil
}

// parsePredCall parses all/any/none/single(x IN list WHERE pred). The
// opening '(' must be next in the stream.
func (p *parser) parsePredCall(name string) (Expr, error) {
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return nil, err
	}
	v, err := p.expect(tIdent, "variable name")
	if err != nil {
		return nil, err
	}
	if err := p.expectKw("in"); err != nil {
		return nil, err
	}
	list, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	pc := PredCallExpr{Name: name, Var: v.text, List: list}
	if p.atKw("where") {
		p.pos++
		w, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		pc.Where = w
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return pc, nil
}

func (p *parser) parseMapExpr() (Expr, error) {
	if _, err := p.expect(tLBrace, "'{'"); err != nil {
		return nil, err
	}
	// Cypher 25 map comprehensions have either a list source
	// ({value IN list | key: value}) or a map source
	// ({key: value IN map | key: value}).
	if p.at(tIdent) && p.peekN(1).kind == tKeyword && strings.EqualFold(p.peekN(1).text, "in") {
		return p.parseMapComp("", p.next().text)
	}
	if p.at(tIdent) && p.peekN(1).kind == tColon && p.peekN(2).kind == tIdent &&
		p.peekN(3).kind == tKeyword && strings.EqualFold(p.peekN(3).text, "in") {
		keyVar := p.next().text
		p.pos++ // ':'
		valueVar := p.next().text
		return p.parseMapComp(keyVar, valueVar)
	}
	m := MapExpr{}
	for !p.at(tRBrace) {
		kt, err := p.expectName("key")
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tColon, "':'"); err != nil {
			return nil, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		m.Keys = append(m.Keys, kt)
		m.Vals = append(m.Vals, val)
		if p.at(tComma) {
			p.pos++
			continue
		}
		break
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return nil, err
	}
	return m, nil
}

func (p *parser) parseMapComp(keyVar, valueVar string) (Expr, error) {
	if err := p.expectKw("in"); err != nil {
		return nil, err
	}
	in, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	comp := MapCompExpr{KeyVar: keyVar, ValueVar: valueVar, In: in}
	if p.atKw("where") {
		p.pos++
		comp.Where, err = p.parseExpr()
		if err != nil {
			return nil, err
		}
	}
	if _, err := p.expect(tPipe, "'|'"); err != nil {
		return nil, err
	}
	oldStopAtColon := p.stopAtColon
	p.stopAtColon = true // the first top-level colon separates key from value
	comp.Key, err = p.parseExpr()
	p.stopAtColon = oldStopAtColon
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tColon, "':'"); err != nil {
		return nil, fmt.Errorf("cypher: map comprehension output key: %w", err)
	}
	comp.Value, err = p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return nil, err
	}
	p.requiresCypher25 = true
	return comp, nil
}

func (p *parser) parseMapProjection(source Expr) (Expr, error) {
	if _, err := p.expect(tLBrace, "'{'"); err != nil {
		return nil, err
	}
	projection := MapProjectionExpr{Source: source}
	for !p.at(tRBrace) {
		entry := MapProjectionEntry{}
		if p.at(tDot) {
			p.pos++
			if p.at(tStar) {
				p.pos++
				entry.All = true
			} else {
				key, err := p.expectName("map projection property")
				if err != nil {
					return nil, err
				}
				entry.Key = key
				entry.Shorthand = true
			}
		} else {
			key, err := p.expectName("map projection key")
			if err != nil {
				return nil, err
			}
			if _, err := p.expect(tColon, "':'"); err != nil {
				return nil, err
			}
			value, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			entry.Key = key
			entry.Expr = value
		}
		projection.Entries = append(projection.Entries, entry)
		if p.at(tComma) {
			p.pos++
			continue
		}
		break
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return nil, err
	}
	return projection, nil
}

// parseListOrComp parses [ ... ] which may be a list literal, a list
// comprehension, or a pattern comprehension.
func (p *parser) parseListOrComp() (Expr, error) {
	if _, err := p.expect(tLBracket, "'['"); err != nil {
		return nil, err
	}
	// Named pattern comprehension: [ p = (pattern) ... ]
	if p.at(tIdent) && p.peekN(1).kind == tEq && p.peekN(2).kind == tLParen {
		pathVar := p.next().text
		p.pos++ // '='
		pc, err := p.parsePatternComp()
		if err != nil {
			return nil, err
		}
		if pce, ok := pc.(PatternCompExpr); ok {
			pce.Pattern.PathVar = pathVar
			return pce, nil
		}
		return pc, nil
	}
	// Pattern comprehension: [ (pattern) ... ]
	if p.at(tLParen) {
		return p.parsePatternComp()
	}
	// List comprehension: [ x IN list ... ]
	if p.at(tIdent) && p.peekN(1).kind == tKeyword && strings.ToLower(p.peekN(1).text) == "in" {
		v := p.next().text
		p.pos++ // IN
		in, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		lc := ListCompExpr{Var: v, In: in}
		if p.atKw("where") {
			p.pos++
			w, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			lc.Where = w
		}
		if p.at(tPipe) {
			p.pos++
			r, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			lc.Result = r
		}
		if _, err := p.expect(tRBracket, "']'"); err != nil {
			return nil, err
		}
		return lc, nil
	}
	// Plain list literal.
	var elems []Expr
	for !p.at(tRBracket) {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		elems = append(elems, e)
		if p.at(tComma) {
			p.pos++
			continue
		}
		break
	}
	if _, err := p.expect(tRBracket, "']'"); err != nil {
		return nil, err
	}
	return ListExpr{Elems: elems}, nil
}

// parsePatternComp parses a pattern comprehension body; the opening '[' has
// already been consumed and the parser is at '('. Result is optional.
func (p *parser) parsePatternComp() (Expr, error) {
	pat, err := p.parsePattern()
	if err != nil {
		return nil, err
	}
	pc := PatternCompExpr{Pattern: pat}
	if p.atKw("where") {
		p.pos++
		w, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		pc.Where = w
	}
	if p.at(tPipe) {
		p.pos++
		r, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		pc.Result = r
	}
	if _, err := p.expect(tRBracket, "']'"); err != nil {
		return nil, err
	}
	return pc, nil
}
