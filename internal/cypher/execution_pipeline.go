package cypher

import (
	"time"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// runClauses is the execution orchestrator. Clause-specific work remains in the existing exec* functions; this function
// only chooses the stage, updates the binding schema, and records tracing information.
func runClauses(g *graph.Graph, clauses []Clause, p Params, startRows []row) ([]row, *Result, error) {
	ctx := NewEvalCtx(g, p)
	rows := startRows
	var final *Result
	qStart := time.Now()
	var qErr error
	defer func() {
		nrows := 0
		if final != nil {
			nrows = len(final.Rows)
		} else if rows != nil {
			nrows = len(rows)
		}
		logQuery(time.Since(qStart), nrows, qErr)
	}()

	vsPlan, vsOK := detectVectorSeek(clauses)
	vsUsed := false
	vsFiltered := false
	if vsOK {
		for _, clause := range clauses {
			if where, ok := clause.(WhereClause); ok && where.Expr != nil {
				vsFiltered = true
				break
			}
		}
	}

	for _, clause := range clauses {
		if err := ctx.checkCancelled(); err != nil {
			qErr = err
			return nil, nil, err
		}
		var err error
		clauseStart := time.Now()
		rowsIn, kind := len(rows), clauseKind(clause)
		switch c := clause.(type) {
		case MatchClause:
			rows, err, vsUsed = executeMatchStage(g, rows, c, p, vsPlan, vsOK, vsUsed, vsFiltered)
			if err == nil {
				ctx.boundCols = matchBoundVars(ctx.boundCols, c.Patterns)
			}
		case WhereClause:
			rows, err = execWhere(ctx, rows, c.Expr)
		case CreateClause:
			rows, err = execCreate(g, rows, c, p)
			if err == nil {
				ctx.boundCols = matchBoundVars(ctx.boundCols, c.Patterns)
			}
		case MergeClause:
			rows, err = execMerge(g, rows, c, p)
		case SetClause:
			err = execSet(ctx, g, rows, c)
		case RemoveClause:
			err = execRemove(ctx, g, rows, c)
		case DeleteClause:
			err = execDelete(ctx, g, rows, c)
		case UnwindClause:
			rows, err = execUnwind(ctx, rows, c)
			if err == nil && c.As != "" {
				ctx.boundCols = append(ctx.boundCols, c.As)
			}
		case ForeachClause:
			err = execForeach(ctx, g, rows, c)
		case CallClause:
			rows, err = execCall(g, p, rows, c)
		case SubqueryClause:
			rows, err = execSubquery(g, p, rows, c)
		case ReturnClause:
			final, err = project(ctx, rows, c.Projection)
			rows = nil
		case WithClause:
			rows, err = projectRows(ctx, rows, c.Projection)
			if err == nil {
				ctx.boundCols = projectionOutCols(c.Projection, ctx.boundCols)
			}
		}
		if err != nil {
			qErr = err
			return nil, nil, err
		}
		logClause(kind, rowsIn, len(rows), time.Since(clauseStart))
	}
	return rows, final, nil
}

func executeMatchStage(g *graph.Graph, rows []row, clause MatchClause, p Params, plan vectorSeekPlan, planOK, used, filtered bool) ([]row, error, bool) {
	if planOK && !used && len(clause.Patterns) == 1 && patternAnchoredAt(clause.Patterns[0], plan.NodeVar) {
		used = true
		if clause.Where == nil && !filtered {
			matched, err := vectorSeekCandidates(g, p, plan)
			return matched, err, used
		}
	}
	matched, err := execMatch(g, rows, clause, p)
	return matched, err, used
}
