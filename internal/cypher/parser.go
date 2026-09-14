package cypher

import (
	"fmt"
	"math"
	"strings"
)

type parser struct {
	toks []token
	pos  int
}

// Parse parses a single Cypher statement.
func Parse(src string) (*Query, error) {
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	return p.parseQuery()
}

func (p *parser) peek() token { return p.toks[p.pos] }
func (p *parser) peekN(n int) token {
	if p.pos+n < len(p.toks) {
		return p.toks[p.pos+n]
	}
	return p.toks[len(p.toks)-1]
}
func (p *parser) next() token       { t := p.toks[p.pos]; p.pos++; return t }
func (p *parser) atEOF() bool       { return p.peek().kind == tEOF }
func (p *parser) at(k tokKind) bool { return p.peek().kind == k }
func (p *parser) atKw(kw string) bool {
	t := p.peek()
	return t.kind == tKeyword && strings.ToLower(t.text) == kw
}

func (p *parser) expect(k tokKind, what string) (token, error) {
	t := p.peek()
	if t.kind != k {
		return token{}, fmt.Errorf("cypher: expected %s at %s, got %s", what, t.String(), tokName(t.kind))
	}
	p.pos++
	return t, nil
}

// expectName reads an identifier that may also be a reserved keyword (used
// for labels, property keys, relationship types, and aliases, which in Cypher
// may be any word).
func (p *parser) expectName(what string) (string, error) {
	t := p.peek()
	if t.kind == tIdent || t.kind == tKeyword {
		p.pos++
		return t.text, nil
	}
	return "", fmt.Errorf("cypher: expected %s at %s, got %s", what, t.String(), tokName(t.kind))
}

func (p *parser) expectKw(kw string) error {
	t := p.peek()
	if t.kind != tKeyword || strings.ToLower(t.text) != kw {
		return fmt.Errorf("cypher: expected %q at %s, got %s", kw, t.String(), tokName(t.kind))
	}
	p.pos++
	return nil
}

func (p *parser) parseQuery() (*Query, error) {
	q := &Query{}
	clauses, err := p.parseClauses()
	if err != nil {
		return nil, err
	}
	q.Clauses = clauses
	p.synthesizeStandaloneCall(q)
	if p.atKw("union") {
		p.pos++
		all := false
		if p.atKw("all") {
			p.pos++
			all = true
		}
		right, err := p.parseQuery()
		if err != nil {
			return nil, err
		}
		q.Union = right
		q.UnionAll = all
	}
	if len(q.Clauses) == 0 && q.Union == nil {
		return nil, fmt.Errorf("cypher: empty statement")
	}
	return q, nil
}

func (p *parser) parseClauses() ([]Clause, error) {
	var out []Clause
	sawReturn := false
	for !p.atEOF() && !p.atKw("union") && !p.at(tRParen) && !p.at(tRBrace) {
		t := p.peek()
		if t.kind != tKeyword {
			return nil, fmt.Errorf("cypher: expected clause keyword at %s, got %s", t.String(), tokName(t.kind))
		}
		if strings.ToLower(t.text) == "return" {
			if sawReturn {
				return nil, fmt.Errorf("cypher: only one RETURN clause is allowed")
			}
			sawReturn = true
		}
		c, err := p.parseOneClause()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
		if p.at(tSemi) {
			p.pos++
			break
		}
	}
	return out, nil
}

