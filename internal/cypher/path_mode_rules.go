package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// checkPathModes rejects what match modes and path modes do not allow.
func checkPathModes(match MatchClause) error {
	for _, pattern := range match.Patterns {
		if match.RepeatableElements && hasRelationship(pattern, isUnbounded) {
			at := pattern.nodeAt
			if pattern.PathVar != "" {
				at = pattern.at
			}
			const message = "The quantified path pattern may yield an infinite number of rows under match mode 'REPEATABLE ELEMENTS'. Add an upper bound to the quantified path pattern."
			return errorAt(at, "42N53", nil, message)
		}
	}
	for _, pattern := range match.Patterns {
		var found RelElem
		if pattern.PathMode != "" && hasRelationship(pattern, func(relationship RelElem) bool {
			found = relationship
			return relationship.LegacyVarLength
		}) {
			return errorAt(found.at, "51N26", []any{"Using explicit path modes on a pattern containing a variable-length relationship", "`" + pattern.PathMode + "` on variable-length relationships"},
				fmt.Sprintf("Using a variable-length relationship such as `%s` together with explicit path mode `%s` is not available.", variableLengthText(found), pattern.PathMode))
		}
	}
	return nil
}

func isUnbounded(relationship RelElem) bool {
	return relationship.VarLength && relationship.MaxHops < 0
}

// hasRelationship reports whether the condition holds for a relationship of the
// pattern. A repeated part counts as a relationship without other contents.
func hasRelationship(pattern Pattern, holds func(RelElem) bool) bool {
	if pattern.Prefix != nil && hasRelationship(*pattern.Prefix, holds) {
		return true
	}
	if part := pattern.Quantified; part != nil && (holds(RelElem{VarLength: true, MinHops: part.Min, MaxHops: part.Max}) || hasRelationship(part.Pattern, holds)) {
		return true
	}
	for _, element := range pattern.Elements {
		if relationship, ok := element.(RelElem); ok && holds(relationship) {
			return true
		}
	}
	return false
}

// variableLengthText writes a relationship such as -[r:R*1..3 {since: 1}]->.
func variableLengthText(relationship RelElem) string {
	length := "*"
	if relationship.MinHops >= 0 {
		length += fmt.Sprint(relationship.MinHops)
	}
	if relationship.MinHops >= 0 || relationship.MaxHops >= 0 {
		length += ".."
	}
	if relationship.MaxHops >= 0 {
		length += fmt.Sprint(relationship.MaxHops)
	}
	types := make([]string, len(relationship.Types))
	for i, name := range relationship.Types {
		types[i] = neo4jQuoteIdentifier(name)
	}
	text := strings.Join(types, "|")
	if expression, ok := relTypeExpression(relationship); ok {
		text = labelExprText(expression)
	}
	if text != "" {
		text = ":" + text
	}
	if relationship.Var != "" {
		text = neo4jQuoteIdentifier(relationship.Var) + text
	}
	text += length
	if len(relationship.Props) != 0 {
		var properties []string
		for _, name := range slices.Sorted(maps.Keys(relationship.Props)) {
			properties = append(properties, neo4jQuoteIdentifier(name)+": "+filterText(relationship.Props[name]))
		}
		text += " {" + strings.Join(properties, ", ") + "}"
	}
	switch relationship.Dir {
	case DirIncoming:
		return "<-[" + text + "]-"
	case DirEither:
		return "-[" + text + "]-"
	}
	return "-[" + text + "]->"
}
