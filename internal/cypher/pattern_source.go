package cypher

import (
	"slices"
	"strings"
)

// patternsText writes the patterns of a MATCH as Neo4j does in its messages.
// It works on the tokens, because the parsed patterns do not keep how the
// query writes numbers, labels and arrows.
func patternsText(source string, tokens []token) string {
	w := &patternWriter{source: source, tokens: tokens}
	for {
		w.pattern()
		if !w.at(0, tComma) {
			return w.out.String()
		}
		w.next()
		w.out.WriteString(", ")
	}
}

type patternWriter struct {
	source string
	tokens []token
	pos    int
	out    strings.Builder
	// addLength writes the length 1 for a relationship that has none.
	addLength bool
	// neverRepeated writes {0} for each quantifier.
	neverRepeated bool
}

// emptyPatternText writes a pattern of which every part is repeated 0 times.
func emptyPatternText(source string, tokens []token) string {
	w := &patternWriter{source: source, tokens: tokens, neverRepeated: true}
	w.pattern()
	return w.out.String()
}

func (w *patternWriter) peek(ahead int) token {
	if w.pos+ahead < 0 || w.pos+ahead >= len(w.tokens) {
		return token{kind: tEOF}
	}
	return w.tokens[w.pos+ahead]
}

func (w *patternWriter) at(ahead int, kind tokKind) bool { return w.peek(ahead).kind == kind }

func (w *patternWriter) atWord(ahead int) bool {
	return w.at(ahead, tIdent) || w.at(ahead, tKeyword)
}

func (w *patternWriter) next() token {
	w.pos++
	return w.peek(-1)
}

// write reads one token and writes it as it is in the query.
func (w *patternWriter) write() {
	written := w.next()
	w.out.WriteString(w.source[written.start:written.end])
}

func (w *patternWriter) name() { w.out.WriteString(neo4jQuoteIdentifier(w.next().text)) }

func (w *patternWriter) pattern() {
	if w.atWord(0) && w.at(1, tEq) {
		w.name()
		w.next()
		w.out.WriteString(" = ")
	}
	if w.atWord(0) && w.at(1, tLParen) && w.at(2, tLParen) && strings.HasSuffix(strings.ToLower(w.peek(0).text), "path") ||
		w.atWord(0) && strings.EqualFold(w.peek(0).text, "allShortestPaths") {
		if strings.EqualFold(w.next().text, "shortestPath") {
			w.out.WriteString("shortestPath")
		} else {
			w.out.WriteString("allShortestPaths")
		}
		w.write()
		w.pattern()
		w.write()
		return
	}
	w.selector()
	for first := true; w.at(0, tLParen); first = false {
		if !first {
			w.out.WriteString(" ")
		}
		if w.at(1, tLParen) || w.atWord(1) && w.at(2, tEq) {
			w.group()
		} else {
			w.path()
		}
	}
}

// selector writes a path selector and a path mode, with the count and the word
// PATHS that a selector stands for: ANY SHORTEST is SHORTEST 1 PATHS.
func (w *patternWriter) selector() {
	var selector, mode, count, paths string
	for ; w.atWord(0) || w.at(0, tNumber) || w.at(0, tParam); w.pos++ {
		if !w.atWord(0) {
			count = w.source[w.peek(0).start:w.peek(0).end]
			continue
		}
		switch word := strings.ToUpper(w.peek(0).text); word {
		case "ANY":
			selector, count, paths = "ANY", "1", "PATHS"
		case "ALL":
			selector = "ALL"
		case "SHORTEST":
			paths = "PATHS"
			if selector == "ALL" {
				selector = "ALL SHORTEST"
			} else {
				selector, count = "SHORTEST", "1"
			}
		case "GROUP", "GROUPS":
			paths = "PATH GROUPS"
		case "PATH", "PATHS":
		default:
			mode = word
		}
	}
	if selector == "ALL" { // the same as no selector
		selector = ""
	}
	for _, word := range []string{selector, count, mode, paths} {
		if word != "" {
			w.out.WriteString(word + " ")
		}
	}
}

// group writes a pattern in parentheses with its quantifier.
func (w *patternWriter) group() {
	w.write()
	w.pattern()
	if !w.at(0, tRParen) {
		w.next()
		w.out.WriteString(" WHERE ")
		w.expression()
	}
	w.write()
	w.quantifier()
}

func (w *patternWriter) quantifier() {
	if w.neverRepeated {
		written := w.out.String()
		defer func() {
			w.out.Reset()
			w.out.WriteString(written + "{0}")
		}()
	}
	switch {
	case w.at(0, tPlus), w.at(0, tStar):
		w.write()
	case w.at(0, tLBrace):
		for !w.at(0, tRBrace) && !w.at(0, tEOF) {
			comma := w.at(0, tComma)
			w.write()
			if comma {
				w.out.WriteString(" ")
			}
		}
		w.write()
	}
}

