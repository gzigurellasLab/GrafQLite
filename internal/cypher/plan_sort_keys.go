package cypher

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// sortPipelineState carries what later clauses need to know about the rows a
// slotted plan has produced so far.
type sortPipelineState struct {
	entities map[string]bool // variables bound to nodes or relationships
	reads    map[string]bool // "variable.key" values already read into the row
	order    [][]string      // equivalent spellings of each active sort key
}

func (s *sortPipelineState) observeMatch(match MatchClause) {
	if s.entities == nil {
		s.entities = map[string]bool{}
	}
	for _, pattern := range match.Patterns {
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case NodeElem:
				s.entities[value.Var] = true
				for key := range value.Props {
					s.markRead(value.Var + "." + key)
				}
			case RelElem:
				s.entities[value.Var] = !value.VarLength
			}
		}
	}
	if reads, ok := expressionPropertyReads(match.Where); ok {
		for _, read := range reads {
			s.markRead(read.text())
		}
	}
}

// observeProjection records reads made by a WITH that has no sort pipeline.
func (s *sortPipelineState) observeProjection(projection Projection) {
	for _, item := range projection.Items {
		reads, _ := expressionPropertyReads(item.Expr)
		for _, read := range reads {
			s.markRead(read.text())
		}
	}
}

func (s *sortPipelineState) markRead(property string) {
	if s.reads == nil {
		s.reads = map[string]bool{}
	}
	s.reads[property] = true
}

// provides reports whether the active order already satisfies this clause.
func (s *sortPipelineState) provides(projection Projection) bool {
	if projection.Order == nil || len(projection.Order.Items) == 0 || len(projection.Order.Items) > len(s.order) ||
		projection.Star || projectionPlanOperator(projection) != "" {
		return false
	}
	for index, item := range projection.Order.Items {
		expression := item.Expr
		if variable, ok := expression.(VarExpr); ok {
			for _, projected := range projection.Items {
				if projected.Alias == variable.Name {
					expression = projected.Expr
					break
				}
			}
		}
		if !containsString(s.order[index], sortDirectionText(exprText(expression), item.Desc)) {
			return false
		}
	}
	return true
}

func sortDirectionText(key string, descending bool) string {
	if descending {
		return key + " DESC"
	}
	return key + " ASC"
}

type propertyRead struct{ variable, key string }

func (r propertyRead) text() string { return r.variable + "." + r.key }

// expressionPropertyReads lists the distinct direct property reads of an
// expression. ok is false when the expression has a form it does not model.
func expressionPropertyReads(expression Expr) (reads []propertyRead, ok bool) {
	var visit func(Expr) bool
	visit = func(current Expr) bool {
		switch value := current.(type) {
		case nil, LitExpr, ParamExpr, VarExpr:
			return true
		case PropExpr:
			variable, direct := value.Target.(VarExpr)
			if !direct {
				return false
			}
			if read := (propertyRead{variable.Name, value.Key}); !slices.Contains(reads, read) {
				reads = append(reads, read)
			}
			return true
		case BinExpr:
			return visit(value.L) && visit(value.R)
		case UnExpr:
			return visit(value.X)
		default:
			return false
		}
	}
	ok = visit(expression)
	return reads, ok
}

func sortKeyEntityID(expression Expr) (string, bool) {
	call, ok := expression.(CallExpr)
	if !ok || !strings.EqualFold(call.Name, "id") || len(call.Args) != 1 {
		return "", false
	}
	variable, ok := call.Args[0].(VarExpr)
	return variable.Name, ok
}

