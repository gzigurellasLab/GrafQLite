package cypher

import (
	"maps"
	"strings"
)

const hiddenPassword = "******"

// HidePasswords returns a query and its parameters for a list of queries: the
// passwords of administration commands are ******.
func HidePasswords(query string, parameters map[string]any) (string, map[string]any) {
	if !strings.Contains(strings.ToLower(query), "password") {
		return query, parameters
	}
	toks, err := lex(query)
	if err != nil {
		return hiddenPassword, nil // cannot tell where the password is
	}
	var text strings.Builder
	written, copied := 0, false
	hide := func(t token) {
		switch t.kind {
		case tString:
			text.WriteString(query[written:t.start])
			text.WriteString(hiddenPassword)
			written = t.end
		case tParam:
			if !copied {
				parameters, copied = maps.Clone(parameters), true
			}
			if _, given := parameters[t.text]; given {
				parameters[t.text] = hiddenPassword
			}
		}
	}
	p := &parser{toks: toks, src: query}
	for ; p.peek().kind != tEOF; p.pos++ {
		if !p.atWord("password") {
			continue
		}
		if next := p.toks[p.pos+1]; !strings.EqualFold(next.text, "from") || next.kind == tString {
			hide(next)
			continue
		}
		p.pos += 2 // PASSWORD FROM 'old' TO 'new'
		hide(p.peek())
		for !p.atWord("to") && p.peek().kind != tEOF {
			p.pos++
		}
		if p.peek().kind == tEOF {
			break
		}
		hide(p.toks[p.pos+1])
	}
	return text.String() + query[written:], parameters
}