// path writes nodes and the relationships between them.
func (w *patternWriter) path() {
	w.element(tRParen)
	for w.at(0, tMinus) || w.at(0, tArrowL) {
		if relationship := w.relationship(); w.at(0, tPlus) || w.at(0, tStar) || w.at(0, tLBrace) {
			// Neo4j writes (a)-->+(b) as the group that it stands for.
			w.out.WriteString(" (()" + relationship + "())")
			w.quantifier()
			w.out.WriteString(" ")
		} else {
			w.out.WriteString(relationship)
		}
		w.element(tRParen)
	}
}

// relationship reads a relationship without its quantifier, and returns it.
func (w *patternWriter) relationship() string {
	before := w.out
	w.out = strings.Builder{}
	incoming := w.next().kind == tArrowL
	if w.at(0, tLBracket) && w.at(1, tRBracket) {
		w.pos += 2
	} else if w.at(0, tLBracket) {
		w.element(tRBracket)
	} else if w.addLength {
		w.out.WriteString("[*1..1]")
	}
	body, outgoing := w.out.String(), w.next().kind == tArrowR
	w.out = before
	switch {
	case incoming && !outgoing:
		return "<-" + body + "-"
	case outgoing && !incoming:
		return "-" + body + "->"
	}
	return "-" + body + "-"
}

// element writes a node or the brackets of a relationship.
func (w *patternWriter) element(end tokKind) {
	w.write()
	start := w.out.Len()
	space := func() {
		if w.out.Len() > start {
			w.out.WriteString(" ")
		}
	}
	if w.atWord(0) && !w.beginsPart("is", end) && !w.beginsPart("where", end) {
		w.name()
	}
	if w.beginsPart("is", end) {
		space()
		w.next()
		w.out.WriteString("IS ")
		w.labels(end)
	} else if w.at(0, tColon) {
		w.labels(end)
	}
	if w.at(0, tStar) {
		w.hops()
	} else if w.addLength && end == tRBracket {
		w.out.WriteString("*1..1")
	}
	if w.at(0, tLBrace) || w.at(0, tParam) {
		space()
		w.expression()
	}
	if w.beginsPart("where", end) {
		space()
		w.next()
		w.out.WriteString("WHERE ")
		w.expression()
	}
	w.write()
}

func (w *patternWriter) atKeyword(ahead int, word string) bool {
	return w.atWord(ahead) && !w.peek(ahead).quoted && strings.EqualFold(w.peek(ahead).text, word)
}

// beginsPart tells whether the word is next, and not as the name of the element.
func (w *patternWriter) beginsPart(word string, end tokKind) bool {
	return w.atKeyword(0, word) && !slices.Contains([]tokKind{end, tColon, tLBrace, tStar}, w.peek(1).kind)
}

// labels writes a label expression. It ends before the length, the properties
// or the predicate of the element.
func (w *patternWriter) labels(end tokKind) {
	named := false // whether a label ends here, so that a word can only be WHERE
	for depth := 0; depth > 0 || !w.at(0, end); {
		switch w.peek(0).kind {
		case tLBrace, tStar, tEOF:
			return
		case tParam: // $any(...) or $all(...)
			if !w.at(1, tLParen) {
				return
			}
			w.write()
			w.write()
			w.expression()
			w.write()
			named = true
		case tDynamic:
			w.dynamic()
			named = true
		case tIdent, tKeyword:
			if named {
				return
			}
			w.name()
			named = true
		case tLParen:
			depth++
			w.write()
		case tRParen:
			depth--
			w.write()
		default:
			w.write()
			named = false
		}
	}
}

// dynamic writes $(...), which stands for $all(...).
func (w *patternWriter) dynamic() {
	inner := w.next().text
	w.out.WriteString("$all(")
	if tokens, err := lex(inner); err == nil {
		nested := &patternWriter{source: inner, tokens: tokens}
		nested.expression()
		inner = nested.out.String()
	}
	w.out.WriteString(inner + ")")
}

// hops writes the length of a relationship: *2 stands for *2..2.
func (w *patternWriter) hops() {
	w.write()
	if exact := w.peek(0); exact.kind == tNumber && !w.at(1, tDotDot) {
		w.write()
		w.out.WriteString(".." + w.source[exact.start:exact.end])
		return
	}
	for w.at(0, tNumber) || w.at(0, tDotDot) {
		w.write()
	}
}

