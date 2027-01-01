package boltserver

import "strings"

// roleKey is the key of a role in the catalog. Names of roles are case
// sensitive. Only PUBLIC can be written in any case.
func roleKey(name string) string {
	name = strings.TrimSpace(name)
	if strings.EqualFold(name, "PUBLIC") {
		return "public"
	}
	return name
}

func isPublicRole(name string) bool { return roleKey(name) == "public" }

// storedRoles returns the roles of a stored user or auth rule. Version 0.1
// wrote the names of roles in lower case, but could keep the written case in
// an auth rule.
func (s *Server) storedRoles(names []string) []string {
	known := func(name string) bool {
		_, exists := s.rolePrivileges[name]
		return exists || builtinRole(name)
	}
	roles := make([]string, len(names))
	for i, name := range names {
		roles[i] = roleKey(name)
		if lower := strings.ToLower(name); !known(name) && known(lower) {
			roles[i] = lower
		}
	}
	return roles
}