// describeSortPipeline builds the operators the Neo4j 5.26 slotted planner uses
// for an unaggregated WITH or RETURN with ORDER BY: project the output columns
// that are sort keys, project the remaining sort keys, sort, paginate, and only
// then project the other columns, so a LIMIT also limits their property reads.
// It returns nil for shapes that keep the generic projection below the sort.
func describeSortPipeline(g *graph.Graph, params Params, clause Clause, input map[string]any, state *sortPipelineState, clauseIndex int, profileInternal bool) map[string]any {
	projection, ok := planProjection(clause)
	if !ok || input == nil || projection.Order == nil || projection.Star || projection.Where != nil || projectionPlanOperator(projection) != "" {
		return nil
	}
	for _, operator := range []string{
		"CartesianProduct", "CacheProperties", "NodeHashJoin", "NodeLeftOuterHashJoin", "NodeRightOuterHashJoin", "ValueHashJoin",
	} {
		if planContainsOperator([]any{input}, operator) {
			return nil
		}
	}
	incoming := planIdentifiers(input["identifiers"])
	carried := map[string]bool{}
	columns := make([]ReturnItem, 0, len(projection.Items))
	for _, item := range projection.Items {
		if variable, ok := item.Expr.(VarExpr); ok {
			if item.Alias != "" && item.Alias != variable.Name {
				return nil
			}
			carried[variable.Name] = true
			continue
		}
		if _, ok := expressionPropertyReads(item.Expr); !ok {
			return nil
		}
		columns = append(columns, item)
	}

	isKey := make([]bool, len(columns))
	var keyItems, extraKeys []ReturnItem
	var orderDetails []string
	var order [][]string
	idOnly := true
	for _, item := range projection.Order.Items {
		text := exprText(item.Expr)
		if name, ok := sortKeyEntityID(item.Expr); ok {
			orderDetails = append(orderDetails, sortDirectionText(name, item.Desc))
			order = append(order, []string{sortDirectionText(text, item.Desc)})
			continue
		}
		column := slices.IndexFunc(columns, func(candidate ReturnItem) bool {
			return candidate.Alias != "" && candidate.Alias == text || exprText(candidate.Expr) == text
		})
		switch {
		case column >= 0:
			name := columns[column].Alias
			if name == "" {
				name = "`" + colName(columns[column]) + "`"
			}
			if !isKey[column] {
				isKey[column] = true
				keyItems = append(keyItems, columns[column])
			}
			idOnly = false
			orderDetails = append(orderDetails, sortDirectionText(name, item.Desc))
			equivalent := []string{sortDirectionText(strings.Trim(name, "`"), item.Desc)}
			if reads, _ := expressionPropertyReads(columns[column].Expr); len(reads) == 1 && carried[reads[0].variable] {
				equivalent = append(equivalent, sortDirectionText(exprText(columns[column].Expr), item.Desc))
			}
			order = append(order, equivalent)
		default:
			switch key := item.Expr.(type) {
			case VarExpr:
				if !containsString(incoming, key.Name) {
					return nil
				}
				idOnly = false
				orderDetails = append(orderDetails, sortDirectionText(key.Name, item.Desc))
			case PropExpr:
				if _, direct := key.Target.(VarExpr); !direct {
					return nil
				}
				extraKeys = append(extraKeys, ReturnItem{Expr: key})
				idOnly = false
				orderDetails = append(orderDetails, sortDirectionText("`"+text+"`", item.Desc))
			default:
				return nil
			}
			order = append(order, []string{sortDirectionText(text, item.Desc)})
		}
	}
	var remaining []ReturnItem
	for index, column := range columns {
		if !isKey[index] {
			remaining = append(remaining, column)
		}
	}
	if idOnly {
		return nil
	}

	estimate := planEstimatedRows(input)
	current := input
	push := func(operator, details, role string, reads int) {
		node := map[string]any{
			"operatorType": operator, "args": map[string]any{"Details": details},
			"identifiers": current["identifiers"], "estimatedRows": estimate, "children": []any{current},
		}
		if profileInternal {
			node["__gqlProfileClauseIndex"] = clauseIndex
			node["__gqlSortPipelineRole"] = role
			node["__gqlSortPipelineReads"] = reads
		}
		current = node
	}
	project := func(items []ReturnItem, role string) {
		if len(items) == 0 {
			return
		}
		unread := map[string][]string{}
		var variables []string
		total := 0
		for _, item := range items {
			reads, _ := expressionPropertyReads(item.Expr)
			for _, read := range reads {
				if !state.entities[read.variable] || state.reads[read.text()] || containsString(unread[read.variable], read.text()) {
					continue
				}
				if len(unread[read.variable]) == 0 {
					variables = append(variables, read.variable)
				}
				unread[read.variable] = append(unread[read.variable], read.text())
				total++
			}
		}
		// Two or more unread properties of one entity are fetched together
		// before the projection.
		for _, variable := range variables {
			if properties := unread[variable]; len(properties) > 1 {
				push("CacheProperties", "cache["+strings.Join(properties, "], cache[")+"]", role, len(properties))
				total -= len(properties)
				for _, property := range properties {
					state.markRead(property)
				}
			}
		}
		details := make([]string, len(items))
		names := planIdentifiers(current["identifiers"])
		for index, item := range items {
			details[index] = cachedPropertyText(item.Expr, state.reads)
			name := item.Alias
			if name == "" {
				name = colName(item)
				details[index] += " AS `" + name + "`"
			} else {
				details[index] += " AS " + name
			}
			names = appendUniqueColumn(names, name)
		}
		push("Projection", strings.Join(details, ", "), role, total)
		current["identifiers"] = stringValues(names)
		for _, properties := range unread {
			for _, property := range properties {
				state.markRead(property)
			}
		}
	}

	project(keyItems, "input")
	project(extraKeys, "input")
	orderBy := strings.Join(orderDetails, ", ")
	ctx := NewEvalCtx(g, params)
	if projection.Limit != nil {
		estimate = estimateTopRows(estimate, projection, ctx)
		push("Top", topPlanDetails(orderBy, projection), "top", 0)
		if window, ok := projectionTopWindow(g, params, projection); ok && profileInternal {
			current["__gqlSortPipelineWindow"] = int64(window)
		}
	} else {
		push("Sort", orderBy, "sort", 0)
	}
	current["args"].(map[string]any)["Order"] = orderBy
	if projection.Skip != nil {
		estimate = estimateProjectionSkip(estimate, projection.Skip, ctx)
		push("Skip", exprText(projection.Skip), "output", 0)
	}
	project(remaining, "output")
	state.order = order
	return current
}

