package boltserver

import (
	"encoding/hex"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"math/big"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var privilegePlainNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var privilegeRightPropertyComparisonRE = regexp.MustCompile(`(?is)^(.+?)\s*(<=|>=|<>|=|<|>)\s*((?:[A-Za-z_][A-Za-z0-9_]*|` + "`[^`]+`" + `)\s*\.\s*(?:[A-Za-z_][A-Za-z0-9_]*|` + "`[^`]+`" + `))\s*$`)

func canonicalizePrivilegePredicate(predicate string) string {
	parts := splitPrivilegePredicateAnd(predicate)
	for i, part := range parts {
		match := privilegeRightPropertyComparisonRE.FindStringSubmatch(strings.TrimSpace(part))
		if match == nil {
			parts[i] = strings.TrimSpace(part)
			continue
		}
		operator := map[string]string{"=": "=", "<>": "<>", "<": ">", "<=": ">=", ">": "<", ">=": "<="}[match[2]]
		parts[i] = strings.TrimSpace(match[3]) + " " + operator + " " + strings.TrimSpace(match[1])
	}
	return strings.Join(parts, " AND ")
}

func splitPrivilegePredicateAnd(predicate string) []string {
	var parts []string
	start, paren, bracket, brace := 0, 0, 0, 0
	var quote byte
	for i := 0; i < len(predicate); i++ {
		c := predicate[i]
		if quote != 0 {
			if c == quote {
				if i+1 < len(predicate) && predicate[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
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
		}
		if paren == 0 && bracket == 0 && brace == 0 && i+3 <= len(predicate) && strings.EqualFold(predicate[i:i+3], "AND") &&
			(i == 0 || !isPrivilegePredicateWord(predicate[i-1])) && (i+3 == len(predicate) || !isPrivilegePredicateWord(predicate[i+3])) {
			parts = append(parts, predicate[start:i])
			start = i + 3
			i += 2
		}
	}
	return append(parts, predicate[start:])
}

func isPrivilegePredicateWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func (s *Server) executeAdminQuery(query string) (*cypher.Result, bool, error) {
	return s.executeAdminQueryWithParams(nil, query, nil)
}

func (s *Server) executeAdminQueryFor(requester *connState, query string) (*cypher.Result, bool, error) {
	return s.executeAdminQueryWithParams(requester, query, nil)
}

func requesterBearerToken(requester *connState) string {
	if requester == nil {
		return ""
	}
	return requester.remoteBearerToken
}

func executeAlterDefaultLanguage(manager *db.Manager, query string) (*cypher.Result, bool, error) {
	match := alterDefaultLanguageRE.FindStringSubmatch(query)
	if match == nil {
		return nil, false, nil
	}
	if manager == nil {
		return nil, true, fmt.Errorf("database administration requires a catalog server")
	}
	databaseName := unquoteAdminIdentifier(match[1])
	if match[2] != "" && !manager.HasDatabase(databaseName) {
		return &cypher.Result{}, true, nil
	}
	return &cypher.Result{}, true, manager.SetDefaultLanguage(databaseName, "CYPHER "+match[3])
}

func (s *Server) executeAdminQueryWithParams(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	var commentErr error
	query, commentErr = cypher.StripComments(query)
	if commentErr != nil {
		return nil, true, commentErr
	}
	query = normalizeCreateDatabaseTopologyOptions(query)
	if option, baseQuery, ok, err := parseDatabaseWaitOption(query); err != nil {
		return nil, true, err
	} else if ok && databaseLifecycleCommandRE.MatchString(baseQuery) {
		if err := validateDatabaseLifecycleRequest(baseQuery); err != nil {
			return nil, true, err
		}
		return s.executeDatabaseLifecycleWithWait(requester, baseQuery, params, option)
	} else if !ok && requester != nil && requester.connectionID != "" && databaseLifecycleCommandRE.MatchString(strings.TrimSpace(query)) {
		baseQuery := strings.TrimSpace(strings.TrimSuffix(query, ";"))
		if err := validateDatabaseLifecycleRequest(baseQuery); err != nil {
			return nil, true, err
		}
		return s.executeDatabaseLifecycleWithWait(requester, baseQuery, params, databaseWaitOption{mode: "NOWAIT"})
	}
	return s.executeAdminQueryCoreWithParams(requester, query, params)
}

func (s *Server) showPipelineWithSelectedDatabase(requester *connState, query, prefix string, source *cypher.Result, params cypher.Params) (*cypher.Result, bool, error) {
	var selected *db.DB
	var err error
	if requester != nil {
		if s.manager != nil && strings.EqualFold(requester.database, "system") {
			selected, err = s.manager.Get(s.manager.DefaultName())
		} else {
			selected, err = s.selectedDB(requester)
		}
	} else if s.manager != nil {
		selected, err = s.manager.Get(s.manager.DefaultName())
	} else {
		selected = s.db
	}
	if err != nil {
		if s.db == nil && s.manager == nil {
			return db.ShowAdminPipeline(query, prefix, source, params)
		}
		return nil, true, err
	}
	if selected == nil {
		if s.db == nil && s.manager == nil {
			return db.ShowAdminPipeline(query, prefix, source, params)
		}
		return nil, true, fmt.Errorf("database is not configured")
	}
	return selected.ShowAdminPipelineWithCypher(query, prefix, source, params)
}

// filterAliasTargetVisibility preserves the alias row while hiding its target
// unless the requesting user can access the target graph. For a remote alias,
// ACCESS is granted on the alias itself; for a local alias it is granted on
// the resolved local database. This filtering happens before YIELD/WHERE so a
// caller cannot recover a hidden target by filtering or projecting it.
func (s *Server) filterAliasTargetVisibility(requester *connState, source *cypher.Result) *cypher.Result {
	if source == nil || requester == nil || !s.authEnabled() {
		return source
	}
	result := &cypher.Result{
		Columns: append([]string(nil), source.Columns...),
		Rows:    make([][]any, len(source.Rows)),
	}
	databaseColumn, locationColumn, nameColumn := -1, -1, -1
	for index, column := range source.Columns {
		switch strings.ToLower(column) {
		case "database":
			databaseColumn = index
		case "location":
			locationColumn = index
		case "name":
			nameColumn = index
		}
	}
	for index, sourceRow := range source.Rows {
		row := append([]any(nil), sourceRow...)
		if databaseColumn >= 0 && databaseColumn < len(row) && row[databaseColumn] != nil {
			target := fmt.Sprint(row[databaseColumn])
			if locationColumn >= 0 && locationColumn < len(row) && strings.EqualFold(fmt.Sprint(row[locationColumn]), "REMOTE") && nameColumn >= 0 && nameColumn < len(row) {
				target = fmt.Sprint(row[nameColumn])
			}
			if !s.databaseNameVisibleTo(requester, target) {
				row[databaseColumn] = nil
			}
		}
		result.Rows[index] = row
	}
	if len(source.RawRows) == len(source.Rows) {
		result.RawRows = make([][]any, len(source.RawRows))
		for index, row := range result.Rows {
			result.RawRows[index] = append([]any(nil), row...)
		}
	}
	return result
}

func (s *Server) executeAdminQueryCoreWithParams(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	versionless := adminCypherPrefixRE.ReplaceAllString(query, "")
	if adminCypherPrefixRE.MatchString(query) && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(versionless)), "SHOW ") {
		fields := strings.Fields(strings.TrimSpace(query))
		if len(fields) >= 2 {
			versionParams := make(cypher.Params, len(params)+1)
			for key, value := range params {
				versionParams[key] = value
			}
			versionParams[cypher.CypherVersionParam] = fields[1]
			params = versionParams
			query = strings.TrimSpace(versionless)
		}
	}
	if procedure, ok := systemUpgradeProcedureCall(query); ok {
		if requester == nil || !strings.EqualFold(requester.database, "system") {
			return nil, true, fmt.Errorf("This is an administration command and it should be executed against the system database: %s", procedure)
		}
		if !isBareSystemUpgradeProcedureCall(query) {
			backing := s.db
			if s.manager != nil {
				var err error
				backing, err = s.manager.Get(s.manager.DefaultName())
				if err != nil {
					return nil, true, err
				}
			}
			if backing == nil {
				return nil, true, fmt.Errorf("system database procedure execution requires a backing database")
			}
			result, err := backing.QueryParams(query, params)
			return result, true, err
		}
		if procedure == "dbms.upgradeStatus" {
			return &cypher.Result{
				Columns: []string{"status", "description", "resolution"},
				Rows:    [][]any{{"CURRENT", "The sub-graph is already at the current version", "nothing to do"}},
			}, true, nil
		}
		return &cypher.Result{
			Columns: []string{"status", "upgradeResult"},
			Rows:    [][]any{{"CURRENT", "nothing to do"}},
		}, true, nil
	}
	if result, handled, err := s.executeShowTerminateTransactions(requester, query, params); handled || err != nil {
		return result, handled, err
	}
	query = showServerSingularRE.ReplaceAllString(query, `${1}SERVERS${2}`)
	// FOR-pattern selectors share the graph-pattern grammar regardless of
	// whether the graph is named or resolved from the user's home database.
	query = privilegeHomePatternScopeRE.ReplaceAllString(query, `${1} ON GRAPH HOME${2}`)
	if match := alterUsersTagsRE.FindStringSubmatch(query); match != nil {
		if !s.authEnabled() {
			return nil, true, fmt.Errorf("user administration requires authentication")
		}
		operations, err := parseUserTagOperations(match[3])
		if err != nil {
			return nil, true, err
		}
		if err := validateAlterUsersTagOperationOrder(operations); err != nil {
			return nil, true, err
		}
		return s.changeUsersTagsOperations(splitPrivilegeNames(match[1]), match[2] != "", operations, params)
	}
	query = privilegeImmutableRevokeRE.ReplaceAllString(query, "$1 $2 IMMUTABLE")
	if match := showFunctionsExecutableRE.FindStringSubmatch(query); match != nil {
		return s.showFunctionsExecutable(requester, query, match)
	}
	if match := showProceduresExecutableRE.FindStringSubmatch(query); match != nil {
		return s.showProceduresExecutable(requester, query, match)
	}
	if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "SHOW TRANSACTIONS") && requester != nil {
		return s.showAuthorizedTransactions(requester, query, params)
	}
	if match := terminateTransactionsRE.FindStringSubmatch(query); match != nil {
		return s.terminateTransactions(match[1], requester, params)
	}
	trimmed := strings.TrimSpace(strings.TrimSuffix(query, ";"))
	if showSettingsRE.MatchString(trimmed) {
		return s.showSettings(requester, query, trimmed, params)
	}
	if result, handled, err := s.executeTopologyProcedure(requester, trimmed, params); handled {
		return result, true, err
	}
	if m := alterCurrentUserRE.FindStringSubmatch(query); m != nil {
		oldPassword, newPassword, err := parseCurrentUserPasswords(m[1], params)
		if err != nil {
			return nil, true, err
		}
		return s.alterCurrentUser(requester, oldPassword, newPassword)
	}
	if (showUsersRE.MatchString(query) || showUsersWithAuthRE.MatchString(query) || showUsersPipelineRE.MatchString(query) || showRolesRE.MatchString(query) || showPrivilegesRE.MatchString(query) || showUserPrivilegesRE.MatchString(query) || showAuthRulePrivilegesRE.MatchString(query) || createAuthRuleRE.MatchString(query) || alterAuthRuleRE.MatchString(query) || dropAuthRuleRE.MatchString(query) || renameAuthRuleRE.MatchString(query) || showAuthRulesRE.MatchString(query) || grantRoleToAuthRuleRE.MatchString(query) || revokeRoleFromAuthRuleRE.MatchString(query) || alterUserTagsRE.MatchString(query) || createUserRE.MatchString(query) || alterUserPasswordRE.MatchString(query) || alterUserAuthRE.MatchString(query) || alterUserStatusRE.MatchString(query) || alterUserHomeRE.MatchString(query) || alterUserRE.MatchString(query) || dropUserRE.MatchString(query) || createRoleRE.MatchString(query) || createImmutableRoleRE.MatchString(query) || createReplaceRoleRE.MatchString(query) || dropRoleRE.MatchString(query) || renameRoleRE.MatchString(query) || grantRoleRE.MatchString(query) || revokeRoleRE.MatchString(query) || privilegeRE.MatchString(query) || privilegePatternRE.MatchString(query) || privilegeRelationshipPatternRE.MatchString(query) || privilegePathRE.MatchString(query) || privilegeHomeRE.MatchString(query) || privilegeDBMSRE.MatchString(query) || privilegeLoadRE.MatchString(query)) && !s.authEnabled() && !isImmutablePrivilegeCommand(query) {
		return nil, true, fmt.Errorf("user administration requires authentication")
	}
	if match := createAuthRuleRE.FindStringSubmatch(query); match != nil {
		return s.createAuthRule(match[1] != "", unquoteAdminIdentifier(match[2]), match[3] != "", match[4], match[5] == "" || strings.EqualFold(match[5], "TRUE"))
	}
	if match := alterAuthRuleRE.FindStringSubmatch(query); match != nil {
		return s.alterAuthRule(unquoteAdminIdentifier(match[1]), match[2] != "", match[3])
	}
	if match := dropAuthRuleRE.FindStringSubmatch(query); match != nil {
		return s.dropAuthRule(unquoteAdminIdentifier(match[1]), match[2] != "")
	}
	if match := renameAuthRuleRE.FindStringSubmatch(query); match != nil {
		return s.renameAuthRule(unquoteAdminIdentifier(match[1]), unquoteAdminIdentifier(match[3]), match[2] != "")
	}
	if match := grantRoleToAuthRuleRE.FindStringSubmatch(query); match != nil {
		return s.changeAuthRuleRoles(match[1], match[2], true)
	}
	if match := revokeRoleFromAuthRuleRE.FindStringSubmatch(query); match != nil {
		return s.changeAuthRuleRoles(match[1], match[2], false)
	}
	if match := alterUserTagsRE.FindStringSubmatch(query); match != nil && isTagOnlyAlterUserCommand(query) {
		operations, err := parseUserTagOperations(match[2])
		if err != nil {
			return nil, true, err
		}
		return s.changeUserTagsOperations(unquoteAdminIdentifier(match[1]), operations, params)
	}
	if match := showAuthRulePrivilegesRE.FindStringSubmatch(query); match != nil {
		commands := regexp.MustCompile(`(?is)\bAS\s+(?:REVOKE\s+)?COMMANDS?\b`).MatchString(query)
		revoke := regexp.MustCompile(`(?is)\bAS\s+REVOKE\s+COMMANDS?\b`).MatchString(query)
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		yieldMatch := regexp.MustCompile(`(?is)\s+YIELD\b`).FindStringIndex(trimmedQuery)
		hasYield := yieldMatch != nil
		result, err := s.showAuthRulePrivileges(splitPrivilegeNames(match[1]), commands, revoke, hasYield)
		if err != nil {
			return nil, true, err
		}
		if hasYield {
			prefix := trimmedQuery[:yieldMatch[1]] + " "
			return s.showPipelineWithSelectedDatabase(requester, query, prefix, result, params)
		}
		return result, true, nil
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW USERS WHERE ") {
		tail := strings.TrimSpace(trimmed[len("SHOW USERS"):])
		pipeline := "SHOW USERS YIELD * " + tail
		return s.showPipelineWithSelectedDatabase(requester, pipeline, "SHOW USERS YIELD ", s.showUsers(), params)
	}
	if showAuthRulesRE.MatchString(query) {
		showRole, deniedRole := false, false
		if requester != nil {
			showRole, deniedRole = s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW ROLE"})
			showRole = showRole && !deniedRole
		}
		result := s.showAuthRules(regexp.MustCompile(`(?is)\bAS\s+COMMANDS?\b`).MatchString(query), showRole)
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		if yieldAt := strings.Index(strings.ToUpper(trimmedQuery), " YIELD "); yieldAt >= 0 {
			return s.showPipelineWithSelectedDatabase(requester, query, trimmedQuery[:yieldAt]+" YIELD ", result, params)
		}
		if whereAt := strings.Index(strings.ToUpper(trimmedQuery), " WHERE "); whereAt >= 0 {
			pipeline := "SHOW AUTH RULES YIELD *" + trimmedQuery[whereAt:]
			return s.showPipelineWithSelectedDatabase(requester, pipeline, "SHOW AUTH RULES YIELD ", result, params)
		}
		return result, true, nil
	}
	if showUsersRE.MatchString(query) {
		return s.showUsers(), true, nil
	}
	if showUsersAsCommandsRE.MatchString(query) {
		metadataVisible := false
		if requester != nil {
			granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW USER METADATA"})
			metadataVisible = granted && !denied
		}
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		yieldAt := strings.Index(strings.ToUpper(trimmedQuery), " YIELD ")
		withAuth := regexp.MustCompile(`(?is)\bWITH\s+AUTH\b`).MatchString(trimmedQuery)
		result, err := s.showUsersAsCommands(metadataVisible, withAuth)
		if err != nil {
			return nil, true, err
		}
		if yieldAt >= 0 {
			return s.showPipelineWithSelectedDatabase(requester, query, trimmedQuery[:yieldAt]+" YIELD ", result, params)
		}
		commands := &cypher.Result{Columns: []string{"command"}}
		for _, row := range result.Rows {
			commands.Rows = append(commands.Rows, []any{row[0]})
		}
		commands.RawRows = commands.Rows
		if whereAt := strings.Index(strings.ToUpper(trimmedQuery), " WHERE "); whereAt >= 0 {
			prefix := trimmedQuery[:whereAt] + " YIELD "
			pipeline := trimmedQuery[:whereAt] + " YIELD command" + trimmedQuery[whereAt:]
			return s.showPipelineWithSelectedDatabase(requester, pipeline, prefix, commands, params)
		}
		return commands, true, nil
	}
	if showUsersWithAuthRE.MatchString(query) {
		metadataVisible := false
		if requester != nil {
			granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW USER METADATA"})
			metadataVisible = granted && !denied
		}
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		yieldAt := strings.Index(strings.ToUpper(trimmedQuery), " YIELD ")
		result := s.showUsersWithAuth(yieldAt >= 0, metadataVisible)
		if yieldAt >= 0 {
			return s.showPipelineWithSelectedDatabase(requester, query, trimmedQuery[:yieldAt]+" YIELD ", result, params)
		}
		return result, true, nil
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW USERS WITH AUTH WHERE ") {
		metadataVisible := false
		if requester != nil {
			granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW USER METADATA"})
			metadataVisible = granted && !denied
		}
		tail := strings.TrimSpace(trimmed[len("SHOW USERS WITH AUTH"):])
		pipeline := "SHOW USERS WITH AUTH YIELD * " + tail
		return s.showPipelineWithSelectedDatabase(requester, pipeline, "SHOW USERS WITH AUTH YIELD ", s.showUsersWithAuth(false, metadataVisible), params)
	}
	if showUsersPipelineRE.MatchString(query) {
		metadataVisible := false
		if requester != nil {
			granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW USER METADATA"})
			metadataVisible = granted && !denied
		}
		return s.showPipelineWithSelectedDatabase(requester, query, "SHOW USERS YIELD ", s.showUsersWithTags(true, metadataVisible), params)
	}
	if showCurrentUserRE.MatchString(query) {
		return s.showCurrentUser(requester), true, nil
	}
	if showCurrentUserPipeRE.MatchString(query) {
		if err := validateShowCurrentUserPipeline(query); err != nil {
			return nil, true, err
		}
		result := s.showCurrentUser(requester)
		if showCurrentUserYieldIncludesTags(query) {
			result = s.showCurrentUserWithTags(requester, true, s.canShowUserMetadata(requester))
		}
		pipelineQuery := query
		if strings.Contains(query, "*") && showCurrentUserYieldIncludesTags(query) {
			pipelineQuery = regexp.MustCompile(`(?i)\bYIELD\s+\*`).ReplaceAllString(query, "YIELD user, roles, passwordChangeRequired, suspended, home, tags")
		}
		return s.showPipelineWithSelectedDatabase(requester, pipelineQuery, "SHOW CURRENT USER YIELD ", result, params)
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW CURRENT USER WHERE ") {
		tail := strings.TrimSpace(trimmed[len("SHOW CURRENT USER"):])
		pipeline := "SHOW CURRENT USER YIELD * " + tail
		return s.showPipelineWithSelectedDatabase(requester, pipeline, "SHOW CURRENT USER YIELD ", s.showCurrentUserWithTags(requester, true, s.canShowUserMetadata(requester)), params)
	}
	if showHomeDatabaseRE.MatchString(query) {
		return s.showHomeDatabase(requester), true, nil
	}
	if showSupportedPrivilegesRE.MatchString(query) {
		result := showSupportedPrivileges()
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		upperQuery := strings.ToUpper(trimmedQuery)
		if yieldAt := strings.Index(upperQuery, " YIELD "); yieldAt >= 0 {
			return s.showPipelineWithSelectedDatabase(requester, query, trimmedQuery[:yieldAt]+" YIELD ", result, params)
		}
		if whereAt := strings.Index(upperQuery, " WHERE "); whereAt >= 0 {
			pipeline := trimmedQuery[:whereAt] + " YIELD *" + trimmedQuery[whereAt:]
			return s.showPipelineWithSelectedDatabase(requester, pipeline, trimmedQuery[:whereAt]+" YIELD ", result, params)
		}
		return result, true, nil
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW HOME DATABASE YIELD ") {
		return s.showPipelineWithSelectedDatabase(requester, query, "SHOW HOME DATABASE YIELD ", s.showHomeDatabase(requester), params)
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW HOME DATABASE WHERE ") {
		tail := strings.TrimSpace(trimmed[len("SHOW HOME DATABASE"):])
		pipeline := "SHOW HOME DATABASE YIELD * " + tail
		return s.showPipelineWithSelectedDatabase(requester, pipeline, "SHOW HOME DATABASE YIELD ", s.showHomeDatabase(requester), params)
	}
	if aliasQuery := showAliasForDatabaseRE.FindStringSubmatch(trimmed); aliasQuery != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		base := s.filterAliasTargetVisibility(requester, s.manager.ShowAliases())
		if aliasQuery[1] != "" {
			filtered := &cypher.Result{Columns: append([]string(nil), base.Columns...)}
			for i, row := range base.Rows {
				if len(row) > 0 && strings.EqualFold(fmt.Sprint(row[0]), aliasQuery[1]) {
					filtered.Rows = append(filtered.Rows, row)
					if i < len(base.RawRows) {
						filtered.RawRows = append(filtered.RawRows, base.RawRows[i])
					}
				}
			}
			base = filtered
		}
		tail := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(aliasQuery[2]), ";"))
		if tail == "" {
			return base, true, nil
		}
		head := strings.TrimSpace(trimmed[:len(trimmed)-len(aliasQuery[2])])
		pipelineQuery := trimmed
		prefix := head + " YIELD "
		if strings.HasPrefix(strings.ToUpper(tail), "WHERE ") {
			pipelineQuery = head + " YIELD * " + tail
		}
		return s.showPipelineWithSelectedDatabase(requester, pipelineQuery, prefix, base, params)
	}
	if strings.EqualFold(trimmed, "SHOW ALIASES") {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		return s.filterAliasTargetVisibility(requester, s.manager.ShowAliases()), true, nil
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW ALIASES YIELD ") {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		return s.showPipelineWithSelectedDatabase(requester, query, "SHOW ALIASES YIELD ", s.filterAliasTargetVisibility(requester, s.manager.ShowAliases()), params)
	}
	if showRolesRE.MatchString(query) {
		match := showRolesRE.FindStringSubmatch(query)
		populated := strings.EqualFold(match[1], "POPULATED")
		withUsers := strings.HasPrefix(strings.ToUpper(match[2]), "USER")
		withAuthRules := strings.HasPrefix(strings.ToUpper(match[2]), "AUTH RULE")
		commands := regexp.MustCompile(`(?is)\bAS\s+COMMANDS?\b`).MatchString(query)
		includeMetadata := strings.Contains(strings.ToUpper(query), " YIELD ")
		roles := s.showRoles(populated, withUsers, commands, includeMetadata, withAuthRules)
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		upperQuery := strings.ToUpper(trimmedQuery)
		if yieldAt := strings.Index(upperQuery, " YIELD "); yieldAt >= 0 {
			prefix := trimmedQuery[:yieldAt] + " YIELD "
			return s.showPipelineWithSelectedDatabase(requester, query, prefix, roles, params)
		}
		if whereAt := strings.Index(upperQuery, " WHERE "); whereAt >= 0 {
			prefix := trimmedQuery[:whereAt] + " YIELD "
			pipeline := trimmedQuery[:whereAt] + " YIELD *" + trimmedQuery[whereAt:]
			return s.showPipelineWithSelectedDatabase(requester, pipeline, prefix, roles, params)
		}
		return roles, true, nil
	}
	if showPrivilegesRE.MatchString(query) {
		match := showPrivilegesRE.FindStringSubmatch(query)
		commands := regexp.MustCompile(`(?is)\bAS\s+(?:REVOKE\s+)?COMMANDS?\b`).MatchString(query)
		revokeCommands := regexp.MustCompile(`(?is)\bAS\s+REVOKE\s+COMMANDS?\b`).MatchString(query)
		hasYield := regexp.MustCompile(`(?is)\bYIELD\b`).MatchString(query)
		privileges := s.showPrivileges(match[1], commands, revokeCommands)
		if commands {
			privileges = s.showPrivilegeCommands(match[1], revokeCommands, hasYield)
		} else if !requestsLegacyPrivilegeFields(query) {
			privileges = neo4jPrivilegeView(privileges, false)
		}
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		upperQuery := strings.ToUpper(trimmedQuery)
		if yieldAt := strings.Index(upperQuery, " YIELD "); yieldAt >= 0 {
			prefix := trimmedQuery[:yieldAt] + " YIELD "
			return s.showPipelineWithSelectedDatabase(requester, query, prefix, privileges, params)
		}
		if whereAt := strings.Index(upperQuery, " WHERE "); whereAt >= 0 {
			prefix := trimmedQuery[:whereAt] + " YIELD "
			pipeline := trimmedQuery[:whereAt] + " YIELD *" + trimmedQuery[whereAt:]
			return s.showPipelineWithSelectedDatabase(requester, pipeline, prefix, privileges, params)
		}
		return privileges, true, nil
	}
	if match := showUserPrivilegesRE.FindStringSubmatch(query); match != nil {
		result, err := s.showUserPrivileges(requester, match[1], query)
		if err != nil {
			return nil, true, err
		}
		if !regexp.MustCompile(`(?is)\bAS\s+(?:REVOKE\s+)?COMMANDS?\b`).MatchString(query) {
			result = neo4jPrivilegeView(result, true)
		}
		trimmedQuery := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
		upperQuery := strings.ToUpper(trimmedQuery)
		if yieldAt := strings.Index(upperQuery, " YIELD "); yieldAt >= 0 {
			return s.showPipelineWithSelectedDatabase(requester, query, trimmedQuery[:yieldAt]+" YIELD ", result, params)
		}
		return result, true, nil
	}
	if m := createUserRE.FindStringSubmatch(query); m != nil {
		if m[1] != "" && m[3] != "" {
			return nil, true, fmt.Errorf("CREATE OR REPLACE USER cannot be combined with IF NOT EXISTS")
		}
		options := m[4]
		tagMatches := createUserTagsRE.FindAllStringSubmatch(options, -1)
		if len(tagMatches) > 1 {
			return nil, true, fmt.Errorf("CREATE USER accepts only one SET TAGS clause")
		}
		var tags []string
		if len(tagMatches) == 1 {
			var err error
			tags, err = evaluateUserTags(tagMatches[0][1], params)
			if err != nil {
				return nil, true, err
			}
			options = createUserTagsRE.ReplaceAllString(options, " ")
		}
		providers, cleanOptions, err := extractOIDCUserAuth(options)
		if err != nil {
			return nil, true, err
		}
		password, changeRequired, suspended, home, err := parseCreateUserOptions(cleanOptions, params, len(providers) > 0)
		if err != nil {
			return nil, true, err
		}
		if len(providers) == 0 {
			providers = []UserAuthProvider{{Name: "native"}}
		} else if password != "" {
			providers = upsertUserAuthProvider(providers, UserAuthProvider{Name: "native"})
		}
		return s.createUser(m[1] != "", normalizeAdminUser(m[2]), m[3] != "", password, changeRequired, suspended, home, tags, providers)
	}
	if m := alterUserAuthRE.FindStringSubmatch(query); m != nil {
		provider := strings.ReplaceAll(m[2], "''", "'")
		if _, isOIDC := oidcProviderNameForUserAuth(provider); isOIDC {
			providerID, err := parseOIDCUserID(m[3])
			if err != nil {
				return nil, true, err
			}
			return s.alterUserIdentity(normalizeAdminUser(m[1]), provider, providerID)
		}
	}
	if m := alterUserStatusRE.FindStringSubmatch(query); m != nil {
		return s.alterUserStatus(normalizeAdminUser(m[1]), strings.EqualFold(m[2], "SUSPENDED"))
	}
	if m := alterUserHomeRE.FindStringSubmatch(query); m != nil {
		return s.alterUserHomeDatabase(normalizeAdminUser(m[1]), unquoteAdminIdentifier(m[3]), m[2] != "")
	}
	if m := alterUserRE.FindStringSubmatch(query); m != nil {
		changes, err := parseAlterUserOptions(m[3], params)
		if err != nil {
			return nil, true, err
		}
		return s.alterUserOptions(normalizeAdminUser(m[1]), m[2] != "", changes, params)
	}
	if m := dropUserRE.FindStringSubmatch(query); m != nil {
		return s.dropUser(normalizeAdminUser(m[1]), m[2] != "")
	}
	if m := renameUserRE.FindStringSubmatch(query); m != nil {
		return s.renameUser(normalizeAdminUser(m[1]), normalizeAdminUser(m[3]), m[2] != "")
	}
	if m := createReplaceRoleRE.FindStringSubmatch(query); m != nil {
		return s.replaceRole(normalizePrivilegeIdentifier(m[2]), strings.TrimSpace(m[1]) != "", normalizePrivilegeIdentifier(m[3]))
	}
	if m := createImmutableRoleRE.FindStringSubmatch(query); m != nil {
		return s.createRoleFrom(normalizePrivilegeIdentifier(m[1]), m[2] != "", true, normalizePrivilegeIdentifier(m[3]))
	}
	if m := createRoleRE.FindStringSubmatch(query); m != nil {
		return s.createRoleFrom(normalizePrivilegeIdentifier(m[1]), m[2] != "", false, normalizePrivilegeIdentifier(m[3]))
	}
	if m := dropRoleRE.FindStringSubmatch(query); m != nil {
		return s.dropRole(normalizePrivilegeIdentifier(m[1]), m[2] != "")
	}
	if m := renameRoleRE.FindStringSubmatch(query); m != nil {
		return s.renameRole(normalizePrivilegeIdentifier(m[1]), normalizePrivilegeIdentifier(m[3]), m[2] != "")
	}
	if m := grantRoleRE.FindStringSubmatch(query); m != nil {
		return s.changeUserRoles(m[1], m[2], true)
	}
	if m := revokeRoleRE.FindStringSubmatch(query); m != nil {
		return s.changeUserRoles(m[1], m[2], false)
	}
	if m := privilegeRelationshipPatternRE.FindStringSubmatch(query); m != nil {
		scopeElements := "*"
		if m[8] != "" {
			scopeElements = strings.Join(splitPrivilegeUnion(m[8]), ",")
		}
		patternProperties := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(m[9]), "{"), "}"))
		predicate := strings.TrimSpace(m[13])
		direction := "->"
		switch {
		case m[6] == "<-" && m[10] == "-":
			direction = "<-"
		case m[6] == "-" && m[10] == "-":
			direction = "-"
		case m[6] != "-" || m[10] != "->":
			return nil, true, fmt.Errorf("invalid direction in relationship privilege pattern")
		}
		endpoints := privilegeEndpoints{
			StartVariable: strings.TrimSpace(m[4]), StartLabels: splitPrivilegeUnion(m[5]),
			EndVariable: strings.TrimSpace(m[11]), EndLabels: splitPrivilegeUnion(m[12]),
			Direction: direction,
		}
		return s.changePrivilegeWithPattern(m[1], m[2], "GRAPH", m[3], "RELATIONSHIP", scopeElements, m[15], m[7], predicate, patternProperties, true, endpoints)
	}
	if m := privilegePatternRE.FindStringSubmatch(query); m != nil {
		scopeElements := "*"
		if m[5] != "" {
			scopeElements = strings.Join(splitPrivilegeUnion(m[5]), ",")
		}
		patternProperties := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(m[6]), "{"), "}"))
		predicate := strings.TrimSpace(m[7])
		return s.changePrivilegeWithPattern(m[1], m[2], "GRAPH", m[3], "NODE", scopeElements, m[9], m[4], predicate, patternProperties, true)
	}
	if m := privilegePathRE.FindStringSubmatch(query); m != nil {
		selector, err := parsePrivilegePathSelector(m[4])
		if err != nil {
			return nil, true, err
		}
		return s.changePrivilegeWithPattern(m[1], m[2], "GRAPH", m[3], "ELEMENT", "*", m[6], "", selector.predicate, "", true, selector)
	}
	if m := privilegeRE.FindStringSubmatch(query); m != nil {
		return s.changePrivilege(m[1], m[2], m[3], m[4], m[5], m[6], m[8])
	}
	if m := privilegeHomeRE.FindStringSubmatch(query); m != nil {
		scope := strings.ToUpper(m[3])
		return s.changePrivilege(m[1], m[2], scope, "HOME", m[4], m[5], m[7])
	}
	if m := privilegeLoadRE.FindStringSubmatch(query); m != nil {
		selector := "ALL DATA"
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(m[3])), "CIDR ") {
			cidr := m[4]
			if cidr == "" {
				cidr = strings.ReplaceAll(m[5], `""`, `"`)
			}
			selector = "CIDR " + cidr
		}
		return s.changePrivilegeWithPattern(m[1], m[2], "FILE", selector, "", "", m[7], "", "", "", false)
	}
	if m := privilegeDBMSRE.FindStringSubmatch(query); m != nil {
		return s.changePrivilege(m[1], m[2], "DBMS", "", "", "", m[4])
	}
	if databaseQuery := showDatabaseCommandRE.FindStringSubmatch(trimmed); databaseQuery != nil {
		showDefaultDatabase := strings.HasPrefix(strings.ToUpper(trimmed), "SHOW DEFAULT DATABASE")
		base := (*cypher.Result)(nil)
		if s.manager != nil {
			base = s.manager.ShowDatabases()
		} else if s.db != nil {
			// A single-database server still exposes the current database catalog.
			// Neo4j accepts SHOW DATABASES on an authenticated standalone endpoint.
			var err error
			base, err = s.db.Query("SHOW DATABASES")
			if err != nil {
				return nil, true, err
			}
		} else {
			return nil, true, fmt.Errorf("database catalog is unavailable")
		}
		if s.manager != nil {
			base = s.applyDatabaseLifecycleStates(base)
		}
		if requester != nil && s.authEnabled() {
			visible := &cypher.Result{Columns: append([]string(nil), base.Columns...)}
			for index, row := range base.Rows {
				if len(row) == 0 || !s.databaseNameVisibleTo(requester, fmt.Sprint(row[0])) {
					continue
				}
				visible.Rows = append(visible.Rows, row)
				if index < len(base.RawRows) {
					visible.RawRows = append(visible.RawRows, base.RawRows[index])
				} else {
					visible.RawRows = append(visible.RawRows, row)
				}
			}
			base = visible
		}
		if showDefaultDatabase {
			defaultDatabase := &cypher.Result{Columns: append([]string(nil), base.Columns...)}
			for index, row := range base.Rows {
				if len(row) <= 10 || row[10] != true {
					continue
				}
				defaultDatabase.Rows = append(defaultDatabase.Rows, row)
				if index < len(base.RawRows) {
					defaultDatabase.RawRows = append(defaultDatabase.RawRows, base.RawRows[index])
				} else {
					defaultDatabase.RawRows = append(defaultDatabase.RawRows, row)
				}
			}
			base = defaultDatabase
		}
		tail := strings.TrimSpace(databaseQuery[1])
		selectedDatabase := ""
		if tail != "" {
			fields := strings.Fields(tail)
			if len(fields) > 0 && !strings.EqualFold(fields[0], "YIELD") && !strings.EqualFold(fields[0], "WHERE") {
				selectedDatabase = strings.Trim(fields[0], "`")
				tail = strings.TrimSpace(strings.TrimPrefix(tail, fields[0]))
			}
		}
		if selectedDatabase != "" {
			filtered := &cypher.Result{Columns: append([]string(nil), base.Columns...)}
			for index, row := range base.Rows {
				if len(row) > 0 && strings.EqualFold(fmt.Sprint(row[0]), selectedDatabase) {
					filtered.Rows = append(filtered.Rows, row)
					if index < len(base.RawRows) {
						filtered.RawRows = append(filtered.RawRows, base.RawRows[index])
					}
				}
			}
			base = filtered
		}
		head := "SHOW DATABASES"
		if showDefaultDatabase {
			head = "SHOW DEFAULT DATABASE"
		} else if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW DATABASE ") {
			head = "SHOW DATABASE"
		}
		if selectedDatabase != "" {
			head += " " + selectedDatabase
		}
		if tail == "" {
			return base, true, nil
		}
		pipelineQuery := trimmed
		prefix := head + " YIELD "
		if strings.HasPrefix(strings.ToUpper(tail), "WHERE ") {
			pipelineQuery = head + " YIELD * " + tail
		}
		return s.showPipelineWithSelectedDatabase(requester, pipelineQuery, prefix, base, params)
	}
	if m := createOrReplaceCompositeRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		name := normalizePrivilegeIdentifier(m[1])
		if s.manager.IsCompositeDatabase(name) {
			if err := s.manager.DropComposite(name, true); err != nil {
				return nil, true, err
			}
		} else if s.manager.HasDatabase(name) {
			if err := s.manager.Drop(name); err != nil {
				return nil, true, err
			}
		}
		if err := s.manager.CreateComposite(name); err != nil {
			return nil, true, err
		}
		if m[2] != "" {
			if err := s.manager.SetDefaultLanguage(name, "CYPHER "+m[2]); err != nil {
				_ = s.manager.DropComposite(name, true)
				return nil, true, err
			}
		}
		return &cypher.Result{}, true, nil
	}
	if m := createCompositeRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		name := normalizePrivilegeIdentifier(m[1])
		alreadyExists := s.manager.IsCompositeDatabase(name) || s.manager.HasDatabase(name)
		err := s.manager.CreateComposite(name)
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "already exists") {
			err = nil
		}
		if err == nil && !alreadyExists && m[3] != "" {
			if languageErr := s.manager.SetDefaultLanguage(name, "CYPHER "+m[3]); languageErr != nil {
				_ = s.manager.DropComposite(name, true)
				return nil, true, languageErr
			}
		}
		return &cypher.Result{}, true, err
	}
	if m := dropCompositeRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		err := s.manager.DropComposite(unquoteAdminIdentifier(m[1]), m[3] != "")
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "database alias") && strings.Contains(err.Error(), "does not exist") {
			err = nil
		}
		return &cypher.Result{}, true, err
	}
	if m := createDatabaseRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		name := normalizePrivilegeIdentifier(m[1])
		options := map[string]any{}
		if m[3] != "" {
			parsedOptions, parseErr := parseDatabaseOptions(m[3])
			if parseErr != nil {
				return nil, true, parseErr
			}
			options = parsedOptions
		}
		seedURI, seedErr := extractDatabaseSeedURI(options)
		if seedErr != nil {
			return nil, true, seedErr
		}
		for option, value := range options {
			if optionErr := db.ValidateDatabaseOption(option, value); optionErr != nil {
				return nil, true, optionErr
			}
		}
		if seedURI != "" {
			if seedErr := s.manager.ValidateSeedArchive(seedURI); seedErr != nil {
				return nil, true, seedErr
			}
		}
		if m[4] != "" && m[4] != "1" {
			return nil, true, fmt.Errorf("requested database topology requires %s primary allocation(s); this runtime supports one primary", m[4])
		}
		secondaryCount := 0
		if m[5] != "" {
			parsedCount, parseErr := strconv.Atoi(m[5])
			if parseErr != nil || parsedCount < 0 {
				return nil, true, fmt.Errorf("invalid requested secondary replica count %q", m[5])
			}
			secondaryCount = parsedCount
		} else if m[4] == "" {
			_, _, secondaryCount, _, _, _ = s.manager.TopologyGraphConfig()
		}
		alreadyExists := s.manager.HasDatabase(name)
		var err error
		if seedURI != "" && !alreadyExists {
			err = s.manager.CreateFromArchive(name, seedURI)
		} else {
			err = s.manager.Create(name)
		}
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "already exists") {
			err = nil
		}
		if err == nil && m[2] == "" && len(options) > 0 && !alreadyExists {
			for option, value := range options {
				if optionErr := s.manager.SetDatabaseOption(name, option, value); optionErr != nil {
					_ = s.manager.Drop(name)
					return nil, true, optionErr
				}
			}
		}
		if err == nil && (m[4] != "" || secondaryCount > 0) && !alreadyExists {
			if _, moveErr := s.manager.ReallocateDatabase(name, false); moveErr != nil {
				_ = s.manager.Drop(name)
				err = moveErr
			}
			if err == nil && secondaryCount > 0 {
				if replicaErr := s.manager.AddSecondaryReplicas(name, secondaryCount); replicaErr != nil {
					_ = s.manager.Drop(name)
					err = replicaErr
				}
			}
		}
		return &cypher.Result{}, true, err
	}
	if m := createOrReplaceDatabaseRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		name := normalizePrivilegeIdentifier(m[1])
		options := map[string]any{}
		if m[5] != "" {
			parsedOptions, parseErr := parseDatabaseOptions(m[5])
			if parseErr != nil {
				return nil, true, parseErr
			}
			options = parsedOptions
		}
		seedURI, seedErr := extractDatabaseSeedURI(options)
		if seedErr != nil {
			return nil, true, seedErr
		}
		for option, value := range options {
			if err := db.ValidateDatabaseOption(option, value); err != nil {
				return nil, true, err
			}
		}
		if seedURI != "" {
			if err := s.manager.ValidateSeedArchive(seedURI); err != nil {
				return nil, true, err
			}
		}
		if m[3] != "" && m[3] != "1" {
			return nil, true, fmt.Errorf("requested database topology requires %s primary allocation(s); this runtime supports one primary", m[3])
		}
		secondaryCount := 0
		if m[4] != "" {
			parsedCount, parseErr := strconv.Atoi(m[4])
			if parseErr != nil || parsedCount < 0 {
				return nil, true, fmt.Errorf("invalid requested secondary replica count %q", m[4])
			}
			secondaryCount = parsedCount
		} else if m[3] == "" {
			_, _, secondaryCount, _, _, _ = s.manager.TopologyGraphConfig()
		}
		if s.manager.IsCompositeDatabase(name) {
			if err := s.manager.DropComposite(name, true); err != nil {
				return nil, true, err
			}
		} else if s.manager.HasDatabase(name) {
			if err := s.manager.DropWithAliasCascade(name, true); err != nil {
				return nil, true, err
			}
		}
		var createErr error
		if seedURI != "" {
			createErr = s.manager.CreateFromArchive(name, seedURI)
		} else {
			createErr = s.manager.Create(name)
		}
		if createErr != nil {
			return nil, true, createErr
		}
		if m[2] != "" {
			if err := s.manager.SetDefaultLanguage(name, "CYPHER "+m[2]); err != nil {
				_ = s.manager.Drop(name)
				return nil, true, err
			}
		}
		for option, value := range options {
			if err := s.manager.SetDatabaseOption(name, option, value); err != nil {
				_ = s.manager.Drop(name)
				return nil, true, err
			}
		}
		if m[3] != "" || secondaryCount > 0 {
			if _, err := s.manager.ReallocateDatabase(name, false); err != nil {
				_ = s.manager.Drop(name)
				return nil, true, err
			}
			if secondaryCount > 0 {
				if err := s.manager.AddSecondaryReplicas(name, secondaryCount); err != nil {
					_ = s.manager.Drop(name)
					return nil, true, err
				}
			}
		}
		return &cypher.Result{}, true, nil
	}
	if m := dropDatabaseRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		err := s.manager.DropWithOptions(unquoteAdminIdentifier(m[1]), strings.EqualFold(strings.TrimSpace(m[3]), "CASCADE ALIASES"), strings.ToUpper(strings.TrimSpace(m[4])))
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "does not exist") {
			err = nil
		}
		return &cypher.Result{}, true, err
	}
	if m := startDatabaseRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database lifecycle requires a catalog server")
		}
		return &cypher.Result{}, true, s.manager.Start(unquoteAdminIdentifier(m[1]), requesterBearerToken(requester))
	}
	if m := stopDatabaseRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database lifecycle requires a catalog server")
		}
		return &cypher.Result{}, true, s.manager.Stop(unquoteAdminIdentifier(m[1]), requesterBearerToken(requester))
	}
	if m := createOIDCRemoteAliasRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return &cypher.Result{}, true, fmt.Errorf("database administration requires a catalog server")
		}
		uri := unquoteAdminString(m[3])
		if uri == "" {
			uri = unquoteAdminString(m[4])
		}
		driver, language, properties, err := parseAliasAdminTail(m[5])
		if err != nil {
			return nil, true, err
		}
		alias := unquoteAdminQualifiedIdentifier(m[1])
		database := unquoteAdminIdentifier(m[2])
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "CREATE OR REPLACE ALIAS ") {
			return &cypher.Result{}, true, s.manager.CreateOrReplaceRemoteAliasWithOptions(alias, database, uri, "", "", driver, language, properties)
		}
		return &cypher.Result{}, true, s.manager.CreateRemoteAliasWithOptions(alias, database, uri, "", "", driver, language, properties)
	}
	if m := createRemoteAliasRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return &cypher.Result{}, true, fmt.Errorf("database administration requires a catalog server")
		}
		uri := unquoteAdminString(m[3])
		if uri == "" {
			uri = unquoteAdminString(m[4])
		}
		driver, language, properties, err := parseAliasAdminTail(m[7])
		if err != nil {
			return nil, true, err
		}
		alias := unquoteAdminQualifiedIdentifier(m[1])
		database := unquoteAdminIdentifier(m[2])
		username := unquoteAdminIdentifier(m[5])
		password := unquoteAdminString(m[6])
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "CREATE OR REPLACE ALIAS ") {
			return &cypher.Result{}, true, s.manager.CreateOrReplaceRemoteAliasWithOptions(alias, database, uri, username, password, driver, language, properties)
		}
		return &cypher.Result{}, true, s.manager.CreateRemoteAliasWithOptions(alias, database, uri, username, password, driver, language, properties)
	}
	if m := createAliasRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		properties, err := parseAliasProperties(m[3])
		if err != nil {
			return nil, true, err
		}
		aliasName := unquoteAdminQualifiedIdentifier(m[1])
		databaseName := unquoteAdminIdentifier(m[2])
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(query)), "CREATE OR REPLACE ALIAS ") {
			return &cypher.Result{}, true, s.manager.CreateOrReplaceAliasWithProperties(aliasName, databaseName, properties)
		}
		if isQualifiedAdminIdentifier(m[1]) {
			return &cypher.Result{}, true, s.manager.CreateCompositeAliasWithProperties(aliasName, databaseName, properties)
		}
		return &cypher.Result{}, true, s.manager.CreateAliasWithProperties(aliasName, databaseName, properties)
	}
	if m := alterAliasRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		var target, uri, username *string
		var password *[]byte
		if m[3] != "" {
			value := unquoteAdminIdentifier(m[3])
			target = &value
		}
		uriValue := unquoteAdminString(m[4])
		if uriValue == "" {
			uriValue = unquoteAdminString(m[5])
		}
		if m[4] != "" || m[5] != "" {
			uri = &uriValue
		}
		if m[6] != "" {
			value := unquoteAdminIdentifier(m[6])
			username = &value
		}
		if m[7] != "" {
			value := []byte(unquoteAdminString(m[7]))
			password = &value
		}
		driverValue, languageValue, propertiesValue, err := parseAliasAdminTail(m[8])
		if err != nil {
			return nil, true, err
		}
		var properties, driver *map[string]any
		if driverValue != nil {
			driver = &driverValue
		}
		var language *string
		if languageValue != "" {
			language = &languageValue
		}
		if propertiesValue != nil {
			properties = &propertiesValue
		}
		err = s.manager.AlterAlias(unquoteAdminQualifiedIdentifier(m[1]), target, uri, username, password, properties, driver, language)
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "database alias") && strings.Contains(err.Error(), "does not exist") {
			err = nil
		}
		return &cypher.Result{}, true, err
	}
	if m := dropAliasRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		err := s.manager.DropAlias(unquoteAdminQualifiedIdentifier(m[1]))
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "does not exist") {
			err = nil
		}
		return &cypher.Result{}, true, err
	}
	if m := alterAccessRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		if regexp.MustCompile(`(?is)\bIF\s+EXISTS\b`).MatchString(query) && !s.manager.HasDatabase(unquoteAdminIdentifier(m[1])) {
			return &cypher.Result{}, true, nil
		}
		readOnly := strings.EqualFold(strings.ReplaceAll(m[2], " ", ""), "READONLY")
		return &cypher.Result{}, true, s.manager.SetAccess(unquoteAdminIdentifier(m[1]), readOnly)
	}
	if m := alterDatabaseTopologyRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database topology requires a catalog server")
		}
		name := unquoteAdminIdentifier(m[1])
		if m[2] != "" && !s.manager.HasDatabase(name) {
			return &cypher.Result{}, true, nil
		}
		primaries, err := strconv.Atoi(m[3])
		if err != nil {
			return nil, true, fmt.Errorf("invalid primary count %q", m[3])
		}
		secondaries := 0
		if m[4] != "" {
			secondaries, err = strconv.Atoi(m[4])
			if err != nil {
				return nil, true, fmt.Errorf("invalid secondary count %q", m[4])
			}
		}
		return &cypher.Result{}, true, s.manager.SetDatabaseTopology(name, primaries, secondaries)
	}
	if result, handled, err := executeAlterDefaultLanguage(s.manager, query); handled {
		return result, handled, err
	}
	if m := alterDatabaseOptionRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		name := unquoteAdminIdentifier(m[1])
		if m[2] != "" && !s.manager.HasDatabase(name) {
			return &cypher.Result{}, true, nil
		}
		value := m[4]
		if value == "" {
			value = strings.ReplaceAll(m[5], `""`, `"`)
		} else {
			value = strings.ReplaceAll(value, "''", "'")
		}
		return &cypher.Result{}, true, s.manager.SetDatabaseOption(name, m[3], value)
	}
	if m := removeDatabaseOptionRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		name := unquoteAdminIdentifier(m[1])
		if m[2] != "" && !s.manager.HasDatabase(name) {
			return &cypher.Result{}, true, nil
		}
		return &cypher.Result{}, true, s.manager.RemoveDatabaseOption(name, m[3])
	}
	if strings.EqualFold(trimmed, "SHOW SERVERS") {
		if s.manager == nil {
			return standaloneServersDefault(s, requester), true, nil
		}
		return s.manager.ShowServersDefault(), true, nil
	}
	if match := showServersWhereRE.FindStringSubmatch(trimmed); match != nil {
		if s.manager == nil {
			return s.showPipelineWithSelectedDatabase(requester, "SHOW SERVERS YIELD * WHERE "+match[1], "SHOW SERVERS YIELD ", standaloneServersDefault(s, requester), params)
		}
		queryWithImplicitYield := "SHOW SERVERS YIELD * WHERE " + match[1]
		return s.showPipelineWithSelectedDatabase(requester, queryWithImplicitYield, "SHOW SERVERS YIELD ", s.manager.ShowServersDefault(), params)
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW SERVERS YIELD ") {
		if s.manager == nil {
			return s.showPipelineWithSelectedDatabase(requester, query, "SHOW SERVERS YIELD ", standaloneServersWithDetails(s, requester), params)
		}
		return s.showPipelineWithSelectedDatabase(requester, query, "SHOW SERVERS YIELD ", s.manager.ShowServersWithDetails(), params)
	}
	if m := createServerOptionsRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		options, err := parseServerOptions(m[2])
		if err != nil {
			return nil, true, err
		}
		_, err = s.manager.CreateServerWithOptions(unquoteAdminString(m[1]), options)
		return &cypher.Result{}, true, err
	}
	if m := createServerRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		_, err := s.manager.CreateServer(unquoteAdminString(m[1]), unquoteAdminString(m[2]))
		return &cypher.Result{}, true, err
	}
	if m := enableServerRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		options, err := parseServerOptions(m[2])
		if err == nil {
			err = s.manager.EnableServer(unquoteAdminString(m[1]), options)
		}
		return &cypher.Result{}, true, err
	}
	if m := alterServerRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		options, err := parseServerOptions(m[2])
		if err == nil {
			err = s.manager.AlterServer(unquoteAdminString(m[1]), options)
		}
		return &cypher.Result{}, true, err
	}
	if m := renameServerRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		return &cypher.Result{}, true, s.manager.RenameServer(unquoteAdminString(m[1]), unquoteAdminString(m[2]))
	}
	if m := dropServerRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		return &cypher.Result{}, true, s.manager.DropServer(unquoteAdminString(m[1]))
	}
	if m := reallocateDatabasesRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database allocation requires a catalog server")
		}
		result, err := s.manager.ReallocateDatabases(m[1] != "")
		return result, true, err
	}
	if m := deallocateServersRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database allocation requires a catalog server")
		}
		selectorPattern := regexp.MustCompile(`'((?:''|[^'])+)'`)
		selectors := selectorPattern.FindAllStringSubmatch(m[2], -1)
		selectorIndexes := selectorPattern.FindAllStringIndex(m[2], -1)
		if len(selectors) == 0 {
			return nil, true, fmt.Errorf("DEALLOCATE DATABASES requires at least one quoted server name")
		}
		cursor := 0
		for _, bounds := range selectorIndexes {
			gap := strings.TrimSpace(m[2][cursor:bounds[0]])
			if gap != "" && gap != "," {
				return nil, true, fmt.Errorf("invalid server list in DEALLOCATE DATABASES")
			}
			cursor = bounds[1]
		}
		if strings.TrimSpace(m[2][cursor:]) != "" {
			return nil, true, fmt.Errorf("invalid server list in DEALLOCATE DATABASES")
		}
		names := make([]string, len(selectors))
		for i, selector := range selectors {
			names[i] = unquoteAdminString(selector[1])
		}
		result, err := s.manager.DeallocateServers(names, m[1] != "")
		return result, true, err
	}
	if unsupportedTopologyRE.MatchString(query) {
		return nil, true, fmt.Errorf("cluster topology administration is not supported by the standalone runtime")
	}
	return nil, false, nil
}

