package cypher

import (
	"fmt"
	"slices"
	"strings"
)

// patternAttempt is the result of reading a pattern at a position where an
// expression can stand as well.
type patternAttempt struct {
	pattern Pattern
	end     int // 0 without a pattern
	// requiresCypher25 is true if the pattern uses syntax of Cypher 25.
	requiresCypher25 bool
	names            []nameRead
	wrongMap         error
}

// tryPattern reads a pattern, if there is one. What starts like an arrow can
// also be arithmetic: (x)-1, (x)<-(y). Without a pattern the position stays.
// The attempts are kept, because nested ones would double the work at each level.
func (p *parser) tryPattern() (Pattern, bool) {
	before := *p
	if p.patterns == nil {
		p.patterns = map[int]patternAttempt{}
		before.patterns = p.patterns
	}
	attempt, known := p.patterns[p.pos]
	if !known {
		pattern, err := p.parsePattern()
		if err == nil {
			attempt = patternAttempt{pattern: pattern, end: p.pos, requiresCypher25: p.requiresCypher25, names: slices.Clone(p.names[len(before.names):]), wrongMap: p.wrongParameterMap}
		}
		p.patterns[before.pos] = attempt
	}
	*p = before
	if attempt.end == 0 {
		return Pattern{}, false
	}
	p.pos = attempt.end
	p.names = append(p.names, attempt.names...)
	p.requiresCypher25 = p.requiresCypher25 || attempt.requiresCypher25
	if p.wrongParameterMap == nil {
		p.wrongParameterMap = attempt.wrongMap
	}
	return attempt.pattern, true
}

// tryPatternPredicate reads a pattern that is used as a condition.
func (p *parser) tryPatternPredicate() (Expr, bool) {
	start, names, wrongMap := p.pos, len(p.names), p.wrongParameterMap
	pattern, ok := p.tryPattern()
	if !ok || len(pattern.Elements) < 2 || hasQuantifier(pattern) || pattern.PathVar != "" {
		p.pos, p.names, p.wrongParameterMap = start, p.names[:names], wrongMap
		return nil, false
	}
	p.readRepeatedRelationships(start, pattern)
	return p.readExpression(start, start, PatternExpr{Pattern: pattern}), true
}

// parseSubquery parses EXISTS { clauses } / COUNT { clauses }. The '{' is
// next in the stream.
func (p *parser) parseSubquery(kind string) (Expr, error) {
	open, err := p.expect(tLBrace, "'{'")
	if err != nil {
		return nil, err
	}
	var clauses []Clause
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
	close, err := p.expect(tRBrace, "'}'")
	if err != nil {
		return nil, err
	}
	return SubqueryExpr{Kind: kind, Clauses: onOwnGraph(clauses, p.subquerySource(open, close), kind != "collect")}, nil
}

