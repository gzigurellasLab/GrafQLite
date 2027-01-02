package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// text returns the hint as Neo4j writes it.
func (h PlannerHint) text() string {
	if h.Kind == "JOIN" {
		names := make([]string, len(h.JoinVars))
		for i, name := range h.JoinVars {
			names[i] = neo4jQuoteIdentifier(name)
		}
		return "USING JOIN ON " + strings.Join(names, ", ")
	}
	text := "USING "
	if h.IndexType != "" {
		text += h.IndexType + " "
	}
	text += h.Kind
	if h.Seek {
		text += " SEEK"
	}
	text += " " + neo4jQuoteIdentifier(h.Variable) + ":" + neo4jQuoteIdentifier(h.Token)
	if h.Kind == "INDEX" {
		properties := make([]string, len(h.Properties))
		for i, property := range h.Properties {
			properties[i] = neo4jQuoteIdentifier(property)
		}
		text += "(" + strings.Join(properties, ",") + ")"
	}
	return text
}

// hintedElement has what a MATCH requires of the node or relationship of a
// hint.
type hintedElement struct {
	variable     string
	relationship bool
	names        []string // labels or types
	properties   []string
}

func hintedElementIn(match MatchClause, variable string) hintedElement {
	element := hintedElement{variable: variable}
	element.readPatterns(match.Patterns)
	element.readPredicate(match.Where, false)
	return element
}

func (h *hintedElement) addName(name string) {
	if !slices.Contains(h.names, name) {
		h.names = append(h.names, name)
	}
}

func (h *hintedElement) addProperty(name string) {
	if !slices.Contains(h.properties, name) {
		h.properties = append(h.properties, name)
	}
}

func (h *hintedElement) readPatterns(patterns []Pattern) {
	for _, pattern := range patterns {
		if pattern.Prefix != nil {
			h.readPatterns([]Pattern{*pattern.Prefix})
		}
		for _, element := range pattern.Elements {
			var properties map[string]Expr
			switch value := element.(type) {
			case NodeElem:
				if value.Var == h.variable {
					properties = value.Props
					for _, label := range value.Labels {
						h.addName(label)
					}
					h.readLabels(value.LabelExpr)
				}
				h.readPredicate(value.Where, false)
			case RelElem:
				if value.Var == h.variable {
					h.relationship = true
					properties = value.Props
					for _, relationshipType := range value.Types {
						h.addName(relationshipType)
					}
				}
				h.readPredicate(value.Where, false)
			}
			for _, property := range slices.Sorted(maps.Keys(properties)) {
				h.addProperty(property)
			}
		}
		h.readPredicate(pattern.Where, false)
		if pattern.Quantified != nil {
			h.readPatterns([]Pattern{pattern.Quantified.Pattern})
			h.readPredicate(pattern.Quantified.Where, false)
		}
	}
}

func (h *hintedElement) readLabels(expression *LabelExpr) {
	switch {
	case expression == nil:
	case expression.Op == "name":
		h.addName(expression.Name)
	case expression.Op == "and" || expression.Op == "or":
		h.readLabels(expression.Left)
		h.readLabels(expression.Right)
	}
}

func (h *hintedElement) isVariable(expression Expr) bool {
	variable, ok := expression.(VarExpr)
	return ok && variable.Name == h.variable
}

// readProperty adds the property if the expression is one of the element.
func (h *hintedElement) readProperty(expression Expr) {
	if property, ok := expression.(PropExpr); ok && h.isVariable(property.Target) {
		h.addProperty(property.Key)
	}
}

