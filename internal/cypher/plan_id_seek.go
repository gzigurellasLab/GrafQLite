package cypher

import (
	"slices"
	"strings"
)

// idSeek is a predicate on the identifier of a variable, with what the plan
// needs to show the operator that uses it.
type idSeek struct {
	variable  string
	predicate IDPredicate
	node      NodeElem
	path      *Pattern // of the relationship, if the variable is one
}

// showIDSeeks replaces the scans of a finished plan by the seeks that find the
// elements of a predicate on identifiers, as Neo4j names them.
func showIDSeeks(plan map[string]any, query *Query) {
	var seeks []idSeek
	collectIDSeeks(query, &seeks)
	if len(seeks) != 0 {
		showIDSeeksBelow(plan, seeks)
	}
}

func collectIDSeeks(query *Query, seeks *[]idSeek) {
	if query == nil {
		return
	}
	collectIDSeeksOfClauses(query.Clauses, seeks)
	collectIDSeeks(query.NextQuery, seeks)
	collectIDSeeks(query.UnionLeft, seeks)
	collectIDSeeks(query.Union, seeks)
}

func collectIDSeeksOfClauses(clauses []Clause, seeks *[]idSeek) {
	for i, clause := range clauses {
		switch clause := clause.(type) {
		case SubqueryClause:
			collectIDSeeksOfClauses(clause.Clauses, seeks)
		case UnionClause:
			collectIDSeeks(clause.Query, seeks)
		case MatchClause:
			predicates := matchIDPredicates(clauses, i)
			for _, pattern := range clause.Patterns {
				for _, element := range pattern.Elements {
					switch element := element.(type) {
					case NodeElem:
						if predicate, exists := predicates[element.Var]; exists {
							*seeks = append(*seeks, idSeek{variable: element.Var, predicate: predicate, node: element})
						}
					case RelElem:
						if predicate, exists := predicates[element.Var]; exists && seeksRelationshipByID(pattern) {
							*seeks = append(*seeks, idSeek{variable: element.Var, predicate: predicate, path: &pattern})
						}
					}
				}
			}
		}
	}
}

// showIDSeeksBelow looks for the filters that have a predicate on identifiers,
// and for the scan of its variable below them.
func showIDSeeksBelow(plan map[string]any, seeks []idSeek) {
	for _, child := range planChildren(plan) {
		showIDSeeksBelow(child, seeks)
	}
	for plan["operatorType"] == "Filter" {
		found := false
		for _, seek := range seeks {
			text := exprText(seek.predicate.Predicate)
			rest, has := withoutConjunct(planDetails(plan), text)
			if !has {
				continue
			}
			conditions, shown := seek.show(plan)
			if !shown {
				continue
			}
			if rest != "" {
				conditions = append(conditions, rest)
			}
			if len(conditions) == 0 {
				replacePlan(plan, planChildren(plan)[0])
			} else {
				setPlanDetails(plan, strings.Join(conditions, " AND "))
			}
			found = true
			break
		}
		if !found {
			return
		}
	}
}

// show replaces the scan below a plan, and returns the conditions of the
// pattern that the scan had checked.
func (s idSeek) show(plan map[string]any) ([]string, bool) {
	for _, child := range planChildren(plan) {
		if s.path == nil {
			if conditions, scans := s.scannedNode(child); scans {
				s.replace(child, "NodeBy", s.variable)
				return conditions, true
			}
		} else if conditions, reads := s.readRelationship(child); reads {
			direction, details := "Directed", s.pathText()
			if s.path.Elements[1].(RelElem).Dir == DirEither {
				direction = "Undirected"
			}
			child["children"] = []any{}
			s.replace(child, direction+"RelationshipBy", details)
			return conditions, true
		}
		if conditions, shown := s.show(child); shown {
			return conditions, true
		}
	}
	return nil, false
}

func (s idSeek) replace(plan map[string]any, prefix, target string) {
	name := "Id"
	if s.predicate.ElementID {
		name = "ElementId"
	}
	rows := 1.0
	if list, ok := s.predicate.Value.(ListExpr); ok && s.predicate.In {
		rows = float64(len(list.Elems))
	}
	plan["operatorType"] = prefix + name + "Seek"
	plan["estimatedRows"] = min(rows, max(planEstimatedRows(plan), 1))
	predicate := strings.TrimSuffix(strings.TrimPrefix(exprText(s.predicate.Predicate), "("), ")")
	setPlanDetails(plan, target+" WHERE "+strings.ReplaceAll(predicate, "elementid(", "elementId("))
}