func (p *parser) parseOneClause() (Clause, error) {
	switch {
	case p.atKw("optional"):
		p.pos++
		if err := p.expectKw("match"); err != nil {
			return nil, err
		}
		return p.parseMatch(true)
	case p.atKw("match"):
		p.pos++
		return p.parseMatch(false)
	case p.atKw("create"):
		// CREATE INDEX/CONSTRAINT are accepted as no-ops (no real indexes).
		if p.peekN(1).kind == tKeyword && (strings.ToLower(p.peekN(1).text) == "index" || strings.ToLower(p.peekN(1).text) == "constraint") {
			return p.skipAdmin()
		}
		p.pos++
		patterns, err := p.parsePatterns()
		if err != nil {
			return nil, err
		}
		return CreateClause{Patterns: patterns}, nil
	case p.atKw("drop"):
		return p.skipAdmin()
	case p.atKw("show"):
		return p.skipAdmin()
	case p.atKw("merge"):
		p.pos++
		return p.parseMerge()
	case p.atKw("set"):
		p.pos++
		items, err := p.parseSetItems()
		if err != nil {
			return nil, err
		}
		return SetClause{Items: items}, nil
	case p.atKw("remove"):
		p.pos++
		items, err := p.parseRemoveItems()
		if err != nil {
			return nil, err
		}
		return RemoveClause{Items: items}, nil
	case p.atKw("detach"):
		p.pos++
		if err := p.expectKw("delete"); err != nil {
			return nil, err
		}
		items, err := p.parseDeleteItems()
		if err != nil {
			return nil, err
		}
		return DeleteClause{Detach: true, Items: items}, nil
	case p.atKw("delete"):
		p.pos++
		items, err := p.parseDeleteItems()
		if err != nil {
			return nil, err
		}
		return DeleteClause{Items: items}, nil
	case p.atKw("where"):
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return WhereClause{Expr: e}, nil
	case p.atKw("return"):
		p.pos++
		proj, err := p.parseProjection(true)
		if err != nil {
			return nil, err
		}
		return ReturnClause{Projection: proj}, nil
	case p.atKw("with"):
		p.pos++
		proj, err := p.parseProjection(true)
		if err != nil {
			return nil, err
		}
		// WITH allows a trailing WHERE on the projected rows.
		if p.atKw("where") {
			p.pos++
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			proj.Where = e
		}
		return WithClause{Projection: proj}, nil
	case p.atKw("unwind"):
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("as"); err != nil {
			return nil, err
		}
		v, err := p.expect(tIdent, "variable name")
		if err != nil {
			return nil, err
		}
		return UnwindClause{Expr: e, As: v.text}, nil
	case p.atKw("foreach"):
		p.pos++
		return p.parseForeach()
	case p.atKw("using"):
		// Planner hints are accepted for Neo4j source compatibility. gql's
		// matcher already chooses the equivalent access path; retaining the
		// hint as an inert clause keeps the observable query semantics while
		// avoiding a false syntax error for clients that emit hints.
		p.pos++
		if !p.atKw("index") && !p.atKw("scan") && !p.atKw("join") {
			return nil, fmt.Errorf("cypher: expected INDEX, SCAN, or JOIN after USING")
		}
		p.pos++
		start := p.pos
		clauseStart := map[string]bool{
			"match": true, "optional": true, "where": true, "return": true,
			"create": true, "merge": true, "set": true, "remove": true,
			"delete": true, "detach": true, "with": true, "unwind": true,
			"foreach": true, "call": true, "union": true, "order": true,
			"limit": true, "skip": true, "yield": true, "drop": true, "show": true,
		}
		for !p.atEOF() && !p.at(tSemi) {
			t := p.peek()
			if t.kind == tKeyword && clauseStart[strings.ToLower(t.text)] {
				break
			}
			p.pos++
		}
		if p.pos == start {
			return nil, fmt.Errorf("cypher: planner hint requires a target")
		}
		return NoopClause{}, nil
	case p.atKw("call"):
		p.pos++
		return p.parseCallClause()
	default:
		return nil, fmt.Errorf("cypher: unexpected keyword %q", p.peek().text)
	}
}

