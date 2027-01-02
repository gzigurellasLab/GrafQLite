package cypher

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
	neo4jdb "github.com/neo4j/neo4j-go-driver/v5/neo4j/db"
)

func execCall(g *graph.Graph, p Params, rows []row, c CallClause) ([]row, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	ctx := NewEvalCtx(g, p)
	var output, shown []row
	for _, input := range rows {
		ctx.startRow(input)
		args, err := procedureArguments(input, ctx, c, p)
		if err != nil {
			return nil, err
		}
		var procRows []row
		switch {
		case !c.IsShowCommand():
			procRows, err = procInvoke(g, c.Proc, args, p)
		case len(args) != 0 || shown == nil:
			shown, err = showRows(c, args, p, ctx.cypherVersion)
			procRows = shown
		default:
			procRows = shown // the same table for each row
		}
		if err != nil {
			return nil, err
		}
		if len(c.Yields) > 0 {
			projected := make([]row, len(procRows))
			for i, procRow := range procRows {
				projected[i] = row{}
				for _, yielded := range c.Yields {
					projected[i][cmp.Or(yielded.Alias, yielded.Col)] = procRow[yielded.Col]
				}
			}
			procRows = projected
		}
		if c.Optional && len(procRows) == 0 {
			// OPTIONAL CALL preserves this input row and null-extends the
			// procedure's declared output columns.
			names := make([]string, 0, len(c.Yields))
			for _, yielded := range c.Yields {
				if yielded.Alias != "" {
					names = append(names, yielded.Alias)
				} else {
					names = append(names, yielded.Col)
				}
			}
			if len(names) == 0 {
				names, _ = procOutputs(c.Proc)
			}
			nullRow := row{}
			for _, name := range names {
				nullRow[name] = nil
			}
			procRows = []row{nullRow}
		}
		if c.InQuery && len(procRows) == 0 {
			outs, _ := procOutputs(c.Proc)
			if len(outs) == 0 {
				procRows = []row{{}}
			}
		}
		for _, procRow := range procRows {
			combined := cloneRow(input)
			for name, value := range procRow {
				combined[name] = value
			}
			output = append(output, combined)
		}
	}
	return output, nil
}

// execSubquery runs the inline pipeline once per outer row. The outer row is
// copied into the subquery scope, allowing WITH to correlate values; returned
// columns replace the scope for following clauses.
func execSubquery(g *graph.Graph, p Params, rows []row, c SubqueryClause) ([]row, error) {
	if c.InTransactions {
		calls, err := newTransactionalSubquery(g, p, c)
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		rows, err = calls.run(rows)
		return calls.currentRows(rows), err
	}
	if len(c.Clauses) > 0 {
		if use, ok := c.Clauses[0].(UseClause); ok {
			return execUseSubquery(g, p, rows, c, use)
		}
	}
	if union, ok := subqueryUnion(c.Clauses); ok && union.wholeTable {
		return execUnionOfTable(g, p, rows, union)
	}
	var out []row
	for _, outer := range rows {
		scope := subqueryInput(c, outer)
		subqueryParams := paramsWithSubqueryImports(p, c.importedNames(outer))
		result, err := runSubqueryClauses(g, c.Clauses, subqueryParams, scope)
		if err != nil {
			return nil, err
		}
		out = append(out, subqueryRows(c, outer, result)...)
	}
	return out, nil
}

// subqueryInput returns the outer variables that a CALL subquery sees. Without
// a scope clause these are the ones that its first WITH imports.
func subqueryInput(c SubqueryClause, outer row) row {
	names := c.Scope
	if _, union := subqueryUnion(c.Clauses); union {
		return cloneRow(outer) // Each part takes what it imports.
	}
	if names == nil {
		if c.HasScopeClause { // CALL (*)
			return cloneRow(outer)
		}
		with, _ := firstWith(c.Clauses)
		if with.Star {
			return cloneRow(outer)
		}
		for _, item := range with.Items {
			names = append(names, exprVars(item.Expr)...)
		}
	}
	scope := row{}
	for _, name := range names {
		if value, ok := outer[name]; ok {
			scope[name] = value
		}
	}
	if c.importsVariables() {
		copyCSVPlace(scope, outer)
	}
	return scope
}

// useInput returns the variables that the target of USE can refer to. Without
// a scope clause it sees every outer variable.
func useInput(c SubqueryClause, outer, scope row) row {
	if c.Scope == nil && !c.HasScopeClause {
		return outer
	}
	return scope
}

// runSubqueryClauses returns a nil result for a unit subquery, which keeps each
// outer row. A subquery that ends in FINISH is one: it has no output table.
func runSubqueryClauses(g *graph.Graph, clauses []Clause, p Params, scope row) (result *Result, err error) {
	defer recoverPanic(&err) // may run in a goroutine of CALL { ... } IN CONCURRENT TRANSACTIONS
	if union, ok := subqueryUnion(clauses); ok {
		result, _, err := runSubqueryUnion(g, union, p, scope)
		return result, err
	}
	p = withParam(p, innerRowsParam, true)
	_, result, err = runClauses(g, planSubquery(g, clauses, p, scope), p, []row{scope})
	if err == nil && endsInFinish(clauses) {
		return nil, nil
	}
	return result, err
}

