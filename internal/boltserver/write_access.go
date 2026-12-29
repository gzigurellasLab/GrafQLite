package boltserver

import (
	"fmt"
	"strings"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// writeAccessFilter applies denied write privileges to the elements that a
// query changes. The check of the query text cannot: it does not know which
// labels a matched node has. It returns nil if nothing is denied to the user.
func (s *Server) writeAccessFilter(cs *connState, graphName string) cypher.WriteAccessFilter {
	if !s.hasDeniedWrites(cs.roles) {
		return nil
	}
	roles, principal := append([]string(nil), cs.roles...), cs.principal
	type decision struct{ action, kind, element, name string }
	var mu sync.Mutex // CALL ... IN CONCURRENT TRANSACTIONS
	decisions := map[decision]bool{}
	denied := func(key decision) bool {
		mu.Lock()
		defer mu.Unlock()
		result, known := decisions[key]
		if !known {
			requirement := privilegeRequirement{Scope: "GRAPH", Action: key.action, EntityKind: key.kind, Element: key.element, Property: key.name}
			if strings.HasSuffix(key.action, " LABEL") {
				requirement.Element, requirement.TargetElement, requirement.Property = key.name, key.element, ""
			}
			_, result = s.rolePrivilegeFlagsForUser(roles, principal, graphName, requirement)
			decisions[key] = result
		}
		return result
	}
	return func(action, kind string, elements []string, name string) error {
		for _, element := range append([]string{"*"}, elements...) {
			if denied(decision{action, kind, element, name}) {
				return fmt.Errorf("privilege denied for %s on a %s", action, strings.ToLower(kind))
			}
		}
		return nil
	}
}

func (s *Server) hasDeniedWrites(roles []string) bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	for _, role := range append([]string{"public"}, roles...) {
		for _, privilege := range s.rolePrivileges[strings.ToLower(role)] {
			if privilege.Scope != "GRAPH" || privilege.Effect != "DENY" {
				continue
			}
			for _, action := range []string{"CREATE", "DELETE", "SET PROPERTY", "SET LABEL", "REMOVE LABEL"} {
				if privilegeActionCovers(privilege.Action, action) {
					return true
				}
			}
		}
	}
	return false
}
