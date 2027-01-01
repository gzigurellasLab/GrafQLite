package cypher

import (
	"fmt"
	"strings"
)

func (p ProcParam) acceptedType() string {
	return strings.TrimSuffix(strings.ToUpper(p.Type), "?")
}

// checkProcedureArguments checks the number and the static types of the
// arguments of a procedure call.
func checkProcedureArguments(s *semScope, call CallClause) error {
	procedure, ok := lookupProcedureForVersion(call.Proc, s.cypherVersion)
	if !ok || !call.ArgsProvided {
		return nil
	}
	required := 0
	for _, argument := range procedure.Args {
		if !argument.Optional {
			required++
		}
	}
	if total := len(procedure.Args); len(call.Args) < required || len(call.Args) > total {
		return wrongProcedureArguments(procedure, call, required)
	}
	for i, argument := range call.Args {
		accepted := procedure.Args[i].acceptedType()
		if displayStaticType(accepted) == "" || accepted == "INTEGER" && inferStaticCypherType(s, argument) == "FLOAT" && canBeInteger(s, argument) {
			continue
		}
		types := []string{accepted}
		if accepted == "MAP" {
			types = append(types, "NODE", "RELATIONSHIP")
		}
		if err := checkStaticType(s, argument, types...); err != nil {
			return err
		}
	}
	return nil
}

// canBeInteger reports whether a FLOAT expression can stand for an INTEGER
// argument, which then loses its decimal places. Cypher 5 rejects only numbers
// and arithmetic in the call itself.
func canBeInteger(s *semScope, expression Expr) bool {
	if strings.HasPrefix(s.cypherVersion, "25") {
		return false
	}
	switch expression.(type) {
	case LitExpr, UnExpr, BinExpr:
		return false
	}
	return true
}

// procedureArguments returns the values that a call passes to its procedure. A
// call without parentheses takes them from the parameters of the query.
func procedureArguments(input row, ctx *EvalCtx, call CallClause, params Params) ([]any, error) {
	procedure, _ := lookupProcedureForVersion(call.Proc, ctx.cypherVersion)
	if !call.ArgsProvided {
		values := make([]any, len(procedure.Args))
		for i, argument := range procedure.Args {
			value, supplied := params[argument.Name]
			switch {
			case supplied && !procedureArgumentAccepts(argument, value):
				return nil, coercionError(argument, value)
			case supplied:
				value = coerceArgument(argument, value)
			case !supplied && !argument.Optional:
				return nil, NewMissingParameterError(params, argument.Name)
			case !supplied:
				value = argument.Default
			}
			values[i] = value
		}
		return values, nil
	}
	values := make([]any, len(call.Args))
	for i, expression := range call.Args {
		value, err := evalStored(input, ctx, expression)
		if err != nil {
			return nil, err
		}
		if argument := procedure.Args[i]; !procedureArgumentAccepts(argument, value) {
			if parameter, ok := expression.(ParamExpr); ok {
				return nil, syntaxError(fmt.Errorf("cypher: Type mismatch for parameter '%s': expected %s but was %s", parameter.Name, staticTypeNames(argument.acceptedType()), parameterTypeName(value)))
			}
			return nil, coercionError(argument, value)
		}
		values[i] = coerceArgument(procedure.Args[i], value)
	}
	return values, nil
}

func coercionError(argument ProcParam, value any) error {
	return cannotCoerce(value, staticTypeNames(argument.acceptedType()))
}

func cannotCoerce(value any, want string) error {
	text := ValueText(value)
	return describeError(typeError("Can't coerce `%s` to %s", text, want), "22G03", "22N37", text, want)
}

// coerceArgument returns the integer part of a FLOAT for an INTEGER argument, and other
// values as they are.
func coerceArgument(argument ProcParam, value any) any {
	if number, ok := wholeNumber(value); ok && argument.acceptedType() == "INTEGER" {
		return number
	}
	return value
}

func procedureArgumentAccepts(argument ProcParam, value any) bool {
	if value == nil {
		return true
	}
	ok := true
	switch argument.acceptedType() {
	case "INTEGER", "FLOAT", "NUMBER":
		switch value.(type) {
		case int64, float64:
		default:
			ok = false
		}
	case "STRING":
		_, ok = value.(string)
	case "BOOLEAN":
		_, ok = value.(bool)
	}
	return ok
}