// runSubqueryUnion runs the parts of a UNION in a subquery. The result is nil
// if the parts return nothing. The count includes the rows of parts without
// RETURN, which COUNT and EXISTS use.
func runSubqueryUnion(g *graph.Graph, union UnionClause, p Params, outer row) (*Result, int, error) {
	var merged *Result
	count := 0
	for i, part := range union.Parts() {
		var result *Result
		var rows []row
		var err error
		if use, ok := part.Clauses[0].(UseClause); ok {
			result, err = runUseSubquery(g, p, part, use, outer)
		} else {
			input := subqueryInput(part, outer)
			params := paramsWithSubqueryImports(p, part.importedNames(outer))
			params[innerRowsParam] = true
			rows, result, err = runClauses(g, planSubquery(g, part.Clauses, p, input), params, []row{input})
			if endsInFinish(part.Clauses) {
				result = nil
			}
			if part.HasScopeClause && returnsStar(part.Clauses) {
				result = result.without(part.importedNames(outer))
			}
		}
		if err != nil {
			return nil, 0, err
		}
		if result == nil {
			count += len(rows)
			continue
		}
		if i == 0 {
			merged = result
			continue
		}
		if merged, err = mergeUnion(merged, result, union.Query.UnionAll); err != nil {
			return nil, 0, err
		}
	}
	if merged != nil {
		if !union.Query.UnionAll {
			var err error
			if merged, err = mergeUnion(merged, &Result{Columns: merged.Columns}, false); err != nil {
				return nil, 0, err
			}
		}
		count += merged.RowCount()
	}
	return merged, count, nil
}

// without returns the result without some columns. RETURN * in a subquery has the
// variables that it imports, which are no columns of the subquery.
func (r *Result) without(names []string) *Result {
	var kept []int
	for i, column := range r.Columns {
		if !slices.Contains(names, column) {
			kept = append(kept, i)
		}
	}
	if len(kept) == len(r.Columns) {
		return r
	}
	result := *r
	result.Columns = nil
	for _, i := range kept {
		result.Columns = append(result.Columns, r.Columns[i])
	}
	result.Rows, result.RawRows = reorderColumns(r.Rows, kept), reorderColumns(r.RawRows, kept)
	return &result
}

// execUnionOfTable gives all rows to each part of a UNION and returns the rows
// of the parts, with the variables that the subquery around it keeps.
func execUnionOfTable(g *graph.Graph, p Params, rows []row, union UnionClause) ([]row, error) {
	p = withParam(p, innerRowsParam, true)
	kept := row{}
	if imported, _ := p[subqueryImportedVariablesParam].([]string); len(rows) != 0 {
		for _, name := range imported {
			if value, ok := rows[0][name]; ok {
				kept[name] = value
			}
		}
	}
	var out []row
	var merged *Result
	for _, part := range union.Parts() {
		input := make([]row, len(rows))
		for i := range rows {
			input[i] = cloneRow(rows[i])
		}
		var partRows []row
		var result *Result
		var err error
		use, routed := part.Clauses[0].(UseClause)
		partParams := p
		if current, _ := p[ResolvedDatabaseParam].(string); routed && current != "" && validateLocalUseTarget(p, use, nil, current) == nil {
			if partParams, err = authorizeLocalUse(current, part, p); err != nil {
				return nil, err
			}
			part.Clauses, routed = part.Clauses[1:], false
		}
		if !routed {
			partRows, result, err = runClauses(g, planSubquery(g, part.Clauses, partParams, firstRow(rows)), partParams, input)
		} else if len(rows) == 1 {
			result, err = runUseSubquery(g, p, part, use, input[0])
		} else {
			err = fmt.Errorf("cypher: USE in a UNION after NEXT is not supported in a subquery with several rows")
		}
		if err != nil {
			return nil, err
		}
		if endsInFinish(part.Clauses) {
			continue
		}
		if result == nil {
			out = append(out, partRows...)
			continue
		}
		if returnsStar(part.Clauses) {
			result = result.without(slices.Collect(maps.Keys(kept)))
		}
		if merged == nil {
			merged = &Result{Columns: result.Columns}
		}
		if merged, err = mergeUnion(merged, result, union.Query.UnionAll); err != nil {
			return nil, err
		}
	}
	if merged != nil {
		out = append(out, subqueryRows(SubqueryClause{}, kept, merged)...)
	}
	return out, nil
}

func endsInFinish(clauses []Clause) bool {
	if len(clauses) == 0 {
		return false
	}
	_, finished := clauses[len(clauses)-1].(FinishClause)
	return finished
}

// execUseSubquery runs CALL { USE ... } once per outer row. The current
// database uses the working graph of the query, so the subquery sees the
// changes made so far and belongs to the same transaction.
func execUseSubquery(g *graph.Graph, p Params, rows []row, c SubqueryClause, use UseClause) ([]row, error) {
	var out []row
	for _, outer := range rows {
		result, err := runUseSubquery(g, p, c, use, outer)
		if err != nil {
			return nil, err
		}
		out = append(out, subqueryRows(c, outer, result)...)
	}
	return out, nil
}

