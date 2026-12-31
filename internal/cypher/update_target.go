package cypher

import (
	"fmt"
	"strings"
)

// followProperty notes what can come after a property that SET or REMOVE
// changes.
func (p *parser) followProperty(dynamicKey Expr) {
	switch {
	case p.cypherVersion == "25":
		p.follow("an expression")
	case dynamicKey == nil:
		p.follow("an expression", "'.'")
	}
}

// wrongUpdateTarget is the error for SET or REMOVE of something that is not a
// property. The parser has read it from the token at the position start.
func (p *parser) wrongUpdateTarget(clause string, start int) error {
	isName := p.pos == start+1 && (p.toks[start].kind == tIdent || p.toks[start].kind == tKeyword)
	if p.cypherVersion == "25" {
		switch {
		case clause == "SET" && isName:
			return p.wrongInput("an expression", "'+='", "':'", "'='", "'IS'")
		case clause == "SET" && !p.at(tEq):
			return p.wrongInput("an expression", "'='")
		}
		for p.toks[start].kind == tLParen {
			start++
		}
		const input, expected = "none property access expression", "static property access or dynamic property access"
		return errorAt(p.sourceOffset(start), "42I06", []any{input, expected}, fmt.Sprintf("Invalid input %s, expected: %s.", input, expected))
	}
	words := []string{"'.'", "'['"}
	switch {
	case isName:
		words = append(words, "an expression", "':'", "'IS'")
		if clause == "SET" {
			words = append(words, "'+='", "'='")
		}
	case p.toks[start].kind == tLParen:
		words = append(words, "an expression")
	}
	return p.wrongInput(words...)
}

// updatedItems has the texts of the items of SET or REMOVE, for the error about
// several labels after IS.
type updatedItems struct {
	keyword int // the position of SET or REMOVE
	texts   []string
	wrong   bool
}

func (u *updatedItems) read(p *parser, first int) {
	text := func(from, to int) string { return p.src[p.toks[from].start:p.toks[to-1].end] }
	labels := p.labelsOfIs
	if labels == 0 {
		u.texts = append(u.texts, text(first, p.pos))
		return
	}
	p.labelsOfIs, u.wrong = 0, true
	start := labels
	for depth, i := 0, labels; i <= p.pos; i++ {
		switch {
		case i == p.pos || depth == 0 && p.toks[i].kind == tColon:
			u.texts = append(u.texts, text(first, labels-1)+" IS "+text(start, i))
			start = i + 1
		case p.toks[i].kind == tLParen, p.toks[i].kind == tLBracket, p.toks[i].kind == tLBrace:
			depth++
		case p.toks[i].kind == tRParen, p.toks[i].kind == tRBracket, p.toks[i].kind == tRBrace:
			depth--
		}
	}
}

func (u *updatedItems) wrongLabels(p *parser, clause string) error {
	if !u.wrong {
		return nil
	}
	items := strings.Join(u.texts, ", ")
	return errorAt(p.sourceOffset(u.keyword), "42I29", []any{clause, items},
		fmt.Sprintf("It is not supported to use the `IS` keyword together with multiple labels in `%s`. Rewrite the expression as `%s`.", clause, items))
}

// labelTest returns the ':' or IS of the label expression that starts at the
// token.
func labelTest(tokens []token, start int) int {
	depth := 0
	for at := start; at < len(tokens); at++ {
		switch tokens[at].kind {
		case tLParen, tLBracket, tLBrace:
			depth++
		case tRParen, tRBracket, tRBrace:
			depth--
		case tColon:
			if depth == 0 {
				return at
			}
		case tKeyword:
			if depth == 0 && strings.EqualFold(tokens[at].text, "is") {
				return at
			}
		}
	}
	return start
}
