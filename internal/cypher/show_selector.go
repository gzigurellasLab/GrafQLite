package cypher

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// SelectedNames returns the names, each once, after SHOW SETTINGS,
// SHOW TRANSACTIONS or TERMINATE TRANSACTIONS, and the text after them. Nil
// names stand for all: there are none, or an empty list. In Cypher 25 null can
// be one of them, and is the name of nothing.
func SelectedNames(command string, params Params) (names []any, rest string, err error) {
	toks, err := lex(command)
	if err != nil {
		return nil, "", err
	}
	p := newParser(command, toks)
	verb, noun := p.next().text, p.next().text
	name := strings.ToUpper(verb + " " + strings.TrimRight(noun, "sS") + "s")
	if p.atEOF() || p.at(tSemi) || p.atKw("yield") || p.atKw("where") {
		return nil, p.restOfCommand(), nil
	}
	selector, err := p.parseShowSelector()
	if err != nil {
		return nil, "", syntaxError(err)
	}
	value := ReturnClause{Projection{Items: []ReturnItem{{Expr: selector, Alias: "names"}}}}
	result, err := ExecParams(graph.New(), &Query{Clauses: []Clause{value}, Source: command}, params)
	if err != nil {
		return nil, "", err
	}
	selected, isList := result.RawRows[0][0].([]any)
	expected, wanted := "a string", "STRING"
	if !isList {
		selected = []any{result.RawRows[0][0]}
		expected, wanted = "a string or a list of strings", "STRING or LIST<STRING>"
	}
	version, _ := params[CypherVersionParam].(string)
	for _, item := range selected {
		if _, ok := item.(string); !ok && (item != nil || version != "25") {
			return nil, "", &TypeError{
				message: "Expected " + expected + ", but got: " + ValueText(item),
				status:  gqlstatus.New("22G03").Because("22N27", OptionValueText(item), name, wanted),
			}
		}
		if !slices.Contains(names, item) {
			names = append(names, item)
		}
	}
	return names, p.restOfCommand(), nil
}

func (p *parser) restOfCommand() string {
	if p.atEOF() {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(p.src[p.peek().start:]), ";"))
}
