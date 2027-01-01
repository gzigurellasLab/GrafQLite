package boltserver

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

var (
	rulePatternName    = `\s*([A-Za-z_][A-Za-z0-9_]*)?\s*(?::\s*(` + privilegeQuotedName + `(?:\s*\|\s*` + privilegeQuotedName + `)*))?\s*`
	nodeRuleRE         = regexp.MustCompile(`(?is)^\(` + rulePatternName + `(\{[^{}]*\})?\s*\)(?:\s+WHERE\s+(.+))?$`)
	relationshipRule   = `\(` + rulePatternName + `\)(<-|-)\[` + rulePatternName + `(\{[^{}]*\})?\s*\](->|-)\s*\(` + rulePatternName + `\)`
	relationshipRuleRE = regexp.MustCompile(`(?is)^` + relationshipRule + `(?:\s+WHERE\s+(.+))?$`)
)

// privilegeOf returns what a command grants, denies or takes back.
func (s *Server) privilegeOf(command *cypher.PrivilegeCommand, params cypher.Params) (Privilege, error) {
	privilege := Privilege{
		Effect: command.Verb, Immutable: command.Immutable, Action: command.Action, Scope: command.Scope,
		EntityKind: command.Entity, Elements: command.Elements, Properties: slices.Concat(command.Properties, command.Labels),
	}
	if command.Verb == "REVOKE" {
		privilege.Effect = command.Effect
	}
	if command.Action == "SHOW SETTING" {
		privilege.Elements = splitPrivilegeNames(strings.Join(command.Names, ","))
	} else if len(command.Names) > 0 {
		privilege.Action += " " + strings.Join(command.Names, ", ")
	}
	var err error
	if privilege.Users, err = namesOf(command.Users, params); err != nil {
		return privilege, err
	}
	if command.AllUsers {
		privilege.Users = []string{"*"}
	}
	switch command.Scope {
	case "GRAPH", "DATABASE":
		privilege.Graph, err = s.graphsOf(command, params)
	case "FILE":
		privilege.Graph, err = sourceOfData(command, params)
	}
	if err == nil && command.Pattern != "" {
		err = readRule(&privilege, command, params)
	}
	return privilege, err
}

