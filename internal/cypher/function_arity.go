package cypher

import (
	"math"
	"slices"
	"strings"
	"sync"
)

// functionArity is the number of arguments that a built-in function takes.
type functionArity struct {
	name     string // as SHOW FUNCTIONS spells it
	min, max int
	// For the errors: the signatures of all forms, the types of the arguments,
	// and the description.
	signatures  []string
	types       []string
	description string
}

var functionArities struct {
	once              sync.Once
	cypher5, cypher25 map[string]functionArity
}

// checkArgumentCount reports a call of a built-in function with too few or too
// many arguments. SHOW FUNCTIONS has the signatures.
func checkArgumentCount(s *semScope, call CallExpr) error {
	arity, ok := arityOf(call.Name, s.isCypher25())
	switch {
	case !ok || call.Star:
		return nil
	case len(call.Args) < arity.min, len(call.Args) > arity.max:
		return arity.wrongArgumentCount(call)
	case isGraphReference(call):
		return &placedError{place: place{offset: -1}, about: call, code: "42N75", args: []any{arity.name}, message: "`" + arity.name + "` is only allowed at the first position of a USE clause."}
	default:
		return nil
	}
}

// arityOf finds a built-in function by its name in small letters.
func arityOf(name string, cypher25 bool) (functionArity, bool) {
	functionArities.once.Do(func() {
		functionArities.cypher5 = aritiesOf(RegisteredFunctionsForCypherVersion("5"))
		functionArities.cypher25 = aritiesOf(RegisteredFunctionsForCypherVersion("25"))
	})
	arities := functionArities.cypher5
	if cypher25 {
		arities = functionArities.cypher25
	}
	arity, ok := arities[name]
	return arity, ok
}

func aritiesOf(functions []FunctionInfo) map[string]functionArity {
	arities := make(map[string]functionArity)
	for _, function := range functions {
		if !function.IsBuiltIn {
			continue
		}
		key := strings.ToLower(function.Name)
		arity := functionArity{name: function.Name, max: catalogArgumentCount(function.Signature), signatures: []string{function.Signature}, description: function.Description}
		for _, argument := range function.ArgumentDescription {
			description, _ := argument.(map[string]any)
			typ, _ := description["type"].(string)
			arity.types = append(arity.types, typ)
		}
		arity.min = arity.max - strings.Count(function.Signature, " = ") // arguments with a default
		switch key {
		case "coalesce", "trim": // the parser checks trim(BOTH 'x' FROM input)
			arity.max = math.MaxInt
		}
		if strings.Contains(function.Signature, " ...") {
			arity.max = math.MaxInt
		}
		if other, exists := arities[key]; exists {
			arity.signatures = append(slices.Clone(other.signatures), arity.signatures...)
			arity.min = min(arity.min, other.min)
			arity.max = max(arity.max, other.max)
		}
		arities[key] = arity
	}
	return arities
}
