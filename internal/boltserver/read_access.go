package boltserver

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// To a user, entities and properties without a read privilege do not exist.
// They are no reason to refuse a query.

// accessRule is a privilege to find entities or to read properties.
type accessRule struct {
	Privilege
	predicate, patternProperties, path *cypher.Query
	ofEndpoints                        bool // the rule of a relationship, for its nodes
}

type accessRules struct {
	rules  []accessRule // the denied before the granted
	params cypher.Params
}

// accessRules returns the privileges of a user on a graph for an action, TRAVERSE
// or READ.
func (s *Server) accessRules(cs *connState, graphName, action string, params cypher.Params) (accessRules, error) {
	s.usersMu.RLock()
	homeGraph := s.homeGraphLocked(cs.principal)
	tags := s.ruleTagsLocked(cs.principal)
	var privileges []Privilege
	for _, role := range withPublicRole(cs.roles) {
		privileges = append(privileges, s.privilegesOf(role)...)
	}
	s.usersMu.RUnlock()

	result := accessRules{params: maps.Clone(params)}
	if result.params == nil {
		result.params = cypher.Params{}
	}
	delete(result.params, cypher.EntityAccessFilterParam)
	delete(result.params, cypher.EntityPropertyAccessFilterParam)
	result.params[cypher.CypherVersionParam] = "25" // of the rules, not of the query
	for _, privilege := range privileges {
		if privilege.Scope != "GRAPH" || !privilegeActionCovers(privilege.Action, action) ||
			!privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph) {
			continue
		}
		if action == "TRAVERSE" && privilege.Effect == "DENY" && !isForAll(privilege.Properties) {
			continue // DENY MATCH {name} only hides the property
		}
		rule, err := newAccessRule(privilege.ruleFor(tags))
		if err != nil {
			return result, err
		}
		result.rules = append(result.rules, rule)
		if rule.EntityKind == "RELATIONSHIP" && (rule.StartVariable != "" || rule.EndVariable != "" || len(rule.StartLabels) > 0 || len(rule.EndLabels) > 0) {
			rule.EntityKind, rule.Elements, rule.ofEndpoints = "NODE", nil, true
			result.rules = append(result.rules, rule)
		}
	}
	slices.SortStableFunc(result.rules, func(a, b accessRule) int { return cmp.Compare(a.Effect, b.Effect) })
	return result, nil
}

func withPublicRole(roles []string) []string {
	if slices.ContainsFunc(roles, isPublicRole) {
		return roles
	}
	return append(slices.Clone(roles), "public")
}

func newAccessRule(privilege Privilege) (accessRule, error) {
	rule := accessRule{Privilege: privilege}
	var err error
	if privilege.Predicate != "" {
		if rule.predicate, err = cypher.Parse("RETURN (" + privilege.Predicate + ") AS __gql_allowed"); err != nil {
			return rule, fmt.Errorf("invalid stored privilege predicate: %w", err)
		}
	}
	if privilege.PatternProperties != "" {
		if rule.patternProperties, err = cypher.Parse("RETURN {" + privilege.PatternProperties + "} AS __gql_properties"); err != nil {
			return rule, fmt.Errorf("invalid stored privilege pattern properties: %w", err)
		}
	}
	rule.path, err = compilePrivilegePath(privilege)
	return rule, err
}

func isForAll(names []string) bool { return len(names) == 0 || slices.Contains(names, "*") }

func (r accessRule) isOfKind(kind string) bool {
	return r.EntityKind == "" || r.EntityKind == "ELEMENT" || strings.EqualFold(r.EntityKind, kind)
}

// allowEverything reports whether no entity needs a check.
func (r accessRules) allowEverything() bool {
	grants := func(kind string) bool {
		return slices.ContainsFunc(r.rules, func(rule accessRule) bool {
			return rule.isOfKind(kind) && isForAll(rule.Elements) && isForAll(rule.Properties) && !rule.hasScopedGraphSelector() && !rule.ofEndpoints
		})
	}
	return !slices.ContainsFunc(r.rules, func(rule accessRule) bool { return rule.Effect == "DENY" }) && grants("NODE") && grants("RELATIONSHIP")
}

