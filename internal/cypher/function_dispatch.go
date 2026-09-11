package cypher

import "fmt"

// evalCall is the narrow dispatcher for scalar and context-dependent functions. The concrete implementations remain
// grouped by domain in functions.go; keeping dispatch separate makes call evaluation easy to inspect independently.
func evalCall(r row, c *EvalCtx, call CallExpr) (any, error) {
	name := call.Name
	if aggFunctions[name] {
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
		return evalExists(r, c, ExistsExpr{Arg: call.Args[0]})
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
	case "timestamp":
		return c.now.UnixMilli(), nil
	case "date.truncate", "datetime.truncate", "localdatetime.truncate", "localtime.truncate", "time.truncate":
		return fnTruncate(args, name)
	case "all", "any", "none", "single":
		return nil, fmt.Errorf("cypher: %s() requires the IN ... WHERE form", name)
	}
	if f, ok := ctxFns[name]; ok {
		return f(c, args)
	}
	if f, ok := scalarFns[name]; ok {
		return f(args)
	}
	return nil, fmt.Errorf("cypher: unknown function %q()", name)
}
