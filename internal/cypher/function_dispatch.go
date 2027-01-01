package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// evalCall is the narrow dispatcher for scalar and context-dependent functions. The concrete implementations remain
// grouped by domain in functions.go; keeping dispatch separate makes call evaluation easy to inspect independently.
func evalCall(r row, c *EvalCtx, call CallExpr) (any, error) {
	name := call.Name
	if strings.EqualFold(name, "abac.native.user_tags") || strings.EqualFold(name, "abac.plugin.user_tags") || strings.EqualFold(name, "abac.oidc.user_attribute") {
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
		return nil, unknownFunction(name)
	}
	if isAggregateFunction(name) {
		if c.aggResolver != nil {
			return c.aggResolver(call)
		}
		return nil, fmt.Errorf("cypher: aggregate function %s() is only valid in RETURN/WITH", name)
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
		v, err := evalStored(r, c, call.Args[i])
		if err != nil {
			return nil, err
		}
		if v != nil && name == "coalesce" {
			return v, nil
		}
		if !strings.HasPrefix(name, "vector") && name != "nullif" && name != "valuetype" {
			v = graph.Expand(v)
		}
		args[i] = v
	}
	switch name {
	case "file", "linenumber":
		if len(args) != 0 {
			return nil, fmt.Errorf("cypher: %s() takes no arguments", name)
		}
		place, ok := r[csvPlaceKey].(csvPlace)
		switch {
		case !ok:
			return nil, nil
		case name == "file":
			return place.file.path, nil
		}
		return place.line, nil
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
		if relationship, ok := args[0].(*graph.Relationship); ok {
			if err := checkNotDeleted(relationship); err != nil {
				return nil, err
			}
		}
		if _, ok := graphEntityProperties(args[0]); ok {
			props, err := visibleEntityProperties(c, args[0])
			if err != nil {
				return nil, err
			}
			args[0] = props
		}
	}
	value, err := callBuiltIn(c, name, args)
	return value, explainWrongCall(err, c, name, args)
}

func callBuiltIn(c *EvalCtx, name string, args []any) (any, error) {
	switch name {
	case "timestamp":
		return c.now.UnixMilli(), nil
	case "tostring":
		if len(args) == 1 && !cypher25CompositeStringification(c) && isCompositeStringValue(args[0]) {
			return nil, typeError("toString() cannot convert %s to STRING", describe(args[0]))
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
			return nil, typeError("string interpolation cannot convert %s to STRING", describe(args[0]))
		}
		return neo4jStringify(args[0]), nil
	case "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate":
		return truncateTemporal(c, strings.TrimSuffix(name, ".truncate"), args)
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
	return nil, unknownFunction(name)
}

func isCypher25OnlyFunction(name string) bool {
	switch name {
	case "cardinality", "db.namefromelementid", "coll.distinct", "coll.flatten", "coll.indexof", "coll.insert",
		"coll.hasallof", "coll.hasanyof", "coll.hasnoneof", "coll.zip",
		"coll.max", "coll.min", "coll.remove", "coll.sort", "ceiling", "collect_list",
		"cosh", "coth", "format", "ln", "path_length", "percentile_cont", "percentile_disc", "sinh", "stdev_samp", "stdev_pop", "tanh",
		"string.indexof", "string.join", "string.regexreplace", "local_datetime", "local_time", "zoned_time", "zoned_datetime", "duration_between", "property_exists",
		"vector", "vector_dimension_count", "vector_norm", "vector_distance", "__stringinterpolate",
		"abac.native.user_tags", "abac.plugin.user_tags", "abac.oidc.user_attribute":
		return true
	default:
		return isUUIDFunction(name)
	}
}
