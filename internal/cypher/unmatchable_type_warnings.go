package cypher

import (
	"maps"
	"slices"
)

// readTypeExpression keeps a type expression that no relationship has. Its
// tokens are those from start to p.pos.
func (p *parser) readTypeExpression(start int, expression LabelExpr) {
	if p.unmatchable == nil || typeCanMatch(expression) {
		return
	}
	tokens := p.toks[start:p.pos]
	for tokens[0].kind == tLParen && closingParenthesis(tokens) == len(tokens)-1 {
		tokens = tokens[1 : len(tokens)-1]
	}
	operator := map[string]tokKind{"or": tPipe, "and": tAmp}[expression.Op]
	at, depth := tokens[0].start, 0
	for _, token := range tokens {
		switch token.kind {
		case tLParen:
			depth++
		case tRParen:
			depth--
		case operator:
			if depth == 0 {
				at = token.start
			}
		}
	}
	p.unmatchable[at] = expression
}

// closingParenthesis returns the place of the one that belongs to the first token.
func closingParenthesis(tokens []token) int {
	depth := 0
	return slices.IndexFunc(tokens, func(t token) bool {
		switch t.kind {
		case tLParen:
			depth++
		case tRParen:
			depth--
		}
		return depth == 0
	})
}

// typeCanMatch tells whether a relationship, which has one type, can have the
// types of an expression: one of its names or another one.
func typeCanMatch(expression LabelExpr) bool {
	names := map[string]bool{"": true}
	dynamic := false
	var read func(LabelExpr)
	read = func(part LabelExpr) {
		names[part.Name] = true
		dynamic = dynamic || part.Op == "dynamic"
		for _, operand := range []*LabelExpr{part.Left, part.Right} {
			if operand != nil {
				read(*operand)
			}
		}
	}
	read(expression)
	var has func(LabelExpr, string) bool
	has = func(part LabelExpr, name string) bool {
		switch part.Op {
		case "name":
			return part.Name == name
		case "not":
			return !has(*part.Left, name)
		case "and":
			return has(*part.Left, name) && has(*part.Right, name)
		case "or":
			return has(*part.Left, name) || has(*part.Right, name)
		}
		return true
	}
	for name := range names {
		if has(expression, name) {
			return true
		}
	}
	return dynamic
}

// UnmatchableTypeWarnings returns a notification for each type expression that
// no relationship can have, as :A&B.
func UnmatchableTypeWarnings(query *Query) []any {
	if query == nil {
		return nil
	}
	var warnings []any
	for _, offset := range slices.Sorted(maps.Keys(query.unmatchable)) {
		text := labelText(query.unmatchable[offset])
		warnings = append(warnings, map[string]any{
			"gql_status": "01N61",
			"neo4j_code": "Neo.ClientNotification.Statement.UnsatisfiableRelationshipTypeExpression",
			"title":      "The query contains a relationship type expression that cannot be satisfied.",
			"description": "Relationship type expression cannot possibly be satisfied. (`" + text +
				"` can never be satisfied by any relationship. Relationships must have exactly one relationship type.)",
			"status_description": "warn: unsatisfiable relationship type expression. The expression '" + text +
				"' cannot be satisfied because relationships must have exactly one type.",
			"diagnostic_record": map[string]any{
				"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
				"_classification": "GENERIC", "_severity": "WARNING", "_position": NotificationPosition(query.text, offset),
			},
		})
	}
	return warnings
}
