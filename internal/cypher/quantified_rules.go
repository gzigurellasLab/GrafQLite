package cypher

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// hasQuantifier reports whether a pattern has a part with +, * or {m,n} after
// it. The older form [r*1..2] is not one.
func hasQuantifier(pattern Pattern) bool {
	return len(quantifiedVariables(pattern)) != 0
}

// quantifiedVariables returns the variables of each quantified part of a
// pattern. The variables of one part are in one element of the result.
func quantifiedVariables(pattern Pattern) []map[string]bool {
	var parts []map[string]bool
	if pattern.Prefix != nil {
		parts = quantifiedVariables(*pattern.Prefix)
	}
	if pattern.Quantified != nil {
		part := map[string]bool{}
		for _, group := range quantifiedPatternGroups(pattern.Quantified.Pattern) {
			part[group.name] = true
		}
		parts = append(parts, part)
	}
	for _, element := range pattern.Elements {
		if relationship, ok := element.(RelElem); ok && relationship.VarLength && !relationship.LegacyVarLength {
			part := map[string]bool{}
			if relationship.Var != "" {
				part[relationship.Var] = true
			}
			parts = append(parts, part)
		}
	}
	return parts
}

// singleVariables adds the variables of a pattern outside its quantified parts.
func singleVariables(pattern Pattern, names map[string]bool) {
	if pattern.Prefix != nil {
		singleVariables(*pattern.Prefix, names)
	}
	names[pattern.PathVar] = true
	names[pattern.SubpathVar] = true
	for _, element := range pattern.Elements {
		switch value := element.(type) {
		case NodeElem:
			names[value.Var] = true
		case RelElem:
			if !value.VarLength || value.LegacyVarLength {
				names[value.Var] = true
			}
		}
	}
}

// checkQuantifiedVariables checks that each variable of a quantified pattern is
// new, and that nothing else in the clause uses its name.
func checkQuantifiedVariables(s *semScope, patterns []Pattern) error {
	outside := map[string]bool{}
	for _, pattern := range patterns {
		singleVariables(pattern, outside)
	}
	delete(outside, "")
	quantified := map[string]bool{}
	for _, pattern := range patterns {
		for _, part := range quantifiedVariables(pattern) {
			for name := range part {
				if s.has(name) || quantified[name] || outside[name] {
					return wrongVariable(name, useInGroup)
				}
				quantified[name] = true
			}
		}
	}
	return nil
}

// hasOneNode reports whether every match of a pattern has a node.
func hasOneNode(pattern Pattern) bool {
	return len(pattern.Elements) != 0 || pattern.Quantified != nil && pattern.Quantified.Min > 0 ||
		pattern.Prefix != nil && hasOneNode(*pattern.Prefix)
}

// declaresRelationship reports whether one of the elements is a relationship
// with the variable.
func declaresRelationship(elements []PatternElem, variable string) bool {
	return variable != "" && slices.ContainsFunc(elements, func(element PatternElem) bool {
		relationship, ok := element.(RelElem)
		return ok && relationship.Var == variable
	})
}

func declaresNode(elements []PatternElem, name string) bool {
	for _, element := range elements {
		if node, ok := element.(NodeElem); ok && name != "" && node.Var == name {
			return true
		}
	}
	return false
}

func sameElement(bound any, node *graph.Node) bool {
	previous, ok := bound.(*graph.Node)
	return ok && previous.ID == node.ID
}