// runUseSubquery runs CALL { USE ... } for one outer row. The result is nil for
// a unit subquery.
func runUseSubquery(g *graph.Graph, p Params, c SubqueryClause, use UseClause, outer row) (*Result, error) {
	current, _ := p[ResolvedDatabaseParam].(string)
	router, routed := p[SubqueryRouterParam].(SubqueryRouter)
	if current == "" && !routed {
		return nil, fmt.Errorf("cypher: USE in CALL subqueries requires database-manager routing")
	}
	scope := subqueryInput(c, outer)
	database, err := resolveUseExpressionForRow(use.Graph, p, useInput(c, outer, scope))
	if err != nil {
		return nil, err
	}
	subqueryParams := paramsWithSubqueryImports(p, c.importedNames(outer))
	var result *Result
	if isCurrentDatabase(p, database, current) {
		if subqueryParams, err = authorizeLocalUse(current, c, subqueryParams); err != nil {
			return nil, err
		}
		result, err = runSubqueryClauses(g, c.Clauses[1:], subqueryParams, scope)
	} else if routed {
		result, err = router(database, &Query{Clauses: c.Clauses[1:]}, c.Source, subqueryParams, map[string]any(scope))
		// A router reports a unit subquery as a result without columns.
		if result != nil && (len(result.Columns) == 0 || endsInFinish(c.Clauses)) {
			result = nil
		}
	} else {
		err = notInSubquery(database)
	}
	if err != nil {
		return nil, err
	}
	if collector, ok := p[QueryStatusCollectorParam].(*QueryStatusCollector); ok && result != nil {
		collector.Add(result.Statuses...)
	}
	return result, nil
}

// isCurrentDatabase reports whether a USE target is the database that the query runs on.
func isCurrentDatabase(p Params, target, current string) bool {
	if resolve, ok := p[LocalDatabaseNameParam].(LocalDatabaseName); ok {
		target = resolve(target)
	} else if IsDefaultDatabaseName(target) && IsDefaultDatabaseName(current) {
		return true
	}
	return current != "" && strings.EqualFold(target, current)
}

// authorizeLocalUse asks the same question as a router does for another
// database: a query is authorized without the contents of CALL { USE ... }.
func authorizeLocalUse(database string, c SubqueryClause, params Params) (Params, error) {
	authorize, ok := params[RoutedDatabaseAuthorizerParam].(RoutedDatabaseAuthorizer)
	if !ok {
		return params, nil
	}
	return authorize(database, &Query{Clauses: c.Clauses[1:]}, c.Source, params)
}

func validateLocalUseTarget(params Params, use UseClause, scope row, current string) error {
	database, err := resolveUseExpressionForRow(use.Graph, params, scope)
	if err != nil {
		return err
	}
	if !isCurrentDatabase(params, database, current) {
		return notInSubquery(database)
	}
	return nil
}

func refreshTransactionalScope(scope row, current *graph.Graph) row {
	refreshed := make(row, len(scope))
	for name, value := range scope {
		refreshed[name] = refreshTransactionalValue(value, current)
	}
	return refreshed
}

func refreshTransactionalValue(value any, current *graph.Graph) any {
	if !current.Owns(value) {
		return value
	}
	switch entity := value.(type) {
	case *graph.Node:
		if entity != nil {
			if latest := current.Node(entity.ID); latest != nil {
				return latest
			}
			return &graph.Node{ID: entity.ID, Source: entity.Source} // an earlier transaction has deleted it
		}
		return entity
	case *graph.Relationship:
		if entity != nil {
			if latest := current.Rel(entity.ID); latest != nil {
				return latest
			}
			return &graph.Relationship{ID: entity.ID, Start: entity.Start, End: entity.End, Type: entity.Type, Source: entity.Source}
		}
		return entity
	case PathValue:
		refreshed := make(PathValue, len(entity))
		for index, item := range entity {
			refreshed[index] = refreshTransactionalValue(item, current)
		}
		return refreshed
	case []any:
		refreshed := make([]any, len(entity))
		for index, item := range entity {
			refreshed[index] = refreshTransactionalValue(item, current)
		}
		return refreshed
	case map[string]any:
		refreshed := make(map[string]any, len(entity))
		for key, item := range entity {
			refreshed[key] = refreshTransactionalValue(item, current)
		}
		return refreshed
	default:
		return value
	}
}

type disjointResource struct {
	slot  string
	value any
}

