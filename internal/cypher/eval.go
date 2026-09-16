package cypher

import (
	"errors"
	"fmt"
	"time"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// row is one set of variable bindings, mapping variable names to values.
type row map[string]any

// Params are query parameters referenced by $name.
type Params map[string]any

// Cancellation is an optional cooperative query-cancellation hook. Protocol
// adapters can provide it through the reserved __gql.cancel parameter without
// exposing transport concerns to the evaluator.
type Cancellation interface {
	IsCancelled() bool
}

var ErrQueryTerminated = errors.New("cypher: query terminated")

// EvalCtx carries state needed to evaluate expressions: the graph (for
// pattern comprehension) and query parameters.
type EvalCtx struct {
	g      *graph.Graph
	params Params
	now    time.Time
	// matchErr carries an expression error out of the boolean matcher helpers,
	// whose public shape is intentionally a predicate.  Cypher must surface
	// errors from dynamic tokens (for example a null label), not silently turn
	// them into an empty match.
	matchErr error
	// aggResolver, when set, resolves aggregate function calls (used to
	// evaluate expressions containing aggregates during group-by projection).
	aggResolver func(call CallExpr) (any, error)
	// boundCols holds the column names of the current pipeline stage's binding, so a
	// RETURN/WITH * can still declare its output columns when there are zero rows.
	boundCols []string
	// callDepth tracks evalCall nesting depth; argScratch[d] is a reusable argument buffer at that depth, avoiding a fresh slice
	// allocation on every function-call evaluation (a hot path). Buffers are indexed by depth so nested calls never alias one another.
	callDepth  int
	argScratch [][]any
}

func (c *EvalCtx) recordMatchError(err error) {
	if c.matchErr == nil {
		c.matchErr = err
	}
}

func NewEvalCtx(g *graph.Graph, p Params) *EvalCtx { return &EvalCtx{g: g, params: p, now: time.Now()} }

func (c *EvalCtx) checkCancelled() error {
	if token, ok := c.params["__gql.cancel"].(Cancellation); ok && token.IsCancelled() {
		return ErrQueryTerminated
	}
	return nil
}

// argBuf returns a reusable argument scratch slice at the given call depth, growing it only when needed. Callers fill every element
// before use; stale tail elements beyond len are invisible to consumers of the returned slice.
func (c *EvalCtx) argBuf(depth int, n int) []any {
	for len(c.argScratch) <= depth {
		c.argScratch = append(c.argScratch, nil)
	}
	b := c.argScratch[depth]
	if cap(b) < n {
		b = make([]any, n)
		c.argScratch[depth] = b
	}
	return b[:n]
}

// evalExpr evaluates e against bindings r and query params p.
func evalExpr(r row, c *EvalCtx, e Expr) (any, error) {
	switch v := e.(type) {
	case LitExpr:
		return v.Val, nil
	case ParamExpr:
		val, ok := c.params[v.Name]
		if !ok {
			return nil, fmt.Errorf("cypher: missing parameter $%s", v.Name)
		}
		return val, nil
	case StarExpr:
		return nil, fmt.Errorf("cypher: '*' is only valid in RETURN * or count(*)")
	case VarExpr:
		val, ok := r[v.Name]
		if !ok {
			return nil, fmt.Errorf("cypher: variable %q is not defined", v.Name)
		}
		return val, nil
	case PropExpr:
		tv, err := evalExpr(r, c, v.Target)
		if err != nil {
			return nil, err
		}
		if isDeletedEntity(tv) {
			return nil, fmt.Errorf("cypher: cannot access property of a deleted entity")
		}
		return propValue(tv, v.Key)
	case IndexExpr:
		tv, err := evalExpr(r, c, v.Target)
		if err != nil {
			return nil, err
		}
		iv, err := evalExpr(r, c, v.Index)
		if err != nil {
			return nil, err
		}
		return indexValue(tv, iv)
	case SliceExpr:
		return evalSlice(r, c, v)
	case ListExpr:
		out := make([]any, len(v.Elems))
		for i := range v.Elems {
			val, err := evalExpr(r, c, v.Elems[i])
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		return out, nil
	case MapExpr:
		out := make(map[string]any, len(v.Keys))
		for i := range v.Keys {
			val, err := evalExpr(r, c, v.Vals[i])
			if err != nil {
				return nil, err
			}
			out[v.Keys[i]] = val
		}
		return out, nil
	case MapProjectionExpr:
		source, err := evalExpr(r, c, v.Source)
		if err != nil {
			return nil, err
		}
		if source == nil {
			return nil, nil
		}
		out := make(map[string]any)
		if v.Entries != nil {
			for _, entry := range v.Entries {
				if entry.All {
					props, err := fnProperties([]any{source})
					if err != nil {
						return nil, err
					}
					for key, value := range props.(map[string]any) {
						out[key] = value
					}
					continue
				}
				if entry.Shorthand {
					value, err := propValue(source, entry.Key)
					if err != nil {
						return nil, err
					}
					out[entry.Key] = value
					continue
				}
				value, err := evalExpr(r, c, entry.Expr)
				if err != nil {
					return nil, err
				}
				out[entry.Key] = value
			}
		}
		return out, nil
	case ListCompExpr:
		return evalListComp(r, c, v)
	case PatternCompExpr:
		return evalPatternComp(r, c, v)
	case CaseExpr:
		return evalCase(r, c, v)
	case BinExpr:
		return evalBin(r, c, v)
	case UnExpr:
		return evalUnary(r, c, v)
	case CallExpr:
		return evalCall(r, c, v)
	case PredCallExpr:
		return evalPredCall(r, c, v)
	case ExistsExpr:
		return evalExists(r, c, v)
	case ReduceExpr:
		return evalReduce(r, c, v)
	case SubqueryExpr:
		return evalSubquery(r, c, v)
	case PatternExpr:
		frames, err := matchPattern(c.g, c, []row{r}, v.Pattern)
		if err != nil {
			return nil, err
		}
		return len(frames) > 0, nil
	case HasLabelExpr:
		switch x := r[v.Var].(type) {
		case nil:
			// A label check on null is null (e.g. an unmatched OPTIONAL MATCH).
			return nil, nil
		case *graph.Node:
			for _, want := range v.Labels {
				found := false
				for _, have := range x.Labels {
					if have == want {
						found = true
						break
					}
				}
				if !found {
					return false, nil
				}
			}
			return true, nil
		case *graph.Relationship:
			// A relationship label check matches its single type against every label.
			for _, want := range v.Labels {
				if x.Type != want {
					return false, nil
				}
			}
			return true, nil
		default:
			return nil, fmt.Errorf("cypher: label check requires a node or relationship, got %s", describe(r[v.Var]))
		}
	}
	return nil, fmt.Errorf("cypher: unknown expression type %T", e)
}

func evalUnary(r row, c *EvalCtx, v UnExpr) (any, error) {
	x, err := evalExpr(r, c, v.X)
	if err != nil {
		return nil, err
	}
	switch v.Op {
	case "NOT":
		if x == nil {
			return nil, nil
		}
		b, ok := x.(bool)
		if !ok {
			return nil, fmt.Errorf("cypher: NOT requires a boolean, got %s", describe(x))
		}
		return !b, nil
	case "-":
		if x == nil {
			return nil, nil
		}
		switch n := x.(type) {
		case int64:
			return -n, nil
		case float64:
			return -n, nil
		}
		return nil, fmt.Errorf("cypher: unary '-' requires a number, got %s", describe(x))
	}
	return nil, fmt.Errorf("cypher: unknown unary op %q", v.Op)
}

func evalExists(r row, c *EvalCtx, v ExistsExpr) (any, error) {
	// EXISTS(expr): for property access, true when the property exists
	// (even if null-valued); otherwise true when the value is non-null.
	if pe, ok := v.Arg.(PropExpr); ok {
		tv, err := evalExpr(r, c, pe.Target)
		if err != nil {
			return nil, err
		}
		_, present := propLookup(tv, pe.Key)
		return present, nil
	}
	val, err := evalExpr(r, c, v.Arg)
	if err != nil {
		return nil, err
	}
	return val != nil, nil
}

func evalSubquery(r row, c *EvalCtx, sq SubqueryExpr) (any, error) {
	rows, final, err := runClauses(c.g, sq.Clauses, c.params, []row{cloneRow(r)})
	if err != nil {
		return nil, err
	}
	n := len(rows)
	if final != nil {
		n = final.RowCount()
	}
	if sq.Kind == "count" {
		return int64(n), nil
	}
	return n > 0, nil
}

func evalReduce(r row, c *EvalCtx, re ReduceExpr) (any, error) {
	list, err := evalExpr(r, c, re.List)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	lv, ok := list.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: reduce() list operand is not a list: %s", describe(list))
	}
	acc, err := evalExpr(r, c, re.Init)
	if err != nil {
		return nil, err
	}
	for _, item := range lv {
		sub := cloneRow(r)
		sub[re.AccVar] = acc
		sub[re.ListVar] = item
		acc, err = evalExpr(sub, c, re.Body)
		if err != nil {
			return nil, err
		}
	}
	return acc, nil
}

func evalCase(r row, ctx *EvalCtx, c CaseExpr) (any, error) {
	var operand any
	if c.Operand != nil {
		var err error
		operand, err = evalExpr(r, ctx, c.Operand)
		if err != nil {
			return nil, err
		}
	}
	for _, w := range c.Whens {
		when, err := evalExpr(r, ctx, w.When)
		if err != nil {
			return nil, err
		}
		if c.Operand != nil {
			// simple CASE: equality with the operand.
			if valuesEqual(operand, when) {
				return evalExpr(r, ctx, w.Then)
			}
		} else {
			// Searched CASE: WHEN must be a boolean.
			if when == nil {
				continue
			}
			b, ok := when.(bool)
			if !ok {
				return nil, fmt.Errorf("cypher: CASE WHEN requires a boolean, got %s", describe(when))
			}
			if b {
				return evalExpr(r, ctx, w.Then)
			}
		}
	}
	if c.Else != nil {
		return evalExpr(r, ctx, c.Else)
	}
	return nil, nil
}

func evalSlice(r row, c *EvalCtx, v SliceExpr) (any, error) {
	tv, err := evalExpr(r, c, v.Target)
	if err != nil {
		return nil, err
	}
	if tv == nil {
		return nil, nil
	}
	list, ok := tv.([]any)
	if !ok {
		return nil, fmt.Errorf("cypher: slice target is not a list: %s", describe(tv))
	}
	lo, hi := 0, len(list)
	if v.From != nil {
		fv, err := evalExpr(r, c, v.From)
		if err != nil {
			return nil, err
		}
		if fv == nil { // a null bound yields a null slice (Neo4j behavior)
			return nil, nil
		}
		fi, ok := fv.(int64)
		if !ok {
			return nil, fmt.Errorf("cypher: slice lower bound must be an integer")
		}
		lo = int(fi)
	}
	if v.To != nil {
		tvv, err := evalExpr(r, c, v.To)
		if err != nil {
			return nil, err
		}
		if tvv == nil { // a null bound yields a null slice (Neo4j behavior)
			return nil, nil
		}
		ti, ok := tvv.(int64)
		if !ok {
			return nil, fmt.Errorf("cypher: slice upper bound must be an integer")
		}
		hi = int(ti)
	}
	lo = clampIndex(lo, len(list))
	hi = clampIndex(hi, len(list))
	if lo > hi {
		lo = hi
	}
	return list[lo:hi], nil
}