// atGraphPattern reports whether the pattern of a MATCH is next, and not a clause.
func (p *parser) atGraphPattern() bool {
	if p.at(tLParen) || p.atName(0) && p.peekN(1).kind == tEq {
		return true
	}
	if _, ok := p.atShortestPath(); ok {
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
	start := p.sourceOffset(p.pos - 2)
	acc, err := p.expectVariable()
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
	lv, err := p.expectVariable()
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
	if p.at(tRParen) {
		return nil, errorAt(start, "42N41", nil, "reduce(...) requires '| expression' (an accumulation expression)")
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
	return ReduceExpr{AccVar: acc, Init: init, ListVar: lv, List: list, Body: body}, nil
}

// parseAllReduce parses allReduce(acc = init, x IN list | step, predicate).
func (p *parser) parseAllReduce() (Expr, error) {
	acc, err := p.expectVariable()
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
	stepVar, err := p.expectVariable()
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
	return AllReduceExpr{AccVar: acc, Init: init, ListVar: stepVar, List: list, Step: step, Predicate: predicate}, nil
}

// parsePredCall parses all/any/none/single(x IN list WHERE pred). The
// opening '(' must be next in the stream.
func (p *parser) parsePredCall(name string) (Expr, error) {
	start := p.sourceOffset(p.pos - 1)
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return nil, err
	}
	v, err := p.expectVariable()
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
	pc := PredCallExpr{Name: name, Var: v, List: list}
	switch {
	case p.atKw("where"):
		p.pos++
		if pc.Where, err = p.parseExpr(); err != nil {
			return nil, err
		}
	case p.at(tPipe):
		return nil, p.wrongInput("an expression")
	case p.at(tRParen):
		return nil, errorAt(start, "42N70", []any{name}, name+"(...) requires a WHERE predicate")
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
	if p.atName(0) && p.peekN(1).kind == tKeyword && strings.EqualFold(p.peekN(1).text, "in") {
		return p.parseMapComp("", variableName(p.next()))
	}
	if p.atName(0) && p.peekN(1).kind == tColon && p.atName(2) &&
		p.peekN(3).kind == tKeyword && strings.EqualFold(p.peekN(3).text, "in") && p.isMapComprehension() {
		keyVar := variableName(p.next())
		p.pos++ // ':'
		valueVar := variableName(p.next())
		return p.parseMapComp(keyVar, valueVar)
	}
	m := MapExpr{}
	if p.cypherVersion == "25" && !p.at(tRBrace) && (!p.atName(0) && !(p.textKeys && p.at(tString)) || p.peekN(1).kind != tColon) {
		if p.atName(0) {
			p.pos++
		}
		return nil, p.unexpected("an expression")
	}
	p.follow("'}'")
	for !p.at(tRBrace) {
		kt, err := p.takeMapKey()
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
		if !p.at(tComma) {
			break
		}
		if err := p.skipListComma("an identifier"); err != nil {
			return nil, err
		}
	}
	if _, err := p.expect(tRBrace, "'}'"); err != nil {
		return nil, err
	}
	return m, nil
}

func (p *parser) takeMapKey() (string, error) {
	if p.textKeys && p.at(tString) {
		return p.next().val.(string), nil
	}
	return p.expectName("an identifier")
}

func (p *parser) parseMapComp(keyVar, valueVar string) (Expr, error) {
	if err := p.expectKw("in"); err != nil {
		return nil, err
	}
	defer p.findResult()()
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
	} else if !p.at(tPipe) {
		return nil, p.wrongInput("an expression", "'WHERE'", "'|'")
	}
	if _, err := p.expect(tPipe, "'|'"); err != nil {
		return nil, err
	}
	defer p.findValue()()
	comp.Key, err = p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tColon, "':'"); err != nil {
		return nil, err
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

// isMapComprehension tells whether {k: v IN ... has a condition or a result, and
// is not a map with the key k.
func (p *parser) isMapComprehension() bool {
	depth := 0
	for i := p.pos; i < len(p.toks); i++ {
		switch token := p.toks[i]; token.kind {
		case tLParen, tLBracket, tLBrace:
			depth++
		case tRParen, tRBracket, tRBrace:
			if depth--; depth < 0 {
				return false
			}
		case tComma:
			if depth == 0 {
				return false
			}
		case tPipe:
			if depth == 0 {
				return true
			}
		case tKeyword:
			if depth == 0 && strings.EqualFold(token.text, "where") && p.toks[i-1].kind != tDot {
				return true
			}
		}
	}
	return false
}

// findValue finds the ":" between the key and the value of a map comprehension.
// It returns a function that goes back to the comprehension around this one.
func (p *parser) findValue() func() {
	previous := p.valueAt
	p.valueAt = 0
	depth := 0
	for i := p.pos; i < len(p.toks) && depth >= 0 && p.valueAt == 0; i++ {
		switch token := p.toks[i]; token.kind {
		case tLParen, tLBracket, tLBrace:
			depth++
		case tRParen, tRBracket, tRBrace:
			depth--
		case tKeyword:
			if p.toks[i-1].kind == tDot {
				continue
			}
			switch strings.ToLower(token.text) {
			case "case":
				depth++
			case "end":
				depth--
			}
		case tColon:
			if p.toks[i+1].kind == tColon {
				i++ // IS :: INTEGER
			} else if depth == 0 {
				p.valueAt = i
			}
		}
	}
	return func() { p.valueAt = previous }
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
				key, err := p.expectProperty()
				if err != nil {
					return nil, err
				}
				entry.Key = key
				entry.Shorthand = true
				p.readName(propertyName, source)
			}
		} else {
			key, err := p.expectName("an identifier")
			if err != nil {
				return nil, err
			}
			entry.Key = key
			entry.Expr = VarExpr{Name: variableName(token{kind: tIdent, text: key})}
			if p.at(tColon) {
				p.pos++
				if entry.Expr, err = p.parseExpr(); err != nil {
					return nil, err
				}
			}
		}
		projection.Entries = append(projection.Entries, entry)
		if !p.at(tComma) {
			break
		}
		if err := p.skipListComma("an identifier"); err != nil {
			return nil, err
		}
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
	if p.at(tLParen) || p.atName(0) && p.peekN(1).kind == tEq && p.peekN(2).kind == tLParen {
		start, names, wrongMap := p.pos, len(p.names), p.wrongParameterMap
		if pattern, ok := p.tryPattern(); ok && !hasQuantifier(pattern) && (p.atKw("where") || p.at(tPipe)) {
			p.readRepeatedRelationships(start, pattern)
			return p.parsePatternComp(pattern)
		}
		p.pos, p.names, p.wrongParameterMap = start, p.names[:names], wrongMap
	}
	// List comprehension: [ x IN list ... ]
	if p.atName(0) && p.peekN(1).kind == tKeyword && strings.ToLower(p.peekN(1).text) == "in" {
		v := variableName(p.next())
		p.pos++ // IN
		defer p.findResult()()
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
		if !p.at(tComma) {
			break
		}
		if err := p.skipListComma("an expression"); err != nil {
			return nil, err
		}
	}
	if _, err := p.expect(tRBracket, "']'"); err != nil {
		return nil, err
	}
	return ListExpr{Elems: elems}, nil
}

