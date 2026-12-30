package cypher

import (
	"fmt"
	"math"
	"strings"
	"sync"
)

// functionArity is the number of arguments that a built-in function takes.
type functionArity struct {
	name     string // as SHOW FUNCTIONS spells it
	min, max int
}

var functionArities struct {
	once              sync.Once
	cypher5, cypher25 map[string]functionArity
}

// checkArgumentCount reports a call of a built-in function with too few or too
// many arguments. SHOW FUNCTIONS has the signatures.
func checkArgumentCount(s *semScope, call CallExpr) error {
	functionArities.once.Do(func() {
		functionArities.cypher5 = aritiesOf(RegisteredFunctionsForCypherVersion("5"))
		functionArities.cypher25 = aritiesOf(RegisteredFunctionsForCypherVersion("25"))
	})
	arities := functionArities.cypher5
	if s.isCypher25() {
		arities = functionArities.cypher25
	}
	arity, ok := arities[call.Name]
	switch {
	case !ok || call.Star:
		return nil
	case len(call.Args) < arity.min:
		return fmt.Errorf("cypher: Insufficient parameters for function '%s'", arity.name)
	case len(call.Args) > arity.max:
		return fmt.Errorf("cypher: Too many parameters for function '%s'", arity.name)
	default:
		return nil
	}
}

func aritiesOf(functions []FunctionInfo) map[string]functionArity {
	arities := make(map[string]functionArity)
	for _, function := range functions {
		if !function.IsBuiltIn {
			continue
		}
		key := strings.ToLower(function.Name)
		arity := functionArity{name: function.Name, max: catalogArgumentCount(function.Signature)}
		arity.min = arity.max - strings.Count(function.Signature, " = ") // arguments with a default
		switch key {
		case "coalesce", "trim": // the parser checks trim(BOTH 'x' FROM input)
			arity.max = math.MaxInt
		}
		if strings.Contains(function.Signature, " ...") {
			arity.max = math.MaxInt
		}
		if other, exists := arities[key]; exists {
			arity.min = min(arity.min, other.min)
			arity.max = max(arity.max, other.max)
		}
		arities[key] = arity
	}
	return arities
}
