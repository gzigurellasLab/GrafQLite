package boltserver

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type userTagOperation struct {
	kind       string
	expression string
	tags       []string
}

var userTagOperationHeaderRE = regexp.MustCompile(`(?is)^(?:(?:SET|ADD|REMOVE)\s+TAGS?\b|REMOVE\s+ALL\s+TAGS?\b)`)

func parseUserTagOperations(input string) ([]userTagOperation, error) {
	input = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(input), ";"))
	var operations []userTagOperation
	for start := 0; start < len(input); {
		header := userTagOperationHeaderRE.FindStringIndex(input[start:])
		if header == nil || header[0] != 0 {
			return nil, fmt.Errorf("invalid ALTER USER tag operation near %q", strings.TrimSpace(input[start:]))
		}
		headerEnd := start + header[1]
		kindText := strings.ToUpper(strings.Join(strings.Fields(input[start:headerEnd]), " "))
		kind := strings.Fields(kindText)[0]
		if strings.HasPrefix(kindText, "REMOVE ALL") {
			kind = "REMOVE ALL"
		}
		next := findNextUserTagOperation(input, headerEnd)
		end := len(input)
		if next >= 0 {
			end = next
		}
		expression := strings.TrimSpace(input[headerEnd:end])
		if kind == "REMOVE ALL" {
			if expression != "" {
				return nil, fmt.Errorf("REMOVE ALL TAGS cannot have a value")
			}
		} else if expression == "" {
			return nil, fmt.Errorf("%s TAGS requires a value", kind)
		}
		operations = append(operations, userTagOperation{kind: kind, expression: expression})
		if next < 0 {
			break
		}
		start = next
	}
	if len(operations) == 0 {
		return nil, fmt.Errorf("ALTER USER requires at least one tag operation")
	}
	return operations, nil
}

