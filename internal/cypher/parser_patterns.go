package cypher

import (
	"fmt"
)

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
