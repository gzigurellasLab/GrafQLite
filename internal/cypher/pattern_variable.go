package cypher

import (
	"fmt"
	"slices"
)

// variablePlace says which use of a variable an error is about.
type variablePlace int

const (
	lastUse           variablePlace = iota // the use that makes the query wrong
	useBefore                              // the one before it: p in p = (p)
	useInGroup                             // the start of the quantified pattern, if it is in one
	relationshipStart                      // the start of the relationship that has it
)

// wrongVariable is the error about a variable that a pattern declares, though
// the query already has it.
func wrongVariable(name string, use variablePlace) error {
	err := alreadyDeclared(0, name).(*placedError)
	err.variable, err.use = name, use
	return err
}

// wrongPathVariable is the error about a path that has the name of an existing
// variable.
func (s *semScope) wrongPathVariable(name string) error {
	if err, ok := s.declareAgain(0, name).(*placedError); ok {
		err.variable = name
		return err
	}
	return wrongVariable(name, lastUse)
}

// alreadyBound is the error about a node of CREATE or MERGE that has an
// existing variable and is more than a reference.
func alreadyBound(node NodeElem, single bool, clause *creation) error {
	if single {
		return wrongVariable(node.Var, lastUse)
	}
	return &placedError{
		place: place{offset: -1}, variable: node.Var, code: "42N78", args: []any{node.Var, clause.clause},
		message: fmt.Sprintf("Can't create node `%s` with labels or properties here. The variable is already declared in this context", node.Var),
	}
}

// newInPatternExpression is the error about a variable that only a pattern used
// as a condition has.
func newInPatternExpression(name string) error {
	return &placedError{message: fmt.Sprintf("PatternExpressions are not allowed to introduce new variables: '%s'.", name), code: "42N29", args: []any{name}, name: name}
}

// constrained reports whether a node has labels or properties.
func (e NodeElem) constrained() bool {
	return len(e.Labels) != 0 || len(e.DynamicLabels) != 0 || e.LabelExpr != nil || e.Props != nil || e.PropsMap != nil
}

// checkPatternVariable rejects a variable that a pattern uses for an entity
// when its value cannot be one.
func (s *semScope) checkPatternVariable(name, expected string, variable semVar) error {
	typ := variableType(variable)
	if variable.kind == "list" && typ == "" {
		typ = "LIST<ANY>"
	}
	if acceptsStaticType(expected, typ) {
		return nil
	}
	actual := s.actualType(typ, false)
	if typ == "LIST<ANY>" || isListType(typ) && hasStaticTypeUnion(listElementType(typ)) {
		typ, actual = "LIST<ANY>", "List<T>"
	}
	message := fmt.Sprintf("Type mismatch: %s defined with conflicting type %s (expected %s)", name, actual, titleCypherType(expected))
	err := s.wrongType(nil, name, message, []string{expected}, typ).(*placedError)
	err.variable = name
	if hasStaticTypeUnion(typ) {
		err.args[0] = "ANY"
	}
	return err
}

// locateVariable finds which use of the variable the error is about. The syntax
// tree has no positions. So this checks the query again with another name in all
// uses after the first, after the second and so on: the error is about the last
// use that it needs.
func (e *placedError) locateVariable(src string, check func([]token) error) {
	tokens, err := lex(src)
	if err != nil {
		return
	}
	var uses []int
	for i, t := range tokens {
		if (t.kind == tIdent || t.kind == tKeyword) && variableName(t) == e.variable {
			uses = append(uses, i)
		}
	}
	if len(uses) > maxLocatedNames {
		return
	}
	for i := range uses {
		renamed := slices.Clone(tokens)
		for _, use := range uses[i+1:] {
			renamed[use].text = "\x00" + e.variable
		}
		found, ok := check(renamed).(*placedError)
		if !ok || found.code != e.code || found.variable != e.variable {
			continue
		}
		if e.use == useBefore && i > 0 {
			i--
		}
		at := uses[i]
		if e.use == relationshipStart {
			at -= 2 // -[r
		}
		if e.use == useInGroup {
			if element := opening(tokens, at); element > 0 {
				if group := opening(tokens, element); group >= 0 {
					at = group
				}
			}
		}
		e.text, e.offset = src, tokens[at].start
		return
	}
}

// opening returns the token that opens the parentheses or brackets around the
// token, or -1.
func opening(tokens []token, at int) int {
	depth := 0
	for at--; at >= 0; at-- {
		switch tokens[at].kind {
		case tRParen, tRBracket, tRBrace:
			depth++
		case tLParen, tLBracket, tLBrace:
			if depth--; depth < 0 {
				return at
			}
		}
	}
	return -1
}