// disjointBatchWaves groups batches so that no two batches scheduled in the
// same wave share a DISJOINT BY value. A later wave starts only after the
// previous wave completes, preserving the requested concurrency ceiling.
func disjointBatchWaves(g *graph.Graph, p Params, c SubqueryClause, batches []transactionBatch, concurrency int) ([][]int, error) {
	if len(batches) == 0 {
		return nil, nil
	}
	mode := c.DisjointMode
	if mode == "" {
		mode = defaultSubqueryBatchStrategy()
	}
	if mode == "NONE" {
		wave := make([]int, len(batches))
		for i := range batches {
			wave[i] = i
		}
		return [][]int{wave}, nil
	}
	if concurrency < 1 {
		concurrency = 1
	}
	resources := make([][]disjointResource, len(batches))
	ctx := NewEvalCtx(g, p)
	autoExpressions := autoDisjointExpressions(c.Clauses, p, autoDisjointImportedVariables(c, transactionBatchOuterIdentifiers(batches)))
	if mode == "AUTO" {
		validExpressions := make([]Expr, 0, len(autoExpressions))
		for _, expression := range autoExpressions {
			valid := true
			for _, batch := range batches {
				for _, scope := range batch.scopes {
					if _, err := evalExpr(scope, ctx, expression); err != nil {
						valid = false
						break
					}
				}
				if !valid {
					break
				}
			}
			if valid {
				validExpressions = append(validExpressions, expression)
			}
		}
		autoExpressions = validExpressions
	}
	for index, batch := range batches {
		for _, scope := range batch.scopes {
			if mode == "EXPRESSIONS" {
				for expressionIndex, expression := range c.DisjointBy {
					value, err := evalStored(scope, ctx, expression)
					if err != nil {
						return nil, err
					}
					resources[index] = append(resources[index], disjointResource{slot: fmt.Sprintf("expr:%d", expressionIndex), value: canonicalDisjointValue(value)})
				}
			} else {
				for expressionIndex, expression := range autoExpressions {
					value, err := evalStored(scope, ctx, expression)
					if err != nil {
						return nil, err // validated above; protects against unexpected mutation.
					}
					resources[index] = append(resources[index], disjointResource{slot: fmt.Sprintf("auto:%d", expressionIndex), value: canonicalDisjointValue(value)})
				}
			}
		}
	}

	pending := make([]int, len(batches))
	for i := range batches {
		pending[i] = i
	}
	var waves [][]int
	for len(pending) > 0 {
		wave := make([]int, 0, concurrency)
		var occupied []disjointResource
		remaining := make([]int, 0, len(pending))
		for _, index := range pending {
			if len(wave) < concurrency && !disjointResourcesOverlap(resources[index], occupied) {
				wave = append(wave, index)
				occupied = append(occupied, resources[index]...)
			} else {
				remaining = append(remaining, index)
			}
		}
		if len(wave) == 0 {
			return nil, fmt.Errorf("cypher: unable to schedule disjoint transaction batch")
		}
		waves = append(waves, wave)
		pending = remaining
	}
	return waves, nil
}

