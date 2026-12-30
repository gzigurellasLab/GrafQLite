package cypher

import (
	"cmp"
	"slices"
	"strings"
)

// matchRead is a MATCH with several patterns, as it is written.
type matchRead struct {
	offset   int
	tokens   []token // of the patterns
	patterns []Pattern
}

// readMatch keeps a MATCH whose patterns are the tokens from start to p.pos.
func (p *parser) readMatch(start int, patterns []Pattern) {
	if len(patterns) < 2 {
		return
	}
	first := start // EXISTS { (a), (b) } has no MATCH
	for at := start - 1; at >= 0 && at >= start-3; at-- {
		if word := p.toks[at]; word.kind == tKeyword && strings.EqualFold(word.text, "match") {
			first = at
			if at > 0 && p.toks[at-1].kind == tKeyword && strings.EqualFold(p.toks[at-1].text, "optional") {
				first--
			}
			break
		}
	}
	if p.matches == nil {
		p.matches = map[int]matchRead{}
	}
	// The parser can read a MATCH twice when it lies inside an expression.
	offset := p.toks[first].start
	p.matches[offset] = matchRead{offset: offset, tokens: p.toks[start:p.pos], patterns: patterns}
}

// CartesianProductWarnings returns a notification for each group of patterns
// in a MATCH that shares no variable with the first one. Cypher 25 reports only
// the first group of each MATCH. The version is that of a query that names none.
func CartesianProductWarnings(query *Query, version string) []any {
	if query == nil {
		return nil
	}
	if query.CypherVersion != "" {
		version = query.CypherVersion
	}
	cypher25 := version == "25"
	reads := make([]matchRead, 0, len(query.matches))
	for _, read := range query.matches {
		reads = append(reads, read)
	}
	slices.SortFunc(reads, func(a, b matchRead) int { return cmp.Compare(a.offset, b.offset) })
	var warnings []any
	for _, read := range reads {
		groups := connectedPatterns(read.patterns, cypher25)[1:]
		if cypher25 && len(groups) > 1 {
			groups = groups[:1]
		}
		for _, variables := range groups {
			warnings = append(warnings, cartesianProductStatus(
				patternsText(query.text, read.tokens), variables, NotificationPosition(query.text, read.offset)))
		}
	}
	return warnings
}

// connectedPatterns returns the variables of each group of patterns that are
// connected by a variable, in the order of the query. Relationship variables
// count only in Cypher 25.
func connectedPatterns(patterns []Pattern, relationships bool) [][]string {
	type group struct {
		first     int
		variables []string
	}
	var groups []group
	for index, pattern := range patterns {
		joined := group{first: index, variables: patternElementVariables(pattern, relationships)}
		var others []group
		for _, other := range groups {
			if !slices.ContainsFunc(other.variables, func(name string) bool { return slices.Contains(joined.variables, name) }) {
				others = append(others, other)
				continue
			}
			joined.first = min(joined.first, other.first)
			for _, name := range joined.variables {
				if !slices.Contains(other.variables, name) {
					other.variables = append(other.variables, name)
				}
			}
			joined.variables = other.variables
		}
		groups = append(others, joined)
	}
	slices.SortFunc(groups, func(a, b group) int { return cmp.Compare(a.first, b.first) })
	variables := make([][]string, len(groups))
	for index := range groups {
		variables[index] = groups[index].variables
	}
	return variables
}

// patternElementVariables returns the variables of the nodes, and those of the
// relationships if they are wanted.
func patternElementVariables(pattern Pattern, relationships bool) []string {
	var names []string
	add := func(more ...string) {
		for _, name := range more {
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	if pattern.Prefix != nil {
		add(patternElementVariables(*pattern.Prefix, relationships)...)
	}
	if pattern.Quantified != nil {
		add(patternElementVariables(pattern.Quantified.Pattern, relationships)...)
	}
	for _, element := range pattern.Elements {
		switch element := element.(type) {
		case NodeElem:
			add(element.Var)
		case RelElem:
			if relationships {
				add(element.Var)
			}
		}
	}
	return names
}

func cartesianProductStatus(patterns string, variables []string, position map[string]any) map[string]any {
	identifiers := "identifiers are"
	if len(variables) == 1 {
		identifiers = "identifier is"
	}
	return map[string]any{
		"gql_status": "03N90",
		"neo4j_code": "Neo.ClientNotification.Statement.CartesianProduct",
		"title":      "This query builds a cartesian product between disconnected patterns.",
		"description": "If a part of a query contains multiple disconnected patterns, this will build a cartesian product between all those parts. " +
			"This may produce a large amount of data and slow down query processing. While occasionally intended, it may often be possible to " +
			"reformulate the query that avoids the use of this cross product, perhaps by adding a relationship between the different parts or by " +
			"using OPTIONAL MATCH (" + identifiers + ": (" + strings.Join(variables, ", ") + "))",
		"status_description": "info: cartesian product. The disconnected pattern '" + patterns + "' builds a cartesian product. " +
			"A cartesian product may produce a large amount of data and slow down query processing.",
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "PERFORMANCE", "_severity": "INFORMATION", "_position": position,
		},
	}
}
