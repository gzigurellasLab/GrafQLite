package cypher

import (
	"github.com/gzigurella/GrafQLite/internal/graph"
)

func optionalMatchRows(g *graph.Graph, ctx *EvalCtx, rows []row, pat Pattern, where Expr) ([]row, error) {
	var out []row
	for _, r := range rows {
		frames, err := matchPattern(g, ctx, []row{cloneRow(r)}, pat)
		if err != nil {
			return nil, err
		}
		if pat.PathVar != "" {
			for i := range frames {
				frames[i].r[pat.PathVar] = PathValue(append([]any(nil), frames[i].path...))
			}
		}
		if where != nil {
			var kept []matchFrame
			for i := range frames {
				v, err := evalExpr(frames[i].r, ctx, where)
				if err != nil {
					return nil, err
				}
				b, err := boolVal(v)
				if err != nil {
					return nil, err
				}
				if b {
					kept = append(kept, frames[i])
				}
			}
			frames = kept
		}
		if len(frames) > 0 {
			for i := range frames {
				out = append(out, frames[i].r)
			}
			continue
		}
		sub := cloneRow(r)
		for _, e := range pat.Elements {
			if ne, ok := e.(NodeElem); ok && ne.Var != "" {
				// Keep already-bound variables; only null the new ones.
				if _, bound := sub[ne.Var]; !bound {
					sub[ne.Var] = nil
				}
			}
			if re, ok := e.(RelElem); ok && re.Var != "" {
				if _, bound := sub[re.Var]; !bound {
					sub[re.Var] = nil
				}
			}
		}
		if pat.PathVar != "" {
			if _, bound := sub[pat.PathVar]; !bound {
				sub[pat.PathVar] = nil
			}
		}
		out = append(out, sub)
	}
	return out, nil
}

// execMatch binds pattern variables to graph elements.
func execMatch(g *graph.Graph, rows []row, c MatchClause, p Params) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	for _, pat := range c.Patterns {
		if !c.Optional {
			frames, matchErr := matchPattern(g, ctx, rows, pat)
			if matchErr != nil {
				return nil, matchErr
			}
			if pat.PathVar != "" {
				for i := range frames {
					frames[i].r[pat.PathVar] = PathValue(append([]any(nil), frames[i].path...))
				}
			}
			rows = make([]row, len(frames))
			for i := range frames {
				rows[i] = frames[i].r
			}
		} else {
			var err error
			rows, err = optionalMatchRows(g, ctx, rows, pat, c.Where)
			if err != nil {
				return nil, err
			}
		}
	}
	if c.Where != nil && !c.Optional {
		var err error
		rows, err = execWhere(ctx, rows, c.Where)
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func execWhere(ctx *EvalCtx, rows []row, expr Expr) ([]row, error) {
	var out []row
	for _, r := range rows {
		v, err := evalExpr(r, ctx, expr)
		if err != nil {
			return nil, err
		}
		b, err := boolVal(v)
		if err != nil {
			return nil, err
		}
		if b {
			out = append(out, r)
		}
	}
	return out, nil
}

// execCreate creates elements for each row, binding new variables.
