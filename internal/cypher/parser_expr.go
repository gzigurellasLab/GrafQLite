package cypher

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// ---- Expressions ----

func (p *parser) parseExpr() (Expr, error) {
	defer p.restoreDepth(p.depth)
	p.deepen()
	written := p.written
	p.written = nil // an expression can have patterns that are only matched
	e, err := p.parseOr()
	p.written = written
	if err == nil {
		p.follow("an expression")
	}
	return e, err
}

func (p *parser) parseOr() (Expr, error) {
	start := p.pos
	left, err := p.parseXor()
	if err != nil {
		return nil, err
	}
	for p.atKw("or") {
		p.deepen()
		operator := p.pos
		p.pos++
		right, err := p.parseXor()
		if err != nil {
			return nil, err
		}
		left = p.readExpression(start, operator, BinExpr{Op: "OR", L: left, R: right})
	}
	return left, nil
}

func (p *parser) parseXor() (Expr, error) {
	start := p.pos
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.atKw("xor") {
		p.deepen()
		operator := p.pos
		p.pos++
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = p.readExpression(start, operator, BinExpr{Op: "XOR", L: left, R: right})
	}
	return left, nil
}

func (p *parser) parseAnd() (Expr, error) {
	start := p.pos
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.atKw("and") {
		p.deepen()
		operator := p.pos
		p.pos++
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = p.readExpression(start, operator, BinExpr{Op: "AND", L: left, R: right})
	}
	return left, nil
}

func (p *parser) parseNot() (Expr, error) {
	if p.atKw("not") && !p.endsOperand(1) {
		start := p.pos
		p.pos++
		p.deepen()
		x, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return p.readExpression(start, start, UnExpr{Op: "NOT", X: x}), nil
	}
	return p.parseComparison()
}

func (p *parser) parseComparison() (Expr, error) {
	start := p.pos
	left, err := p.parsePredicate()
	if err != nil {
		return nil, err
	}
	// Chained comparison operators (a < b = c <> d) evaluate as the AND of each
	// consecutive pair sharing the middle operand; anchor tracks that shared operand.
	operator := p.pos
	var anchor Expr // non-nil when a chain is active (previous op was chainable)
	for {
		op, isCmp := comparisonOp(p.peek())
		if !isCmp {
			break
		}
		p.deepen()
		last := p.pos
		p.skipComparison()
		right, err := p.parsePredicate()
		if err != nil {
			return nil, err
		}
		if anchor == nil {
			operator = last
		}
		if chainable(op) && anchor != nil {
			// Continue the chain: AND on (anchor op right), sharing anchor.
			left = BinExpr{Op: "AND", L: left, R: BinExpr{Op: op, L: anchor, R: right}}
		} else {
			left = BinExpr{Op: op, L: left, R: right}
		}
		p.readExpression(start, operator, left)
		if chainable(op) {
			anchor = right // becomes the shared middle for the next link
		} else {
			anchor = nil
		}
	}
	return left, nil
}

// skipComparison moves past a comparison operator. The arrow of a<-1 is the
// operator < and a minus sign, which parseUnary takes from the same token.
func (p *parser) skipComparison() {
	if p.at(tArrowL) {
		p.halfArrow = p.pos + 1
		return
	}
	p.pos++
}

// comparisonOp reports whether t is a binary comparison operator token and
// returns its string form. The operators of predicateOp bind tighter:
// `a < b IN c` is `a < (b IN c)`.
func comparisonOp(t token) (string, bool) {
	switch t.kind {
	case tEq:
		return "=", true
	case tNeq:
		return "<>", true
	case tLt, tArrowL:
		return "<", true
	case tGt:
		return ">", true
	case tLe:
		return "<=", true
	case tGe:
		return ">=", true
	case tVecSim:
		return "<->", true
	default:
		return "", false
	}
}