// findResult finds the "|" before the result of the comprehension that ends
// at the next "]" without a "[". In [x IN l WHERE x:A|B | x.k] it is the last
// one, unless what follows can only be labels. It returns a function that goes
// back to the comprehension around this one.
func (p *parser) findResult() func() {
	previous := p.resultAt
	p.resultAt = 0
	depth, labels := 0, false
	for i := p.pos; i < len(p.toks) && depth >= 0; i++ {
		switch p.toks[i].kind {
		case tLParen, tLBracket, tLBrace:
			depth++
		case tRParen, tRBracket, tRBrace:
			depth--
		case tPipe:
			if depth == 0 {
				next := p.toks[i+1].kind
				labels = next == tBang || next == tPercent || next == tDynamic || next == tParam && p.toks[i+2].kind == tLParen
				if !labels {
					p.resultAt = i
				}
			}
		case tAmp:
			if depth == 0 && p.resultAt != 0 {
				p.resultAt = 0
			}
		}
	}
	if labels {
		p.resultAt = 0
	}
	return func() { p.resultAt = previous }
}

// parsePatternComp parses the rest of a pattern comprehension after its pattern:
// [(a)-->(b) WHERE b.x > 1 | b.x].
func (p *parser) parsePatternComp(pattern Pattern) (Expr, error) {
	pc := PatternCompExpr{Pattern: pattern}
	start := p.pos
	defer p.findResult()()
	if p.atKw("where") {
		p.pos++
		w, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		pc.Where = w
	}
	if _, err := p.expect(tPipe, "'|'"); err != nil {
		return nil, err
	}
	result, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	pc.Result = result
	patterns, where := p.resolvePatternReferences([]Pattern{pattern}, pc.Where)
	pc.Pattern, pc.Where = patterns[0], where
	p.readDynamicProperties(start, patterns, where)
	if _, err := p.expect(tRBracket, "']'"); err != nil {
		return nil, err
	}
	return pc, nil
}
