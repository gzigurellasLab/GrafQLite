package cypher

import (
	"fmt"
	"maps"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func execConditional(g *graph.Graph, ctx *EvalCtx, params Params, rows []row, conditional ConditionalClause) ([]row, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	var output []row
	for _, input := range rows {
		var selected *Query
		for _, branch := range conditional.Branches {
			value, err := evalExpr(input, ctx, branch.Condition)
			if err != nil {
				return nil, err
			}
			if value == nil {
				continue
			}
			matches, err := boolVal(value)
			if err != nil {
				return nil, fmt.Errorf("cypher: WHEN predicate: %w", err)
			}
			if matches {
				selected = branch.Query
				break
			}
		}
		if selected == nil {
			selected = conditional.Else
		}
		if selected == nil {
			continue
		}
		var branchRows []row
		var final *Result
		var err error
		if selected.Union == nil && selected.UnionLeft == nil {
			branchRows, final, err = runClauses(g, planSubquery(g, selected.Clauses, params, input), params, []row{cloneRow(input)})
		} else {
			final, err = execOnFrom(g, selected, params, []row{cloneRow(input)})
		}
		if err != nil {
			return nil, err
		}
		if final != nil {
			for _, valuesRow := range final.WireRows() {
				out := make(row, len(final.Columns))
				for index, column := range final.Columns {
					if index < len(valuesRow) {
						out[column] = valuesRow[index]
					}
				}
				output = append(output, out)
			}
		} else {
			output = append(output, branchRows...)
		}
	}
	return output, nil
}

// runClauses is the execution orchestrator. Clause-specific work remains in the existing exec* functions; this function
// only chooses the stage, updates the binding schema, and records tracing information.
func runClauses(g *graph.Graph, clauses []Clause, p Params, startRows []row) ([]row, *Result, error) {
	profileEnabled, _ := p[profileMeasurementsParam].(bool)
	if profileEnabled {
		profileParams := make(Params, len(p)+1)
		for key, value := range p {
			profileParams[key] = value
		}
		profileParams[profileSortTimeParam] = &atomic.Int64{}
		p = profileParams
	}
	needed, _ := p[enoughRowsParam].(int)
	boundColumns, _ := p[boundColumnsParam].(*[]string)
	if needed != 0 || boundColumns != nil {
		// They are for these clauses and not for the subqueries inside of them.
		p = maps.Clone(p)
		delete(p, enoughRowsParam)
		delete(p, boundColumnsParam)
	}
	ctx := NewEvalCtx(g, p)
	rows := startRows
	var final *Result
	var operatorMeasurements []OperatorMeasurement
	relationshipProducedVariables := make(map[string]bool)
	qStart := time.Now()
	var qErr error
	previousWithLimit := false
	previousClauseWasWith := false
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

	done := 0
	if !profileEnabled && !vsOK {
		found, count, columns, err := firstRows(g, ctx, clauses, startRows, needed, p)
		if err != nil {
			qErr = err
			return nil, nil, err
		}
		if count != 0 {
			rows, done, ctx.boundCols = found, count, columns
		}
	}

	for clauseIndex, clause := range clauses {
		if clauseIndex < done {
			continue
		}
		finishQuery := false
		if match, ok := clause.(MatchClause); ok && !match.Optional && clauseIndex+1 < len(clauses) {
			if where, isWhere := clauses[clauseIndex+1].(WhereClause); isWhere {
				match.QuantifiedPruneWhere = where.Expr
				match.IndexPredicates = extractIndexEqualityPredicates(match.Patterns, where.Expr)
				match.RangeIndexPredicates = extractIndexRangePredicates(match.Patterns, where.Expr)
				match.SpatialIndexPredicates = extractSpatialIndexPredicates(match.Patterns, where.Expr)
				clause = match
			}
		}
		if match, ok := clause.(MatchClause); ok && !match.Optional && match.Search == nil && match.Where != nil {
			match.IndexPredicates = extractIndexEqualityPredicates(match.Patterns, match.Where)
			match.RangeIndexPredicates = extractIndexRangePredicates(match.Patterns, match.Where)
			match.SpatialIndexPredicates = extractSpatialIndexPredicates(match.Patterns, match.Where)
			clause = match
		}
		if err := ctx.checkCancelled(); err != nil {
			qErr = err
			return nil, nil, err
		}
		var err error
		clauseStart := time.Now()
		rowsIn, kind := len(rows), clauseKind(clause)
		inputVariables := make(map[string]bool)
		if rowsIn > 0 {
			for name := range rows[0] {
				inputVariables[name] = true
			}
		}
		dbHitsBefore := int64(0)
		sortTimeBefore := int64(0)
		var filterInputRows *atomic.Int64
		var filterDBHits *atomic.Int64
		var filterTime *atomic.Int64
		var inlineFilters *inlineFilterProfile
		var matchPatternHits []MatchPatternHits
		if ctx.dbHits != nil {
			dbHitsBefore = ctx.dbHits.Load()
		}
		if ctx.sortTimeMicros != nil {
			sortTimeBefore = ctx.sortTimeMicros.Load()
		}
		var projectionStats ProjectionProfileStats
		var subqueryMeasurements []OperatorMeasurement
		if profileEnabled {
			ctx.projectionStats = &projectionStats
		} else {
			ctx.projectionStats = nil
		}
		switch c := clause.(type) {
		case MatchClause:
			ctx.boundedTargetLabelScanAfterLimit = previousWithLimit
			previousWithLimit = false
			matchParams := p
			if profileEnabled || ctx.boundedTargetLabelScanAfterLimit {
				matchParams = make(Params, len(p)+4)
				for key, value := range p {
					matchParams[key] = value
				}
			}
			if profileEnabled {
				boundInputs := make(map[string]bool)
				for _, pattern := range c.Patterns {
					if len(pattern.Elements) == 0 {
						continue
					}
					if start, ok := pattern.Elements[0].(NodeElem); ok && relationshipProducedVariables[start.Var] {
						boundInputs[start.Var] = true
					}
				}
				if len(matchParams) == len(p) {
					matchParams = make(Params, len(p)+1)
					for key, value := range p {
						matchParams[key] = value
					}
				}
				matchParams[profileBoundRelationshipInputsParam] = boundInputs
				// Keep runtime PROFILE access-path selection aligned with the
				// clause boundary that produced a dependent MATCH plan.
				matchParams[profileDependentMatchAfterWithParam] = previousClauseWasWith
			}
			if profileEnabled {
				matchParams[profileMatchPatternHitsParam] = &matchPatternHits
				inlineFilters = &inlineFilterProfile{}
				matchParams[profileInlineFiltersParam] = inlineFilters
				if c.Where != nil && !c.Optional {
					filterInputRows = &atomic.Int64{}
					filterDBHits = &atomic.Int64{}
					filterTime = &atomic.Int64{}
					matchParams[profileFilterInputRowsParam] = filterInputRows
					matchParams[profileFilterDBHitsParam] = filterDBHits
					matchParams[profileFilterTimeParam] = filterTime
				}
			}
			if ctx.boundedTargetLabelScanAfterLimit {
				matchParams[boundedTargetLabelScanAfterLimitParam] = true
			}
			rows, err, vsUsed = executeMatchStage(g, rows, c, matchParams, vsPlan, vsOK, vsUsed, vsFiltered)
			if err == nil {
				ctx.boundCols = matchBoundVars(ctx.boundCols, c.Patterns)
				for _, pattern := range c.Patterns {
					for elementIndex := 1; elementIndex+1 < len(pattern.Elements); elementIndex += 2 {
						node, ok := pattern.Elements[elementIndex+1].(NodeElem)
						if ok && node.Var != "" && !inputVariables[node.Var] {
							relationshipProducedVariables[node.Var] = true
						}
					}
				}
				if c.Search != nil && c.Search.ScoreAlias != "" {
					ctx.boundCols = append(ctx.boundCols, c.Search.ScoreAlias)
				}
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
		case storedCount:
			rows = c.execute(g, ctx, rows)
			ctx.boundCols = append(ctx.boundCols, c.as)
		case UnwindClause:
			rows, err = execUnwind(ctx, rows, c)
			if err == nil && c.As != "" {
				ctx.boundCols = append(ctx.boundCols, c.As)
			}
		case ForClause:
			rows, err = execUnwind(ctx, rows, UnwindClause{Expr: c.List, As: c.Var})
			if err == nil {
				ctx.boundCols = append(ctx.boundCols, c.Var)
			}
		case LoadCSVClause:
			rows, err = execLoadCSV(ctx, rows, c)
			if err == nil {
				ctx.boundCols = append(ctx.boundCols, c.As)
			}
		case LetClause:
			rows, err = execLet(ctx, rows, c)
			if err == nil {
				for _, item := range c.Items {
					ctx.boundCols = append(ctx.boundCols, item.Alias)
				}
			}
		case FilterClause:
			rows, err = execWhere(ctx, rows, c.Expr)
		case UseClause, NextClause:
			// USE is a validated routing marker at this layer; its database was
			// selected by DB/Manager before execution. NEXT separates query parts;
			// the preceding RETURN has already installed its output table in rows.
		case FinishClause:
			rows = nil
			final = &Result{}
			// FINISH is terminal even for callers that construct an AST directly
			// instead of going through the parser's query-part validation.
			finishQuery = true
		case ForeachClause:
			err = execForeach(ctx, g, rows, c)
		case CallClause:
			rows, err = execCall(g, p, rows, c)
		case SubqueryClause:
			subqueryParams := p
			var subqueryCollector *subqueryProfileCollector
			if profileEnabled {
				subqueryCollector = &subqueryProfileCollector{}
				subqueryParams = make(Params, len(p)+1)
				for key, value := range p {
					subqueryParams[key] = value
				}
				subqueryParams[profileSubqueryCollectorParam] = subqueryCollector
			}
			rows, err = execSubquery(g, subqueryParams, rows, c)
			if subqueryCollector != nil {
				subqueryMeasurements = subqueryCollector.snapshot()
			}
		case ConditionalClause:
			rows, err = execConditional(g, ctx, p, rows, c)
			if err == nil {
				ctx.boundCols = conditionalQueryOutputNames(c.Branches[0].Query)
			}
		case ReturnClause:
			if clauseIndex+1 < len(clauses) {
				if _, continues := clauses[clauseIndex+1].(NextClause); continues {
					rows, err = projectRowsForNext(ctx, rows, c.Projection)
					if err == nil {
						ctx.boundCols = projectionOutCols(c.Projection, ctx.boundCols)
						relationshipProducedVariables = projectRelationshipProducedVariables(c.Projection, relationshipProducedVariables)
					}
				} else {
					final, err = project(ctx, rows, c.Projection)
					rows = nil
				}
			} else {
				final, err = project(ctx, rows, c.Projection)
				rows = nil
			}
		case WithClause:
			previousWithLimit = c.Limit != nil
			inputRows := rows
			rows, err = projectRows(ctx, inputRows, c.Projection)
			if err == nil {
				relationshipProducedVariables = projectRelationshipProducedVariables(c.Projection, relationshipProducedVariables)
				if imported, ok := p[subqueryImportedVariablesParam].([]string); ok && len(imported) > 0 && len(inputRows) > 0 {
					for _, output := range rows {
						for _, name := range imported {
							if value, exists := inputRows[0][name]; exists {
								output[name] = value
							}
						}
					}
				}
				ctx.boundCols = projectionOutCols(c.Projection, ctx.boundCols)
				if imported, ok := p[subqueryImportedVariablesParam].([]string); ok {
					for _, name := range imported {
						found := false
						for _, bound := range ctx.boundCols {
							if bound == name {
								found = true
								break
							}
						}
						if !found {
							ctx.boundCols = append(ctx.boundCols, name)
						}
					}
				}
			}
		}
		_, previousClauseWasWith = clause.(WithClause)
		if err != nil {
			qErr = err
			return nil, nil, err
		}
		if final == nil && ctx.profiledPropertyReads != nil {
			activatePerRowPropertyProfileAfterMatchFanout(ctx, clause, rowsIn, len(rows))
			ctx.retainProfiledPropertyReads(rows)
		}
		ctx.projectionStats = nil
		elapsed := time.Since(clauseStart)
		rowsOut := len(rows)
		if final != nil {
			rowsOut = len(final.Rows)
		}
		if profileEnabled {
			dbHits := int64(0)
			sortTime := int64(0)
			if ctx.dbHits != nil {
				dbHits = ctx.dbHits.Load() - dbHitsBefore
			}
			if ctx.sortTimeMicros != nil {
				sortTime = ctx.sortTimeMicros.Load() - sortTimeBefore
			}
			measurement := OperatorMeasurement{
				Rows: int64(rowsOut), TimeMicros: elapsed.Microseconds(), DBHits: dbHits,
				ProjectionPropertyDBHits: projectionStats.ProjectionPropertyDBHits,
				SortPropertyDBHits:       projectionStats.SortPropertyDBHits,
				MatchPatternHits:         append([]MatchPatternHits(nil), matchPatternHits...),
				InlineFilters:            inlineFilters.snapshot(),
				SortTimeMicros:           sortTime, ProjectionRows: projectionStats.ProjectionRows,
				OrderedTopRows: projectionStats.OrderedTopRows,
				SkipRows:       projectionStats.SkipRows, LimitRows: projectionStats.LimitRows,
				FilterRows: projectionStats.FilterRows, FilterInputRows: projectionStats.FilterInputRows,
				FilterDBHits: projectionStats.FilterDBHits, FilterTimeMicros: projectionStats.FilterTimeMicros,
				HasFilter:            projectionStats.HasFilter,
				SubqueryMeasurements: subqueryMeasurements,
			}
			if match, ok := clause.(MatchClause); ok && match.OrderedOutputLimit > 0 {
				measurement.OrderedOutputLimit = int64(match.OrderedOutputLimit)
				measurement.OrderedOutputLimitReadAhead = int64(match.OrderedOutputLimitReadAhead)
			}
			if projection, ok := planProjection(clause); ok {
				measurement.HasPagination = projection.Skip != nil || projection.Limit != nil
			}
			if match, ok := clause.(MatchClause); ok && match.Where != nil && !match.Optional {
				measurement.FilterRows = int64(len(rows))
				if filterInputRows != nil {
					measurement.FilterInputRows = filterInputRows.Load()
				}
				if filterDBHits != nil {
					measurement.FilterDBHits = filterDBHits.Load()
				}
				if filterTime != nil {
					measurement.FilterTimeMicros = filterTime.Load()
				}
				measurement.HasFilter = true
			}
			operatorMeasurements = append(operatorMeasurements, measurement)
		}
		logClause(kind, rowsIn, rowsOut, elapsed)
		if finishQuery {
			break
		}
	}

	if final == nil && len(clauses) > 0 {
		if conditional, ok := clauses[len(clauses)-1].(ConditionalClause); ok && len(conditional.Branches) > 0 {
			columns := conditionalQueryOutputNames(conditional.Branches[0].Query)
			if len(columns) != 0 {
				items := make([]ReturnItem, len(columns))
				for index, column := range columns {
					items[index] = ReturnItem{Expr: VarExpr{Name: column}, Alias: column}
				}
				final, qErr = project(ctx, rows, Projection{Items: items})
				if qErr != nil {
					return nil, nil, qErr
				}
			}
		}
	}
	if final != nil {
		final.OperatorMeasurements = operatorMeasurements
	}
	if collector, ok := p[profileSubqueryCollectorParam].(*subqueryProfileCollector); ok {
		collector.add(operatorMeasurements)
	}
	if boundColumns != nil {
		*boundColumns = ctx.boundCols
	}
	return rows, final, nil
}

func projectRelationshipProducedVariables(projection Projection, produced map[string]bool) map[string]bool {
	projected := make(map[string]bool)
	if projection.Star {
		for variable := range produced {
			projected[variable] = true
		}
	}
	for _, item := range projection.Items {
		variable, ok := item.Expr.(VarExpr)
		if !ok || !produced[variable.Name] {
			continue
		}
		alias := item.Alias
		if alias == "" {
			alias = variable.Name
		}
		projected[alias] = true
	}
	return projected
}

func activatePerRowPropertyProfileAfterMatchFanout(ctx *EvalCtx, clause Clause, rowsBefore, rowsAfter int) bool {
	if ctx == nil || ctx.profiledPropertyReads == nil || ctx.profiledPropertyReads.perRow {
		return false
	}
	match, ok := clause.(MatchClause)
	if !ok || rowsAfter <= rowsBefore || (!match.Optional && !matchHasRepeatedSelfLoopVariable(match)) {
		return false
	}
	// A match fan-out duplicates values from the input rows. Neo4j's projection
	// reads scalar properties per resulting row instead of reusing one cached
	// input-row property read across every duplicate.
	ctx.profiledPropertyReadsPerRow = true
	ctx.resetProfiledPropertyReads()
	return true
}

func matchHasRepeatedSelfLoopVariable(match MatchClause) bool {
	for _, pattern := range match.Patterns {
		if patternHasRepeatedSelfLoopVariable(pattern) {
			return true
		}
	}
	return false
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