func standaloneServersDefault(server *Server, requester *connState) *cypher.Result {
	full := standaloneServersWithDetails(server, requester)
	columns := []string{"name", "address", "state", "health", "hosting"}
	result := &cypher.Result{Columns: columns}
	for _, row := range full.Rows {
		projected := make([]any, len(columns))
		for index, column := range columns {
			for sourceIndex, sourceColumn := range full.Columns {
				if strings.EqualFold(sourceColumn, column) && sourceIndex < len(row) {
					projected[index] = row[sourceIndex]
					break
				}
			}
		}
		result.Rows = append(result.Rows, projected)
		result.RawRows = append(result.RawRows, projected)
	}
	return result
}

func standaloneServersWithDetails(server *Server, requester *connState) *cypher.Result {
	columns := []string{"serverId", "name", "address", "httpAddress", "httpsAddress", "state", "health", "hosting", "requestedHosting", "tags", "allowedDatabases", "deniedDatabases", "modeConstraint", "version"}
	result := &cypher.Result{Columns: columns}
	if server == nil || server.db == nil {
		return result
	}
	serverID := standaloneServerID(server.db.Info().ID)
	address := any(nil)
	if requester != nil && requester.serverAddress != "" {
		address = requester.serverAddress
	}
	const database = "gql"
	hosting := []any{database}
	row := []any{
		serverID, serverID, address, nil, nil, "Enabled", "Available",
		hosting, append([]any(nil), hosting...), []any{}, []any{}, []any{}, "NONE", server.version,
	}
	result.Rows = append(result.Rows, row)
	result.RawRows = append(result.RawRows, row)
	return result
}

func standaloneServerID(databaseID string) string {
	identity, err := hex.DecodeString(databaseID)
	if err != nil || len(identity) != 16 {
		return databaseID
	}
	identity[6] = identity[6]&0x0f | 0x40
	identity[8] = identity[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", identity[:4], identity[4:6], identity[6:8], identity[8:10], identity[10:])
}

// executeShowTerminateTransactions implements the composable transaction
// administration form: SHOW TRANSACTIONS ... TERMINATE TRANSACTIONS <yielded-id>
// YIELD ... RETURN .... The SHOW table is visibility-filtered before the
// continuation runs, and termination is still checked against each target's
// owner/database privileges by terminateTransactions.
func (s *Server) executeShowTerminateTransactions(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	trimmed := strings.TrimSpace(strings.TrimSuffix(query, ";"))
	if isTopLevelTransactionCommand(trimmed, "TERMINATE") && findTopLevelShowTransactions(trimmed) >= 0 {
		return s.executeTerminateThenShowTransactions(requester, trimmed, params)
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW TRANSACTION") {
		termStart := findTopLevelTerminateTransactions(trimmed)
		if termStart >= 0 {
			firstShow := findTopLevelShowTransactions(trimmed)
			secondShow := findTopLevelShowTransactionsFrom(trimmed, termStart+len("TERMINATE"))
			if firstShow == 0 && secondShow > termStart {
				secondTerminate := findTopLevelTerminateTransactionsFrom(trimmed, secondShow+len("SHOW"))
				if secondTerminate > secondShow {
					thirdShow := findTopLevelShowTransactionsFrom(trimmed, secondTerminate+len("TERMINATE"))
					if thirdShow > secondTerminate {
						thirdTerminate := findTopLevelTerminateTransactionsFrom(trimmed, thirdShow+len("SHOW"))
						if thirdTerminate > thirdShow {
							return s.executeShowTerminateShowTerminateShowTerminateTransactions(requester, trimmed, params, secondShow, secondTerminate, thirdShow, thirdTerminate)
						}
					}
					return s.executeShowTerminateShowTerminateTransactions(requester, trimmed, params, secondShow, secondTerminate)
				}
				return s.executeShowTerminateShowTransactions(requester, trimmed, params, secondShow)
			}
		}
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "SHOW TRANSACTION") && findTopLevelTerminateTransactions(trimmed) < 0 {
		firstShow := findTopLevelShowTransactions(trimmed)
		secondShow := findTopLevelShowTransactionsFrom(trimmed, firstShow+len("SHOW"))
		if firstShow == 0 && secondShow >= 0 {
			return s.executeShowShowTransactions(requester, trimmed, params, secondShow)
		}
	}
	if !strings.HasPrefix(strings.ToUpper(trimmed), "SHOW TRANSACTION") {
		return nil, false, nil
	}
	termStart := findTopLevelTerminateTransactions(trimmed)
	if termStart < 0 {
		return nil, false, nil
	}
	showHead := "SHOW TRANSACTIONS"
	showHeadEnd := len(showHead)
	if len(trimmed) >= len("SHOW TRANSACTION") && strings.EqualFold(trimmed[:len("SHOW TRANSACTION")], "SHOW TRANSACTION") {
		showHeadEnd = len("SHOW TRANSACTION")
		if len(trimmed) > showHeadEnd && (trimmed[showHeadEnd] == 'S' || trimmed[showHeadEnd] == 's') {
			showHeadEnd++
		}
	}
	if showHeadEnd >= len(trimmed) || !strings.EqualFold(trimmed[:len("SHOW TRANSACTION")], "SHOW TRANSACTION") || isAdminWordByte(trimmed[showHeadEnd]) {
		return nil, true, fmt.Errorf("invalid SHOW TRANSACTIONS command")
	}
	termHeadEnd := termStart + len("TERMINATE")
	for termHeadEnd < len(trimmed) && (trimmed[termHeadEnd] == ' ' || trimmed[termHeadEnd] == '\t' || trimmed[termHeadEnd] == '\r' || trimmed[termHeadEnd] == '\n') {
		termHeadEnd++
	}
	termHeadEnd += len("TRANSACTION")
	if termHeadEnd < len(trimmed) && (trimmed[termHeadEnd] == 'S' || trimmed[termHeadEnd] == 's') {
		termHeadEnd++
	}
	termTail := strings.TrimSpace(trimmed[termHeadEnd:])
	yieldAt := findTopLevelWord(termTail, "YIELD")
	if yieldAt < 0 {
		return nil, true, fmt.Errorf("composed transaction commands require YIELD after TERMINATE TRANSACTIONS")
	}
	returnAt := findTopLevelWord(termTail[yieldAt+len("YIELD"):], "RETURN")
	if returnAt < 0 {
		return nil, true, fmt.Errorf("composed transaction commands require a final RETURN")
	}
	preTail := strings.TrimSpace(trimmed[showHeadEnd:termStart])
	showYieldAt := findTopLevelWord(preTail, "YIELD")
	if showYieldAt < 0 {
		return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS requires an explicit YIELD")
	}
	preSelectors := strings.TrimSpace(preTail[showYieldAt+len("YIELD"):])
	targetExpr := strings.TrimSpace(termTail[:yieldAt])
	if targetExpr == "" {
		return nil, true, fmt.Errorf("TERMINATE TRANSACTIONS requires a transaction ID expression")
	}
	targetQuery, err := cypher.Parse("RETURN (" + targetExpr + ") AS __gql_terminate_target")
	if err != nil {
		return nil, true, fmt.Errorf("invalid composed TERMINATE target expression: %w", err)
	}
	base, handled, err := s.showAuthorizedTransactions(requester, showHead, params)
	if err != nil || !handled {
		return nil, true, err
	}
	modifierAt := len(preSelectors)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if index := findTopLevelWord(preSelectors, modifier); index >= 0 && index < modifierAt {
			modifierAt = index
		}
	}
	selectorList := strings.TrimSpace(preSelectors[:modifierAt])
	if selectorList == "" {
		return nil, true, fmt.Errorf("SHOW TRANSACTIONS requires at least one yielded column")
	}
	selectors := make([][2]string, 0)
	available := make(map[string]int, len(base.Columns))
	for index, name := range base.Columns {
		available[name] = index
	}
	for _, selector := range strings.Split(selectorList, ",") {
		fields := strings.Fields(strings.TrimSpace(selector))
		if len(fields) != 1 && !(len(fields) == 3 && strings.EqualFold(fields[1], "AS")) {
			return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS supports named YIELD columns with optional aliases")
		}
		name, alias := fields[0], fields[0]
		if len(fields) == 3 {
			alias = fields[2]
		}
		if _, exists := available[name]; !exists {
			return nil, true, fmt.Errorf("unknown SHOW TRANSACTIONS column %q", name)
		}
		selectors = append(selectors, [2]string{name, alias})
	}
	whereAt := findTopLevelWord(preSelectors, "WHERE")
	pageAt := len(preSelectors)
	for _, modifier := range []string{"ORDER", "SKIP", "LIMIT"} {
		if index := findTopLevelWord(preSelectors, modifier); index >= 0 && index < pageAt {
			pageAt = index
		}
	}
	if whereAt >= 0 && pageAt < len(preSelectors) && whereAt < pageAt {
		return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS requires ORDER BY, SKIP, and LIMIT before WHERE")
	}
	if whereAt >= 0 {
		whereEnd := len(preSelectors)
		if pageAt > whereAt {
			whereEnd = pageAt
		}
		if strings.TrimSpace(preSelectors[whereAt+len("WHERE"):whereEnd]) == "" {
			return nil, true, fmt.Errorf("SHOW TRANSACTIONS WHERE requires a predicate")
		}
	}
	privateTargetColumn := "__gql_terminate_id"
	for suffix := 1; strings.Contains(strings.ToLower(trimmed), strings.ToLower(privateTargetColumn)); suffix++ {
		privateTargetColumn = fmt.Sprintf("__gql_terminate_id_%d", suffix)
	}
	selected := &cypher.Result{}
	for _, selector := range selectors {
		selected.Columns = append(selected.Columns, selector[1])
	}
	selected.Columns = append(selected.Columns, privateTargetColumn)
	for _, baseRow := range base.Rows {
		// Only names explicitly introduced by SHOW ... YIELD are in scope for
		// WHERE and the TERMINATE expression. Do not leak unyielded SHOW columns
		// into the continuation's variable environment.
		values := make(map[string]any, len(selectors))
		row := make([]any, 0, len(selected.Columns))
		for _, selector := range selectors {
			baseIndex := available[selector[0]]
			var value any
			if baseIndex < len(baseRow) {
				value = baseRow[baseIndex]
			}
			values[selector[1]] = value
			row = append(row, value)
		}
		idsResult, evalErr := cypher.ExecParamsFromRowsWithInitialVariables(graph.New(), targetQuery, params, []map[string]any{values}, keysOfCypherRow(values))
		if evalErr != nil {
			return nil, true, evalErr
		}
		if len(idsResult.Rows) == 0 || len(idsResult.Rows[0]) == 0 {
			continue
		}
		ignoreNull := strings.HasPrefix(strings.TrimSpace(fmt.Sprint(params[cypher.CypherVersionParam])), "25")
		ids, idsErr := composedTransactionIDs(idsResult.Rows[0][0], ignoreNull)
		if idsErr != nil {
			return nil, true, idsErr
		}
		for _, id := range ids {
			selectedRow := append([]any(nil), row...)
			selectedRow = append(selectedRow, id)
			selected.Rows = append(selected.Rows, selectedRow)
			selected.RawRows = append(selected.RawRows, append([]any(nil), selectedRow...))
		}
	}
	// Apply SHOW's ORDER BY/SKIP/LIMIT/WHERE modifiers to the composed row
	// stream before performing any transaction termination. The command
	// grammar places ordering and pagination before WHERE; using the regular
	// Cypher continuation preserves both ordering and expression semantics.
	database, err := s.selectedDB(requester)
	if err != nil {
		return nil, true, err
	}
	selectedNames := strings.Join(selected.Columns, ", ")
	applyPipelineStage := func(modifier string) error {
		pipelineQuery := "SHOW TRANSACTIONS YIELD " + selectedNames + " " + strings.TrimSpace(modifier) + " RETURN " + selectedNames
		var stageHandled bool
		selected, stageHandled, err = database.ShowAdminPipelineWithCypher(pipelineQuery, "SHOW TRANSACTIONS YIELD ", selected, params)
		if err != nil {
			return err
		}
		if !stageHandled {
			return fmt.Errorf("invalid composed SHOW TRANSACTIONS pipeline")
		}
		return nil
	}
	pageModifier := ""
	if pageAt < len(preSelectors) {
		pageEnd := len(preSelectors)
		if whereAt > pageAt {
			pageEnd = whereAt
		}
		pageModifier = strings.TrimSpace(preSelectors[pageAt:pageEnd])
	}
	whereModifier := ""
	if whereAt >= 0 {
		whereEnd := len(preSelectors)
		if pageAt > whereAt {
			whereEnd = pageAt
		}
		whereModifier = strings.TrimSpace(preSelectors[whereAt:whereEnd])
	}
	if pageModifier != "" {
		if err := applyPipelineStage(pageModifier); err != nil {
			return nil, true, err
		}
	}
	if whereModifier != "" {
		if err := applyPipelineStage(whereModifier); err != nil {
			return nil, true, err
		}
	}
	tail := strings.TrimSpace(termTail[yieldAt+len("YIELD"):])
	finalReturnAt := findTopLevelWord(tail, "RETURN")
	finalYieldText := strings.TrimSpace(tail[:finalReturnAt])
	finalModifierAt := len(finalYieldText)
	for _, modifier := range []string{
		"WHERE", "ORDER", "SKIP", "LIMIT",
		"OPTIONAL CALL", "OPTIONAL MATCH", "LOAD CSV", "WITH", "UNWIND", "LET", "FOR", "FILTER", "NEXT", "FINISH",
		"SEARCH", "CALL", "MATCH", "CREATE", "MERGE", "SET", "REMOVE", "DELETE", "INSERT", "USE", "UNION",
	} {
		if index := findTopLevelWord(finalYieldText, modifier); index >= 0 && index < finalModifierAt {
			finalModifierAt = index
		}
	}
	finalSelectors := strings.TrimSpace(finalYieldText[:finalModifierAt])
	finalSuffix := strings.TrimSpace(finalYieldText[finalModifierAt:])
	var expandedSelectors []string
	seenAliases := map[string]bool{}
	appendSelector := func(text string) error {
		text = strings.TrimSpace(text)
		fields := strings.Fields(text)
		if len(fields) != 1 && !(len(fields) == 3 && strings.EqualFold(fields[1], "AS")) {
			return fmt.Errorf("composed TERMINATE TRANSACTIONS supports named YIELD columns with optional aliases")
		}
		alias := fields[0]
		if len(fields) == 3 {
			alias = fields[2]
		}
		if !seenAliases[strings.ToLower(alias)] {
			seenAliases[strings.ToLower(alias)] = true
			expandedSelectors = append(expandedSelectors, text)
		}
		return nil
	}
	for _, selector := range strings.Split(finalSelectors, ",") {
		if err := appendSelector(selector); err != nil {
			return nil, true, err
		}
	}
	for _, selector := range selectors {
		if err := appendSelector(selector[1]); err != nil {
			return nil, true, err
		}
	}
	// A general Cypher continuation after TERMINATE ... YIELD must be parsed
	// and analyzed before any target is terminated. The actual rows do not yet
	// exist, so validate against the YIELD names rather than executing a
	// speculative pipeline (which could itself have side effects).
	if isGeneralShowCypherContinuation(finalSuffix) {
		preflightVariables := make([]string, 0, len(expandedSelectors))
		for _, selector := range expandedSelectors {
			fields := strings.Fields(selector)
			alias := fields[0]
			if len(fields) == 3 {
				alias = fields[2]
			}
			preflightVariables = append(preflightVariables, alias)
		}
		preflightText := "WITH * " + finalSuffix + " " + strings.TrimSpace(termTail[yieldAt+len("YIELD")+finalReturnAt:])
		preflightQuery, parseErr := cypher.Parse(preflightText)
		if parseErr != nil {
			return nil, true, fmt.Errorf("invalid composed TERMINATE continuation syntax: %w", parseErr)
		}
		if analyzeErr := cypher.AnalyzeQueryWithInitialVariables(preflightQuery, preflightVariables); analyzeErr != nil {
			return nil, true, analyzeErr
		}
	}
	finalQueryTail := strings.Join(expandedSelectors, ", ")
	if finalSuffix != "" {
		finalQueryTail += " " + finalSuffix
	}
	finalQueryTail += " " + strings.TrimSpace(termTail[yieldAt+len("YIELD")+finalReturnAt:])
	columns := make([]string, 0, len(selected.Columns)+2)
	for _, name := range selected.Columns {
		if name != privateTargetColumn {
			columns = append(columns, name)
		}
	}
	columnIndex := make(map[string]int, len(columns)+2)
	for index, name := range columns {
		columnIndex[name] = index
	}
	for _, name := range []string{"transactionId", "username", "message"} {
		if _, exists := columnIndex[name]; !exists {
			columnIndex[name] = len(columns)
			columns = append(columns, name)
		}
	}
	combined := &cypher.Result{Columns: columns}
	for _, sourceRow := range selected.Rows {
		if len(sourceRow) != len(selected.Columns) {
			return nil, true, fmt.Errorf("TERMINATE TRANSACTIONS target row is malformed")
		}
		id, ok := sourceRow[len(sourceRow)-1].(string)
		if !ok {
			return nil, true, fmt.Errorf("TERMINATE TRANSACTIONS target must evaluate to a string transaction ID (got %T)", sourceRow[len(sourceRow)-1])
		}
		terminationParams := make(cypher.Params, len(params)+1)
		for key, value := range params {
			terminationParams[key] = value
		}
		terminationParams["__gql.composedTransactionID"] = id
		terminated, _, err := s.terminateTransactions("$__gql.composedTransactionID", requester, terminationParams)
		if err != nil {
			return nil, true, err
		}
		row := make([]any, len(columns))
		destination := 0
		for sourceIndex, name := range selected.Columns {
			if name == privateTargetColumn {
				continue
			}
			if sourceIndex < len(sourceRow) && destination < len(row) {
				row[destination] = sourceRow[sourceIndex]
			}
			destination++
		}
		if len(terminated.Rows) > 0 {
			for index, name := range terminated.Columns {
				if target, exists := columnIndex[name]; exists && target < len(row) && index < len(terminated.Rows[0]) {
					row[target] = terminated.Rows[0][index]
				}
			}
		}
		combined.Rows = append(combined.Rows, row)
		combined.RawRows = append(combined.RawRows, append([]any(nil), row...))
	}
	finalQuery := showHead + " YIELD " + finalQueryTail
	result, handled, err := s.showPipelineWithSelectedDatabase(requester, finalQuery, showHead+" YIELD ", combined, params)
	return result, handled, err
}

