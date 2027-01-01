package cypher

import (
	"fmt"
	"slices"
	"strings"
)

// clauseStarts are the first words of clauses and commands.
var clauseStarts = func() map[string]bool {
	starts := map[string]bool{"when": true}
	for _, words := range slices.Concat(clauseWords, newClauses, adminWords) {
		word, _, _ := strings.Cut(strings.Trim(words, "'"), " ")
		starts[strings.ToLower(word)] = true
	}
	return starts
}()

// dropAnnotations removes the annotations before clauses, which are metadata
// without an effect on the query:
//
//	@Author(name: "Maja", year: 2026) MATCH (n) RETURN n
//
// Any other @ stays, and is an error for the parser. The places of what is
// removed are returned too.
func dropAnnotations(src string, toks []token) (kept []token, removed [][2]int, err error) {
	p := &parser{toks: toks, src: src}
	for p.pos < len(toks) {
		start := p.pos
		for p.atAnnotation() {
			p.pos += 3
			if err := p.annotationParameters(tRParen); err != nil {
				return nil, nil, err
			}
		}
		if word := p.peek(); p.pos > start && p.atName(0) && !word.quoted && clauseStarts[strings.ToLower(word.text)] {
			removed = append(removed, [2]int{toks[start].start, word.start})
			continue
		}
		p.pos = start + 1
		kept = append(kept, toks[start])
	}
	return kept, removed, nil
}

// stripAnnotations returns the text of a query without its annotations. It
// leaves a wrong one to the parser.
func stripAnnotations(query string) string {
	if !strings.Contains(query, "@") {
		return query
	}
	l := &lexer{src: query}
	if l.run() != nil {
		return query
	}
	_, removed, err := dropAnnotations(query, l.toks)
	if err != nil {
		return query
	}
	for _, place := range slices.Backward(removed) {
		query = query[:place[0]] + query[place[1]:]
	}
	return query
}

// atAnnotation tells whether @name( comes next.
func (p *parser) atAnnotation() bool {
	t := p.peek()
	return t.kind == tInvalid && t.text == "@" && p.atName(1) && p.peekN(2).kind == tLParen
}

// annotationParameters reads the values of an annotation, or the entries of a
// map, up to the end. Only the single value of an annotation can have no name.
func (p *parser) annotationParameters(end tokKind) error {
	if p.take(end, "") == nil {
		return nil
	}
	values := annotationValue
	if end == tRBrace {
		values = annotationEntry
	} else if !p.atName(0) || p.peekN(1).kind != tColon {
		if err := p.annotationLiteral(values); err != nil {
			return err
		}
		return p.take(end, tokName(end))
	}
	var names []string
	for {
		at := sourceOffset(p.peek().start + 1)
		name, err := p.takeName("an identifier")
		if err != nil {
			return err
		}
		if slices.Contains(names, name) {
			return errorAt(at, "42001", nil, fmt.Sprintf("The annotation parameter `%s` occurs more than once", name))
		}
		names = append(names, name)
		if err := p.take(tColon, "':'"); err != nil {
			return err
		}
		if err := p.annotationLiteral(values); err != nil {
			return err
		}
		if p.take(end, "") == nil {
			return nil
		}
		if err := p.take(tComma, "',' or "+tokName(end)); err != nil {
			return err
		}
	}
}

// literalKinds tells which literals can stand at a place of an annotation.
type literalKinds struct {
	lists, maps bool
	text        string
}

var (
	annotationValue   = literalKinds{true, true, "a string, number, boolean, list or map"}
	annotationEntry   = literalKinds{true, false, "a string, number, boolean or list"}
	annotationElement = literalKinds{false, false, "a string, number or boolean"}
)

func (p *parser) annotationLiteral(kinds literalKinds) error {
	t := p.peek()
	switch {
	case t.kind == tString, t.kind == tNumber, p.wordAt(0, "true"), p.wordAt(0, "false"):
		p.pos++
		return nil
	case t.kind == tMinus && p.peekN(1).kind == tNumber:
		p.pos += 2
		return nil
	case t.kind == tLBrace && kinds.maps:
		p.pos++
		return p.annotationParameters(tRBrace)
	case t.kind == tLBracket && kinds.lists:
		p.pos++
		if p.take(tRBracket, "") == nil {
			return nil
		}
		for {
			if err := p.annotationLiteral(annotationElement); err != nil {
				return err
			}
			if p.take(tRBracket, "") == nil {
				return nil
			}
			if err := p.take(tComma, "',' or ']'"); err != nil {
				return err
			}
		}
	}
	return p.unexpected(kinds.text)
}