// predicateOp returns the operator of a predicate about one operand, such as
// "IN" or "=~".
func predicateOp(t token) (string, bool) {
	if t.kind == tMatch {
		return "=~", true
	}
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

// chainable reports whether op participates in comparison chaining: the six relational/equality operators can link consecutive operands.
func chainable(op string) bool {
	switch op {
	case "=", "<>", "<", ">", "<=", ">=":
		return true
	default:
		return false
	}
}

// parsePredicate parses an operand with at most one predicate after it:
// x IN list, x STARTS WITH y, x =~ y, x IS NULL, x IS :: type. A predicate about
// the result of another one needs parentheses.
func (p *parser) parsePredicate() (Expr, error) {
	start := p.pos
	left, err := p.parseAdditive()
	if err != nil {
		return nil, err
	}
	operator := p.pos
	op, ok := predicateOp(p.peek())
	if !ok {
		predicate, err := p.addIsNull(left)
		if err == nil && p.pos > operator {
			p.readExpression(start, operator, predicate)
		}
		return predicate, err
	}
	p.deepen()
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
	return p.readExpression(start, operator, BinExpr{Op: op, L: left, R: right}), nil
}

// addIsNull applies a trailing IS [NOT] NULL to an operand. It binds tighter
// than comparison operators: false = true IS NULL -> false = (true IS NULL).
func (p *parser) addIsNull(e Expr) (Expr, error) {
	if p.at(tColon) && p.peekN(1).kind == tColon {
		p.pos += 2
		typ, err := p.parseTypePredicateType()
		if err != nil {
			return nil, err
		}
		return TypePredicate{Value: e, Type: typ}, nil
	}
	if p.atKw("is") {
		p.pos++
		neg := false
		if p.atKw("not") {
			p.pos++
			neg = true
		}
		if p.at(tColon) {
			p.pos++
			if _, err := p.expect(tColon, "':'"); err != nil {
				return nil, err
			}
			typ, err := p.parseTypePredicateType()
			if err != nil {
				return nil, err
			}
			return TypePredicate{Value: e, Type: typ, Not: neg}, nil
		}
		if (p.at(tIdent) || p.at(tKeyword)) && strings.EqualFold(p.peek().text, "typed") {
			p.pos++
			typ, err := p.parseTypePredicateType()
			if err != nil {
				return nil, err
			}
			return TypePredicate{Value: e, Type: typ, Not: neg}, nil
		}
		if p.atKw("normalized") {
			p.pos++
			op := "IS NORMALIZED"
			if neg {
				op = "IS NOT NORMALIZED"
			}
			return BinExpr{Op: op, L: e, NormalizationForm: "NFC"}, nil
		}
		form := "NFC"
		if p.at(tIdent) || p.at(tKeyword) {
			candidate := strings.ToUpper(p.peek().text)
			switch candidate {
			case "NFC", "NFD", "NFKC", "NFKD":
				form = candidate
				p.pos++
				if err := p.expectKw("normalized"); err != nil {
					return nil, err
				}
				op := "IS NORMALIZED"
				if neg {
					op = "IS NOT NORMALIZED"
				}
				return BinExpr{Op: op, L: e, NormalizationForm: form}, nil
			}
		}
		if p.atKw("labeled") {
			p.requiresCypher25 = true
			p.pos++
			names := len(p.names)
			labels, err := p.parseLabelOr()
			if err != nil {
				return nil, err
			}
			p.decideNames(names, labelOrTypeName, e)
			return LabeledExpr{Value: e, Expr: labels, Not: neg}, nil
		}
		if neg && !p.atKw("null") {
			// Cypher also accepts the shorter `value IS NOT labelExpression`
			// spelling as a whole-expression negation of the label predicate.
			p.requiresCypher25 = true
			names := len(p.names)
			labels, err := p.parseLabelOr()
			if err != nil {
				return nil, err
			}
			p.decideNames(names, labelOrTypeName, e)
			return LabeledExpr{Value: e, Expr: labels, Not: true}, nil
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

// parseTypePredicateType reads Cypher's compound type syntax after `IS ::`,
// `IS TYPED`, or the shorthand `::` form.
// Type expressions contain names, unions, generic angle brackets, and the
// optional VECTOR dimension tuple. Other tokens belong to the surrounding
// boolean/comparison expression and are left for its parser.
func (p *parser) parseTypePredicateType() (string, error) {
	if !(p.at(tIdent) || p.at(tKeyword)) {
		return "", fmt.Errorf("cypher: expected type name at %s", p.peek().String())
	}
	start := p.peek().pos - len(p.peek().text)
	end := p.peek().pos
	angleDepth, parenDepth := 0, 0
	vectorType := false
	for !p.atEOF() {
		t := p.peek()
		switch t.kind {
		case tIdent, tKeyword:
			word := strings.ToUpper(t.text)
			if angleDepth == 0 && parenDepth == 0 {
				switch word {
				case "AND", "OR", "XOR", "IN", "IS", "AS", "THEN", "ELSE", "END",
					"CONTAINS", "STARTS", "ENDS", "WHERE", "ORDER", "SKIP", "LIMIT",
					"RETURN", "UNWIND", "MATCH", "CREATE", "SET", "REMOVE", "DELETE",
					"UNION", "CALL", "NEXT", "FILTER", "FOR", "LET", "FINISH":
					return p.typePredicateSource(start, end)
				case "WITH", "WITHOUT":
					if !p.isTemporalZoneContinuation(start) {
						return p.typePredicateSource(start, end)
					}
				case "NOT":
					next := p.peekN(1)
					if !(next.kind == tKeyword || next.kind == tIdent) || !strings.EqualFold(next.text, "NULL") {
						return p.typePredicateSource(start, end)
					}
				}
			}
			if word == "VECTOR" {
				vectorType = true
			}
		case tLt:
			angleDepth++
		case tGt:
			if angleDepth == 0 {
				return p.typePredicateSource(start, end)
			}
			angleDepth--
		case tPipe, tBang:
		case tLParen:
			if !vectorType {
				return p.typePredicateSource(start, end)
			}
			parenDepth++
		case tRParen:
			if parenDepth == 0 {
				return p.typePredicateSource(start, end)
			}
			parenDepth--
		case tComma:
			if parenDepth == 0 {
				return p.typePredicateSource(start, end)
			}
		case tNumber:
			if parenDepth == 0 {
				return p.typePredicateSource(start, end)
			}
		default:
			return p.typePredicateSource(start, end)
		}
		end = t.pos
		if t.text == "" {
			// Punctuation tokens are emitted before the lexer advances; word
			// tokens, by contrast, retain their end offset.
			end++
		}
		p.pos++
	}
	return p.typePredicateSource(start, end)
}

func (p *parser) isTemporalZoneContinuation(typeStart int) bool {
	if typeStart < 0 || typeStart > len(p.src) {
		return false
	}
	base := strings.ToUpper(strings.TrimSpace(p.src[typeStart : p.peek().pos-len(p.peek().text)]))
	if base != "TIME" && base != "TIMESTAMP" {
		return false
	}
	next, zone := p.peekN(1), p.peekN(2)
	return (next.kind == tKeyword || next.kind == tIdent) && strings.EqualFold(next.text, "TIME") &&
		(zone.kind == tKeyword || zone.kind == tIdent) && strings.EqualFold(zone.text, "ZONE")
}

func (p *parser) typePredicateSource(start, end int) (string, error) {
	if end <= start {
		return "", fmt.Errorf("cypher: expected type name at %s", p.peek().String())
	}
	if end > len(p.src) {
		return "", fmt.Errorf("cypher: invalid type expression")
	}
	typeName := strings.TrimSpace(p.src[start:end])
	if err := validateCypherPredicateType(typeName); err != nil {
		return "", fmt.Errorf("cypher: invalid type predicate: %w", err)
	}
	// Explicit VECTOR types were introduced with Cypher 25 in Neo4j 2025.10.
	// Keep them out of the Cypher 5 grammar even when the operand is an
	// ordinary list (where execution would otherwise quietly return false).
	if strings.Contains(strings.ToUpper(typeName), "VECTOR") {
		p.requiresCypher25 = true
	}
	return typeName, nil
}

func (p *parser) parseAdditive() (Expr, error) {
	start := p.pos
	left, err := p.parseMultiplicative()
	if err != nil {
		return nil, err
	}
	for p.at(tPlus) || p.at(tMinus) || p.at(tConcat) {
		p.deepen()
		operator := p.pos
		op := "+"
		if p.at(tMinus) {
			op = "-"
		} else if p.at(tConcat) {
			op = "||"
		}
		p.pos++
		right, err := p.parseMultiplicative()
		if err != nil {
			return nil, err
		}
		left = p.readExpression(start, operator, BinExpr{Op: op, L: left, R: right})
	}
	return left, nil
}

func (p *parser) parseMultiplicative() (Expr, error) {
	start := p.pos
	left, err := p.parseExponent()
	if err != nil {
		return nil, err
	}
	for p.at(tStar) || p.at(tSlash) || p.at(tPercent) {
		p.deepen()
		operator := p.pos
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
		left = p.readExpression(start, operator, BinExpr{Op: op, L: left, R: right})
	}
	return left, nil
}

// parseExponent handles the exponentiation operator '^'. It binds tighter than
// multiplicative operators and looser than unary minus (so -3 ^ 2 is (-3)^2),
// and is left-associative like Neo4j's exponentiation.
func (p *parser) parseExponent() (Expr, error) {
	start := p.pos
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.at(tPow) {
		p.deepen()
		operator := p.pos
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = p.readExpression(start, operator, BinExpr{Op: "^", L: left, R: right})
	}
	return left, nil
}

// parseUnary reads one sign and its operand. Only a number can have a sign of
// its own after that, which has to be a minus: --1, +-1.
func (p *parser) parseUnary() (Expr, error) {
	minus := p.at(tMinus) || p.at(tArrowL) && p.halfArrow == p.pos+1
	if !minus && !p.at(tPlus) {
		return p.parsePostfix()
	}
	start := p.pos
	p.pos++
	p.deepen()
	if p.at(tPlus) {
		return nil, fmt.Errorf("cypher: invalid input '+': expected an expression")
	}
	if p.at(tMinus) {
		p.pos++
		if !p.at(tNumber) {
			return nil, fmt.Errorf("cypher: invalid input %s: expected a number", p.peek().String())
		}
		operand, err := p.parseNegative()
		if err != nil || !minus {
			return operand, err
		}
		return p.readExpression(start, start, UnExpr{Op: "-", X: operand}), nil
	}
	if minus {
		return p.parseNegative()
	}
	operand, err := p.parsePostfix()
	if err != nil {
		return nil, err
	}
	return p.readExpression(start, start, UnExpr{Op: "+", X: operand}), nil
}

// parseNegative reads the operand of a minus sign.
func (p *parser) parseNegative() (Expr, error) {
	start := p.pos - 1
	// The magnitude 2^63 of the smallest integer is not an integer itself, so
	// the sign has to be applied here.
	if t := p.peek(); t.kind == tNumber && t.val == int64OverflowMag {
		p.pos++
		return p.readExpression(start, start, LitExpr{Val: int64(math.MinInt64)}), nil
	}
	operand, err := p.parsePostfix()
	if err != nil {
		return nil, err
	}
	return p.readExpression(start, start, UnExpr{Op: "-", X: operand}), nil
}

func (p *parser) parsePostfix() (Expr, error) {
	start := p.pos
	e, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	if p.toks[start].kind != tLParen {
		p.readExpression(start, start, e)
	}
	if _, isVariable := e.(VarExpr); isVariable && p.at(tLBrace) && p.toks[p.pos-1].kind != tRParen {
		brace := p.pos
		if e, err = p.parseMapProjection(e); err != nil {
			return nil, err
		}
		p.readExpression(start, brace, e)
	}
	for i := 0; ; i++ {
		if i > 0 {
			p.deepen()
		}
		// An error is at the start of a property or a label predicate, and at the
		// index of a list. In Cypher 25, it is at the dot, colon, or bracket.
		at, index := start, p.pos
		if p.cypherVersion == "25" {
			at = p.pos
		}
		switch p.peek().kind {
		case tKeyword:
			if !p.atIsLabelPredicate() {
				return e, nil
			}
			names := len(p.names)
			labelExpr, err := p.parseIsLabels()
			if err != nil {
				return nil, err
			}
			p.decideNames(names, labelOrTypeName, e)
			if labelExprIsDynamic(labelExpr) {
				p.requiresCypher25 = true
			}
			e = p.readExpression(start, at, LabeledExpr{Value: e, Expr: labelExpr})
		case tColon:
			if p.stopAtColon {
				return e, nil
			}
			// `::` belongs to the type-predicate grammar handled by the outer
			// expression parser, not to the colon label-predicate form.
			if p.peekN(1).kind == tColon {
				return e, nil
			}
			// <expr>:<label-expression> is a predicate on any Cypher
			// expression, not only on a variable reference. Reuse the pattern
			// label grammar so boolean, dynamic, and wildcard terms have the same
			// semantics in MATCH and value expressions.
			p.pos++ // consume ':'
			names := len(p.names)
			labelExpr, err := p.parseLabelOr()
			if err != nil {
				return nil, err
			}
			p.decideNames(names, labelOrTypeName, e)
			// Cypher 5 has dynamic labels in patterns, not in predicates.
			if labelExprIsDynamic(labelExpr) {
				p.requiresCypher25 = true
			}
			e = p.readExpression(start, at, LabeledExpr{Value: e, Expr: labelExpr})
		case tDot:
			p.pos++
			k, err := p.expectToken("an identifier")
			if err != nil {
				return nil, err
			}
			p.readName(propertyName, e)
			e = p.readExpression(start, at, PropExpr{Target: e, Key: k})
		case tLBracket:
			p.pos++
			// slice or index
			if p.at(tDotDot) {
				p.pos++
				to, err := p.parseExprOpt()
				if err != nil {
					return nil, err
				}
				if to == nil {
					return nil, fmt.Errorf("cypher: a list slice needs a start or an end")
				}
				if _, err := p.expect(tRBracket, "']'"); err != nil {
					return nil, err
				}
				e = p.readExpression(start, index, SliceExpr{Target: e, To: to})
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
					e = p.readExpression(start, index, SliceExpr{Target: e, From: idx, To: to})
				} else {
					if _, err := p.expect(tRBracket, "']'"); err != nil {
						return nil, err
					}
					p.readIndexName(e, idx)
					if p.cypherVersion != "25" {
						index++
					}
					e = p.readExpression(start, index, IndexExpr{Target: e, Index: idx})
				}
			}
		default:
			return e, nil
		}
	}
}

// checkNumericParameter checks a parameter name that starts with a digit. It
// must be a decimal number, with letters after it or not. Cypher 25 also takes
// zeros before the number.
func (p *parser) checkNumericParameter(name string) error {
	if !isDigit(name[0]) {
		return nil
	}
	rest := strings.TrimLeft(name, "0123456789")
	exponent := strings.TrimPrefix(strings.ToLower(rest), "e")
	if strings.HasPrefix(name, "0x") || len(exponent) < len(rest) && exponent != "" && isDigit(exponent[0]) {
		return fmt.Errorf("cypher: invalid parameter name $%s, expected an identifier or an integer", name)
	}
	if name[0] == '0' && len(name) > 1 {
		p.requiresCypher25 = true
	}
	return nil
}

// atIsLabelPredicate reports whether IS starts a label predicate such as
// `n IS Person`, and not IS NULL, IS TYPED or IS NORMALIZED.
func (p *parser) atIsLabelPredicate() bool {
	if !p.atKw("is") {
		return false
	}
	switch next := p.peekN(1); next.kind {
	case tColon:
		return false
	case tKeyword, tIdent:
		switch strings.ToUpper(next.text) {
		case "NULL", "NOT", "NORMALIZED", "LABELED":
			return next.kind != tKeyword
		case "TYPED":
			return false
		case "NFC", "NFD", "NFKC", "NFKD":
			return !strings.EqualFold(p.peekN(2).text, "normalized")
		}
	}
	return true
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
	case tInterpolatedString:
		p.pos++
		return p.parseInterpolatedString(t.text)
	case tString, tNumber:
		p.pos++
		if t.val == int64OverflowMag {
			return nil, fmt.Errorf("cypher: integer literal %s is too large", t.text)
		}
		return LitExpr{Val: t.val}, nil
	case tParam:
		p.pos++
		if !t.quoted {
			if err := p.checkNumericParameter(t.text); err != nil {
				return nil, err
			}
		}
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
			if p.whenAt(1) || p.whenAt(2) || !p.endsOperand(1) {
				p.pos++
				return p.parseCase()
			}
		case "exists":
			// exists(pattern) predicate or EXISTS { subquery }.
			if p.peekN(1).kind == tLBrace && !p.endsOperand(1) {
				p.pos++
				return p.parseSubquery("exists")
			}
			if p.peekN(1).kind != tLParen {
				break
			}
			p.pos += 2
			arg, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.expect(tRParen, "')'"); err != nil {
				return nil, err
			}
			switch arg.(type) {
			case PatternExpr:
				return ExistsExpr{Arg: arg}, nil
			case PropExpr:
				return nil, fmt.Errorf("cypher: The property existence syntax `... exists(variable.property)` is no longer supported. Please use `variable.property IS NOT NULL` instead")
			}
			return nil, fmt.Errorf("cypher: Argument to exists(...) is not a pattern")
		case "all", "any", "none", "single":
			// These are keywords (UNION ALL) but also predicate functions.
			name := strings.ToLower(t.text)
			if p.peekN(1).kind == tLParen {
				p.pos++
				return p.parsePredCall(name)
			}
		}
		return p.parseNamed()
	case tLBracket:
		return p.parseListOrComp()
	case tLParen:
		// A pattern predicate: (n)-[:TYPE]->(m) used as a boolean.
		if pat, ok := p.tryPatternPredicate(); ok {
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
		return p.parseNamed()
	}
	return nil, p.wrongInput("an expression")
}

// parseNamed parses a variable, or a call of a function.
func (p *parser) parseNamed() (Expr, error) {
	if _, ok := p.atShortestPath(); ok {
		return p.parseShortestPathExpr()
	}
	t := p.next()
	name := t.text
	if p.at(tLBrace) {
		switch strings.ToLower(name) {
		case "count", "collect":
			return p.parseSubquery(strings.ToLower(name))
		}
	}
	if p.at(tLParen) {
		return p.parseCall(name)
	}
	// Namespaced functions may contain multiple segments, for example
	// date.truncate(...) and vector.similarity.cosine(...). Leave the dot
	// untouched when the sequence is a property access instead.
	if p.at(tDot) {
		start := p.pos
		qualifiedName := name
		for p.at(tDot) && (p.peekN(1).kind == tIdent || p.peekN(1).kind == tKeyword) {
			p.pos++ // '.'
			qualifiedName += "." + p.next().text
			if p.at(tLParen) {
				return p.parseCall(qualifiedName)
			}
		}
		p.pos = start
	}
	if value, ok := namedNumber(name); ok && !t.quoted {
		return LitExpr{Val: value}, nil
	}
	return VarExpr{Name: name}, nil
}

func (p *parser) parseInterpolatedString(body string) (Expr, error) {
	parts := make([]Expr, 0, 4)
	var literal strings.Builder
	flushLiteral := func() {
		if literal.Len() != 0 {
			parts = append(parts, LitExpr{Val: decodeInterpolatedLiteral(literal.String())})
			literal.Reset()
		}
	}
	for position := 0; position < len(body); {
		if body[position] == '\\' && position+1 < len(body) && (body[position+1] == '{' || body[position+1] == '}') {
			literal.WriteByte(body[position])
			literal.WriteByte(body[position+1])
			position += 2
			continue
		}
		if body[position] != '{' {
			r, size := utf8.DecodeRuneInString(body[position:])
			literal.WriteRune(r)
			position += size
			continue
		}
		flushLiteral()
		end, err := interpolationExpressionEnd(body, position+1)
		if err != nil {
			return nil, err
		}
		expressionSource := strings.TrimSpace(body[position+1 : end])
		if expressionSource == "" {
			return nil, fmt.Errorf("cypher: string interpolation requires a non-empty expression")
		}
		tokens, err := lex(expressionSource)
		if err != nil {
			return nil, fmt.Errorf("cypher: invalid string interpolation expression: %w", err)
		}
		inner := &parser{src: expressionSource, toks: tokens, depth: p.depth}
		expression, err := inner.parseExpr()
		if err != nil {
			return nil, fmt.Errorf("cypher: invalid string interpolation expression: %w", err)
		}
		if !inner.atEOF() {
			return nil, fmt.Errorf("cypher: unexpected %s in string interpolation expression", inner.peek().String())
		}
		parts = append(parts, CallExpr{Name: "__stringinterpolate", Args: []Expr{expression}})
		position = end + 1
	}
	flushLiteral()
	if len(parts) == 0 {
		return LitExpr{Val: ""}, nil
	}
	result := parts[0]
	for _, part := range parts[1:] {
		result = BinExpr{Op: "||", L: result, R: part}
	}
	return result, nil
}

func interpolationExpressionEnd(body string, start int) (int, error) {
	depth := 0
	var quote byte
	for position := start; position < len(body); position++ {
		char := body[position]
		if quote != 0 {
			if char == '\\' {
				position++
				continue
			}
			if char == quote {
				if quote == '`' && position+1 < len(body) && body[position+1] == '`' {
					position++
					continue
				}
				quote = 0
			}
			continue
		}
		switch char {
		case '\'', '"', '`':
			if char != '`' && interpolationQuotePrefix(body, position) {
				end, err := interpolatedStringEnd(body, position+1, char)
				if err != nil {
					return 0, err
				}
				position = end
			} else {
				quote = char
			}
		case '{':
			depth++
		case '}':
			if depth == 0 {
				return position, nil
			}
			depth--
		}
	}
	return 0, fmt.Errorf("cypher: unterminated string interpolation expression")
}

// interpolationQuotePrefix reports whether the quote at position begins a
// nested s'...' / s"..." literal rather than an ordinary quoted expression
// value. Nested interpolated literals contain their own brace-delimited
// expressions, so treating them as opaque quoted strings would mistake a
// quote inside one of those expressions for the literal's closing quote.
func interpolationQuotePrefix(source string, position int) bool {
	if position == 0 || (source[position-1] != 's' && source[position-1] != 'S') {
		return false
	}
	if position == 1 {
		return true
	}
	previous := source[position-2]
	return !((previous >= 'a' && previous <= 'z') || (previous >= 'A' && previous <= 'Z') ||
		(previous >= '0' && previous <= '9') || previous == '_' || previous == '$')
}

// interpolatedStringEnd returns the closing quote of a nested interpolated
// literal, recursively skipping each embedded expression while respecting
// escapes. The caller resumes scanning immediately after that quote.
func interpolatedStringEnd(source string, start int, quote byte) (int, error) {
	for position := start; position < len(source); position++ {
		if source[position] == '\\' {
			position++
			continue
		}
		switch source[position] {
		case quote:
			return position, nil
		case '{':
			end, err := interpolationExpressionEnd(source, position+1)
			if err != nil {
				return 0, err
			}
			position = end
		}
	}
	return 0, fmt.Errorf("cypher: unterminated nested interpolated string")
}

// whenAt reports whether WHEN is at the offset.
func (p *parser) whenAt(offset int) bool {
	token := p.peekN(offset)
	return token.kind == tKeyword && strings.EqualFold(token.text, "when")
}

func (p *parser) parseCase() (Expr, error) {
	c := CaseExpr{}
	// Simple CASE has an operand; searched CASE does not.
	if !p.whenAt(0) || p.whenAt(1) && !p.endsOperand(2) {
		op, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		c.Operand = op
	}
	for p.atKw("when") {
		p.pos++
		clause := CaseWhen{}
		for {
			comparison := CaseComparator{Op: "="}
			var err error
			if c.Operand != nil && isExtendedCaseComparatorStart(p) {
				comparison, err = p.parseCaseComparator()
			} else {
				comparison.Value, err = p.parseExpr()
			}
			if err != nil {
				return nil, err
			}
			clause.Comparisons = append(clause.Comparisons, comparison)
			if c.Operand == nil || !p.at(tComma) {
				break
			}
			p.pos++
		}
		if err := p.expectKw("then"); err != nil {
			return nil, err
		}
		th, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		clause.Then = th
		if len(clause.Comparisons) == 1 && clause.Comparisons[0].Op == "=" {
			clause.When = clause.Comparisons[0].Value
			clause.Comparisons = nil
		}
		c.Whens = append(c.Whens, clause)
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

func isExtendedCaseComparatorStart(p *parser) bool {
	if p.at(tEq) || p.at(tNeq) || p.at(tLt) || p.at(tArrowL) || p.at(tLe) || p.at(tGt) || p.at(tGe) || p.at(tMatch) {
		return true
	}
	return p.at(tColon) || p.atKw("is") || p.atKw("starts") || p.atKw("ends")
}

func (p *parser) parseCaseComparator() (CaseComparator, error) {
	comparison := CaseComparator{Op: "="}
	switch p.peek().kind {
	case tMatch:
		comparison.Op = "=~"
		p.pos++
	case tEq, tNeq, tLt, tArrowL, tLe, tGt, tGe:
		comparison.Op, _ = comparisonOp(p.peek())
		p.skipComparison()
	case tColon:
		p.pos++
		if _, err := p.expect(tColon, "':'"); err != nil {
			return CaseComparator{}, err
		}
		typ, err := p.parseTypePredicateType()
		if err != nil {
			return CaseComparator{}, err
		}
		return CaseComparator{Op: "IS TYPED", Type: typ}, nil
	case tKeyword, tIdent:
		if p.atKw("starts") || p.atKw("ends") {
			comparison.Op = strings.ToUpper(p.peek().text) + " WITH"
			p.pos++
			if err := p.expectKw("with"); err != nil {
				return CaseComparator{}, err
			}
		} else if p.atKw("is") {
			p.pos++
			if p.atKw("not") {
				comparison.Negated = true
				p.pos++
			}
			switch {
			case p.atKw("null"):
				comparison.Op = "IS NULL"
				if comparison.Negated {
					comparison.Op = "IS NOT NULL"
				}
				p.pos++
				return comparison, nil
			case p.atWord("typed"):
				comparison.Op = "IS TYPED"
				if comparison.Negated {
					comparison.Op = "IS NOT TYPED"
				}
				p.pos++
				typ, err := p.parseTypePredicateType()
				if err != nil {
					return CaseComparator{}, err
				}
				comparison.Type = typ
				return comparison, nil
			case p.at(tColon):
				p.requiresCypher25 = true
				comparison.Op = "IS TYPED"
				if comparison.Negated {
					comparison.Op = "IS NOT TYPED"
				}
				p.pos++
				if _, err := p.expect(tColon, "':'"); err != nil {
					return CaseComparator{}, err
				}
				typ, err := p.parseTypePredicateType()
				if err != nil {
					return CaseComparator{}, err
				}
				comparison.Type = typ
				return comparison, nil
			case p.atKw("labeled"):
				p.requiresCypher25 = true
				comparison.Op = "IS LABELED"
				if comparison.Negated {
					comparison.Op = "IS NOT LABELED"
				}
				p.pos++
				labels, err := p.parseLabelOr()
				if err != nil {
					return CaseComparator{}, err
				}
				comparison.Labeled = &labels
				return comparison, nil
			case p.atKw("normalized") || isNormalizationFormToken(p):
				comparison.Op = "IS NORMALIZED"
				comparison.NormalizationPredicate = true
				comparison.NormalizationForm = "NFC"
				if comparison.Negated {
					comparison.Op = "IS NOT NORMALIZED"
				}
				if isNormalizationFormToken(p) {
					comparison.NormalizationForm = strings.ToUpper(p.peek().text)
					p.pos++
				}
				if err := p.expectKw("normalized"); err != nil {
					return CaseComparator{}, err
				}
				return comparison, nil
			default:
				return CaseComparator{}, fmt.Errorf("cypher: expected NULL, TYPED, LABELED, or NORMALIZED after IS in extended CASE")
			}
		} else {
			return CaseComparator{}, fmt.Errorf("cypher: unsupported extended CASE comparator")
		}
	default:
		return CaseComparator{}, fmt.Errorf("cypher: expected extended CASE comparator at %s", p.peek().String())
	}
	value, err := p.parseExpr()
	if err != nil {
		return CaseComparator{}, err
	}
	comparison.Value = value
	return comparison, nil
}

func isNormalizationFormToken(p *parser) bool {
	if !(p.at(tIdent) || p.at(tKeyword)) {
		return false
	}
	switch strings.ToUpper(p.peek().text) {
	case "NFC", "NFD", "NFKC", "NFKD":
		return true
	default:
		return false
	}
}

func (p *parser) parseCall(name string) (Expr, error) {
	if _, err := p.expect(tLParen, "'('"); err != nil {
		return nil, err
	}
	lower := strings.ToLower(name)
	if lower == "id" {
		p.noteDeprecated(p.toks[p.pos-2].start, deprecatedID)
	}
	if lower == "trim" {
		return p.parseTrimCall()
	}
	if lower == "property_exists" {
		element, err := p.expectVariable()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tComma, "','"); err != nil {
			return nil, err
		}
		property, err := p.expectToken("an identifier")
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return nil, err
		}
		return CallExpr{Name: lower, Args: []Expr{VarExpr{Name: element}, LitExpr{Val: property}}}, nil
	}
	if lower == "reduce" {
		return p.parseReduce()
	}
	if lower == "allreduce" {
		return p.parseAllReduce()
	}
	call := CallExpr{Name: lower}
	if p.atKw("distinct") {
		p.pos++
		call.Distinct = true
	} else if p.atKw("all") && !p.isPredicateAllCall() {
		p.pos++ // the default
		if p.at(tStar) {
			return nil, fmt.Errorf("cypher: expected an expression after ALL, got '*'")
		}
	}
	if p.at(tStar) {
		p.pos++
		call.Star = true
	} else if !p.at(tRParen) {
		for {
			metricArgument := (lower == "vector_distance" && len(call.Args) == 2) || (lower == "vector_norm" && len(call.Args) == 1)
			coordinateTypeArgument := lower == "vector" && len(call.Args) == 2
			var a Expr
			var err error
			if lower == "normalize" && len(call.Args) == 1 {
				a, err = p.parseNormalForm()
			} else if (metricArgument || coordinateTypeArgument) && (p.at(tIdent) || p.at(tKeyword)) {
				a = LitExpr{Val: strings.ToUpper(p.next().text)}
			} else {
				a, err = p.parseExpr()
			}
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

// parseNormalForm reads the second argument of normalize(), which is a keyword.
func (p *parser) parseNormalForm() (Expr, error) {
	word := p.next()
	form := strings.ToUpper(word.text)
	if word.kind != tIdent && word.kind != tKeyword || word.quoted || !slices.Contains(normalForms, form) || !p.at(tRParen) {
		return nil, fmt.Errorf("cypher: invalid normal form, expected NFC, NFD, NFKC or NFKD")
	}
	return LitExpr{Val: form}, nil
}

var normalForms = []string{"NFC", "NFD", "NFKC", "NFKD"}

// parseTrimCall handles both the simple trim(input) spelling and Cypher's
// grammar form trim([LEADING|TRAILING|BOTH] [characters] FROM input).
func (p *parser) parseTrimCall() (Expr, error) {
	if p.at(tRParen) {
		p.pos++
		return CallExpr{Name: "trim"}, nil
	}
	direction := "BOTH"
	hasDirection := false
	if p.at(tIdent) || p.at(tKeyword) {
		switch strings.ToUpper(p.peek().text) {
		case "LEADING", "TRAILING", "BOTH":
			direction = strings.ToUpper(p.next().text)
			hasDirection = true
		}
	}
	if p.atKw("from") {
		p.pos++
		input, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return nil, err
		}
		return normalizedTrimCall(input, nil, direction, false), nil
	}
	first, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.atKw("from") {
		p.pos++
		input, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tRParen, "')'"); err != nil {
			return nil, err
		}
		return normalizedTrimCall(input, first, direction, true), nil
	}
	if hasDirection {
		return nil, fmt.Errorf("cypher: trim(%s ...) requires FROM", direction)
	}
	if p.at(tComma) {
		return nil, fmt.Errorf("cypher: trim character syntax requires FROM")
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	return CallExpr{Name: "trim", Args: []Expr{first}}, nil
}

func normalizedTrimCall(input, characters Expr, direction string, hasCharacters bool) CallExpr {
	if characters == nil {
		characters = LitExpr{Val: nil}
	}
	return CallExpr{Name: "trim", Args: []Expr{
		input, characters, LitExpr{Val: direction}, LitExpr{Val: hasCharacters},
	}}
}