func isGeneralShowCypherContinuation(suffix string) bool {
	upper := strings.ToUpper(strings.TrimSpace(suffix))
	for _, clause := range []string{
		"OPTIONAL CALL", "OPTIONAL MATCH", "LOAD CSV", "WITH", "UNWIND", "LET", "FOR", "FILTER", "NEXT", "FINISH",
		"SEARCH", "CALL", "MATCH", "CREATE", "MERGE", "SET", "REMOVE", "DELETE", "INSERT", "USE", "UNION",
	} {
		if strings.HasPrefix(upper, clause) && (len(upper) == len(clause) || !isAdminWordByte(upper[len(clause)])) {
			return true
		}
	}
	return false
}

// executeShowTerminateShowTransactions carries the rows yielded by a
// SHOW→TERMINATE pair into a following visibility-filtered SHOW command.
func (s *Server) executeShowTerminateShowTransactions(requester *connState, query string, params cypher.Params, secondShowAt int) (*cypher.Result, bool, error) {
	firstYieldAt := findTopLevelWord(query, "YIELD")
	termStart := findTopLevelTerminateTransactions(query)
	if firstYieldAt < 0 || termStart < 0 || firstYieldAt >= termStart {
		return nil, true, fmt.Errorf("composed transaction commands require SHOW YIELD before TERMINATE")
	}
	showYieldText := strings.TrimSpace(query[firstYieldAt+len("YIELD") : termStart])
	showCut := len(showYieldText)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if at := findTopLevelWord(showYieldText, modifier); at >= 0 && at < showCut {
			showCut = at
		}
	}
	showSelectors, err := parseComposedTransactionYield(strings.TrimSpace(showYieldText[:showCut]), nil)
	if err != nil {
		return nil, true, err
	}
	termHeadEnd := termStart + len("TERMINATE")
	for termHeadEnd < len(query) && (query[termHeadEnd] == ' ' || query[termHeadEnd] == '\t' || query[termHeadEnd] == '\r' || query[termHeadEnd] == '\n') {
		termHeadEnd++
	}
	termHeadEnd += len("TRANSACTION")
	if termHeadEnd < len(query) && (query[termHeadEnd] == 'S' || query[termHeadEnd] == 's') {
		termHeadEnd++
	}
	termYieldAt := findTopLevelWordFrom(query, "YIELD", termHeadEnd)
	if termYieldAt < 0 || termYieldAt >= secondShowAt {
		return nil, true, fmt.Errorf("composed TERMINATE TRANSACTIONS requires YIELD before the following SHOW")
	}
	termSelectorsText := strings.TrimSpace(query[termYieldAt+len("YIELD") : secondShowAt])
	termCut := len(termSelectorsText)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if at := findTopLevelWord(termSelectorsText, modifier); at >= 0 && at < termCut {
			termCut = at
		}
	}
	termSelectors, err := parseComposedTransactionYield(strings.TrimSpace(termSelectorsText[:termCut]), []string{"transactionId", "username", "message"})
	if err != nil {
		return nil, true, err
	}
	targetExpr := strings.TrimSpace(query[termHeadEnd:termYieldAt])
	if targetExpr == "" {
		return nil, true, fmt.Errorf("TERMINATE TRANSACTIONS requires a transaction ID expression")
	}
	targetQuery, err := cypher.Parse("RETURN (" + targetExpr + ") AS __gql_terminate_target")
	if err != nil {
		return nil, true, err
	}
	showVariables := make([]string, 0, len(showSelectors))
	for _, selector := range showSelectors {
		showVariables = append(showVariables, selector.alias)
	}
	if err := cypher.AnalyzeQueryWithInitialVariables(targetQuery, showVariables); err != nil {
		return nil, true, err
	}
	priorVariables := make([]string, 0, len(termSelectors)+len(showSelectors))
	seen := make(map[string]bool, cap(priorVariables))
	for _, selector := range termSelectors {
		key := strings.ToLower(selector.alias)
		if !seen[key] {
			seen[key] = true
			priorVariables = append(priorVariables, selector.alias)
		}
	}
	for _, selector := range showSelectors {
		key := strings.ToLower(selector.alias)
		if !seen[key] {
			seen[key] = true
			priorVariables = append(priorVariables, selector.alias)
		}
	}
	secondQuery := strings.TrimSpace(query[secondShowAt:])
	// Preflight both stages with an empty target list. This catches syntax,
	// variable-scope, and projection errors before any transaction is terminated.
	preflight := query[:termHeadEnd] + " [] " + query[termYieldAt:secondShowAt] + " RETURN " + strings.Join(priorVariables, ", ")
	preflightRows, _, err := s.executeShowTerminateTransactions(requester, preflight, params)
	if err != nil {
		return nil, true, err
	}
	if _, _, err = s.executeShowTransactionsWithPriorRows(requester, preflightRows, secondQuery, params); err != nil {
		return nil, true, err
	}
	actualPrefix := query[:secondShowAt] + " RETURN " + strings.Join(priorVariables, ", ")
	priorRows, _, err := s.executeShowTerminateTransactions(requester, actualPrefix, params)
	if err != nil {
		return nil, true, err
	}
	return s.executeShowTransactionsWithPriorRows(requester, priorRows, secondQuery, params)
}

// executeShowTerminateShowTerminateTransactions handles a second termination
// stage after SHOW→TERMINATE→SHOW. The first three stages are materialized as
// the visible row table; the second target expression is evaluated once per
// row, and the final YIELD/WHERE/RETURN pipeline receives both prior aliases
// and the second TERMINATE result columns.
func (s *Server) executeShowTerminateShowTerminateTransactions(requester *connState, query string, params cypher.Params, secondShowAt, secondTerminateAt int) (*cypher.Result, bool, error) {
	stage, err := parseRepeatedTransactionCommand(query, secondShowAt, secondTerminateAt)
	if err != nil {
		return nil, true, err
	}
	database, err := s.selectedDB(requester)
	if err != nil {
		return nil, true, err
	}

	// Validate the first three stages with a guaranteed non-existent sentinel
	// target. Unlike an empty target list, it preserves the TERMINATE YIELD row
	// shape so variables from the following SHOW remain analyzable even when
	// the fixture contains no matching transactions. It cannot terminate a live
	// transaction because server-generated IDs use the database transaction-ID
	// format, not this reserved sentinel.
	preflight := query[:stage.firstHeadEnd] + " ['__gqlite_preflight_only__'] " + query[stage.firstYieldAt:secondTerminateAt] + " RETURN *"
	preflightShowAt := findTopLevelShowTransactionsFrom(preflight, stage.firstTerminateAt+len("TERMINATE"))
	preflightRows, _, err := s.executeShowTerminateShowTransactions(requester, preflight, params, preflightShowAt)
	if err != nil {
		return nil, true, err
	}
	targetQuery, err := cypher.Parse("RETURN (" + stage.secondTarget + ") AS __gql_terminate_target")
	if err != nil {
		return nil, true, err
	}
	if err := cypher.AnalyzeQueryWithInitialVariables(targetQuery, preflightRows.Columns); err != nil {
		return nil, true, err
	}
	priorNames := make(map[string]bool, len(preflightRows.Columns))
	for _, name := range preflightRows.Columns {
		priorNames[strings.ToLower(name)] = true
	}
	for _, selector := range stage.termSelectors {
		if priorNames[strings.ToLower(selector.alias)] {
			return nil, true, fmt.Errorf("transaction command variable %q must be aliased to avoid a collision", selector.alias)
		}
	}
	combinedColumns := append([]string(nil), preflightRows.Columns...)
	termAliasColumns := make([]string, 0, len(stage.termSelectors))
	for _, selector := range stage.termSelectors {
		combinedColumns = append(combinedColumns, selector.alias)
		termAliasColumns = append(termAliasColumns, selector.alias)
	}
	validationQuery := "SHOW TRANSACTIONS YIELD " + quoteComposedTransactionColumns(preflightRows.Columns) + ", " + quoteComposedTransactionColumns(termAliasColumns) + " " + strings.TrimSpace(stage.secondYieldText[stage.yieldCut:]) + " " + stage.finalTail
	if _, _, err := database.ShowAdminPipelineWithCypher(validationQuery, "SHOW TRANSACTIONS YIELD ", &cypher.Result{Columns: combinedColumns}, params); err != nil {
		return nil, true, err
	}
	targetEvalQuery := "SHOW TRANSACTIONS YIELD " + quoteComposedTransactionColumns(preflightRows.Columns) + " RETURN (" + stage.secondTarget + ") AS __gql_terminate_target"
	preflightTargets, _, err := database.ShowAdminPipelineWithCypher(targetEvalQuery, "SHOW TRANSACTIONS YIELD ", preflightRows, params)
	if err != nil {
		return nil, true, err
	}
	version, _ := params[cypher.CypherVersionParam].(string)
	ignoreNullIDs := strings.HasPrefix(strings.TrimSpace(version), "25")
	for _, row := range preflightTargets.Rows {
		if _, err := composedTransactionIDs(row[0], ignoreNullIDs); err != nil {
			return nil, true, err
		}
	}

	// Execute SHOW→TERMINATE→SHOW only after all second-stage syntax has been
	// checked. RETURN * materializes the aliases needed by the final command.
	actualPrefix := query[:secondTerminateAt] + " RETURN *"
	priorRows, _, err := s.executeShowTerminateShowTransactions(requester, actualPrefix, params, secondShowAt)
	if err != nil {
		return nil, true, err
	}
	targetEval, _, err := database.ShowAdminPipelineWithCypher(
		"SHOW TRANSACTIONS YIELD "+quoteComposedTransactionColumns(priorRows.Columns)+" RETURN ("+stage.secondTarget+") AS __gql_terminate_target",
		"SHOW TRANSACTIONS YIELD ", priorRows, params)
	if err != nil {
		return nil, true, err
	}
	combined := &cypher.Result{Columns: combinedColumns}
	for rowIndex, priorRow := range priorRows.Rows {
		terminationParams := make(cypher.Params, len(params)+1)
		for key, value := range params {
			terminationParams[key] = value
		}
		terminationParams["__gql.composedTransactionID"] = targetEval.Rows[rowIndex][0]
		terminated, _, err := s.terminateTransactions("$__gql.composedTransactionID", requester, terminationParams)
		if err != nil {
			return nil, true, err
		}
		indexes := make([]int, len(stage.termSelectors))
		for index, selector := range stage.termSelectors {
			switch strings.ToLower(selector.source) {
			case "transactionid":
				indexes[index] = 0
			case "username":
				indexes[index] = 1
			case "message":
				indexes[index] = 2
			}
		}
		for _, terminatedRow := range terminated.Rows {
			row := append([]any(nil), priorRow...)
			for _, column := range indexes {
				row = append(row, terminatedRow[column])
			}
			combined.Rows = append(combined.Rows, row)
			combined.RawRows = append(combined.RawRows, append([]any(nil), row...))
		}
	}
	continuation := "SHOW TRANSACTIONS YIELD " + quoteComposedTransactionColumns(priorRows.Columns) + ", " + quoteComposedTransactionColumns(termAliasColumns) + " " + strings.TrimSpace(stage.secondYieldText[stage.yieldCut:]) + " " + stage.finalTail
	return database.ShowAdminPipelineWithCypher(continuation, "SHOW TRANSACTIONS YIELD ", combined, params)
}

// executeShowTerminateShowTerminateShowTerminateTransactions extends the
// materialized transaction-command pipeline by one SHOW/TERMINATE stage. All
// three termination targets and the final projection are preflighted against
// sentinel targets before any live transaction is terminated.
func (s *Server) executeShowTerminateShowTerminateShowTerminateTransactions(requester *connState, query string, params cypher.Params, secondShowAt, secondTerminateAt, thirdShowAt, thirdTerminateAt int) (*cypher.Result, bool, error) {
	if secondShowAt <= 0 || secondTerminateAt <= secondShowAt || thirdShowAt <= secondTerminateAt || thirdTerminateAt <= thirdShowAt {
		return nil, true, fmt.Errorf("composed transaction commands require SHOW→TERMINATE→SHOW→TERMINATE→SHOW→TERMINATE order")
	}
	stage, err := parseRepeatedTransactionCommand(query[:thirdShowAt]+" RETURN *", secondShowAt, secondTerminateAt)
	if err != nil {
		return nil, true, err
	}
	thirdYieldAt := findTopLevelWordFrom(query, "YIELD", thirdTerminateAt+len("TERMINATE"))
	if thirdYieldAt < 0 {
		return nil, true, fmt.Errorf("composed TERMINATE TRANSACTIONS requires YIELD before RETURN")
	}
	thirdReturnAt := findTopLevelWordFrom(query, "RETURN", thirdYieldAt+len("YIELD"))
	if thirdReturnAt < 0 {
		return nil, true, fmt.Errorf("composed transaction commands require a final RETURN")
	}
	thirdTarget := strings.TrimSpace(query[transactionCommandHeadEnd(query, thirdTerminateAt):thirdYieldAt])
	if thirdTarget == "" {
		return nil, true, fmt.Errorf("TERMINATE TRANSACTIONS requires a transaction ID expression")
	}
	thirdYieldText := strings.TrimSpace(query[thirdYieldAt+len("YIELD") : thirdReturnAt])
	thirdYieldCut := len(thirdYieldText)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if at := findTopLevelWord(thirdYieldText, modifier); at >= 0 && at < thirdYieldCut {
			thirdYieldCut = at
		}
	}
	thirdSelectors, err := parseComposedTransactionYield(strings.TrimSpace(thirdYieldText[:thirdYieldCut]), []string{"transactionId", "username", "message"})
	if err != nil {
		return nil, true, err
	}
	thirdFinalTail := strings.TrimSpace(query[thirdReturnAt:])

	database, err := s.selectedDB(requester)
	if err != nil {
		return nil, true, err
	}

	// Replace both earlier targets with reserved, non-existent IDs to obtain a
	// row shape for validating the third SHOW and TERMINATE without side effects.
	firstTermAt := stage.firstTerminateAt
	firstYieldAt := stage.firstYieldAt
	secondHeadEnd := transactionCommandHeadEnd(query, secondTerminateAt)
	secondYieldAt := findTopLevelWordFrom(query, "YIELD", secondTerminateAt+len("TERMINATE"))
	preflightPrefix := query[:transactionCommandHeadEnd(query, firstTermAt)] + " ['__gqlite_preflight_only__'] " +
		query[firstYieldAt:secondHeadEnd] + " ['__gqlite_preflight_only__'] " + query[secondYieldAt:thirdShowAt] + " RETURN *"
	preflightSecondShowAt := findTopLevelShowTransactionsFrom(preflightPrefix, firstTermAt+len("TERMINATE"))
	preflightSecondTerminateAt := findTopLevelTerminateTransactionsFrom(preflightPrefix, preflightSecondShowAt+len("SHOW"))
	preflightRows, _, err := s.executeShowTerminateShowTerminateTransactions(requester, preflightPrefix, params, preflightSecondShowAt, preflightSecondTerminateAt)
	if err != nil {
		return nil, true, err
	}
	thirdShowQuery := strings.TrimSpace(query[thirdShowAt:thirdTerminateAt]) + " RETURN *"
	preflightShowRows, _, err := s.executeShowTransactionsWithPriorRows(requester, preflightRows, thirdShowQuery, params)
	if err != nil {
		return nil, true, err
	}
	if err := validateComposedTerminationStage(database, preflightShowRows, thirdTarget, thirdSelectors, thirdYieldText[thirdYieldCut:], thirdFinalTail, params); err != nil {
		return nil, true, err
	}
	preflightTargetRows, err := evaluateComposedTerminationTarget(database, preflightShowRows, thirdTarget, params)
	if err != nil {
		return nil, true, err
	}
	version, _ := params[cypher.CypherVersionParam].(string)
	ignoreNullIDs := strings.HasPrefix(strings.TrimSpace(version), "25")
	for _, row := range preflightTargetRows.Rows {
		if _, err := composedTransactionIDs(row[0], ignoreNullIDs); err != nil {
			return nil, true, err
		}
	}

	// The first two live stages run only after the third stage has passed its
	// syntax, scope, type, selector, and final-projection checks.
	livePrefix := query[:thirdShowAt] + " RETURN *"
	liveSecondShowAt := findTopLevelShowTransactionsFrom(livePrefix, len("SHOW"))
	liveSecondTerminateAt := findTopLevelTerminateTransactionsFrom(livePrefix, liveSecondShowAt+len("SHOW"))
	priorRows, _, err := s.executeShowTerminateShowTerminateTransactions(requester, livePrefix, params, liveSecondShowAt, liveSecondTerminateAt)
	if err != nil {
		return nil, true, err
	}
	showRows, _, err := s.executeShowTransactionsWithPriorRows(requester, priorRows, thirdShowQuery, params)
	if err != nil {
		return nil, true, err
	}
	return s.executeComposedTerminationStage(database, requester, showRows, thirdTarget, thirdSelectors, thirdYieldText[thirdYieldCut:], thirdFinalTail, params)
}

func validateComposedTerminationStage(database *db.DB, priorRows *cypher.Result, target string, selectors []composedTransactionSelector, yieldModifiers, finalTail string, params cypher.Params) error {
	targetQuery, err := cypher.Parse("RETURN (" + target + ") AS __gql_terminate_target")
	if err != nil {
		return err
	}
	if err := cypher.AnalyzeQueryWithInitialVariables(targetQuery, priorRows.Columns); err != nil {
		return err
	}
	priorNames := make(map[string]bool, len(priorRows.Columns))
	for _, name := range priorRows.Columns {
		priorNames[strings.ToLower(name)] = true
	}
	termAliases := make([]string, 0, len(selectors))
	for _, selector := range selectors {
		if priorNames[strings.ToLower(selector.alias)] {
			return fmt.Errorf("transaction command variable %q must be aliased to avoid a collision", selector.alias)
		}
		termAliases = append(termAliases, selector.alias)
	}
	combinedColumns := append(append([]string(nil), priorRows.Columns...), termAliases...)
	validationQuery := "SHOW TRANSACTIONS YIELD " + quoteComposedTransactionColumns(combinedColumns) + " " + strings.TrimSpace(yieldModifiers) + " " + finalTail
	_, _, err = database.ShowAdminPipelineWithCypher(validationQuery, "SHOW TRANSACTIONS YIELD ", &cypher.Result{Columns: combinedColumns}, params)
	return err
}

func evaluateComposedTerminationTarget(database *db.DB, priorRows *cypher.Result, target string, params cypher.Params) (*cypher.Result, error) {
	targetQuery := "SHOW TRANSACTIONS YIELD " + quoteComposedTransactionColumns(priorRows.Columns) + " RETURN (" + target + ") AS __gql_terminate_target"
	result, _, err := database.ShowAdminPipelineWithCypher(targetQuery, "SHOW TRANSACTIONS YIELD ", priorRows, params)
	return result, err
}

func (s *Server) executeComposedTerminationStage(database *db.DB, requester *connState, priorRows *cypher.Result, target string, selectors []composedTransactionSelector, yieldModifiers, finalTail string, params cypher.Params) (*cypher.Result, bool, error) {
	targets, err := evaluateComposedTerminationTarget(database, priorRows, target, params)
	if err != nil {
		return nil, true, err
	}
	termAliases := make([]string, 0, len(selectors))
	for _, selector := range selectors {
		termAliases = append(termAliases, selector.alias)
	}
	combinedColumns := append(append([]string(nil), priorRows.Columns...), termAliases...)
	combined := &cypher.Result{Columns: combinedColumns}
	version, _ := params[cypher.CypherVersionParam].(string)
	ignoreNullIDs := strings.HasPrefix(strings.TrimSpace(version), "25")
	indexes := make([]int, len(selectors))
	for index, selector := range selectors {
		switch strings.ToLower(selector.source) {
		case "transactionid":
			indexes[index] = 0
		case "username":
			indexes[index] = 1
		case "message":
			indexes[index] = 2
		}
	}
	for rowIndex, priorRow := range priorRows.Rows {
		ids, err := composedTransactionIDs(targets.Rows[rowIndex][0], ignoreNullIDs)
		if err != nil {
			return nil, true, err
		}
		if len(ids) == 0 {
			continue
		}
		terminationParams := make(cypher.Params, len(params)+1)
		for key, value := range params {
			terminationParams[key] = value
		}
		terminationIDs := make([]any, len(ids))
		for index := range ids {
			terminationIDs[index] = ids[index]
		}
		terminationParams["__gql.composedTransactionID"] = terminationIDs
		terminated, _, err := s.terminateTransactions("$__gql.composedTransactionID", requester, terminationParams)
		if err != nil {
			return nil, true, err
		}
		for _, terminatedRow := range terminated.Rows {
			row := append([]any(nil), priorRow...)
			for _, column := range indexes {
				row = append(row, terminatedRow[column])
			}
			combined.Rows = append(combined.Rows, row)
			combined.RawRows = append(combined.RawRows, append([]any(nil), row...))
		}
	}
	continuation := "SHOW TRANSACTIONS YIELD " + quoteComposedTransactionColumns(combinedColumns) + " " + strings.TrimSpace(yieldModifiers) + " " + finalTail
	result, _, err := database.ShowAdminPipelineWithCypher(continuation, "SHOW TRANSACTIONS YIELD ", combined, params)
	return result, true, err
}

type repeatedTransactionCommand struct {
	firstTerminateAt int
	firstYieldAt     int
	firstHeadEnd     int
	secondTarget     string
	secondYieldText  string
	yieldCut         int
	termSelectors    []composedTransactionSelector
	finalTail        string
}

func parseRepeatedTransactionCommand(query string, secondShowAt, secondTerminateAt int) (repeatedTransactionCommand, error) {
	stage := repeatedTransactionCommand{firstTerminateAt: findTopLevelTerminateTransactions(query)}
	stage.firstYieldAt = findTopLevelWordFrom(query, "YIELD", stage.firstTerminateAt+len("TERMINATE"))
	if stage.firstTerminateAt < 0 || stage.firstYieldAt < 0 || stage.firstYieldAt >= secondShowAt || secondTerminateAt <= secondShowAt {
		return stage, fmt.Errorf("composed transaction commands require SHOW→TERMINATE→SHOW→TERMINATE order")
	}
	stage.firstHeadEnd = transactionCommandHeadEnd(query, stage.firstTerminateAt)
	secondYieldAt := findTopLevelWordFrom(query, "YIELD", secondTerminateAt+len("TERMINATE"))
	if secondYieldAt < 0 {
		return stage, fmt.Errorf("composed TERMINATE TRANSACTIONS requires YIELD before RETURN")
	}
	returnAt := findTopLevelWordFrom(query, "RETURN", secondYieldAt+len("YIELD"))
	if returnAt < 0 {
		return stage, fmt.Errorf("composed transaction commands require a final RETURN")
	}
	stage.secondTarget = strings.TrimSpace(query[transactionCommandHeadEnd(query, secondTerminateAt):secondYieldAt])
	if stage.secondTarget == "" {
		return stage, fmt.Errorf("TERMINATE TRANSACTIONS requires a transaction ID expression")
	}
	stage.secondYieldText = strings.TrimSpace(query[secondYieldAt+len("YIELD") : returnAt])
	stage.yieldCut = len(stage.secondYieldText)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if at := findTopLevelWord(stage.secondYieldText, modifier); at >= 0 && at < stage.yieldCut {
			stage.yieldCut = at
		}
	}
	selectors, err := parseComposedTransactionYield(strings.TrimSpace(stage.secondYieldText[:stage.yieldCut]), []string{"transactionId", "username", "message"})
	if err != nil {
		return stage, err
	}
	stage.termSelectors = selectors
	stage.finalTail = strings.TrimSpace(query[returnAt:])
	return stage, nil
}

func transactionCommandHeadEnd(query string, commandAt int) int {
	if commandAt < 0 || commandAt+len("TERMINATE") > len(query) {
		return -1
	}
	index := commandAt + len("TERMINATE")
	for index < len(query) && (query[index] == ' ' || query[index] == '\t' || query[index] == '\r' || query[index] == '\n') {
		index++
	}
	if !strings.HasPrefix(strings.ToUpper(query[index:]), "TRANSACTION") {
		return -1
	}
	index += len("TRANSACTION")
	if index < len(query) && (query[index] == 'S' || query[index] == 's') {
		index++
	}
	if index < len(query) && isAdminWordByte(query[index]) {
		return -1
	}
	return index
}

func quoteComposedTransactionColumns(columns []string) string {
	return strings.Join(columns, ", ")
}

// executeShowShowTransactions evaluates the documented SHOW TRANSACTION[s]
// chaining form over visibility-filtered tables. Variables yielded by the
// first command remain in scope for the second command's YIELD continuation.
func (s *Server) executeShowShowTransactions(requester *connState, query string, params cypher.Params, secondShowAt int) (*cypher.Result, bool, error) {
	firstShowAt := findTopLevelShowTransactions(query)
	firstYieldAt := findTopLevelWordFrom(query, "YIELD", firstShowAt+len("SHOW"))
	if firstShowAt != 0 || firstYieldAt < 0 || firstYieldAt >= secondShowAt {
		return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS requires YIELD before each command")
	}
	firstHead := strings.TrimSpace(query[:firstYieldAt])
	firstSuffix := strings.TrimSpace(query[firstYieldAt+len("YIELD") : secondShowAt])
	firstCut := len(firstSuffix)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if at := findTopLevelWord(firstSuffix, modifier); at >= 0 && at < firstCut {
			firstCut = at
		}
	}
	firstSelectors, err := parseComposedTransactionYield(strings.TrimSpace(firstSuffix[:firstCut]), nil)
	if err != nil {
		return nil, true, err
	}
	database, err := s.selectedDB(requester)
	if err != nil {
		return nil, true, err
	}
	firstBase, handled, err := s.showAuthorizedTransactions(requester, firstHead, params)
	if err != nil || !handled {
		return nil, true, err
	}
	firstAliases := make([]string, 0, len(firstSelectors))
	for _, selector := range firstSelectors {
		firstAliases = append(firstAliases, selector.alias)
	}
	firstPipeline := "SHOW TRANSACTIONS YIELD " + firstSuffix + " RETURN " + strings.Join(firstAliases, ", ")
	firstRows, _, err := database.ShowAdminPipelineWithCypher(firstPipeline, "SHOW TRANSACTIONS YIELD ", firstBase, params)
	if err != nil {
		return nil, true, err
	}
	return s.executeShowTransactionsWithPriorRows(requester, firstRows, strings.TrimSpace(query[secondShowAt:]), params)
}

func (s *Server) executeShowTransactionsWithPriorRows(requester *connState, firstRows *cypher.Result, query string, params cypher.Params) (*cypher.Result, bool, error) {
	secondShowAt := findTopLevelShowTransactions(query)
	secondYieldAt := findTopLevelWordFrom(query, "YIELD", secondShowAt+len("SHOW"))
	if secondYieldAt < 0 {
		return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS requires YIELD before each command")
	}
	secondHeader := strings.TrimSpace(query[secondShowAt:secondYieldAt])
	if !strings.EqualFold(secondHeader, "SHOW TRANSACTIONS") && !strings.EqualFold(secondHeader, "SHOW TRANSACTION") {
		return nil, true, fmt.Errorf("the second composed SHOW TRANSACTIONS command cannot have an ID selector")
	}
	returnAt := findTopLevelWordFrom(query, "RETURN", secondYieldAt+len("YIELD"))
	if returnAt < 0 {
		return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS requires a final RETURN")
	}
	secondSuffix := strings.TrimSpace(query[secondYieldAt+len("YIELD") : returnAt])
	secondCut := len(secondSuffix)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if at := findTopLevelWord(secondSuffix, modifier); at >= 0 && at < secondCut {
			secondCut = at
		}
	}
	secondBase, handled, err := s.showAuthorizedTransactions(requester, "SHOW TRANSACTIONS", params)
	if err != nil || !handled {
		return nil, true, err
	}
	secondSelectors, err := parseComposedTransactionYield(strings.TrimSpace(secondSuffix[:secondCut]), secondBase.Columns)
	if err != nil {
		return nil, true, err
	}
	columns := append([]string(nil), firstRows.Columns...)
	columnIndexes := make(map[string]int, len(firstRows.Columns)+len(secondBase.Columns))
	for index, name := range firstRows.Columns {
		columnIndexes[strings.ToLower(name)] = index
	}
	secondSourceNames := make(map[string]string, len(secondBase.Columns))
	for _, name := range secondBase.Columns {
		scoped := "__gql_second_show_" + name
		for suffix := 1; ; suffix++ {
			if _, exists := columnIndexes[strings.ToLower(scoped)]; !exists {
				break
			}
			scoped = fmt.Sprintf("__gql_second_show_%s_%d", name, suffix)
		}
		columnIndexes[strings.ToLower(scoped)] = len(columns)
		secondSourceNames[strings.ToLower(name)] = scoped
		columns = append(columns, scoped)
	}
	for _, selector := range secondSelectors {
		if _, exists := columnIndexes[strings.ToLower(selector.alias)]; exists {
			return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS variable %q conflicts with an earlier YIELD", selector.alias)
		}
	}
	combined := &cypher.Result{Columns: columns}
	for _, firstRow := range firstRows.Rows {
		for _, secondRow := range secondBase.Rows {
			row := make([]any, 0, len(columns))
			row = append(row, firstRow...)
			for index := range secondBase.Columns {
				if index < len(secondRow) {
					row = append(row, secondRow[index])
				} else {
					row = append(row, nil)
				}
			}
			combined.Rows = append(combined.Rows, row)
			combined.RawRows = append(combined.RawRows, append([]any(nil), row...))
		}
	}
	yieldSelectors := make([]string, 0, len(secondSelectors)+len(firstRows.Columns))
	for _, selector := range secondSelectors {
		yieldSelectors = append(yieldSelectors, secondSourceNames[strings.ToLower(selector.source)]+" AS "+selector.alias)
	}
	for _, name := range firstRows.Columns {
		yieldSelectors = append(yieldSelectors, name)
	}
	continuation := "SHOW TRANSACTIONS YIELD " + strings.Join(yieldSelectors, ", ")
	if secondCut < len(secondSuffix) {
		continuation += " " + strings.TrimSpace(secondSuffix[secondCut:])
	}
	continuation += " RETURN " + strings.TrimSpace(query[returnAt+len("RETURN"):])
	database, err := s.selectedDB(requester)
	if err != nil {
		return nil, true, err
	}
	return database.ShowAdminPipelineWithCypher(continuation, "SHOW TRANSACTIONS YIELD ", combined, params)
}

// executeTerminateThenShowTransactions implements the documented reverse
// transaction-command chain. The terminated command's yielded values become
// columns in the following SHOW table, whose rows are still visibility-filtered
// before YIELD/WHERE/RETURN are evaluated.
func (s *Server) executeTerminateThenShowTransactions(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	yieldAt := findTopLevelWord(query, "YIELD")
	showAt := findTopLevelShowTransactions(query)
	if yieldAt < 0 || showAt < 0 || yieldAt > showAt {
		return nil, true, fmt.Errorf("composed transaction commands require TERMINATE YIELD followed by SHOW TRANSACTIONS")
	}
	returnAt := findTopLevelWordFrom(query, "RETURN", showAt)
	if returnAt < 0 {
		return nil, true, fmt.Errorf("composed transaction commands require a final RETURN")
	}
	termHead := strings.TrimSpace(query[len("TERMINATE"):yieldAt])
	if !isTopLevelTransactionCommand("TERMINATE "+termHead, "TERMINATE") || termHead == "" {
		return nil, true, fmt.Errorf("TERMINATE TRANSACTIONS requires transaction IDs")
	}
	termSpec := strings.TrimSpace(termHead[len("TRANSACTION"):])
	if len(termHead) > len("TRANSACTION") && (termHead[len("TRANSACTION")] == 'S' || termHead[len("TRANSACTION")] == 's') {
		termSpec = strings.TrimSpace(termHead[len("TRANSACTIONS"):])
	}
	if termSpec == "" {
		return nil, true, fmt.Errorf("TERMINATE TRANSACTIONS requires transaction IDs")
	}
	termSelectorText := strings.TrimSpace(query[yieldAt+len("YIELD") : showAt])
	termSelectors, err := parseComposedTransactionYield(termSelectorText, []string{"transactionId", "username", "message"})
	if err != nil {
		return nil, true, err
	}
	showText := strings.TrimSpace(query[showAt:])
	showYieldAt := findTopLevelWord(showText, "YIELD")
	if showYieldAt < 0 {
		return nil, true, fmt.Errorf("composed SHOW TRANSACTIONS requires an explicit YIELD")
	}
	showHeader := strings.TrimSpace(showText[:showYieldAt])
	if !strings.EqualFold(showHeader, "SHOW TRANSACTIONS") && !strings.EqualFold(showHeader, "SHOW TRANSACTION") {
		return nil, true, fmt.Errorf("composed transaction commands currently require SHOW TRANSACTIONS without an ID selector")
	}
	showYieldText := strings.TrimSpace(showText[showYieldAt+len("YIELD"):])
	finalReturnAt := findTopLevelWord(showYieldText, "RETURN")
	showYieldBody := strings.TrimSpace(showYieldText[:finalReturnAt])
	showModifierAt := len(showYieldBody)
	for _, modifier := range []string{"WHERE", "ORDER", "SKIP", "LIMIT"} {
		if at := findTopLevelWord(showYieldBody, modifier); at >= 0 && at < showModifierAt {
			showModifierAt = at
		}
	}
	showSelectors, err := parseComposedTransactionYield(strings.TrimSpace(showYieldBody[:showModifierAt]), nil)
	if err != nil {
		return nil, true, err
	}
	showRows, handled, err := s.showAuthorizedTransactions(requester, "SHOW TRANSACTIONS", params)
	if err != nil || !handled {
		return nil, true, err
	}
	showColumnIndexes := make(map[string]int, len(showRows.Columns))
	for index, name := range showRows.Columns {
		showColumnIndexes[strings.ToLower(name)] = index
	}
	for _, selector := range showSelectors {
		if _, exists := showColumnIndexes[strings.ToLower(selector.source)]; !exists {
			return nil, true, fmt.Errorf("unknown SHOW TRANSACTIONS column %q", selector.source)
		}
	}
	columns := make([]string, 0, len(termSelectors)+len(showRows.Columns))
	columnIndexes := make(map[string]int, cap(columns))
	for _, selector := range termSelectors {
		key := strings.ToLower(selector.alias)
		columnIndexes[key] = len(columns)
		columns = append(columns, selector.alias)
	}
	for _, name := range showRows.Columns {
		key := strings.ToLower(name)
		if _, duplicate := columnIndexes[key]; duplicate {
			return nil, true, fmt.Errorf("transaction command variable %q must be aliased to avoid a collision", name)
		}
		columnIndexes[key] = len(columns)
		columns = append(columns, name)
	}
	combined := &cypher.Result{Columns: columns}
	// Carry prior-command variables through the SHOW projection so RETURN can
	// reference them, as it can in Neo4j's composed command pipeline.
	seenAliases := make(map[string]bool, len(showSelectors)+len(termSelectors))
	selectors := make([]string, 0, len(showSelectors)+len(termSelectors))
	for _, selector := range showSelectors {
		selectors = append(selectors, selector.source+" AS "+selector.alias)
		seenAliases[strings.ToLower(selector.alias)] = true
	}
	for _, selector := range termSelectors {
		if !seenAliases[strings.ToLower(selector.alias)] {
			selectors = append(selectors, selector.alias)
			seenAliases[strings.ToLower(selector.alias)] = true
		}
	}
	// YIELD modifiers follow the comma-separated selector list; keep them
	// outside that list when rebuilding the synthetic SHOW pipeline.
	continuation := "SHOW TRANSACTIONS YIELD " + strings.Join(selectors, ", ")
	if showModifierAt < len(showYieldBody) {
		continuation += " " + strings.TrimSpace(showYieldBody[showModifierAt:])
	}
	continuation += " " + strings.TrimSpace(showYieldText[finalReturnAt:])
	if _, valid, validateErr := db.ShowAdminPipeline(continuation, "SHOW TRANSACTIONS YIELD ", &cypher.Result{Columns: columns}, params); validateErr != nil || !valid {
		if validateErr != nil {
			return nil, true, validateErr
		}
		return nil, true, fmt.Errorf("invalid composed SHOW TRANSACTIONS continuation")
	}
	terminated, _, err := s.terminateTransactions(termSpec, requester, params)
	if err != nil {
		return nil, true, err
	}
	showRows, handled, err = s.showAuthorizedTransactions(requester, "SHOW TRANSACTIONS", params)
	if err != nil || !handled {
		return nil, true, err
	}
	for _, terminatedRow := range terminated.Rows {
		termValues := make([]any, len(termSelectors))
		for index, selector := range termSelectors {
			termIndex := -1
			for sourceIndex, name := range terminated.Columns {
				if strings.EqualFold(name, selector.source) {
					termIndex = sourceIndex
					break
				}
			}
			termValues[index] = terminatedRow[termIndex]
		}
		for _, showRow := range showRows.Rows {
			row := append([]any(nil), termValues...)
			for index := range showRows.Columns {
				if index < len(showRow) {
					row = append(row, showRow[index])
				} else {
					row = append(row, nil)
				}
			}
			combined.Rows = append(combined.Rows, row)
			combined.RawRows = append(combined.RawRows, append([]any(nil), row...))
		}
	}
	database, err := s.selectedDB(requester)
	if err != nil {
		return nil, true, err
	}
	return database.ShowAdminPipelineWithCypher(continuation, "SHOW TRANSACTIONS YIELD ", combined, params)
}