// autoDisjointExpressions infers lock-prone resources from constrained
// CREATE/MERGE patterns, uniquely matched entities later written, and imported
// entity endpoints that writes may mutate. Imported values unrelated to a
// write pattern are deliberately ignored.
func autoDisjointExpressions(clauses []Clause, params Params, imported ...map[string]bool) []Expr {
	value, _ := contextValue(params, "__gql.statsConstraints")
	rawConstraints, _ := value.([]any)
	importedVariables := map[string]bool(nil)
	if len(imported) > 0 {
		importedVariables = imported[0]
	}
	var expressions []Expr
	matchedWriteKeys := make(map[string][][]Expr)
	appendImportedWriteTarget := func(target Expr) {
		for {
			switch value := target.(type) {
			case VarExpr:
				if importedVariables[value.Name] {
					expressions = append(expressions, VarExpr{Name: value.Name})
				}
				for _, propertySet := range matchedWriteKeys[value.Name] {
					lockKey := ListExpr{Elems: propertySet}
					if isSafeAutoLockExpression(lockKey) {
						expressions = append(expressions, lockKey)
					}
				}
				return
			case PropExpr:
				target = value.Target
			default:
				return
			}
		}
	}
	var appendImportedDeleteTargets func(Expr)
	appendImportedDeleteTargets = func(target Expr) {
		switch value := target.(type) {
		case VarExpr:
			appendImportedWriteTarget(value)
		case ListExpr:
			for _, item := range value.Elems {
				appendImportedDeleteTargets(item)
			}
		}
	}
	var visitPattern func(Pattern)
	visitPattern = func(pattern Pattern) {
		if pattern.Quantified != nil {
			visitPattern(pattern.Quantified.Pattern)
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				// CREATE/MERGE of a relationship takes write locks on its
				// bound endpoint nodes. Scheduling by entity identity avoids
				// placing batches that contend on the same endpoint in one wave.
				if value.Var != "" && importedVariables[value.Var] {
					expressions = append(expressions, VarExpr{Name: value.Var})
				}
				properties := uniquePropertyExpressions(value.Props, "NODE", value.Labels, rawConstraints)
				for _, propertySet := range properties {
					lockKey := ListExpr{Elems: propertySet}
					if isSafeAutoLockExpression(lockKey) {
						expressions = append(expressions, lockKey)
					}
				}
			case RelElem:
				properties := uniquePropertyExpressions(value.Props, "RELATIONSHIP", value.Types, rawConstraints)
				for _, propertySet := range properties {
					lockKey := ListExpr{Elems: propertySet}
					if isSafeAutoLockExpression(lockKey) {
						expressions = append(expressions, lockKey)
					}
				}
			}
		}
	}
	var visitClauses func([]Clause)
	visitClauses = func(items []Clause) {
		for clauseIndex, clause := range items {
			switch value := clause.(type) {
			case MatchClause:
				where := value.Where
				if where == nil && clauseIndex+1 < len(items) {
					switch filter := items[clauseIndex+1].(type) {
					case WhereClause:
						where = filter.Expr
					case FilterClause:
						where = filter.Expr
					}
				}
				whereProperties := autoDisjointMatchEqualityProperties(value.Patterns, where)
				for _, pattern := range value.Patterns {
					for _, element := range pattern.Elements {
						switch entity := element.(type) {
						case NodeElem:
							properties := make(map[string]Expr, len(entity.Props)+len(whereProperties[entity.Var]))
							for name, expression := range entity.Props {
								properties[name] = expression
							}
							for name, expression := range whereProperties[entity.Var] {
								if _, alreadySet := properties[name]; !alreadySet {
									properties[name] = expression
								}
							}
							for _, propertySet := range uniquePropertyExpressions(properties, "NODE", entity.Labels, rawConstraints) {
								if isSafeAutoLockExpression(ListExpr{Elems: propertySet}) {
									matchedWriteKeys[entity.Var] = append(matchedWriteKeys[entity.Var], propertySet)
								}
							}
						case RelElem:
							properties := make(map[string]Expr, len(entity.Props)+len(whereProperties[entity.Var]))
							for name, expression := range entity.Props {
								properties[name] = expression
							}
							for name, expression := range whereProperties[entity.Var] {
								if _, alreadySet := properties[name]; !alreadySet {
									properties[name] = expression
								}
							}
							for _, propertySet := range uniquePropertyExpressions(properties, "RELATIONSHIP", entity.Types, rawConstraints) {
								if isSafeAutoLockExpression(ListExpr{Elems: propertySet}) {
									matchedWriteKeys[entity.Var] = append(matchedWriteKeys[entity.Var], propertySet)
								}
							}
						}
					}
				}
			case MergeClause:
				visitPattern(value.Pattern)
				for _, item := range value.OnMatch {
					appendImportedWriteTarget(item.Target)
				}
				for _, item := range value.OnCreate {
					appendImportedWriteTarget(item.Target)
				}
			case CreateClause:
				for _, pattern := range value.Patterns {
					visitPattern(pattern)
				}
			case SetClause:
				for _, item := range value.Items {
					appendImportedWriteTarget(item.Target)
				}
			case RemoveClause:
				for _, item := range value.Items {
					appendImportedWriteTarget(item.Target)
				}
			case DeleteClause:
				for _, item := range value.Items {
					appendImportedDeleteTargets(item)
				}
			case ForeachClause:
				visitClauses(value.Updates)
			case UnionClause:
				for _, part := range value.Parts() {
					visitClauses([]Clause{part})
				}
			case ConditionalClause:
				for _, branch := range value.Branches {
					if branch.Query != nil {
						visitClauses(branch.Query.Clauses)
					}
				}
				if value.Else != nil {
					visitClauses(value.Else.Clauses)
				}
			case SubqueryClause:
				if value.InTransactions {
					continue
				}
				outerIdentifiers := make([]string, 0, len(importedVariables))
				for name := range importedVariables {
					outerIdentifiers = append(outerIdentifiers, name)
				}
				nestedImports := autoDisjointImportedVariables(value, outerIdentifiers)
				for name := range nestedImports {
					if !importedVariables[name] {
						delete(nestedImports, name)
					}
				}
				previousImports := importedVariables
				previousMatchedWriteKeys := matchedWriteKeys
				importedVariables = nestedImports
				matchedWriteKeys = make(map[string][][]Expr)
				visitClauses(value.Clauses)
				importedVariables = previousImports
				matchedWriteKeys = previousMatchedWriteKeys
			}
		}
	}
	visitClauses(clauses)
	return expressions
}

