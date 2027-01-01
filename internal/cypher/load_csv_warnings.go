package cypher

import (
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// scannedLabelLimit is how many nodes of a label a query with LOAD CSV can
// scan without a warning.
const scannedLabelLimit = 10_000

// LoadCSVWarnings returns a notification for the first label with many nodes
// that MATCH or MERGE scans after LOAD CSV, where an index could find the nodes.
func LoadCSVWarnings(query *Query, g *graph.Graph, params Params) []any {
	if query == nil || g == nil {
		return nil
	}
	scans := labelScans{g: g, params: params}
	scans.ofQuery(query, nil, false)
	if scans.found == "" {
		return nil
	}
	return []any{map[string]any{
		"gql_status": "03N93",
		"neo4j_code": "Neo.ClientNotification.Statement.NoApplicableIndex",
		"title":      "Adding a schema index may speed up this query.",
		"description": "Using LOAD CSV followed by a MATCH or MERGE that matches a non-indexed label will most likely not perform well " +
			"on large data sets. Please consider using a schema index.",
		"status_description": "info: no applicable index. 'LOAD CSV' in combination with 'MATCH' or 'MERGE' on a label that does not have " +
			"an index may result in long execution times. Consider adding an index for label " + "`" + strings.ReplaceAll(scans.found, "`", "``") + "`.",
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "PERFORMANCE", "_severity": "INFORMATION",
		},
	}}
}

// labelScans finds the first large label that the clauses after LOAD CSV scan.
type labelScans struct {
	g      *graph.Graph
	params Params
	large  map[string]string // by the text in a plan, nil before LOAD CSV
	found  string
}

// ofQuery gets the names of the variables before the query, and whether there
// is a LOAD CSV before it. It reports whether there is one after it.
func (s *labelScans) ofQuery(query *Query, columns []string, loaded bool) bool {
	if query == nil {
		return loaded
	}
	first := *query
	first.NextQuery = nil
	loaded = s.ofQuery(query.UnionLeft, columns, loaded)
	loaded = s.ofClauses(query.Clauses, columns, loaded)
	loaded = s.ofQuery(query.Union, columns, loaded)
	return s.ofQuery(query.NextQuery, columnsOf(&first, columns), loaded)
}

func (s *labelScans) ofClauses(clauses []Clause, columns []string, loaded bool) bool {
	for _, clause := range clauses {
		switch clause := clause.(type) {
		case LoadCSVClause:
			loaded = true
			s.findLarge()
		case MatchClause:
			if loaded && clause.Search == nil {
				s.ofMatch(clause, columns)
			}
		case MergeClause:
			if loaded {
				s.ofMatch(MatchClause{Patterns: []Pattern{clause.Pattern}}, columns)
			}
		case SubqueryClause:
			var inner []string
			if clause.HasScopeClause {
				inner = slices.DeleteFunc(slices.Clone(columns), func(name string) bool {
					return clause.Scope != nil && !slices.Contains(clause.Scope, name)
				})
			}
			loaded = s.ofClauses(clause.Clauses, inner, loaded)
		case UnionClause:
			loaded = s.ofQuery(clause.Query, columns, loaded)
		case ConditionalClause:
			for _, branch := range clause.Branches {
				loaded = s.ofQuery(branch.Query, columns, loaded)
			}
			loaded = s.ofQuery(clause.Else, columns, loaded)
		case ForeachClause:
			s.ofClauses(clause.Updates, appendUniqueColumn(columns, clause.Var), loaded)
		}
		columns = columnsAfter(columns, clause)
	}
	return loaded
}

func (s *labelScans) findLarge() {
	if s.large != nil {
		return
	}
	s.large = map[string]string{}
	for _, label := range s.g.Labels() {
		if s.g.NodeCountByLabel(label) > scannedLabelLimit {
			s.large[":"+neo4jQuoteIdentifier(label)] = label
		}
	}
}

// ofMatch plans the connected patterns of a MATCH one by one, with the other
// variables as columns of its input.
func (s *labelScans) ofMatch(match MatchClause, columns []string) {
	if len(s.large) == 0 || s.found != "" {
		return
	}
	all := matchBoundVars(slices.Clone(columns), match.Patterns)
	patterns := match.Patterns
	match.Optional = false
	for len(patterns) != 0 {
		own := patternElementVariables(patterns[0], true)
		match.Patterns, patterns = patterns[:1:1], patterns[1:]
		for more := true; more; {
			more = false
			for i, pattern := range patterns {
				names := patternElementVariables(pattern, true)
				if slices.ContainsFunc(names, func(name string) bool { return slices.Contains(own, name) }) {
					own, match.Patterns = append(own, names...), append(match.Patterns, pattern)
					patterns, more = slices.Concat(patterns[:i], patterns[i+1:]), true
					break
				}
			}
		}
		if !slices.ContainsFunc(own, func(name string) bool { return slices.Contains(columns, name) }) {
			s.ofPatterns(match, all, own)
		}
	}
}

func (s *labelScans) ofPatterns(match MatchClause, all, own []string) {
	var input []ReturnItem
	for _, name := range all {
		if !slices.Contains(own, name) {
			input = append(input, ReturnItem{Expr: ParamExpr{Name: name}, Alias: name})
		}
	}
	query := &Query{Clauses: []Clause{match, ReturnClause{Projection{Items: []ReturnItem{{Expr: LitExpr{int64(1)}, Alias: "1"}}}}}}
	if len(input) != 0 {
		query.Clauses = slices.Insert(query.Clauses, 0, Clause(WithClause{Projection: Projection{Items: input}}))
	}
	params := maps.Clone(s.params)
	if params == nil {
		params = Params{}
	}
	params[subqueryPlansParam] = newSubqueryPlans(query)
	var read func(plan map[string]any)
	read = func(plan map[string]any) {
		for _, child := range planChildren(plan) {
			read(child)
		}
		if plan["operatorType"] == "NodeByLabelScan" {
			details := planDetails(plan)
			if label, isLarge := s.large[details[max(strings.LastIndex(details, ":"), 0):]]; isLarge && s.found == "" {
				s.found = label
			}
		}
	}
	read(describeQueryPlan(s.g, optimizeQuery(s.g, query, params), params))
}