type composedTransactionSelector struct{ source, alias string }

func parseComposedTransactionYield(text string, known []string) ([]composedTransactionSelector, error) {
	text = strings.TrimSpace(text)
	if text == "" || text == "*" {
		return nil, fmt.Errorf("composed transaction commands require an explicit list of YIELD columns")
	}
	knownColumns := make(map[string]bool, len(known))
	for _, name := range known {
		knownColumns[strings.ToLower(name)] = true
	}
	var selectors []composedTransactionSelector
	for _, item := range strings.Split(text, ",") {
		fields := strings.Fields(strings.TrimSpace(item))
		if len(fields) != 1 && !(len(fields) == 3 && strings.EqualFold(fields[1], "AS")) {
			return nil, fmt.Errorf("composed transaction commands support named YIELD columns with optional aliases")
		}
		selector := composedTransactionSelector{source: fields[0], alias: fields[0]}
		if len(fields) == 3 {
			selector.alias = fields[2]
		}
		if len(knownColumns) != 0 && !knownColumns[strings.ToLower(selector.source)] {
			return nil, fmt.Errorf("unknown transaction command column %q", selector.source)
		}
		for _, previous := range selectors {
			if strings.EqualFold(previous.alias, selector.alias) {
				return nil, fmt.Errorf("duplicate transaction command variable %q", selector.alias)
			}
		}
		selectors = append(selectors, selector)
	}
	return selectors, nil
}

func isTopLevelTransactionCommand(source, command string) bool {
	index := findTopLevelWord(source, command)
	if index != 0 {
		return false
	}
	rest := strings.TrimSpace(source[len(command):])
	return strings.HasPrefix(strings.ToUpper(rest), "TRANSACTION") &&
		(len(rest) == len("TRANSACTION") || rest[len("TRANSACTION")] == 'S' ||
			rest[len("TRANSACTION")] == 's' || !isAdminWordByte(rest[len("TRANSACTION")]))
}

func findTopLevelShowTransactions(source string) int {
	return findTopLevelShowTransactionsFrom(source, 0)
}

func findTopLevelShowTransactionsFrom(source string, offset int) int {
	for offset < len(source) {
		index := findTopLevelWordFrom(source, "SHOW", offset)
		if index < 0 {
			return -1
		}
		rest := strings.TrimSpace(source[index+len("SHOW"):])
		upper := strings.ToUpper(rest)
		if strings.HasPrefix(upper, "TRANSACTION") && (len(rest) == len("TRANSACTION") ||
			len(rest) > len("TRANSACTION") && (rest[len("TRANSACTION")] == 'S' || rest[len("TRANSACTION")] == 's' || !isAdminWordByte(rest[len("TRANSACTION")]))) {
			return index
		}
		offset = index + len("SHOW")
	}
	return -1
}

func findTopLevelTerminateTransactions(source string) int {
	return findTopLevelTerminateTransactionsFrom(source, 0)
}

func findTopLevelTerminateTransactionsFrom(source string, offset int) int {
	index := offset
	for index < len(source) {
		if index = findTopLevelWordFrom(source, "TERMINATE", index); index < 0 {
			return -1
		}
		after := index + len("TERMINATE")
		for after < len(source) && (source[after] == ' ' || source[after] == '\t' || source[after] == '\r' || source[after] == '\n') {
			after++
		}
		if after < len(source) && strings.HasPrefix(strings.ToUpper(source[after:]), "TRANSACTION") {
			end := after + len("TRANSACTION")
			if end < len(source) && (source[end] == 'S' || source[end] == 's') {
				end++
			}
			if end == len(source) || !isAdminWordByte(source[end]) {
				return index
			}
		}
		index += len("TERMINATE")
	}
	return -1
}

func keysOfCypherRow(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func composedTransactionIDs(value any, ignoreNull bool) ([]string, error) {
	if value == nil {
		if ignoreNull {
			return nil, nil
		}
		return nil, fmt.Errorf("transaction IDs must be strings or a list of strings")
	}
	values, isList := value.([]any)
	if !isList {
		if strings, ok := value.([]string); ok {
			values = make([]any, len(strings))
			for index := range strings {
				values[index] = strings[index]
			}
			isList = true
		}
	}
	if !isList {
		id, ok := value.(string)
		if !ok || id == "" {
			return nil, fmt.Errorf("transaction IDs must be strings")
		}
		return []string{id}, nil
	}
	ids := make([]string, 0, len(values))
	for _, item := range values {
		if item == nil && ignoreNull {
			continue
		}
		id, ok := item.(string)
		if !ok || id == "" {
			return nil, fmt.Errorf("transaction IDs must be strings")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func findTopLevelWord(source, word string) int { return findTopLevelWordFrom(source, word, 0) }

func findTopLevelWordFrom(source, word string, start int) int {
	var quote byte
	paren, bracket, brace := 0, 0, 0
	for index := start; index < len(source); index++ {
		ch := source[index]
		if quote != 0 {
			if ch == quote {
				if index+1 < len(source) && source[index+1] == quote {
					index++
				} else {
					quote = 0
				}
			} else if ch == '\\' && quote != '`' && index+1 < len(source) {
				index++
			}
			continue
		}
		if ch == '\'' || ch == '"' || ch == '`' {
			quote = ch
			continue
		}
		if ch == '/' && index+1 < len(source) && source[index+1] == '/' {
			for index < len(source) && source[index] != '\n' {
				index++
			}
			continue
		}
		if ch == '/' && index+1 < len(source) && source[index+1] == '*' {
			index += 2
			for index+1 < len(source) && !(source[index] == '*' && source[index+1] == '/') {
				index++
			}
			index++
			continue
		}
		switch ch {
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
		}
		if paren != 0 || bracket != 0 || brace != 0 || index+len(word) > len(source) || !strings.EqualFold(source[index:index+len(word)], word) {
			continue
		}
		if index > 0 && isAdminWordByte(source[index-1]) || index+len(word) < len(source) && isAdminWordByte(source[index+len(word)]) {
			continue
		}
		return index
	}
	return -1
}

func isAdminWordByte(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_'
}

// systemUpgradeProcedureCall recognizes the two legacy schema-upgrade
// procedures. The system database is a virtual DBMS catalog in GrafQLite, so
// these no-op/current-state responses must be dispatched before graph DB
// selection; Neo4j 5.26 has already upgraded its system sub-graph on startup.
func systemUpgradeProcedureCall(query string) (string, bool) {
	parsed, err := cypher.Parse(query)
	if err != nil || parsed == nil || len(parsed.Clauses) == 0 {
		return "", false
	}
	call, ok := parsed.Clauses[0].(cypher.CallClause)
	if !ok {
		return "", false
	}
	for _, name := range []string{"dbms.upgradeStatus", "dbms.upgrade"} {
		if strings.EqualFold(call.Proc, name) {
			return name, true
		}
	}
	return "", false
}

func isBareSystemUpgradeProcedureCall(query string) bool {
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
	procedure, ok := systemUpgradeProcedureCall(trimmed)
	if !ok {
		return false
	}
	parsed, err := cypher.Parse(trimmed)
	if err != nil || len(parsed.Clauses) != 1 {
		return false
	}
	call := parsed.Clauses[0].(cypher.CallClause)
	return len(call.Args) == 0 && len(call.Yields) == 0 && !call.YieldStar && !call.InQuery && (procedure == "dbms.upgradeStatus" || procedure == "dbms.upgrade")
}

func parseAliasProperties(source string) (map[string]any, error) {
	if strings.TrimSpace(source) == "" {
		return map[string]any{}, nil
	}
	parsed, err := cypher.Parse("RETURN " + source + " AS __alias_properties")
	if err != nil {
		return nil, fmt.Errorf("invalid alias properties: %w", err)
	}
	result, err := cypher.Exec(graph.New(), parsed)
	if err != nil {
		return nil, fmt.Errorf("invalid alias properties: %w", err)
	}
	if result.RowCount() != 1 {
		return nil, fmt.Errorf("alias properties must evaluate to one map")
	}
	properties, ok := result.Rows[0][0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("alias properties must evaluate to a map")
	}
	return properties, nil
}

func parseAliasDriver(source string) (map[string]any, error) {
	if strings.TrimSpace(source) == "" {
		return nil, nil
	}
	var ok bool
	if source, ok = firstCypherMapLiteral(source); !ok {
		return nil, fmt.Errorf("invalid DRIVER map")
	}
	options, err := parseAliasProperties(source)
	if err != nil {
		return nil, err
	}
	result := make(map[string]any, len(options))
	for key, value := range options {
		key = strings.ToLower(key)
		switch key {
		case "ssl_enforced":
			if _, ok := value.(bool); !ok {
				return nil, fmt.Errorf("driver setting %q must be BOOLEAN", key)
			}
		case "connection_timeout", "connection_max_lifetime", "connection_pool_acquisition_timeout", "connection_pool_idle_test":
			nanos, err := aliasDurationNanos(value)
			if err != nil {
				return nil, fmt.Errorf("driver setting %q: %w", key, err)
			}
			value = nanos
		case "connection_pool_max_size":
			switch integer := value.(type) {
			case int:
				value = int64(integer)
			case int32:
				value = int64(integer)
			case int64:
			default:
				return nil, fmt.Errorf("driver setting %q must be INTEGER", key)
			}
		case "logging_level":
			level, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("driver setting %q must be STRING", key)
			}
			value = strings.ToUpper(level)
		default:
			return nil, fmt.Errorf("unsupported remote alias driver setting %q", key)
		}
		result[key] = value
	}
	return result, nil
}

func firstCypherMapLiteral(source string) (string, bool) {
	source = strings.TrimSpace(source)
	if source == "" || source[0] != '{' {
		return "", false
	}
	depth := 0
	var quote byte
	for index := 0; index < len(source); index++ {
		current := source[index]
		if quote != 0 {
			if current == quote {
				if index+1 < len(source) && source[index+1] == quote {
					index++
					continue
				}
				quote = 0
			}
			continue
		}
		if current == '\'' || current == '"' || current == '`' {
			quote = current
			continue
		}
		switch current {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return source[:index+1], true
			}
		}
	}
	return "", false
}

func parseAliasAdminTail(source string) (map[string]any, string, map[string]any, error) {
	rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(source), ";"))
	var driver, properties map[string]any
	language := ""
	if strings.HasPrefix(strings.ToUpper(rest), "DRIVER") && (len(rest) == len("DRIVER") || isAdminSpace(rest[len("DRIVER")])) {
		rest = strings.TrimSpace(rest[len("DRIVER"):])
		literal, ok := firstCypherMapLiteral(rest)
		if !ok {
			return nil, "", nil, fmt.Errorf("invalid DRIVER map")
		}
		var err error
		driver, err = parseAliasDriver(literal)
		if err != nil {
			return nil, "", nil, err
		}
		rest = strings.TrimSpace(rest[len(literal):])
	}
	if match := regexp.MustCompile(`(?is)^DEFAULT\s+LANGUAGE\s+CYPHER\s+(5|25)\b`).FindStringSubmatch(rest); match != nil {
		language = match[1]
		rest = strings.TrimSpace(rest[len(match[0]):])
	}
	if strings.HasPrefix(strings.ToUpper(rest), "PROPERTIES") && (len(rest) == len("PROPERTIES") || isAdminSpace(rest[len("PROPERTIES")])) {
		rest = strings.TrimSpace(rest[len("PROPERTIES"):])
		literal, ok := firstCypherMapLiteral(rest)
		if !ok {
			return nil, "", nil, fmt.Errorf("invalid alias PROPERTIES map")
		}
		var err error
		properties, err = parseAliasProperties(literal)
		if err != nil {
			return nil, "", nil, err
		}
		rest = strings.TrimSpace(rest[len(literal):])
	}
	if rest != "" {
		return nil, "", nil, fmt.Errorf("unsupported or malformed remote alias options near %q", rest)
	}
	return driver, language, properties, nil
}

func isAdminSpace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\r' || value == '\n'
}

func aliasDurationNanos(value any) (int64, error) {
	switch duration := value.(type) {
	case time.Duration:
		if duration < 0 {
			return 0, fmt.Errorf("expected non-negative DURATION, got %s", duration)
		}
		return int64(duration), nil
	case cypher.DurationValue:
		if duration.Months != 0 || duration.Days < 0 || duration.Seconds < 0 || duration.Nanos < 0 {
			return 0, fmt.Errorf("expected non-negative fixed-length DURATION")
		}
		total := new(big.Int).Mul(big.NewInt(duration.Days), big.NewInt(int64(24*time.Hour)))
		total.Add(total, new(big.Int).Mul(big.NewInt(duration.Seconds), big.NewInt(int64(time.Second))))
		total.Add(total, big.NewInt(duration.Nanos))
		if !total.IsInt64() || total.Sign() < 0 {
			return 0, fmt.Errorf("DURATION exceeds driver timeout range")
		}
		return total.Int64(), nil
	case string:
		parsed, err := time.ParseDuration(duration)
		if err == nil && parsed >= 0 {
			return int64(parsed), nil
		}
		if strings.HasPrefix(strings.ToUpper(duration), "P") {
			if nanos, isoErr := aliasISO8601DurationNanos(strings.ToUpper(duration)); isoErr == nil {
				return nanos, nil
			}
		}
		if err != nil || parsed < 0 {
			return 0, fmt.Errorf("expected non-negative DURATION, got %q", duration)
		}
		return 0, fmt.Errorf("expected non-negative DURATION, got %q", duration)
	default:
		return 0, fmt.Errorf("expected DURATION, got %T (%v)", value, value)
	}
}

var aliasISODurationRE = regexp.MustCompile(`^P(?:(\d+(?:\.\d+)?)D)?(?:T(?:(\d+(?:\.\d+)?)H)?(?:(\d+(?:\.\d+)?)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

func aliasISO8601DurationNanos(value string) (int64, error) {
	match := aliasISODurationRE.FindStringSubmatch(value)
	if match == nil || (match[1] == "" && match[2] == "" && match[3] == "" && match[4] == "") {
		return 0, fmt.Errorf("invalid fixed duration")
	}
	units := []int64{int64(24 * time.Hour), int64(time.Hour), int64(time.Minute), int64(time.Second)}
	total := new(big.Rat)
	for index, component := range match[1:] {
		if component == "" {
			continue
		}
		amount, ok := new(big.Rat).SetString(component)
		if !ok {
			return 0, fmt.Errorf("invalid duration component")
		}
		total.Add(total, new(big.Rat).Mul(amount, new(big.Rat).SetInt64(units[index])))
	}
	whole := new(big.Int).Quo(total.Num(), total.Denom())
	if !whole.IsInt64() || whole.Sign() < 0 {
		return 0, fmt.Errorf("duration is outside the supported range")
	}
	return whole.Int64(), nil
}

func (s *Server) showSettings(requester *connState, query, trimmed string, params cypher.Params) (*cypher.Result, bool, error) {
	commandEnd := len("SHOW SETTINGS")
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "SHOW SETTING") && !strings.HasPrefix(upper, "SHOW SETTINGS") {
		commandEnd = len("SHOW SETTING")
	}
	remainder := strings.TrimSpace(trimmed[commandEnd:])
	yieldAt := showSettingsYieldOffset(trimmed, commandEnd)
	selectorText := remainder
	if yieldAt >= 0 {
		selectorText = strings.TrimSpace(trimmed[commandEnd:yieldAt])
	}
	var names []string
	if selectorText != "" {
		names = make([]string, 0)
		for _, expression := range splitShowSettingsSelectors(selectorText) {
			parsed, err := cypher.Parse("RETURN " + expression)
			if err != nil {
				return nil, true, fmt.Errorf("invalid SHOW SETTINGS selector: %w", err)
			}
			selected, err := cypher.ExecParams(graph.New(), parsed, params)
			if err != nil {
				return nil, true, fmt.Errorf("invalid SHOW SETTINGS selector: %w", err)
			}
			if selected.RowCount() != 1 || len(selected.Rows[0]) == 0 {
				return nil, true, fmt.Errorf("SHOW SETTINGS selector must resolve to a string or list of strings")
			}
			resolved, err := showSettingNames(selected.Rows[0][0])
			if err != nil {
				return nil, true, err
			}
			names = append(names, resolved...)
		}
	}
	result := cypher.ConfigurationSettingsResult(names)
	if requester != nil && s.authEnabled() {
		visible := &cypher.Result{Columns: append([]string(nil), result.Columns...)}
		for _, row := range result.Rows {
			if len(row) == 0 {
				continue
			}
			setting, _ := row[0].(string)
			granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW SETTING", Element: setting})
			if granted && !denied {
				visible.Rows = append(visible.Rows, row)
				visible.RawRows = append(visible.RawRows, row)
			}
		}
		result = visible
	}
	if yieldAt >= 0 {
		prefix := strings.TrimSpace(trimmed[:yieldAt]) + " YIELD "
		projected, handled, err := s.showPipelineWithSelectedDatabase(requester, query, prefix, result, params)
		if !handled {
			return nil, true, fmt.Errorf("invalid SHOW SETTINGS YIELD clause")
		}
		return projected, true, err
	}
	defaultColumns := map[string]int{"name": 0, "value": 1, "isDynamic": 2, "defaultValue": 3, "description": 4}
	defaultResult := &cypher.Result{Columns: []string{"name", "value", "isDynamic", "defaultValue", "description"}}
	for _, row := range result.Rows {
		projected := make([]any, len(defaultColumns))
		for index, column := range defaultResult.Columns {
			projected[index] = row[defaultColumns[column]]
		}
		defaultResult.Rows = append(defaultResult.Rows, projected)
		defaultResult.RawRows = append(defaultResult.RawRows, projected)
	}
	return defaultResult, true, nil
}

func showSettingNames(value any) ([]string, error) {
	switch value := value.(type) {
	case string:
		return []string{value}, nil
	case []string:
		return append(make([]string, 0, len(value)), value...), nil
	case []any:
		names := make([]string, 0, len(value))
		for _, item := range value {
			name, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("SHOW SETTINGS selector list must contain only strings")
			}
			names = append(names, name)
		}
		return names, nil
	default:
		return nil, fmt.Errorf("SHOW SETTINGS selector must resolve to a string or list of strings")
	}
}

func splitShowSettingsSelectors(text string) []string {
	var selectors []string
	start, depth := 0, 0
	var quote byte
	for index := 0; index < len(text); index++ {
		char := text[index]
		if quote != 0 {
			if char == quote {
				if index+1 < len(text) && text[index+1] == quote {
					index++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch char {
		case '\'', '"', '`':
			quote = char
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				selectors = append(selectors, strings.TrimSpace(text[start:index]))
				start = index + 1
			}
		}
	}
	selectors = append(selectors, strings.TrimSpace(text[start:]))
	return selectors
}