// autoDisjointMatchEqualityProperties finds safe equality predicates on
// variables bound by the MATCH pattern. Unlike index candidate extraction,
// these expressions may reference the transactional input row (for example,
// p.email = item.email); the scheduler validates each expression against every
// batch scope before using it.
func autoDisjointMatchEqualityProperties(patterns []Pattern, predicate Expr) map[string]map[string]Expr {
	patternVariables := make(map[string]bool)
	var collect func(Pattern)
	collect = func(pattern Pattern) {
		if pattern.Prefix != nil {
			collect(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			collect(pattern.Quantified.Pattern)
			return
		}
		for _, element := range pattern.Elements {
			switch entity := element.(type) {
			case NodeElem:
				if entity.Var != "" {
					patternVariables[entity.Var] = true
				}
			case RelElem:
				if entity.Var != "" {
					patternVariables[entity.Var] = true
				}
			}
		}
	}
	for _, pattern := range patterns {
		collect(pattern)
	}
	properties := make(map[string]map[string]Expr)
	var visitEquality func(Expr)
	visitEquality = func(expression Expr) {
		binary, ok := expression.(BinExpr)
		if !ok {
			return
		}
		if strings.EqualFold(binary.Op, "AND") {
			visitEquality(binary.L)
			visitEquality(binary.R)
			return
		}
		if !strings.EqualFold(binary.Op, "=") {
			return
		}
		add := func(propertyExpr, value Expr) {
			property, ok := propertyExpr.(PropExpr)
			if !ok || !isSafeAutoLockExpression(value) {
				return
			}
			variable, ok := property.Target.(VarExpr)
			if !ok || !patternVariables[variable.Name] {
				return
			}
			if properties[variable.Name] == nil {
				properties[variable.Name] = make(map[string]Expr)
			}
			properties[variable.Name][property.Key] = value
		}
		add(binary.L, binary.R)
		add(binary.R, binary.L)
	}
	visitMatchPatternPredicates(patterns, predicate, visitEquality)
	return properties
}

// autoDisjointImportedVariables mirrors the subquery's actual import rules for
// explicit scopes, CALL (*), and legacy importing WITH clauses.
func autoDisjointImportedVariables(subquery SubqueryClause, outerIdentifiers []string) map[string]bool {
	imports := subqueryArgumentIdentifiers(subquery, outerIdentifiers)
	variables := make(map[string]bool, len(imports))
	for _, name := range imports {
		variables[name] = true
	}
	return variables
}

func transactionBatchOuterIdentifiers(batches []transactionBatch) []string {
	if len(batches) == 0 || len(batches[0].scopes) == 0 {
		return nil
	}
	identifiers := make([]string, 0, len(batches[0].scopes[0]))
	for name := range batches[0].scopes[0] {
		identifiers = append(identifiers, name)
	}
	sort.Strings(identifiers)
	return identifiers
}

func isSafeAutoLockExpression(expression Expr) bool {
	// Use the same purity rules as dynamic-token evaluation: safe built-ins may
	// transform a key, but user functions and volatile calls must never run
	// while deriving a scheduling hint.
	return dynamicTokenExpressionIsPure(expression)
}

func uniquePropertyExpressions(properties map[string]Expr, entityKind string, tokens []string, constraints []any) [][]Expr {
	if len(properties) == 0 || len(tokens) == 0 {
		return nil
	}
	var result [][]Expr
	for _, raw := range constraints {
		constraint, ok := raw.(map[string]any)
		if !ok || !autoDisjointUniqueConstraint(constraint, entityKind) {
			continue
		}
		constraintTokens := []string(nil)
		if entityKind == "NODE" {
			if token, ok := constraint["label"].(string); ok {
				constraintTokens = []string{token}
			}
		} else {
			constraintTokens = disjointStringValues(constraint["relationshipTypes"])
		}
		matchedToken := false
		for _, token := range tokens {
			for _, constrained := range constraintTokens {
				if token == constrained {
					matchedToken = true
					break
				}
			}
			if matchedToken {
				break
			}
		}
		if !matchedToken {
			continue
		}
		propertyNames := disjointStringValues(constraint["properties"])
		if len(propertyNames) == 0 {
			continue
		}
		propertySet := make([]Expr, 0, len(propertyNames))
		for _, name := range propertyNames {
			expression, exists := properties[name]
			if !exists {
				propertySet = nil
				break
			}
			propertySet = append(propertySet, expression)
		}
		if len(propertySet) != 0 {
			result = append(result, propertySet)
		}
	}
	return result
}

func autoDisjointUniqueConstraint(constraint map[string]any, entityKind string) bool {
	kind, _ := constraint["type"].(string)
	kind = strings.ToUpper(kind)
	if entityKind == "NODE" {
		return kind == "UNIQUENESS" || kind == "NODE_UNIQUENESS" || kind == "PROPERTY_UNIQUENESS" ||
			kind == "NODE_PROPERTY_UNIQUENESS" || kind == "NODE_KEY"
	}
	return kind == "RELATIONSHIP_UNIQUENESS" || kind == "RELATIONSHIP_PROPERTY_UNIQUENESS" || kind == "RELATIONSHIP_KEY"
}

func disjointStringValues(value any) []string {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if name, ok := value.(string); ok {
				result = append(result, name)
			}
		}
		return result
	case string:
		if values != "" {
			return []string{values}
		}
	}
	return nil
}

func canonicalDisjointValue(value any) any {
	switch entity := value.(type) {
	case *graph.Node:
		if entity != nil {
			return fmt.Sprintf("node:%d", entity.ID)
		}
	case *graph.Relationship:
		if entity != nil {
			return fmt.Sprintf("relationship:%d", entity.ID)
		}
	}
	return value
}

func disjointResourcesOverlap(left, right []disjointResource) bool {
	for _, a := range left {
		for _, b := range right {
			if a.slot == b.slot && valuesEqual(a.value, b.value) {
				return true
			}
		}
	}
	return false
}