func (s *Server) graphsOf(command *cypher.PrivilegeCommand, params cypher.Params) (string, error) {
	switch {
	case command.Home:
		return "HOME", nil
	case command.On == nil:
		return "*", nil
	}
	names, err := namesOf(command.On, params)
	if err != nil {
		return "", err
	}
	for i, name := range names {
		switch {
		case strings.ContainsAny(name, "*?"):
			if command.On[i].Parameter() != "" {
				return "", argumentError("Parameterized database and graph names do not support wildcards.")
			}
		case s.manager != nil:
			names[i] = s.manager.CanonicalName(name)
		}
	}
	if s.manager == nil {
		names = currentDefaultName(names)
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return renderPrivilegeNames(slices.CompactFunc(names, strings.EqualFold)), nil
}

func sourceOfData(command *cypher.PrivilegeCommand, params cypher.Params) (string, error) {
	if command.CIDR == nil {
		return "ALL DATA", nil
	}
	text, err := command.CIDR.Value(params)
	if err != nil {
		return "", err
	}
	_, network, err := net.ParseCIDR(strings.TrimSpace(text))
	if err != nil {
		return "", argumentError("Invalid CIDR '%s': %v", text, err)
	}
	return "CIDR " + network.String(), nil
}

// readRule reads the pattern of a privilege: a node, a relationship or, as an
// extension, a longer path.
func readRule(privilege *Privilege, command *cypher.PrivilegeCommand, params cypher.Params) error {
	pattern := command.Pattern
	elements := func(types string) []string {
		if types == "" {
			return []string{"*"}
		}
		return splitPrivilegeUnion(types)
	}
	if m := relationshipRuleRE.FindStringSubmatch(pattern); m != nil {
		privilege.EntityKind, privilege.Elements = "RELATIONSHIP", elements(m[5])
		privilege.PredicateVariable, privilege.PatternProperties, privilege.Predicate = m[4], m[6], m[10]
		privilege.StartVariable, privilege.StartLabels = m[1], splitPrivilegeUnion(m[2])
		privilege.EndVariable, privilege.EndLabels = m[8], splitPrivilegeUnion(m[9])
		switch m[3] + m[7] {
		case "<--":
			privilege.PatternDirection = "<-"
		case "--":
			privilege.PatternDirection = "-"
		case "-->":
			privilege.PatternDirection = "->"
		default:
			return fmt.Errorf("invalid direction in relationship privilege pattern")
		}
	} else if m := nodeRuleRE.FindStringSubmatch(pattern); m != nil {
		privilege.EntityKind, privilege.Elements = "NODE", elements(m[2])
		privilege.PredicateVariable, privilege.PatternProperties, privilege.Predicate = m[1], m[3], m[4]
	} else {
		path, err := fixRuleValues(pattern, params)
		if err != nil {
			return err
		}
		selector, err := parsePrivilegePathSelector(path)
		if err != nil {
			return err
		}
		privilege.EntityKind, privilege.Elements = "ELEMENT", []string{"*"}
		privilege.PathPattern, privilege.PathBindings, privilege.Predicate = selector.pattern, selector.bindings, selector.predicate
	}
	effect := "GRANT"
	if command.Verb == "DENY" {
		effect = "DENY"
	}
	return fixRule(privilege, effect, params)
}

// fixRule checks the conditions of a rule and puts in the values of
// parameters.
func fixRule(privilege *Privilege, effect string, params cypher.Params) (err error) {
	if predicate := strings.TrimSpace(privilege.Predicate); predicate != "" {
		query, err := cypher.Parse("RETURN (" + predicate + ")")
		if err != nil {
			return fmt.Errorf("invalid privilege predicate: %w", err)
		}
		if cypher.HasWrite(query) {
			return fmt.Errorf("privilege predicate must be read-only")
		}
		if privilege.Predicate, err = storedPredicate(predicate, params, effect); err != nil {
			return err
		}
		if privilege.PredicateVariable == "" && len(privilege.PathBindings) == 0 {
			return fmt.Errorf("privilege predicate requires a pattern variable")
		}
	}
	properties := strings.TrimSpace(strings.Trim(strings.TrimSpace(privilege.PatternProperties), "{}"))
	if privilege.PatternProperties = properties; properties == "" {
		return nil
	}
	if _, err := cypher.Parse("RETURN {" + properties + "}"); err != nil {
		return fmt.Errorf("invalid privilege pattern property map: %w", err)
	}
	privilege.PatternProperties, err = fixRuleValues(properties, params)
	return err
}

// changePrivileges executes GRANT, DENY or REVOKE of a privilege.
func (s *Server) changePrivileges(command *cypher.PrivilegeCommand, params cypher.Params) (*cypher.Result, error) {
	change, err := s.privilegeOf(command, params)
	if err != nil {
		return nil, err
	}
	roles, err := namesOf(command.Roles, params)
	if err != nil {
		return nil, err
	}
	revoke := command.Verb == "REVOKE"
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if s.rolePrivileges == nil {
		s.rolePrivileges = map[string][]Privilege{}
	}
	if command.Immutable && !revoke && len(s.users) > 0 {
		return nil, fmt.Errorf("immutable privileges can only be granted or denied while authentication is disabled")
	}
	for _, role := range roles {
		role = roleKey(role)
		switch {
		case !s.roleExists(role):
			return nil, fmt.Errorf("role %q does not exist", role)
		case s.immutableRoles[role]:
			return nil, fmt.Errorf("cannot modify privileges of immutable role %q", role)
		case command.Verb == "DENY" && roleAssignedToAuthRule(s.authRules, role):
			return nil, fmt.Errorf("cannot add denied privileges to role %q while it is assigned to an auth rule", role)
		}
	}
	if _, exists := s.rolePrivileges["public"]; !exists {
		s.rolePrivileges["public"] = defaultPublicPrivileges()
	}
	changes := singlePrivileges(change)
	matches := func(privilege Privilege) bool { // for REVOKE
		if command.Immutable && !privilege.Immutable || command.Effect != "" && command.Effect != privilege.Effect {
			return false
		}
		return slices.ContainsFunc(changes, func(change Privilege) bool {
			change.Effect, change.Immutable = privilege.Effect, privilege.Immutable
			return samePrivilege(change, privilege)
		})
	}
	if revoke && len(s.users) > 0 {
		immutable := command.Immutable
		for _, role := range roles {
			immutable = immutable || slices.ContainsFunc(s.rolePrivileges[roleKey(role)], func(privilege Privilege) bool {
				return privilege.Immutable && matches(privilege)
			})
		}
		if immutable {
			return nil, fmt.Errorf("immutable privileges can only be revoked while authentication is disabled")
		}
	}
	restore := s.rolesLocked()
	var idle noEffects
	for _, role := range roles {
		role = roleKey(role)
		if revoke {
			if s.isBuiltIn(role) && slices.ContainsFunc(builtinRolePrivileges(role), matches) {
				s.storeRole(role, s.privilegesOf(role))
			}
			before := len(s.rolePrivileges[role])
			s.rolePrivileges[role] = slices.DeleteFunc(s.rolePrivileges[role], matches)
			if len(s.rolePrivileges[role]) == before {
				idle.revoke(command.Effect, role, changes)
			}
			continue
		}
		for _, change := range changes {
			if slices.ContainsFunc(s.rolePrivileges[role], func(existing Privilege) bool { return samePrivilege(existing, change) }) {
				idle.add(true, privilegeCommand(role, change), "The role already has the privilege.")
				continue
			}
			s.rolePrivileges[role] = append(s.rolePrivileges[role], change)
		}
	}
	result, err := s.persistRoles(restore)
	if err == nil {
		result.Statuses = idle.notifications
	}
	return result, err
}
