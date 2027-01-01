package cypher

import (
	"regexp"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// planParts is a MATCH whose patterns are not all connected to its input.
type planParts struct {
	connected MatchClause   // to the input, without patterns if none is
	others    []MatchClause // each with patterns that are connected
	rest      Expr          // the conditions that need several of them
}

// partsOf splits a MATCH that gets rows with some variables.
func partsOf(match MatchClause, input []string) planParts {
	var parts planParts
	parts.connected, match.Optional = match, false
	parts.connected.Patterns, parts.connected.Where = nil, nil
	connected := slices.Clone(input)
	patterns := match.Patterns
	// take moves the patterns that share a variable with the names.
	take := func(names []string) (taken []Pattern, all []string) {
		for more := true; more; {
			more = false
			for i, pattern := range patterns {
				own := patternElementVariables(pattern, true)
				if slices.ContainsFunc(own, func(name string) bool { return slices.Contains(names, name) }) {
					taken, names = append(taken, pattern), append(names, own...)
					patterns, more = slices.Concat(patterns[:i], patterns[i+1:]), true
					break
				}
			}
		}
		return taken, names
	}
	parts.connected.Patterns, connected = take(connected)
	names := [][]string{}
	for len(patterns) != 0 {
		first := patterns[0]
		patterns = patterns[1:]
		own := patternElementVariables(first, true)
		taken, all := take(own)
		part := match
		part.Patterns, part.Where = append([]Pattern{first}, taken...), nil
		parts.others, names = append(parts.others, part), append(names, all)
	}
	for _, condition := range conjuncts(match.Where) {
		at := -1
		for i := range parts.others {
			if !slices.ContainsFunc(names[i], func(name string) bool { return exprReferencesVariable(condition, name) }) {
				continue
			}
			if at >= 0 || expressionContainsSubquery(condition) {
				at = len(parts.others)
				break
			}
			at = i
		}
		target := &parts.rest
		if at >= 0 && at < len(parts.others) && !slices.ContainsFunc(connected[len(input):], func(name string) bool { return exprReferencesVariable(condition, name) }) {
			target = &parts.others[at].Where
		}
		*target = bothConditions(*target, condition)
	}
	return parts
}

// showsParts reports whether a plan has the operators of its input and of each
// group of connected patterns.
func showsParts(plan, input map[string]any, parts planParts) bool {
	var details []string
	var collect func(plan map[string]any)
	collect = func(plan map[string]any) {
		if plan["operatorType"] != "Filter" {
			details = append(details, planDetails(plan))
		}
		for _, child := range planChildren(plan) {
			collect(child)
		}
	}
	collect(plan)
	given := planIdentifiers(input["identifiers"])
	for _, part := range append([]MatchClause{parts.connected}, parts.others...) {
		var shown, named bool
		for _, name := range patternsVariables(part.Patterns) {
			if isUnnamed(name) || slices.Contains(given, name) {
				continue
			}
			named = true
			word := regexp.MustCompile(`(^|[^\pL\pN_])` + regexp.QuoteMeta(name) + `($|[^\pL\pN_])`)
			shown = shown || slices.ContainsFunc(details, word.MatchString)
		}
		if named && !shown {
			return false
		}
	}
	return plansContain(plan, input)
}

// plansContain reports whether a plan has an operator like the top one of
// another plan.
func plansContain(plan, wanted map[string]any) bool {
	if wanted["operatorType"] == "Argument" {
		return true
	}
	return plan["operatorType"] == wanted["operatorType"] && planDetails(plan) == planDetails(wanted) ||
		slices.ContainsFunc(planChildren(plan), func(child map[string]any) bool { return plansContain(child, wanted) })
}

func patternsVariables(patterns []Pattern) []string {
	var names []string
	for _, pattern := range patterns {
		names = append(names, patternElementVariables(pattern, true)...)
	}
	return names
}

// planWithParts plans each part of a MATCH for itself, and runs them for each
// row of the input.
func planWithParts(g *graph.Graph, params Params, q *Query, input map[string]any, parts planParts, optional bool, rows float64, profileInternal bool) map[string]any {
	names := planIdentifiers(input["identifiers"])
	describe := func(match MatchClause, imported []string) map[string]any {
		match.Optional = false
		part := *q
		part.Clauses, part.imported, part.part = []Clause{match}, imported, 0
		part.NextQuery, part.Union, part.UnionLeft = nil, nil, nil
		plan := describeQueryPlanInternal(g, &part, profileInternal, params)
		dropClauseMarks(plan)
		return plan
	}
	operator := func(name string, children ...map[string]any) map[string]any {
		estimate := rows
		var identifiers []string
		for _, child := range children {
			identifiers = appendUniqueColumns(identifiers, planIdentifiers(child["identifiers"]))
		}
		if name == "CartesianProduct" {
			estimate = planEstimatedRows(children[0]) * planEstimatedRows(children[1])
		}
		below := make([]any, len(children))
		for i, child := range children {
			below[i] = child
		}
		return map[string]any{
			"operatorType": name, "args": map[string]any{}, "identifiers": stringValues(identifiers),
			"estimatedRows": estimate, "children": below,
		}
	}
	var right map[string]any
	if len(parts.connected.Patterns) != 0 {
		right = describe(parts.connected, names)
	}
	for _, part := range parts.others {
		if plan := describe(part, nil); right == nil {
			right = plan
		} else {
			right = operator("CartesianProduct", right, plan)
		}
	}
	if optional {
		if parts.rest != nil {
			filter := operator("Filter", right)
			filter["args"] = map[string]any{"Details": filterText(parts.rest)}
			right = filter
		}
		right = operator("Optional", right)
	}
	return operator("Apply", input, right)
}

// dropClauseMarks takes the marks that connect operators with the measurements
// of a clause from the plan of a part, which counts its clauses for itself.
func dropClauseMarks(plan map[string]any) {
	for key := range plan {
		if len(key) > 5 && key[:5] == "__gql" {
			delete(plan, key)
		}
	}
	for _, child := range planChildren(plan) {
		dropClauseMarks(child)
	}
}