func retryTransactionBatch(attempt func() transactionOutcome, c SubqueryClause, duration time.Duration, p Params) transactionOutcome {
	return retryTransactionBatchWithClock(attempt, c, duration, p, time.Now, waitForTransactionRetry)
}

func retryTransactionBatchWithClock(
	attempt func() transactionOutcome,
	c SubqueryClause,
	duration time.Duration,
	p Params,
	now func() time.Time,
	wait func(time.Duration, Params) error,
) transactionOutcome {
	outcome := attempt()
	if c.OnError != "RETRY" || !retryableSubqueryError(outcome.err) {
		return outcome
	}
	deadline := now().Add(duration)
	// Neo4j's transactional-subquery retry schedule starts at 100ms and then
	// doubles up to one second. Starting at 10ms can produce a materially
	// shorter retry window even though the deadline and final scheduled retry
	// are handled correctly.
	delay := 100 * time.Millisecond
	firstRetry := true
	for retryableSubqueryError(outcome.err) {
		if err := checkTransactionSubqueryCancellation(p); err != nil {
			return transactionOutcome{started: true, err: err}
		}
		if firstRetry {
			// Neo4j guarantees one retry even when the maximum retry duration is
			// zero (or expires before the first backoff finishes).
			firstRetry = false
			if remaining := deadline.Sub(now()); remaining > 0 {
				if err := wait(delay, p); err != nil {
					return transactionOutcome{started: true, err: err}
				}
			}
		} else {
			remaining := deadline.Sub(now())
			// A retry already scheduled before the deadline is allowed to finish
			// its full backoff and run one final attempt even if that crosses the
			// window. The next failure observes the expired deadline and stops.
			if remaining <= 0 {
				return outcome
			}
			if err := wait(delay, p); err != nil {
				return transactionOutcome{started: true, err: err}
			}
		}
		if err := checkTransactionSubqueryCancellation(p); err != nil {
			return transactionOutcome{started: true, err: err}
		}
		outcome = attempt()
		if !retryableSubqueryError(outcome.err) {
			return outcome
		}
		if delay < time.Second {
			if delay > time.Second/2 {
				delay = time.Second
			} else {
				delay *= 2
			}
		}
	}
	return outcome
}

func checkTransactionSubqueryCancellation(p Params) error {
	if cancellation, ok := p["__gql.cancel"].(Cancellation); ok && cancellation.IsCancelled() {
		return ErrQueryTerminated
	}
	return nil
}

func isTransactionTermination(err error) bool {
	if errors.Is(err, ErrQueryTerminated) {
		return true
	}
	var remote *neo4j.Neo4jError
	return errors.As(err, &remote) && strings.EqualFold(remote.Code, "Neo.ClientError.Transaction.Terminated")
}

// waitForTransactionRetry keeps exponential backoff interruptible. A bounded
// polling interval is used because the protocol cancellation hook intentionally
// exposes no blocking channel or context.
func waitForTransactionRetry(delay time.Duration, p Params) error {
	deadline := time.Now().Add(delay)
	const pollInterval = 10 * time.Millisecond
	for {
		if err := checkTransactionSubqueryCancellation(p); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		if remaining > pollInterval {
			remaining = pollInterval
		}
		time.Sleep(remaining)
	}
}

func commitTransactionalBatch(g *graph.Graph, p Params, before, candidate *graph.Graph) error {
	if commit, ok := p[TransactionBatchCommitParam].(TransactionBatchCommitFunc); ok {
		if err := commit(before, candidate); err != nil {
			return err
		}
		graph.ReplaceInto(g, candidate)
		return nil
	}
	journal, journaled := p[localTransactionCommitJournalParam].(*localTransactionCommitJournal)
	var committedBefore *graph.Graph
	if journaled {
		// Concurrent workers may have started from the same old snapshot. The
		// journal must capture only the delta merged by this commit, not the
		// worker's original snapshot-to-candidate difference (which may include
		// earlier batches already committed by another worker).
		committedBefore = graph.Clone(g)
	}
	// A stale batch can conflict partway through its delta (for
	// example, another transaction may have deleted an entity this batch
	// updates). Stage the whole delta so an error cannot leak earlier writes
	// into the shared graph.
	staged := graph.Clone(g)
	if err := storage.ApplyMutations(staged, storage.DiffGraphs(before, candidate)); err != nil {
		return err
	}
	graph.ReplaceInto(g, staged)
	graph.ReplaceInto(candidate, g)
	if journaled {
		journal.record(committedBefore, candidate)
	}
	return nil
}

type localTransactionCommitJournal struct {
	mu      sync.Mutex
	batches [][]storage.Mutation
}

func (journal *localTransactionCommitJournal) record(before, candidate *graph.Graph) {
	journal.mu.Lock()
	journal.batches = append(journal.batches, storage.DiffGraphs(before, candidate))
	journal.mu.Unlock()
}

