package cypher

import (
	"maps"
	"slices"
)

// readShortestPath keeps what to report about shortestPath(...) or
// allShortestPaths(...), which are the tokens from start to p.pos.
func (p *parser) readShortestPath(start int, pattern Pattern) {
	if p.unbounded == nil || len(pattern.Elements) != 3 {
		return
	}
	whole := p.toks[start:p.pos]
	inner := whole[2 : len(whole)-1]
	node := &patternWriter{source: p.src, tokens: inner}
	node.element(tRParen)
	relationship := inner[node.pos:]
	if !pattern.Elements[1].(RelElem).VarLength {
		p.noteDeprecated(relationship[0].start, func(string) map[string]any {
			withLength := &patternWriter{source: p.src, tokens: whole, addLength: true}
			withLength.pattern()
			return replacedStatus(patternsText(p.src, whole), withLength.out.String(),
				"The use of shortestPath and allShortestPaths with fixed length relationships is deprecated and will be removed in a future version. "+
					"Please use a path with a length of 1 [r*1..1] instead or a Match with a limit.")
		})
		return
	}
	star := slices.IndexFunc(relationship, func(t token) bool { return t.kind == tStar })
	if after := relationship[star+1].kind; after != tNumber && after != tDotDot {
		p.unbounded[inner[0].start] = inner
	}
}

// ShortestPathWarnings returns a notification for each shortestPath and
// allShortestPaths whose relationship is written without any length, as [*].
func ShortestPathWarnings(query *Query) []any {
	if query == nil {
		return nil
	}
	var warnings []any
	for _, offset := range slices.Sorted(maps.Keys(query.unbounded)) {
		warnings = append(warnings, map[string]any{
			"gql_status": "03N91",
			"neo4j_code": "Neo.ClientNotification.Statement.UnboundedVariableLengthPattern",
			"title":      "The provided pattern is unbounded, consider adding an upper limit to the number of node hops.",
			"description": "Using shortest path with an unbounded pattern will likely result in long execution times. " +
				"It is recommended to use an upper limit to the number of node hops in your pattern.",
			"status_description": "info: unbounded variable length pattern. The provided pattern '" + patternsText(query.text, query.unbounded[offset]) +
				"' is unbounded. Shortest path with an unbounded pattern may result in long execution times. " +
				"Use an upper limit (e.g. '[*..5]') on the number of node hops in your pattern.",
			"diagnostic_record": map[string]any{
				"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
				"_classification": "PERFORMANCE", "_severity": "INFORMATION", "_position": NotificationPosition(query.text, offset),
			},
		})
	}
	return warnings
}
