package boltserver

import (
	"fmt"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// roleCommandRequirements returns the privileges that a command on roles
// needs.
func roleCommandRequirements(command *cypher.RoleCommand) []privilegeRequirement {
	actions := map[string][]string{"CREATE": {"CREATE ROLE"}, "DROP": {"DROP ROLE"}, "RENAME": {"RENAME ROLE"}, "GRANT": {"ASSIGN ROLE"}, "REVOKE": {"REMOVE ROLE"}}[command.Verb]
	if command.Replace {
		actions = append(actions, "DROP ROLE")
	}
	requirements := make([]privilegeRequirement, len(actions))
	for i, action := range actions {
		requirements[i] = privilegeRequirement{Scope: "DBMS", Action: action}
	}
	return requirements
}

func (s *Server) changeRoles(command *cypher.RoleCommand, params cypher.Params) (*cypher.Result, error) {
	names, err := namesOf(command.Names, params)
	if err != nil {
		return nil, err
	}
	switch command.Verb {
	case "CREATE":
		source := ""
		if command.Source != nil {
			if source, err = command.Source.Value(params); err != nil {
				return nil, err
			}
		}
		return s.createRole(command, names[0], source)
	case "DROP":
		return s.dropRole(command, names[0])
	case "RENAME":
		newName, err := command.NewName.Value(params)
		if err != nil {
			return nil, err
		}
		return s.renameRole(command, names[0], newName)
	}
	targets, err := namesOf(command.Targets, params)
	if err != nil {
		return nil, err
	}
	version, _ := params[cypher.CypherVersionParam].(string)
	return s.assignRoles(command, names, targets, version == "25")
}

func roleExists(name string) *gqlstatus.Status {
	return gqlstatus.New("42001").Because("42N13", name)
}

func (s *Server) createRole(command *cypher.RoleCommand, name, sourceName string) (*cypher.Result, error) {
	role, source := roleKey(name), roleKey(sourceName)
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if s.roleExists(role) && !s.isFreeBuiltIn(role) {
		switch {
		case isPublicRole(role) || !command.Replace && !command.Conditional:
			return nil, describedArgumentError(roleExists(name), "Failed to create the specified role '%s': Role already exists.", name)
		case !command.Replace:
			return &cypher.Result{}, nil
		case s.immutableRoles[role]:
			return nil, argumentError("Failed to replace the specified role '%s': The role is immutable.", name)
		}
	}
	var copied []Privilege
	if command.Source != nil {
		if !s.roleExists(source) {
			return nil, describedArgumentError(noSuchRole(sourceName, *command.Source), "Failed to create a role as copy of '%s': Role does not exist.", sourceName)
		}
		copied = s.privilegesOf(source)
	}
	updates := 1
	for _, effect := range []string{"GRANT", "DENY"} { // each kind is copied at once
		if slices.ContainsFunc(copied, func(privilege Privilege) bool { return privilege.Effect == effect }) {
			updates++
		}
	}
	restore := s.rolesLocked()
	if s.roleExists(role) {
		s.removeRole(role)
		updates++
	}
	s.storeRole(role, copied)
	if command.Immutable {
		if s.immutableRoles == nil {
			s.immutableRoles = map[string]bool{}
		}
		s.immutableRoles[role] = true
	}
	return s.persistRoles(restore, updates)
}

// persistRoles stores the changed roles, or takes the changes back. The result
// counts the changes.
func (s *Server) persistRoles(restore func(), updates int) (*cypher.Result, error) {
	if err := s.persistUsersLocked(); err != nil {
		restore()
		return nil, fmt.Errorf("persist role catalog: %w", err)
	}
	return &cypher.Result{SystemUpdates: updates}, nil
}

func (s *Server) dropRole(command *cypher.RoleCommand, name string) (*cypher.Result, error) {
	role := roleKey(name)
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	switch {
	case isPublicRole(role):
		return nil, argumentError("Failed to delete the specified role '%s': Every user has this role.", name)
	case s.immutableRoles[role]:
		return nil, argumentError("Failed to delete the specified role '%s': The role is immutable.", name)
	case s.roleExists(role):
		restore := s.rolesLocked()
		s.removeRole(role)
		return s.persistRoles(restore, 1)
	case command.Conditional:
		return &cypher.Result{}, nil
	}
	return nil, describedArgumentError(noSuchRole(name, command.Names[0]), "Failed to delete the specified role '%s': Role does not exist.", name)
}

func (s *Server) renameRole(command *cypher.RoleCommand, name, newName string) (*cypher.Result, error) {
	role, newRole := roleKey(name), roleKey(newName)
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	failure := func(status *gqlstatus.Status, reason string) error {
		return describedArgumentError(status, "Failed to rename the specified role '%s' to '%s': %s", name, newName, reason)
	}
	switch {
	case isPublicRole(role):
		return nil, failure(nil, "Every user has this role.")
	case !s.roleExists(role) && command.Conditional:
		return &cypher.Result{}, nil
	case !s.roleExists(role):
		return nil, failure(noSuchRole(name, command.Names[0]), "The role '"+name+"' does not exist.")
	case s.immutableRoles[role]:
		return nil, failure(nil, "The role is immutable.")
	case s.roleExists(newRole) && !s.isFreeBuiltIn(newRole):
		return nil, failure(roleExists(newName), "Role '"+newName+"' already exists.")
	}
	restore := s.rolesLocked()
	privileges := s.privilegesOf(role)
	rename := func(roles []string) []string {
		roles = slices.Clone(roles)
		if index := slices.Index(roles, role); index >= 0 {
			roles[index] = newRole
		}
		return roles
	}
	for username, user := range s.users {
		user.Roles = rename(user.Roles)
		s.users[username] = user
	}
	for ruleName, rule := range s.authRules {
		rule.Roles = rename(rule.Roles)
		s.authRules[ruleName] = rule
	}
	s.removeRole(role)
	s.storeRole(newRole, privileges)
	return s.persistRoles(restore, 1)
}

// roleOwners are the users or the auth rules that a command gives roles to or
// takes them from.
type roleOwners struct {
	kind, quoted, missing, status string
	roles                         func(name string) (roles []string, exists bool)
	setRoles                      func(name string, roles []string)
}

func (s *Server) roleOwners(authRules bool) roleOwners {
	if authRules {
		return roleOwners{"auth rule", "AUTH RULE ", "Auth rule does not exist.", "42NAD",
			func(name string) ([]string, bool) { rule, exists := s.authRules[name]; return rule.Roles, exists },
			func(name string, roles []string) {
				rule := s.authRules[name]
				rule.Roles = roles
				s.authRules[name] = rule
			}}
	}
	return roleOwners{"user", "", "User does not exist.", "42N09",
		func(name string) ([]string, bool) { user, exists := s.users[name]; return user.Roles, exists },
		func(name string, roles []string) {
			user := s.users[name]
			user.Roles = roles
			s.users[name] = user
		}}
}

// assignRoles executes GRANT ROLE and REVOKE ROLE. In Cypher 5 a REVOKE of
// something that does not exist is not an error.
func (s *Server) assignRoles(command *cypher.RoleCommand, roles, targets []string, cypher25 bool) (*cypher.Result, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	grant, owners := command.Verb == "GRANT", s.roleOwners(command.AuthRules)
	verb, preposition := "grant", "to"
	if !grant {
		verb, preposition = "revoke", "from"
	}
	var idle noEffects
	assignments := map[string][]string{} // by target
	for t, target := range targets {
		assigned, targetExists := owners.roles(target)
		for r, name := range roles {
			role := roleKey(name)
			reason, status := "", (*gqlstatus.Status)(nil)
			switch {
			case isPublicRole(role):
				return nil, argumentError("Failed to %s role '%s' %s %s '%s': Every user has this role.", verb, name, preposition, owners.kind, target)
			case !s.roleExists(role):
				reason, status = "Role does not exist.", noSuchRole(name, command.Names[r])
			case !targetExists:
				reason, status = owners.missing, noSuch(owners.status, target, command.Targets[t])
			case grant && command.AuthRules && roleHasDeniedPrivileges(s.rolePrivileges[role]):
				return nil, describedArgumentError(gqlstatus.New("42001").Because("22ND2", "GRANT ROLE "+quotedName(name)+" TO AUTH RULE "+quotedName(target)),
					"Failed to grant role '%s' to auth rule '%s': The role has denied privileges.", name, target)
			}
			if reason != "" && (grant || cypher25) {
				return nil, describedArgumentError(status, "Failed to %s role '%s' %s %s '%s': %s", verb, name, preposition, owners.kind, target, reason)
			}
			if reason != "" {
				idle.impossibleRevoke("REVOKE ROLE "+quotedName(name)+" FROM "+owners.quoted+quotedName(target), reason)
				continue
			}
			idle.ofRole(grant, slices.Contains(assigned, role), name, owners.kind, owners.quoted+quotedName(target))
			assignments[target] = append(assignments[target], role)
		}
	}
	restore, updates := s.rolesLocked(), 0
	for target, changed := range assignments {
		assigned, _ := owners.roles(target)
		next := slices.DeleteFunc(slices.Clone(assigned), func(role string) bool { return slices.Contains(changed, role) })
		if grant {
			next = appendUniqueRoleNames(slices.Clone(assigned), changed...)
		}
		updates += max(len(next)-len(assigned), len(assigned)-len(next))
		owners.setRoles(target, next)
	}
	result, err := s.persistRoles(restore, updates)
	if err == nil {
		result.Statuses = idle.notifications
	}
	return result, err
}
