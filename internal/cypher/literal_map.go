package cypher

import (
	"maps"
	"slices"
	"strings"
)

// literalEscapes keeps the text of a string on one line.
var literalEscapes = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`)

// LiteralText writes a value as a query would have it.
func LiteralText(value any) string {
	switch value := value.(type) {
	case string:
		return "'" + literalEscapes.Replace(value) + "'"
	case []any:
		items := make([]string, len(value))
		for i, item := range value {
			items[i] = LiteralText(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case map[string]any:
		return LiteralMap(value, LiteralText)
	}
	return literalEscapes.Replace(neo4jStringify(value))
}

// LiteralMap writes a map with the keys in order and the texts of its values.
func LiteralMap(values map[string]any, text func(any) string) string {
	entries := make([]string, 0, len(values))
	for _, key := range slices.Sorted(maps.Keys(values)) {
		entries = append(entries, literalEscapes.Replace(neo4jQuoteIdentifier(key))+": "+text(values[key]))
	}
	return "{" + strings.Join(entries, ", ") + "}"
}