func showSettingsYieldOffset(query string, start int) int {
	depth := 0
	var quote byte
	for index := start; index < len(query); index++ {
		char := query[index]
		if quote != 0 {
			if char == quote {
				if index+1 < len(query) && query[index+1] == quote {
					index++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch char {
		case '\'', '"', '`':
			quote = char
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth == 0 && index+5 <= len(query) && strings.EqualFold(query[index:index+5], "YIELD") &&
			(index == 0 || query[index-1] == ' ' || query[index-1] == '\t' || query[index-1] == '\n') &&
			(index+5 == len(query) || query[index+5] == ' ' || query[index+5] == '\t' || query[index+5] == '\n') {
			return index
		}
	}
	return -1
}

func (s *Server) executeRoutingTableProcedure(requester *connState, query, language string, call cypher.CallClause, params cypher.Params) (*cypher.Result, bool, error) {
	legacy := strings.EqualFold(call.Proc, "dbms.cluster.routing.getRoutingTable")
	if legacy && language == "25" {
		return nil, true, fmt.Errorf("procedure dbms.cluster.routing.getRoutingTable is not available in Cypher 25; use dbms.routing.getRoutingTable")
	}
	if len(call.Args) < 1 || len(call.Args) > 2 {
		return nil, true, fmt.Errorf("%s requires a routing context and optional database name", call.Proc)
	}
	values, err := evaluateTopologyProcedureArgs(call.Args, params)
	if err != nil {
		return nil, true, err
	}
	context, ok := values[0].(map[string]any)
	if !ok {
		return nil, true, fmt.Errorf("%s context argument must be a MAP", call.Proc)
	}
	clientAddress, _ := context["address"].(string)
	databaseName := ""
	if len(values) == 2 {
		databaseName, ok = values[1].(string)
		if !ok || strings.TrimSpace(databaseName) == "" {
			return nil, true, fmt.Errorf("%s database argument must be a non-empty STRING", call.Proc)
		}
	}
	if databaseName == "" && requester != nil {
		databaseName = requester.database
	}
	if databaseName == "" && s.manager != nil {
		databaseName = s.manager.DefaultName()
	}
	if databaseName == "" {
		databaseName = "gql"
	}
	var ttl int64 = 300
	var servers []map[string]any
	if s.manager != nil {
		ttl, servers, err = s.manager.RoutingTable(databaseName, clientAddress)
		if err != nil {
			return nil, true, err
		}
	} else {
		if s.db == nil {
			return nil, true, fmt.Errorf("routing requires a database server")
		}
		if clientAddress == "" {
			return nil, true, fmt.Errorf("routing context must contain the connected server address")
		}
		addresses := []any{clientAddress}
		if s.db.ReadOnly() {
			servers = []map[string]any{{"role": "ROUTE", "addresses": addresses}, {"role": "READ", "addresses": addresses}, {"role": "WRITE", "addresses": []any{}}}
		} else {
			servers = []map[string]any{{"role": "ROUTE", "addresses": addresses}, {"role": "READ", "addresses": addresses}, {"role": "WRITE", "addresses": addresses}}
		}
	}
	serverValues := make([]any, len(servers))
	for index, server := range servers {
		serverValues[index] = server
	}
	result := &cypher.Result{Columns: []string{"ttl", "servers"}, Rows: [][]any{{ttl, serverValues}}, RawRows: [][]any{{ttl, serverValues}}}
	return topologyProcedureResult(query, call, result, nil)
}

func (s *Server) executeTopologyProcedure(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	parsed, err := cypher.Parse(query)
	if err != nil || parsed == nil || len(parsed.Clauses) < 1 || len(parsed.Clauses) > 2 {
		return nil, false, nil
	}
	call, ok := parsed.Clauses[0].(cypher.CallClause)
	if !ok {
		return nil, false, nil
	}
	if len(parsed.Clauses) == 2 {
		if _, ok := parsed.Clauses[1].(cypher.ReturnClause); !ok {
			return nil, false, nil
		}
	}
	if strings.EqualFold(call.Proc, "dbms.routing.getRoutingTable") || strings.EqualFold(call.Proc, "dbms.cluster.routing.getRoutingTable") {
		return s.executeRoutingTableProcedure(requester, query, parsed.CypherVersion, call, params)
	}
	switch strings.ToLower(call.Proc) {
	case "dbms.setdefaultdatabase":
		if requester != nil && !strings.EqualFold(requester.database, "system") {
			return nil, true, fmt.Errorf("dbms.setDefaultDatabase must be called against the system database")
		}
		if s.manager == nil {
			return nil, true, fmt.Errorf("dbms.setDefaultDatabase requires a database catalog server")
		}
		if len(call.Args) != 1 {
			return nil, true, fmt.Errorf("dbms.setDefaultDatabase requires one database name")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		name, ok := values[0].(string)
		if !ok || strings.TrimSpace(name) == "" {
			return nil, true, fmt.Errorf("dbms.setDefaultDatabase databaseName must be a non-empty STRING")
		}
		message, err := s.manager.SetDefaultDatabase(name)
		result := &cypher.Result{Columns: []string{"result"}, Rows: [][]any{{message}}, RawRows: [][]any{{message}}}
		return topologyProcedureResult(query, call, result, err)
	case "dbms.setdefaultallocationnumbers":
		if requester != nil && !strings.EqualFold(requester.database, "system") {
			return nil, true, fmt.Errorf("dbms.setDefaultAllocationNumbers must be called against the system database")
		}
		if s.manager == nil {
			return nil, true, fmt.Errorf("dbms.setDefaultAllocationNumbers requires a database catalog server")
		}
		if len(call.Args) < 2 || len(call.Args) > 3 {
			return nil, true, fmt.Errorf("dbms.setDefaultAllocationNumbers requires primary and secondary counts, with an optional property-shard count")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		primaries, primaryOK := values[0].(int64)
		secondaries, secondaryOK := values[1].(int64)
		if !primaryOK || !secondaryOK || primaries < 1 || secondaries < 0 || primaries > int64(^uint(0)>>1) || secondaries > int64(^uint(0)>>1) {
			return nil, true, fmt.Errorf("dbms.setDefaultAllocationNumbers requires positive primary and non-negative secondary INTEGER counts")
		}
		var propertyShardReplicas *int
		if len(values) == 3 && values[2] != nil {
			count, ok := values[2].(int64)
			if !ok || count < 1 || count > int64(^uint(0)>>1) {
				return nil, true, fmt.Errorf("dbms.setDefaultAllocationNumbers propertyShardReplicas must be null or a positive INTEGER")
			}
			converted := int(count)
			propertyShardReplicas = &converted
		}
		err = s.manager.SetDefaultAllocationNumbers(int(primaries), int(secondaries), propertyShardReplicas)
		return &cypher.Result{}, true, err
	case "dbms.showtopologygraphconfig":
		if requester != nil && !strings.EqualFold(requester.database, "system") {
			return nil, true, fmt.Errorf("dbms.showTopologyGraphConfig must be called against the system database")
		}
		if s.manager == nil {
			return nil, true, fmt.Errorf("dbms.showTopologyGraphConfig requires a database catalog server")
		}
		if len(call.Args) != 0 {
			return nil, true, fmt.Errorf("dbms.showTopologyGraphConfig takes no arguments")
		}
		allocator, primaries, secondaries, defaultDatabase, autoEnable, propertyShards := s.manager.TopologyGraphConfig()
		result := &cypher.Result{
			Columns: []string{"allocator", "defaultPrimariesCount", "defaultSecondariesCount", "defaultDatabase", "autoEnableFreeServers", "propertyShardReplicas"},
			Rows:    [][]any{{allocator, int64(primaries), int64(secondaries), defaultDatabase, autoEnable, int64(propertyShards)}},
			RawRows: [][]any{{allocator, int64(primaries), int64(secondaries), defaultDatabase, autoEnable, int64(propertyShards)}},
		}
		return topologyProcedureResult(query, call, result, nil)
	case "dbms.cluster.deallocatenumberofdatabases":
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) < 2 || len(call.Args) > 3 {
			return nil, true, fmt.Errorf("dbms.cluster.deallocateNumberOfDatabases requires server, number, and optional dryrun arguments")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		serverName, serverOK := values[0].(string)
		numberValue, numberOK := values[1].(int64)
		if !serverOK || strings.TrimSpace(serverName) == "" || !numberOK || numberValue < 1 || numberValue > int64(^uint(0)>>1) {
			return nil, true, fmt.Errorf("dbms.cluster.deallocateNumberOfDatabases requires a non-empty server and positive INTEGER number")
		}
		dryRun := false
		if len(values) == 3 {
			var dryRunOK bool
			dryRun, dryRunOK = values[2].(bool)
			if !dryRunOK {
				return nil, true, fmt.Errorf("dbms.cluster.deallocateNumberOfDatabases dryrun argument must be a boolean")
			}
		}
		result, err := s.manager.DeallocateNumberOfDatabases(serverName, int(numberValue), dryRun)
		return topologyProcedureResult(query, call, result, err)
	case "dbms.cluster.reallocatedatabase":
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) < 1 || len(call.Args) > 2 {
			return nil, true, fmt.Errorf("dbms.cluster.reallocateDatabase requires database and optional dryrun arguments")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		databaseName, ok := values[0].(string)
		if !ok || strings.TrimSpace(databaseName) == "" {
			return nil, true, fmt.Errorf("dbms.cluster.reallocateDatabase database argument must be a non-empty string")
		}
		dryRun := false
		if len(values) == 2 {
			var dryRunOK bool
			dryRun, dryRunOK = values[1].(bool)
			if !dryRunOK {
				return nil, true, fmt.Errorf("dbms.cluster.reallocateDatabase dryrun argument must be a boolean")
			}
		}
		result, err := s.manager.ReallocateDatabase(databaseName, dryRun)
		return topologyProcedureResult(query, call, result, err)
	case "dbms.cluster.reallocatenumberofdatabases":
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) < 1 || len(call.Args) > 2 {
			return nil, true, fmt.Errorf("dbms.cluster.reallocateNumberOfDatabases requires number and optional dryrun arguments")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		numberValue, ok := values[0].(int64)
		if !ok || numberValue < 1 || numberValue > int64(^uint(0)>>1) {
			return nil, true, fmt.Errorf("dbms.cluster.reallocateNumberOfDatabases number argument must be a positive INTEGER")
		}
		dryRun := false
		if len(values) == 2 {
			var dryRunOK bool
			dryRun, dryRunOK = values[1].(bool)
			if !dryRunOK {
				return nil, true, fmt.Errorf("dbms.cluster.reallocateNumberOfDatabases dryrun argument must be a boolean")
			}
		}
		result, err := s.manager.ReallocateNumberOfDatabases(int(numberValue), dryRun)
		return topologyProcedureResult(query, call, result, err)
	case "dbms.cluster.setautomaticallyenablefreeservers":
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) != 1 {
			return nil, true, fmt.Errorf("dbms.cluster.setAutomaticallyEnableFreeServers requires one boolean argument")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		enabled, ok := values[0].(bool)
		if !ok {
			return nil, true, fmt.Errorf("dbms.cluster.setAutomaticallyEnableFreeServers autoEnable argument must be a boolean")
		}
		if err := s.manager.SetAutomaticallyEnableFreeServers(enabled); err != nil {
			return nil, true, err
		}
		return &cypher.Result{}, true, nil
	case "dbms.cluster.uncordonserver":
		if parsed.CypherVersion == "25" {
			return nil, true, fmt.Errorf("procedure dbms.cluster.uncordonServer is not available in Cypher 25; use ENABLE SERVER")
		}
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) != 1 {
			return nil, true, fmt.Errorf("dbms.cluster.uncordonServer requires one server name or ID")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		selector, ok := values[0].(string)
		if !ok || strings.TrimSpace(selector) == "" {
			return nil, true, fmt.Errorf("dbms.cluster.uncordonServer server argument must be a non-empty string")
		}
		if err := s.manager.UncordonServer(selector); err != nil {
			return nil, true, err
		}
		return &cypher.Result{}, true, nil
	case "dbms.cluster.cordonserver":
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) != 1 {
			return nil, true, fmt.Errorf("dbms.cluster.cordonServer requires one server name or ID")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		selector, ok := values[0].(string)
		if !ok || selector == "" {
			return nil, true, fmt.Errorf("dbms.cluster.cordonServer server argument must be a non-empty string")
		}
		if err := s.manager.CordonServer(selector); err != nil {
			return nil, true, err
		}
		return &cypher.Result{}, true, nil
	case "dbms.cluster.deallocatedatabasefromserver":
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) < 2 || len(call.Args) > 3 {
			return nil, true, fmt.Errorf("dbms.cluster.deallocateDatabaseFromServer requires server, database, and optional dryrun arguments")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		serverName, serverOK := values[0].(string)
		databaseName, databaseOK := values[1].(string)
		dryRun := false
		if len(values) == 3 {
			var dryRunOK bool
			dryRun, dryRunOK = values[2].(bool)
			if !dryRunOK {
				return nil, true, fmt.Errorf("dbms.cluster.deallocateDatabaseFromServer dryrun argument must be a boolean")
			}
		}
		if !serverOK || serverName == "" || !databaseOK || databaseName == "" {
			return nil, true, fmt.Errorf("dbms.cluster.deallocateDatabaseFromServer server and database arguments must be non-empty strings")
		}
		result, err := s.manager.DeallocateDatabaseFromServer(serverName, databaseName, dryRun)
		return topologyProcedureResult(query, call, result, err)
	case "dbms.cluster.deallocatedatabasefromservers":
		if s.manager == nil {
			return nil, true, fmt.Errorf("server topology requires a catalog server")
		}
		if len(call.Args) < 2 || len(call.Args) > 3 {
			return nil, true, fmt.Errorf("dbms.cluster.deallocateDatabaseFromServers requires servers, database, and optional dryrun arguments")
		}
		values, err := evaluateTopologyProcedureArgs(call.Args, params)
		if err != nil {
			return nil, true, err
		}
		servers, ok := topologyServerSelectors(values[0])
		if !ok || len(servers) == 0 {
			return nil, true, fmt.Errorf("dbms.cluster.deallocateDatabaseFromServers servers argument must be a non-empty list of strings")
		}
		databaseName, ok := values[1].(string)
		if !ok || databaseName == "" {
			return nil, true, fmt.Errorf("dbms.cluster.deallocateDatabaseFromServers database argument must be a non-empty string")
		}
		dryRun := false
		if len(values) == 3 {
			var dryRunOK bool
			dryRun, dryRunOK = values[2].(bool)
			if !dryRunOK {
				return nil, true, fmt.Errorf("dbms.cluster.deallocateDatabaseFromServers dryrun argument must be a boolean")
			}
		}
		result, err := s.manager.DeallocateDatabaseFromServers(servers, databaseName, dryRun)
		return topologyProcedureResult(query, call, result, err)
	default:
		return nil, false, nil
	}
}

func topologyServerSelectors(value any) ([]string, bool) {
	switch servers := value.(type) {
	case []string:
		result := append([]string(nil), servers...)
		for _, server := range result {
			if strings.TrimSpace(server) == "" {
				return nil, false
			}
		}
		return result, true
	case []any:
		result := make([]string, len(servers))
		for index, server := range servers {
			name, ok := server.(string)
			if !ok || strings.TrimSpace(name) == "" {
				return nil, false
			}
			result[index] = name
		}
		return result, true
	default:
		return nil, false
	}
}

func topologyProcedureResult(query string, call cypher.CallClause, result *cypher.Result, err error) (*cypher.Result, bool, error) {
	if err != nil {
		return nil, true, err
	}
	if len(call.Yields) == 0 && !call.YieldStar {
		return result, true, nil
	}
	yieldAt := strings.Index(strings.ToUpper(query), " YIELD ")
	if yieldAt < 0 {
		return nil, true, fmt.Errorf("topology procedure YIELD clause could not be resolved")
	}
	prefix := query[:yieldAt+len(" YIELD ")]
	projected, handled, err := db.ShowAdminPipeline(query, prefix, result)
	if err != nil || !handled {
		if err == nil {
			err = fmt.Errorf("topology procedure result pipeline was not handled")
		}
		return nil, true, err
	}
	return projected, true, nil
}

func evaluateTopologyProcedureArgs(expressions []cypher.Expr, params cypher.Params) ([]any, error) {
	items := make([]cypher.ReturnItem, len(expressions))
	for index, expression := range expressions {
		items[index] = cypher.ReturnItem{Expr: expression}
	}
	query := &cypher.Query{Clauses: []cypher.Clause{
		cypher.ReturnClause{Projection: cypher.Projection{Items: items}},
	}}
	result, err := cypher.ExecParams(graph.New(), query, params)
	if err != nil {
		return nil, err
	}
	if len(result.Rows) != 1 || len(result.Rows[0]) != len(expressions) {
		return nil, fmt.Errorf("topology procedure arguments did not resolve to one row")
	}
	return result.Rows[0], nil
}

func isImmutablePrivilegeCommand(query string) bool {
	upper := strings.ToUpper(strings.TrimSpace(query))
	return strings.HasPrefix(upper, "GRANT IMMUTABLE ") || strings.HasPrefix(upper, "DENY IMMUTABLE ") || strings.HasPrefix(upper, "REVOKE IMMUTABLE ") || strings.HasPrefix(upper, "REVOKE GRANT IMMUTABLE ") || strings.HasPrefix(upper, "REVOKE DENY IMMUTABLE ")
}

func (s *Server) showFunctionsExecutable(requester *connState, query string, match []string) (*cypher.Result, bool, error) {
	targetName := ""
	if len(match) > 2 {
		targetName = strings.TrimSpace(match[2])
	}
	var targetRoles []string
	targetPrincipal := ""
	if targetName == "" || strings.EqualFold(targetName, "CURRENT USER") {
		if requester != nil {
			targetPrincipal = requester.principal
			targetRoles = append([]string(nil), requester.roles...)
			if user, exists := s.lookupUser(requester.principal); exists {
				targetRoles = user.Roles
			}
		}
	} else {
		targetPrincipal = targetName
		user, exists := s.lookupUser(targetName)
		if !exists {
			return nil, true, fmt.Errorf("user %q does not exist", targetName)
		}
		targetRoles = user.Roles
	}
	database := s.db
	if requester != nil {
		selected, err := s.selectedDB(requester)
		if err != nil {
			return nil, true, err
		}
		database = selected
	} else if database == nil && s.manager != nil {
		selected, err := s.manager.Get("gql")
		if err != nil {
			return nil, true, err
		}
		database = selected
	}
	if database == nil {
		return nil, true, fmt.Errorf("function catalog database is unavailable")
	}
	catalog, err := database.Query("SHOW FUNCTIONS YIELD *")
	if err != nil {
		return nil, true, err
	}
	filtered := filterExecutableFunctions(catalog, targetRoles, match[1])
	filtered = s.filterExecutableUserFunctions(filtered, targetRoles, targetPrincipal)
	showRoles := false
	if requester != nil {
		granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW ROLE"})
		showRoles = granted && !denied
	}
	if !showRoles {
		redactFunctionExecutionRoles(filtered)
	}
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
	upper := strings.ToUpper(trimmed)
	if yieldAt := strings.Index(upper, " YIELD "); yieldAt >= 0 {
		prefix := trimmed[:yieldAt+len(" YIELD ")]
		result, handled, err := s.showPipelineWithSelectedDatabase(requester, query, prefix, filtered, nil)
		return result, handled, err
	}
	return defaultFunctionView(filtered), true, nil
}

func (s *Server) filterExecutableUserFunctions(catalog *cypher.Result, roles []string, principal string) *cypher.Result {
	if catalog == nil {
		return &cypher.Result{}
	}
	columns := make(map[string]int, len(catalog.Columns))
	for i, column := range catalog.Columns {
		columns[column] = i
	}
	nameIndex, hasName := columns["name"]
	builtInIndex, hasBuiltIn := columns["isBuiltIn"]
	filtered := &cypher.Result{Columns: append([]string(nil), catalog.Columns...)}
	for index, row := range catalog.Rows {
		if !hasName || nameIndex >= len(row) || hasBuiltIn && builtInIndex < len(row) && row[builtInIndex] == true {
			appendFunctionCatalogRow(filtered, catalog, index, row)
			continue
		}
		name, ok := row[nameIndex].(string)
		if !ok {
			continue
		}
		admin := false
		for _, role := range roles {
			admin = admin || strings.EqualFold(role, "admin")
		}
		granted, denied := s.rolePrivilegeFlagsForUser(roles, principal, "", privilegeRequirement{
			Scope: "DBMS", Action: "EXECUTE USER DEFINED FUNCTION " + strings.ToLower(name),
		})
		if admin || granted && !denied {
			appendFunctionCatalogRow(filtered, catalog, index, row)
		}
	}
	return filtered
}

func appendFunctionCatalogRow(target, source *cypher.Result, index int, row []any) {
	target.Rows = append(target.Rows, row)
	if index < len(source.RawRows) {
		target.RawRows = append(target.RawRows, source.RawRows[index])
	} else {
		target.RawRows = append(target.RawRows, row)
	}
}

func redactFunctionExecutionRoles(catalog *cypher.Result) {
	if catalog == nil {
		return
	}
	indices := map[int]bool{}
	for i, column := range catalog.Columns {
		if strings.EqualFold(column, "rolesExecution") || strings.EqualFold(column, "rolesBoostedExecution") {
			indices[i] = true
		}
	}
	redact := func(rows [][]any) [][]any {
		out := make([][]any, len(rows))
		for rowIndex, row := range rows {
			out[rowIndex] = append([]any(nil), row...)
			for index := range indices {
				if index < len(out[rowIndex]) {
					out[rowIndex][index] = nil
				}
			}
		}
		return out
	}
	catalog.Rows = redact(catalog.Rows)
	catalog.RawRows = redact(catalog.RawRows)
}

func filterExecutableFunctions(catalog *cypher.Result, roles []string, kind string) *cypher.Result {
	if catalog == nil {
		return &cypher.Result{}
	}
	columns := make(map[string]int, len(catalog.Columns))
	for i, name := range catalog.Columns {
		columns[name] = i
	}
	result := &cypher.Result{Columns: append([]string(nil), catalog.Columns...)}
	for i, row := range catalog.Rows {
		if isBuiltInIndex, ok := columns["isBuiltIn"]; ok && isBuiltInIndex < len(row) {
			isBuiltIn, _ := row[isBuiltInIndex].(bool)
			switch strings.ToUpper(strings.TrimSpace(kind)) {
			case "BUILT IN":
				if !isBuiltIn {
					continue
				}
			case "USER DEFINED":
				if isBuiltIn {
					continue
				}
			}
		}
		if roleIndex, ok := columns["rolesExecution"]; ok && roleIndex < len(row) && !functionRolesAllow(row[roleIndex], roles) {
			continue
		}
		result.Rows = append(result.Rows, row)
		if i < len(catalog.RawRows) {
			result.RawRows = append(result.RawRows, catalog.RawRows[i])
		} else {
			result.RawRows = append(result.RawRows, row)
		}
	}
	return result
}

func functionRolesAllow(value any, userRoles []string) bool {
	if value == nil {
		return true // a null execution-role list denotes an unrestricted built-in
	}
	var allowed []string
	switch roles := value.(type) {
	case []string:
		if roles == nil {
			return true
		}
		allowed = roles
	case []any:
		if roles == nil {
			return true
		}
		for _, role := range roles {
			if name, ok := role.(string); ok {
				allowed = append(allowed, name)
			}
		}
	default:
		return false
	}
	for _, assigned := range userRoles {
		for _, required := range allowed {
			if strings.EqualFold(assigned, required) {
				return true
			}
		}
	}
	return false
}

func defaultFunctionView(catalog *cypher.Result) *cypher.Result {
	indices := make([]int, 0, 3)
	for _, wanted := range []string{"name", "category", "description"} {
		for i, column := range catalog.Columns {
			if strings.EqualFold(column, wanted) {
				indices = append(indices, i)
				break
			}
		}
	}
	result := &cypher.Result{Columns: []string{"name", "category", "description"}}
	for _, row := range catalog.Rows {
		out := make([]any, len(indices))
		for i, index := range indices {
			if index < len(row) {
				out[i] = row[index]
			}
		}
		result.Rows = append(result.Rows, out)
		result.RawRows = append(result.RawRows, out)
	}
	return result
}

func (s *Server) showProceduresExecutable(requester *connState, query string, match []string) (*cypher.Result, bool, error) {
	targetName := ""
	if len(match) > 2 {
		targetName = strings.TrimSpace(match[2])
	}
	var targetRoles []string
	if targetName == "" || strings.EqualFold(targetName, "CURRENT USER") {
		if requester != nil {
			targetRoles = append([]string(nil), requester.roles...)
			if user, exists := s.lookupUser(requester.principal); exists {
				targetRoles = user.Roles
			}
		}
	} else {
		user, exists := s.lookupUser(targetName)
		if !exists {
			return nil, true, fmt.Errorf("user %q does not exist", targetName)
		}
		targetRoles = user.Roles
	}
	database := s.db
	if requester != nil {
		selected, err := s.selectedDB(requester)
		if err != nil {
			return nil, true, err
		}
		database = selected
	} else if database == nil && s.manager != nil {
		selected, err := s.manager.Get("gql")
		if err != nil {
			return nil, true, err
		}
		database = selected
	}
	if database == nil {
		return nil, true, fmt.Errorf("procedure catalog database is unavailable")
	}
	catalog, err := database.Query("SHOW PROCEDURES YIELD *")
	if err != nil {
		return nil, true, err
	}
	showRoles := false
	if requester != nil {
		granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW ROLE"})
		showRoles = granted && !denied
	}
	filtered := filterExecutableProcedures(catalog, targetRoles, match[1], showRoles)
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(query), ";"))
	upper := strings.ToUpper(trimmed)
	if yieldAt := strings.Index(upper, " YIELD "); yieldAt >= 0 {
		prefix := trimmed[:yieldAt+len(" YIELD ")]
		result, handled, err := s.showPipelineWithSelectedDatabase(requester, query, prefix, filtered, nil)
		return result, handled, err
	}
	return filtered, true, nil
}

func filterExecutableProcedures(catalog *cypher.Result, roles []string, kind string, showRoles bool) *cypher.Result {
	if catalog == nil {
		return &cypher.Result{}
	}
	columns := make(map[string]int, len(catalog.Columns))
	for i, name := range catalog.Columns {
		columns[name] = i
	}
	nameIndex, hasName := columns["name"]
	executionIndex, hasExecution := columns["rolesExecution"]
	boostedIndex, hasBoosted := columns["rolesBoostedExecution"]
	result := &cypher.Result{Columns: append([]string(nil), catalog.Columns...)}
	for i, row := range catalog.Rows {
		name := ""
		if hasName && nameIndex < len(row) {
			name, _ = row[nameIndex].(string)
		}
		builtIn := cypher.ProcedureIsBuiltIn(name)
		switch strings.ToUpper(strings.TrimSpace(kind)) {
		case "BUILT IN":
			if !builtIn {
				continue
			}
		case "USER DEFINED":
			if builtIn {
				continue
			}
		}
		execution, boosted, _ := cypher.ProcedureExecutionRoles(name)
		if !functionRolesAllow(execution, roles) {
			continue
		}
		out := append([]any(nil), row...)
		if hasExecution && executionIndex < len(out) {
			if showRoles {
				out[executionIndex] = execution
			} else {
				out[executionIndex] = nil
			}
		}
		if hasBoosted && boostedIndex < len(out) {
			if showRoles {
				out[boostedIndex] = boosted
			} else {
				out[boostedIndex] = nil
			}
		}
		result.Rows = append(result.Rows, out)
		if i < len(catalog.RawRows) {
			result.RawRows = append(result.RawRows, out)
		} else {
			result.RawRows = append(result.RawRows, out)
		}
	}
	return result
}

func unquoteAdminString(value string) string {
	return strings.ReplaceAll(value, "''", "'")
}

func parseServerOptions(body string) (map[string]any, error) {
	options, err := parseAdminOptionsMap(body, "server")
	if err != nil {
		return nil, err
	}
	for key, value := range options {
		if !strings.EqualFold(key, "driver") {
			continue
		}
		driver, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("server driver option must be a map")
		}
		normalized := make(map[string]any, len(driver))
		for driverKey, setting := range driver {
			driverKey = strings.ToLower(driverKey)
			if _, isDurationSetting := map[string]bool{
				"connection_timeout": true, "connection_pool_idle_test": true,
				"connection_max_lifetime": true, "connection_pool_acquisition_timeout": true,
			}[driverKey]; isDurationSetting {
				switch setting.(type) {
				case cypher.DurationValue, string:
					nanos, durationErr := aliasDurationNanos(setting)
					if durationErr != nil {
						return nil, fmt.Errorf("server driver setting %q: %w", driverKey, durationErr)
					}
					setting = nanos
				}
			}
			normalized[driverKey] = setting
		}
		options[key] = normalized
	}
	return options, nil
}

func parseDatabaseOptions(body string) (map[string]any, error) {
	return parseAdminOptionsMap(body, "database")
}

func extractDatabaseSeedURI(options map[string]any) (string, error) {
	seedKey := ""
	for key := range options {
		if strings.EqualFold(key, "seedURI") {
			if seedKey != "" {
				return "", fmt.Errorf("database OPTIONS contains duplicate seedURI keys")
			}
			seedKey = key
		}
	}
	if seedKey == "" {
		return "", nil
	}
	value, ok := options[seedKey].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("database option seedURI must be a non-empty string")
	}
	delete(options, seedKey)
	parsed, err := url.Parse(value)
	if err != nil {
		return "", fmt.Errorf("invalid database seedURI: %w", err)
	}
	if parsed.Scheme == "" {
		return value, nil
	}
	if !strings.EqualFold(parsed.Scheme, "file") || (parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost")) || parsed.Path == "" {
		return "", fmt.Errorf("this runtime supports local file seedURI values only")
	}
	return parsed.Path, nil
}

func parseAdminOptionsMap(body, kind string) (map[string]any, error) {
	if strings.TrimSpace(body) == "" {
		return map[string]any{}, nil
	}
	query, err := cypher.Parse("RETURN {" + body + "} AS options")
	if err != nil {
		return nil, fmt.Errorf("invalid %s OPTIONS map: %w", kind, err)
	}
	result, err := cypher.Exec(graph.New(), query)
	if err != nil {
		return nil, fmt.Errorf("invalid %s OPTIONS map: %w", kind, err)
	}
	if result.RowCount() != 1 || len(result.Rows[0]) != 1 {
		return nil, fmt.Errorf("%s OPTIONS must be a map literal", kind)
	}
	options, ok := result.Rows[0][0].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s OPTIONS must be a map literal", kind)
	}
	return options, nil
}

func normalizePrivilegeAction(action string) string {
	action = strings.ToUpper(strings.TrimSpace(action))
	action = strings.Join(strings.Fields(action), " ")
	if match := regexp.MustCompile(`^(EXECUTE(?: BOOSTED)? )(?:((?:USER(?: DEFINED)? )?FUNCTIONS?)|(PROCEDURES?))\s+(.+)$`).FindStringSubmatch(action); match != nil {
		verb := strings.TrimSuffix(match[1], " ")
		if match[2] != "" {
			// Neo4j accepts EXECUTE FUNCTION as shorthand for
			// EXECUTE USER DEFINED FUNCTION in DBMS privilege commands.
			return verb + " USER DEFINED FUNCTION " + strings.TrimSpace(match[4])
		}
		return verb + " PROCEDURE " + strings.TrimSpace(match[4])
	}
	switch action {
	case "SHOW SERVER":
		action = "SHOW SERVERS"
	case "SHOW TRANSACTIONS":
		action = "SHOW TRANSACTION"
	case "TERMINATE TRANSACTIONS":
		action = "TERMINATE TRANSACTION"
	case "CREATE NEW NODE LABEL", "CREATE NEW NODE LABELS", "CREATE NEW LABELS":
		action = "CREATE NEW LABEL"
	case "CREATE NEW RELATIONSHIP TYPE", "CREATE NEW RELATIONSHIP TYPES", "CREATE NEW TYPES":
		action = "CREATE NEW TYPE"
	case "CREATE NEW PROPERTY NAME", "CREATE NEW PROPERTY NAMES", "CREATE NEW NAMES":
		action = "CREATE NEW NAME"
	case "SHOW USER CREDENTIAL":
		action = "SHOW USER CREDENTIALS"
	case "REALLOCATE DATABASES":
		action = "REALLOCATE DATABASE"
	case "DEALLOCATE DATABASES":
		action = "DEALLOCATE DATABASE"
	case "EXECUTE ADMINISTRATOR PROCEDURES", "EXECUTE ADMIN PROCEDURE":
		action = "EXECUTE ADMIN PROCEDURES"
	case "SET PASSWORD", "SET PASSWORDS":
		action = "SET PASSWORDS"
	case "SET HOME DATABASE":
		action = "SET USER HOME DATABASE"
	case "CREATE INDEXES":
		action = "CREATE INDEX"
	case "DROP INDEXES":
		action = "DROP INDEX"
	case "SHOW INDEXES":
		action = "SHOW INDEX"
	case "CREATE CONSTRAINTS":
		action = "CREATE CONSTRAINT"
	case "DROP CONSTRAINTS":
		action = "DROP CONSTRAINT"
	case "SHOW CONSTRAINTS":
		action = "SHOW CONSTRAINT"
	case "SHOW SETTINGS":
		action = "SHOW SETTING"
	}
	if action == "READ SECRETS" || action == "SHOW SECRETS" || action == "SECRETS MANAGEMENT" {
		return action
	}
	switch action {
	case "ALL", "ALL GRAPH PRIVILEGES":
		return "ALL GRAPH PRIVILEGES"
	case "ALL DATABASE PRIVILEGES":
		return "ALL DATABASE PRIVILEGES"
	case "ALL DBMS PRIVILEGES":
		return "ALL DBMS PRIVILEGES"
	case "LOAD":
		return "LOAD"
	case "READ SECRETS", "SHOW SECRETS", "SECRETS MANAGEMENT":
		return action
	case "READ", "TRAVERSE", "MATCH", "CREATE", "DELETE", "WRITE", "MERGE", "SET LABEL", "REMOVE LABEL", "SET PROPERTY", "REMOVE PROPERTY":
		return action
	case "ACCESS", "START", "STOP", "CREATE DATABASE", "CREATE COMPOSITE DATABASE", "DROP COMPOSITE DATABASE", "DROP DATABASE", "ALTER DATABASE", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "ALTER COMPOSITE DATABASE", "COMPOSITE DATABASE MANAGEMENT", "CREATE ALIAS", "ALTER ALIAS", "DROP ALIAS", "SHOW DATABASE", "SHOW ALIAS", "CREATE INDEX", "DROP INDEX", "SHOW INDEX", "CREATE CONSTRAINT", "DROP CONSTRAINT", "SHOW CONSTRAINT", "NAME MANAGEMENT", "CREATE NEW LABEL", "CREATE NEW TYPE", "CREATE NEW NAME", "CREATE NEW PROPERTY NAME", "INDEX MANAGEMENT", "CONSTRAINT MANAGEMENT", "DATABASE MANAGEMENT", "TRANSACTION MANAGEMENT", "SHOW TRANSACTION", "TERMINATE TRANSACTION", "CREATE ROLE", "DROP ROLE", "RENAME ROLE", "ASSIGN ROLE", "REMOVE ROLE", "SHOW ROLE", "ROLE MANAGEMENT", "CREATE USER", "ALTER USER", "DROP USER", "RENAME USER", "SHOW USER", "SHOW USER CREDENTIALS", "SET PASSWORDS", "SET AUTH", "SET USER STATUS", "SET USER HOME DATABASE", "SET USER METADATA", "SHOW USER METADATA", "USER METADATA MANAGEMENT", "IMPERSONATE", "USER MANAGEMENT", "ASSIGN PRIVILEGE", "REMOVE PRIVILEGE", "SHOW PRIVILEGE", "PRIVILEGE MANAGEMENT", "CREATE AUTH RULE", "ALTER AUTH RULE", "DROP AUTH RULE", "RENAME AUTH RULE", "SHOW AUTH RULE", "AUTH RULE MANAGEMENT", "CREATE SERVER", "ENABLE SERVER", "ALTER SERVER", "DROP SERVER", "RENAME SERVER", "REALLOCATE DATABASE", "DEALLOCATE DATABASE", "SHOW SERVERS", "SERVER MANAGEMENT", "ALIAS MANAGEMENT", "SHOW SETTING", "WRITE SECRETS", "EXECUTE ADMIN PROCEDURE", "EXECUTE ADMIN PROCEDURES":
		return action
	default:
		return ""
	}
}

func (s *Server) changePrivilege(operation, actionSpec, scope, graphName, entityKind, elementsSpec, roleSpec string) (*cypher.Result, bool, error) {
	return s.changePrivilegeWithPredicate(operation, actionSpec, scope, graphName, entityKind, elementsSpec, roleSpec, "", "")
}

func (s *Server) changePrivilegeWithPredicate(operation, actionSpec, scope, graphName, entityKind, elementsSpec, roleSpec, predicateVariable, predicate string) (*cypher.Result, bool, error) {
	return s.changePrivilegeWithPattern(operation, actionSpec, scope, graphName, entityKind, elementsSpec, roleSpec, predicateVariable, predicate, "", false)
}

type privilegeEndpoints struct {
	StartVariable string
	StartLabels   []string
	EndVariable   string
	EndLabels     []string
	Direction     string
}

type privilegePathSelector struct {
	pattern   string
	predicate string
	bindings  []PrivilegePathBinding
	query     *cypher.Query
}

func parsePrivilegePathSelector(raw string) (privilegePathSelector, error) {
	pattern, predicate := splitPrivilegePathPredicate(strings.TrimSpace(raw))
	if pattern == "" {
		return privilegePathSelector{}, fmt.Errorf("graph privilege path selector is empty")
	}
	parsed, err := cypher.Parse("MATCH " + pattern)
	if err != nil {
		return privilegePathSelector{}, fmt.Errorf("invalid graph privilege path selector: %w", err)
	}
	if parsed.Union != nil || len(parsed.Clauses) != 1 {
		return privilegePathSelector{}, fmt.Errorf("graph privilege selector must contain one path pattern")
	}
	match, ok := parsed.Clauses[0].(cypher.MatchClause)
	if !ok || len(match.Patterns) == 0 {
		return privilegePathSelector{}, fmt.Errorf("graph privilege selector must contain one or more path patterns")
	}
	usedVariables := map[string]bool{}
	var collectVariables func(cypher.Pattern)
	collectVariables = func(path cypher.Pattern) {
		if path.Prefix != nil {
			collectVariables(*path.Prefix)
		}
		if path.Quantified != nil {
			collectVariables(path.Quantified.Pattern)
		}
		for _, element := range path.Elements {
			switch value := element.(type) {
			case cypher.NodeElem:
				if value.Var != "" {
					usedVariables[strings.ToLower(value.Var)] = true
				}
			case cypher.RelElem:
				if value.Var != "" {
					usedVariables[strings.ToLower(value.Var)] = true
				}
			}
		}
	}
	for _, path := range match.Patterns {
		collectVariables(path)
	}
	var bindings []PrivilegePathBinding
	seen := map[string]bool{}
	relationships := 0
	generated := 0
	var bindPath func(*cypher.Pattern) error
	bindPath = func(path *cypher.Pattern) error {
		if path.Prefix != nil {
			prefix := *path.Prefix
			if err := bindPath(&prefix); err != nil {
				return err
			}
			path.Prefix = &prefix
		}
		if path.Quantified != nil {
			quantifier := *path.Quantified
			if err := bindPath(&quantifier.Pattern); err != nil {
				return err
			}
			path.Quantified = &quantifier
		}
		for elementIndex, element := range path.Elements {
			var binding PrivilegePathBinding
			switch value := element.(type) {
			case cypher.NodeElem:
				binding = PrivilegePathBinding{Name: value.Var, Kind: "NODE"}
				if binding.Name == "" {
					binding.Name = nextPrivilegePathVariable(usedVariables, &generated)
					value.Var = binding.Name
					path.Elements[elementIndex] = value
				}
			case cypher.RelElem:
				relationships++
				binding = PrivilegePathBinding{Name: value.Var, Kind: "RELATIONSHIP"}
				if binding.Name == "" {
					binding.Name = nextPrivilegePathVariable(usedVariables, &generated)
					value.Var = binding.Name
					path.Elements[elementIndex] = value
				}
			default:
				continue
			}
			key := binding.Kind + ":" + strings.ToLower(binding.Name)
			if !seen[key] {
				seen[key] = true
				bindings = append(bindings, binding)
			}
		}
		return nil
	}
	for pathIndex := range match.Patterns {
		path := match.Patterns[pathIndex]
		if err := bindPath(&path); err != nil {
			return privilegePathSelector{}, err
		}
		match.Patterns[pathIndex] = path
	}
	parsed.Clauses[0] = match
	items := make([]cypher.ReturnItem, len(bindings))
	for index, binding := range bindings {
		items[index] = cypher.ReturnItem{Expr: cypher.VarExpr{Name: binding.Name}, Alias: binding.Name}
	}
	parsed.Clauses = append(parsed.Clauses, cypher.ReturnClause{Projection: cypher.Projection{Items: items}})
	singleNodeSelector := false
	if len(match.Patterns) == 1 && len(match.Patterns[0].Elements) == 1 {
		_, singleNodeSelector = match.Patterns[0].Elements[0].(cypher.NodeElem)
	}
	if (!singleNodeSelector && relationships < 1) || len(bindings) == 0 {
		return privilegePathSelector{}, fmt.Errorf("graph privilege path selector requires relationships and bound path elements")
	}
	if predicate != "" {
		if _, err := cypher.Parse("RETURN (" + predicate + ")"); err != nil {
			return privilegePathSelector{}, fmt.Errorf("invalid graph privilege path predicate: %w", err)
		}
	}
	return privilegePathSelector{pattern: pattern, predicate: predicate, bindings: bindings, query: parsed}, nil
}

func nextPrivilegePathVariable(used map[string]bool, sequence *int) string {
	for {
		name := fmt.Sprintf("__gql_priv_path_%d", *sequence)
		*sequence++
		if !used[strings.ToLower(name)] {
			used[strings.ToLower(name)] = true
			return name
		}
	}
}

func splitPrivilegePathPredicate(raw string) (string, string) {
	paren, bracket, brace := 0, 0, 0
	quote := byte(0)
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if quote != 0 {
			if c == quote {
				if i+1 < len(raw) && raw[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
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
		}
		if paren == 0 && bracket == 0 && brace == 0 && i+5 <= len(raw) && strings.EqualFold(raw[i:i+5], "WHERE") {
			beforeOK := i == 0 || strings.ContainsRune(" \t\r\n", rune(raw[i-1]))
			afterOK := i+5 == len(raw) || strings.ContainsRune(" \t\r\n", rune(raw[i+5]))
			if beforeOK && afterOK {
				return strings.TrimSpace(raw[:i]), strings.TrimSpace(raw[i+5:])
			}
		}
	}
	return strings.TrimSpace(raw), ""
}

func (s *Server) changePrivilegeWithPattern(operation, actionSpec, scope, graphName, entityKind, elementsSpec, roleSpec, predicateVariable, predicate, patternProperties string, hasPatternSelector bool, endpointPatterns ...any) (*cypher.Result, bool, error) {
	var endpoints privilegeEndpoints
	var pathSelector privilegePathSelector
	if len(endpointPatterns) != 0 {
		switch selector := endpointPatterns[0].(type) {
		case privilegeEndpoints:
			endpoints = selector
		case privilegePathSelector:
			pathSelector = selector
		}
	}
	operation = strings.ToUpper(strings.TrimSpace(operation))
	immutable := strings.HasPrefix(strings.ToUpper(strings.TrimSpace(actionSpec)), "IMMUTABLE ")
	if immutable {
		actionSpec = strings.TrimSpace(actionSpec[len("IMMUTABLE "):])
	}
	scope = strings.ToUpper(strings.TrimSpace(scope))
	if scope == "DATABASES" {
		scope = "DATABASE"
	} else if scope == "GRAPHS" {
		scope = "GRAPH"
	}
	if scope == "GRAPH" || scope == "DATABASE" {
		if !strings.EqualFold(strings.TrimSpace(graphName), "HOME") {
			rawGraphNames := splitPrivilegeNames(graphName)
			if len(rawGraphNames) > 1 {
				for _, selector := range rawGraphNames {
					if strings.TrimSpace(selector) == "*" {
						return nil, true, fmt.Errorf("wildcard selector cannot be combined with named graphs or databases")
					}
				}
			}
			graphNames := rawGraphNames
			if len(graphNames) == 0 {
				return nil, true, fmt.Errorf("at least one graph or database selector is required")
			}
			if s.manager != nil {
				for index, selector := range graphNames {
					if !strings.ContainsAny(selector, "*?") {
						graphNames[index] = s.manager.CanonicalName(selector)
					}
				}
			}
			sort.Slice(graphNames, func(i, j int) bool {
				left, right := strings.ToLower(graphNames[i]), strings.ToLower(graphNames[j])
				if left == right {
					return graphNames[i] < graphNames[j]
				}
				return left < right
			})
			uniqueGraphNames := graphNames[:0]
			for _, name := range graphNames {
				if len(uniqueGraphNames) == 0 || !strings.EqualFold(uniqueGraphNames[len(uniqueGraphNames)-1], name) {
					uniqueGraphNames = append(uniqueGraphNames, name)
				}
			}
			graphName = renderPrivilegeNames(uniqueGraphNames)
		}
	}
	effect := "GRANT"
	if strings.HasPrefix(operation, "DENY") {
		effect = "DENY"
	}
	action, properties, users := parsePrivilegeAction(actionSpec)
	if strings.EqualFold(strings.TrimSpace(actionSpec), "ALL") {
		switch scope {
		case "DATABASE":
			action = "ALL DATABASE PRIVILEGES"
		case "DBMS":
			action = "ALL DBMS PRIVILEGES"
		default:
			action = "ALL GRAPH PRIVILEGES"
		}
	}
	normalized := normalizePrivilegeAction(action)
	if normalized == "" {
		return nil, true, fmt.Errorf("unsupported privilege action %q", action)
	}
	if !privilegeActionAllowedAtScope(normalized, scope) {
		return nil, true, fmt.Errorf("privilege %q is not valid ON %s", normalized, scope)
	}
	if scope == "GRAPH" {
		if err := validateGraphPrivilegeSelectors(normalized, entityKind, elementsSpec, len(properties) > 0); err != nil {
			return nil, true, err
		}
	}
	if hasPatternSelector && (scope != "GRAPH" || (normalized != "READ" && normalized != "TRAVERSE" && normalized != "MATCH")) {
		return nil, true, fmt.Errorf("FOR pattern selectors are supported only for graph READ, TRAVERSE, and MATCH privileges")
	}
	if effect == "DENY" && normalized == "MERGE" {
		return nil, true, fmt.Errorf("MERGE is a compound privilege and cannot be denied; deny CREATE or SET PROPERTY instead")
	}
	if scope == "FILE" {
		if normalized != "LOAD" || entityKind != "" || elementsSpec != "" || predicate != "" || patternProperties != "" || len(properties) != 0 || len(users) != 0 {
			return nil, true, fmt.Errorf("file resources support only LOAD privileges")
		}
		selector := strings.TrimSpace(graphName)
		if strings.EqualFold(selector, "ALL DATA") {
			graphName = "ALL DATA"
		} else if strings.HasPrefix(strings.ToUpper(selector), "CIDR ") {
			_, cidr, _ := strings.Cut(selector, " ")
			_, network, err := net.ParseCIDR(strings.TrimSpace(cidr))
			if err != nil {
				return nil, true, fmt.Errorf("invalid LOAD CIDR %q: %w", cidr, err)
			}
			graphName = "CIDR " + network.String()
		} else {
			return nil, true, fmt.Errorf("LOAD privilege requires ALL DATA or CIDR cidr")
		}
	}
	if immutable && !strings.HasPrefix(operation, "REVOKE") && s.authEnabled() {
		return nil, true, fmt.Errorf("immutable privileges can only be granted or denied while authentication is disabled")
	}
	if predicate != "" || patternProperties != "" {
		if scope != "GRAPH" || (normalized != "READ" && normalized != "TRAVERSE" && normalized != "MATCH") {
			return nil, true, fmt.Errorf("FOR pattern WHERE predicates are supported only for graph READ, TRAVERSE, and MATCH privileges")
		}
		if (len(properties) != 0 && normalized != "READ") || len(users) != 0 {
			return nil, true, fmt.Errorf("pattern predicates can be combined only with READ property selectors")
		}
		if predicate != "" {
			predicateQuery, err := cypher.Parse("RETURN (" + predicate + ")")
			if err != nil {
				return nil, true, fmt.Errorf("invalid privilege predicate: %w", err)
			}
			if cypher.HasWrite(predicateQuery) {
				return nil, true, fmt.Errorf("privilege predicate must be read-only")
			}
			predicate = canonicalizePrivilegePredicate(predicate)
		}
		if predicate != "" && strings.TrimSpace(predicateVariable) == "" && len(pathSelector.bindings) == 0 {
			return nil, true, fmt.Errorf("privilege predicate requires a pattern variable")
		}
		if patternProperties != "" {
			if _, err := cypher.Parse("RETURN {" + patternProperties + "}"); err != nil {
				return nil, true, fmt.Errorf("invalid privilege pattern property map: %w", err)
			}
		}
	}
	if pathSelector.pattern != "" && (scope != "GRAPH" || (normalized != "READ" && normalized != "TRAVERSE" && normalized != "MATCH")) {
		return nil, true, fmt.Errorf("multi-element path selectors are supported only for graph READ, TRAVERSE, and MATCH privileges")
	}
	entityKind = normalizePrivilegeEntity(entityKind)
	elements := splitPrivilegeNames(elementsSpec)
	if normalized == "SHOW SETTING" {
		if scope != "DBMS" || entityKind != "" || elementsSpec != "" || len(users) != 0 || predicate != "" || patternProperties != "" {
			return nil, true, fmt.Errorf("SHOW SETTING privileges require a DBMS scope and setting-name selectors")
		}
		elements = append(elements, properties...)
		properties = nil
		if len(elements) == 0 {
			// Preserve the historical broad spelling while canonical output
			// always makes its all-settings scope explicit.
			elements = []string{"*"}
		}
	}
	if normalized == "WRITE SECRETS" && scope != "DBMS" {
		return nil, true, fmt.Errorf("WRITE SECRETS privileges apply only ON DBMS")
	}
	if normalized == "READ SECRETS" && (scope != "DBMS" || len(properties) == 0) {
		return nil, true, fmt.Errorf("READ SECRETS privileges require a secret selector and apply only ON DBMS")
	}
	if endpoints.Direction != "" && entityKind != "RELATIONSHIP" {
		return nil, true, fmt.Errorf("endpoint patterns are only valid for relationship privileges")
	}
	if len(users) > 0 && !((scope == "DATABASE" && (normalized == "SHOW TRANSACTION" || normalized == "TERMINATE TRANSACTION" || normalized == "TRANSACTION MANAGEMENT")) || (scope == "DBMS" && normalized == "IMPERSONATE")) {
		return nil, true, fmt.Errorf("user selectors are only valid for database transaction and DBMS impersonation privileges")
	}
	if (scope == "DATABASE" || scope == "DBMS") && (entityKind != "" || len(elements) != 0 || len(properties) != 0) &&
		!(scope == "DBMS" && normalized == "SHOW SETTING" && len(elements) > 0 && len(properties) == 0) &&
		!(scope == "DBMS" && normalized == "READ SECRETS" && len(properties) > 0 && len(elements) == 0) {
		return nil, true, fmt.Errorf("%s privileges do not accept graph entity or property selectors", strings.ToLower(scope))
	}
	roles := splitPrivilegeNames(roleSpec)
	if len(roles) == 0 {
		return nil, true, fmt.Errorf("at least one role is required")
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if s.rolePrivileges == nil {
		s.rolePrivileges = map[string][]Privilege{}
	}
	// Validate all target roles before changing any privilege state.
	for _, role := range roles {
		role = strings.ToLower(strings.TrimSpace(role))
		if !builtinRole(role) && role != "public" {
			if _, exists := s.rolePrivileges[role]; !exists {
				return nil, true, fmt.Errorf("role %q does not exist", role)
			}
		}
		if s.immutableRoles[role] {
			return nil, true, fmt.Errorf("cannot modify privileges of immutable role %q", role)
		}
		if effect == "DENY" && !strings.HasPrefix(operation, "REVOKE") && roleAssignedToAuthRule(s.authRules, role) {
			return nil, true, fmt.Errorf("cannot add denied privileges to role %q while it is assigned to an auth rule", role)
		}
	}
	if _, exists := s.rolePrivileges["public"]; !exists {
		s.rolePrivileges["public"] = defaultPublicPrivileges()
	}
	if strings.HasPrefix(operation, "REVOKE") && len(s.users) > 0 {
		if immutable {
			return nil, true, fmt.Errorf("immutable privileges can only be revoked while authentication is disabled")
		}
		for _, role := range roles {
			for _, privilege := range s.rolePrivileges[strings.ToLower(strings.TrimSpace(role))] {
				matches := privilege.Action == normalized && privilege.Scope == scope && samePrivilegeGraph(privilege.Graph, graphName) && privilege.EntityKind == entityKind && samePrivilegeElementSet(scope, privilege.Elements, elements) && samePrivilegeElementSet(scope, privilege.Properties, properties) && sameNameSet(privilege.Users, users) && privilege.PredicateVariable == predicateVariable && privilege.Predicate == predicate && privilege.PatternProperties == patternProperties && sameEndpointPatterns(privilege, endpoints) && privilege.PathPattern == pathSelector.pattern && samePathBindings(privilege.PathBindings, pathSelector.bindings)
				if matches && privilege.Immutable {
					return nil, true, fmt.Errorf("immutable privileges can only be revoked while authentication is disabled")
				}
			}
		}
	}
	previous := cloneRolePrivileges(s.rolePrivileges)
	for _, role := range roles {
		role = strings.ToLower(strings.TrimSpace(role))
		if strings.HasPrefix(operation, "REVOKE") {
			filtered := s.rolePrivileges[role][:0]
			for _, privilege := range s.rolePrivileges[role] {
				remove := privilege.Action == normalized && privilege.Scope == scope && samePrivilegeGraph(privilege.Graph, graphName) && privilege.EntityKind == entityKind && samePrivilegeElementSet(scope, privilege.Elements, elements) && samePrivilegeElementSet(scope, privilege.Properties, properties) && sameNameSet(privilege.Users, users) && privilege.PredicateVariable == predicateVariable && privilege.Predicate == predicate && privilege.PatternProperties == patternProperties && sameEndpointPatterns(privilege, endpoints) && privilege.PathPattern == pathSelector.pattern && samePathBindings(privilege.PathBindings, pathSelector.bindings)
				if immutable {
					remove = remove && privilege.Immutable
				}
				if remove && strings.Contains(operation, "GRANT") {
					remove = privilege.Effect == "GRANT"
				} else if remove && strings.Contains(operation, "DENY") {
					remove = privilege.Effect == "DENY"
				}
				if !remove {
					filtered = append(filtered, privilege)
				}
			}
			s.rolePrivileges[role] = filtered
			continue
		}
		privilege := Privilege{Effect: effect, Immutable: immutable, Action: normalized, Scope: scope, Graph: graphName, EntityKind: entityKind, Elements: elements, Properties: properties, Users: users, PredicateVariable: predicateVariable, Predicate: predicate, PatternProperties: patternProperties, StartVariable: endpoints.StartVariable, StartLabels: endpoints.StartLabels, EndVariable: endpoints.EndVariable, EndLabels: endpoints.EndLabels, PatternDirection: endpoints.Direction, PathPattern: pathSelector.pattern, PathBindings: append([]PrivilegePathBinding(nil), pathSelector.bindings...)}
		found := false
		for _, existing := range s.rolePrivileges[role] {
			if samePrivilege(existing, privilege) {
				found = true
				break
			}
		}
		if !found {
			s.rolePrivileges[role] = append(s.rolePrivileges[role], privilege)
		}
	}
	if err := s.persistUsersLocked(); err != nil {
		s.rolePrivileges = previous
		return nil, true, fmt.Errorf("persist privilege catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func cloneRolePrivileges(source map[string][]Privilege) map[string][]Privilege {
	cloned := make(map[string][]Privilege, len(source))
	for role, privileges := range source {
		cloned[role] = append([]Privilege(nil), privileges...)
		for i := range cloned[role] {
			cloned[role][i].Elements = append([]string(nil), privileges[i].Elements...)
			cloned[role][i].Properties = append([]string(nil), privileges[i].Properties...)
			cloned[role][i].Users = append([]string(nil), privileges[i].Users...)
			cloned[role][i].StartLabels = append([]string(nil), privileges[i].StartLabels...)
			cloned[role][i].EndLabels = append([]string(nil), privileges[i].EndLabels...)
			cloned[role][i].PathBindings = append([]PrivilegePathBinding(nil), privileges[i].PathBindings...)
		}
	}
	return cloned
}

func privilegeActionAllowedAtScope(action, scope string) bool {
	switch scope {
	case "GRAPH":
		switch action {
		case "READ", "TRAVERSE", "MATCH", "CREATE", "DELETE", "WRITE", "MERGE", "SET LABEL", "REMOVE LABEL", "SET PROPERTY", "REMOVE PROPERTY", "ALL GRAPH PRIVILEGES":
			return true
		}
	case "FILE":
		return action == "LOAD"
	case "DATABASE":
		switch action {
		case "ACCESS", "START", "STOP", "CREATE INDEX", "DROP INDEX", "SHOW INDEX", "INDEX MANAGEMENT",
			"CREATE CONSTRAINT", "DROP CONSTRAINT", "SHOW CONSTRAINT", "CONSTRAINT MANAGEMENT",
			"NAME MANAGEMENT", "CREATE NEW LABEL", "CREATE NEW TYPE", "CREATE NEW NAME", "CREATE NEW PROPERTY NAME",
			"SHOW TRANSACTION", "TERMINATE TRANSACTION", "TRANSACTION MANAGEMENT", "ALL DATABASE PRIVILEGES",
			"ALTER DATABASE", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "ALTER COMPOSITE DATABASE":
			return true
		}
	case "DBMS":
		switch action {
		case "ALTER DATABASE", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "ALTER COMPOSITE DATABASE",
			"CREATE DATABASE", "DROP DATABASE", "CREATE COMPOSITE DATABASE", "DROP COMPOSITE DATABASE",
			"COMPOSITE DATABASE MANAGEMENT", "DATABASE MANAGEMENT", "CREATE ALIAS", "ALTER ALIAS", "DROP ALIAS",
			"SHOW DATABASE", "SHOW ALIAS", "CREATE ROLE", "DROP ROLE", "RENAME ROLE", "ASSIGN ROLE", "REMOVE ROLE",
			"SHOW ROLE", "ROLE MANAGEMENT", "CREATE USER", "ALTER USER", "DROP USER", "RENAME USER", "SHOW USER",
			"SHOW USER CREDENTIALS", "SET PASSWORDS", "SET AUTH", "SET USER STATUS", "SET USER HOME DATABASE",
			"USER MANAGEMENT", "IMPERSONATE", "SET USER METADATA", "SHOW USER METADATA", "USER METADATA MANAGEMENT",
			"ASSIGN PRIVILEGE", "REMOVE PRIVILEGE", "SHOW PRIVILEGE", "PRIVILEGE MANAGEMENT",
			"CREATE AUTH RULE", "ALTER AUTH RULE", "DROP AUTH RULE", "RENAME AUTH RULE", "SHOW AUTH RULE", "AUTH RULE MANAGEMENT",
			"CREATE SERVER", "ENABLE SERVER", "ALTER SERVER", "DROP SERVER", "RENAME SERVER", "REALLOCATE DATABASE",
			"DEALLOCATE DATABASE", "SHOW SERVERS", "SERVER MANAGEMENT", "ALIAS MANAGEMENT", "SHOW SETTING", "READ SECRETS", "SHOW SECRETS", "SECRETS MANAGEMENT", "WRITE SECRETS",
			"EXECUTE ADMIN PROCEDURES", "ALL DBMS PRIVILEGES":
			return true
		default:
			return strings.HasPrefix(action, "EXECUTE PROCEDURE ") || strings.HasPrefix(action, "EXECUTE BOOSTED PROCEDURE ") ||
				strings.HasPrefix(action, "EXECUTE USER DEFINED FUNCTION ") || strings.HasPrefix(action, "EXECUTE BOOSTED USER DEFINED FUNCTION ")
		}
	}
	return false
}

func validateGraphPrivilegeSelectors(action, entityKind, elementsSpec string, hasPropertySelector bool) error {
	hasEntitySelector := strings.TrimSpace(entityKind) != "" || strings.TrimSpace(elementsSpec) != ""
	switch action {
	case "WRITE", "ALL GRAPH PRIVILEGES":
		if hasEntitySelector || hasPropertySelector {
			return fmt.Errorf("%s privileges apply to the whole graph and do not accept entity or property selectors", action)
		}
	case "SET LABEL", "REMOVE LABEL":
		// Neo4j's canonical form selects labels in the action itself. The
		// historical NODES/RELATIONSHIPS form remains accepted for backwards
		// compatibility with GrafQLite's earlier local privilege syntax.
	case "TRAVERSE":
		if hasPropertySelector {
			return fmt.Errorf("TRAVERSE privileges do not accept property selectors")
		}
	case "CREATE", "DELETE":
		if hasPropertySelector {
			return fmt.Errorf("%s privileges do not accept property selectors", action)
		}
	default:
		if hasPropertySelector && action != "READ" && action != "MATCH" && action != "SET PROPERTY" && action != "MERGE" && action != "REMOVE PROPERTY" && action != "SET LABEL" && action != "REMOVE LABEL" {
			return fmt.Errorf("%s privileges do not accept property selectors", action)
		}
	}
	return nil
}

func parsePrivilegeAction(spec string) (string, []string, []string) {
	spec = strings.TrimSpace(spec)
	var users []string
	if open := strings.LastIndex(spec, "("); open >= 0 && strings.HasSuffix(spec, ")") {
		users = splitPrivilegeNames(spec[open+1 : len(spec)-1])
		spec = strings.TrimSpace(spec[:open])
	}
	for _, action := range []string{"SET LABEL", "REMOVE LABEL"} {
		if len(spec) > len(action) && strings.EqualFold(spec[:len(action)], action) && strings.TrimSpace(spec[len(action):]) != "" {
			return action, splitPrivilegeNames(strings.TrimSpace(spec[len(action):])), users
		}
	}
	fields := strings.Fields(spec)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "SHOW") && strings.EqualFold(strings.TrimSuffix(fields[1], "S"), "SETTING") {
		selectorStart := len(fields[0]) + 1 + len(fields[1])
		return "SHOW SETTING", splitPrivilegeNames(strings.TrimSpace(spec[selectorStart:])), users
	}
	open := strings.Index(spec, "{")
	if open < 0 {
		action := strings.ToUpper(strings.Join(strings.Fields(spec), " "))
		if action == "ALL" {
			return "ALL GRAPH PRIVILEGES", nil, users
		}
		return action, nil, users
	}
	close := strings.LastIndex(spec, "}")
	if close < open {
		return strings.ToUpper(strings.Join(strings.Fields(spec), " ")), nil, users
	}
	action := strings.ToUpper(strings.Join(strings.Fields(spec[:open]), " "))
	return action, splitPrivilegeNames(spec[open+1 : close]), users
}

func normalizePrivilegeEntity(value string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "ELEMENT", "ELEMENTS":
		return "ELEMENT"
	case "NODE", "NODES":
		return "NODE"
	case "RELATIONSHIP", "RELATIONSHIPS":
		return "RELATIONSHIP"
	default:
		return ""
	}
}

func normalizePrivilegeIdentifier(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == '`' && value[len(value)-1] == '`' {
		return strings.ReplaceAll(value[1:len(value)-1], "``", "`")
	}
	return value
}

func splitPrivilegeNames(value string) []string {
	return splitPrivilegeIdentifiers(value, ',')
}

func splitPrivilegeUnion(value string) []string {
	return splitPrivilegeIdentifiers(value, '|')
}

func splitPrivilegeIdentifiers(value string, delimiter byte) []string {
	var names []string
	start := 0
	var quote byte
	for index := 0; index < len(value); index++ {
		current := value[index]
		if quote != 0 {
			if current == quote {
				if index+1 < len(value) && value[index+1] == quote {
					index++
					continue
				}
				quote = 0
			}
			continue
		}
		if current == '`' || current == '\'' || current == '"' {
			quote = current
			continue
		}
		if current != delimiter {
			continue
		}
		names = appendPrivilegeName(names, value[start:index])
		start = index + 1
	}
	names = appendPrivilegeName(names, value[start:])
	return names
}

func appendPrivilegeName(names []string, raw string) []string {
	part := strings.TrimSpace(raw)
	part = unquotePrivilegeNameParts(part)
	if part != "" {
		duplicate := false
		for _, name := range names {
			if strings.EqualFold(name, part) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			names = append(names, part)
		}
	}
	return names
}

// Privilege glob selectors may quote individual dotted-name components. The
// quote characters delimit identifier text; wildcard characters inside them
// retain their glob meaning, just like unquoted wildcards.
func unquotePrivilegeNameParts(value string) string {
	var result strings.Builder
	for index := 0; index < len(value); index++ {
		if value[index] != '`' {
			result.WriteByte(value[index])
			continue
		}
		index++
		for index < len(value) {
			if value[index] != '`' {
				result.WriteByte(value[index])
				index++
				continue
			}
			if index+1 < len(value) && value[index+1] == '`' {
				result.WriteByte('`')
				index += 2
				continue
			}
			break
		}
	}
	return result.String()
}

func sameNameSet(a, b []string) bool {
	unique := func(values []string) []string {
		result := make([]string, 0, len(values))
		for _, value := range values {
			found := false
			for _, existing := range result {
				if strings.EqualFold(value, existing) {
					found = true
					break
				}
			}
			if !found {
				result = append(result, value)
			}
		}
		return result
	}
	a, b = unique(a), unique(b)
	if len(a) != len(b) {
		return false
	}
	for _, value := range a {
		found := false
		for _, candidate := range b {
			if strings.EqualFold(value, candidate) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func samePrivilegeElementSet(scope string, a, b []string) bool {
	if scope != "GRAPH" {
		return sameNameSet(a, b)
	}
	left := make(map[string]struct{}, len(a))
	for _, value := range a {
		left[value] = struct{}{}
	}
	right := make(map[string]struct{}, len(b))
	for _, value := range b {
		right[value] = struct{}{}
	}
	if len(left) != len(right) {
		return false
	}
	for value := range left {
		if _, found := right[value]; !found {
			return false
		}
	}
	return true
}

func samePrivilege(a, b Privilege) bool {
	return a.Effect == b.Effect && a.Immutable == b.Immutable && a.Action == b.Action && a.Scope == b.Scope && samePrivilegeGraph(a.Graph, b.Graph) && a.EntityKind == b.EntityKind && samePrivilegeElementSet(a.Scope, a.Elements, b.Elements) && samePrivilegeElementSet(a.Scope, a.Properties, b.Properties) && sameNameSet(a.Users, b.Users) && a.PredicateVariable == b.PredicateVariable && a.Predicate == b.Predicate && a.PatternProperties == b.PatternProperties && sameEndpointPatterns(a, privilegeEndpoints{StartVariable: b.StartVariable, StartLabels: b.StartLabels, EndVariable: b.EndVariable, EndLabels: b.EndLabels, Direction: b.PatternDirection}) && a.PathPattern == b.PathPattern && samePathBindings(a.PathBindings, b.PathBindings)
}

func samePathBindings(a, b []PrivilegePathBinding) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i].Name, b[i].Name) || a[i].Kind != b[i].Kind {
			return false
		}
	}
	return true
}

func sameEndpointPatterns(privilege Privilege, endpoints privilegeEndpoints) bool {
	return strings.EqualFold(privilege.StartVariable, endpoints.StartVariable) && samePrivilegeElementSet("GRAPH", privilege.StartLabels, endpoints.StartLabels) && strings.EqualFold(privilege.EndVariable, endpoints.EndVariable) && samePrivilegeElementSet("GRAPH", privilege.EndLabels, endpoints.EndLabels) && privilege.PatternDirection == endpoints.Direction
}

func samePrivilegeGraph(a, b string) bool {
	if strings.EqualFold(strings.TrimSpace(a), "HOME") || strings.EqualFold(strings.TrimSpace(b), "HOME") {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	return sameNameSet(splitPrivilegeNames(a), splitPrivilegeNames(b))
}

func (s *Server) showRoles(populated, withUsers, commands, includeMetadata, withAuthRules bool) *cypher.Result {
	roles := map[string]bool{"public": true, "reader": true, "editor": true, "publisher": true, "architect": true, "admin": true}
	usersByRole := make(map[string][]string)
	authRulesByRole := make(map[string][]string)
	immutableRoles := make(map[string]bool)
	s.usersMu.RLock()
	for role := range s.rolePrivileges {
		roles[strings.ToLower(role)] = true
	}
	for role, immutable := range s.immutableRoles {
		immutableRoles[strings.ToLower(role)] = immutable
	}
	authRuleNames := make([]string, 0, len(s.authRules))
	for name := range s.authRules {
		authRuleNames = append(authRuleNames, name)
	}
	sort.Slice(authRuleNames, func(i, j int) bool {
		left, right := strings.ToLower(authRuleNames[i]), strings.ToLower(authRuleNames[j])
		if left == right {
			return authRuleNames[i] < authRuleNames[j]
		}
		return left < right
	})
	for _, name := range authRuleNames {
		for _, role := range s.authRules[name].Roles {
			key := strings.ToLower(role)
			roles[key] = true
			authRulesByRole[key] = append(authRulesByRole[key], name)
		}
	}
	userNames := make([]string, 0, len(s.users))
	for username := range s.users {
		userNames = append(userNames, username)
	}
	sort.Strings(userNames)
	for _, username := range userNames {
		user := s.users[username]
		for _, role := range user.Roles {
			key := strings.ToLower(role)
			roles[key] = true
			usersByRole[key] = append(usersByRole[key], username)
		}
		usersByRole["public"] = append(usersByRole["public"], username)
	}
	s.usersMu.RUnlock()
	names := make([]string, 0, len(roles))
	for role, exists := range roles {
		if !exists {
			continue
		}
		members := usersByRole[strings.ToLower(role)]
		if populated && len(members) == 0 && len(authRulesByRole[strings.ToLower(role)]) == 0 {
			continue
		}
		if strings.EqualFold(role, "public") {
			names = append(names, "PUBLIC")
		} else {
			names = append(names, role)
		}
	}
	sort.Strings(names)
	columns := []string{"role"}
	if withUsers {
		columns = []string{"role", "member"}
	} else if withAuthRules {
		columns = []string{"role", "authRule"}
	}
	if commands {
		columns = []string{"command", "role"}
		if withUsers {
			columns = append(columns, "member")
		} else if withAuthRules {
			columns = append(columns, "authRule")
		}
	}
	if includeMetadata {
		columns = append(columns, "immutable")
	}
	result := &cypher.Result{Columns: columns}
	immutable := func(role string) bool { return builtinRole(role) || immutableRoles[strings.ToLower(role)] }
	for _, role := range names {
		members := usersByRole[strings.ToLower(role)]
		authRules := authRulesByRole[strings.ToLower(role)]
		if withAuthRules {
			if commands {
				for _, authRule := range authRules {
					row := []any{"GRANT ROLE " + renderPrivilegeNames([]string{role}) + " TO AUTH RULE " + renderPrivilegeNames([]string{authRule}), role, authRule}
					if includeMetadata {
						row = append(row, immutable(role))
					}
					result.Rows = append(result.Rows, row)
					result.RawRows = append(result.RawRows, row)
				}
				continue
			}
			if len(authRules) == 0 {
				authRules = []string{""}
			}
			for _, authRule := range authRules {
				var value any
				if authRule != "" {
					value = authRule
				}
				row := []any{role, value}
				if includeMetadata {
					row = append(row, immutable(role))
				}
				result.Rows = append(result.Rows, row)
				result.RawRows = append(result.RawRows, row)
			}
			continue
		}
		if !withUsers {
			row := []any{role}
			if commands {
				createPrefix := "CREATE ROLE "
				if immutable(role) {
					createPrefix = "CREATE IMMUTABLE ROLE "
				}
				row = []any{createPrefix + renderPrivilegeNames([]string{role}), role}
			}
			if includeMetadata {
				row = append(row, immutable(role))
			}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
			continue
		}
		if len(members) == 0 && !commands {
			row := []any{role, nil}
			if includeMetadata {
				row = append(row, immutable(role))
			}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
		}
		for _, member := range members {
			if commands && strings.EqualFold(role, "PUBLIC") {
				continue // PUBLIC membership is implicit and cannot be granted explicitly.
			}
			row := []any{role, member}
			if commands {
				row = []any{"GRANT ROLE " + renderPrivilegeNames([]string{role}) + " TO " + renderPrivilegeNames([]string{member}), role, member}
			}
			if includeMetadata {
				row = append(row, immutable(role))
			}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
		}
	}
	return result
}

func (s *Server) showPrivileges(roleFilter string, commands bool, revokeCommands ...bool) *cypher.Result {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	revoke := len(revokeCommands) > 0 && revokeCommands[0]
	roleFilters := splitPrivilegeNames(roleFilter)
	selectedRoles := make(map[string]bool, len(roleFilters))
	for _, role := range roleFilters {
		selectedRoles[strings.ToLower(role)] = true
	}
	if commands {
		result := &cypher.Result{Columns: []string{"command"}}
		roles := []string{}
		if len(roleFilters) > 0 {
			for _, role := range roleFilters {
				roles = append(roles, strings.ToLower(role))
			}
		} else {
			roles = append(roles, "reader", "editor", "publisher", "architect", "admin", "public")
			for role := range s.rolePrivileges {
				roles = append(roles, role)
			}
			sort.Strings(roles)
			roles = dedupeSortedNames(roles)
		}
		for _, role := range roles {
			for _, privilege := range privilegesForRole(s.rolePrivileges, role) {
				command := privilegeCommand(role, privilege)
				if revoke {
					command = privilegeRevokeCommand(role, privilege)
				}
				row := []any{command}
				result.Rows = append(result.Rows, row)
				result.RawRows = append(result.RawRows, row)
			}
		}
		return result
	}
	result := &cypher.Result{Columns: []string{"role", "action", "scope", "graph", "entityKind", "elements", "properties", "users", "effect", "predicateVariable", "predicate", "patternProperties", "pathPattern", "immutable"}}
	roles := []string{"reader", "editor", "publisher", "architect", "admin", "public"}
	for role := range s.rolePrivileges {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	roles = dedupeSortedNames(roles)
	for _, role := range roles {
		if len(selectedRoles) > 0 && !selectedRoles[strings.ToLower(role)] {
			continue
		}
		privileges := privilegesForRole(s.rolePrivileges, role)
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
		for _, privilege := range privileges {
			row := []any{role, privilege.Action, privilege.Scope, privilege.Graph, privilege.EntityKind, append([]string(nil), privilege.Elements...), append([]string(nil), privilege.Properties...), append([]string(nil), privilege.Users...), privilege.Effect, privilege.PredicateVariable, privilege.Predicate, privilege.PatternProperties, privilege.PathPattern, privilege.Immutable}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
		}
	}
	return result
}

type privilegeCommandViewRow struct {
	command, access, action string
	roles, members          []string
	immutable               bool
}

// privilegeCommandView keeps the replayable command as the default output.
// Cypher 25's YIELD surface additionally exposes normalized fields used for
// filtering and grouping. User/auth-rule views put their owner list in the
// second default column, while role/global views only return command.
func privilegeCommandView(rows []privilegeCommandViewRow, memberColumn string, includeDetails bool) *cypher.Result {
	columns := []string{"command"}
	if includeDetails {
		columns = []string{"command", "access", "action", "roles", "immutable"}
		if memberColumn != "" {
			columns = append(columns, memberColumn)
		}
	} else if memberColumn != "" {
		columns = append(columns, memberColumn)
	}
	grouped := make(map[string]*privilegeCommandViewRow, len(rows))
	for _, row := range rows {
		key := strings.Join([]string{row.command, row.access, row.action, strconv.FormatBool(row.immutable)}, "\x00")
		group, ok := grouped[key]
		if !ok {
			copy := row
			copy.roles = append([]string(nil), row.roles...)
			copy.members = append([]string(nil), row.members...)
			grouped[key] = &copy
			continue
		}
		group.roles = append(group.roles, row.roles...)
		group.members = append(group.members, row.members...)
	}
	ordered := make([]*privilegeCommandViewRow, 0, len(grouped))
	for _, row := range grouped {
		row.roles = sortedUniquePrivilegeNames(row.roles)
		row.members = sortedUniquePrivilegeNames(row.members)
		ordered = append(ordered, row)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].command != ordered[j].command {
			return ordered[i].command < ordered[j].command
		}
		return strings.Join(ordered[i].members, "\x00") < strings.Join(ordered[j].members, "\x00")
	})
	result := &cypher.Result{Columns: columns}
	for _, row := range ordered {
		values := []any{row.command}
		if includeDetails {
			values = append(values, row.access, row.action, row.roles, row.immutable)
		}
		if memberColumn != "" {
			values = append(values, row.members)
		}
		result.Rows = append(result.Rows, values)
		result.RawRows = append(result.RawRows, values)
	}
	return result
}

func (s *Server) showPrivilegeCommands(roleFilter string, revoke, includeDetails bool) *cypher.Result {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	roles := splitPrivilegeNames(roleFilter)
	if len(roles) == 0 {
		roles = []string{"reader", "editor", "publisher", "architect", "admin", "public"}
		for role := range s.rolePrivileges {
			roles = append(roles, role)
		}
	}
	for index := range roles {
		roles[index] = strings.ToLower(roles[index])
	}
	sort.Strings(roles)
	roles = dedupeSortedNames(roles)
	rows := make([]privilegeCommandViewRow, 0)
	for _, role := range roles {
		privileges := privilegesForRole(s.rolePrivileges, role)
		sortPrivileges(privileges)
		for _, privilege := range privileges {
			command := privilegeCommand(role, privilege)
			if revoke {
				command = privilegeRevokeCommand(role, privilege)
			}
			access := "GRANTED"
			if strings.EqualFold(privilege.Effect, "DENY") {
				access = "DENIED"
			}
			rows = append(rows, privilegeCommandViewRow{
				command: command, access: access, action: privilegeDisplayAction(privilege.Action),
				roles: []string{role}, immutable: privilege.Immutable,
			})
		}
	}
	return privilegeCommandView(rows, "", includeDetails)
}

// requestsLegacyPrivilegeFields keeps GrafQLite's detailed selector metadata
// available as an explicit extension while default SHOW output follows the
// Neo4j privilege table schema.
func requestsLegacyPrivilegeFields(query string) bool {
	return regexp.MustCompile(`(?is)\b(?:scope|entityKind|elements|properties|users|effect|predicateVariable|predicate|patternProperties|pathPattern)\b`).MatchString(query)
}

func neo4jPrivilegeView(source *cypher.Result, hasUser bool) *cypher.Result {
	if source == nil {
		return nil
	}
	columns := []string{"access", "action", "resource", "graph", "segment", "role", "immutable"}
	if hasUser {
		columns = append(columns, "user")
	}
	indices := make(map[string]int, len(source.Columns))
	for index, column := range source.Columns {
		indices[column] = index
	}
	result := &cypher.Result{Columns: columns}
	value := func(row []any, column string) any {
		index, ok := indices[column]
		if !ok || index >= len(row) {
			return nil
		}
		return row[index]
	}
	for _, row := range source.Rows {
		var user any
		if hasUser {
			user = value(row, "user")
		}
		role := value(row, "role")
		actionText, _ := value(row, "action").(string)
		scope, _ := value(row, "scope").(string)
		graphName, _ := value(row, "graph").(string)
		entityKind, _ := value(row, "entityKind").(string)
		elements := privilegeStringList(value(row, "elements"))
		properties := privilegeStringList(value(row, "properties"))
		users := privilegeStringList(value(row, "users"))
		effect, _ := value(row, "effect").(string)
		predicate, _ := value(row, "predicate").(string)
		patternProperties, _ := value(row, "patternProperties").(string)
		pathPattern, _ := value(row, "pathPattern").(string)
		immutable, _ := value(row, "immutable").(bool)
		privilege := Privilege{
			Action: actionText, Scope: scope, Graph: graphName,
			EntityKind: entityKind, Elements: elements, Properties: properties,
			Users: users, Effect: effect, Predicate: predicate,
			PatternProperties: patternProperties, PathPattern: pathPattern,
		}
		resource := strings.ToLower(scope)
		if scope == "GRAPH" && (strings.EqualFold(actionText, "MATCH") || strings.HasPrefix(strings.ToUpper(actionText), "READ")) {
			resource = "all_properties"
			if len(properties) > 0 && !(len(properties) == 1 && properties[0] == "*") {
				resource = "property"
			}
			if pathPattern != "" || predicate != "" || patternProperties != "" {
				resource = "subgraph"
			}
		}
		graphValue := any(graphName)
		if scope == "DBMS" || scope == "FILE" || graphName == "" {
			graphValue = "*"
		}
		access := "GRANTED"
		if strings.EqualFold(effect, "DENY") {
			access = "DENIED"
		}
		roleName, _ := role.(string)
		if strings.EqualFold(roleName, "public") {
			roleName = "PUBLIC"
		}
		upperAction := strings.ToUpper(actionText)
		if strings.HasPrefix(upperAction, "EXECUTE PROCEDURE ") || strings.HasPrefix(upperAction, "EXECUTE USER DEFINED FUNCTION ") || upperAction == "ALL DBMS PRIVILEGES" {
			resource = "database"
		}
		out := []any{access, privilegeDisplayAction(actionText), resource, graphValue, privilegeDisplaySegment(privilege), roleName, immutable}
		if hasUser {
			out = append(out, user)
		}
		result.Rows = append(result.Rows, out)
		result.RawRows = append(result.RawRows, out)
	}
	sort.SliceStable(result.Rows, func(i, j int) bool {
		return neo4jPrivilegeRowLess(result.Rows[i], result.Rows[j])
	})
	result.RawRows = append(result.RawRows[:0], result.Rows...)
	return result
}

func neo4jPrivilegeRowLess(left, right []any) bool {
	text := func(row []any, index int) string {
		if index >= len(row) {
			return ""
		}
		value, _ := row[index].(string)
		return value
	}
	roleRank := func(role string) int {
		switch role {
		case "PUBLIC":
			return 0
		case "admin":
			return 1
		case "architect":
			return 2
		case "editor":
			return 3
		case "publisher":
			return 4
		case "reader":
			return 5
		default:
			return 6
		}
	}
	leftRole, rightRole := text(left, 5), text(right, 5)
	if roleRank(leftRole) != roleRank(rightRole) {
		return roleRank(leftRole) < roleRank(rightRole)
	}
	if roleRank(leftRole) == 6 && leftRole != rightRole {
		return leftRole < rightRole
	}
	rowRank := func(row []any) (int, int, string) {
		action, resource, segment := text(row, 1), text(row, 2), text(row, 4)
		if leftRole == "PUBLIC" {
			switch {
			case resource == "file":
				return 0, 0, action
			case segment == "FUNCTION(*)":
				return 1, 0, action
			case segment == "PROCEDURE(*)":
				return 2, 0, action
			default:
				return 3, 0, action
			}
		}
		switch {
		case resource == "file":
			return 0, 0, action
		case resource == "all_properties" || resource == "graph":
			entityRank := 1
			if strings.HasPrefix(segment, "RELATIONSHIP(") {
				entityRank = 2
			}
			actionRank := 0
			if action == "write" {
				actionRank = 1
			}
			return entityRank, actionRank, action
		case action == "transaction_management":
			return 3, 0, action
		default:
			return 4, 0, action
		}
	}
	leftRank, leftAction, leftText := rowRank(left)
	rightRank, rightAction, rightText := rowRank(right)
	if leftRank != rightRank {
		return leftRank < rightRank
	}
	if leftAction != rightAction {
		return leftAction < rightAction
	}
	if leftText != rightText {
		return leftText < rightText
	}
	return text(left, 3) < text(right, 3)
}

func privilegeStringList(value any) []string {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok {
				result = append(result, text)
			}
		}
		return result
	default:
		return nil
	}
}

