package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
)

func execCall(g *graph.Graph, p Params, rows []row, c CallClause) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	nParams, _ := procParamCount(c.Proc)
	minParams, _ := procMinParamCount(c.Proc)
	argNames := procArgNames(c.Proc)
	argTypes := procArgTypes(c.Proc)

	var args []any
	if c.ArgsProvided || len(c.Args) > 0 {
		if len(c.Args) < minParams || len(c.Args) > nParams {
			if minParams == nParams {
				return nil, fmt.Errorf("cypher: procedure %q expects %d argument(s), got %d", c.Proc, nParams, len(c.Args))
			}
			return nil, fmt.Errorf("cypher: procedure %q expects between %d and %d argument(s), got %d", c.Proc, minParams, nParams, len(c.Args))
		}
		for i, a := range c.Args {
			v, err := evalExpr(rows[0], ctx, a)
			if err != nil {
				return nil, err
			}
			if i < len(argTypes) && !procArgTypeMatch(argTypes[i], v) {
				return nil, fmt.Errorf("cypher: argument %d of procedure %q has invalid type", i+1, c.Proc)
			}
			args = append(args, v)
		}
	} else if nParams > 0 && len(argNames) == nParams {
		for _, nm := range argNames {
			if _, ok := p[nm]; !ok {
				return nil, fmt.Errorf("cypher: parameter %q is missing for procedure %q", nm, c.Proc)
			}
		}
		args = procImplicitArgs(c.Proc, p)
	}

	procRows, err := procInvoke(g, c.Proc, args, p)
	if err != nil {
		return nil, err
	}

	if len(c.Yields) > 0 {
		target := map[string]string{}
		included := map[string]bool{}
		for _, y := range c.Yields {
			nm := y.Col
			if y.Alias != "" {
				nm = y.Alias
			}
			target[y.Col] = nm
			included[y.Col] = true
		}
		var filtered []row
		for _, pr := range procRows {
			nr := row{}
			for col, v := range pr {
				if !included[col] {
					continue
				}
				nr[target[col]] = v
			}
			filtered = append(filtered, nr)
		}
		procRows = filtered
	}

	// An in-query call to a procedure that produces no output yields one empty row so downstream clauses are not filtered out.
	if c.InQuery {
		outs, _ := procOutputs(c.Proc)
		if len(outs) == 0 && len(procRows) == 0 {
			procRows = []row{{}}
		}
	} // Cross procedure output with the current rows.
	empty := len(rows) == 1 && len(rows[0]) == 0
	if empty {
		return procRows, nil
	}
	var out []row
	for _, r := range rows {
		for _, pr := range procRows {
			nr := cloneRow(r)
			for k, v := range pr {
				nr[k] = v
			}
			out = append(out, nr)
		}
	}
	return out, nil
}

// execSubquery runs the inline pipeline once per outer row. The outer row is
// copied into the subquery scope, allowing WITH to correlate values; returned
// columns replace the scope for following clauses.
func execSubquery(g *graph.Graph, p Params, rows []row, c SubqueryClause) ([]row, error) {
	var out []row
	for _, outer := range rows {
		_, result, err := runClauses(g, c.Clauses, p, []row{cloneRow(outer)})
		if err != nil {
			return nil, err
		}
		if result == nil {
			out = append(out, cloneRow(outer))
			continue
		}
		values := result.RawRows
		if len(values) == 0 {
			values = result.Rows
		}
		for _, projected := range values {
			next := row{}
			for i, name := range result.Columns {
				if i < len(projected) {
					next[name] = projected[i]
				}
			}
			out = append(out, next)
		}
	}
	return out, nil
}

func execUnwind(ctx *EvalCtx, rows []row, c UnwindClause) ([]row, error) {
	var out []row
	for _, r := range rows {
		v, err := evalExpr(r, ctx, c.Expr)
		if err != nil {
			return nil, err
		}
		if v == nil {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("cypher: UNWIND requires a list, got %s", describe(v))
		}
		for _, item := range list {
			sub := cloneRow(r)
			sub[c.As] = item
			out = append(out, sub)
		}
	}
	return out, nil
}

func execForeach(ctx *EvalCtx, g *graph.Graph, rows []row, c ForeachClause) error {
	for _, r := range rows {
		v, err := evalExpr(r, ctx, c.List)
		if err != nil {
			return err
		}
		if v == nil {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return fmt.Errorf("cypher: FOREACH requires a list, got %s", describe(v))
		}
		for _, item := range list {
			sub := cloneRow(r)
			sub[c.Var] = item
			if _, err := execClausesFrom(g, c.Updates, ctx.params, []row{sub}); err != nil {
				return err
			}
		}
	}
	return nil
}
