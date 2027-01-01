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
	for _, filter := range accessFilters {
		delete(result.params, filter)
	}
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

// allowsName reports whether the user may find entities with a label or type. A
// rule with a pattern or a condition allows it, but cannot deny it.
func (r accessRules) allowsName(kind, name string) bool {
	for _, rule := range r.rules {
		isConditional := rule.hasScopedGraphSelector() || rule.ofEndpoints
		if rule.isOfKind(kind) && (isForAll(rule.Elements) || slices.Contains(rule.Elements, name)) && (rule.Effect == "GRANT" || !isConditional) {
			return rule.Effect == "GRANT"
		}
	}
	return false
}

// allow reports whether the rules grant access to an entity, or to its property
// if the name is not empty, and do not deny it.
func (r accessRules) allow(kind string, entity any, property string, g *graph.Graph) (bool, error) {
	var labels []string
	isVirtual := false
	switch value := entity.(type) {
	case *graph.Node:
		labels, isVirtual = value.Labels, value.IsVirtual()
	case *graph.Relationship:
		labels, isVirtual = []string{value.Type}, value.IsVirtual()
	default:
		return true, nil
	}
	if isVirtual {
		return true, nil // the procedure that made it has checked the privileges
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

var accessFilters = []string{
	cypher.EntityAccessFilterParam, cypher.EntityPropertyAccessFilterParam, cypher.NameAccessFilterParam, cypher.WriteAccessFilterParam,
}

// setAccessFilters adds to the parameters of a query what the user may read
// and write in a graph. There is no filter for what is not restricted.
func (s *Server) setAccessFilters(cs *connState, graphName string, params cypher.Params) error {
	for _, filter := range accessFilters {
		delete(params, filter)
	}
	entities, err := s.accessRules(cs, graphName, "TRAVERSE", params)
	if err != nil {
		return err
	}
	properties, err := s.accessRules(cs, graphName, "READ", params)
	if err != nil {
		return err
	}
	if !entities.allowEverything() {
		params[cypher.EntityAccessFilterParam] = entities.entityFilter()
		params[cypher.NameAccessFilterParam] = cypher.NameAccessFilter(entities.allowsName)
	}
	if !properties.allowEverything() {
		written, _ := params[cypher.EntityPropertyWriteTrackerParam].(*cypher.EntityPropertyWriteTracker)
		params[cypher.EntityPropertyAccessFilterParam] = properties.propertyFilter(written)
	}
	if filter := s.writeAccessFilter(cs, graphName); filter != nil {
		params[cypher.WriteAccessFilterParam] = filter
	}
	return nil
}

func (r accessRules) entityFilter() cypher.EntityAccessFilter {
	return func(kind string, entity any, g *graph.Graph) (bool, error) {
		// A relationship is hidden together with its nodes, so that no path
		// leads through a hidden node.
		if relationship, ok := entity.(*graph.Relationship); ok && g != nil && !relationship.IsVirtual() {
			for _, id := range []uint64{relationship.Start, relationship.End} {
				if node := g.Node(id); node != nil {
					if allowed, err := r.allow("NODE", node, "", g); err != nil || !allowed {
						return false, err
					}
				}
			}
		}
		return r.allow(kind, entity, "", g)
	}
}

// propertyFilter also allows what the same query has written.
func (r accessRules) propertyFilter(written *cypher.EntityPropertyWriteTracker) cypher.EntityPropertyAccessFilter {
	return func(kind string, entity any, property string, g *graph.Graph) (bool, error) {
		allowed, err := r.allow(kind, entity, property, g)
		return allowed || err == nil && written.WasWritten(kind, entity, property), err
	}
}
