package cypher

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// uniqueSeekOperators has the operators that seek in an index, with their names
// for the index of a uniqueness or key constraint.
var uniqueSeekOperators = map[string]string{
	"NodeIndexSeek":                          "NodeUniqueIndexSeek",
	"NodeIndexSeekByRange":                   "NodeUniqueIndexSeekByRange",
	"DirectedRelationshipIndexSeek":          "DirectedRelationshipUniqueIndexSeek",
	"DirectedRelationshipIndexSeekByRange":   "DirectedRelationshipUniqueIndexSeekByRange",
	"UndirectedRelationshipIndexSeek":        "UndirectedRelationshipUniqueIndexSeek",
	"UndirectedRelationshipIndexSeekByRange": "UndirectedRelationshipUniqueIndexSeekByRange",
}

// nameUniqueIndexSeeks gives the operators of a finished plan that seek in the
// index of a constraint the names that Neo4j has for them.
func nameUniqueIndexSeeks(plan map[string]any, catalog *graph.IndexCatalog) {
	if plan == nil || catalog == nil {
		return
	}
	operator, _ := plan["operatorType"].(string)
	if name, seeks := uniqueSeekOperators[operator]; seeks {
		arguments, _ := plan["args"].(map[string]any)
		if details, _ := arguments["Details"].(string); seeksUniqueIndex(details, catalog) {
			plan["operatorType"] = name
		}
	}
	children, _ := plan["children"].([]any)
	for _, child := range children {
		child, _ := child.(map[string]any)
		nameUniqueIndexSeeks(child, catalog)
	}
}

// seeksUniqueIndex reads the index from the details of a seek, which have either
// its name at the end or "RANGE INDEX a:Label(property) WHERE".
func seeksUniqueIndex(details string, catalog *graph.IndexCatalog) bool {
	if _, name, named := strings.Cut(details, " range index "); named {
		index, exists := catalog.PropertyIndexNamed(name)
		return exists && index.Unique
	}
	described, _, _ := strings.Cut(strings.TrimPrefix(details, "RANGE INDEX "), " WHERE ")
	_, schema, _ := strings.Cut(described, ":")
	token, property, _ := strings.Cut(strings.TrimSuffix(schema, ")"), "(")
	for _, entityType := range []string{"NODE", "RELATIONSHIP"} {
		if index, exists := catalog.FindPropertyIndexByHint(entityType, token, []string{property}, "RANGE"); exists {
			return index.Unique
		}
	}
	return false
}
