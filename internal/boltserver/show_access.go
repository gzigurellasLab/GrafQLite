package boltserver

import (
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// showAccessRequirements returns the privileges that a SHOW command about
// users, roles, auth rules or privileges needs.
func showAccessRequirements(cs *connState, command *cypher.ShowAccessCommand, params cypher.Params) []privilegeRequirement {
	var actions []string
	switch command.Table {
	case "CURRENT USER": // everybody can see the own user
	case "USERS":
		actions = []string{"SHOW USER"}
		if command.AsCommands {
			actions = []string{"SHOW USER CREDENTIALS", "SHOW USER"}
		}
	case "ROLES":
		actions = []string{"SHOW ROLE"}
		if command.WithUsers {
			actions = append(actions, "SHOW USER")
		}
		if command.WithAuthRules {
			actions = append(actions, "SHOW AUTH RULE")
		}
	case "AUTH RULES":
		actions = []string{"SHOW AUTH RULE"}
	default:
		names, err := namesOf(command, params)
		isOwnUser := func(name string) bool { return name == cs.principal }
		switch {
		case command.Of == "USERS" && err == nil && !slices.ContainsFunc(names, func(name string) bool { return !isOwnUser(name) }):
			// and the own privileges
		case command.Of == "USERS":
			actions = []string{"SHOW PRIVILEGE", "SHOW USER"}
		case command.Of == "AUTH RULES":
			actions = []string{"SHOW PRIVILEGE", "SHOW AUTH RULE"}
		default:
			actions = []string{"SHOW PRIVILEGE"}
		}
	}
	requirements := make([]privilegeRequirement, len(actions))
	for index, action := range actions {
		requirements[index] = privilegeRequirement{Scope: "DBMS", Action: action}
	}
	return requirements
}

func namesOf(command *cypher.ShowAccessCommand, params cypher.Params) ([]string, error) {
	names := make([]string, len(command.Names))
	for index, name := range command.Names {
		var err error
		if names[index], err = name.Value(params); err != nil {
			return nil, err
		}
	}
	return names, nil
}

func (s *Server) showAccess(requester *connState, command *cypher.ShowAccessCommand, params cypher.Params) (*cypher.Result, bool, error) {
	if !s.authEnabled() && command.Table != "CURRENT USER" && command.Table != "SUPPORTED PRIVILEGES" {
		return nil, true, fmt.Errorf("user administration requires authentication")
	}
	yields := len(command.Rest) >= 5 && strings.EqualFold(command.Rest[:5], "YIELD")
	table, err := s.accessTable(requester, command, params, yields)
	if err != nil {
		return nil, true, err
	}
	if command.Rest == "" {
		return table, true, nil
	}
	rest := command.Rest[min(5, len(command.Rest)):]
	if !yields {
		rest = " * " + command.Rest
	}
	prefix := "SHOW " + command.Table + " YIELD "
	return s.showPipelineWithSelectedDatabase(requester, prefix+rest, prefix, table, params)
}

// accessTable returns the table of the command, with the columns that need
// YIELD if all is set.
func (s *Server) accessTable(requester *connState, command *cypher.ShowAccessCommand, params cypher.Params, all bool) (*cypher.Result, error) {
	switch command.Table {
	case "CURRENT USER":
		return s.showCurrentUserWithTags(requester, all, s.canShowUserMetadata(requester)), nil
	case "USERS":
		showTags := s.canShowUserMetadata(requester)
		if !command.AsCommands {
			return s.showUsers(all, showTags, command.WithAuth), nil
		}
		table, err := s.showUsersAsCommands(showTags, command.WithAuth)
		if err != nil || all {
			return table, err
		}
		return onlyColumns(table, "command", "provider", "auth"), nil
	case "ROLES":
		table := s.showRoles(command.Populated, command.WithUsers, command.AsCommands, all, command.WithAuthRules)
		if command.AsCommands && !all {
			table = onlyColumns(table, "command", "member", "authRule")
		}
		return table, nil
	case "AUTH RULES":
		showRoles := false
		if requester != nil {
			granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW ROLE"})
			showRoles = granted && !denied
		}
		table := s.showAuthRules(command.AsCommands, showRoles)
		if command.AsCommands && !all {
			table = onlyColumns(table, "command")
		}
		return table, nil
	case "SUPPORTED PRIVILEGES":
		return showSupportedPrivileges(), nil
	}
	names, err := namesOf(command, params)
	if err != nil {
		return nil, err
	}
	switch {
	case command.Of == "AUTH RULES":
		return s.showAuthRulePrivileges(names, command.AsCommands, command.AsRevokeCommands, all)
	case command.Of == "USERS" && command.AsCommands:
		return s.showUserPrivilegeCommands(requester, names, command.AsRevokeCommands, all)
	case command.Of == "USERS":
		table, err := s.showUserPrivileges(requester, names)
		if err != nil {
			return nil, err
		}
		return neo4jPrivilegeView(table, true), nil
	case command.AsCommands:
		return s.showPrivilegeCommands(names, command.AsRevokeCommands, all), nil
	}
	table := s.showPrivileges(names...)
	if requestsLegacyPrivilegeFields(command.Rest) {
		return table, nil
	}
	return neo4jPrivilegeView(table, false), nil
}

// onlyColumns returns the table with those of its columns that have one of the
// names.
func onlyColumns(table *cypher.Result, names ...string) *cypher.Result {
	shown := &cypher.Result{}
	for _, name := range table.Columns {
		if slices.Contains(names, name) {
			shown.Columns = append(shown.Columns, name)
		}
	}
	for _, row := range table.Rows {
		var values []any
		for index, name := range table.Columns {
			if slices.Contains(names, name) {
				values = append(values, row[index])
			}
		}
		shown.Rows = append(shown.Rows, values)
	}
	shown.RawRows = shown.Rows
	return shown
}