func (journal *localTransactionCommitJournal) commitTo(durable *graph.Graph) error {
	journal.mu.Lock()
	defer journal.mu.Unlock()
	for _, batch := range journal.batches {
		if err := storage.ApplyMutations(durable, batch); err != nil {
			return err
		}
	}
	return nil
}

func paramsWithLocalTransactionBatchCommit(params Params) (Params, *localTransactionCommitJournal) {
	if _, supplied := params[TransactionBatchCommitParam].(TransactionBatchCommitFunc); supplied {
		return params, nil
	}
	copyParams := make(Params, len(params)+1)
	for key, value := range params {
		copyParams[key] = value
	}
	journal := &localTransactionCommitJournal{}
	copyParams[localTransactionCommitJournalParam] = journal
	return copyParams, journal
}

var transactionStatusID atomic.Uint64

func newTransactionStatusID() string {
	return fmt.Sprintf("neo4j-transaction-%d", transactionStatusID.Add(1))
}

// subqueryRows returns an outer row with the columns of each row of a subquery.
// A unit subquery, without a result, keeps the outer row.
func subqueryRows(c SubqueryClause, outer row, result *Result) []row {
	if result == nil {
		return []row{cloneRow(outer)}
	}
	values := result.RawRows
	if len(values) == 0 {
		values = result.Rows
	}
	if len(values) == 0 && c.Optional {
		values = [][]any{make([]any, len(result.Columns))}
	}
	rows := make([]row, len(values))
	for i, columns := range values {
		rows[i] = cloneRow(outer)
		for column, value := range columns[:min(len(columns), len(result.Columns))] {
			rows[i][result.Columns[column]] = value
		}
		if _, known := outer[csvPlaceKey]; i < len(result.csvPlaces) && (!known || c.importsVariables()) {
			copyCSVPlace(rows[i], result.csvPlaces[i])
		}
	}
	return rows
}

func transactionCommitFailedBeforeResult(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "configured timeout") && strings.Contains(message, "locks")
}

func transactionWriteConstraintFailed(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "constraint violated")
}

func transactionStatusErrorMessage(err error) string {
	if errors.Is(err, errDivisionByZero) {
		return "/ by zero"
	}
	return strings.TrimPrefix(err.Error(), "cypher: ")
}

func retryableSubqueryError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, storage.ErrConflict) {
		return true
	}
	// The Neo4j driver marks connectivity failures retryable, except when a
	// connection is lost during commit and the commit outcome is unknown. Keep
	// the driver's classification intact instead of retrying an inner Neo4j
	// transient error through that safety boundary.
	var connectivity *neo4j.ConnectivityError
	if errors.As(err, &connectivity) {
		return neo4j.IsRetryable(connectivity)
	}
	if neo4j.IsRetryable(err) {
		return true
	}
	var retryable interface{ IsRetriable() bool }
	if errors.As(err, &retryable) && retryable.IsRetriable() {
		return true
	}
	var transient interface{ IsRetriableTransient() bool }
	if errors.As(err, &transient) && transient.IsRetriableTransient() {
		return true
	}
	var neo4jError *neo4j.Neo4jError
	if errors.As(err, &neo4jError) && neo4jError.GqlClassification == neo4jdb.TransientError {
		return true
	}
	return false
}

func numericFloat(value any) (float64, bool) {
	switch number := value.(type) {
	case int64:
		return float64(number), true
	case float64:
		return number, true
	default:
		return 0, false
	}
}

// itemsOf returns the values that a clause goes through: the elements of a list,
// nothing for null, and any other value by itself.
func itemsOf(value any) []any {
	switch value := value.(type) {
	case nil:
		return nil
	case []any:
		return value
	}
	return []any{value}
}

// foreachStep is a part of a FOREACH body. It starts with a clause that declares
// outer variables again, so the outer values must not reach it.
type foreachStep struct {
	hidden  []string
	updates []Clause
}

func foreachSteps(outer row, updates []Clause) []foreachStep {
	steps := []foreachStep{{}}
	for _, update := range updates {
		var hidden []string
		for _, name := range DeclaredVariables(update) {
			if _, exists := outer[name]; exists {
				hidden = append(hidden, name)
			}
		}
		if len(hidden) > 0 {
			steps = append(steps, foreachStep{hidden: hidden})
		}
		last := &steps[len(steps)-1]
		last.updates = append(last.updates, update)
	}
	return steps
}

func execForeach(ctx *EvalCtx, g *graph.Graph, rows []row, c ForeachClause) error {
	if len(rows) == 0 {
		return nil
	}
	steps := foreachSteps(rows[0], c.Updates)
	for _, r := range rows {
		v, err := evalExpr(r, ctx, c.List)
		if err != nil {
			return err
		}
		for _, item := range itemsOf(v) {
			sub := cloneRow(r)
			sub[c.Var] = item
			body := []row{sub}
			for _, step := range steps {
				if len(step.updates) == 0 {
					continue
				}
				for _, current := range body {
					for _, name := range step.hidden {
						delete(current, name)
					}
				}
				if body, _, err = runClauses(g, step.updates, ctx.params, body); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