func (s idSeek) scannedNode(plan map[string]any) ([]string, bool) {
	operator, _ := plan["operatorType"].(string)
	details := planDetails(plan)
	if !isNodeAccessOperator(operator) {
		return nil, false
	}
	if variable, _, _ := strings.Cut(strings.TrimPrefix(details, "RANGE INDEX "), ":"); variable != s.variable {
		return nil, false
	}
	return conditionsOfScan(s.node, operator, details), true
}

func conditionsOfScan(node NodeElem, operator, details string) []string {
	var conditions []string
	_, labels, labeled := strings.Cut(details, ":")
	if !strings.HasPrefix(operator, "NodeIndexSeek") {
		if labeled {
			conditions = append(conditions, node.Var+":"+labels)
		}
		return conditions
	}
	label, _, _ := strings.Cut(labels, "(")
	conditions = append(conditions, node.Var+":"+label)
	keys := make([]string, 0, len(node.Props))
	for key := range node.Props {
		if strings.Contains(details, key+" = ") {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		conditions = append(conditions, node.Var+"."+key+" = "+exprText(node.Props[key]))
	}
	return conditions
}

// readRelationship tells whether a plan gets the relationship from a scan of
// its own or from the one of its first node.
func (s idSeek) readRelationship(plan map[string]any) ([]string, bool) {
	operator, _ := plan["operatorType"].(string)
	relationship := s.path.Elements[1].(RelElem)
	if !strings.Contains(planDetails(plan), "["+s.variable) {
		return nil, false
	}
	var conditions []string
	if len(relationship.Types) != 0 {
		types := make([]string, len(relationship.Types))
		for i, name := range relationship.Types {
			types[i] = `"` + name + `"`
		}
		names := strings.Join(types, ", ")
		if len(types) > 1 {
			names = "[" + names + "]"
		}
		conditions = append(conditions, "type("+s.variable+") IN "+names)
	}
	if strings.Contains(operator, "Relationship") && strings.HasSuffix(operator, "Scan") {
		return conditions, len(planChildren(plan)) == 0
	}
	if operator != "Expand(All)" || len(planChildren(plan)) != 1 {
		return nil, false
	}
	input := planChildren(plan)[0]
	for input["operatorType"] == "Filter" {
		conditions = append(conditions, planDetails(input))
		input = planChildren(input)[0]
	}
	operator, _ = input["operatorType"].(string)
	if !isNodeAccessOperator(operator) || len(planChildren(input)) != 0 {
		return nil, false
	}
	return append(conditions, conditionsOfScan(s.path.Elements[0].(NodeElem), operator, planDetails(input))...), true
}

func (s idSeek) pathText() string {
	arrows := map[Direction][2]string{DirOutgoing: {"-", "->"}, DirIncoming: {"<-", "-"}, DirEither: {"-", "-"}}
	arrow := arrows[s.path.Elements[1].(RelElem).Dir]
	return "(" + s.path.Elements[0].(NodeElem).Var + ")" + arrow[0] + "[" + s.variable + "]" + arrow[1] + "(" + s.path.Elements[2].(NodeElem).Var + ")"
}

// withoutConjunct removes a predicate from the text of a filter.
func withoutConjunct(details, predicate string) (string, bool) {
	inner := strings.TrimSuffix(strings.TrimPrefix(predicate, "("), ")")
	for _, text := range []string{"(" + predicate + ")", predicate, inner} {
		if details == text {
			return "", true
		}
		if rest, found := strings.CutPrefix(details, text+" AND "); found {
			return rest, true
		}
		if rest, found := strings.CutSuffix(details, " AND "+text); found {
			return rest, true
		}
		if before, after, found := strings.Cut(details, " AND "+text+" AND "); found {
			return before + " AND " + after, true
		}
	}
	return "", false
}

func planChildren(plan map[string]any) []map[string]any {
	values, _ := plan["children"].([]any)
	children := make([]map[string]any, 0, len(values))
	for _, value := range values {
		if child, ok := value.(map[string]any); ok {
			children = append(children, child)
		}
	}
	return children
}

func planDetails(plan map[string]any) string {
	arguments, _ := plan["args"].(map[string]any)
	details, _ := arguments["Details"].(string)
	return details
}

func setPlanDetails(plan map[string]any, details string) {
	arguments, _ := plan["args"].(map[string]any)
	if arguments == nil {
		arguments = map[string]any{}
		plan["args"] = arguments
	}
	arguments["Details"] = details
	if _, exists := arguments["EstimatedRows"]; exists {
		arguments["EstimatedRows"] = planEstimatedRows(plan)
	}
}

func replacePlan(plan, by map[string]any) {
	clear(plan)
	for key, value := range by {
		plan[key] = value
	}
}
