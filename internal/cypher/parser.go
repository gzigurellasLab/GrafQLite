package cypher

import (
	"fmt"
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