func cachedPropertyText(expression Expr, reads map[string]bool) string {
	switch value := expression.(type) {
	case PropExpr:
		if text := exprText(value); reads[text] {
			return "cache[" + text + "]"
		}
	case BinExpr:
		return cachedPropertyText(value.L, reads) + " " + value.Op + " " + cachedPropertyText(value.R, reads)
	}
	return exprText(expression)
}

// profileSortPipeline assigns one clause measurement to the operators built by
// describeSortPipeline and returns the operator below them. The operators are
// recognized by their clause index, either at current or directly below the
// ProduceResults operator of a RETURN.
func profileSortPipeline(current map[string]any, measurement OperatorMeasurement, clauseIndex int) (map[string]any, bool) {
	owned := func(operator map[string]any) bool {
		index, tagged := operator["__gqlProfileClauseIndex"].(int)
		return tagged && index == clauseIndex && operator["__gqlSortPipelineRole"] != nil
	}
	only := func(operator map[string]any) map[string]any {
		children, _ := operator["children"].([]any)
		if len(children) == 0 {
			return nil
		}
		child, _ := children[0].(map[string]any)
		return child
	}
	if !owned(current) {
		child := only(current)
		if current["operatorType"] != "ProduceResults" || child == nil || !owned(child) {
			return nil, false
		}
		current["rows"], current["time"], current["dbHits"] = measurement.Rows, int64(0), int64(0)
		current = child
	}
	projectionTime := max(measurement.TimeMicros-measurement.SortTimeMicros, 0)
	for current != nil && owned(current) {
		rows, time := measurement.Rows, int64(0)
		switch current["__gqlSortPipelineRole"] {
		case "input":
			rows, time, projectionTime = measurement.ProjectionRows, projectionTime, 0
		case "sort":
			rows, time = measurement.ProjectionRows, measurement.SortTimeMicros
		case "top":
			rows, time = measurement.ProjectionRows, measurement.SortTimeMicros
			if window, ok := current["__gqlSortPipelineWindow"].(int64); ok {
				rows = min(rows, window)
			}
		}
		reads, _ := current["__gqlSortPipelineReads"].(int)
		current["rows"], current["time"], current["dbHits"] = rows, time, rows*int64(reads)
		for _, key := range []string{"__gqlProfileClauseIndex", "__gqlSortPipelineRole", "__gqlSortPipelineReads", "__gqlSortPipelineWindow"} {
			delete(current, key)
		}
		current = only(current)
	}
	return current, true
}
