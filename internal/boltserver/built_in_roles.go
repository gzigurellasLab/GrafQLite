package boltserver

import (
	"maps"
	"slices"
)

// The program knows the privileges of a built-in role, and the catalog holds
// only what was added to them. Once somebody revokes one of these privileges,
// or drops or renames the role, it is a changed role: the catalog holds all its
// privileges, and a changed role that is not in the catalog does not exist.

// isBuiltIn reports whether a role still has its built-in privileges.
func (s *Server) isBuiltIn(role string) bool {
	return builtinRole(role) && !s.changedRoles[role]
}

// isFreeBuiltIn reports whether a command may create a role that is built in
// here but unknown to Neo4j. A user may already have got it at the start.
func (s *Server) isFreeBuiltIn(role string) bool {
	if role != "writer" || !s.isBuiltIn(role) || len(s.rolePrivileges[role]) > 0 {
		return false
	}
	for _, user := range s.users {
		if slices.Contains(user.Roles, role) {
			return false
		}
	}
	for _, rule := range s.authRules {
		if slices.Contains(rule.Roles, role) {
			return false
		}
	}
	return true
}

func (s *Server) roleExists(name string) bool {
	role := roleKey(name)
	_, stored := s.rolePrivileges[role]
	return stored || isPublicRole(role) || s.isBuiltIn(role)
}

// roleNames returns the roles to show, in order.
func (s *Server) roleNames() []string {
	names := slices.Collect(maps.Keys(s.rolePrivileges))
	for _, role := range []string{"public", "reader", "editor", "publisher", "architect", "admin"} {
		if s.roleExists(role) {
			names = append(names, role)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// privilegesOf returns a copy of all privileges of a role.
func (s *Server) privilegesOf(name string) []Privilege {
	role := roleKey(name)
	privileges, stored := s.rolePrivileges[role]
	switch {
	case s.isBuiltIn(role):
		return append(builtinRolePrivileges(role), privileges...)
	case isPublicRole(role) && !stored:
		return defaultPublicPrivileges()
	}
	return slices.Clone(privileges)
}

// storeRole stores a role with all its privileges.
func (s *Server) storeRole(role string, privileges []Privilege) {
	s.changeBuiltIn(role)
	if s.rolePrivileges == nil {
		s.rolePrivileges = map[string][]Privilege{}
	}
	s.rolePrivileges[role] = privileges
}

func (s *Server) changeBuiltIn(role string) {
	if !builtinRole(role) {
		return
	}
	if s.changedRoles == nil {
		s.changedRoles = map[string]bool{}
	}
	s.changedRoles[role] = true
}

// removeRole drops a role, and takes it from users and auth rules.
func (s *Server) removeRole(role string) {
	s.changeBuiltIn(role)
	delete(s.rolePrivileges, role)
	delete(s.immutableRoles, role)
	others := func(roles []string) []string {
		return slices.DeleteFunc(slices.Clone(roles), func(other string) bool { return other == role })
	}
	for name, user := range s.users {
		user.Roles = others(user.Roles)
		s.users[name] = user
	}
	for name, rule := range s.authRules {
		rule.Roles = others(rule.Roles)
		s.authRules[name] = rule
	}
}

// restoreRolesOfConfiguredUsers brings back a dropped built-in role that the
// command line gives to a user. Without this, nobody could get in again after
// DROP ROLE admin.
func (s *Server) restoreRolesOfConfiguredUsers() {
	for _, user := range s.users {
		for _, role := range user.Roles {
			if !s.roleExists(role) {
				delete(s.changedRoles, role)
			}
		}
	}
}

// rolesLocked returns a function that undoes later changes of users, roles and
// auth rules. The caller holds usersMu.
func (s *Server) rolesLocked() func() {
	users, privileges, rules := copyUsers(s.users), cloneRolePrivileges(s.rolePrivileges), maps.Clone(s.authRules)
	immutable, changed := maps.Clone(s.immutableRoles), maps.Clone(s.changedRoles)
	return func() {
		s.users, s.rolePrivileges, s.authRules = users, privileges, rules
		s.immutableRoles, s.changedRoles = immutable, changed
	}
}