func privilegeRevokeCommand(role string, privilege Privilege) string {
	command := privilegeCommand(role, privilege)
	if privilege.Immutable {
		command = strings.Replace(command, privilege.Effect+" IMMUTABLE ", "REVOKE IMMUTABLE "+privilege.Effect+" ", 1)
	} else {
		command = strings.Replace(command, privilege.Effect+" ", "REVOKE "+privilege.Effect+" ", 1)
	}
	command = strings.TrimSuffix(command, " TO "+role) + " FROM " + role
	return command
}

func dedupeSortedNames(names []string) []string {
	if len(names) < 2 {
		return names
	}
	unique := names[:1]
	for _, name := range names[1:] {
		if !strings.EqualFold(name, unique[len(unique)-1]) {
			unique = append(unique, name)
		}
	}
	return unique
}

func (s *Server) showUserPrivileges(requester *connState, names, query string) (*cypher.Result, error) {
	if requester == nil || requester.principal == "" {
		return nil, fmt.Errorf("SHOW USER PRIVILEGES requires an authenticated user")
	}
	if names == "" {
		names = requester.principal
	}
	requested := splitPrivilegeNames(names)
	if len(requested) == 0 {
		return nil, fmt.Errorf("SHOW USER PRIVILEGES requires at least one user")
	}
	for index := range requested {
		requested[index] = normalizeAdminUser(requested[index])
	}
	commands := regexp.MustCompile(`(?is)\bAS\s+(?:REVOKE\s+)?COMMANDS?\b`).MatchString(query)
	revoke := regexp.MustCompile(`(?is)\bAS\s+REVOKE\s+COMMANDS?\b`).MatchString(query)
	includeDetails := regexp.MustCompile(`(?is)\bYIELD\b`).MatchString(query)
	columns := []string{"user", "role", "action", "scope", "graph", "entityKind", "elements", "properties", "users", "effect", "predicateVariable", "predicate", "patternProperties", "pathPattern", "immutable"}
	result := &cypher.Result{Columns: columns}
	commandRows := make([]privilegeCommandViewRow, 0)
	for _, name := range requested {
		s.usersMu.RLock()
		user, ok := s.users[strings.ToLower(name)]
		s.usersMu.RUnlock()
		if !ok {
			return nil, fmt.Errorf("user %q does not exist", name)
		}
		if !strings.EqualFold(name, requester.principal) {
			granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, requester.database, privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"})
			if denied || !granted {
				return nil, fmt.Errorf("SHOW USER PRIVILEGES for another user requires SHOW USER")
			}
		}
		roles := append([]string(nil), user.Roles...)
		publicAssigned := false
		for _, role := range roles {
			publicAssigned = publicAssigned || strings.EqualFold(role, "public")
		}
		if !publicAssigned {
			roles = append(roles, "public")
		}
		sort.Strings(roles)
		for _, role := range roles {
			if commands {
				s.usersMu.RLock()
				privileges := append([]Privilege(nil), privilegesForRole(s.rolePrivileges, role)...)
				s.usersMu.RUnlock()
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
					commandRows = append(commandRows, privilegeCommandViewRow{
						command: command, access: access, action: privilegeDisplayAction(privilege.Action),
						roles: []string{role}, members: []string{name}, immutable: privilege.Immutable,
					})
				}
				continue
			}
			view := s.showPrivileges(role, false)
			for _, sourceRow := range view.Rows {
				row := append([]any{name}, sourceRow...)
				if commands && revoke {
					privilege := s.findRolePrivilege(role, sourceRow[0].(string))
					if privilege != nil {
						row[1] = privilegeRevokeCommand(role, *privilege)
					}
				}
				result.Rows = append(result.Rows, row)
				result.RawRows = append(result.RawRows, row)
			}
		}
	}
	if commands {
		return privilegeCommandView(commandRows, "users", includeDetails), nil
	}
	return result, nil
}

func (s *Server) findRolePrivilege(role, command string) *Privilege {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	for _, privilege := range s.rolePrivileges[strings.ToLower(role)] {
		if privilegeCommand(strings.ToLower(role), privilege) == command {
			copy := privilege
			return &copy
		}
	}
	return nil
}

