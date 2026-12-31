package cypher

import (
	"fmt"
	"strings"
)

// ShowDatabasesCommand is a SHOW DATABASE command, taken apart.
type ShowDatabasesCommand struct {
	Scope     string // DEFAULT, HOME or nothing
	Name      string
	Parameter string // the parameter that has the name
	Yield     string // what follows YIELD, also for a WHERE without YIELD
}

// Noun is the name of the columns of the command in ShowDefaultColumns.
func (c ShowDatabasesCommand) Noun() string {
	if c.Scope != "" {
		return "SCOPED DATABASE"
	}
	return "DATABASES"
}

// ParseShowDatabases takes a SHOW DATABASE command apart. It reports false for
// other commands.
func ParseShowDatabases(command string) (result ShowDatabasesCommand, ok bool, err error) {
	toks, lexError := lex(command)
	if lexError != nil {
		return result, false, nil
	}
	p := &parser{toks: toks, src: command}
	atEnd := func(offset int) bool {
		kind := p.peekN(offset).kind
		return kind == tEOF || kind == tSemi && p.peekN(offset+1).kind == tEOF
	}
	if result, ok, err = p.readShowDatabases(atEnd); !ok || err != nil {
		return result, ok, err
	}
	rest := strings.TrimSuffix(strings.TrimSpace(command[p.peek().end:]), ";")
	switch {
	case atEnd(0):
	case p.atWord("yield"):
		result.Yield = rest
	case p.atWord("where"):
		// In brackets, because no other clause can follow without YIELD.
		result.Yield = quotedNames(showDefaultColumns[result.Noun()]) + " WHERE (" + rest + "\n)"
	default:
		return result, true, syntaxError(fmt.Errorf("cypher: invalid input %q: expected WHERE or YIELD", p.peek().text))
	}
	return result, true, nil
}

// readShowDatabases reads a SHOW DATABASE command up to YIELD or WHERE. The
// function reports whether the command ends at a token after the next one.
func (p *parser) readShowDatabases(atEnd func(offset int) bool) (result ShowDatabasesCommand, ok bool, err error) {
	if !p.atWord("show") {
		return result, false, nil
	}
	p.pos++
	for _, scope := range []string{"default", "home"} {
		if p.atWord(scope) && p.atName(1) && strings.HasPrefix(strings.ToLower(p.peekN(1).text), "database") {
			result.Scope = strings.ToUpper(scope)
			p.pos++
			break
		}
	}
	if !p.atWord("database") && !p.atWord("databases") {
		return ShowDatabasesCommand{}, false, nil
	}
	if result.Scope != "" && !p.atWord("database") {
		return result, true, syntaxError(fmt.Errorf("cypher: invalid input %q: expected DATABASE", p.peek().text))
	}
	p.pos++
	// YIELD and WHERE are names when nothing follows them, or another YIELD.
	atTail := (p.atWord("yield") || p.atWord("where")) && !p.peek().quoted && !atEnd(1) &&
		!(p.atName(1) && !p.peekN(1).quoted && strings.EqualFold(p.peekN(1).text, "yield") && !atEnd(2))
	if result.Scope == "" && !atTail && !atEnd(0) {
		if p.at(tParam) {
			result.Parameter = p.next().text
		} else {
			if result.Name, err = p.expectName("an identifier"); err != nil {
				return result, true, syntaxError(err)
			}
			for p.at(tDot) {
				p.pos++
				part, err := p.expectName("an identifier")
				if err != nil {
					return result, true, syntaxError(err)
				}
				result.Name += "." + part
			}
		}
	}
	return result, true, nil
}

// DatabaseName returns the name that the command gives, if it gives one.
func (c ShowDatabasesCommand) DatabaseName(params Params) (name string, named bool, err error) {
	if c.Parameter == "" {
		return c.Name, c.Name != "", nil
	}
	value, ok := params[c.Parameter]
	if !ok {
		return "", true, NewMissingParameterError(params, c.Parameter)
	}
	if name, ok = value.(string); !ok {
		return "", true, typeError("Expected parameter $%s to have type String but was %s", c.Parameter, labelPredicateValueType(value))
	}
	return name, true, nil
}