// readPredicate finds the labels and properties in the parts of a predicate
// that an index can answer.
func (h *hintedElement) readPredicate(predicate Expr, negated bool) {
	switch value := predicate.(type) {
	case HasLabelExpr:
		if value.Var == h.variable && !negated {
			for _, label := range value.Labels {
				h.addName(label)
			}
		}
	case LabeledExpr:
		if h.isVariable(value.Value) && value.Not == negated {
			h.readLabels(&value.Expr)
		}
	case UnExpr:
		if value.Op == "NOT" {
			h.readPredicate(value.X, !negated)
		}
	case TypePredicate:
		if !value.Not && !negated && value.Type.rejectsNull() {
			h.readProperty(value.Value)
		}
	case CallExpr:
		if strings.EqualFold(value.Name, "point.withinBBox") && len(value.Args) != 0 {
			h.readProperty(value.Args[0])
		}
	case BinExpr:
		switch value.Op {
		case "AND", "OR":
			h.readPredicate(value.L, negated)
			h.readPredicate(value.R, negated)
		case "=", "<", "<=", ">", ">=":
			for _, side := range []Expr{value.L, value.R} {
				h.readProperty(side)
				if call, ok := side.(CallExpr); ok && strings.EqualFold(call.Name, "point.distance") {
					for _, argument := range call.Args {
						h.readProperty(argument)
					}
				}
			}
			// 1 < n.x < 3 has another comparison on its left side.
			if chained, ok := value.L.(BinExpr); ok {
				h.readPredicate(chained, negated)
			}
		case "IN", "STARTS WITH", "ENDS WITH", "CONTAINS", "IS NORMALIZED":
			h.readProperty(value.L)
		case "IS NOT NULL":
			if !negated {
				h.readProperty(value.L)
			}
		case "IS NULL":
			if negated {
				h.readProperty(value.L)
			}
		}
	}
}

// checkHints finds the hints of a MATCH that no index could fulfil, because the
// MATCH does not have the label or the properties. An index that does not exist
// is no error, see missingHintedIndexStatuses.
func checkHints(s *semScope, match MatchClause) error {
	for _, hint := range match.PlannerHints {
		for i, variable := range hint.JoinVars {
			if !s.has(variable) {
				return notDefinedAt(hint.joinVarsAt[i], variable)
			}
		}
		if hint.Kind == "JOIN" {
			continue
		}
		if !s.has(hint.Variable) {
			return notDefinedAt(hint.variableAt, hint.Variable)
		}
		if err := checkHint(hintedElementIn(match, hint.Variable), hint); err != nil {
			return err
		}
	}
	return nil
}

func notDefinedAt(at sourceOffset, variable string) error {
	return errorAt(at, "42N62", []any{variable}, fmt.Sprintf("Variable `%s` not defined", variable))
}

func checkHint(element hintedElement, hint PlannerHint) error {
	kind, name, function := "node", "label", "labels()"
	if element.relationship {
		kind, name, function = "relationship", "relationship type", "type()"
	}
	use := "index hint"
	if hint.Kind == "SCAN" {
		use = name + " scan hint"
	}
	fail := func(needed, found, note string) error {
		message := fmt.Sprintf("Cannot use %s `%s` in this context: Must use %s, that the hint is referring to, on the %s `%s` "+
			"either in the pattern or in supported predicates in `WHERE` (either directly or as part of a top-level `AND` or `OR`), but %s found. "+
			"%s must be specified on a non-optional %s.", use, hint.text(), needed, kind, hint.Variable, found, note, kind)
		return &placedError{
			place: place{offset: int(hint.at) - 1}, message: message, status: "42N76", statusArgs: []any{hint.text()},
			code: "42N77", args: []any{hint.text(), strings.ToUpper(kind), hint.Variable},
		}
	}
	found := func(names []string, one, many string) string {
		if len(names) == 1 {
			return "only " + one + "`" + names[0] + "` was"
		}
		return "only " + many + "`" + strings.Join(names, "`, `") + "` were"
	}
	if !slices.Contains(element.names, hint.Token) {
		names := "no " + name + " was"
		if len(element.names) != 0 {
			names = found(element.names, "the "+name+" ", "the "+name+"s ")
		}
		return fail(name+" `"+hint.Token+"`", names, fmt.Sprintf("Predicates must include the %s literal `%s`. That is, the function `%s` is not compatible with indexes. Note that %s `%s`",
			name, hint.Token, function, name, hint.Token))
	}
	if !slices.ContainsFunc(hint.Properties, func(property string) bool { return !slices.Contains(element.properties, property) }) {
		return nil
	}
	needed := "the property `" + hint.Properties[0] + "`"
	if len(hint.Properties) > 1 {
		needed = "the properties `" + strings.Join(hint.Properties, "`, `") + "`"
	}
	properties := "none was"
	if len(element.properties) != 0 {
		properties = found(element.properties, "", "")
	}
	return fail(needed, properties, "Supported predicates are: equality comparison, inequality (range) comparison, `STARTS WITH`, `IN` condition or checking property existence. "+
		"The comparison cannot be performed between two property values. Note that "+needed)
}
