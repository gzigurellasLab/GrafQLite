package cypher

import (
	"maps"
	"slices"
	"strings"
)

// conditionRead is a part of a WHERE that AND joins to others, or the whole
// WHERE. It has the tokens from start to end.
type conditionRead struct {
	start, end int
	condition  Expr
	joined     bool // it is conditions with AND between them
}

func (c conditionRead) isIn(other conditionRead) bool {
	return other.start <= c.start && c.end <= other.end && c.end-c.start < other.end-other.start
}

// parseCondition parses one of the expressions between ANDs.
func (p *parser) parseCondition() (Expr, error) {
	start := p.pos
	condition, err := p.parseNot()
	if err == nil {
		p.readCondition(start, condition, false)
	}
	return condition, err
}

// readCondition keeps a condition that ends at p.pos, if something needs it.
func (p *parser) readCondition(start int, condition Expr, joined bool) {
	if p.conditions != nil {
		*p.conditions = append(*p.conditions, conditionRead{start, p.pos, condition, joined})
	}
}

// parseWhereOfShortestPath parses the WHERE of a MATCH. It keeps the conditions
// that a search for a shortest path can only check at the end of a path: with
// them the search has to try one path after the other.
func (p *parser) parseWhereOfShortestPath(patterns []Pattern) (Expr, error) {
	if p.exhaustive == nil || !slices.ContainsFunc(patterns, func(pattern Pattern) bool { return pattern.functionAt != 0 }) {
		return p.parseExpr()
	}
	start, outer, conditions := p.pos, p.conditions, []conditionRead{}
	p.conditions = &conditions
	where, err := p.parseExpr()
	p.conditions = outer
	if err != nil {
		return nil, err
	}
	conditions = p.singleConditions(append(conditions, conditionRead{start: start, end: p.pos, condition: where}))
	for _, pattern := range patterns {
		if pattern.functionAt == 0 {
			continue
		}
		var texts []string
		for _, read := range conditions {
			if needsWholePath(read.condition, pattern) {
				texts = append(texts, p.src[p.toks[read.start].start:p.toks[read.end-1].end])
			}
		}
		if texts != nil {
			p.exhaustive[int(pattern.functionAt)-1] = texts
		}
	}
	return where, nil
}

// singleConditions returns the conditions without those that consist of others
// with AND between them, and without the parts of the remaining ones.
func (p *parser) singleConditions(conditions []conditionRead) []conditionRead {
	isJoined := func(read conditionRead) bool { // also in parentheses
		return slices.ContainsFunc(conditions, func(other conditionRead) bool {
			before := other.start - read.start
			return other.joined && before >= 0 && before == read.end-other.end &&
				!slices.ContainsFunc(p.toks[read.start:other.start], func(t token) bool { return t.kind != tLParen })
		})
	}
	var single []conditionRead
	for _, read := range conditions {
		if !isJoined(read) {
			single = append(single, read)
		}
	}
	slices.SortStableFunc(single, func(a, b conditionRead) int { return a.start - b.start })
	single = slices.CompactFunc(single, func(a, b conditionRead) bool { return a.start == b.start && a.end == b.end })
	return slices.DeleteFunc(slices.Clone(single), func(read conditionRead) bool {
		return slices.ContainsFunc(single, func(other conditionRead) bool { return read.isIn(other) })
	})
}

// needsWholePath tells whether a condition is about the path of a pattern, or
// its relationships, and not only about each node or relationship by itself.
func needsWholePath(condition Expr, pattern Pattern) bool {
	relationships := pattern.Elements[1].(RelElem).Var
	isOfPath := func(name string) bool { return name != "" && (name == pattern.PathVar || name == relationships) }
	if each, ok := condition.(PredCallExpr); ok && (each.Name == "all" || each.Name == "none") && !slices.ContainsFunc(exprVars(each.Where), isOfPath) {
		switch list := each.List.(type) {
		case VarExpr:
			return false
		case CallExpr:
			if name := strings.ToLower(list.Name); (name == "nodes" || name == "relationships") && len(list.Args) == 1 {
				if _, ok := list.Args[0].(VarExpr); ok {
					return false
				}
			}
		}
	}
	return slices.ContainsFunc(exprVars(condition), isOfPath)
}

// ExhaustiveShortestPathWarnings returns a notification for each shortestPath
// and allShortestPaths with a condition on the whole path.
func ExhaustiveShortestPathWarnings(query *Query) []any {
	if query == nil {
		return nil
	}
	var warnings []any
	for _, offset := range slices.Sorted(maps.Keys(query.exhaustive)) {
		texts := query.exhaustive[offset]
		conditions := "'" + texts[len(texts)-1] + "'"
		if len(texts) > 1 {
			conditions = "'" + strings.Join(texts[:len(texts)-1], "', '") + "' and " + conditions
		}
		warnings = append(warnings, map[string]any{
			"gql_status": "03N92",
			"neo4j_code": "Neo.ClientNotification.Statement.ExhaustiveShortestPath",
			"title": "Exhaustive shortest path has been planned for your query that means that shortest path graph algorithm might not be used to find the shortest path. " +
				"Hence an exhaustive enumeration of all paths might be used in order to find the requested shortest path.",
			"description": "Using shortest path with an exhaustive search fallback might cause query slow down since shortest path graph algorithms might not work for this use case. " +
				"It is recommended to introduce a WITH to separate the MATCH containing the shortest path from the existential predicates on that path.",
			"status_description": "info: exhaustive shortest path. The query runs with exhaustive shortest path due to the existential predicate(s) " + conditions +
				". It may be possible to use 'WITH' to separate the 'MATCH' from the existential predicate(s).",
			"diagnostic_record": map[string]any{
				"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
				"_classification": "PERFORMANCE", "_severity": "INFORMATION", "_position": NotificationPosition(query.text, offset),
			},
		})
	}
	return warnings
}
