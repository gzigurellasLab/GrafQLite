package cypher

import (
	"cmp"
	"fmt"
	"slices"
)

// repeatedRelationship is a relationship variable that the patterns of one
// MATCH, or of one expression, have more than once.
type repeatedRelationship struct {
	name      string
	varLength bool
	offset    int     // of the first one
	tokens    []token // of the patterns
}

// readRepeatedRelationships keeps the relationship variables that are repeated
// in patterns, which are the tokens from start to p.pos.
func (p *parser) readRepeatedRelationships(start int, patterns ...Pattern) {
	if p.repeated == nil {
		return
	}
	tokens := p.toks[start:p.pos]
	seen := map[string]int{}
	for _, relationship := range relationshipsOf(patterns) {
		name := relationship.Var
		if seen[name]++; name == "" || seen[name] != 2 {
			continue
		}
		at := slices.IndexFunc(tokens, func(t token) bool { return t.kind == tLBracket })
		for at+1 < len(tokens) && (tokens[at].kind != tLBracket || tokens[at+1].text != name) {
			at++
		}
		// The parser can read a pattern twice, so the position is the key.
		offset := tokens[at+1].start
		p.repeated[offset] = repeatedRelationship{name: name, varLength: relationship.VarLength, offset: offset, tokens: tokens}
	}
}

func relationshipsOf(patterns []Pattern) []RelElem {
	var relationships []RelElem
	for _, pattern := range patterns {
		if pattern.Prefix != nil {
			relationships = append(relationships, relationshipsOf([]Pattern{*pattern.Prefix})...)
		}
		for _, element := range pattern.Elements {
			if relationship, ok := element.(RelElem); ok {
				relationships = append(relationships, relationship)
			}
		}
		if pattern.Quantified != nil {
			relationships = append(relationships, relationshipsOf([]Pattern{pattern.Quantified.Pattern})...)
		}
	}
	return relationships
}

// RepeatedRelationshipWarnings returns a notification for each relationship
// variable that a MATCH repeats, so that it finds nothing.
func RepeatedRelationshipWarnings(query *Query) []any {
	if query == nil {
		return nil
	}
	repeated := make([]repeatedRelationship, 0, len(query.repeated))
	for _, relationship := range query.repeated {
		repeated = append(repeated, relationship)
	}
	slices.SortFunc(repeated, func(a, b repeatedRelationship) int { return cmp.Compare(a.offset, b.offset) })
	var warnings []any
	for _, relationship := range repeated {
		const reason = "which leads to no results because relationships must not occur more than once in each result."
		description := fmt.Sprintf("A relationship is referenced more than once in the query, %s (Relationship `%s` was repeated)", reason, relationship.name)
		if relationship.varLength {
			description = fmt.Sprintf("A variable-length relationship variable is bound more than once, %s (the repeated variable-length relationship is: %s)", reason, relationship.name)
		}
		pattern := patternsText(query.text, relationship.tokens)
		warnings = append(warnings, map[string]any{
			"gql_status":         "01N63",
			"neo4j_code":         "Neo.ClientNotification.Statement.RepeatedRelationshipReference",
			"title":              "The query returns no results due to repeated references to a relationship.",
			"description":        description,
			"status_description": fmt.Sprintf("warn: repeated relationship pattern variable. `%s` is repeated in '%s', which leads to no results.", relationship.name, pattern),
			"diagnostic_record": map[string]any{
				"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
				"_classification": "GENERIC", "_severity": "WARNING", "_position": NotificationPosition(query.text, relationship.offset),
			},
		})
	}
	return warnings
}
