package boltserver

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func roleHasDeniedPrivileges(privileges []Privilege) bool {
	for _, privilege := range privileges {
		if strings.EqualFold(privilege.Effect, "DENY") {
			return true
		}
	}
	return false
}

func roleAssignedToAuthRule(rules map[string]AuthRule, role string) bool {
	for _, rule := range rules {
		for _, assigned := range rule.Roles {
			if assigned == role {
				return true
			}
		}
	}
	return false
}

func (s *Server) showAuthRules(commands, includeRoles bool) *cypher.Result {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	names := make([]string, 0, len(s.authRules))
	for name := range s.authRules {
		names = append(names, name)
	}
	sort.Strings(names)
	columns := []string{"name", "condition", "enabled", "roles"}
	if commands {
		columns = []string{"command", "roles"}
	}
	result := &cypher.Result{Columns: columns}
	for _, name := range names {
		rule := s.authRules[name]
		roles := append([]string(nil), rule.Roles...)
		sort.Strings(roles)
		var visibleRoles any = roles
		if !includeRoles {
			visibleRoles = nil
		}
		row := []any{name, rule.Condition, rule.Enabled, roles}
		if commands {
			commandName := renderPrivilegeNames([]string{rule.Name})
			row = []any{fmt.Sprintf("CREATE AUTH RULE %s SET CONDITION %s SET ENABLED %t", commandName, rule.Condition, rule.Enabled), visibleRoles}
		} else {
			row[3] = visibleRoles
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

func (s *Server) showAuthRulePrivileges(names []string, commands, revoke, includeDetails bool) (*cypher.Result, error) {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	if len(names) == 0 {
		return nil, fmt.Errorf("SHOW AUTH RULE PRIVILEGES requires at least one auth rule")
	}
	seenNames := make(map[string]bool, len(names))
	uniqueNames := names[:0]
	for _, name := range names {
		if !seenNames[name] {
			seenNames[name] = true
			uniqueNames = append(uniqueNames, name)
		}
	}
	names = uniqueNames
	rules := make(map[string]AuthRule, len(names))
	for _, name := range names {
		rule, ok := s.authRules[name]
		if !ok {
			return nil, fmt.Errorf("auth rule %q does not exist", name)
		}
		rules[name] = rule
	}
	sort.Strings(names)

	if commands {
		rows := make([]privilegeCommandViewRow, 0)
		for _, name := range names {
			for _, role := range sortedUniquePrivilegeNames(rules[name].Roles) {
				privileges := s.privilegesOf(role)
				sortPrivileges(privileges)
				for _, privilege := range privileges {
					command := privilegeCommand("$role", privilege)
					if revoke {
						command = privilegeRevokeCommand("$role", privilege)
					}
					access := "GRANTED"
					if strings.EqualFold(privilege.Effect, "DENY") {
						access = "DENIED"
					}
					rows = append(rows, privilegeCommandViewRow{
						command: command, access: access, action: privilegeDisplayAction(privilege.Action),
						roles: []string{role}, members: []string{name}, immutable: privilege.Immutable,
					})
				}
			}
		}
		return privilegeCommandView(rows, "authRules", includeDetails), nil
	}
	result := &cypher.Result{Columns: []string{"access", "action", "resource", "graph", "segment", "role", "immutable", "authRule"}}
	for _, name := range names {
		for _, role := range sortedUniquePrivilegeNames(rules[name].Roles) {
			privileges := s.privilegesOf(role)
			sortPrivileges(privileges)
			for _, privilege := range privileges {
				access := "GRANTED"
				if strings.EqualFold(privilege.Effect, "DENY") {
					access = "DENIED"
				}
				graph := privilege.Graph
				if privilege.Scope == "DBMS" || privilege.Scope == "FILE" {
					graph = "*"
				}
				row := []any{access, privilegeDisplayAction(privilege.Action), privilegeResource(privilege), graph, privilegeDisplaySegment(privilege), role, privilege.Immutable, name}
				result.Rows = append(result.Rows, row)
				result.RawRows = append(result.RawRows, row)
			}
		}
	}
	return result, nil
}

func sortPrivileges(privileges []Privilege) {
	sort.Slice(privileges, func(i, j int) bool {
		if privileges[i].Action != privileges[j].Action {
			return privileges[i].Action < privileges[j].Action
		}
		if privileges[i].Scope != privileges[j].Scope {
			return privileges[i].Scope < privileges[j].Scope
		}
		if privileges[i].Graph != privileges[j].Graph {
			return privileges[i].Graph < privileges[j].Graph
		}
		return privileges[i].Effect < privileges[j].Effect
	})
}

func sortedUniquePrivilegeNames(names []string) []string {
	ordered := append([]string(nil), names...)
	sort.Slice(ordered, func(i, j int) bool {
		left, right := strings.TrimSpace(ordered[i]), strings.TrimSpace(ordered[j])
		if strings.EqualFold(left, right) {
			return left < right
		}
		return strings.ToLower(left) < strings.ToLower(right)
	})
	seen := make(map[string]bool, len(ordered))
	result := make([]string, 0, len(ordered))
	for _, name := range ordered {
		name = strings.TrimSpace(name)
		if name != "" && !seen[name] {
			seen[name] = true
			result = append(result, name)
		}
	}
	return result
}

func privilegeDisplayAction(action string) string {
	upper := strings.ToUpper(action)
	switch {
	case upper == "START":
		return "start_database"
	case upper == "STOP":
		return "stop_database"
	case upper == "ALL DBMS PRIVILEGES":
		return "dbms_actions"
	case strings.HasPrefix(upper, "READ"), strings.HasPrefix(upper, "MATCH"):
		return "match"
	case strings.HasPrefix(upper, "EXECUTE PROCEDURE "), strings.HasPrefix(upper, "EXECUTE USER DEFINED FUNCTION "):
		return "execute"
	case upper == "TRAVERSE":
		return "traverse"
	case upper == "ACCESS":
		return "access"
	case upper == "CREATE INDEX", upper == "DROP INDEX", upper == "INDEX MANAGEMENT":
		return "index"
	case upper == "SHOW INDEX":
		return "show_index"
	case upper == "CREATE CONSTRAINT", upper == "DROP CONSTRAINT", upper == "CONSTRAINT MANAGEMENT":
		return "constraint"
	case upper == "SHOW CONSTRAINT":
		return "show_constraint"
	case upper == "NAME MANAGEMENT":
		return "token"
	case upper == "CREATE" || upper == "DELETE" || upper == "WRITE" || upper == "MERGE" || strings.HasPrefix(upper, "SET ") || strings.HasPrefix(upper, "REMOVE "):
		return "write"
	default:
		return strings.ToLower(strings.ReplaceAll(upper, " ", "_"))
	}
}

func privilegeDisplaySegment(privilege Privilege) string {
	if strings.EqualFold(privilege.Scope, "DBMS") {
		action := strings.ToUpper(privilege.Action)
		if strings.HasPrefix(action, "EXECUTE PROCEDURE ") {
			return "PROCEDURE(" + strings.TrimSpace(privilege.Action[len("EXECUTE PROCEDURE "):]) + ")"
		}
		if strings.HasPrefix(action, "EXECUTE USER DEFINED FUNCTION ") {
			return "FUNCTION(" + strings.TrimSpace(privilege.Action[len("EXECUTE USER DEFINED FUNCTION "):]) + ")"
		}
		if action == "ALL DBMS PRIVILEGES" {
			return "database"
		}
		return "dbms"
	}
	if strings.EqualFold(privilege.Scope, "FILE") {
		return privilege.Graph
	}
	if privilege.PathPattern != "" {
		return "PATTERN(" + privilege.PathPattern + ")"
	}
	if privilege.Predicate != "" || privilege.PatternProperties != "" {
		return "PATTERN(" + privilege.PatternProperties + ")"
	}
	if len(privilege.Users) > 0 {
		return "USER(" + strings.Join(privilege.Users, ", ") + ")"
	}
	if strings.EqualFold(privilege.Scope, "GRAPH") {
		kind := strings.ToUpper(privilege.EntityKind)
		if kind == "" {
			kind = "ELEMENT"
		}
		selector := "*"
		if len(privilege.Elements) > 0 {
			selector = strings.Join(privilege.Elements, ", ")
		}
		return kind + "(" + selector + ")"
	}
	return "database"
}

func appendUniqueStrings(current []string, additions ...string) []string {
	for _, addition := range additions {
		if !containsStringExact(current, addition) {
			current = append(current, addition)
		}
	}
	return current
}

func removeStrings(current, removals []string) []string {
	filtered := current[:0]
	for _, value := range current {
		if !containsStringExact(removals, value) {
			filtered = append(filtered, value)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

func containsStringExact(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func authRuleMatchesUserWithProviders(rule AuthRule, user User, providers map[string]bool) bool {
	return authRuleMatchesUserWithProvidersAt(rule, user, providers, time.Now())
}

func authRuleGrantedRoles(rules []AuthRule, user User, providers map[string]bool, transactionTime time.Time) []string {
	roles := append([]string(nil), user.Roles...)
	for _, rule := range rules {
		if rule.Enabled && authRuleMatchesUserWithProvidersAt(rule, user, providers, transactionTime) {
			roles = appendUniqueRoleNames(roles, rule.Roles...)
		}
	}
	return roles
}

func authRuleMatchesUserWithProvidersAt(rule AuthRule, user User, providers map[string]bool, transactionTime time.Time) bool {
	if providers == nil {
		return false
	}
	// Neo4j evaluates auth rules only when at least one ABAC provider is
	// configured; each accessor also fails closed when its provider is not
	// enabled. A missing configuration is distinct from an explicitly enabled
	// provider map and must not silently enable native or OIDC attributes.
	if len(providers) == 0 {
		return false
	}
	condition, err := cypher.ParseAuthRuleCondition(rule.Condition)
	if err != nil || condition.Calls(cypher.PluginUserTags) || // there are no authorization plugins
		condition.Calls(cypher.NativeUserTags) && !providers["native"] || condition.Calls(cypher.OIDCUserAttribute) && !providers["oidc"] {
		return false
	}
	return condition.Holds(cypher.UserAttributes{Tags: user.Tags, Claims: user.OIDCClaims}, transactionTime)
}

func cloneAuthAttributes(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	cloned := make(map[string]any, len(input))
	for key, value := range input {
		cloned[key] = cloneAuthAttributeValue(value)
	}
	return cloned
}

func cloneAuthAttributeValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneAuthAttributes(typed)
	case []any:
		cloned := make([]any, len(typed))
		for index, item := range typed {
			cloned[index] = cloneAuthAttributeValue(item)
		}
		return cloned
	case []string:
		return append([]string(nil), typed...)
	default:
		return value
	}
}

func appendUniqueRoleNames(current []string, roles ...string) []string {
	for _, role := range roles {
		found := false
		for _, existing := range current {
			if existing == role {
				found = true
				break
			}
		}
		if !found {
			current = append(current, role)
		}
	}
	return current
}
