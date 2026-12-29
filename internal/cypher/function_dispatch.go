package cypher

import (
	"fmt"
	"strings"
)

// evalCall is the narrow dispatcher for scalar and context-dependent functions. The concrete implementations remain
// grouped by domain in functions.go; keeping dispatch separate makes call evaluation easy to inspect independently.
func evalCall(r row, c *EvalCtx, call CallExpr) (any, error) {
	name := call.Name
	if strings.EqualFold(name, "abac.native.user_tags") || strings.EqualFold(name, "abac.oidc.user_attribute") {
		return nil, fmt.Errorf("cypher: %s() is only available in authentication-rule conditions", name)
	}
	boostedUserFunction := userFunctionBoosted(c, name)
	_, userFunction := lookupUserFunction(name)
	_, userAggregate := lookupUserAggregateFunction(name)
	if userFunction || userAggregate {
		if c != nil {
			if authorize, ok := c.params[UserFunctionAuthorizerParam].(UserFunctionAuthorizer); ok {
				var err error
				boostedUserFunction, err = authorize(name)
				if err != nil {
					return nil, err
				}
				if boosts, ok := c.params[UserFunctionBoostsParam].(map[string]bool); ok {
					boosts[strings.ToLower(name)] = boostedUserFunction
				}
			}
		}
	}
	if isCypher25OnlyFunction(name) && !isCypher25Language(c) {
		return nil, fmt.Errorf("cypher: %s is only available in Cypher 25", name+"()")
	}
	if strings.EqualFold(name, "replace") && len(call.Args) == 4 && !isCypher25Language(c) {
		return nil, fmt.Errorf("cypher: replace() with a limit is only available in Cypher 25")
	}
	if isAggregateFunction(name) {
		if c.aggResolver != nil {
			return c.aggResolver(call)
		}
		return nil, fmt.Errorf("cypher: aggregate function %s() is only valid in RETURN/WITH", name)
	}
	if call.Star || call.Distinct {
		return nil, fmt.Errorf("cypher: %s() does not accept * or DISTINCT", name)
	}
	if name == "exists" {
		if len(call.Args) != 1 {
			return nil, fmt.Errorf("cypher: exists() takes exactly one argument")
		}
		if _, ok := call.Args[0].(PatternExpr); !ok {
			return nil, fmt.Errorf("cypher: Argument to exists(...) is not a pattern")
		}
		return evalExpr(r, c, call.Args[0])
	}

	depth := c.callDepth
	c.callDepth++
	args := c.argBuf(depth, len(call.Args))
	defer func() { c.callDepth = depth }()
	for i := range call.Args {
		v, err := evalExpr(r, c, call.Args[i])
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	switch name {
	case "file", "linenumber":
		if len(args) != 0 {
			return nil, fmt.Errorf("cypher: %s() takes no arguments", name)
		}
		key := loadCSVFileRowKey
		if name == "linenumber" {
			key = loadCSVLineRowKey
		}
		value, ok := r[key]
		if !ok {
			return nil, nil
		}
		return value, nil
	}
	if function, ok := lookupUserFunction(name); ok {
		if len(args) < function.minArgs || function.maxArgs >= 0 && len(args) > function.maxArgs {
			if function.minArgs == function.maxArgs {
				return nil, fmt.Errorf("cypher: function %q expects %d argument(s), got %d", name, function.minArgs, len(args))
			}
			return nil, fmt.Errorf("cypher: function %q expects between %d and %d argument(s), got %d", name, function.minArgs, function.maxArgs, len(args))
		}
		arguments := append([]any(nil), args...)
		if function.callWithContext != nil {
			boosted := userFunctionBoosted(c, name)
			for index, argument := range arguments {
				arguments[index] = wrapContextualUserFunctionValue(argument)
			}
			return function.callWithContext(UserFunctionContext{eval: c, boosted: boosted}, arguments)
		}
		boosted := boostedUserFunction
		for index, argument := range arguments {
			sanitized, sanitizeErr := sanitizeLegacyUserFunctionValue(c, argument, boosted)
			if sanitizeErr != nil {
				return nil, sanitizeErr
			}
			arguments[index] = sanitized
		}
		return function.call(arguments)
	}
	if (name == "keys" || name == "properties") && len(args) == 1 {
		if _, ok := graphEntityProperties(args[0]); ok {
			props, err := visibleEntityProperties(c, args[0])
			if err != nil {
				return nil, err
			}
			args[0] = props
		}
	}
	switch name {
	case "timestamp":
		return c.now.UnixMilli(), nil
	case "valuetype":
		if len(args) != 1 {
			return nil, fmt.Errorf("cypher: valueType() takes one argument")
		}
		if isCypher25Language(c) {
			return valueTypeNameCypher25(args[0]), nil
		}
		return valueTypeName(args[0]), nil
	case "btrim", "ltrim", "rtrim", "trim":
		return fnCypherTrim(name, args)
	case "tostring":
		if len(args) == 1 && cypher25CompositeStringification(c) {
			if _, isList := args[0].([]any); isList && labelPredicateValueType(args[0]) != "List<Any>" {
				return nil, toStringListTypeMismatch(strings.ToUpper(labelPredicateValueType(args[0])))
			}
		}
		if len(args) == 1 && !cypher25CompositeStringification(c) && isCompositeStringValue(args[0]) {
			return nil, fmt.Errorf("cypher: toString() cannot convert %s to STRING", describe(args[0]))
		}
		return fnToString(args)
	case "tostringornull":
		if len(args) == 1 && !cypher25CompositeStringification(c) && isCompositeStringValue(args[0]) {
			return nil, nil
		}
		return fnToStringOrNull(args)
	case "tostringlist":
		return fnToStringList(args, cypher25CompositeStringification(c))
	case "__stringinterpolate":
		if len(args) != 1 {
			return nil, fmt.Errorf("cypher: string interpolation expects one expression")
		}
		if args[0] == nil {
			return nil, nil
		}
		if isCompositeStringValue(args[0]) {
			return nil, fmt.Errorf("cypher: string interpolation cannot convert %s to STRING", describe(args[0]))
		}
		return neo4jStringify(args[0]), nil
	case "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate":
		return fnTruncate(args, name)
	case "all", "any", "none", "single":
		return nil, fmt.Errorf("cypher: %s() requires the IN ... WHERE form", name)
	}
	if f, ok := ctxFns[name]; ok {
		if isTemporalClockFunction(name) {
			return fnTemporalClock(c, name, args)
		}
		return f(c, args)
	}
	if f, ok := scalarFns[name]; ok {
		return f(args)
	}
	return nil, fmt.Errorf("cypher: unknown function %q()", name)
}

func isCypher25OnlyFunction(name string) bool {
	switch name {
	case "cardinality", "db.namefromelementid", "coll.distinct", "coll.flatten", "coll.indexof", "coll.insert",
		"coll.max", "coll.min", "coll.remove", "coll.sort", "ceiling", "collect_list",
		"cosh", "coth", "format", "ln", "path_length", "percentile_cont", "percentile_disc", "sinh", "stdev_samp", "stdev_pop", "tanh",
		"string.indexof", "string.join", "string.regexreplace", "local_datetime",
		"vector", "vector_dimension_count", "vector_norm", "vector_distance", "__stringinterpolate",
		"abac.native.user_tags", "abac.oidc.user_attribute":
		return true
	default:
		return isUUIDFunction(name)
	}
}
