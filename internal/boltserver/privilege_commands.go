package boltserver

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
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

var errWildcardParameter = argumentError("Parameterized database and graph names do not support wildcards.")

// missingDatabase returns the name of the database or graph of a single
// privilege if there is none.
func (s *Server) missingDatabase(privilege Privilege) string {
	if privilege.Scope != "GRAPH" && privilege.Scope != "DATABASE" || privilege.Graph == "HOME" {
		return ""
	}
	for _, name := range splitPrivilegeNames(privilege.Graph) {
		exists := strings.ContainsAny(name, "*?") || strings.EqualFold(name, cypher.DefaultDatabaseName) || strings.EqualFold(name, "system")
		if !exists && (s.manager == nil || !s.manager.Exists(name)) {
			return name
		}
	}
	return ""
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
				return "", errWildcardParameter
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

// changePrivileges executes GRANT, DENY or REVOKE of a privilege. In Cypher 5 a
// REVOKE about something that does not exist is not an error.
func (s *Server) changePrivileges(command *cypher.PrivilegeCommand, params cypher.Params) (*cypher.Result, error) {
	revoke, lenient := command.Verb == "REVOKE", false
	if version, _ := params[cypher.CypherVersionParam].(string); revoke && version != "25" {
		lenient = true
	}
	change, err := s.privilegeOf(command, params)
	wildcard := lenient && errors.Is(err, errWildcardParameter)
	if err != nil && !wildcard {
		return nil, err
	}
	roles, err := namesOf(command.Roles, params)
	if err != nil {
		return nil, err
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if s.rolePrivileges == nil {
		s.rolePrivileges = map[string][]Privilege{}
	}
	changes := singlePrivileges(change)
	failure := func(status *gqlstatus.Status, role, reason string) error {
		preposition := "to"
		if revoke {
			preposition = "from"
		}
		return describedArgumentError(status, "Failed to %s the privilege %s role '%s': %s", strings.ToLower(command.Verb), preposition, role, reason)
	}
	var idle noEffects
	impossible := func(role string, change Privilege, reason string) {
		idle.impossibleRevoke(privilegeRevokeCommand(role, change), reason)
	}
	if wildcard {
		change.Graph = "*"
		parameter := slices.IndexFunc(command.On, func(name cypher.CommandText) bool { return name.Parameter() != "" })
		for _, role := range roles {
			idle.impossibleRevoke(strings.Replace(privilegeRevokeCommand(role, change), command.Scope+" *", command.Scope+" $"+command.On[parameter].Parameter(), 1),
				"Database `*` does not exist.")
		}
		return &cypher.Result{Statuses: idle.notifications}, nil
	}
	const immutable = "Immutable privileges can only be changed while authentication is disabled."
	existing := make([]string, 0, len(roles))
	for i, name := range roles {
		role := roleKey(name)
		switch {
		case !s.roleExists(role) && lenient:
			for _, change := range changes {
				impossible(name, change, "Role does not exist.")
			}
			continue
		case !s.roleExists(role):
			return nil, failure(noSuchRole(name, command.Roles[i]), name, "Role does not exist.")
		case s.immutableRoles[role]:
			return nil, failure(nil, name, "The role is immutable.")
		case command.Immutable && len(s.users) > 0:
			return nil, failure(nil, name, immutable)
		case command.Verb == "DENY" && roleAssignedToAuthRule(s.authRules, role):
			return nil, failure(gqlstatus.New("42001").Because("22ND1", privilegeCommand(name, changes[0])), name, "The role is granted to an auth rule.")
		}
		existing = append(existing, role)
	}
	if _, exists := s.rolePrivileges["public"]; !exists {
		s.rolePrivileges["public"] = defaultPublicPrivileges()
	}
	restore, updates := s.rolesLocked(), 0
	for _, role := range existing {
		if !revoke {
			for _, change := range changes {
				if slices.ContainsFunc(s.rolePrivileges[role], func(existing Privilege) bool { return samePrivilege(existing, change) }) {
					idle.add(true, privilegeCommand(role, change), "The role already has the privilege.")
					continue
				}
				s.rolePrivileges[role] = append(s.rolePrivileges[role], change)
				updates++
			}
			continue
		}
		revokes := func(change, privilege Privilege) bool {
			if command.Immutable && !privilege.Immutable || command.Effect != "" && command.Effect != privilege.Effect {
				return false
			}
			change.Effect, change.Immutable = privilege.Effect, privilege.Immutable
			return samePrivilege(change, privilege)
		}
		if s.isBuiltIn(role) && slices.ContainsFunc(builtinRolePrivileges(role), func(privilege Privilege) bool {
			return slices.ContainsFunc(changes, func(change Privilege) bool { return revokes(change, privilege) })
		}) {
			s.storeRole(role, s.privilegesOf(role))
		}
		var without []Privilege
		for _, change := range changes {
			has := false
			for _, privilege := range s.rolePrivileges[role] {
				if revokes(change, privilege) {
					if has = true; privilege.Immutable && len(s.users) > 0 {
						restore()
						return nil, failure(nil, role, immutable)
					}
				}
			}
			if missing := s.missingDatabase(change); !has && missing != "" {
				if !lenient {
					restore()
					return nil, failure(noSuchDatabase(missing, command.On, params), role, "Database '"+missing+"' does not exist.")
				}
				impossible(role, change, "Database `"+missing+"` does not exist.")
				continue
			}
			before := len(s.rolePrivileges[role])
			s.rolePrivileges[role] = slices.DeleteFunc(slices.Clone(s.rolePrivileges[role]), func(privilege Privilege) bool { return revokes(change, privilege) })
			updates += before - len(s.rolePrivileges[role])
			if !has {
				without = append(without, change)
			}
		}
		idle.revoke(command.Effect, role, without)
	}
	result, err := s.persistRoles(restore, updates)
	if err == nil {
		result.Statuses = idle.notifications
	}
	return result, err
}

// noSuchDatabase describes the error about a database that one of the names
// of a command should be.
func noSuchDatabase(name string, names []cypher.CommandText, params cypher.Params) *gqlstatus.Status {
	for _, text := range names {
		if value, err := text.Value(params); err == nil && strings.EqualFold(value, name) {
			return noSuch("42N00", name, text)
		}
	}
	return gqlstatus.New("42001").Because("42N00", name)
}
