package boltserver

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// heldPrivileges tells if a privilege is granted and if it is denied.
type heldPrivileges func(privilegeRequirement) (granted, denied bool)

func (s *Server) privilegesOfUser(roles []string, principal string) heldPrivileges {
	return func(requirement privilegeRequirement) (granted, denied bool) {
		return s.rolePrivilegeFlagsForUser(roles, principal, "", requirement)
	}
}

// authorizeProcedure returns an error if these roles cannot call a procedure,
// and otherwise if it runs with elevated privileges.
func authorizeProcedure(name string, roles []string, may heldPrivileges) (boosted bool, err error) {
	lowerName := strings.ToLower(name)
	executionRoles, boostedRoles, registered := cypher.ProcedureExecutionRoles(name)
	if registered && len(executionRoles) > 0 && !hasAnyRole(executionRoles, roles) {
		return false, fmt.Errorf("procedure %s is not executable by the current user roles", name)
	}
	switch strings.ToLower(name) {
	case "dbms.recreatedatabase", "dbms.cluster.recreatedatabase":
		for _, action := range []string{"CREATE DATABASE", "DROP DATABASE"} {
			granted, denied := may(privilegeRequirement{
				Scope: "DBMS", Action: action, Element: "*",
			})
			if denied || !granted {
				return false, fmt.Errorf("dbms.recreateDatabase requires privileges CREATE DATABASE and DROP DATABASE on DBMS")
			}
		}
		return false, nil
	case "dbms.listtransactions":
		// The callback filters each row by transaction owner and always
		// includes the caller's own transactions.
		return false, nil
	case "dbms.killtransaction", "dbms.killtransactions", "dbms.killquery", "dbms.killqueries":
		// The callback resolves each target before applying the same
		// owner-aware policy as TERMINATE TRANSACTIONS.
		return false, nil
	}
	if cypher.NeedsDebugPrivilege(name) {
		granted, denied := may(privilegeRequirement{Scope: "DBMS", Action: "DEBUG"})
		if denied || !granted {
			return false, fmt.Errorf("%s requires privilege DEBUG", name)
		}
	}
	if cypher.ProcedureWritesSecrets(name) {
		granted, denied := may(privilegeRequirement{Scope: "DBMS", Action: "WRITE SECRETS"})
		if denied || !granted {
			return false, fmt.Errorf("%s requires privilege WRITE SECRETS", name)
		}
	}
	if isServerManagementProcedure(name) {
		granted, denied := may(privilegeRequirement{Scope: "DBMS", Action: "SERVER MANAGEMENT"})
		if denied || !granted {
			return false, fmt.Errorf("%s requires privilege SERVER MANAGEMENT", name)
		}
	} else if cypher.ProcedureIsAdmin(name) {
		adminGranted, adminDenied := may(privilegeRequirement{Scope: "DBMS", Action: "EXECUTE ADMIN PROCEDURES"})
		procedureGranted, procedureDenied := may(privilegeRequirement{Scope: "DBMS", Action: "EXECUTE PROCEDURE " + lowerName})
		boostedGranted, boostedDenied := may(privilegeRequirement{Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE " + lowerName})
		boostedRoleAllowed := len(boostedRoles) == 0 || hasAnyRole(boostedRoles, roles)
		if adminDenied || procedureDenied || boostedDenied || !boostedRoleAllowed || !(adminGranted || procedureGranted && boostedGranted) {
			return false, fmt.Errorf("administrative procedure requires privilege EXECUTE ADMIN PROCEDURES or matching execute and boosted procedure privileges")
		}
		return true, nil
	} else {
		granted, denied := may(privilegeRequirement{Scope: "DBMS", Action: "EXECUTE PROCEDURE " + lowerName})
		if denied || !granted {
			return false, fmt.Errorf("procedure %s requires privilege EXECUTE PROCEDURE %s", name, name)
		}
		boostedGranted, boostedDenied := may(privilegeRequirement{Scope: "DBMS", Action: "EXECUTE BOOSTED PROCEDURE " + lowerName})
		boostedRoleAllowed := len(boostedRoles) == 0 || hasAnyRole(boostedRoles, roles)
		return boostedGranted && !boostedDenied && boostedRoleAllowed, nil
	}
	return false, nil
}

// authorizeFunction is like authorizeProcedure for a function that is not built in.
func authorizeFunction(name string, roles []string, may heldPrivileges) (boosted bool, err error) {
	lowerName := strings.ToLower(name)
	executionRoles, boostedRoles := cypher.UserFunctionExecutionRoles(name)
	if len(executionRoles) > 0 && !hasAnyRole(executionRoles, roles) {
		return false, fmt.Errorf("function %s is not executable by the current user roles", name)
	}
	granted, denied := may(privilegeRequirement{
		Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION " + lowerName,
	})
	if denied || !granted {
		return false, fmt.Errorf("user-defined function requires privilege EXECUTE USER DEFINED FUNCTION %s", name)
	}
	boostedGranted, boostedDenied := may(privilegeRequirement{
		Scope: "DBMS", Action: "EXECUTE BOOSTED USER DEFINED FUNCTION " + lowerName,
	})
	boostedRoleAllowed := len(boostedRoles) == 0 || hasAnyRole(boostedRoles, roles)
	return boostedGranted && !boostedDenied && boostedRoleAllowed, nil
}

// executionCatalog tells the SHOW commands of a connection who can execute
// procedures and functions. The rules are those of a call.
func (s *Server) executionCatalog(cs *connState) *cypher.ExecutionCatalog {
	authorize := func(name string, function bool, roles []string, may heldPrivileges) (boosted bool, err error) {
		if function {
			return authorizeFunction(name, roles, may)
		}
		return authorizeProcedure(name, roles, may)
	}
	catalog := &cypher.ExecutionCatalog{Executable: func(user, name string, function bool) bool {
		roles := cs.roles
		if user == "" {
			user = cs.principal
		} else if other, exists := s.lookupUser(user); exists {
			roles = other.Roles
		} else {
			roles = nil // it has what everybody has
		}
		_, err := authorize(name, function, roles, s.privilegesOfUser(roles, user))
		return err == nil
	}}
	if granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW ROLE"}); !granted || denied {
		return catalog
	}
	catalog.Roles = func(name string, function bool) (execution, boosted []string) {
		s.usersMu.RLock()
		names := s.roleNames()
		s.usersMu.RUnlock()
		restricted, _, _ := cypher.ProcedureExecutionRoles(name)
		if function {
			restricted, _ = cypher.UserFunctionExecutionRoles(name)
		}
		execution, boosted = []string{}, []string{}
		for _, role := range names {
			may := s.privilegesOfRole(role)
			if len(restricted) > 0 { // PUBLIC can have the privilege, but is not in the list
				may = s.privilegesOfUser([]string{role}, "")
			}
			elevated, err := authorize(name, function, []string{role}, may)
			executes := err == nil
			if isPublicRole(role) {
				role = "PUBLIC"
			}
			if executes {
				execution = append(execution, role)
			}
			if executes && elevated {
				boosted = append(boosted, role)
			}
		}
		slices.Sort(execution)
		slices.Sort(boosted)
		return execution, boosted
	}
	return catalog
}

// privilegesOfRole leaves out what a role can do only because of PUBLIC.
func (s *Server) privilegesOfRole(role string) heldPrivileges {
	return func(requirement privilegeRequirement) (granted, denied bool) {
		_, denied = s.rolePrivilegeFlagsForUser([]string{role}, "", "", requirement)
		s.usersMu.RLock()
		defer s.usersMu.RUnlock()
		return slices.ContainsFunc(s.privilegesOf(role), func(privilege Privilege) bool {
			return privilege.Effect == "GRANT" && privilege.Scope == requirement.Scope &&
				privilegeActionCoversForRequirement(privilege.Action, requirement) && privilegeEntityCovers(privilege, requirement)
		}), denied
	}
}

func hasAnyRole(allowed, roles []string) bool {
	return slices.ContainsFunc(roles, func(role string) bool { return slices.Contains(allowed, role) })
}
