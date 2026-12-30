package cypher

import "fmt"

// legacyShortestPath gives the pattern inside shortestPath(...) or
// allShortestPaths(...) its path selector, or rejects it as Neo4j does.
func legacyShortestPath(function string, pattern Pattern) (Pattern, error) {
	if hasQuantifier(pattern) {
		return Pattern{}, fmt.Errorf("cypher: %s(...) contains quantified pattern. This is currently not supported.", function)
	}
	if len(pattern.Elements) != 3 {
		return Pattern{}, fmt.Errorf("cypher: %s(...) requires a pattern containing a single relationship", function)
	}
	relationship := pattern.Elements[1].(RelElem)
	switch {
	case relationship.VarLength && relationship.MinHops > 1:
		return Pattern{}, fmt.Errorf("cypher: %s(...) does not support a minimal length different from 0 or 1", function)
	case relationship.Where != nil:
		return Pattern{}, fmt.Errorf("cypher: Relationship pattern predicates are not supported for variable-length relationships.")
	case len(relationship.Props) > 0 || relationship.PropsMap != nil:
		return Pattern{}, fmt.Errorf("cypher: %s(...) contains properties. This is currently not supported.", function)
	}
	if !relationship.VarLength { // its variable is a list all the same
		relationship.VarLength, relationship.LegacyVarLength = true, true
		relationship.MinHops, relationship.MaxHops = 1, 1
	}
	pattern.Elements = []PatternElem{pattern.Elements[0], relationship, pattern.Elements[2]}
	pattern.ShortestPath, pattern.PathSelector, pattern.PathSelectorCount = function, "ANY_SHORTEST", 1
	if function == "allShortestPaths" {
		pattern.PathSelector = "ALL_SHORTEST"
	}
	return pattern, nil
}
