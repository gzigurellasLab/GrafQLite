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
	left, err := p.parseCondition()
	if err != nil {
		return nil, err
	}
	for p.atKw("and") {
		p.deepen()
		operator := p.pos
		p.pos++
		right, err := p.parseCondition()
		if err != nil {
			return nil, err
		}
		left = p.readExpression(start, operator, BinExpr{Op: "AND", L: left, R: right})
		p.readCondition(start, left, true)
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
		typ, err := p.parseValueType()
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
			typ, err := p.parseValueType()
			if err != nil {
				return nil, err
			}
			return TypePredicate{Value: e, Type: typ, Not: neg}, nil
		}
		if neg && p.labelsAfterIs(0) {
			// IS NOT and labels negates the whole label expression.
			p.requiresCypher25 = true
			names := len(p.names)
			labels, err := p.parseLabelOr()
			if err != nil {
				return nil, err
			}
			p.decideNames(names, labelOrTypeName, e)
			return LabeledExpr{Value: e, Expr: labels, Not: true}, nil
		}
		if p.atTemporalPredicate() {
			op := p.takeTemporalPredicate(neg)
			right, err := p.parseAdditive()
			return BinExpr{Op: op, L: e, R: right}, err
		}
		if p.atWord("typed") {
			p.pos++
			typ, err := p.parseValueType()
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
		return nil, p.wrongInput("an expression")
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
		p.readLiteral(start)
		return p.readExpression(start, start, LitExpr{Val: int64(math.MinInt64)}), nil
	}
	p.negated = p.pos
	isNumber := p.at(tNumber)
	operand, err := p.parsePostfix()
	if err != nil {
		return nil, err
	}
	literal, isLiteral := operand.(LitExpr)
	if isLiteral && isNumber {
		p.readLiteral(start)
	}
	if isLiteral && isNumber && literal.Val == 0.0 {
		// -0.0 is a number of its own, while -(0.0) is 0.0.
		return p.readExpression(start, start, LitExpr{Val: math.Copysign(0, -1)}), nil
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
	if _, isVariable := e.(VarExpr); isVariable && p.at(tLBrace) && p.toks[p.pos-1].kind != tRParen && start+1 != p.afterUse {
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
			if p.pos == p.valueAt {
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
			k, err := p.expectProperty()
			if err != nil {
				return nil, err
			}
			p.readName(propertyName, e)
			e = p.readExpression(start, at, PropExpr{Target: e, Key: k})
		case tLBracket:
			bracket := p.pos
			p.pos++
			// slice or index
			if p.at(tDotDot) {
				p.pos++
				to, err := p.parseExprOpt()
				if err != nil {
					return nil, err
				}
				if to == nil {
					return nil, errorAt(p.sourceOffset(bracket), "42N20", nil, "The start or end (or both) is required for a collection slice")
				}
				if _, err := p.expect(tRBracket, "']'"); err != nil {
					return nil, err
				}
				e = p.readExpression(start, index, SliceExpr{Target: e, To: to})
			} else {
				p.follow("'..'")
				idx, err := p.parseExprOpt()
				if err != nil {
					return nil, err
				}
				if idx == nil && !p.at(tDotDot) {
					return nil, p.wrongInput("an expression")
				}
				p.follow("'..'")
				if p.at(tDotDot) {
					p.pos++
					p.follow("']'")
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
	return p.atKw("is") && p.peekN(1).kind != tColon && p.labelsAfterIs(1)
}

// labelsAfterIs reports whether labels are at the offset, after IS or IS NOT.
// A word such as TYPED is a label if what it needs does not follow.
func (p *parser) labelsAfterIs(offset int) bool {
	word, next := p.peekN(offset), p.peekN(offset+1)
	if word.kind != tIdent && word.kind != tKeyword || word.quoted {
		return true
	}
	inExpression := next.kind == tPipe && p.pos+offset+1 != p.resultAt || next.kind == tAmp
	ends := inExpression || p.startsClause(offset+1) || p.endsOperand(offset+1) && !(next.kind == tColon && p.peekN(offset+2).kind == tColon) &&
		!(next.kind == tPercent && p.endsOperand(offset+2)) // IS NOT :: INTEGER and IS NOT %
	switch strings.ToUpper(word.text) {
	case "NULL", "NORMALIZED":
		return p.cypherVersion == "25" && inExpression
	case "NOT", "TYPED", "LABELED":
		return p.cypherVersion == "25" && ends
	case "BEFORE", "AFTER":
		return p.cypherVersion != "25" || ends
	case "SAME":
		return p.cypherVersion != "25" || !p.wordAt(offset+1, "instant") && !p.wordAt(offset+1, "representation")
	case "NFC", "NFD", "NFKC", "NFKD":
		return !p.wordAt(offset+1, "normalized")
	}
	return true
}

// startsClause reports whether the word at the offset starts the next clause,
// and is not a variable.
func (p *parser) startsClause(offset int) bool {
	word := p.peekN(offset)
	return word.kind == tKeyword && slices.Contains(clauseWords, "'"+strings.ToUpper(word.text)+"'") && !p.endsOperand(offset+1)
}

// atTemporalPredicate reports whether the words after IS or IS NOT belong to a
// predicate that compares two temporal values.
func (p *parser) atTemporalPredicate() bool {
	return p.cypherVersion == "25" && (p.atWord("before") || p.atWord("after") || p.atWord("same")) && !p.peek().quoted
}

// takeTemporalPredicate moves past those words and returns the operator.
func (p *parser) takeTemporalPredicate(negated bool) string {
	operator := "IS "
	if negated {
		operator = "IS NOT "
	}
	word := strings.ToUpper(p.next().text)
	if word == "SAME" {
		word += " " + strings.ToUpper(p.next().text) // INSTANT or REPRESENTATION, see labelsAfterIs
	}
	return operator + word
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
		expression, hidden, err := p.parseInterpolatedString(t.text)
		if p.literals != nil {
			p.literals[t.start] = hiddenLiteral{t.end, "s'" + hidden + "'"}
		}
		return expression, err
	case tString, tNumber:
		if err := p.checkNumber("an expression"); err != nil {
			return nil, err
		}
		p.pos++
		p.readLiteral(p.pos - 1)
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
			p.readLiteral(p.pos - 1)
			return LitExpr{Val: true}, nil
		case "false":
			p.pos++
			p.readLiteral(p.pos - 1)
			return LitExpr{Val: false}, nil
		case "null":
			p.pos++
			p.readLiteral(p.pos - 1)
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
			return p.parseExistsCall()
		case "all", "any", "none", "single":
			// These are keywords (UNION ALL) but also predicate functions.
			name := strings.ToLower(t.text)
			if p.atPredicateCall() {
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
	if p.atPathValue(t) {
		return p.parsePathValue()
	}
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
		p.readLiteral(p.pos - 1)
		return LitExpr{Val: value}, nil
	}
	variable := VarExpr{Name: variableName(t)}
	p.readVariable(variable.Name, t)
	return variable, nil
}

// parseInterpolatedString also returns the text without its literals, as Neo4j
// writes it.
func (p *parser) parseInterpolatedString(body string) (_ Expr, hidden string, err error) {
	parts := make([]Expr, 0, 4)
	var literal strings.Builder
	flushLiteral := func() {
		if literal.Len() != 0 {
			parts = append(parts, LitExpr{Val: decodeInterpolatedLiteral(literal.String())})
			literal.Reset()
			hidden += "{" + hiddenPassword + "}"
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
			return nil, "", err
		}
		expressionSource := strings.TrimSpace(body[position+1 : end])
		if expressionSource == "" {
			return nil, "", fmt.Errorf("cypher: string interpolation requires a non-empty expression")
		}
		tokens, err := lex(expressionSource)
		if err != nil {
			return nil, "", fmt.Errorf("cypher: invalid string interpolation expression: %w", err)
		}
		inner := &parser{src: expressionSource, toks: tokens, depth: p.depth, literals: literalsRead{}}
		expression, err := inner.parseExpr()
		if err != nil {
			return nil, "", fmt.Errorf("cypher: invalid string interpolation expression: %w", err)
		}
		if !inner.atEOF() {
			return nil, "", fmt.Errorf("cypher: unexpected %s in string interpolation expression", inner.peek().String())
		}
		parts = append(parts, CallExpr{Name: "__stringinterpolate", Args: []Expr{expression}})
		hidden += "{" + inner.literals.hide(expressionSource) + "}"
		position = end + 1
	}
	flushLiteral()
	if len(parts) == 0 {
		return LitExpr{Val: ""}, hidden, nil
	}
	result := parts[0]
	for _, part := range parts[1:] {
		result = BinExpr{Op: "||", L: result, R: part}
	}
	return result, hidden, nil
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
			names := len(p.names)
			if c.Operand != nil && isExtendedCaseComparatorStart(p) {
				comparison, err = p.parseCaseComparator()
				if comparison.Labeled != nil {
					p.decideNames(names, labelOrTypeName, c.Operand)
				}
			} else {
				if c.Operand != nil {
					p.follow(p.caseOperators()...)
				}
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
		return nil, p.unexpected("'WHEN'")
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
	switch {
	case p.at(tColon):
		return p.cypherVersion == "25" || p.peekN(1).kind == tColon
	case p.atKw("starts"), p.atKw("ends"):
		return p.wordAt(1, "with")
	case p.atKw("is"):
		return !p.isVariableIs()
	case p.atKw("in"), p.atKw("contains"):
		return p.cypherVersion == "25" && !p.isOperandBefore(1)
	}
	return false
}

// isVariableIs reports whether IS is a variable in the WHEN of a CASE.
func (p *parser) isVariableIs() bool {
	next := p.peekN(1)
	switch next.kind {
	case tColon:
		return p.peekN(2).kind != tColon
	case tPlus, tMinus, tLBracket, tLBrace:
		return true
	case tPercent, tKeyword:
		if p.cypherVersion == "25" && p.endsOperand(2) {
			return false // a label expression
		}
	}
	return p.isOperandBefore(1)
}

// isOperandBefore reports whether a word such as IN is a variable in the WHEN
// of a CASE, since the token after it cannot start an expression.
func (p *parser) isOperandBefore(offset int) bool {
	switch p.peekN(offset).kind {
	case tComma, tDot, tStar, tSlash, tPercent, tPow, tConcat, tEq, tNeq, tLt, tArrowL, tLe, tGt, tGe, tMatch:
		return true
	}
	return slices.ContainsFunc([]string{"then", "and", "or", "xor", "in", "is", "contains", "starts", "ends"}, func(word string) bool {
		return p.wordAt(offset, word)
	})
}

// caseOperators returns what else than an expression can follow WHEN or a comma
// in a CASE with an operand.
func (p *parser) caseOperators() []string {
	operators := quotedWords("!=,::,<=,<>,<,=,=~,>=,>,ENDS WITH,IS,STARTS WITH")
	if p.cypherVersion == "25" {
		operators = append(operators, quotedWords(":,CONTAINS,IN")...)
	}
	return operators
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
		if !p.at(tColon) {
			p.requiresCypher25 = true
			labels, err := p.parseLabelOr()
			return CaseComparator{Op: "IS LABELED", Labeled: &labels}, err
		}
		p.pos++
		typ, err := p.parseValueType()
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
		} else if p.atKw("in") || p.atKw("contains") {
			comparison.Op = strings.ToUpper(p.next().text)
		} else if p.atKw("is") {
			p.pos++
			if p.atKw("not") && !p.labelsAfterIs(0) {
				comparison.Negated = true
				p.pos++
			}
			switch {
			case p.cypherVersion == "25" && !p.at(tColon) && p.labelsAfterIs(0):
				p.requiresCypher25 = true
				comparison.Op = "IS LABELED"
				if comparison.Negated {
					comparison.Op = "IS NOT LABELED"
				}
				labels, err := p.parseLabelsAfterIs()
				comparison.Labeled = &labels
				return comparison, err
			case p.atTemporalPredicate():
				comparison.Op = p.takeTemporalPredicate(comparison.Negated)
				value, err := p.parseAdditive()
				comparison.Value = value
				return comparison, err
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
				typ, err := p.parseValueType()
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
				typ, err := p.parseValueType()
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
				if !comparison.Negated {
					p.follow("an expression", "','", "'NOT'", "'THEN'")
				}
				return CaseComparator{}, p.wrongInput("'NFC'", "'NFD'", "'NFKC'", "'NFKD'", "'NORMALIZED'", "'NULL'", "'TYPED'")
			}
		}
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
	if replacedFunctions[lower] != "" {
		p.noteDeprecated(p.toks[p.pos-2].start, replacedFunction(lower))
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
		property, err := p.expectProperty()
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
		p.follow("')'", "','")
	} else if p.atKw("all") && !p.isPredicateAllCall() {
		p.pos++ // the default
		if p.at(tStar) {
			p.pos++
			return nil, p.wrongInput("an expression")
		}
		p.follow("')'", "','")
	} else {
		p.follow("')'", "'ALL'", "'DISTINCT'")
	}
	if p.at(tStar) {
		if lower != "count" {
			return nil, p.wrongInput("an expression")
		}
		p.pos++
		call.Star = true
	} else if !p.at(tRParen) {
		for {
			metricArgument := (lower == "vector_distance" && len(call.Args) == 2) || (lower == "vector_norm" && len(call.Args) == 1)
			at := p.sourceOffset(p.pos)
			coordinateTypeArgument := lower == "vector" && len(call.Args) == 2
			var a Expr
			var err error
			if lower == "normalize" && len(call.Args) == 1 {
				a, err = p.parseNormalForm()
			} else if coordinateTypeArgument && (p.at(tIdent) || p.at(tKeyword)) {
				a, err = p.parseCoordinateType()
			} else if metricArgument && (p.at(tIdent) || p.at(tKeyword)) {
				metric := strings.ToUpper(p.next().text)
				if !slices.Contains(vectorMetrics[lower], metric) {
					unknown := unknownMetric(lower, metric)
					unknown.offset = int(at) - 1
					return nil, unknown
				}
				a = LitExpr{Val: metric}
			} else {
				a, err = p.parseExpr()
			}
			if err != nil {
				return nil, err
			}
			if lower == "vector" && len(call.Args) == 1 {
				if err := checkDimension(at, a); err != nil {
					return nil, err
				}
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

// checkDimension returns the error for a literal that is no dimension of a vector.
func checkDimension(at sourceOffset, dimension Expr) error {
	value, _ := constantValue(dimension)
	number, isInteger := value.(int64)
	if !isInteger || number >= 1 && number <= maxVectorDimension {
		return nil
	}
	return errorAt(at, "42N31", []any{"dimension", "NUMBER", 1, maxVectorDimension, number},
		fmt.Sprintf("Invalid input. '%d' is not a valid value. Must be a number in the range 1 to %d.", number, maxVectorDimension))
}

// parseNormalForm reads the second argument of normalize(), which is a keyword.
func (p *parser) parseNormalForm() (Expr, error) {
	at := p.sourceOffset(p.pos)
	word := p.next()
	form := strings.ToUpper(word.text)
	if word.kind != tIdent && word.kind != tKeyword || word.quoted || !slices.Contains(normalForms, form) || !p.at(tRParen) {
		return nil, errorAt(at, "42N49", []any{word.text}, "Invalid normal form, expected NFC, NFD, NFKC, NFKD")
	}
	return LitExpr{Val: form}, nil
}

var normalForms = []string{"NFC", "NFD", "NFKC", "NFKD"}

const trimSignature = "trim(input :: STRING) :: STRING or trim([[LEADING | TRAILING | BOTH] [trimCharacterString :: STRING] FROM] input :: STRING) :: STRING"

// parseTrimCall handles the simple trim(input) spelling, Cypher's grammar form
// trim([LEADING|TRAILING|BOTH] [characters] FROM input), and the same as
// arguments: trim('BOTH', characters, input).
func (p *parser) parseTrimCall() (Expr, error) {
	start := p.pos - 2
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
		return normalizedTrimCall(input, nil, LitExpr{Val: direction}, false), nil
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
		return normalizedTrimCall(input, first, LitExpr{Val: direction}, true), nil
	}
	if hasDirection {
		return nil, p.expectKw("from")
	}
	args := []Expr{first}
	for p.at(tComma) {
		if err := p.skipListComma("an expression"); err != nil {
			return nil, err
		}
		argument, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		args = append(args, argument)
	}
	if _, err := p.expect(tRParen, "')'"); err != nil {
		return nil, err
	}
	switch len(args) { // trim(specification, [characters,] input)
	case 1:
		return CallExpr{Name: "trim", Args: args}, nil
	case 2:
		return normalizedTrimCall(args[1], nil, first, false), nil
	case 3:
		return normalizedTrimCall(args[2], args[1], first, true), nil
	}
	return nil, errorAt(p.sourceOffset(start), "42I13", []any{3, len(args), "trim", trimSignature}, "Too many parameters for function 'trim'")
}

func normalizedTrimCall(input, characters, direction Expr, hasCharacters bool) CallExpr {
	if characters == nil {
		characters = LitExpr{Val: nil}
	}
	return CallExpr{Name: "trim", Args: []Expr{
		input, characters, direction, LitExpr{Val: hasCharacters},
	}}
}
