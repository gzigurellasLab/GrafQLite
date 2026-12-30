package cypher

import (
	"fmt"
	"strings"
)

// variableType returns the static type of a variable, or "" when it is unknown.
func variableType(variable semVar) string {
	if variable.cypherType != "" {
		return variable.cypherType
	}
	return map[string]string{"node": "NODE", "rel": "RELATIONSHIP", "path": "PATH", "map": "MAP"}[variable.kind]
}

// iteratedType returns the type of the values that UNWIND and FOREACH read
// from an expression. A value that is not a list is read as its only element.
func iteratedType(scope *semScope, list Expr) string {
	typ := inferStaticCypherType(scope, list)
	switch {
	case typ == "NULL", hasStaticTypeUnion(typ):
		return ""
	case isListType(typ):
		return staticElementType(typ)
	}
	return typ
}

// mergeVariables returns a column that two parts of a UNION give.
func mergeVariables(left, right semVar) semVar {
	if left == right {
		return left
	}
	merged := semVar{kind: "value"}
	if l, r := variableType(left), variableType(right); l != "" && r != "" && l != "NULL" && r != "NULL" {
		merged.cypherType = mergeStaticCypherTypes(l, r)
	}
	return merged
}

// procedureOutputTypes returns the declared types of the columns of a
// procedure. Columns of a type that Cypher does not name are left out.
func procedureOutputTypes(name string) map[string]string {
	procedure, ok := lookupProcedure(name)
	if !ok {
		return nil
	}
	types := make(map[string]string, len(procedure.Outs))
	for _, output := range procedure.Outs {
		typ := strings.TrimSuffix(strings.ToUpper(output.Type), "?")
		if displayStaticType(typ) != "" {
			types[output.Name] = typ
		}
	}
	return types
}

// checkPatternVariable rejects a variable that a pattern uses for an entity
// when its value cannot be one.
func checkPatternVariable(name, expected string, variable semVar) error {
	typ := variableType(variable)
	if acceptsStaticType(expected, typ) {
		return nil
	}
	return syntaxError(fmt.Errorf("cypher: Type mismatch: %s defined with conflicting type %s (expected %s)", name, staticTypeNames(typ), staticTypeNames(expected)))
}
