package cypher

import (
	"fmt"
	"slices"
	"strings"
)

func undefinedVariable(name string) error {
	return &placedError{message: fmt.Sprintf("Variable `%s` not defined", name), code: "42N62", args: []any{name}, name: name}
}

func unknownFunction(name string) error {
	return &placedError{message: fmt.Sprintf("Unknown function '%s'", name), code: "42N48", args: []any{name}, name: name}
}

// maxLocatedNames limits how often locateName checks a query again.
const maxLocatedNames = 100

// locateName finds where the query has the unknown name. The syntax tree has no
// positions. So this checks the query again with another name in one of the
// places: up to the place of the error, the error is then about that name.
func (e *placedError) locateName(src string, check func([]token) error) {
	tokens, err := lex(src)
	if err != nil {
		return
	}
	const other = "\x00"
	tried := 0
	for i, t := range tokens {
		length := qualifiedName(tokens[i:], e.name)
		if length == 0 {
			continue
		}
		if tried++; tried > maxLocatedNames {
			return
		}
		renamed := slices.Clone(tokens)
		renamed[i].text = other + t.text
		found, ok := check(renamed).(*placedError)
		if !ok || found.code != e.code || !strings.HasPrefix(found.name, other) {
			continue
		}
		e.text, e.offset = src, t.start
		if e.code == "42N48" { // functions are known by names in lower case
			located := unknownFunction(src[t.start:tokens[i+length-1].end]).(*placedError)
			e.message, e.args = located.message, located.args
		}
	}
}

// qualifiedName returns how many tokens a name such as a.b.c has, if the
// tokens start with it, or 0.
func qualifiedName(tokens []token, name string) int {
	for i := 0; i+1 < len(tokens); i += 2 {
		text := tokens[i].text
		if tokens[i].kind != tIdent && tokens[i].kind != tKeyword || len(text) > len(name) || !strings.EqualFold(name[:len(text)], text) {
			return 0
		}
		if name = name[len(text):]; name == "" {
			return i + 1
		}
		if tokens[i+1].kind != tDot || name[0] != '.' {
			return 0
		}
		name = name[1:]
	}
	return 0
}