func privilegeCommand(role string, privilege Privilege) string {
	command := privilege.Effect + " "
	if privilege.Immutable {
		command += "IMMUTABLE "
	}
	command += privilege.Action
	if privilege.Action == "SHOW SETTING" {
		if len(privilege.Elements) > 0 {
			command += " " + strings.Join(privilege.Elements, ", ")
		}
	} else if privilege.Action == "SET LABEL" || privilege.Action == "REMOVE LABEL" {
		if len(privilege.Properties) > 0 {
			command += " " + renderPrivilegeNames(privilege.Properties)
		}
	} else if len(privilege.Properties) > 0 {
		command += " {" + renderPrivilegeNames(privilege.Properties) + "}"
	}
	if len(privilege.Users) > 0 {
		command += " (" + renderPrivilegeNames(privilege.Users) + ")"
	}
	switch privilege.Scope {
	case "DBMS":
		command += " ON DBMS"
	case "DATABASE":
		if strings.EqualFold(privilege.Graph, "HOME") {
			command += " ON HOME DATABASE"
		} else {
			databaseKeyword := "DATABASE"
			if len(splitPrivilegeNames(privilege.Graph)) > 1 {
				databaseKeyword = "DATABASES"
			}
			command += " ON " + databaseKeyword + " " + privilege.Graph
		}
	case "FILE":
		if strings.HasPrefix(strings.ToUpper(privilege.Graph), "CIDR ") {
			_, cidr, _ := strings.Cut(privilege.Graph, " ")
			command += " ON CIDR '" + strings.ReplaceAll(cidr, "'", "''") + "'"
		} else {
			command += " ON ALL DATA"
		}
	default:
		if strings.EqualFold(privilege.Graph, "HOME") {
			command += " ON HOME GRAPH"
		} else {
			graphKeyword := "GRAPH"
			if len(splitPrivilegeNames(privilege.Graph)) > 1 {
				graphKeyword = "GRAPHS"
			}
			command += " ON " + graphKeyword + " " + privilege.Graph
		}
		if privilege.EntityKind != "" && privilege.Predicate == "" && privilege.PatternProperties == "" && privilege.PathPattern == "" {
			kind := map[string]string{"NODE": "NODE", "RELATIONSHIP": "RELATIONSHIP", "ELEMENT": "ELEMENT"}[privilege.EntityKind]
			if kind != "" {
				command += " " + kind + " " + renderPrivilegeNames(privilege.Elements)
			}
		}
		if privilege.PathPattern != "" {
			command += " FOR " + privilege.PathPattern
			if privilege.Predicate != "" {
				command += " WHERE " + privilege.Predicate
			}
		} else if privilege.Predicate != "" {
			command += privilegePatternText(privilege)
		} else if privilege.PatternProperties != "" {
			command += privilegePatternText(privilege)
		}
	}
	roleTarget := renderPrivilegeNames([]string{role})
	// Authorization-rule command projections use $role as a template variable,
	// not as a literal role identifier. Preserve it so callers can substitute it.
	if role == "$role" {
		roleTarget = role
	}
	return command + " TO " + roleTarget
}

func renderPrivilegeNames(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		if name == "*" || privilegePlainNameRE.MatchString(name) {
			quoted[i] = name
			continue
		}
		quoted[i] = "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return strings.Join(quoted, ", ")
}

func renderPrivilegeUnion(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = renderPrivilegeNames([]string{name})
	}
	return strings.Join(quoted, "|")
}

func privilegePatternText(privilege Privilege) string {
	var pattern strings.Builder
	if privilege.EntityKind == "RELATIONSHIP" {
		direction := privilege.PatternDirection
		if direction == "" || (len(privilege.StartLabels) == 0 && len(privilege.EndLabels) == 0 && privilege.StartVariable == "" && privilege.EndVariable == "") {
			direction = "->"
		}
		pattern.WriteString(" FOR (")
		pattern.WriteString(privilege.StartVariable)
		if len(privilege.StartLabels) > 0 {
			pattern.WriteByte(':')
			pattern.WriteString(renderPrivilegeUnion(privilege.StartLabels))
		}
		if direction == "<-" {
			pattern.WriteString(")<-[")
		} else {
			pattern.WriteString(")-[")
		}
		pattern.WriteString(privilege.PredicateVariable)
		if len(privilege.Elements) > 0 && !(len(privilege.Elements) == 1 && privilege.Elements[0] == "*") {
			pattern.WriteByte(':')
			pattern.WriteString(renderPrivilegeUnion(privilege.Elements))
		}
		if privilege.PatternProperties != "" {
			pattern.WriteString(" {")
			pattern.WriteString(privilege.PatternProperties)
			pattern.WriteByte('}')
		}
		pattern.WriteByte(']')
		if direction == "<-" {
			pattern.WriteByte('-')
		} else {
			pattern.WriteString(direction)
		}
		pattern.WriteString("(")
		pattern.WriteString(privilege.EndVariable)
		if len(privilege.EndLabels) > 0 {
			pattern.WriteByte(':')
			pattern.WriteString(renderPrivilegeUnion(privilege.EndLabels))
		}
		pattern.WriteByte(')')
	} else {
		pattern.WriteString(" FOR (")
		pattern.WriteString(privilege.PredicateVariable)
		if len(privilege.Elements) > 0 && !(len(privilege.Elements) == 1 && privilege.Elements[0] == "*") {
			pattern.WriteByte(':')
			pattern.WriteString(renderPrivilegeUnion(privilege.Elements))
		}
		if privilege.PatternProperties != "" {
			pattern.WriteString(" {")
			pattern.WriteString(privilege.PatternProperties)
			pattern.WriteByte('}')
		}
		pattern.WriteByte(')')
	}
	if privilege.Predicate != "" {
		pattern.WriteString(" WHERE ")
		pattern.WriteString(privilege.Predicate)
	}
	return pattern.String()
}

func (s *Server) showUsers() *cypher.Result {
	return s.showUsersWithTags(false, false)
}

func (s *Server) showUsersWithTags(includeTags, showTags bool) *cypher.Result {
	return s.showUsersWithOptions(includeTags, showTags, false)
}

func (s *Server) showUsersWithAuth(includeTags, showTags bool) *cypher.Result {
	return s.showUsersWithOptions(includeTags, showTags, true)
}

func (s *Server) showUsersWithOptions(includeTags, showTags, includeAuth bool) *cypher.Result {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	names := make([]string, 0, len(s.users))
	for name := range s.users {
		names = append(names, name)
	}
	sort.Strings(names)
	result := &cypher.Result{Columns: []string{"user", "roles", "passwordChangeRequired", "suspended", "home"}}
	if includeAuth {
		result.Columns = append(result.Columns, "provider", "auth")
	}
	if includeTags {
		result.Columns = append(result.Columns, "tags")
	}
	for _, name := range names {
		user := s.users[name]
		providers := authProvidersForUser(user)
		roles := append([]string(nil), user.Roles...)
		sort.Strings(roles)
		var passwordChangeRequired any
		if userHasAuthProvider(user, "native") {
			passwordChangeRequired = user.PasswordChangeRequired
		}
		// Suspended status is enforced locally; the configured home database is
		// exposed by this Enterprise-compatible administration profile.
		var suspended any = user.Suspended
		var home any
		if user.HomeDatabase != "" {
			home = user.HomeDatabase
		}
		if !includeAuth {
			row := []any{name, roles, passwordChangeRequired, suspended, home}
			if includeTags {
				if showTags {
					row = append(row, append([]string(nil), user.Tags...))
				} else {
					row = append(row, nil)
				}
			}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
			continue
		}
		for _, authProvider := range providers {
			provider := authProvider.Name
			if strings.EqualFold(provider, "native") && user.PasswordHash == "" && user.Password == "" {
				continue
			}
			row := []any{name, roles, passwordChangeRequired, suspended, home, provider, nil}
			if _, isOIDC := oidcProviderNameForUserAuth(provider); isOIDC {
				row[6] = map[string]any{"id": authProvider.ID}
			} else {
				row[6] = map[string]any{"changeRequired": user.PasswordChangeRequired, "password": "***"}
			}
			if includeTags {
				if showTags {
					row = append(row, append([]string(nil), user.Tags...))
				} else {
					row = append(row, nil)
				}
			}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
		}
	}
	return result
}

// showUsersAsCommands returns replayable local user-creation commands. The
// gql2 encrypted-password envelope preserves the server's 100,000-round hash;
// it is intentionally distinct from Neo4j's weaker legacy hash format.
func (s *Server) showUsersAsCommands(showTags, includeAuth bool) (*cypher.Result, error) {
	result := &cypher.Result{Columns: []string{"command", "user", "roles", "tags"}}
	if includeAuth {
		result.Columns = append(result.Columns, "provider", "auth")
	}
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	names := make([]string, 0, len(s.users))
	for name := range s.users {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		user := s.users[name]
		providers := authProvidersForUser(user)
		hasNative := userHasAuthProvider(user, "native")
		if hasNative && user.PasswordHash == "" {
			// The local model can contain principals without native credentials.
			// Silently omitting them would make the export look complete when it is not.
			return nil, fmt.Errorf("cannot export user %q: native credentials are not configured", name)
		}
		roles := append([]string(nil), user.Roles...)
		sort.Strings(roles)
		command := "CREATE USER " + renderPrivilegeNames([]string{name})
		for _, authProvider := range providers {
			if _, isOIDC := oidcProviderNameForUserAuth(authProvider.Name); isOIDC {
				command += " SET AUTH '" + authProvider.Name + "' { SET ID '" + strings.ReplaceAll(authProvider.ID, "'", "''") + "' }"
			}
		}
		if hasNative {
			command += " SET ENCRYPTED PASSWORD 'gql2," + user.PasswordHash + "," + user.PasswordSalt + "'"
			if user.PasswordChangeRequired {
				command += " CHANGE REQUIRED"
			} else {
				command += " CHANGE NOT REQUIRED"
			}
		}
		if user.Suspended {
			command += " SET STATUS SUSPENDED"
		} else {
			command += " SET STATUS ACTIVE"
		}
		if user.HomeDatabase != "" {
			command += " SET HOME DATABASE " + renderPrivilegeNames([]string{user.HomeDatabase})
		}
		tags := []string(nil)
		if showTags {
			tags = append(tags, user.Tags...)
			if len(tags) > 0 {
				quoted := make([]string, len(tags))
				for i, tag := range tags {
					quoted[i] = "'" + strings.ReplaceAll(tag, "'", "''") + "'"
				}
				command += " SET TAGS [" + strings.Join(quoted, ", ") + "]"
			}
		}
		row := []any{command, name, roles, tags}
		if includeAuth {
			for _, authProvider := range providers {
				auth := map[string]any{"changeRequired": user.PasswordChangeRequired}
				if _, isOIDC := oidcProviderNameForUserAuth(authProvider.Name); isOIDC {
					auth = map[string]any{"id": authProvider.ID}
				}
				result.Rows = append(result.Rows, append(append([]any(nil), row...), authProvider.Name, auth))
			}
			continue
		}
		result.Rows = append(result.Rows, row)
	}
	result.RawRows = result.Rows
	return result, nil
}

// showCurrentUser returns the SHOW CURRENT USER row. As in Neo4j Enterprise,
// roles and suspended carry real values only when the user holds SHOW USER
// METADATA and are null otherwise. Neo4j Community always returns null for both.
func (s *Server) showCurrentUser(requester *connState) *cypher.Result {
	return s.showCurrentUserWithTags(requester, false, s.canShowUserMetadata(requester))
}

func (s *Server) canShowUserMetadata(requester *connState) bool {
	if requester == nil {
		return false
	}
	granted, denied := s.rolePrivilegeFlagsForUser(requester.roles, requester.principal, "", privilegeRequirement{Scope: "DBMS", Action: "SHOW USER METADATA"})
	return granted && !denied
}

func showCurrentUserYieldIncludesTags(query string) bool {
	upper := strings.ToUpper(query)
	yieldAt := strings.Index(upper, " YIELD ")
	if yieldAt < 0 {
		return false
	}
	projection := strings.TrimSpace(query[yieldAt+len(" YIELD "):])
	projectionEnd := len(projection)
	for _, clause := range []string{" WHERE ", " RETURN ", " ORDER BY ", " SKIP ", " OFFSET ", " LIMIT "} {
		if index := strings.Index(strings.ToUpper(projection), clause); index >= 0 && index < projectionEnd {
			projectionEnd = index
		}
	}
	for _, field := range strings.Split(projection[:projectionEnd], ",") {
		field = strings.Trim(strings.TrimSpace(field), "`")
		if field == "*" || strings.EqualFold(field, "tags") || strings.HasPrefix(strings.ToLower(field), "tags as ") {
			return true
		}
	}
	return false
}

func (s *Server) showCurrentUserWithTags(requester *connState, includeTags, showTags bool) *cypher.Result {
	username := "neo4j"
	if requester != nil && requester.principal != "" {
		username = requester.principal
	}
	passwordChangeRequired := false
	var roles any
	var suspended any
	var home any
	var tags any
	s.usersMu.RLock()
	if user, ok := s.users[username]; ok {
		passwordChangeRequired = user.PasswordChangeRequired
		if showTags {
			suspended = user.Suspended
			if requester != nil {
				roleNames := append([]string(nil), requester.roles...)
				roleNames = append(roleNames, "PUBLIC")
				roles = sortedUniquePrivilegeNames(roleNames)
			}
		}
		if user.HomeDatabase != "" {
			home = user.HomeDatabase
		}
		if includeTags && showTags {
			visibleTags := append([]string{}, user.Tags...)
			sort.Strings(visibleTags)
			tags = visibleTags
		}
	}
	s.usersMu.RUnlock()
	row := []any{username, roles, passwordChangeRequired, suspended, home}
	columns := []string{"user", "roles", "passwordChangeRequired", "suspended", "home"}
	if includeTags {
		columns = append(columns, "tags")
		row = append(row, tags)
	}
	return &cypher.Result{Columns: columns, Rows: [][]any{row}, RawRows: [][]any{row}}
}

type userOptionToken struct {
	value  string
	quoted bool
}

func tokenizeUserOptions(raw string) ([]userOptionToken, error) {
	var tokens []userOptionToken
	for index := 0; index < len(raw); {
		for index < len(raw) && (raw[index] == ' ' || raw[index] == '\t' || raw[index] == '\r' || raw[index] == '\n') {
			index++
		}
		if index == len(raw) {
			break
		}
		if raw[index] == '{' || raw[index] == '}' {
			tokens = append(tokens, userOptionToken{value: raw[index : index+1]})
			index++
			continue
		}
		if raw[index] == ',' {
			tokens = append(tokens, userOptionToken{value: ","})
			index++
			continue
		}
		if quote := raw[index]; quote == '\'' || quote == '"' {
			index++
			var value strings.Builder
			closed := false
			for index < len(raw) {
				if raw[index] == quote {
					// A doubled single quote is not Neo4j syntax, but SHOW USERS
					// AS COMMANDS writes it.
					if quote == '\'' && index+1 < len(raw) && raw[index+1] == quote {
						value.WriteByte(quote)
						index += 2
						continue
					}
					index++
					closed = true
					break
				}
				if raw[index] == '\\' && index+1 < len(raw) {
					if escaped := strings.IndexByte(`\'"`+"`tnrbf", raw[index+1]); escaped >= 0 {
						value.WriteByte("\\'\"`\t\n\r\b\f"[escaped])
						index += 2
						continue
					}
				}
				value.WriteByte(raw[index])
				index++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string in CREATE USER options")
			}
			tokens = append(tokens, userOptionToken{value: value.String(), quoted: true})
			continue
		}
		start := index
		if strings.HasPrefix(raw[index:], "$`") {
			end := strings.IndexByte(raw[index+2:], '`')
			if end < 0 {
				return nil, fmt.Errorf("unterminated parameter name in user options")
			}
			index += end + 3
			tokens = append(tokens, userOptionToken{value: raw[start:index]})
			continue
		}
		for index < len(raw) && raw[index] != ' ' && raw[index] != '\t' && raw[index] != '\r' && raw[index] != '\n' && raw[index] != '{' && raw[index] != '}' && raw[index] != ',' {
			index++
		}
		tokens = append(tokens, userOptionToken{value: raw[start:index]})
	}
	return tokens, nil
}

func parseCreateUserOptions(raw string, params cypher.Params, allowNoPassword bool) (string, *bool, bool, string, error) {
	tokens, err := tokenizeUserOptions(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), ";")))
	if err != nil {
		return "", nil, false, "", err
	}
	if tokens, err = normalizePasswordClauses(tokens, params); err != nil {
		return "", nil, false, "", err
	}
	fields := make([]string, len(tokens))
	for index, token := range tokens {
		fields[index] = token.value
	}
	password := ""
	seenPassword := false
	var changeRequired *bool
	var suspended bool
	var home string
	seenChange, seenStatus, seenHome := false, false, false
	for index := 0; index < len(fields); {
		word := strings.ToUpper(fields[index])
		if word == "CHANGE" || (word == "SET" && index+2 < len(fields) && strings.EqualFold(fields[index+1], "PASSWORD") && strings.EqualFold(fields[index+2], "CHANGE")) {
			if seenChange {
				return "", nil, false, "", userSyntaxError("duplicate password change option")
			}
			if word == "SET" {
				index += 2
				if index >= len(fields) || !strings.EqualFold(fields[index], "CHANGE") {
					return "", nil, false, "", fmt.Errorf("expected CHANGE after SET PASSWORD")
				}
			}
			index++
			if index >= len(fields) {
				return "", nil, false, "", userSyntaxError("expected REQUIRED or NOT REQUIRED after CHANGE")
			}
			value := strings.ToUpper(fields[index])
			index++
			if value == "NOT" {
				if index >= len(fields) || !strings.EqualFold(fields[index], "REQUIRED") {
					return "", nil, false, "", userSyntaxError("expected REQUIRED after CHANGE NOT")
				}
				index++
				changeRequired = boolPointer(false)
			} else if value == "REQUIRED" {
				changeRequired = boolPointer(true)
			} else {
				return "", nil, false, "", userSyntaxError("expected REQUIRED or NOT REQUIRED after CHANGE")
			}
			seenChange = true
			continue
		}
		if word == "SET" && index+1 < len(fields) && (strings.EqualFold(fields[index+1], "PASSWORD") || strings.EqualFold(fields[index+1], "PLAINTEXT") || strings.EqualFold(fields[index+1], "ENCRYPTED")) {
			if seenPassword {
				return "", nil, false, "", userSyntaxError("duplicate user password")
			}
			index++
			encrypted := strings.EqualFold(fields[index], "ENCRYPTED")
			if encrypted {
				index++
			}
			if strings.EqualFold(fields[index], "PLAINTEXT") {
				index++
			}
			if index >= len(fields) || !strings.EqualFold(fields[index], "PASSWORD") {
				return "", nil, false, "", fmt.Errorf("expected PASSWORD after SET")
			}
			index++
			if index >= len(tokens) || !tokens[index].quoted {
				return "", nil, false, "", userSyntaxError("expected quoted password after SET PASSWORD")
			}
			password = tokens[index].value
			if encrypted {
				if !validLocalEncryptedPassword(password) {
					return "", nil, false, "", fmt.Errorf("unsupported encrypted password format")
				}
				password = "\x00GQLITE:" + password
			}
			index++
			seenPassword = true
			continue
		}
		if word == "SET" && index+1 < len(fields) && strings.EqualFold(fields[index+1], "AUTH") {
			if seenPassword {
				return "", nil, false, "", userSyntaxError("duplicate user authentication provider")
			}
			index += 2
			if index >= len(tokens) || !tokens[index].quoted {
				return "", nil, false, "", fmt.Errorf("SET AUTH requires a quoted provider name")
			}
			provider := fields[index]
			index++
			if !strings.EqualFold(provider, "native") {
				return "", nil, false, "", fmt.Errorf("authentication provider %q is not configured", provider)
			}
			if index >= len(fields) || fields[index] != "{" {
				return "", nil, false, "", fmt.Errorf("SET AUTH 'native' requires a braced configuration")
			}
			index++
			providerPassword := false
			for index < len(fields) && fields[index] != "}" {
				if !strings.EqualFold(fields[index], "SET") {
					return "", nil, false, "", userSyntaxError("expected SET inside native authentication configuration")
				}
				index++
				if index < len(fields) && strings.EqualFold(fields[index], "PASSWORD") && index+1 < len(fields) && strings.EqualFold(fields[index+1], "CHANGE") {
					if seenChange {
						return "", nil, false, "", userSyntaxError("duplicate password change option")
					}
					index += 2
					if index >= len(fields) {
						return "", nil, false, "", userSyntaxError("expected REQUIRED or NOT REQUIRED after CHANGE")
					}
					value := strings.ToUpper(fields[index])
					index++
					if value == "NOT" {
						if index >= len(fields) || !strings.EqualFold(fields[index], "REQUIRED") {
							return "", nil, false, "", userSyntaxError("expected REQUIRED after CHANGE NOT")
						}
						index++
						changeRequired = boolPointer(false)
					} else if value == "REQUIRED" {
						changeRequired = boolPointer(true)
					} else {
						return "", nil, false, "", userSyntaxError("expected REQUIRED or NOT REQUIRED after CHANGE")
					}
					seenChange = true
					continue
				}
				if index < len(fields) && strings.EqualFold(fields[index], "PASSWORD") {
					if providerPassword || index+1 >= len(tokens) || !tokens[index+1].quoted {
						return "", nil, false, "", userSyntaxError("native SET AUTH requires one quoted PASSWORD")
					}
					password = tokens[index+1].value
					providerPassword = true
					index += 2
					continue
				}
				return "", nil, false, "", fmt.Errorf("unsupported native authentication option")
			}
			if index >= len(fields) || fields[index] != "}" {
				return "", nil, false, "", fmt.Errorf("unterminated native authentication configuration")
			}
			index++
			if !providerPassword {
				return "", nil, false, "", userSyntaxError("native SET AUTH requires SET PASSWORD")
			}
			seenPassword = true
			continue
		}
		if word == "SET" && index+1 < len(fields) && strings.EqualFold(fields[index+1], "STATUS") {
			if seenStatus {
				return "", nil, false, "", fmt.Errorf("duplicate user status")
			}
			index += 2
			if index >= len(fields) {
				return "", nil, false, "", fmt.Errorf("expected ACTIVE or SUSPENDED after SET STATUS")
			}
			switch strings.ToUpper(fields[index]) {
			case "ACTIVE":
				suspended = false
			case "SUSPENDED":
				suspended = true
			default:
				return "", nil, false, "", fmt.Errorf("expected ACTIVE or SUSPENDED after SET STATUS")
			}
			index++
			seenStatus = true
			continue
		}
		if word == "SET" && index+1 < len(fields) && strings.EqualFold(fields[index+1], "HOME") {
			if seenHome {
				return "", nil, false, "", fmt.Errorf("duplicate home database")
			}
			index += 2
			if index >= len(fields) || !strings.EqualFold(fields[index], "DATABASE") {
				return "", nil, false, "", fmt.Errorf("expected DATABASE after SET HOME")
			}
			index++
			if index >= len(fields) || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`).MatchString(fields[index]) {
				return "", nil, false, "", fmt.Errorf("expected database name after SET HOME DATABASE")
			}
			home = fields[index]
			index++
			seenHome = true
			continue
		}
		return "", nil, false, "", fmt.Errorf("unsupported CREATE USER option %q", fields[index])
	}
	if !seenPassword && !allowNoPassword {
		return "", nil, false, "", userSyntaxError("CREATE USER requires SET PASSWORD or SET AUTH")
	}
	return password, changeRequired, suspended, home, nil
}

func extractOIDCUserAuth(raw string) (providers []UserAuthProvider, remaining string, err error) {
	matches := oidcUserAuthRE.FindAllStringSubmatchIndex(raw, -1)
	if len(matches) == 0 {
		return nil, raw, nil
	}
	var cleaned strings.Builder
	position := 0
	seen := make(map[string]bool)
	for _, match := range matches {
		provider := strings.ReplaceAll(raw[match[2]:match[3]], "''", "'")
		subject := strings.ReplaceAll(raw[match[4]:match[5]], "''", "'")
		if subject == "" {
			return nil, "", fmt.Errorf("OIDC SET ID requires a non-empty subject")
		}
		if seen[strings.ToLower(provider)] {
			return nil, "", fmt.Errorf("duplicate authentication provider %q", provider)
		}
		seen[strings.ToLower(provider)] = true
		providers = append(providers, UserAuthProvider{Name: provider, ID: subject})
		cleaned.WriteString(raw[position:match[0]])
		cleaned.WriteByte(' ')
		position = match[1]
	}
	cleaned.WriteString(raw[position:])
	return providers, strings.TrimSpace(cleaned.String()), nil
}

func parseOIDCUserID(raw string) (string, error) {
	m := oidcUserIDRE.FindStringSubmatch(raw)
	if m == nil || strings.TrimSpace(strings.ReplaceAll(m[1], "''", "'")) == "" {
		return "", fmt.Errorf("OIDC SET AUTH requires one non-empty quoted ID")
	}
	return strings.ReplaceAll(m[1], "''", "'"), nil
}

func validLocalEncryptedPassword(value string) bool {
	parts := strings.Split(value, ",")
	if len(parts) != 3 || parts[0] != "gql2" || len(parts[1]) != 64 || len(parts[2]) != 32 {
		return false
	}
	_, hashErr := hex.DecodeString(parts[1])
	_, saltErr := hex.DecodeString(parts[2])
	return hashErr == nil && saltErr == nil
}

func splitLocalEncryptedPassword(value string) (hash, salt string, ok bool) {
	if !strings.HasPrefix(value, "\x00GQLITE:") {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(value, "\x00GQLITE:"), ",")
	if len(parts) != 3 || !validLocalEncryptedPassword(strings.Join(parts, ",")) {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func boolPointer(value bool) *bool { return &value }

type userAlterations struct {
	password           *string
	passwordsPrivilege bool
	setAuth            bool
	authProvider       string
	authProviderID     string
	authProviderSet    bool
	setAuthProviders   []UserAuthProvider
	removeAuth         []string
	removeAllAuth      bool
	changeRequired     *bool
	suspended          *bool
	homeDatabase       *string
	tagOperations      []userTagOperation
}

func parseAlterUserOptions(raw string, params cypher.Params) (userAlterations, error) {
	cleaned, tagOperations, err := extractAlterUserTagOperations(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), ";")))
	if err != nil {
		return userAlterations{}, err
	}
	tokens, err := tokenizeUserOptions(cleaned)
	if err != nil {
		return userAlterations{}, err
	}
	if tokens, err = normalizePasswordClauses(tokens, params); err != nil {
		return userAlterations{}, err
	}
	fields := make([]string, len(tokens))
	for i, token := range tokens {
		fields[i] = token.value
	}
	var changes userAlterations
	changes.tagOperations = tagOperations
	for i := 0; i < len(fields); {
		word := strings.ToUpper(fields[i])
		if word == "SET" && i+2 < len(fields) && strings.EqualFold(fields[i+1], "PASSWORD") && !tokens[i+2].quoted && strings.EqualFold(fields[i+2], "CHANGE") {
			i += 2 // the CHANGE clause follows
			continue
		}
		if word == "SET" && i+1 < len(fields) && strings.EqualFold(fields[i+1], "PASSWORD") {
			if changes.password != nil {
				return userAlterations{}, userSyntaxError("duplicate user password")
			}
			i += 2
			if i >= len(tokens) || !tokens[i].quoted {
				return userAlterations{}, userSyntaxError("expected quoted password after SET PASSWORD")
			}
			password := tokens[i].value
			changes.password = &password
			changes.passwordsPrivilege = true
			i++
			if i < len(fields) && strings.EqualFold(fields[i], "CHANGE") {
				if changes.changeRequired != nil {
					return userAlterations{}, userSyntaxError("duplicate password change option")
				}
				value, next, err := parsePasswordChangeOption(fields, i+1)
				if err != nil {
					return userAlterations{}, err
				}
				changes.changeRequired, i = boolPointer(value), next
			}
			continue
		}
		if word == "CHANGE" {
			if changes.changeRequired != nil {
				return userAlterations{}, userSyntaxError("duplicate password change option")
			}
			value, next, err := parsePasswordChangeOption(fields, i+1)
			if err != nil {
				return userAlterations{}, err
			}
			changes.changeRequired, i = boolPointer(value), next
			changes.passwordsPrivilege = true
			continue
		}
		if next, matched, err := parseAlterUserAuthOption(fields, tokens, i, &changes); err != nil {
			return userAlterations{}, err
		} else if matched {
			i = next
			continue
		}
		if word == "REMOVE" && i+1 < len(fields) {
			if next, matched, err := parseUserAuthRemovalOptions(fields, tokens, i, &changes); err != nil {
				return userAlterations{}, err
			} else if matched {
				i = next
				continue
			}
		}
		if word == "SET" && i+1 < len(fields) && strings.EqualFold(fields[i+1], "STATUS") {
			if changes.suspended != nil {
				return userAlterations{}, fmt.Errorf("duplicate user status")
			}
			i += 2
			if i >= len(fields) {
				return userAlterations{}, fmt.Errorf("expected ACTIVE or SUSPENDED after SET STATUS")
			}
			var suspended bool
			switch strings.ToUpper(fields[i]) {
			case "ACTIVE":
			case "SUSPENDED":
				suspended = true
			default:
				return userAlterations{}, fmt.Errorf("expected ACTIVE or SUSPENDED after SET STATUS")
			}
			changes.suspended, i = boolPointer(suspended), i+1
			continue
		}
		if word == "SET" && i+1 < len(fields) && strings.EqualFold(fields[i+1], "HOME") {
			if changes.homeDatabase != nil {
				return userAlterations{}, fmt.Errorf("duplicate home database")
			}
			i += 2
			if i+1 >= len(fields) || !strings.EqualFold(fields[i], "DATABASE") || !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`).MatchString(fields[i+1]) {
				return userAlterations{}, fmt.Errorf("expected database name after SET HOME DATABASE")
			}
			home := fields[i+1]
			changes.homeDatabase, i = &home, i+2
			continue
		}
		if word == "REMOVE" && i+1 < len(fields) && strings.EqualFold(fields[i+1], "HOME") {
			if changes.homeDatabase != nil {
				return userAlterations{}, fmt.Errorf("duplicate home database")
			}
			if i+2 >= len(fields) || !strings.EqualFold(fields[i+2], "DATABASE") {
				return userAlterations{}, fmt.Errorf("expected DATABASE after REMOVE HOME")
			}
			empty := ""
			changes.homeDatabase, i = &empty, i+3
			continue
		}
		return userAlterations{}, fmt.Errorf("unsupported ALTER USER option %q", fields[i])
	}
	if changes.removeAllAuth && !changes.authProviderSet && changes.password == nil {
		return userAlterations{}, fmt.Errorf("ALTER USER must retain at least one authentication provider")
	}
	if changes.password == nil && changes.changeRequired == nil && changes.suspended == nil && changes.homeDatabase == nil && !changes.setAuth && len(changes.tagOperations) == 0 {
		return userAlterations{}, userSyntaxError("`ALTER USER` requires at least one clause.")
	}
	return changes, nil
}

func parseAlterUserAuthOption(fields []string, tokens []userOptionToken, start int, changes *userAlterations) (int, bool, error) {
	if changes == nil || start < 0 || start+1 >= len(fields) || !strings.EqualFold(fields[start], "SET") || !strings.EqualFold(fields[start+1], "AUTH") {
		return start, false, nil
	}
	index := start + 2
	if index >= len(tokens) || !tokens[index].quoted {
		return start, true, fmt.Errorf("SET AUTH requires a quoted provider name")
	}
	provider := tokens[index].value
	configured := UserAuthProvider{Name: provider}
	index++
	if index >= len(fields) || fields[index] != "{" {
		return start, true, fmt.Errorf("SET AUTH requires a braced configuration")
	}
	index++
	braceStart := index
	if _, isOIDC := oidcProviderNameForUserAuth(provider); isOIDC {
		if index+1 >= len(fields) || !strings.EqualFold(fields[index], "SET") || !strings.EqualFold(fields[index+1], "ID") {
			return start, true, fmt.Errorf("OIDC SET AUTH requires SET ID")
		}
		index += 2
		if index >= len(tokens) || !tokens[index].quoted {
			return start, true, fmt.Errorf("OIDC SET AUTH requires one quoted ID")
		}
		configured.ID = tokens[index].value
		index++
	} else if strings.EqualFold(provider, "native") {
		configuresPassword := false
		for index < len(fields) && (tokens[index].quoted || fields[index] != "}") {
			if index+2 >= len(fields) || !strings.EqualFold(fields[index], "SET") || !strings.EqualFold(fields[index+1], "PASSWORD") {
				return start, true, userSyntaxError("native SET AUTH accepts only SET PASSWORD")
			}
			index += 2
			if !tokens[index].quoted && strings.EqualFold(fields[index], "CHANGE") {
				if changes.changeRequired != nil {
					return start, true, userSyntaxError("Duplicate `SET PASSWORD CHANGE [NOT] REQUIRED` clause.")
				}
				value, next, err := parsePasswordChangeOption(fields, index+1)
				if err != nil {
					return start, true, err
				}
				changes.changeRequired, index = boolPointer(value), next
				continue
			}
			if !tokens[index].quoted {
				return start, true, userSyntaxError("Invalid input '%s': expected a parameter, a string or 'CHANGE'", fields[index])
			}
			if changes.password != nil {
				return start, true, userSyntaxError("Duplicate `SET PASSWORD` clause.")
			}
			password := tokens[index].value
			changes.password, configuresPassword = &password, true
			index++
		}
		if index == braceStart {
			return start, true, userSyntaxError("Invalid input '}': expected 'SET'")
		}
		if !configuresPassword {
			// Only the change requirement of the existing password changes.
			if index >= len(fields) {
				return start, true, userSyntaxError("unterminated authentication provider option")
			}
			changes.setAuth = true
			return index + 1, true, nil
		}
	} else {
		return start, true, fmt.Errorf("authentication provider %q is not configured", provider)
	}
	if index >= len(fields) || fields[index] != "}" {
		return start, true, fmt.Errorf("unsupported authentication provider option")
	}
	for _, existing := range changes.setAuthProviders {
		if strings.EqualFold(existing.Name, configured.Name) {
			return start, true, fmt.Errorf("duplicate authentication provider %q", configured.Name)
		}
	}
	changes.setAuth = true
	changes.authProvider = provider
	changes.authProviderID = configured.ID
	changes.setAuthProviders = append(changes.setAuthProviders, configured)
	changes.authProviderSet = true
	return index + 1, true, nil
}

func parseUserAuthRemovalOptions(fields []string, tokens []userOptionToken, start int, changes *userAlterations) (int, bool, error) {
	if changes == nil || start < 0 || start+1 >= len(fields) || !strings.EqualFold(fields[start], "REMOVE") {
		return start, false, nil
	}
	removeAll := strings.EqualFold(fields[start+1], "ALL")
	authIndex := start + 1
	if removeAll {
		authIndex++
	}
	if authIndex >= len(fields) || !strings.EqualFold(fields[authIndex], "AUTH") {
		return start, false, nil
	}
	authIndex++
	if authIndex < len(fields) && (strings.EqualFold(fields[authIndex], "PROVIDER") || strings.EqualFold(fields[authIndex], "PROVIDERS")) {
		authIndex++
	}
	if removeAll {
		if changes.removeAllAuth || len(changes.removeAuth) > 0 {
			return start, true, fmt.Errorf("duplicate authentication provider removal")
		}
		changes.removeAllAuth = true
	} else {
		if authIndex >= len(tokens) || !tokens[authIndex].quoted {
			return start, true, fmt.Errorf("REMOVE AUTH requires a quoted provider name")
		}
		for {
			if authIndex >= len(tokens) || !tokens[authIndex].quoted {
				return start, true, fmt.Errorf("REMOVE AUTH requires quoted provider names")
			}
			changes.removeAuth = append(changes.removeAuth, tokens[authIndex].value)
			authIndex++
			if authIndex >= len(fields) || fields[authIndex] != "," {
				break
			}
			authIndex++
		}
	}
	changes.setAuth = true
	return authIndex, true, nil
}

func extractAlterUserTagOperations(raw string) (string, []userTagOperation, error) {
	var cleaned strings.Builder
	var operations []userTagOperation
	keptThrough := 0
	for cursor := 0; cursor < len(raw); {
		start, headerEnd, kind, found := nextAlterUserOptionHeader(raw, cursor)
		if !found {
			break
		}
		if kind == "" {
			cursor = headerEnd
			continue
		}
		end, _, _, nextFound := nextAlterUserOptionHeader(raw, headerEnd)
		if !nextFound {
			end = len(raw)
		}
		expression := strings.TrimSpace(raw[headerEnd:end])
		if kind == "REMOVE ALL" {
			if expression != "" {
				return "", nil, fmt.Errorf("REMOVE ALL TAGS cannot have a value")
			}
		} else if expression == "" {
			return "", nil, fmt.Errorf("%s TAGS requires a value", kind)
		}
		cleaned.WriteString(raw[keptThrough:start])
		cleaned.WriteByte(' ')
		keptThrough = end
		operations = append(operations, userTagOperation{kind: kind, expression: expression})
		cursor = end
	}
	cleaned.WriteString(raw[keptThrough:])
	return cleaned.String(), operations, nil
}

func isTagOnlyAlterUserCommand(query string) bool {
	match := alterUserTagsRE.FindStringSubmatch(query)
	if match == nil {
		return false
	}
	cleaned, _, err := extractAlterUserTagOperations(match[2])
	return err == nil && strings.TrimSpace(cleaned) == ""
}