func findNextUserTagOperation(input string, from int) int {
	var quote byte
	paren, bracket, brace := 0, 0, 0
	for i := from; i < len(input); i++ {
		ch := input[i]
		if quote != 0 {
			if ch == '\\' && quote != '`' && i+1 < len(input) {
				i++
				continue
			}
			if ch == quote {
				if i+1 < len(input) && input[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		switch ch {
		case '\'', '"', '`':
			quote = ch
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		}
		if paren == 0 && bracket == 0 && brace == 0 && (ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r') {
			candidate := i + 1
			for candidate < len(input) && (input[candidate] == ' ' || input[candidate] == '\t' || input[candidate] == '\n' || input[candidate] == '\r') {
				candidate++
			}
			if header := userTagOperationHeaderRE.FindStringIndex(input[candidate:]); header != nil && header[0] == 0 {
				return candidate
			}
		}
	}
	return -1
}

func (s *Server) createAuthRule(replace bool, name string, ifNotExists bool, condition string, enabled bool) (*cypher.Result, bool, error) {
	if replace && ifNotExists {
		return nil, true, fmt.Errorf("CREATE OR REPLACE AUTH RULE cannot be combined with IF NOT EXISTS")
	}
	if err := validateAuthRuleCondition(condition); err != nil {
		return nil, true, err
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if s.authRules == nil {
		s.authRules = map[string]AuthRule{}
	}
	old, exists := s.authRules[name]
	if exists && !replace {
		if ifNotExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("auth rule %q already exists", name)
	}
	rule := AuthRule{Name: name, Condition: strings.TrimSpace(condition), Enabled: enabled}
	if !replace {
		rule.Roles = append([]string(nil), old.Roles...)
	}
	s.authRules[name] = rule
	if err := s.persistUsersLocked(); err != nil {
		if exists {
			s.authRules[name] = old
		} else {
			delete(s.authRules, name)
		}
		return nil, true, fmt.Errorf("persist auth rule: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func (s *Server) alterAuthRule(name string, ifExists bool, options string) (*cypher.Result, bool, error) {
	enabledRE := regexp.MustCompile(`(?is)^SET\s+ENABLED\s+(TRUE|FALSE)\b`)
	conditionRE := regexp.MustCompile(`(?is)^\s*SET\s+CONDITION\s+(.+?)\s*$`)
	options = strings.TrimSpace(options)
	enabledStart, enabledEnd, enabledValue := findAuthRuleEnabledClause(options, enabledRE)
	conditionOptions := options
	if enabledStart >= 0 {
		conditionOptions = strings.TrimSpace(options[:enabledStart] + " " + options[enabledEnd:])
	}
	conditionMatch := conditionRE.FindStringSubmatch(conditionOptions)
	if conditionMatch == nil && enabledStart < 0 {
		return nil, true, fmt.Errorf("ALTER AUTH RULE requires SET CONDITION or SET ENABLED")
	}
	if conditionMatch != nil {
		if err := validateAuthRuleCondition(conditionMatch[1]); err != nil {
			return nil, true, err
		}
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	rule, exists := s.authRules[name]
	if !exists {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("auth rule %q does not exist", name)
	}
	before := rule
	if conditionMatch != nil {
		rule.Condition = strings.TrimSpace(conditionMatch[1])
	}
	if enabledStart >= 0 {
		rule.Enabled = strings.EqualFold(enabledValue, "TRUE")
	}
	s.authRules[name] = rule
	if err := s.persistUsersLocked(); err != nil {
		s.authRules[name] = before
		return nil, true, fmt.Errorf("persist auth rule: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func findAuthRuleEnabledClause(input string, clausePattern *regexp.Regexp) (int, int, string) {
	paren, bracket, brace := 0, 0, 0
	for index := 0; index < len(input); index++ {
		if end, ok := skipCypherLiteral(input, index); ok {
			index = end - 1
			continue
		}
		if paren == 0 && bracket == 0 && brace == 0 &&
			(input[index] == 'S' || input[index] == 's') &&
			(index == 0 || isCypherWhitespace(input[index-1])) {
			if match := clausePattern.FindStringSubmatchIndex(input[index:]); match != nil {
				return index, index + match[1], input[index+match[2] : index+match[3]]
			}
		}
		switch input[index] {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		}
	}
	return -1, -1, ""
}

func isCypherWhitespace(value byte) bool {
	switch value {
	case ' ', '\t', '\n', '\r':
		return true
	default:
		return false
	}
}

func (s *Server) dropAuthRule(name string, ifExists bool) (*cypher.Result, bool, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	rule, exists := s.authRules[name]
	if !exists {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("auth rule %q does not exist", name)
	}
	delete(s.authRules, name)
	if err := s.persistUsersLocked(); err != nil {
		s.authRules[name] = rule
		return nil, true, fmt.Errorf("persist auth rule: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func (s *Server) renameAuthRule(oldName, newName string, ifExists bool) (*cypher.Result, bool, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	rule, exists := s.authRules[oldName]
	if !exists {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("auth rule %q does not exist", oldName)
	}
	if _, exists := s.authRules[newName]; exists {
		return nil, true, fmt.Errorf("auth rule %q already exists", newName)
	}
	delete(s.authRules, oldName)
	rule.Name = newName
	s.authRules[newName] = rule
	if err := s.persistUsersLocked(); err != nil {
		delete(s.authRules, newName)
		rule.Name = oldName
		s.authRules[oldName] = rule
		return nil, true, fmt.Errorf("persist auth rule: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func (s *Server) changeAuthRuleRoles(roleSpec, ruleSpec string, grant bool) (*cypher.Result, bool, error) {
	roles := splitPrivilegeNames(roleSpec)
	ruleNames := splitPrivilegeNames(ruleSpec)
	if len(roles) == 0 || len(ruleNames) == 0 {
		return nil, true, fmt.Errorf("at least one role and auth rule are required")
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	for _, role := range roles {
		if !builtinRole(role) {
			if _, exists := s.rolePrivileges[roleKey(role)]; !exists {
				return nil, true, fmt.Errorf("role %q does not exist", role)
			}
		}
		if grant && roleHasDeniedPrivileges(s.rolePrivileges[roleKey(role)]) {
			return nil, true, fmt.Errorf("role %q has denied privileges and cannot be assigned to an auth rule", role)
		}
	}
	for _, ruleName := range ruleNames {
		if _, exists := s.authRules[ruleName]; !exists {
			return nil, true, fmt.Errorf("auth rule %q does not exist", ruleName)
		}
	}
	before := make(map[string]AuthRule, len(s.authRules))
	for name, rule := range s.authRules {
		rule.Roles = append([]string(nil), rule.Roles...)
		before[name] = rule
	}
	for _, ruleName := range ruleNames {
		rule := s.authRules[ruleName]
		if grant {
			rule.Roles = appendUniqueRoleNames(rule.Roles, roles...)
		} else {
			filtered := rule.Roles[:0]
			for _, existing := range rule.Roles {
				remove := false
				for _, role := range roles {
					if existing == role {
						remove = true
						break
					}
				}
				if !remove {
					filtered = append(filtered, existing)
				}
			}
			rule.Roles = filtered
		}
		s.authRules[ruleName] = rule
	}
	if err := s.persistUsersLocked(); err != nil {
		s.authRules = before
		return nil, true, fmt.Errorf("persist auth rule role assignment: %w", err)
	}
	return &cypher.Result{}, true, nil
}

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
				privileges := privilegesForRole(s.rolePrivileges, role)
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
			privileges := privilegesForRole(s.rolePrivileges, role)
			sortPrivileges(privileges)
			for _, privilege := range privileges {
				access := "GRANTED"
				if strings.EqualFold(privilege.Effect, "DENY") {
					access = "DENIED"
				}
				row := []any{access, privilegeDisplayAction(privilege.Action), strings.ToLower(privilege.Scope), privilege.Graph, privilegeDisplaySegment(privilege), role, privilege.Immutable, name}
				result.Rows = append(result.Rows, row)
				result.RawRows = append(result.RawRows, row)
			}
		}
	}
	return result, nil
}

func privilegesForRole(rolePrivileges map[string][]Privilege, role string) []Privilege {
	custom := rolePrivileges[roleKey(role)]
	if builtinRole(role) {
		privileges := builtinRolePrivileges(role)
		return append(privileges, custom...)
	}
	if isPublicRole(role) {
		if privileges, exists := rolePrivileges["public"]; exists {
			return append([]Privilege(nil), privileges...)
		}
		return defaultPublicPrivileges()
	}
	return append([]Privilege(nil), custom...)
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

func (s *Server) changeUserTags(name, operation, expression string, params cypher.Params) (*cypher.Result, bool, error) {
	operation = strings.ToUpper(strings.TrimSpace(operation))
	return s.changeUserTagsOperations(name, []userTagOperation{{kind: operation, expression: expression}}, params)
}

func (s *Server) changeUserTagsOperations(name string, operations []userTagOperation, params cypher.Params) (*cypher.Result, bool, error) {
	return s.changeUsersTagsOperations([]string{name}, false, operations, params)
}

func validateAlterUsersTagOperationOrder(operations []userTagOperation) error {
	if len(operations) == 0 {
		return fmt.Errorf("ALTER USERS requires at least one tag operation")
	}
	order := map[string]int{"REMOVE": 0, "REMOVE ALL": 0, "ADD": 1, "SET": 2}
	previous := -1
	for _, operation := range operations {
		current, ok := order[strings.ToUpper(strings.TrimSpace(operation.kind))]
		if !ok {
			return fmt.Errorf("unsupported ALTER USERS tag operation %q", operation.kind)
		}
		if current < previous {
			return fmt.Errorf("ALTER USERS tag operations must be ordered REMOVE, ADD, then SET")
		}
		previous = current
	}
	return nil
}

func (s *Server) changeUsersTagsOperations(names []string, ifExists bool, operations []userTagOperation, params cypher.Params) (*cypher.Result, bool, error) {
	if len(operations) == 0 {
		return nil, true, fmt.Errorf("at least one user tag operation is required")
	}
	for i := range operations {
		operations[i].kind = strings.ToUpper(strings.TrimSpace(operations[i].kind))
		if operations[i].kind == "REMOVE ALL" {
			continue
		}
		tags, err := evaluateUserTags(operations[i].expression, params)
		if err != nil {
			return nil, true, err
		}
		operations[i].tags = tags
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	type userChange struct {
		name string
		user User
	}
	changes := make([]userChange, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, rawName := range names {
		name := unquoteAdminIdentifier(rawName)
		if seen[name] {
			continue
		}
		seen[name] = true
		user, exists := s.users[name]
		if !exists {
			if ifExists {
				continue
			}
			return nil, true, fmt.Errorf("user %q does not exist", name)
		}
		changes = append(changes, userChange{name: name, user: user})
	}
	if len(changes) == 0 {
		return &cypher.Result{}, true, nil
	}
	for _, change := range changes {
		user := change.user
		for _, operation := range operations {
			switch strings.ToUpper(strings.TrimSpace(operation.kind)) {
			case "SET":
				user.Tags = append([]string(nil), operation.tags...)
			case "ADD":
				user.Tags = appendUniqueStrings(user.Tags, operation.tags...)
			case "REMOVE":
				user.Tags = removeStrings(user.Tags, operation.tags)
			case "REMOVE ALL":
				user.Tags = nil
			default:
				return nil, true, fmt.Errorf("unsupported user tag operation %q", operation.kind)
			}
		}
		s.users[change.name] = user
	}
	if err := s.persistUsersLocked(); err != nil {
		for _, change := range changes {
			s.users[change.name] = change.user
		}
		return nil, true, fmt.Errorf("persist user tags: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func evaluateUserTags(expression string, params cypher.Params) ([]string, error) {
	query, err := cypher.Parse("RETURN " + expression + " AS tags")
	if err != nil {
		return nil, fmt.Errorf("invalid user tags: %w", err)
	}
	if err := cypher.AnalyzeQuery(query); err != nil {
		return nil, fmt.Errorf("invalid user tags: %w", err)
	}
	result, err := cypher.ExecParams(graph.New(), query, params)
	if err != nil {
		return nil, fmt.Errorf("invalid user tags: %w", err)
	}
	if result.RowCount() != 1 || len(result.Rows[0]) == 0 {
		return nil, fmt.Errorf("tag operation must evaluate to a string or list of strings")
	}
	return userTagValues(result.Rows[0][0])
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

func userTagValues(value any) ([]string, error) {
	var values []any
	switch typed := value.(type) {
	case string:
		values = []any{typed}
	case []any:
		values = typed
	case []string:
		for _, item := range typed {
			values = append(values, item)
		}
	default:
		return nil, fmt.Errorf("SET TAGS must evaluate to a string or list of strings")
	}
	tags := make([]string, 0, len(values))
	for _, value := range values {
		tag, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("user tags must be strings")
		}
		if !containsStringExact(tags, tag) {
			tags = append(tags, tag)
		}
	}
	return tags, nil
}

func containsStringExact(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

var nativeUserTagsCallRE = regexp.MustCompile(`(?i)\babac\.native\.user_tags\s*\(\s*\)`)
var pluginUserTagsCallRE = regexp.MustCompile(`(?i)\babac\.plugin\.user_tags\s*\(\s*\)`)
var oidcUserAttributePrefixRE = regexp.MustCompile(`(?i)\babac\.oidc\.user_attribute\s*\(`)

var authRuleFunctionAllowlist = map[string]bool{
	"all": true, "allreduce": true, "any": true, "isempty": true, "none": true, "single": true,
	"head": true, "last": true, "reduce": true, "range": true, "reverse": true, "tail": true,
	"abs": true, "ceil": true, "floor": true, "isnan": true, "round": true, "sign": true,
	"tobooleanlist": true, "tofloatlist": true, "tointegerlist": true, "tostringlist": true,
	"btrim": true, "lower": true, "tolower": true, "upper": true, "toupper": true,
	"trim": true, "ltrim": true, "rtrim": true, "split": true, "replace": true,
	"tostring": true, "tostringornull": true, "tointeger": true, "tointegerornull": true,
	"tofloat": true, "tofloatornull": true, "toboolean": true, "tobooleanornull": true,
	"char_length": true, "character_length": true, "nullif": true, "coalesce": true,
	"size": true, "left": true, "right": true, "substring": true,
	"date": true, "datetime": true, "localdatetime": true,
	"time": true, "localtime": true, "duration": true,
	"duration.between": true, "duration.indays": true, "duration.inmonths": true, "duration.inseconds": true,
	"date.transaction":          true,
	"date.truncate":             true,
	"datetime.transaction":      true,
	"datetime.truncate":         true,
	"localdatetime.transaction": true,
	"localdatetime.truncate":    true,
	"localtime.transaction":     true,
	"localtime.truncate":        true,
	"time.transaction":          true,
	"time.truncate":             true,
	"abac.oidc.user_attribute":  true,
}

func validateAuthRuleCondition(condition string) error {
	condition = strings.TrimSpace(condition)
	if condition == "" {
		return fmt.Errorf("CREATE AUTH RULE requires a condition")
	}
	withoutTags := replaceCypherCallsOutsideLiterals(condition, nativeUserTagsCallRE, func(string) string { return "[]" })
	withoutTags = replaceCypherCallsOutsideLiterals(withoutTags, pluginUserTagsCallRE, func(string) string { return "[]" })
	withoutAttributes, err := replaceOIDCUserAttributes(withoutTags, nil, true)
	if err != nil {
		return fmt.Errorf("invalid auth-rule OIDC attribute accessor: %w", err)
	}
	if authRuleHasUnsupportedTemporalClock(withoutAttributes.query) {
		return fmt.Errorf("auth-rule temporal functions must use an explicit input or the transaction clock")
	}
	abacPrefix := regexp.MustCompile(`(?i)\babac\.`)
	unsupportedABACProvider := false
	replaceCypherCallsOutsideLiterals(withoutAttributes.query, abacPrefix, func(string) string {
		unsupportedABACProvider = true
		return ""
	})
	if unsupportedABACProvider {
		return fmt.Errorf("unsupported auth-rule attribute provider")
	}
	for _, call := range cypherCallNamesOutsideLiterals(withoutAttributes.query) {
		name := strings.ToLower(call)
		if !authRuleFunctionAllowlist[name] {
			return fmt.Errorf("function %q is not permitted in an auth-rule condition", call)
		}
	}
	query, err := cypher.Parse("CYPHER 25 RETURN (" + replaceNativeUserTags(withoutAttributes.query) + ") AS allowed")
	if err != nil {
		return fmt.Errorf("invalid auth-rule condition: %w", err)
	}
	if len(query.Clauses) != 1 {
		return fmt.Errorf("invalid auth-rule condition: expected one boolean expression")
	}
	projection, ok := query.Clauses[0].(cypher.ReturnClause)
	if !ok || len(projection.Items) != 1 || projection.Items[0].Expr == nil {
		return fmt.Errorf("invalid auth-rule condition: expected one boolean expression")
	}
	// Neo4j defers semantic/type validation here: any syntactically valid,
	// allowlisted expression can be stored. A non-boolean value or evaluation
	// error therefore fails closed in authRuleMatchesContextAt instead of
	// rejecting CREATE/ALTER AUTH RULE eagerly.
	return nil
}

func authRuleMatches(rule AuthRule, tags []string) bool {
	return authRuleMatchesContext(rule, tags, nil)
}

func authRuleMatchesUser(rule AuthRule, user User) bool {
	return authRuleMatchesContext(rule, user.Tags, user.OIDCClaims)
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
	usesNative := false
	replaceCypherCallsOutsideLiterals(rule.Condition, nativeUserTagsCallRE, func(call string) string {
		usesNative = true
		return call
	})
	usesOIDC := false
	replaceCypherCallsOutsideLiterals(rule.Condition, oidcUserAttributePrefixRE, func(call string) string {
		usesOIDC = true
		return call
	})
	usesPlugin := false // there are no authorization plugins
	replaceCypherCallsOutsideLiterals(rule.Condition, pluginUserTagsCallRE, func(call string) string {
		usesPlugin = true
		return call
	})
	if usesPlugin || usesNative && !providers["native"] || usesOIDC && !providers["oidc"] {
		return false
	}
	return authRuleMatchesContextAt(rule, user.Tags, user.OIDCClaims, transactionTime)
}

func authRuleMatchesContext(rule AuthRule, tags []string, claims map[string]any) bool {
	return authRuleMatchesContextAt(rule, tags, claims, time.Now())
}

func authRuleMatchesContextAt(rule AuthRule, tags []string, claims map[string]any, transactionTime time.Time) bool {
	rewritten, err := replaceOIDCUserAttributes(rule.Condition, claims, false)
	if err != nil {
		return false
	}
	queryText := "CYPHER 25 RETURN (" + replaceNativeUserTags(rewritten.query) + ") AS allowed"
	query, err := cypher.Parse(queryText)
	if err != nil {
		return false
	}
	params := cypher.Params{
		"__gql_auth_tags":           stringListAsAny(tags),
		cypher.TransactionTimeParam: transactionTime,
		cypher.CypherVersionParam:   "25",
	}
	for key, value := range rewritten.params {
		params[key] = value
	}
	result, err := cypher.ExecParams(graph.New(), query, params)
	if err != nil || result.RowCount() != 1 || len(result.Rows[0]) != 1 {
		return false
	}
	allowed, ok := result.Rows[0][0].(bool)
	return ok && allowed
}

type rewrittenOIDCAttributes struct {
	query  string
	params cypher.Params
}

func replaceOIDCUserAttributes(condition string, claims map[string]any, validateOnly bool) (rewrittenOIDCAttributes, error) {
	var query strings.Builder
	params := cypher.Params{}
	for index := 0; index < len(condition); {
		if end, ok := skipCypherLiteral(condition, index); ok {
			query.WriteString(condition[index:end])
			index = end
			continue
		}
		match := oidcUserAttributePrefixRE.FindStringIndex(condition[index:])
		if match == nil || match[0] != 0 {
			query.WriteByte(condition[index])
			index++
			continue
		}
		open := index + match[1] - 1
		close, ok := matchingCypherParen(condition, open)
		if !ok {
			return rewrittenOIDCAttributes{}, fmt.Errorf("unterminated abac.oidc.user_attribute() call")
		}
		argument := strings.TrimSpace(condition[open+1 : close])
		if argument == "" || hasTopLevelComma(argument) {
			return rewrittenOIDCAttributes{}, fmt.Errorf("abac.oidc.user_attribute() expects one STRING argument")
		}
		if validateOnly {
			if err := validateAuthRuleClaimKeyExpression(argument); err != nil {
				return rewrittenOIDCAttributes{}, err
			}
			query.WriteString("null")
		} else {
			query.WriteString("$__gql_auth_oidc_claims[")
			query.WriteString(argument)
			query.WriteByte(']')
		}
		index = close + 1
	}
	if !validateOnly {
		params["__gql_auth_oidc_claims"] = claims
	}
	return rewrittenOIDCAttributes{query: query.String(), params: params}, nil
}

func validateAuthRuleClaimKeyExpression(argument string) error {
	query, err := cypher.Parse("RETURN (" + argument + ") AS claimKey")
	if err != nil {
		return fmt.Errorf("invalid OIDC claim-key expression: %w", err)
	}
	if err := cypher.AnalyzeQuery(query); err != nil {
		return fmt.Errorf("invalid OIDC claim-key expression: %w", err)
	}
	if authRuleHasUnsupportedTemporalClock(argument) {
		return fmt.Errorf("OIDC claim-key temporal functions must use an explicit input or the transaction clock")
	}
	for _, call := range cypherCallNamesOutsideLiterals(argument) {
		name := strings.ToLower(call)
		if !authRuleFunctionAllowlist[name] {
			return fmt.Errorf("function %q is not permitted in an OIDC claim-key expression", call)
		}
	}
	nestedABACAccessor := false
	replaceCypherCallsOutsideLiterals(argument, regexp.MustCompile(`(?i)\babac\.`), func(string) string {
		nestedABACAccessor = true
		return ""
	})
	if nestedABACAccessor {
		return fmt.Errorf("nested ABAC accessors are not permitted in an OIDC claim-key expression")
	}
	return nil
}

func authRuleHasUnsupportedTemporalClock(input string) bool {
	pattern := regexp.MustCompile(`(?i)\b(?:date|datetime|localdatetime|localtime|time)\s*\(\s*\)|\b(?:date|datetime|localdatetime|localtime|time)\.statement\s*\(`)
	found := false
	replaceCypherCallsOutsideLiterals(input, pattern, func(string) string {
		found = true
		return ""
	})
	return found
}

func matchingCypherParen(input string, open int) (int, bool) {
	depth := 0
	for index := open; index < len(input); {
		if end, ok := skipCypherLiteral(input, index); ok {
			index = end
			continue
		}
		switch input[index] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return index, true
			}
		}
		index++
	}
	return 0, false
}

func skipCypherLiteral(input string, start int) (int, bool) {
	if start >= len(input) || (input[start] != '\'' && input[start] != '"' && input[start] != '`') {
		return start, false
	}
	quote := input[start]
	for index := start + 1; index < len(input); index++ {
		if input[index] == '\\' && quote != '`' && index+1 < len(input) {
			index++
			continue
		}
		if input[index] != quote {
			continue
		}
		if index+1 < len(input) && input[index+1] == quote {
			index++
			continue
		}
		return index + 1, true
	}
	return len(input), true
}

func hasTopLevelComma(input string) bool {
	paren, bracket, brace := 0, 0, 0
	for index := 0; index < len(input); index++ {
		if end, ok := skipCypherLiteral(input, index); ok {
			index = end - 1
			continue
		}
		switch input[index] {
		case '(':
			paren++
		case ')':
			paren--
		case '[':
			bracket++
		case ']':
			bracket--
		case '{':
			brace++
		case '}':
			brace--
		case ',':
			if paren == 0 && bracket == 0 && brace == 0 {
				return true
			}
		}
	}
	return false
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

func replaceNativeUserTags(condition string) string {
	return replaceCypherCallsOutsideLiterals(condition, nativeUserTagsCallRE, func(string) string { return "$__gql_auth_tags" })
}

func replaceCypherCallsOutsideLiterals(input string, callPattern *regexp.Regexp, replace func(string) string) string {
	var output strings.Builder
	for index := 0; index < len(input); {
		current := input[index]
		if current == '\'' || current == '"' || current == '`' {
			quote := current
			start := index
			index++
			for index < len(input) {
				if input[index] == '\\' && quote != '`' && index+1 < len(input) {
					index += 2
					continue
				}
				if input[index] == quote {
					if index+1 < len(input) && input[index+1] == quote {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			output.WriteString(input[start:index])
			continue
		}
		if match := callPattern.FindStringIndex(input[index:]); match != nil && match[0] == 0 {
			call := input[index : index+match[1]]
			output.WriteString(replace(call))
			index += match[1]
			continue
		}
		output.WriteByte(current)
		index++
	}
	return output.String()
}

var operatorWords = map[string]bool{
	"and": true, "or": true, "xor": true, "not": true, "in": true, "with": true, "contains": true, "where": true,
	"case": true, "when": true, "then": true, "else": true,
}

func cypherCallNamesOutsideLiterals(input string) []string {
	pattern := regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_.]*)\s*\(`)
	var names []string
	replaceCypherCallsOutsideLiterals(input, pattern, func(call string) string {
		// A parenthesis after an operator does not open the arguments of a call.
		if match := pattern.FindStringSubmatch(call); len(match) > 1 && !operatorWords[strings.ToLower(match[1])] {
			names = append(names, match[1])
		}
		return call
	})
	return names
}

func stringListAsAny(values []string) []any {
	result := make([]any, len(values))
	for index, value := range values {
		result[index] = value
	}
	return result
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