// expression writes tokens up to the bracket that closes the element or the
// comma that ends the pattern.
func (w *patternWriter) expression() {
	var open []tokKind // brackets
	inside := func(kind tokKind) bool { return len(open) > 0 && open[len(open)-1] == kind }
	tight, label := false, false // no space after the token before, and it belongs to a label expression
	for start := w.pos; ; {
		next := w.peek(0)
		last := w.peek(-1)
		if w.pos == start {
			last = token{}
		}
		value := endsValue(last)
		spaced := w.pos != start && !tight && last.kind != tLParen && last.kind != tLBracket && last.kind != tLBrace
		space := func() {
			if spaced {
				w.out.WriteString(" ")
			}
		}
		wasLabel := label
		tight, label = false, false
		switch next.kind {
		case tEOF, tSemi:
			return
		case tRParen, tRBracket, tRBrace:
			if len(open) == 0 {
				return
			}
			if inside(subqueryBrace) {
				w.out.WriteString(" ")
			}
			open = open[:len(open)-1]
			w.write()
			if len(open) == 0 && w.tokens[start].kind == tLBrace {
				return // the properties of an element
			}
		case tComma:
			if len(open) == 0 {
				return
			}
			w.write()
		case tLParen:
			if call := (last.kind == tIdent || last.kind == tKeyword || last.kind == tParam) && !isOperatorWord(last); !call {
				space()
			}
			open = append(open, next.kind)
			w.write()
		case tLBracket:
			if !value {
				space()
			}
			open = append(open, next.kind)
			w.write()
		case tLBrace:
			subquery := value && (w.atKeyword(-1, "exists") || w.atKeyword(-1, "count") || w.atKeyword(-1, "collect"))
			if !value || subquery {
				space()
			}
			open = append(open, next.kind)
			w.write()
			if subquery {
				open[len(open)-1] = subqueryBrace
				w.out.WriteString(" ")
				if w.at(0, tLParen) {
					w.out.WriteString("MATCH ")
				}
			}
		case tDot, tDotDot:
			w.write()
			tight = true
		case tColon:
			w.write()
			if inside(tLBrace) && !wasLabel {
				break // between a key and its value
			}
			tight, label = true, true
		case tPipe, tAmp, tBang:
			if wasLabel {
				w.write()
				tight, label = true, true
				break
			}
			space()
			w.write()
		case tMinus, tArrowL:
			if after := w.peek(1).kind; w.at(-1, tRParen) && (after == tMinus || after == tArrowR || after == tLBracket) {
				w.out.WriteString(w.relationship())
				tight = true
				break
			}
			space()
			w.write()
			tight = !value
		case tPlus:
			space()
			w.write()
			tight = !value
		case tString:
			space()
			text, _ := w.next().val.(string)
			w.out.WriteString("'" + text + "'") // without escapes, as Neo4j does
		case tDynamic:
			space()
			w.dynamic()
			label = wasLabel
		case tIdent, tKeyword:
			w.word(next, space, inside(tLBrace))
			label = wasLabel
		default:
			space()
			w.write()
		}
	}
}

// subqueryBrace marks the brace of EXISTS { ... } among the open brackets.
const subqueryBrace tokKind = -1

func endsValue(last token) bool {
	switch last.kind {
	case tRParen, tRBracket, tRBrace, tNumber, tString, tParam:
		return true
	case tIdent, tKeyword:
		return !isOperatorWord(last)
	}
	return false
}

func (w *patternWriter) word(word token, space func(), inMap bool) {
	upper := strings.ToUpper(word.text)
	switch {
	case w.at(-1, tDot), w.at(-1, tColon) && !inMap, w.at(1, tColon) && inMap:
		space()
		w.name()
	case !word.quoted && (upper == "TRUE" || upper == "FALSE"):
		space()
		w.next()
		w.out.WriteString(strings.ToLower(upper))
	case isOperatorWord(word), !word.quoted && w.at(1, tLBrace) && (upper == "EXISTS" || upper == "COUNT" || upper == "COLLECT"):
		switch upper { // Neo4j writes CASE on several lines
		case "WHEN", "ELSE":
			w.out.WriteString("\n  ")
		case "END":
			w.out.WriteString("\n")
		default:
			space()
		}
		w.next()
		w.out.WriteString(upper)
	default:
		space()
		w.name()
	}
}

// isOperatorWord tells whether a token is a word of the language in an
// expression, and not a name.
func isOperatorWord(word token) bool {
	if word.quoted || word.kind != tIdent && word.kind != tKeyword {
		return false
	}
	switch strings.ToUpper(word.text) {
	case "AND", "OR", "XOR", "NOT", "IN", "IS", "NULL", "STARTS", "ENDS", "WITH", "CONTAINS", "WHERE", "MATCH", "RETURN",
		"CASE", "WHEN", "THEN", "ELSE", "END", "AS", "DISTINCT":
		return true
	}
	return false
}