func (p *parser) parseMatch(optional bool) (Clause, error) {
	c := MatchClause{Optional: optional}
	var err error
	c.Patterns, err = p.parsePatterns()
	if err != nil {
		return nil, err
	}
	if p.atKw("where") {
		p.pos++
		c.Where, err = p.parseExpr()
		if err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (p *parser) parseMerge() (Clause, error) {
	pat, err := p.parsePattern()
	if err != nil {
		return nil, err
	}
	c := MergeClause{Pattern: pat}
	for p.atKw("on") {
		p.pos++
		var target *[]SetItem
		switch {
		case p.atKw("match"):
			p.pos++
			target = &c.OnMatch
		case p.atKw("create"):
			p.pos++
			target = &c.OnCreate
		default:
			return nil, fmt.Errorf("cypher: expected MATCH or CREATE after ON")
		}
		if err := p.expectKw("set"); err != nil {
			return nil, err
		}
		items, err := p.parseSetItems()
		if err != nil {
			return nil, err
		}
		*target = append(*target, items...)
	}
	return c, nil
}

func (p *parser) parseSetItems() ([]SetItem, error) {
	var out []SetItem
	for {
		item, err := p.parseSetItem()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parseSetItem() (SetItem, error) {
	// parenthesized base property assignment: SET (n).prop = expr
	if p.at(tLParen) {
		p.pos++ // (
		base, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return SetItem{}, err
		}
		if !p.at(tDot) {
			return SetItem{}, fmt.Errorf("cypher: invalid SET target at %s", p.peek().String())
		}
		p.pos++ // .
		k, err := p.expectName("property name")
		if err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tEq, "'='"); err != nil {
			return SetItem{}, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		return SetItem{Kind: SetProp, Target: base, Key: k, Value: val}, nil
	}
	// SET n.prop = expr | SET n = {map} | SET n:Label
	if p.at(tColon) {
		// label set on a variable already parsed? Not valid standalone; handled below.
	}
	// property assignment: parse a primary var, then '.', key, '=', value
	if p.at(tIdent) && p.peekN(1).kind == tDot {
		v := p.next().text
		p.pos++ // .
		k, err := p.expectName("property name")
		if err != nil {
			return SetItem{}, err
		}
		if _, err := p.expect(tEq, "'='"); err != nil {
			return SetItem{}, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return SetItem{}, err
		}
		return SetItem{Kind: SetProp, Target: VarExpr{Name: v}, Key: k, Value: val}, nil
	}
	// label set or property-map set on a variable: SET n:Label OR SET n = {...}
	if p.at(tIdent) {
		v := p.next().text
		if p.at(tPlus) && p.peekN(1).kind == tEq {
			p.pos += 2 // +=
			val, err := p.parseExpr()
			if err != nil {
				return SetItem{}, err
			}
			return SetItem{Kind: SetMergeProps, Target: VarExpr{Name: v}, Value: val}, nil
		}
		if p.at(tEq) {
			p.pos++
			val, err := p.parseExpr()
			if err != nil {
				return SetItem{}, err
			}
			return SetItem{Kind: SetAllProps, Target: VarExpr{Name: v}, Value: val}, nil
		}
		if p.at(tColon) {
			var labels []string
			var dynamic []Expr
			for p.at(tColon) {
				p.pos++
				if p.at(tDynamic) {
					t := p.next()
					dynamic = append(dynamic, VarExpr{Name: t.text})
					continue
				}
				lbl, err := p.expectName("label name")
				if err != nil {
					return SetItem{}, err
				}
				labels = append(labels, lbl)
			}
			return SetItem{Kind: SetAddLabels, Target: VarExpr{Name: v}, Labels: labels, DynamicLabels: dynamic}, nil
		}
		return SetItem{}, fmt.Errorf("cypher: invalid SET target at %s", p.peek().String())
	}
	return SetItem{}, fmt.Errorf("cypher: invalid SET target at %s", p.peek().String())
}

func (p *parser) parseRemoveItems() ([]RemoveItem, error) {
	var out []RemoveItem
	for {
		item, err := p.parseRemoveItem()
		if err != nil {
			return nil, err
		}
		out = append(out, item)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parseRemoveItem() (RemoveItem, error) {
	if p.at(tIdent) {
		v := p.next().text
		if p.at(tDot) {
			p.pos++
			k, err := p.expectName("property name")
			if err != nil {
				return RemoveItem{}, err
			}
			return RemoveItem{RemoveProp: true, Target: VarExpr{Name: v}, Key: k}, nil
		}
		var labels []string
		var dynamic []Expr
		for p.at(tColon) {
			p.pos++
			if p.at(tDynamic) {
				t := p.next()
				dynamic = append(dynamic, VarExpr{Name: t.text})
				continue
			}
			lbl, err := p.expectName("label name")
			if err != nil {
				return RemoveItem{}, err
			}
			labels = append(labels, lbl)
		}
		return RemoveItem{Target: VarExpr{Name: v}, Labels: labels, DynamicLabels: dynamic}, nil
	}
	return RemoveItem{}, fmt.Errorf("cypher: invalid REMOVE target at %s", p.peek().String())
}

func (p *parser) parseDeleteItems() ([]Expr, error) {
	var out []Expr
	for {
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		out = append(out, e)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parseForeach() (Clause, error) {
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
	if _, err := p.expect(tPipe, "'|'"); err != nil {
		return nil, err
	}
	updates, err := p.parseClauses()
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return ForeachClause{Var: v.text, List: list, Updates: updates}, nil
}

// parseProjection parses RETURN/WITH body: items, ORDER BY, SKIP, LIMIT.
// For RETURN, WHERE is not allowed here.
func (p *parser) parseProjection(with bool) (Projection, error) {
	proj := Projection{}
	if p.atKw("distinct") {
		p.pos++
		proj.Distinct = true
	}
	if p.at(tStar) {
		p.pos++
		proj.Star = true
	} else {
		for {
			e, err := p.parseExpr()
			if err != nil {
				return proj, err
			}
			item := ReturnItem{Expr: e}
			if p.atKw("as") {
				p.pos++
				a, err := p.expectName("alias")
				if err != nil {
					return proj, err
				}
				item.Alias = a
			}
			proj.Items = append(proj.Items, item)
			if p.at(tComma) {
				p.pos++
				continue
			}
			break
		}
	}
	if p.atKw("order") {
		p.pos++
		oc, err := p.parseOrderBy()
		if err != nil {
			return proj, err
		}
		proj.Order = &oc
	}
	if p.atKw("skip") {
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return proj, err
		}
		proj.Skip = e
	}
	if p.atKw("limit") {
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return proj, err
		}
		proj.Limit = e
	}
	return proj, nil
}

func (p *parser) parseOrderBy() (OrderClause, error) {
	if err := p.expectKw("by"); err != nil {
		return OrderClause{}, err
	}
	c := OrderClause{}
	for {
		e, err := p.parseExpr()
		if err != nil {
			return c, err
		}
		item := OrderItem{Expr: e}
		if p.atKw("asc") || p.atKw("desc") || p.atKw("ascending") || p.atKw("descending") {
			txt := strings.ToLower(p.next().text)
			item.Desc = txt == "desc" || txt == "descending"
		}
		c.Items = append(c.Items, item)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return c, nil
	}
}

// ---- Patterns ----

func (p *parser) parsePatterns() ([]Pattern, error) {
	var out []Pattern
	for {
		pat, err := p.parsePattern()
		if err != nil {
			return nil, err
		}
		out = append(out, pat)
		if p.at(tComma) {
			p.pos++
			continue
		}
		return out, nil
	}
}

func (p *parser) parsePattern() (Pattern, error) {
	var pat Pattern
	// Optional path assignment: var = pattern
	if p.at(tIdent) && p.peekN(1).kind == tEq {
		pat.PathVar = p.next().text
		p.pos++
	}
	node, err := p.parseNodePattern()
	if err != nil {
		return pat, err
	}
	pat.Elements = append(pat.Elements, node)
	for {
		if !p.at(tMinus) && !p.at(tArrowL) {
			return pat, nil
		}
		rel, err := p.parseRelPattern()
		if err != nil {
			return pat, err
		}
		pat.Elements = append(pat.Elements, rel)
		node, err := p.parseNodePattern()
		if err != nil {
			return pat, err
		}
		pat.Elements = append(pat.Elements, node)
	}
}

func (p *parser) parseNodePattern() (NodeElem, error) {
	e := NodeElem{}
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return e, err
	}
	if p.at(tIdent) || p.at(tKeyword) {
		e.Var = p.next().text
	}
	for p.at(tColon) {
		p.pos++
		if p.at(tDynamic) {
			t := p.next()
			e.DynamicLabels = append(e.DynamicLabels, VarExpr{Name: t.text})
			continue
		}
		lbl, err := p.expectName("label name")
		if err != nil {
			return e, err
		}
		e.Labels = append(e.Labels, lbl)
	}
	if p.at(tLBrace) {
		props, err := p.parsePropMap()
		if err != nil {
			return e, err
		}
		e.Props = props
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return e, err
	}
	return e, nil
}

func (p *parser) parseRelPattern() (RelElem, error) {
	e := RelElem{}
	t := p.peek()
	switch t.kind {
	case tArrowL: // <- [body] -  OR  <- [body] -> (bidirectional)
		p.pos++
		if p.at(tLBracket) {
			if err := p.parseRelBody(&e); err != nil {
				return e, err
			}
			if p.at(tArrowR) {
				p.pos++
				e.Dir = DirEither
				return e, nil
			}
		}
		if p.at(tArrowR) { // <--> bidirectional, no body
			p.pos++
			e.Dir = DirEither
			return e, nil
		}
		if _, err := p.expect(tMinus, "'-'"); err != nil {
			return e, err
		}
		e.Dir = DirIncoming
	case tMinus:
		p.pos++
		if p.at(tLBracket) {
			if err := p.parseRelBody(&e); err != nil {
				return e, err
			}
			if p.at(tArrowR) {
				p.pos++
				e.Dir = DirOutgoing
			} else if p.at(tMinus) {
				p.pos++
				e.Dir = DirEither
			} else {
				return e, fmt.Errorf("cypher: malformed relationship, expected '->' or '-' after '[...]'")
			}
		} else if p.at(tMinus) { // '--' undirected, no body
			p.pos++
			e.Dir = DirEither
		} else if p.at(tArrowR) { // '->' bare
			p.pos++
			e.Dir = DirOutgoing
		} else {
			return e, fmt.Errorf("cypher: malformed relationship after '-'")
		}
	default:
		return e, fmt.Errorf("cypher: expected relationship at %s", t.String())
	}
	return e, nil
}

func (p *parser) parseRelBody(e *RelElem) error {
	if _, err := p.expect(tLBracket, "'['"); err != nil {
		return err
	}
	if p.at(tIdent) || p.at(tKeyword) {
		e.Var = p.next().text
	}
	if p.at(tColon) {
		p.pos++
		for {
			if p.at(tColon) {
				p.pos++
			}
			if p.at(tDynamic) {
				t := p.next()
				e.DynamicTypes = append(e.DynamicTypes, VarExpr{Name: t.text})
				break
			}
			tt, err := p.expectName("relationship type")
			if err != nil {
				return err
			}
			e.Types = append(e.Types, tt)
			if p.at(tPipe) {
				p.pos++
				continue
			}
			break
		}
	}
	if p.at(tLBrace) {
		props, err := p.parsePropMap()
		if err != nil {
			return err
		}
		e.Props = props
	}
	if p.at(tStar) {
		p.pos++
		e.VarLength = true
		// [*], [*2], [*1..3], [*..3], [*1..]
		e.MinHops, e.MaxHops = -1, -1
		if p.at(tNumber) {
			n, err := p.parseIntVal()
			if err != nil {
				return err
			}
			e.MinHops = n
		}
		if p.at(tDotDot) {
			p.pos++
			if p.at(tNumber) {
				n, err := p.parseIntVal()
				if err != nil {
					return err
				}
				e.MaxHops = n
			}
		} else if e.MinHops >= 0 {
			// [*2] means exactly 2 hops.
			e.MaxHops = e.MinHops
		}
		// Properties may follow the var-length spec: [:T* {props}].
		if p.at(tLBrace) {
			props, err := p.parsePropMap()
			if err != nil {
				return err
			}
			e.Props = props
		}
	}
	if _, err := p.expect(tRBracket, "']'"); err != nil {
		return err
	}
	return nil
}

func (p *parser) parseIntVal() (int, error) {
	t := p.peek()
	if t.kind != tNumber {
		return 0, fmt.Errorf("cypher: expected integer at %s", t.String())
	}
	i, ok := t.val.(int64)
	if !ok {
		return 0, fmt.Errorf("cypher: expected integer, got %v", t.val)
	}
	p.pos++
	if i < 0 {
		return 0, fmt.Errorf("cypher: negative hop count not allowed")
	}
	return int(i), nil
}

func (p *parser) parsePropMap() (map[string]Expr, error) {
	if _, err := p.expect(tLBrace, "'{'"); err != nil {
		return nil, err
	}
	m := map[string]Expr{}
	for !p.at(tRBrace) {
		kt, err := p.expectName("property key")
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
		m[kt] = val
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

// ---- Expressions ----

func (p *parser) parseExpr() (Expr, error) { return p.parseOr() }

func (p *parser) parseOr() (Expr, error) {
	left, err := p.parseXor()
	if err != nil {
		return nil, err
	}
	for p.atKw("or") {
		p.pos++
		right, err := p.parseXor()
		if err != nil {
			return nil, err
		}
		left = BinExpr{Op: "OR", L: left, R: right}
	}
	return left, nil
}

func (p *parser) parseXor() (Expr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.atKw("xor") {
		p.pos++
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = BinExpr{Op: "XOR", L: left, R: right}
	}
	return left, nil
}

func (p *parser) parseAnd() (Expr, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.atKw("and") {
		p.pos++
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = BinExpr{Op: "AND", L: left, R: right}
	}
	return left, nil
}

func (p *parser) parseNot() (Expr, error) {
	if p.atKw("not") {
		p.pos++
		x, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return UnExpr{Op: "NOT", X: x}, nil
	}
	return p.parseComparison()
}

func (p *parser) parseComparison() (Expr, error) {
	left, err := p.parseContainment()
	if err != nil {
		return nil, err
	}
	if left, err = p.addIsNull(left); err != nil {
		return nil, err
	}
	// Chained comparison operators (a < b = c <> d) evaluate as the AND of each
	// consecutive pair sharing the middle operand; anchor tracks that shared operand.
	var anchor Expr // non-nil when a chain is active (previous op was chainable)
	for {
		t := p.peek()
		op, isCmp := comparisonOp(t)
		if !isCmp {
			break
		}
		p.pos++
		right, err := p.parseContainment()
		if err != nil {
			return nil, err
		}
		if right, err = p.addIsNull(right); err != nil {
			return nil, err
		}
		if chainable(op) && anchor != nil {
			// Continue the chain: AND on (anchor op right), sharing anchor.
			left = BinExpr{Op: "AND", L: left, R: BinExpr{Op: op, L: anchor, R: right}}
		} else {
			left = BinExpr{Op: op, L: left, R: right}
		}
		if chainable(op) {
			anchor = right // becomes the shared middle for the next link
		} else {
			anchor = nil
		}
	}
	return left, nil
}

// comparisonOp reports whether t is a binary comparison operator token and
// returns its string form. Containment operators (IN, STARTS/ENDS WITH,
// CONTAINS) are NOT comparisons here; they bind tighter and are parsed by
// parseContainment so that e.g. `a < b IN c` groups as `a < (b IN c)`.
func comparisonOp(t token) (string, bool) {
	switch t.kind {
	case tEq:
		return "=", true
	case tNeq:
		return "<>", true
	case tLt:
		return "<", true
	case tGt:
		return ">", true
	case tLe:
		return "<=", true
	case tGe:
		return ">=", true
	case tMatch:
		return "=~", true
	case tVecSim:
		return "<->", true
	default:
		return "", false
	}
}

// containmentOp reports whether t is a list/string containment operator and
// returns its string form (e.g. "IN", "STARTS WITH"). It binds tighter than
// comparison operators and boolean operators, looser than additive: an
// operand of a containment operator is just an AdditiveExpression.
func containmentOp(t token) (string, bool) {
	if t.kind != tKeyword {
		return "", false
	}
	switch strings.ToLower(t.text) {
	case "in":
		return "IN", true
	case "starts":
		return "STARTS WITH", true
	case "ends":
		return "ENDS WITH", true
	case "contains":
		return "CONTAINS", true
	default:
		return "", false
	}
}

// chainable reports whether op participates in comparison chaining: the six relational/equality operators (not regex =~) can link consecutive operands.
func chainable(op string) bool {
	switch op {
	case "=", "<>", "<", ">", "<=", ">=":
		return true
	default:
		return false
	}
}

// parseContainment parses an AdditiveExpression followed by zero or more
// containment operators (IN, STARTS WITH, ENDS WITH, CONTAINS). This level
// sits between additive and comparison precedence.
func (p *parser) parseContainment() (Expr, error) {
	left, err := p.parseAdditive()
	if err != nil {
		return nil, err
	}
	for {
		op, isCont := containmentOp(p.peek())
		if !isCont {
			break
		}
		p.pos++
		if op == "STARTS WITH" || op == "ENDS WITH" {
			if err := p.expectKw("with"); err != nil {
				return nil, err
			}
		}
		right, err := p.parseAdditive()
		if err != nil {
			return nil, err
		}
		left = BinExpr{Op: op, L: left, R: right}
	}
	return left, nil
}

// addIsNull applies a trailing IS [NOT] NULL to an operand. It binds tighter
// than comparison operators: false = true IS NULL -> false = (true IS NULL).
func (p *parser) addIsNull(e Expr) (Expr, error) {
	if p.atKw("is") {
		p.pos++
		neg := false
		if p.atKw("not") {
			p.pos++
			neg = true
		}
		if err := p.expectKw("null"); err != nil {
			return nil, err
		}
		op := "IS NULL"
		if neg {
			op = "IS NOT NULL"
		}
		return BinExpr{Op: op, L: e, R: nil}, nil
	}
	return e, nil
}

func (p *parser) parseAdditive() (Expr, error) {
	left, err := p.parseMultiplicative()
	if err != nil {
		return nil, err
	}
	for p.at(tPlus) || p.at(tMinus) {
		op := "+"
		if p.at(tMinus) {
			op = "-"
		}
		p.pos++
		right, err := p.parseMultiplicative()
		if err != nil {
			return nil, err
		}
		left = BinExpr{Op: op, L: left, R: right}
	}
	return left, nil
}

func (p *parser) parseMultiplicative() (Expr, error) {
	left, err := p.parseExponent()
	if err != nil {
		return nil, err
	}
	for p.at(tStar) || p.at(tSlash) || p.at(tPercent) {
		op := "*"
		if p.at(tSlash) {
			op = "/"
		} else if p.at(tPercent) {
			op = "%"
		}
		p.pos++
		right, err := p.parseExponent()
		if err != nil {
			return nil, err
		}
		left = BinExpr{Op: op, L: left, R: right}
	}
	return left, nil
}

// parseExponent handles the exponentiation operator '^'. It binds tighter than
// multiplicative operators and looser than unary minus (so -3 ^ 2 is (-3)^2),
// and is left-associative like Neo4j's exponentiation.
func (p *parser) parseExponent() (Expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.at(tPow) {
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = BinExpr{Op: "^", L: left, R: right}
	}
	return left, nil
}

func (p *parser) parseUnary() (Expr, error) {
	if p.at(tMinus) {
		p.pos++
		// -9223372036854775808 (and hex/octal equivalents) is MinInt64; the
		// magnitude 2^63 cannot be represented as a positive int64 literal, so
		// fold it here rather than negating at evaluation time.
		if t := p.peek(); t.kind == tNumber && t.val == int64OverflowMag {
			p.pos++
			// int64(...) forces the literal to be boxed as int64 (math.MinInt64 defaults to type int).
			return LitExpr{Val: int64(math.MinInt64)}, nil
		}
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return UnExpr{Op: "-", X: x}, nil
	}
	return p.parsePostfix()
}

func (p *parser) parsePostfix() (Expr, error) {
	e, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.peek().kind {
		case tColon:
			// n:Label — boolean label check.
			if ve, ok := e.(VarExpr); ok {
				p.pos++ // consume ':'
				var labels []string
				for {
					lbl, err := p.expectName("label name")
					if err != nil {
						return nil, err
					}
					labels = append(labels, lbl)
					if p.at(tColon) {
						p.pos++
						continue
					}
					break
				}
				e = HasLabelExpr{Var: ve.Name, Labels: labels}
				continue
			}
			return e, nil
		case tDot:
			p.pos++
			k, err := p.expectName("property name")
			if err != nil {
				return nil, err
			}
			e = PropExpr{Target: e, Key: k}
		case tLBrace:
			projection, err := p.parseMapProjection(e)
			if err != nil {
				return nil, err
			}
			e = projection
		case tLBracket:
			p.pos++
			// slice or index
			if p.at(tDotDot) {
				p.pos++
				to, err := p.parseExprOpt()
				if err != nil {
					return nil, err
				}
				if _, err := p.expect(tRBracket, "']'"); err != nil {
					return nil, err
				}
				e = SliceExpr{Target: e, To: to}
			} else {
				idx, err := p.parseExprOpt()
				if err != nil {
					return nil, err
				}
				if p.at(tDotDot) {
					p.pos++
					to, err := p.parseExprOpt()
					if err != nil {
						return nil, err
					}
					if _, err := p.expect(tRBracket, "']'"); err != nil {
						return nil, err
					}
					e = SliceExpr{Target: e, From: idx, To: to}
				} else {
					if _, err := p.expect(tRBracket, "']'"); err != nil {
						return nil, err
					}
					e = IndexExpr{Target: e, Index: idx}
				}
			}
		default:
			return e, nil
		}
	}
}

// parseExprOpt parses an expression or nil (empty slice bound).
func (p *parser) parseExprOpt() (Expr, error) {
	if p.at(tRBracket) || p.at(tDotDot) {
		return nil, nil
	}
	return p.parseExpr()
}

func (p *parser) parsePrimary() (Expr, error) {
	t := p.peek()
	switch t.kind {
	case tString, tNumber:
		p.pos++
		if t.val == int64OverflowMag {
			return nil, fmt.Errorf("cypher: integer literal %s is too large", t.text)
		}
		return LitExpr{Val: t.val}, nil
	case tParam:
		p.pos++
		return ParamExpr{Name: t.text}, nil
	case tKeyword:
		switch strings.ToLower(t.text) {
		case "true":
			p.pos++
			return LitExpr{Val: true}, nil
		case "false":
			p.pos++
			return LitExpr{Val: false}, nil
		case "null":
			p.pos++
			return LitExpr{Val: nil}, nil
		case "case":
			p.pos++
			return p.parseCase()
		case "exists":
			// EXISTS(expr) predicate or EXISTS { subquery }.
			p.pos++
			if p.at(tLBrace) {
				return p.parseSubquery("exists")
			}
			if _, err := p.expect(tLParen, "'('"); err != nil {
				return nil, err
			}
			arg, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expect(tRParen, "')'"); err != nil {
				return nil, err
			}
			return ExistsExpr{Arg: arg}, nil
		case "all", "any", "none", "single":
			// These are keywords (UNION ALL) but also predicate functions.
			name := strings.ToLower(t.text)
			if p.peekN(1).kind == tLParen {
				p.pos++
				return p.parsePredCall(name)
			}
			return nil, fmt.Errorf("cypher: unexpected %s in expression", name)
		}
	case tLBracket:
		return p.parseListOrComp()
	case tLParen:
		// A pattern predicate: (n)-[:TYPE]->(m) used as a boolean.
		if pat, ok, err := p.tryPatternPredicate(); err != nil {
			return nil, err
		} else if ok {
			return pat, nil
		}
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return nil, err
		}
		return e, nil
	case tLBrace:
		return p.parseMapExpr()
	case tIdent:
		name := p.next().text
		if p.at(tLBrace) && strings.ToLower(name) == "count" {
			return p.parseSubquery("count")
		}
		if p.at(tLParen) {
			return p.parseCall(name)
		}
		// Namespaced function: date.truncate(...), duration.between(...).
		if p.at(tDot) && (p.peekN(1).kind == tIdent || p.peekN(1).kind == tKeyword) &&
			p.peekN(2).kind == tLParen {
			p.pos++ // '.'
			sub := p.next().text
			return p.parseCall(name + "." + sub)
		}
		return VarExpr{Name: name}, nil
	case tStar:
		p.pos++
		return StarExpr{}, nil
	}
	return nil, fmt.Errorf("cypher: unexpected %s in expression", t.String())
}

func (p *parser) parseCase() (Expr, error) {
	c := CaseExpr{}
	// Simple CASE has an operand; searched CASE does not.
	if !p.atKw("when") {
		op, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Operand = op
	}
	for p.atKw("when") {
		p.pos++
		w, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectKw("then"); err != nil {
			return nil, err
		}
		th, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Whens = append(c.Whens, CaseWhen{When: w, Then: th})
	}
	if len(c.Whens) == 0 {
		return nil, fmt.Errorf("cypher: CASE requires at least one WHEN")
	}
	if p.atKw("else") {
		p.pos++
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Else = e
	}
	if err := p.expectKw("end"); err != nil {
		return nil, err
	}
	return c, nil
}

func (p *parser) parseCall(name string) (Expr, error) {
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return nil, err
	}
	lower := strings.ToLower(name)
	if lower == "reduce" {
		return p.parseReduce()
	}
	call := CallExpr{Name: lower}
	if p.atKw("distinct") {
		p.pos++
		call.Distinct = true
	}
	if p.at(tStar) {
		p.pos++
		call.Star = true
	} else if !p.at(tRParen) {
		for {
			a, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			call.Args = append(call.Args, a)
			if p.at(tComma) {
				p.pos++
				continue
			}
			break
		}
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return call, nil
}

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
	if p.at(tLParen) {
		// A bare pattern body is an implicit MATCH: exists { (n)-->() }, with an
		// optional trailing WHERE applied to that match.
		pat, err := p.parsePattern()
		if err != nil {
			return nil, err
		}
		mc := MatchClause{Patterns: []Pattern{pat}}
		if p.atKw("where") {
			p.pos++
			mc.Where, err = p.parseExpr()
			if err != nil {
				return nil, err
			}
		}
		clauses = []Clause{mc}
	} else {
		clauses, err = p.parseClauses()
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
	return SubqueryExpr{Kind: kind, Clauses: clauses}, nil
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
