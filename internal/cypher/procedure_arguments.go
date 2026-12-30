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
		if required == total {
			return fmt.Errorf("cypher: procedure %q expects %d argument(s), got %d", call.Proc, total, len(call.Args))
		}
		return fmt.Errorf("cypher: procedure %q expects between %d and %d argument(s), got %d", call.Proc, required, total, len(call.Args))
	}
	for i, argument := range call.Args {
		accepted := procedure.Args[i].acceptedType()
		if displayStaticType(accepted) == "" {
			continue
		}
		if err := checkStaticType(s, argument, accepted); err != nil {
			return err
		}
	}
	return nil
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
			case !supplied && !argument.Optional:
				return nil, fmt.Errorf("cypher: missing parameter $%s", argument.Name)
			case !supplied:
				value = argument.Default
			}
			values[i] = value
		}
		return values, nil
	}
	values := make([]any, len(call.Args))
	for i, expression := range call.Args {
		value, err := evalExpr(input, ctx, expression)
		if err != nil {
			return nil, err
		}
		if argument := procedure.Args[i]; !procedureArgumentAccepts(argument, value) {
			if parameter, ok := expression.(ParamExpr); ok {
				return nil, syntaxError(fmt.Errorf("cypher: Type mismatch for parameter '%s': expected %s but was %s", parameter.Name, staticTypeNames(argument.acceptedType()), labelPredicateValueType(value)))
			}
			return nil, coercionError(argument, value)
		}
		values[i] = value
	}
	return values, nil
}

func coercionError(argument ProcParam, value any) error {
	return typeError("cannot convert a value of type %s to %s, the type of the argument %s", labelPredicateValueType(value), staticTypeNames(argument.acceptedType()), argument.Name)
}

func procedureArgumentAccepts(argument ProcParam, value any) bool {
	if value == nil {
		return true
	}
	ok := true
	switch argument.acceptedType() {
	case "INTEGER", "FLOAT", "NUMBER":
		_, ok = asFloat(value)
	case "STRING":
		_, ok = value.(string)
	case "BOOLEAN":
		_, ok = value.(bool)
	}
	return ok
}
