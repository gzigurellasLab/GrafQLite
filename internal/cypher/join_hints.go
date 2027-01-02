package cypher

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// A JOIN hint asks for a join of two parts of a pattern on some of its nodes.
// Each part must have a relationship, be in one piece, and end at all of these
// nodes. Only a pattern of one relationship has another way: to join its plain
// node with the relationship. All MATCHes between two clauses such as WITH form
// one pattern. An OPTIONAL MATCH has its own, and it can also be joined as a
// whole with what is before it.

// joinedPattern is a pattern while markImpossibleJoins reads its clauses.
type joinedPattern struct {
	given         []string       // the variables of the clauses before the pattern
	relationships [][2]string    // the nodes of each
	nodes         int            // all until now
	hints         []*PlannerHint // for joins
	unknown       bool           // a part of it is not of plain relationships
	optionals     bool           // there was an OPTIONAL MATCH
}

// mostJoinedRelationships is the size up to which impossible tries all parts.
const mostJoinedRelationships = 10

// markImpossibleJoins finds the JOIN hints that no plan can fulfil.
func markImpossibleJoins(q *Query) {
	for ; q != nil; q = q.NextQuery {
		markImpossibleJoins(q.UnionLeft)
		markImpossibleJoins(q.Union)
		markImpossibleJoinsIn(q.Clauses, nil)
	}
}

func markImpossibleJoinsIn(clauses []Clause, bound []string) {
	pattern := joinedPattern{given: bound}
	end := func() {
		for _, hint := range pattern.hints {
			hint.impossible = pattern.impossible(hint.JoinVars)
		}
		pattern = joinedPattern{given: bound}
	}
	for _, clause := range clauses {
		switch clause := clause.(type) {
		case MatchClause:
			if clause.Optional {
				markImpossibleJoinsOfOptional(pattern.given, clause, bound)
				pattern.optionals = true
				break
			}
			if pattern.optionals {
				end()
			}
			pattern.add(clause)
		case WithClause:
			if !onlyPassesOn(clause.Projection) {
				end()
				bound = columnsAfter(bound, clause)
				pattern.given = bound
				continue
			}
		case SubqueryClause:
			end()
			imported := clause.Scope
			if clause.HasScopeClause && clause.Scope == nil {
				imported = bound
			}
			inner := clause.Clauses
			if !clause.HasScopeClause && len(inner) != 0 {
				if with, ok := inner[0].(WithClause); ok {
					imported = columnsAfter(nil, with)
					inner = inner[1:]
				}
			}
			markImpossibleJoinsIn(inner, imported)
			bound = columnsAfter(bound, clause)
			pattern.given = bound
			continue
		case WhereClause, FilterClause:
		case UnionClause:
			for _, part := range clause.Parts() {
				markImpossibleJoinsIn([]Clause{part}, bound)
			}
		default:
			end()
			bound = columnsAfter(bound, clause)
			pattern.given = bound
			continue
		}
		bound = columnsAfter(bound, clause)
	}
	end()
}

// markImpossibleJoinsOfOptional does it for an OPTIONAL MATCH. It can be joined
// with what is before it, unless it has a node from before the last WITH.
func markImpossibleJoinsOfOptional(given []string, clause MatchClause, bound []string) {
	shared := slices.DeleteFunc(matchBoundVars(nil, clause.Patterns), func(variable string) bool { return !slices.Contains(bound, variable) })
	depends := slices.ContainsFunc(shared, func(variable string) bool { return slices.Contains(given, variable) })
	optional := joinedPattern{}
	if depends {
		optional.given = bound
	}
	optional.add(clause)
	for _, hint := range optional.hints {
		joinsAll := !depends && !slices.ContainsFunc(hint.JoinVars, func(variable string) bool { return !slices.Contains(shared, variable) })
		hint.impossible = !joinsAll && optional.impossible(hint.JoinVars)
	}
}