// nextAlterUserOptionHeader finds a top-level ALTER USER option. The empty
// kind denotes a non-tag option; tag headers carry the operation to remove
// from the ordinary option parser. Quoted and nested expressions are skipped.
func nextAlterUserOptionHeader(raw string, from int) (start, end int, kind string, found bool) {
	for index := from; index < len(raw); {
		if headerEnd, tagKind, ok := matchAlterUserTagHeader(raw, index); ok && (index == 0 || !isPrivilegePredicateWord(raw[index-1])) {
			return index, headerEnd, tagKind, true
		}
		if optionEnd, ok := matchAlterUserOrdinaryHeader(raw, index); ok && (index == 0 || !isPrivilegePredicateWord(raw[index-1])) {
			return index, optionEnd, "", true
		}
		if raw[index] == '\'' || raw[index] == '"' || raw[index] == '`' {
			quote := raw[index]
			index++
			for index < len(raw) {
				if raw[index] == quote {
					if index+1 < len(raw) && raw[index+1] == quote {
						index += 2
						continue
					}
					index++
					break
				}
				if raw[index] == '\\' && quote != '`' && index+1 < len(raw) {
					index += 2
				} else {
					index++
				}
			}
			continue
		}
		if raw[index] == '(' || raw[index] == '[' || raw[index] == '{' {
			open := raw[index]
			close := byte(')')
			if open == '[' {
				close = ']'
			} else if open == '{' {
				close = '}'
			}
			depth := 1
			index++
			for index < len(raw) && depth > 0 {
				if raw[index] == '\'' || raw[index] == '"' || raw[index] == '`' {
					quote := raw[index]
					index++
					for index < len(raw) {
						if raw[index] == quote {
							if index+1 < len(raw) && raw[index+1] == quote {
								index += 2
								continue
							}
							index++
							break
						}
						index++
					}
					continue
				}
				if raw[index] == open {
					depth++
				} else if raw[index] == close {
					depth--
				}
				index++
			}
			continue
		}
		index++
	}
	return 0, 0, "", false
}

func matchAlterUserTagHeader(raw string, start int) (int, string, bool) {
	for _, header := range []struct{ text, kind string }{
		{"REMOVE ALL TAGS", "REMOVE ALL"}, {"REMOVE ALL TAG", "REMOVE ALL"},
		{"SET TAGS", "SET"}, {"SET TAG", "SET"},
		{"ADD TAGS", "ADD"}, {"ADD TAG", "ADD"},
		{"REMOVE TAGS", "REMOVE"}, {"REMOVE TAG", "REMOVE"},
	} {
		if len(raw)-start < len(header.text) || !strings.EqualFold(raw[start:start+len(header.text)], header.text) {
			continue
		}
		end := start + len(header.text)
		if end < len(raw) && isPrivilegePredicateWord(raw[end]) {
			continue
		}
		return end, header.kind, true
	}
	return 0, "", false
}

func matchAlterUserOrdinaryHeader(raw string, start int) (int, bool) {
	for _, header := range []string{
		"SET PLAINTEXT PASSWORD", "SET ENCRYPTED PASSWORD", "SET PASSWORD", "SET AUTH",
		"SET STATUS", "SET HOME", "REMOVE HOME", "CHANGE NOT REQUIRED", "CHANGE REQUIRED",
	} {
		if len(raw)-start < len(header) || !strings.EqualFold(raw[start:start+len(header)], header) {
			continue
		}
		end := start + len(header)
		if end < len(raw) && isPrivilegePredicateWord(raw[end]) {
			continue
		}
		return end, true
	}
	return 0, false
}

func parsePasswordChangeOption(fields []string, i int) (bool, int, error) {
	if i >= len(fields) {
		return false, i, userSyntaxError("expected REQUIRED or NOT REQUIRED after CHANGE")
	}
	if strings.EqualFold(fields[i], "REQUIRED") {
		return true, i + 1, nil
	}
	if strings.EqualFold(fields[i], "NOT") && i+1 < len(fields) && strings.EqualFold(fields[i+1], "REQUIRED") {
		return false, i + 2, nil
	}
	return false, i, userSyntaxError("expected REQUIRED or NOT REQUIRED after CHANGE")
}

func (s *Server) alterUserOptions(name string, ifExists bool, changes userAlterations, params cypher.Params) (*cypher.Result, bool, error) {
	for index := range changes.tagOperations {
		if changes.tagOperations[index].kind == "REMOVE ALL" {
			continue
		}
		tags, err := evaluateUserTags(changes.tagOperations[index].expression, params)
		if err != nil {
			return nil, true, err
		}
		changes.tagOperations[index].tags = tags
	}
	if changes.homeDatabase != nil && *changes.homeDatabase != "" {
		home := *changes.homeDatabase
		if s.manager == nil {
			if !strings.EqualFold(home, "gql") {
				return nil, true, fmt.Errorf("database %q does not exist", home)
			}
		} else if _, err := s.manager.Get(home); err != nil {
			return nil, true, err
		}
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	user, ok := s.users[name]
	if !ok {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		if changes.password != nil {
			if err := validateNewPassword(*changes.password); err != nil {
				return nil, true, err
			}
		}
		return nil, true, argumentError("Failed to alter the specified user '%s': User does not exist.", name)
	}
	if err := validateUserAuthRemoval(name, user, changes); err != nil {
		return nil, true, err
	}
	if changes.password == nil && changes.changeRequired != nil && !containsAuthProvider(authProvidersForUser(user), "native") {
		return nil, true, userSyntaxError("Clause `SET PASSWORD` is mandatory for auth provider `native`.")
	}
	if changes.password != nil {
		if err := validateNewPassword(*changes.password); err != nil {
			return nil, true, err
		}
		if err := ensureUserPasswordChanges(user, *changes.password); err != nil {
			return nil, true, err
		}
	}
	before := copyUsers(s.users)
	applyUserAuthChanges(&user, changes)
	if changes.changeRequired != nil {
		user.PasswordChangeRequired = *changes.changeRequired
	}
	if changes.suspended != nil {
		user.Suspended = *changes.suspended
	}
	if changes.homeDatabase != nil {
		user.HomeDatabase = *changes.homeDatabase
	}
	for _, operation := range changes.tagOperations {
		switch operation.kind {
		case "SET":
			user.Tags = append([]string(nil), operation.tags...)
		case "ADD":
			user.Tags = appendUniqueStrings(user.Tags, operation.tags...)
		case "REMOVE":
			user.Tags = removeStrings(user.Tags, operation.tags)
		case "REMOVE ALL":
			user.Tags = nil
		}
	}
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{SystemUpdates: 1}, true, nil
}

func validateUserAuthRemoval(name string, user User, changes userAlterations) error {
	if changes.removeAllAuth && !changes.authProviderSet && changes.password == nil {
		return fmt.Errorf("ALTER USER must retain at least one authentication provider")
	}
	current := authProvidersForUser(user)
	for _, provider := range changes.removeAuth {
		if !containsAuthProvider(current, provider) {
			return fmt.Errorf("user %q does not have authentication provider %q", name, provider)
		}
	}
	remaining := removeUserAuthProviders(current, changes.removeAuth, changes.removeAllAuth)
	setProviders := changes.setAuthProviders
	if len(setProviders) == 0 && changes.authProviderSet {
		setProviders = []UserAuthProvider{{Name: changes.authProvider, ID: changes.authProviderID}}
	}
	for _, provider := range setProviders {
		remaining = upsertUserAuthProvider(remaining, provider)
	}
	if changes.password != nil {
		remaining = upsertUserAuthProvider(remaining, UserAuthProvider{Name: "native"})
	}
	if len(remaining) == 0 && (changes.removeAllAuth || len(changes.removeAuth) > 0) {
		return fmt.Errorf("ALTER USER must retain at least one authentication provider")
	}
	return nil
}

func containsAuthProvider(providers []UserAuthProvider, name string) bool {
	for _, provider := range providers {
		if strings.EqualFold(provider.Name, name) {
			return true
		}
	}
	return false
}

func applyUserAuthChanges(user *User, changes userAlterations) {
	if user == nil {
		return
	}
	providers := authProvidersForUser(*user)
	providers = removeUserAuthProviders(providers, changes.removeAuth, changes.removeAllAuth)
	if changes.password != nil {
		user.PasswordHash, user.PasswordSalt = hashPassword(*changes.password)
		user.Password = ""
		providers = upsertUserAuthProvider(providers, UserAuthProvider{Name: "native"})
	}
	setProviders := changes.setAuthProviders
	if len(setProviders) == 0 && changes.authProviderSet {
		setProviders = []UserAuthProvider{{Name: changes.authProvider, ID: changes.authProviderID}}
	}
	for _, configured := range setProviders {
		if _, isOIDC := oidcProviderNameForUserAuth(configured.Name); isOIDC {
			providers = upsertUserAuthProvider(providers, configured)
		} else if strings.EqualFold(configured.Name, "native") {
			providers = upsertUserAuthProvider(providers, UserAuthProvider{Name: "native"})
		}
	}
	if !containsAuthProvider(providers, "native") {
		user.PasswordHash, user.PasswordSalt, user.Password = "", "", ""
	}
	setUserAuthProviders(user, providers)
}

func (s *Server) createUser(replace bool, name string, ifNotExists bool, password string, changeRequired *bool, suspended bool, home string, tags []string, providers []UserAuthProvider) (*cypher.Result, bool, error) {
	if home != "" {
		if s.manager == nil {
			if !strings.EqualFold(home, "gql") {
				return nil, true, fmt.Errorf("database %q does not exist", home)
			}
		} else if _, err := s.manager.Get(home); err != nil {
			return nil, true, err
		}
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	_, exists := s.users[name]
	if exists && ifNotExists && !replace {
		return &cypher.Result{}, true, nil
	}
	if containsAuthProvider(providers, "native") {
		if err := validateNewPassword(password); err != nil {
			return nil, true, err
		}
	}
	if exists && !replace {
		return nil, true, argumentError("Failed to create the specified user '%s': User already exists.", name)
	}
	if s.users == nil {
		s.users = make(map[string]User)
	}
	var hash, salt string
	if containsAuthProvider(providers, "native") {
		var encrypted bool
		hash, salt, encrypted = splitLocalEncryptedPassword(password)
		if !encrypted {
			hash, salt = hashPassword(password)
		}
	}
	user := User{PasswordHash: hash, PasswordSalt: salt, Suspended: suspended, HomeDatabase: home, Tags: append([]string(nil), tags...)}
	setUserAuthProviders(&user, providers)
	if changeRequired != nil {
		user.PasswordChangeRequired = *changeRequired
	} else {
		// As in Neo4j, a new password must be changed unless the command says
		// otherwise.
		user.PasswordChangeRequired = containsAuthProvider(providers, "native")
	}
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	updates := 1
	if exists {
		updates = 2 // Neo4j counts the replaced user as well
	}
	return &cypher.Result{SystemUpdates: updates}, true, nil
}

func (s *Server) alterUserIdentity(name, provider, providerID string) (*cypher.Result, bool, error) {
	if _, isOIDC := oidcProviderNameForUserAuth(provider); !isOIDC {
		return nil, true, fmt.Errorf("authentication provider %q is not a supported OIDC provider reference", provider)
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	user, ok := s.users[name]
	if !ok {
		return nil, true, fmt.Errorf("user %q does not exist", name)
	}
	providers := upsertUserAuthProvider(authProvidersForUser(user), UserAuthProvider{Name: provider, ID: providerID})
	setUserAuthProviders(&user, providers)
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{SystemUpdates: 1}, true, nil
}

func ensureUserPasswordChanges(user User, newPassword string) error {
	if verifyPassword(user, newPassword) {
		return fmt.Errorf("Old password and new password cannot be the same.")
	}
	return nil
}

func (s *Server) alterUserStatus(name string, suspended bool) (*cypher.Result, bool, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	user, ok := s.users[name]
	if !ok {
		return nil, true, fmt.Errorf("user %q does not exist", name)
	}
	user.Suspended = suspended
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{SystemUpdates: 1}, true, nil
}

func (s *Server) alterUserHomeDatabase(name, home string, ifExists bool) (*cypher.Result, bool, error) {
	if home != "" {
		if s.manager == nil {
			if !strings.EqualFold(home, "gql") {
				return nil, true, fmt.Errorf("database %q does not exist", home)
			}
		} else if _, err := s.manager.Get(home); err != nil {
			return nil, true, err
		}
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	user, ok := s.users[name]
	if !ok {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("user %q does not exist", name)
	}
	user.HomeDatabase = home
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{SystemUpdates: 1}, true, nil
}

func (s *Server) showHomeDatabase(requester *connState) *cypher.Result {
	home := ""
	if requester != nil && requester.principal != "" {
		s.usersMu.RLock()
		home = s.users[requester.principal].HomeDatabase
		s.usersMu.RUnlock()
	}
	var databases *cypher.Result
	if s.manager != nil {
		if home == "" {
			home = s.manager.DefaultName()
		}
		home = s.manager.CanonicalName(home)
		databases = s.manager.ShowDatabases()
	} else if s.db != nil {
		if home == "" {
			home = "gql"
		}
		databases, _ = s.db.Query("SHOW DATABASES")
	}
	if databases == nil {
		return &cypher.Result{Columns: []string{"name", "type", "aliases", "access", "address", "role", "writer", "requestedStatus", "currentStatus", "statusMessage", "constituents"}}
	}
	out := &cypher.Result{}
	columnIndexes := make([]int, 0, len(databases.Columns))
	for index, column := range databases.Columns {
		if strings.EqualFold(column, "default") {
			continue
		}
		out.Columns = append(out.Columns, column)
		columnIndexes = append(columnIndexes, index)
	}
	constituentsIndex := -1
	for i, column := range out.Columns {
		if strings.EqualFold(column, "constituents") {
			constituentsIndex = i
			break
		}
	}
	if constituentsIndex < 0 {
		out.Columns = append(out.Columns, "constituents")
	}
	for i, values := range databases.Rows {
		if len(values) > 0 && strings.EqualFold(fmt.Sprint(values[0]), home) {
			projected := make([]any, 0, len(columnIndexes)+1)
			for _, index := range columnIndexes {
				if index < len(values) {
					projected = append(projected, values[index])
				} else {
					projected = append(projected, nil)
				}
			}
			if constituentsIndex < 0 {
				projected = append(projected, []any{})
			}
			out.Rows = append(out.Rows, projected)
			if i < len(databases.RawRows) {
				raw := databases.RawRows[i]
				rawProjected := make([]any, 0, len(columnIndexes)+1)
				for _, index := range columnIndexes {
					if index < len(raw) {
						rawProjected = append(rawProjected, raw[index])
					} else {
						rawProjected = append(rawProjected, nil)
					}
				}
				if constituentsIndex < 0 {
					rawProjected = append(rawProjected, []any{})
				}
				out.RawRows = append(out.RawRows, rawProjected)
			} else {
				out.RawRows = append(out.RawRows, projected)
			}
		}
	}
	return out
}

func (s *Server) alterCurrentUser(requester *connState, oldPassword, newPassword string) (*cypher.Result, bool, error) {
	if requester == nil || requester.principal == "" {
		return nil, true, fmt.Errorf("current user is not authenticated")
	}
	if err := validateNewPassword(newPassword); err != nil {
		return nil, true, err
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	user, ok := s.users[requester.principal]
	if !ok || !verifyPassword(user, oldPassword) {
		return nil, true, argumentError("User '%s' failed to alter their own password: Invalid principal or credentials.", requester.principal)
	}
	if verifyPassword(user, newPassword) {
		return nil, true, argumentError("User '%s' failed to alter their own password: Old password and new password cannot be the same.", requester.principal)
	}
	user.PasswordHash, user.PasswordSalt = hashPassword(newPassword)
	user.Password = ""
	user.PasswordChangeRequired = false
	s.users[requester.principal] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{SystemUpdates: 1}, true, nil
}

func (s *Server) dropUser(name string, ifExists bool) (*cypher.Result, bool, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	if _, ok := s.users[name]; !ok {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("user %q does not exist", name)
	}
	if len(s.users) == 1 {
		return nil, true, fmt.Errorf("cannot drop the last user")
	}
	delete(s.users, name)
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{SystemUpdates: 1}, true, nil
}

func (s *Server) renameUser(name, newName string, ifExists bool) (*cypher.Result, bool, error) {
	s.usersMu.Lock()
	before := copyUsers(s.users)
	user, exists := s.users[name]
	if !exists {
		s.usersMu.Unlock()
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("user %q does not exist", name)
	}
	if _, collision := s.users[newName]; collision {
		s.usersMu.Unlock()
		return nil, true, fmt.Errorf("user %q already exists", newName)
	}
	delete(s.users, name)
	s.users[newName] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		s.usersMu.Unlock()
		return nil, true, fmt.Errorf("persist renamed user: %w", err)
	}

	// Existing Bolt sessions keep their authenticated identity across a rename,
	// but subsequent authorization refreshes resolve it under the new catalog key.
	s.connectionsMu.Lock()
	for id, state := range s.connectionStates {
		if state.principal == name {
			state.principal = newName
			s.connections[id] = connectionMetadata(state)
		}
	}
	s.connectionsMu.Unlock()
	s.usersMu.Unlock()
	return &cypher.Result{SystemUpdates: 1}, true, nil
}

func (s *Server) changeUserRoles(roleSpec, userSpec string, grant bool) (*cypher.Result, bool, error) {
	roles := splitPrivilegeNames(roleSpec)
	users := splitPrivilegeNames(userSpec)
	if len(roles) == 0 || len(users) == 0 {
		return nil, true, fmt.Errorf("at least one role and user are required")
	}
	for index := range roles {
		roles[index] = strings.ToLower(roles[index])
	}
	for index := range users {
		users[index] = normalizeAdminUser(users[index])
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	for _, role := range roles {
		canonical := strings.ToLower(role)
		if canonical == "public" {
			return nil, true, fmt.Errorf("the PUBLIC role is implicit and cannot be assigned or revoked")
		}
		if !builtinRole(canonical) {
			if _, exists := s.rolePrivileges[canonical]; !exists {
				return nil, true, fmt.Errorf("role %q does not exist", role)
			}
		}
	}
	for _, name := range users {
		if _, exists := s.users[name]; !exists {
			return nil, true, fmt.Errorf("user %q does not exist", name)
		}
	}
	before := copyUsers(s.users)
	for _, name := range users {
		user := s.users[name]
		if grant {
			for _, role := range roles {
				canonical := strings.ToLower(role)
				user.Roles = appendUniqueRoleNames(user.Roles, canonical)
			}
		} else {
			filtered := user.Roles[:0]
			for _, existing := range user.Roles {
				remove := false
				for _, role := range roles {
					if strings.EqualFold(existing, role) {
						remove = true
						break
					}
				}
				if !remove {
					filtered = append(filtered, existing)
				}
			}
			user.Roles = filtered
		}
		s.users[name] = user
	}
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func builtinRole(role string) bool {
	switch strings.ToLower(role) {
	case "reader", "editor", "publisher", "architect", "admin", "writer":
		return true
	default:
		return false
	}
}

func builtinRolePrivileges(role string) []Privilege {
	graphPrivilege := func(action string) Privilege {
		return Privilege{Effect: "GRANT", Action: action, Scope: "GRAPH", Graph: "*"}
	}
	databasePrivilege := func(action string) Privilege {
		return Privilege{Effect: "GRANT", Action: action, Scope: "DATABASE", Graph: "*"}
	}
	matchPrivilege := func(entity string) Privilege {
		return Privilege{Effect: "GRANT", Action: "MATCH", Scope: "GRAPH", Graph: "*", EntityKind: entity, Elements: []string{"*"}, Properties: []string{"*"}}
	}
	writePrivileges := func() []Privilege {
		return []Privilege{
			{Effect: "GRANT", Action: "WRITE", Scope: "GRAPH", Graph: "*", EntityKind: "NODE", Elements: []string{"*"}},
			{Effect: "GRANT", Action: "WRITE", Scope: "GRAPH", Graph: "*", EntityKind: "RELATIONSHIP", Elements: []string{"*"}},
		}
	}
	common := []Privilege{
		databasePrivilege("ACCESS"),
		matchPrivilege("NODE"),
		matchPrivilege("RELATIONSHIP"),
		databasePrivilege("SHOW CONSTRAINT"),
		databasePrivilege("SHOW INDEX"),
	}
	switch strings.ToLower(role) {
	case "reader":
		return common
	case "writer":
		return append([]Privilege{databasePrivilege("ACCESS"), graphPrivilege("MATCH")}, writePrivileges()...)
	case "editor":
		return append(common, writePrivileges()...)
	case "publisher":
		return append(append(common, writePrivileges()...), databasePrivilege("NAME MANAGEMENT"))
	case "architect":
		return append(append(common, writePrivileges()...), databasePrivilege("NAME MANAGEMENT"), databasePrivilege("INDEX MANAGEMENT"), databasePrivilege("CONSTRAINT MANAGEMENT"))
	case "admin":
		privileges := []Privilege{
			databasePrivilege("ACCESS"),
			databasePrivilege("CONSTRAINT MANAGEMENT"),
			databasePrivilege("INDEX MANAGEMENT"),
			matchPrivilege("NODE"),
			matchPrivilege("RELATIONSHIP"),
			databasePrivilege("NAME MANAGEMENT"),
			databasePrivilege("SHOW CONSTRAINT"),
			databasePrivilege("SHOW INDEX"),
			databasePrivilege("START"),
			databasePrivilege("STOP"),
			{Effect: "GRANT", Action: "TRANSACTION MANAGEMENT", Scope: "DATABASE", Graph: "*", Users: []string{"*"}},
			{Effect: "GRANT", Action: "LOAD", Scope: "FILE", Graph: "ALL DATA"},
			{Effect: "GRANT", Action: "ALL DBMS PRIVILEGES", Scope: "DBMS"},
		}
		return append(privileges, writePrivileges()...)
	default:
		return nil
	}
}

func (s *Server) createRole(name string, ifNotExists bool) (*cypher.Result, bool, error) {
	return s.createRoleMode(name, ifNotExists, false)
}

func (s *Server) createRoleMode(name string, ifNotExists, immutable bool) (*cypher.Result, bool, error) {
	return s.createRoleFrom(name, ifNotExists, immutable, "")
}

func (s *Server) createRoleFrom(name string, ifNotExists, immutable bool, sourceName string) (*cypher.Result, bool, error) {
	return s.createRoleWithMode(name, ifNotExists, immutable, sourceName, false)
}

func (s *Server) replaceRole(name string, immutable bool, sourceName string) (*cypher.Result, bool, error) {
	return s.createRoleWithMode(name, false, immutable, sourceName, true)
}

func (s *Server) createRoleWithMode(name string, ifNotExists, immutable bool, sourceName string, replace bool) (*cypher.Result, bool, error) {
	canonical := strings.ToLower(strings.TrimSpace(name))
	source := strings.ToLower(strings.TrimSpace(sourceName))
	if builtinRole(canonical) || canonical == "public" {
		return nil, true, fmt.Errorf("role %q already exists", name)
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if s.rolePrivileges == nil {
		s.rolePrivileges = map[string][]Privilege{}
	}
	if _, exists := s.rolePrivileges[canonical]; exists {
		if !replace {
			if ifNotExists {
				return &cypher.Result{}, true, nil
			}
			return nil, true, fmt.Errorf("role %q already exists", name)
		}
		if s.immutableRoles[canonical] {
			return nil, true, fmt.Errorf("cannot replace immutable role %q", name)
		}
		for username, user := range s.users {
			for _, role := range user.Roles {
				if strings.EqualFold(role, canonical) {
					return nil, true, fmt.Errorf("cannot replace role %q while it is assigned to user %q", name, username)
				}
			}
		}
		for ruleName, rule := range s.authRules {
			for _, role := range rule.Roles {
				if strings.EqualFold(role, canonical) {
					return nil, true, fmt.Errorf("cannot replace role %q while it is assigned to auth rule %q", name, ruleName)
				}
			}
		}
	}
	var copied []Privilege
	if source != "" {
		if builtinRole(source) {
			copied = builtinRolePrivileges(source)
		} else if sourcePrivileges, exists := s.rolePrivileges[source]; exists {
			copied = cloneRolePrivileges(map[string][]Privilege{source: sourcePrivileges})[source]
		} else {
			return nil, true, fmt.Errorf("source role %q does not exist", sourceName)
		}
	}
	before := copyRolePrivileges(s.rolePrivileges)
	beforeImmutable := make(map[string]bool, len(s.immutableRoles))
	for role, value := range s.immutableRoles {
		beforeImmutable[role] = value
	}
	s.rolePrivileges[canonical] = copied
	if immutable {
		if s.immutableRoles == nil {
			s.immutableRoles = map[string]bool{}
		}
		s.immutableRoles[canonical] = true
	}
	if err := s.persistUsersLocked(); err != nil {
		s.rolePrivileges = before
		s.immutableRoles = beforeImmutable
		return nil, true, fmt.Errorf("persist role catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func (s *Server) dropRole(name string, ifExists bool) (*cypher.Result, bool, error) {
	canonical := strings.ToLower(strings.TrimSpace(name))
	if builtinRole(canonical) || canonical == "public" {
		return nil, true, fmt.Errorf("cannot drop built-in role %q", name)
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if s.immutableRoles[strings.ToLower(canonical)] {
		return nil, true, fmt.Errorf("cannot drop immutable role %q", name)
	}
	if _, exists := s.rolePrivileges[canonical]; !exists {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("role %q does not exist", name)
	}
	for username, user := range s.users {
		for _, role := range user.Roles {
			if strings.EqualFold(role, canonical) {
				return nil, true, fmt.Errorf("role %q is assigned to user %q", name, username)
			}
		}
	}
	for ruleName, rule := range s.authRules {
		for _, role := range rule.Roles {
			if strings.EqualFold(role, canonical) {
				return nil, true, fmt.Errorf("role %q is assigned to auth rule %q", name, ruleName)
			}
		}
	}
	before := copyRolePrivileges(s.rolePrivileges)
	beforeImmutable := make(map[string]bool, len(s.immutableRoles))
	for role, value := range s.immutableRoles {
		beforeImmutable[role] = value
	}
	delete(s.rolePrivileges, canonical)
	delete(s.immutableRoles, canonical)
	if err := s.persistUsersLocked(); err != nil {
		s.rolePrivileges = before
		s.immutableRoles = beforeImmutable
		return nil, true, fmt.Errorf("persist role catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func (s *Server) renameRole(oldName, newName string, ifExists bool) (*cypher.Result, bool, error) {
	oldRole := strings.ToLower(strings.TrimSpace(oldName))
	newRole := strings.ToLower(strings.TrimSpace(newName))
	if builtinRole(oldRole) || strings.EqualFold(oldRole, "public") {
		return nil, true, fmt.Errorf("cannot rename built-in role %q", oldName)
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if _, exists := s.rolePrivileges[oldRole]; !exists {
		if ifExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("role %q does not exist", oldName)
	}
	if s.immutableRoles[oldRole] {
		return nil, true, fmt.Errorf("cannot rename immutable role %q", oldName)
	}
	if builtinRole(newRole) || strings.EqualFold(newRole, "public") {
		return nil, true, fmt.Errorf("role %q already exists", newName)
	}
	if _, exists := s.rolePrivileges[newRole]; exists {
		return nil, true, fmt.Errorf("role %q already exists", newName)
	}
	if oldRole == newRole {
		return &cypher.Result{}, true, nil
	}
	beforePrivileges := copyRolePrivileges(s.rolePrivileges)
	beforeUsers := copyUsers(s.users)
	beforeAuthRules := make(map[string]AuthRule, len(s.authRules))
	for name, rule := range s.authRules {
		rule.Roles = append([]string(nil), rule.Roles...)
		beforeAuthRules[name] = rule
	}
	beforeImmutable := make(map[string]bool, len(s.immutableRoles))
	for role, immutable := range s.immutableRoles {
		beforeImmutable[role] = immutable
	}
	s.rolePrivileges[newRole] = s.rolePrivileges[oldRole]
	delete(s.rolePrivileges, oldRole)
	for username, user := range s.users {
		for i, role := range user.Roles {
			if strings.EqualFold(role, oldRole) {
				user.Roles[i] = newRole
			}
		}
		s.users[username] = user
	}
	for ruleName, rule := range s.authRules {
		for i, role := range rule.Roles {
			if strings.EqualFold(role, oldRole) {
				rule.Roles[i] = newRole
			}
		}
		s.authRules[ruleName] = rule
	}
	if err := s.persistUsersLocked(); err != nil {
		s.rolePrivileges = beforePrivileges
		s.users = beforeUsers
		s.authRules = beforeAuthRules
		s.immutableRoles = beforeImmutable
		return nil, true, fmt.Errorf("persist role rename: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func copyRolePrivileges(source map[string][]Privilege) map[string][]Privilege {
	copy := make(map[string][]Privilege, len(source))
	for role, privileges := range source {
		copy[role] = append([]Privilege(nil), privileges...)
		for i := range copy[role] {
			copy[role][i].Elements = append([]string(nil), privileges[i].Elements...)
			copy[role][i].Properties = append([]string(nil), privileges[i].Properties...)
			copy[role][i].Users = append([]string(nil), privileges[i].Users...)
		}
	}
	return copy
}

func (s *Server) terminateTransactions(spec string, requester *connState, params cypher.Params) (*cypher.Result, bool, error) {
	ids, err := transactionIDs(spec, params)
	if err != nil {
		return nil, true, err
	}
	result := &cypher.Result{Columns: []string{"transactionId", "username", "message"}}
	for _, id := range ids {
		connectionID := id
		if marker := strings.Index(connectionID, "-transaction-"); marker >= 0 {
			connectionID = connectionID[marker+len("-transaction-"):]
		}
		s.connectionsMu.RLock()
		state := s.connectionStates[connectionID]
		s.connectionsMu.RUnlock()
		var username any
		message := "Transaction not found."
		if state != nil && requester != nil && !s.transactionPrivilegeAllows(requester, state.database, state.principal, "TERMINATE TRANSACTION") {
			// Match Neo4j's non-disclosure behavior: a transaction outside the
			// caller's selector scope is indistinguishable from an unknown ID.
			state = nil
		}
		if state != nil && state.txOpen.Load() {
			username = state.principal
			state.terminated.Store(true)
			if remoteTransaction := state.remoteTxCancel.Load(); remoteTransaction != nil {
				remoteTransaction.transaction.CancelQuery()
			}
			message = "Transaction terminated."
		}
		if state != nil {
			if cancel := state.queryCancel.Load(); cancel != nil {
				cancel.Store(true)
				username = state.principal
				message = "Transaction terminated."
			}
		}
		if requester != nil && state == requester && username == nil {
			username = requester.principal
		}
		row := []any{id, username, message}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result, true, nil
}

func (s *Server) showAuthorizedTransactions(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	database, err := s.selectedDB(requester)
	if err != nil && s.manager != nil && s.manager.IsRemoteAlias(requester.database) {
		database, err = s.manager.Get(s.manager.DefaultName())
	}
	if err != nil {
		return nil, true, err
	}
	ids, suffix, hasSelector, err := db.ResolveShowTransactionSelector(query, params)
	if err != nil {
		return nil, true, err
	}
	baseParams := params
	if hasSelector {
		baseParams = make(cypher.Params, len(params)+2)
		for key, value := range params {
			baseParams[key] = value
		}
		baseParams["__gql.transactionIDs"] = ids
		baseParams["__gql.transactionIDsSpecified"] = true
	}
	baseQuery := "SHOW TRANSACTIONS YIELD *"
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(query, ";")), "SHOW TRANSACTIONS") && !hasSelector {
		baseQuery = "SHOW TRANSACTIONS"
	} else if hasSelector && suffix == "" {
		baseQuery = "SHOW TRANSACTIONS"
	}
	base, err := database.QueryParams(baseQuery, baseParams)
	if err != nil {
		return nil, true, err
	}
	usernameColumn, databaseColumn := -1, -1
	for i, column := range base.Columns {
		if column == "username" {
			usernameColumn = i
		}
		if column == "database" {
			databaseColumn = i
		}
	}
	if usernameColumn >= 0 {
		rows := make([][]any, 0, len(base.Rows))
		rawRows := make([][]any, 0, len(base.RawRows))
		for i, row := range base.Rows {
			if usernameColumn >= len(row) {
				continue
			}
			username, _ := row[usernameColumn].(string)
			dbName := requester.database
			if databaseColumn >= 0 && databaseColumn < len(row) {
				if value, ok := row[databaseColumn].(string); ok {
					dbName = value
				}
			}
			if !s.transactionPrivilegeAllows(requester, dbName, username, "SHOW TRANSACTION") {
				continue
			}
			rows = append(rows, row)
			if i < len(base.RawRows) {
				rawRows = append(rawRows, base.RawRows[i])
			}
		}
		base.Rows, base.RawRows = rows, rawRows
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimSuffix(query, ";")), "SHOW TRANSACTIONS") {
		return base, true, nil
	}
	if hasSelector {
		if suffix == "" {
			return base, true, nil
		}
		query = "SHOW TRANSACTIONS " + suffix
	}
	return database.ShowAdminPipelineWithCypher(query, "SHOW TRANSACTIONS YIELD ", base, params)
}

func (s *Server) transactionPrivilegeAllows(requester *connState, database, username, action string) bool {
	if requester == nil || !s.authEnabled() {
		return true
	}
	// Neo4j lets users inspect and terminate their own transactions regardless
	// of database/user selectors on administrative transaction privileges.
	if strings.EqualFold(strings.TrimSpace(requester.principal), strings.TrimSpace(username)) {
		return true
	}
	database = strings.TrimSpace(database)
	if database == "" {
		database = "gql"
	}
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	homeGraph := "gql"
	if s.manager != nil {
		homeGraph = s.manager.DefaultName()
	}
	if user, ok := s.users[strings.ToLower(requester.principal)]; ok && user.HomeDatabase != "" {
		homeGraph = user.HomeDatabase
	}
	if s.manager != nil {
		homeGraph = s.manager.CanonicalName(homeGraph)
		database = s.manager.CanonicalName(database)
	}
	var granted, denied bool
	roles := append([]string(nil), requester.roles...)
	hasPublic := false
	for _, role := range roles {
		hasPublic = hasPublic || strings.EqualFold(role, "public")
	}
	if !hasPublic {
		roles = append(roles, "public")
	}
	for _, role := range roles {
		privileges, configured := s.rolePrivileges[strings.ToLower(role)]
		if strings.EqualFold(role, "public") && !configured {
			privileges = defaultPublicPrivileges()
		} else if builtinRole(role) {
			privileges = append(builtinRolePrivileges(role), privileges...)
		}
		for _, privilege := range privileges {
			if privilege.Scope != "DATABASE" || !privilegeGraphCoversForHome(privilege.Graph, database, homeGraph) || !privilegeActionCovers(privilege.Action, action) {
				continue
			}
			if len(privilege.Users) > 0 && !nameListCovers(privilege.Users, username) {
				continue
			}
			if privilege.Effect == "DENY" {
				denied = true
			} else if privilege.Effect == "GRANT" {
				granted = true
			}
		}
	}
	return granted && !denied
}

func transactionIDs(spec string, params cypher.Params) ([]string, error) {
	spec = strings.TrimSpace(spec)
	if strings.HasPrefix(spec, "$") {
		value, ok := params[strings.TrimSpace(strings.TrimPrefix(spec, "$"))]
		if !ok {
			return nil, fmt.Errorf("parameter %s not supplied", spec)
		}
		switch value := value.(type) {
		case string:
			return []string{value}, nil
		case []any:
			ids := make([]string, 0, len(value))
			for _, item := range value {
				id, ok := item.(string)
				if !ok || id == "" {
					return nil, fmt.Errorf("transaction IDs must be strings")
				}
				ids = append(ids, id)
			}
			return ids, nil
		default:
			return nil, fmt.Errorf("transaction IDs must be strings or a list of strings")
		}
	}
	parts := strings.Split(strings.TrimSpace(strings.TrimSuffix(spec, ";")), ",")
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if len(part) < 2 || (part[0] != '\'' && part[0] != '"') || part[len(part)-1] != part[0] {
			return nil, fmt.Errorf("transaction IDs must be quoted strings")
		}
		id := part[1 : len(part)-1]
		if id == "" {
			return nil, fmt.Errorf("transaction ID cannot be empty")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// stream emits result rows for the pending result in blocks: up to n rows when n>=0 (PULL_N), or all remaining rows when
// n<0 (PULL_ALL). A terminal SUCCESS marking the end of the result is emitted only once the last row has been sent, so a
// multi-pull stream keeps blocking until fully consumed. This bounds server-side buffering to what each pull requests.
