package cypher

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

func undefinedVariable(name string) error {
	return &placedError{message: fmt.Sprintf("Variable `%s` not defined", name), code: "42N62", args: []any{name}, name: name}
}

func undefinedVariableAt(at sourceOffset, name string) error {
	return errorAt(at, "42N62", []any{name}, fmt.Sprintf("Variable `%s` not defined", name))
}

func unknownFunction(name string) error {
	if strings.EqualFold(name, "distance") {
		return &placedError{message: "'distance' has been replaced by 'point.distance'", code: "42N48", args: []any{"distance"}, name: name}
	}
	return &placedError{message: fmt.Sprintf("Unknown function '%s'", name), code: "42N48", args: []any{name}, name: name}
}

// distinctInFunction is the error about DISTINCT in the call of a function that
// is no aggregate.
func distinctInFunction(name string) error {
	last := name[strings.LastIndexByte(name, '.')+1:]
	return &placedError{message: fmt.Sprintf("Invalid use of DISTINCT with function '%s'", last), code: "42I27", args: []any{last}, name: name}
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
	const other = "\x01"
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
		// In Cypher 25, the other name makes a wrong call one of an unknown function.
		sameError := ok && (found.code == e.code || e.code == "42I27" && found.code == "42N48")
		if !sameError || !strings.HasPrefix(found.name, other) {
			continue
		}
		e.text, e.offset = src, t.start
		// Functions are known by names in lower case.
		written := src[t.start:tokens[i+length-1].end]
		switch e.code {
		case "42N48":
			located := unknownFunction(written).(*placedError)
			e.message, e.args = located.message, located.args
		case "42I27":
			located := distinctInFunction(written).(*placedError)
			e.message, e.args = located.message, located.args
		}
	}
}

// qualifiedName returns how many tokens a name such as a.b.c has, if the
// tokens start with it, or 0.
func qualifiedName(tokens []token, name string) int {
	for i := 0; i+1 < len(tokens); i += 2 {
		text := variableName(tokens[i])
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

func unknownProcedure(name string) error {
	return errorAt(0, "42N08", []any{name}, fmt.Sprintf("There is no procedure with the name `%s` registered for this database instance. "+
		"Please ensure you've spelled the procedure name correctly and that the procedure is properly deployed.", name))
}

// IsUnknownProcedure reports whether an error says that a procedure does not
// exist.
func IsUnknownProcedure(err error) bool {
	var placed *placedError
	return errors.As(err, &placed) && placed.code == "42N08"
}

func alreadyDeclared(at sourceOffset, name string) error {
	return errorAt(at, "42N59", []any{name}, fmt.Sprintf("Variable `%s` already declared", name))
}

// declareAgain is the error about a new variable with the name of a variable
// that the scope clause of the subquery imports.
func (s *semScope) declareAgain(at sourceOffset, name string) error {
	if _, imported := s.imported[name]; !imported {
		return nil
	}
	return errorAt(at, "42N07", []any{name}, fmt.Sprintf("The variable `%s` is shadowing a variable with the same name from the outer scope and needs to be renamed", name))
}

// checkNew checks that the rows do not have a variable yet.
func (s *semScope) checkNew(at sourceOffset, name string) error {
	if !s.has(name) {
		return nil
	}
	if err := s.declareAgain(at, name); err != nil {
		return err
	}
	return alreadyDeclared(at, name)
}

// checkSubqueryColumn checks that the outer rows do not have a column that a
// CALL subquery returns.
func (s *semScope) checkSubqueryColumn(subquery SubqueryClause, name string) error {
	if subquery.wholeTable || subquery.replacesNames || !s.has(name) {
		return nil
	}
	at := subquery.unionAt
	if returned, ok := subquery.Clauses[len(subquery.Clauses)-1].(ReturnClause); ok && at == 0 {
		for _, item := range returned.Items {
			if colName(item) == name {
				at = item.aliasAt
			}
		}
	}
	if err := s.declareAgain(at, name); err != nil {
		return err
	}
	return errorAt(at, "42N07", []any{name}, fmt.Sprintf("Variable `%s` already declared in outer scope", name))
}

func listOfColumns(names []string, quote string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = quote + name + quote
	}
	if last := len(quoted) - 1; last > 0 {
		return strings.Join(quoted[:last], ", ") + " and " + quoted[last]
	}
	return strings.Join(quoted, "")
}