// onlyPassesOn reports whether a WITH has nothing but variables and a WHERE.
func onlyPassesOn(with Projection) bool {
	if with.Distinct || with.GroupBySet || with.Order != nil || with.Skip != nil || with.Limit != nil {
		return false
	}
	return !slices.ContainsFunc(with.Items, func(item ReturnItem) bool {
		variable, ok := item.Expr.(VarExpr)
		return !ok || item.Alias != "" && item.Alias != variable.Name
	})
}

func (p *joinedPattern) add(clause MatchClause) {
	for i := range clause.PlannerHints {
		if hint := &clause.PlannerHints[i]; hint.Kind == "JOIN" {
			p.hints = append(p.hints, hint)
		}
	}
	for _, pattern := range clause.Patterns {
		if pattern.Quantified != nil || pattern.Prefix != nil || pattern.ShortestPath != "" || pattern.PathSelector != "" {
			p.unknown = true
			return
		}
		before := ""
		for _, element := range pattern.Elements {
			node, ok := element.(NodeElem)
			if !ok {
				continue
			}
			p.nodes++
			name := cmp.Or(node.Var, fmt.Sprint(p.nodes)) // no variable is a number
			if before != "" {
				p.relationships = append(p.relationships, [2]string{before, name})
			}
			before = name
		}
	}
}

func (p *joinedPattern) impossible(variables []string) bool {
	var connected [][2]string
	if len(variables) != 0 {
		connected = piece(p.relationships, variables[0])
	}
	if p.unknown || len(connected) > mostJoinedRelationships {
		return false // not known
	}
	if len(connected) == 1 {
		from, to := connected[0][0], connected[0][1]
		return len(variables) != 1 || from == to || slices.Contains(p.given, from) || slices.Contains(p.given, to)
	}
	for _, variable := range variables {
		if slices.Contains(p.given, variable) {
			return true
		}
	}
	for choice := 1; choice < 1<<len(connected)-1; choice++ {
		var parts [2][][2]string
		for i, relationship := range connected {
			part := choice >> i & 1
			parts[part] = append(parts[part], relationship)
		}
		if inOnePiece(parts[0], variables) && inOnePiece(parts[1], variables) {
			return false
		}
	}
	return true
}

// inOnePiece reports whether relationships are connected, and have the nodes.
func inOnePiece(relationships [][2]string, nodes []string) bool {
	if len(piece(relationships, relationships[0][0])) != len(relationships) {
		return false
	}
	return !slices.ContainsFunc(nodes, func(node string) bool {
		return !slices.ContainsFunc(relationships, func(ends [2]string) bool { return ends[0] == node || ends[1] == node })
	})
}

// piece returns the relationships that are connected with a node.
func piece(relationships [][2]string, node string) [][2]string {
	reached := map[string]bool{node: true}
	var found [][2]string
	for rest := relationships; ; {
		var later [][2]string
		for _, ends := range rest {
			if reached[ends[0]] || reached[ends[1]] {
				reached[ends[0]], reached[ends[1]] = true, true
				found = append(found, ends)
			} else {
				later = append(later, ends)
			}
		}
		if len(later) == len(rest) {
			return found
		}
		rest = later
	}
}

func impossibleJoinStatus(hint PlannerHint) map[string]any {
	keys := "identifier is: "
	if len(hint.JoinVars) != 1 {
		keys = "identifiers are: "
	}
	return map[string]any{
		"gql_status": "01N30",
		"neo4j_code": "Neo.ClientNotification.Statement.JoinHintUnfulfillableWarning",
		"title":      "The database was unable to plan a hinted join.",
		"description": "The hinted join was not planned. This could happen because no generated plan contained the join key, " +
			"please try using a different join key or restructure your query. (hinted join key " + keys + strings.Join(hint.JoinVars, ", ") + ")",
		"status_description": "warn: join hint unfulfillable. Unable to create a plan with 'JOIN ON `" + strings.Join(hint.JoinVars, "`, `") +
			"`'. Try to change the join key(s) or restructure your query.",
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "HINT", "_severity": "WARNING",
		},
	}
}