// allow reports whether the rules grant access to an entity, or to its property
// if the name is not empty, and do not deny it.
func (r accessRules) allow(kind string, entity any, property string, g *graph.Graph) (bool, error) {
	var labels []string
	switch value := entity.(type) {
	case *graph.Node:
		labels = value.Labels
	case *graph.Relationship:
		labels = []string{value.Type}
	default:
		return true, nil
	}
	for _, rule := range r.rules {
		if !rule.isOfKind(kind) || property != "" && !isForAll(rule.Properties) && !slices.Contains(rule.Properties, property) {
			continue
		}
		if !isForAll(rule.Elements) && !slices.ContainsFunc(labels, func(label string) bool { return slices.Contains(rule.Elements, label) }) {
			continue
		}
		if applies, err := rule.appliesTo(entity, g, r.params); err != nil {
			return false, err
		} else if applies {
			return rule.Effect == "GRANT", nil
		}
	}
	return false, nil
}

// appliesTo checks the pattern and the condition of a rule.
func (r accessRule) appliesTo(entity any, g *graph.Graph, params cypher.Params) (bool, error) {
	var bindings map[string]any
	var matches bool
	var err error
	switch {
	case r.path != nil:
		bindings, matches, err = privilegePathEntityBindings(g, entity, r.path, r.PathBindings, r.predicate, params)
	case r.ofEndpoints:
		bindings, matches = privilegeEndpointNodeBindings(g, entity, r.PredicateVariable, r.StartVariable, r.StartLabels, r.EndVariable, r.EndLabels, r.PatternDirection)
	default:
		bindings, matches = privilegeEntityBindings(g, entity, r.PredicateVariable, r.StartVariable, r.StartLabels, r.EndVariable, r.EndLabels, r.PatternDirection)
	}
	if err != nil || !matches {
		return false, err
	}
	evaluate := func(query *cypher.Query) (any, error) {
		result, err := cypher.ExecParamsFromRows(g, query, params, []map[string]any{bindings})
		if err != nil {
			return nil, fmt.Errorf("evaluate the condition of a privilege: %w", err)
		}
		if len(result.Rows) == 0 || len(result.Rows[0]) == 0 {
			return nil, nil
		}
		return result.Rows[0][0], nil
	}
	if r.patternProperties != nil {
		value, err := evaluate(r.patternProperties)
		if err != nil {
			return false, err
		}
		expected, _ := value.(map[string]any)
		actual := entityPropertyMap(entity)
		if len(expected) == 0 || actual == nil {
			return false, nil
		}
		for name, want := range expected {
			if have, exists := actual[name]; !exists || !reflect.DeepEqual(have, want) {
				return false, nil
			}
		}
	}
	if r.predicate == nil {
		return true, nil
	}
	if !privilegePredicateListMembershipApplies(r.predicate, bindings) {
		return false, nil
	}
	value, err := evaluate(r.predicate)
	return value == true, err
}

// entityAccessFilter returns what tells the entities that a user finds, or nil
// if the user finds all of them.
func (s *Server) entityAccessFilter(cs *connState, graphName string, params cypher.Params) (cypher.EntityAccessFilter, error) {
	rules, err := s.accessRules(cs, graphName, "TRAVERSE", params)
	if err != nil || rules.allowEverything() {
		return nil, err
	}
	return func(kind string, entity any, g *graph.Graph) (bool, error) {
		// A relationship is hidden together with its nodes, so that no path
		// leads through a hidden node.
		if relationship, ok := entity.(*graph.Relationship); ok && g != nil {
			for _, id := range []uint64{relationship.Start, relationship.End} {
				if node := g.Node(id); node != nil {
					if allowed, err := rules.allow("NODE", node, "", g); err != nil || !allowed {
						return false, err
					}
				}
			}
		}
		return rules.allow(kind, entity, "", g)
	}, nil
}

// entityPropertyAccessFilter does the same for properties. A query can read
// what it has written.
func (s *Server) entityPropertyAccessFilter(cs *connState, graphName string, params cypher.Params) (cypher.EntityPropertyAccessFilter, error) {
	rules, err := s.accessRules(cs, graphName, "READ", params)
	if err != nil || rules.allowEverything() {
		return nil, err
	}
	written, _ := params[cypher.EntityPropertyWriteTrackerParam].(*cypher.EntityPropertyWriteTracker)
	return func(kind string, entity any, property string, g *graph.Graph) (bool, error) {
		allowed, err := rules.allow(kind, entity, property, g)
		return allowed || err == nil && written.WasWritten(kind, entity, property), err
	}, nil
}
