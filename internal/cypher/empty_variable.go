package cypher

import "strings"

// emptyVariable stands for the variable “ in a parsed query, where an empty
// name means that there is no variable.
const emptyVariable = "\x00"

// variableName returns the name of the variable that a token writes.
func variableName(t token) string {
	if t.kind == tIdent && t.text == "" {
		return emptyVariable
	}
	return t.text
}

// writtenName returns a name, or a text with names, as the query writes it.
func writtenName(text string) string {
	return strings.ReplaceAll(text, emptyVariable, "")
}
