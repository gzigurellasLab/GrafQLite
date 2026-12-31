package cypher

import (
	"fmt"
	"strings"
)

// wrongArgumentCount is the error about a call with too few or too many
// arguments.
func (a functionArity) wrongArgumentCount(call CallExpr) error {
	count, expected := len(call.Args), a.max
	message := fmt.Sprintf("Too many parameters for function '%s'", a.name)
	if count < a.min {
		expected = a.min
		message = fmt.Sprintf("Insufficient parameters for function '%s'", a.name)
	}
	signature := strings.Join(a.signatures, " or ")
	if isTemporalFunction(call.Name) {
		// Neo4j has these outside its language. It counts the arguments with a
		// default as given if others are missing.
		if count < a.min {
			count += a.max - a.min
		}
		expected = a.max
		signature = strings.ReplaceAll(signature, " = DEFAULT_TEMPORAL_ARGUMENT", "  =  'DEFAULT_TEMPORAL_ARGUMENT'")
		signature = strings.ReplaceAll(signature, " = null", "  =  NO_VALUE")
		message = fmt.Sprintf("Function call does not provide the required number of arguments: expected %d got %d.\n\n"+
			"Function %s has signature: %s\nmeaning that it expects %s\nDescription: %s",
			expected, count, a.name, signature, countedTypes(a.types, "argument of type ", "arguments of type "), a.description)
	}
	return &placedError{place: place{offset: -1}, about: call, message: message, code: "42I13", args: []any{expected, count, a.name, signature}}
}

func isTemporalFunction(name string) bool {
	first, _, _ := strings.Cut(strings.ToLower(name), ".")
	switch first {
	case "date", "time", "localtime", "datetime", "localdatetime", "duration":
		return true
	}
	return false
}

func countedTypes(types []string, one, many string) string {
	switch len(types) {
	case 0:
		return "no arguments"
	case 1:
		return "1 " + one + types[0]
	}
	return fmt.Sprintf("%d %s%s", len(types), many, strings.Join(types, ", "))
}

func wrongProcedureArguments(procedure *Procedure, call CallClause, required int) error {
	count, total := len(call.Args), len(procedure.Args)
	expected := total
	var message string
	switch {
	case count < required:
		expected = required
		message = fmt.Sprintf("Procedure call does not provide the required number of arguments: got %d expected at least %d (total: %d, %d of which have default values).",
			count, required, total, total-required)
	case total == 0:
		message = fmt.Sprintf("Procedure call provides too many arguments: got %d expected none.", count)
	default:
		message = fmt.Sprintf("Procedure call provides too many arguments: got %d expected no more than %d.", count, total)
	}
	var types []string
	for _, argument := range procedure.Args {
		if !argument.Optional {
			types = append(types, strings.TrimSuffix(argument.Type, "?"))
		}
	}
	needs := countedTypes(types, "argument of type ", "arguments of types ")
	if required > 0 {
		needs = "at least " + needs
	}
	signature := procedure.signature("  =  ", defaultInError, " :: ", "")
	message += fmt.Sprintf("\n\nProcedure %s has signature: %s\nmeaning that it expects %s\nDescription: %s", procedure.Name, signature, needs, procedure.Description)
	return errorAt(call.at, "42I13", []any{expected, count, procedure.Name, signature}, message)
}

func defaultInError(value any) string {
	switch value := value.(type) {
	case string:
		return "'" + value + "'"
	case map[string]any:
		if len(value) == 0 {
			return "Map{}"
		}
	}
	return procedureDefaultLiteral(value)
}
