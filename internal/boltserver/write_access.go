package boltserver

import (
	"slices"
	"strings"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// writeActions are the privileges on what a query writes.
var writeActions = []string{"CREATE", "DELETE", "SET PROPERTY", "REMOVE PROPERTY", "SET LABEL", "REMOVE LABEL"}

// The privileges to create a name.
const (
	newLabel        = "CREATE NEW LABEL"
	newType         = "CREATE NEW TYPE"
	newPropertyName = "CREATE NEW PROPERTY NAME"
)

// writeAccess decides what a user may write on a graph. The executor asks for
// each element that a query changes: the text of a query does not tell which
// labels a matched node has.
type writeAccess struct {
	server    *Server
	graph     string
	roles     []string
	principal string
	known     *db.DB // the database that knows the names

	mu        sync.Mutex // CALL ... IN CONCURRENT TRANSACTIONS
	decisions map[writeDecision]error
}

type writeDecision struct{ action, kind, elements, name string }

// writeAccessFilter returns nil if the user may write everything. What a user
// writes through a remote alias is not known here, so that
// privilegeDecisionOn checks the text of the query.
func (s *Server) writeAccessFilter(cs *connState, graphName string) cypher.WriteAccessFilter {
	if s.writesAnything(cs) || s.isRemote(graphName) {
		return nil
	}
	database, _ := s.databaseNamed(graphName) // without one every name is unknown
	access := &writeAccess{
		server: s, graph: graphName, known: database,
		roles: slices.Clone(cs.roles), principal: cs.principal, decisions: map[writeDecision]error{},
	}
	return access.check
}

func (a *writeAccess) check(action, kind string, elements []string, name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := writeDecision{action, kind, strings.Join(elements, "\x00"), name}
	refusal, decided := a.decisions[key]
	if !decided {
		refusal = a.decide(action, kind, elements, name)
		a.decisions[key] = refusal
	}
	return refusal
}

func (a *writeAccess) decide(action, kind string, elements []string, name string) error {
	switch action {
	case newLabel, newType, newPropertyName:
		if a.knows(action, name) && !a.server.mayWriteSomething(a.roles, a.principal, a.graph) {
			return a.mustHave(action, name)
		}
		return a.mayCreateName(action, name)
	case "SET LABEL":
		if err := a.mayCreateName(newLabel, name); err != nil {
			return err
		}
	case "SET PROPERTY":
		if err := a.mayCreateName(newPropertyName, name); err != nil {
			return err
		}
	case "CREATE":
		privilege := newLabel
		if kind == "RELATIONSHIP" {
			privilege = newType
		}
		for _, element := range elements {
			if err := a.mayCreateName(privilege, element); err != nil {
				return err
			}
		}
	}
	if !a.allows(action, kind, elements, name) {
		return a.refusal(action, kind, elements, name)
	}
	return nil
}

// allows checks the privileges on a graph. A new node needs them for all its
// labels, an existing one for any of them.
func (a *writeAccess) allows(action, kind string, elements []string, name string) bool {
	everywhere, granted := false, 0
	for i, element := range append([]string{"*"}, elements...) {
		requirement := privilegeRequirement{Scope: "GRAPH", Action: action, EntityKind: kind, Element: element, Property: name}
		if action == "SET LABEL" || action == "REMOVE LABEL" {
			requirement.Element, requirement.TargetElement, requirement.Property = name, element, ""
		}
		if _, denied := a.flags(requirement); denied {
			return false
		}
		if covers, _ := a.flags(a.withKnownNames(requirement)); covers && i == 0 {
			everywhere = true
		} else if covers {
			granted++
		}
	}
	if action == "CREATE" {
		return everywhere || granted > 0 && granted == len(elements)
	}
	return everywhere || granted > 0
}

// withKnownNames replaces a name that the database does not know: a privilege
// that names it does not count before the name exists.
func (a *writeAccess) withKnownNames(requirement privilegeRequirement) privilegeRequirement {
	switch {
	case requirement.Action == "SET PROPERTY" && !a.knows(newPropertyName, requirement.Property):
		requirement.Property = "*"
	case requirement.Action == "SET LABEL" && !a.knows(newLabel, requirement.Element),
		requirement.Action == "CREATE" && requirement.EntityKind == "NODE" && !a.knows(newLabel, requirement.Element):
		requirement.Element = "*"
	}
	return requirement
}

func (a *writeAccess) flags(requirement privilegeRequirement) (granted, denied bool) {
	return a.server.rolePrivilegeFlagsForUser(a.roles, a.principal, a.graph, requirement)
}

// mayCreateName checks the privilege for a name that the database does not have
// yet.
func (a *writeAccess) mayCreateName(privilege, name string) error {
	if a.knows(privilege, name) {
		return nil
	}
	return a.mustHave(privilege, name)
}

func (a *writeAccess) mustHave(privilege, name string) error {
	if granted, denied := a.flags(privilegeRequirement{Scope: "DATABASE", Action: privilege}); granted && !denied {
		return nil
	}
	kind := map[string]string{newLabel: "label", newType: "relationship type", newPropertyName: "property name"}[privilege]
	return a.notAllowed("Create new " + kind + " '" + name + "'")
}

func (a *writeAccess) knows(privilege, name string) bool {
	switch {
	case a.known == nil:
		return false
	case privilege == newLabel:
		return a.known.HasLabel(name)
	case privilege == newType:
		return a.known.HasRelationshipType(name)
	}
	return a.known.HasPropertyKey(name)
}

// refusal returns the error for a write, in the form that Neo4j uses for new
// nodes and relationships.
func (a *writeAccess) refusal(action, kind string, elements []string, name string) error {
	element := "node with labels '" + strings.Join(elements, ",") + "'"
	if kind == "RELATIONSHIP" {
		element = "relationship with type '" + strings.Join(elements, ",") + "'"
	} else if len(elements) == 0 {
		element = "node without labels"
	}
	return a.notAllowed(map[string]string{
		"CREATE": "Create ", "DELETE": "Delete ",
		"SET PROPERTY": "Set property '" + name + "' on ", "REMOVE PROPERTY": "Remove property '" + name + "' from ",
		"SET LABEL": "Set label '" + name + "' on ", "REMOVE LABEL": "Remove label '" + name + "' from ",
	}[action] + element)
}

func (a *writeAccess) notAllowed(action string) error {
	return newStatementError(forbiddenCode, action+" on database '"+a.graph+"' is not allowed for "+describeUser(a.principal, a.roles)+".")
}

// describeUser returns a text such as: user 'ann' with roles [PUBLIC, reader]
func describeUser(name string, roles []string) string {
	shown := slices.DeleteFunc(slices.Clone(roles), isPublicRole)
	slices.SortFunc(shown, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return "user '" + name + "' with roles [" + strings.Join(append([]string{"PUBLIC"}, shown...), ", ") + "]"
}

// mayWriteSomething reports whether the user has any privilege to write to the
// graph. Without one a query that writes does not start.
func (s *Server) mayWriteSomething(roles []string, principal, graphName string) bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	home := s.homeGraphLocked(principal)
	return slices.ContainsFunc(append([]string{"public"}, roles...), func(role string) bool {
		return slices.ContainsFunc(s.privilegesOf(role), func(privilege Privilege) bool {
			return privilege.Effect == "GRANT" && privilege.Scope == "GRAPH" &&
				privilegeGraphCoversForHome(privilege.Graph, graphName, home) && isWriteAction(privilege.Action)
		})
	})
}

// isWriteAction reports whether a privilege with this action allows a write.
func isWriteAction(action string) bool {
	return slices.ContainsFunc(writeActions, func(write string) bool { return privilegeActionCovers(action, write) })
}

// checkedWhenWritten reports whether the executor checks the requirement for
// each element, see writeAccess.
func (r privilegeRequirement) checkedWhenWritten() bool {
	return r.Scope == "GRAPH" && isWriteAction(r.Action) ||
		r.Scope == "DATABASE" && slices.Contains([]string{newLabel, newType, newPropertyName}, r.Action)
}

func (s *Server) isRemote(graphName string) bool {
	return s.manager != nil && s.manager.IsRemoteAlias(graphName)
}

var errMayNotWrite = newStatementError(forbiddenCode, "write query requires writer role")
