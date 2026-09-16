package cypher

import (
	"fmt"
	"math"
	"strings"
)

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
