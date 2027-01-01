package boltserver

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cloudstorage"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"reflect"
	"regexp"
	"sort"
)

const privilegeQuotedName = `(?:\x60(?:[^\x60]|\x60\x60)+\x60|[A-Za-z_*][A-Za-z0-9_*?-]*)(?:\.(?:\x60(?:[^\x60]|\x60\x60)+\x60|[A-Za-z_*][A-Za-z0-9_*?-]*))*`

var (
	showSettingsRE             = regexp.MustCompile(`(?is)^\s*SHOW\s+SETTINGS?\b`)
	showFunctionsExecutableRE  = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?FUNCTIONS?\s+EXECUTABLE(?:\s+BY\s+(CURRENT\s+USER|[A-Za-z_][A-Za-z0-9_]*|\x60(?:\x60\x60|[^\x60])+\x60))?(?:\s*\bYIELD\b.*)?\s*;?\s*$`)
	showProceduresExecutableRE = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?PROCEDURES?\s+EXECUTABLE(?:\s+BY\s+(CURRENT\s+USER|[A-Za-z_][A-Za-z0-9_]*|\x60(?:\x60\x60|[^\x60])+\x60))?(?:\s*\bYIELD\b.*)?\s*;?\s*$`)
	showFunctionsRE            = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?FUNCTIONS?(?:\s+YIELD\b.*|\s+WHERE\b.*)?\s*;?\s*$`)
	showProceduresRE           = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?PROCEDURES?(?:\s+YIELD\b.*|\s+WHERE\b.*)?\s*;?\s*$`)
	adminQueryRE               = regexp.MustCompile(`(?is)^\s*(?:SHOW\s+(?:(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?FUNCTIONS?\s+EXECUTABLE|(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?PROCEDURES?\s+EXECUTABLE|SUPPORTED\s+PRIVILEGES?|AUTH\s+RULES?|DEFAULT\s+DATABASE|DATABASES?|HOME\s+DATABASE|ALIAS(?:ES)?|FUNCTIONS?|PROCEDURES|TRANSACTIONS|CURRENT\s+USER|USERS|USER[S]?\s+(?:[A-Za-z_][A-Za-z0-9_]*\s+)?PRIVILEGES?|ROLES|PRIVILEGES|SERVERS|SETTINGS?|INDEXES|(?:RANGE|TEXT|POINT|LOOKUP|FULLTEXT|VECTOR)\s+INDEXES|CONSTRAINTS|CURRENT\s+GRAPH\s+TYPE)|(?:CREATE|ALTER|DROP|RENAME)\s+AUTH\s+RULE|RENAME\s+(?:ROLE|USER)|ALTER\s+CURRENT\s+GRAPH\s+TYPE|CREATE\s+OR\s+REPLACE\s+(?:(?:IMMUTABLE\s+)?ROLE|ALIAS|USER)|CREATE\s+IMMUTABLE\s+ROLE|(?:CREATE|DROP|ALTER)\s+(?:ALIAS|(?:RANGE|TEXT|POINT|LOOKUP)\s+INDEX|INDEX|CONSTRAINT|FULLTEXT\s+INDEX|VECTOR\s+INDEX|USER|ROLE)|ALTER\s+USERS\b|ALTER\s+USER\b|(?:GRANT|DENY|REVOKE)\s+)`)
	showIndexQueryRE           = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|FULLTEXT|LOOKUP|POINT|RANGE|TEXT|VECTOR)\s+)?INDEX(?:ES)?\b`)
	showConstraintQueryRE      = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:ALL|NODE(?:\s+PROPERTY)?\s+UNIQUE(?:NESS)?|REL(?:ATIONSHIP)?\s+(?:PROPERTY\s+)?UNIQUE(?:NESS)?|(?:PROPERTY\s+)?UNIQUE(?:NESS)?|NODE(?:\s+PROPERTY)?\s+EXIST(?:ENCE)?|REL(?:ATIONSHIP)?(?:\s+PROPERTY)?\s+EXIST(?:ENCE)?|(?:PROPERTY\s+)?EXIST(?:ENCE)?|NODE\s+PROPERTY\s+TYPE|REL(?:ATIONSHIP)?\s+PROPERTY\s+TYPE|PROPERTY\s+TYPE|NODE\s+KEY|REL(?:ATIONSHIP)?\s+KEY|KEY)\s+)?CONSTRAINTS?\b`)
	showServersRE              = regexp.MustCompile(`(?is)^\s*SHOW\s+SERVERS?\b`)
	showServerSingularRE       = regexp.MustCompile(`(?is)^(\s*SHOW\s+)SERVER(\s|;|$)`)
	showServersWhereRE         = regexp.MustCompile(`(?is)^\s*SHOW\s+SERVERS\s+WHERE\s+(.+?)\s*;?\s*$`)
)

// hasRole reports whether the user has a built-in role, or one that includes
// it. A built-in role that somebody has changed counts only by its privileges.
func (s *Server) hasRole(cs *connState, wanted string) bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	for _, role := range cs.roles {
		if s.changedRoles[role] {
			continue
		}
		if wanted == "writer" && role == "writer" {
			return true
		}
		if role == "writer" {
			continue
		}
		rank := func(name string) int {
			switch {
			case name == "admin":
				return 5
			case name == "architect":
				return 4
			case name == "publisher":
				return 3
			case name == "editor":
				return 2
			case name == "reader":
				return 1
			default:
				return 0
			}
		}
		if (wanted == "writer" && rank(role) >= 2) || (wanted != "writer" && rank(role) >= rank(wanted)) {
			return true
		}
	}
	return false
}

func (s *Server) authorizeQuery(cs *connState, query string) error {
	return s.authorizeQueryWithParams(cs, query, nil)
}

func (s *Server) authorizeQueryWithParams(cs *connState, query string, params cypher.Params) error {
	// A server without an auth map is the historical embedded/unauthenticated
	// mode and intentionally keeps its previous behavior.
	if !s.restricts(cs) {
		return nil
	}
	var commentErr error
	query, commentErr = cypher.StripComments(query)
	if commentErr != nil {
		return commentErr
	}
	query = showServerSingularRE.ReplaceAllString(query, `${1}SERVERS${2}`)
	userFunctionSource := query
	_, adminQuery, _ := cypher.SplitPrefix(query) // the execution reports a wrong prefix
	adminQuery = strings.TrimSpace(adminQuery)
	// Always create a server-owned parameter map so protocol-only policy hooks
	// (including database-name visibility) are installed even when the client
	// supplied no query parameters.
	if params == nil {
		params = cypher.Params{}
	}
	if _, ok := params[cypher.EntityPropertyWriteTrackerParam].(*cypher.EntityPropertyWriteTracker); !ok {
		params[cypher.EntityPropertyWriteTrackerParam] = cypher.NewEntityPropertyWriteTracker()
	}
	adminPrivilegeAuthorized := false
	showAdminContinuation := false
	userCommand, userCommandErr := cypher.ParseUserCommand(adminQuery)
	roleCommand, roleCommandErr := cypher.ParseRoleCommand(adminQuery)
	privilegeCommand, privilegeCommandErr := cypher.ParsePrivilegeCommand(adminQuery)
	authRuleCommand, authRuleCommandErr := cypher.ParseAuthRuleCommand(adminQuery)
	databaseCommand, databaseCommandErr := cypher.ParseDatabaseCommand(adminQuery)
	serverCommand, serverCommandErr := cypher.ParseServerCommand(adminQuery)
	if user, ok := s.sessionUser(cs); ok {
		// Roles are mutable through GRANT/REVOKE ROLE. Refresh the connection
		// snapshot before every authorization decision so an already-open Bolt
		// session observes revocations and grants without reconnecting.
		cs.roles = append(cs.roles[:0], user.Roles...)
		if user.Suspended {
			return fmt.Errorf("user is suspended")
		}
		if user.PasswordChangeRequired && (userCommand == nil || userCommand.Verb != "ALTER CURRENT") {
			return fmt.Errorf("password change required")
		}
	}
	params[cypher.SchemaAuthorizerParam] = cypher.SchemaAuthorizer(func(database, action string) error {
		return s.authorizeSchemaChange(cs, database, action)
	})
	if command, ok := db.SchemaCommandText(query); ok {
		adminQuery = command
	}
	if cypher.IsCombinedShow(query) {
		adminQuery, showAdminContinuation = "", true // authorizeProcedureCalls checks each command
	}
	if parts := db.ShowUnionParts(adminQuery); parts != nil {
		for _, part := range parts {
			if err := s.authorizeQueryWithParams(cs, part, params); err != nil {
				return err
			}
		}
		return nil
	}
	adminQuery = cypher.CanonicalShowCommand(adminQuery, "")
	if err := cmp.Or(userCommandErr, roleCommandErr, privilegeCommandErr, authRuleCommandErr, databaseCommandErr, serverCommandErr); err != nil {
		return err
	}
	show, err := cypher.ParseShowAccess(adminQuery)
	if err != nil {
		return err
	}
	if show != nil && show.Table == "CURRENT USER" {
		if err := validateShowCurrentUserPipeline(adminQuery); err != nil {
			return err
		}
	}
	if show != nil || userCommand != nil || roleCommand != nil || privilegeCommand != nil || authRuleCommand != nil || databaseCommand != nil || serverCommand != nil || adminQueryRE.MatchString(adminQuery) || showIndexQueryRE.MatchString(adminQuery) || showConstraintQueryRE.MatchString(adminQuery) {
		if requirement, ok := adminPrivilegeRequirement(adminQuery); ok || show != nil || userCommand != nil || roleCommand != nil || privilegeCommand != nil || authRuleCommand != nil || databaseCommand != nil {
			requirements := []privilegeRequirement{requirement}
			if show != nil {
				requirements = showAccessRequirements(cs, show, params)
			}
			if userCommand != nil {
				requirements = userCommandRequirements(userCommand)
			}
			if roleCommand != nil {
				requirements = roleCommandRequirements(roleCommand)
			}
			if authRuleCommand != nil {
				requirements = authRuleCommandRequirements(authRuleCommand)
			}
			if databaseCommand != nil {
				requirements = databaseCommandRequirements(databaseCommand, params, s.manager)
			}
			upper := strings.ToUpper(strings.TrimSpace(adminQuery))
			if strings.HasPrefix(upper, "SHOW TRANSACTIONS") {
				// Transaction visibility is enforced per row below. Every user may
				// inspect their own transactions without a SHOW TRANSACTION grant;
				// transactions owned by other users remain privilege-filtered.
				requirements = nil
			}
			if strings.HasPrefix(upper, "CREATE OR REPLACE ALIAS ") {
				requirements = append(requirements, privilegeRequirement{Scope: "DBMS", Action: "DROP ALIAS"})
			}
			if showSettingsRE.MatchString(adminQuery) {
				// Setting globs are enforced on each SHOW SETTINGS result row so
				// partial grants and DENY exceptions redact only matching names.
				// Still require at least one positive SHOW SETTING grant.
				grantRequirement := privilegeRequirement{Scope: "DBMS", Action: "SHOW SETTING"}
				granted, _ := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", grantRequirement)
				if !granted {
					return fmt.Errorf("administrative query requires privilege SHOW SETTING on DBMS")
				}
				requirements = nil
			}
			if strings.HasPrefix(upper, "ALTER CURRENT GRAPH TYPE") {
				needsNameManagement := true // fail closed if the selected database is unavailable
				needsDropConstraint := true // fail closed if the current graph type cannot be inspected
				if selected, err := s.selectedDB(cs); err == nil {
					if required, tokenErr := selected.GraphTypeRequiresNameManagement(adminQuery, params); tokenErr == nil {
						needsNameManagement = required
					}
					if required, privilegeErr := selected.GraphTypeRequiresDropConstraint(adminQuery, params); privilegeErr == nil {
						needsDropConstraint = required
					}
				}
				requirements = graphTypeAdminPrivilegeRequirements(adminQuery, needsNameManagement, needsDropConstraint)
			}
			restrictLocalAliasManagementInheritance(requirements, adminQuery, params, s.manager)
			for _, req := range requirements {
				if req.Action == "SHOW DATABASE" {
					// Everybody sees some databases. Only DENY SHOW DATABASE
					// itself forbids the command, as Neo4j has no such privilege.
					if s.deniesItself(cs.roles, req.Action) {
						return fmt.Errorf("administrative query requires privilege %s on %s", req.Action, req.Scope)
					}
					continue
				}
				database := strings.TrimSpace(cs.database)
				if req.Element != "" && req.Element != "*" {
					database = req.Element
				}
				if database == "" {
					database = cypher.DefaultDatabaseName
				}
				granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database, req)
				if req.Scope == "DATABASE" && databaseManagementPrivilegeCanBeDBMSScoped(req.Action) {
					dbmsRequirement := req
					dbmsRequirement.Scope = "DBMS"
					globalGranted, globalDenied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", dbmsRequirement)
					granted = granted || globalGranted
					denied = denied || globalDenied
				}
				if denied || !granted {
					return fmt.Errorf("administrative query requires privilege %s on %s", req.Action, req.Scope)
				}
			}
			// SHOW table pipelines parse WHERE/YIELD expressions after the
			// administration command has been authorized. Inspect user-defined
			// function calls here as well: the full SHOW statement is dispatched
			// by the admin adapter and is not parsed by the ordinary query path.
			if err := s.authorizeUserFunctionCalls(cs, adminQuery, params); err != nil {
				return err
			}
			if showSettingsRE.MatchString(adminQuery) {
				if err := s.authorizeShowSettingsProcedureCalls(cs, adminQuery); err != nil {
					return err
				}
			}
			// SHOW CURRENT GRAPH TYPE is dispatched as an administrative source,
			// but a YIELD continuation can contain ordinary graph reads/writes.
			// Parse that suffix below so graph privilege checks (especially DENY)
			// apply to it as they do to a standalone Cypher query.
			adminPrivilegeAuthorized = true
			if showQuery, ok := showContinuation(adminQuery); ok {
				query = showQuery
				adminPrivilegeAuthorized = false
				showAdminContinuation = true
			}
		} else if showFunctionsRE.MatchString(adminQuery) || showProceduresRE.MatchString(adminQuery) {
			// Listing the function/procedure catalog is available to any user with access
			// to the selected database; it is not an admin-only command in Neo4j.
			// Keep database ACCESS enforcement even though the SHOW source itself
			// is dispatched by the administrative query adapter.
			database := strings.TrimSpace(cs.database)
			if database == "" {
				database = cypher.DefaultDatabaseName
			}
			if s.manager != nil {
				database = s.manager.CanonicalName(database)
			}
			granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
				privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
			if denied || !granted {
				return s.databaseAccessDenied(cs, database)
			}
			adminPrivilegeAuthorized = true
			if showQuery, ok := showContinuation(adminQuery); ok {
				query = showQuery
				adminPrivilegeAuthorized = false
				showAdminContinuation = true
			}
		} else if showFunctionsExecutableRE.MatchString(adminQuery) || showProceduresExecutableRE.MatchString(adminQuery) {
			// Current-user executable catalog views are self-service commands,
			// but still flow through the continuation checks below.
			adminPrivilegeAuthorized = true
			if showQuery, ok := showContinuation(adminQuery); ok {
				query = showQuery
				adminPrivilegeAuthorized = false
				showAdminContinuation = true
			}
		} else {
			granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "", privilegeRequirement{Scope: "DBMS", Action: "ALL DBMS PRIVILEGES"})
			if !s.hasRole(cs, "admin") && (denied || !granted) {
				return fmt.Errorf("administrative query requires admin role")
			}
			adminPrivilegeAuthorized = true
		}
	}
	if adminQuery != "" && (showFunctionsExecutableRE.MatchString(query) || showProceduresExecutableRE.MatchString(query)) {
		// These commands are dispatched to their catalogs after administrative
		// authorization; they are not graph-reading Cypher queries.
		return nil
	}
	parsed, err := cypher.Parse(query)
	if err != nil {
		return nil // preserve the parser's normal Bolt error classification
	}
	if s.manager != nil {
		if parts, err := s.manager.UnionParts(s.sessionDatabaseName(cs), parsed, params); err != nil {
			return err
		} else if parts != nil {
			return s.authorizeUnionParts(cs, parsed, parts, params)
		}
	}
	if !adminPrivilegeAuthorized && !(showAdminContinuation && readsNoGraph(parsed, "WITH", "WHERE", "UNWIND")) {
		database := strings.TrimSpace(cs.database)
		if database == "" {
			database = cypher.DefaultDatabaseName
		}
		if useDatabase, selected, useErr := cypher.ResolveUseDatabase(parsed, params); useErr != nil {
			return useErr
		} else if selected {
			database = useDatabase
		}
		requestedDatabase := database
		if s.manager != nil {
			database = s.manager.CanonicalName(database)
		}
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
			privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
		if denied || !granted {
			if strings.EqualFold(database, "system") {
				if err := cypher.SubqueryOnSystem(parsed); err != nil {
					return err
				}
			}
			return s.databaseAccessDenied(cs, requestedDatabase)
		}
	}
	if err := s.authorizeProcedureCalls(cs, parsed, params); err != nil {
		return err
	}
	if err := s.authorizeUserFunctionCalls(cs, userFunctionSource, params); err != nil {
		return err
	}
	params[cypher.LoadCSVAuthorizerParam] = cypher.LoadCSVAuthorizer(func(source string) (cypher.LoadCSVAccess, error) {
		return s.authorizeLoadCSVSource(cs, source)
	})
	graphName := strings.TrimSpace(cs.database)
	if graphName == "" {
		graphName = cypher.DefaultDatabaseName
	}
	if useName, selected, err := cypher.ResolveUseDatabase(parsed, params); err == nil && selected {
		graphName = useName
	}
	if s.manager != nil {
		graphName = s.manager.CanonicalName(graphName)
	}
	if err := s.setAccessFilters(cs, graphName, params); err != nil {
		return err
	}
	params[cypher.DatabaseNameVisibilityParam] = cypher.DatabaseNameVisibility(func(database string) bool {
		return s.databaseNameVisibleTo(cs, database)
	})
	if queryHasWriteOutsideRoutedSubqueries(parsed) && !s.mayStartWrite(cs, graphName) && !isStandaloneServerManagementCall(parsed) && !needsNoGraph(cs, parsed, params) {
		return errMayNotWrite
	}
	return nil
}

// authorizeUnionParts checks each part of a UNION on its own database. The
// manager asks for the filters of each part when it runs.
func (s *Server) authorizeUnionParts(cs *connState, query *cypher.Query, parts []db.UnionPart, params cypher.Params) error {
	for _, part := range parts {
		own := maps.Clone(params)
		if err := s.authorizeQueryWithParams(cs, part.Source, own); err != nil {
			return err
		}
		for _, name := range []string{cypher.LoadCSVAuthorizerParam, cypher.DatabaseNameVisibilityParam} {
			params[name] = own[name]
		}
	}
	return s.authorizeProcedureCalls(cs, query, params)
}

func (s *Server) authorizeSchemaChange(cs *connState, database, action string) error {
	requirement := privilegeRequirement{Scope: "DATABASE", Action: action, Element: "*"}
	granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database, requirement)
	if denied || !granted {
		return fmt.Errorf("administrative query requires privilege %s on %s", action, requirement.Scope)
	}
	return nil
}

func (s *Server) withRoutedDatabaseAuthorization(cs *connState, params cypher.Params) cypher.Params {
	if params == nil {
		params = cypher.Params{}
	}
	if !s.restricts(cs) {
		return params
	}
	copyParams := make(cypher.Params, len(params)+1)
	for key, value := range params {
		copyParams[key] = value
	}
	copyParams[cypher.RoutedDatabaseAuthorizerParam] = cypher.RoutedDatabaseAuthorizer(func(database string, query *cypher.Query, source string, routedParams cypher.Params) (cypher.Params, error) {
		requestedDatabase := database
		if s.manager != nil {
			database = s.manager.CanonicalName(database)
		}
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
			privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
		if denied || !granted {
			return nil, s.databaseAccessDenied(cs, requestedDatabase)
		}
		routedParams = maps.Clone(routedParams)
		if routedParams == nil {
			routedParams = cypher.Params{}
		}
		routedParams[cypher.ResolvedDatabaseParam] = database // the query has lost its USE
		if queryHasWriteOutsideRoutedSubqueries(query) && !s.mayStartWrite(cs, database) {
			return nil, errMayNotWrite
		}
		if err := s.setAccessFilters(cs, database, routedParams); err != nil {
			return nil, err
		}
		return routedParams, nil
	})
	return copyParams
}

func queryHasWriteOutsideRoutedSubqueries(query *cypher.Query) bool {
	if query == nil {
		return false
	}
	var clausesHaveWrite func([]cypher.Clause) bool
	clausesHaveWrite = func(clauses []cypher.Clause) bool {
		for _, clause := range clauses {
			switch value := clause.(type) {
			case cypher.CreateClause, cypher.MergeClause, cypher.SetClause, cypher.RemoveClause, cypher.DeleteClause:
				return true
			case cypher.CallClause:
				if cypher.ProcedureWritesGraph(value.Proc) && !cypher.OnlyCreatesName(value.Proc) {
					return true
				}
			case cypher.ForeachClause:
				if clausesHaveWrite(value.Updates) {
					return true
				}
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					if clausesHaveWrite([]cypher.Clause{part}) {
						return true
					}
				}
			case cypher.SubqueryClause:
				if len(value.Clauses) > 0 {
					if _, routed := value.Clauses[0].(cypher.UseClause); routed {
						continue // The routed authorization callback checks its writes.
					}
				}
				if clausesHaveWrite(value.Clauses) {
					return true
				}
			case cypher.ConditionalClause:
				for _, branch := range value.Branches {
					if queryHasWriteOutsideRoutedSubqueries(branch.Query) {
						return true
					}
				}
				if queryHasWriteOutsideRoutedSubqueries(value.Else) {
					return true
				}
			}
		}
		return false
	}
	if clausesHaveWrite(query.Clauses) {
		return true
	}
	return queryHasWriteOutsideRoutedSubqueries(query.UnionLeft) ||
		queryHasWriteOutsideRoutedSubqueries(query.Union) ||
		queryHasWriteOutsideRoutedSubqueries(query.NextQuery)
}

// showContinuation returns the query that a SHOW command runs on its table. It
// needs the same privileges as any other query, its predicates included.
func showContinuation(command string) (string, bool) {
	if fields := strings.Fields(command); len(fields) == 0 || !strings.EqualFold(fields[0], "SHOW") {
		return "", false
	}
	return cypher.ShowQuery(command)
}

func validateShowCurrentUserPipeline(query string) error {
	continuation, ok := showContinuation(query)
	if !ok {
		return nil
	}
	parsed, err := cypher.Parse(continuation)
	if err != nil {
		return err
	}
	for _, clause := range parsed.Clauses[1:] {
		if _, isReturn := clause.(cypher.ReturnClause); !isReturn {
			name := strings.ToUpper(strings.TrimSuffix(reflect.TypeOf(clause).Name(), "Clause"))
			return fmt.Errorf("cypher: unexpected clause %s after SHOW CURRENT USER YIELD", name)
		}
	}
	return nil
}

func (s *Server) authorizeShowSettingsProcedureCalls(cs *connState, query string) error {
	callAt := showSettingsCallOffset(query, 0)
	if callAt < 0 {
		return nil
	}
	parsed, err := cypher.Parse(strings.TrimSpace(query[callAt:]))
	if err != nil {
		return err
	}
	return s.authorizeProcedureCalls(cs, parsed)
}

func showSettingsCallOffset(query string, start int) int {
	var quote byte
	depth := 0
	for index := start; index+4 <= len(query); index++ {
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
			continue
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		}
		if depth != 0 || !strings.EqualFold(query[index:index+4], "CALL") {
			continue
		}
		beforeOK := index == 0 || strings.ContainsRune(" \t\r\n", rune(query[index-1]))
		after := index + 4
		afterOK := after == len(query) || strings.ContainsRune(" \t\r\n", rune(query[after]))
		if beforeOK && afterOK {
			return index
		}
	}
	return -1
}

func (s *Server) authorizeLoadCSVSource(cs *connState, source string) (cypher.LoadCSVAccess, error) {
	if cs == nil {
		return cypher.LoadCSVAccess{}, nil
	}
	s.usersMu.RLock()
	var privileges []Privilege
	for _, role := range cs.roles {
		for _, privilege := range s.rolePrivileges[roleKey(role)] {
			if privilege.Scope == "FILE" && privilege.Action == "LOAD" {
				privileges = append(privileges, privilege)
			}
		}
	}
	publicPrivileges, publicConfigured := s.rolePrivileges["public"]
	if !publicConfigured {
		publicPrivileges = defaultPublicPrivileges()
	}
	for _, privilege := range publicPrivileges {
		if privilege.Scope == "FILE" && privilege.Action == "LOAD" {
			privileges = append(privileges, privilege)
		}
	}
	s.usersMu.RUnlock()

	allDataGranted, allDataDenied := false, false
	var cidrPrivileges []Privilege
	for _, privilege := range privileges {
		selector := strings.ToUpper(strings.TrimSpace(privilege.Graph))
		if selector == "ALL DATA" {
			if privilege.Effect == "DENY" {
				allDataDenied = true
			} else if privilege.Effect == "GRANT" {
				allDataGranted = true
			}
		} else if strings.HasPrefix(selector, "CIDR ") {
			cidrPrivileges = append(cidrPrivileges, privilege)
		}
	}
	if allDataDenied {
		return cypher.LoadCSVAccess{}, fmt.Errorf("LOAD CSV requires privilege LOAD ON ALL DATA, which is denied")
	}
	if allDataGranted && len(cidrPrivileges) == 0 {
		return cypher.LoadCSVAccess{}, nil
	}
	needCIDRMatch := !allDataGranted
	for _, privilege := range cidrPrivileges {
		if privilege.Effect == "DENY" {
			needCIDRMatch = true
			break
		}
	}

	var addresses []net.IP
	parsed, parseErr := url.Parse(source)
	if cloudstorage.IsURI(source) {
		parsed, parseErr = cypher.CloudAddress(source)
	}
	if parseErr == nil && (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https") || strings.EqualFold(parsed.Scheme, "ftp")) && parsed.Hostname() != "" {
		if ip := net.ParseIP(parsed.Hostname()); ip != nil {
			addresses = []net.IP{ip}
		} else if needCIDRMatch {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			resolved, err := net.DefaultResolver.LookupIPAddr(ctx, parsed.Hostname())
			cancel()
			if err != nil {
				return cypher.LoadCSVAccess{}, fmt.Errorf("cannot resolve LOAD CSV host for CIDR authorization: %w", err)
			}
			for _, address := range resolved {
				addresses = append(addresses, address.IP)
			}
		}
	}

	granted, denied := allDataGranted, false
	var pinnedIP string
	for _, privilege := range cidrPrivileges {
		selector := strings.TrimSpace(privilege.Graph)
		_, rawCIDR, ok := strings.Cut(selector, " ")
		if !ok {
			continue
		}
		_, network, err := net.ParseCIDR(strings.TrimSpace(rawCIDR))
		if err != nil {
			continue
		}
		for _, address := range addresses {
			if !network.Contains(address) {
				continue
			}
			if privilege.Effect == "DENY" {
				denied = true
			} else if privilege.Effect == "GRANT" {
				granted = true
				if pinnedIP == "" {
					pinnedIP = address.String()
				}
			}
		}
	}
	if denied || !granted {
		return cypher.LoadCSVAccess{}, fmt.Errorf("LOAD CSV requires privilege LOAD ON ALL DATA or LOAD ON CIDR for %q", source)
	}
	if pinnedIP == "" && allDataGranted {
		if !needCIDRMatch || len(addresses) == 0 {
			return cypher.LoadCSVAccess{}, nil
		}
		pinnedIP = addresses[0].String()
	}
	if pinnedIP == "" {
		return cypher.LoadCSVAccess{}, fmt.Errorf("LOAD CSV source %q is outside granted CIDR ranges", source)
	}
	return cypher.LoadCSVAccess{ResolvedIP: pinnedIP}, nil
}

func (s *Server) databaseNameVisibleTo(cs *connState, database string) bool {
	if cs == nil || strings.TrimSpace(database) == "" {
		return false
	}
	if s.manager != nil {
		database = s.manager.CanonicalName(database)
	}
	granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
		privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
	accessVisible := granted && !denied
	dbmsVisible := false
	managementActions := []string{"DATABASE MANAGEMENT"}
	if s.manager != nil && s.manager.IsCompositeDatabase(database) {
		managementActions = append(managementActions,
			"CREATE COMPOSITE DATABASE", "DROP COMPOSITE DATABASE", "ALTER COMPOSITE DATABASE", "COMPOSITE DATABASE MANAGEMENT")
	} else {
		managementActions = append(managementActions,
			"CREATE DATABASE", "DROP DATABASE", "ALTER DATABASE", "SET DATABASE ACCESS")
	}
	for _, action := range managementActions {
		granted, denied = s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, "",
			privilegeRequirement{Scope: "DBMS", Action: action})
		dbmsVisible = dbmsVisible || granted && !denied
		if databaseManagementPrivilegeCanBeDBMSScoped(action) {
			granted, denied = s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database,
				privilegeRequirement{Scope: "DATABASE", Action: action})
			dbmsVisible = dbmsVisible || granted && !denied
		}
	}
	// Database-management privileges intentionally expose database metadata
	// regardless of ACCESS grants or denies. They do not grant ACCESS itself;
	// query authorization and graph access continue to enforce that separately.
	return accessVisible || dbmsVisible
}

func (s *Server) databaseAccessDenied(cs *connState, database string) error {
	exists := cypher.IsDefaultDatabaseName(strings.TrimSpace(database)) && s.db != nil
	if s.manager != nil {
		exists = s.manager.HasDatabase(database) || s.manager.IsRemoteAlias(database)
	}
	if !exists {
		return &cypher.GraphNotFoundError{Name: database}
	}
	roles := []string{"PUBLIC"}
	if cs != nil {
		for _, role := range cs.roles {
			if !isPublicRole(role) {
				roles = append(roles, role)
			}
		}
		sort.Slice(roles[1:], func(i, j int) bool {
			return strings.ToLower(roles[i+1]) < strings.ToLower(roles[j+1])
		})
		return fmt.Errorf("ACCESS on database '%s' is not allowed for user '%s' with roles [%s].", database, cs.principal, strings.Join(roles, ", "))
	}
	return fmt.Errorf("ACCESS on database '%s' is not allowed for user with roles [%s].", database, strings.Join(roles, ", "))
}

func isStandaloneServerManagementCall(query *cypher.Query) bool {
	if query == nil || query.Union != nil || len(query.Clauses) < 1 || len(query.Clauses) > 2 {
		return false
	}
	call, ok := query.Clauses[0].(cypher.CallClause)
	if ok && recreatesDatabase(call.Proc) {
		return len(query.Clauses) == 1 // otherwise, it waits for the end of the query
	}
	if !ok || !(isServerManagementProcedure(call.Proc) || strings.EqualFold(strings.TrimSpace(call.Proc), "dbms.setDefaultDatabase")) {
		return false
	}
	if len(query.Clauses) == 2 {
		_, ok = query.Clauses[1].(cypher.ReturnClause)
	}
	return ok
}

func recreatesDatabase(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	return name == "dbms.recreatedatabase" || name == "dbms.cluster.recreatedatabase"
}

func isServerManagementProcedure(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "dbms.cluster.cordonserver", "dbms.cluster.uncordonserver", "dbms.cluster.setautomaticallyenablefreeservers", "dbms.cluster.reallocatedatabase", "dbms.cluster.reallocatenumberofdatabases", "dbms.cluster.deallocatedatabasefromserver", "dbms.cluster.deallocatedatabasefromservers", "dbms.cluster.deallocatenumberofdatabases", "dbms.setdefaultallocationnumbers", "dbms.showtopologygraphconfig":
		return true
	default:
		return false
	}
}

func (s *Server) authorizeUserFunctionCalls(cs *connState, query string, queryParams ...cypher.Params) error {
	if cs == nil {
		return nil
	}
	functions, err := cypher.UserDefinedFunctionsCalled(query)
	if err != nil {
		return err
	}
	functionByName := make(map[string]cypher.FunctionInfo, len(functions))
	boosts := make(map[string]bool, len(functions))
	for _, function := range functions {
		functionByName[strings.ToLower(function.Name)] = function
	}
	if len(queryParams) > 0 && queryParams[0] != nil {
		queryParams[0][cypher.UserFunctionBoostsParam] = boosts
		queryParams[0][cypher.UserFunctionAuthorizerParam] = cypher.UserFunctionAuthorizer(func(name string) (bool, error) {
			function, ok := functionByName[strings.ToLower(name)]
			if !ok {
				return false, fmt.Errorf("user-defined function %s is not registered for authorization", name)
			}
			return authorizeFunction(function.Name, cs.roles, s.privilegesOfUser(cs.roles, cs.principal))
		})
	}
	return nil
}

// authorizeProcedureCalls checks every procedure invocation in a query, including
// calls inside subqueries and FOREACH bodies. Looking only at a query prefix lets
// `MATCH ... CALL dbms.*` bypass the same checks applied to a standalone CALL.
func (s *Server) authorizeProcedureCalls(cs *connState, query *cypher.Query, queryParams ...cypher.Params) error {
	if cs == nil || query == nil {
		return nil
	}
	var params cypher.Params
	if len(queryParams) > 0 {
		params = queryParams[0]
	}
	var boosts map[string]bool
	if len(queryParams) > 0 && queryParams[0] != nil {
		boosts = make(map[string]bool)
		queryParams[0][cypher.ProcedureBoostsParam] = boosts
	}
	use := ""
	if name, selected, err := cypher.ResolveUseDatabase(query, params); err == nil && selected {
		use = useDatabase(name)
	}
	var calls func(*cypher.Query) error
	var clauses func([]cypher.Clause) error
	clauses = func(items []cypher.Clause) error {
		for _, clause := range items {
			switch value := clause.(type) {
			case cypher.CallClause:
				if value.ShowCommand() == "TERMINATE TRANSACTIONS" {
					continue // terminateTransactions checks each of them
				}
				if value.IsShowCommand() {
					if err := s.authorizeQueryWithParams(cs, use+value.ShowCommand()+" YIELD *", maps.Clone(params)); err != nil {
						return err
					}
					continue
				}
				name := strings.TrimSpace(value.Proc)
				boosted, err := authorizeProcedure(name, cs.roles, s.privilegesOfUser(cs.roles, cs.principal))
				if err != nil {
					return err
				}
				if boosts != nil {
					boosts[strings.ToLower(name)] = boosted
				}
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					if err := clauses([]cypher.Clause{part}); err != nil {
						return err
					}
				}
			case cypher.SubqueryClause:
				if err := clauses(value.Clauses); err != nil {
					return err
				}
			case cypher.ForeachClause:
				if err := clauses(value.Updates); err != nil {
					return err
				}
			case cypher.ConditionalClause:
				for _, branch := range conditionalAuthorizationBranches(value, params) {
					if err := calls(branch); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	calls = func(q *cypher.Query) error {
		if q == nil {
			return nil
		}
		if err := clauses(q.Clauses); err != nil {
			return err
		}
		for _, branch := range []*cypher.Query{q.UnionLeft, q.Union, q.NextQuery} {
			if err := calls(branch); err != nil {
				return err
			}
		}
		return nil
	}
	return calls(query)
}

func compilePrivilegePath(privilege Privilege) (*cypher.Query, error) {
	if privilege.PathPattern == "" {
		return nil, nil
	}
	if len(privilege.PathBindings) == 0 {
		return nil, fmt.Errorf("stored graph privilege path has no bindings")
	}
	selector, err := parsePrivilegePathSelector(privilege.PathPattern)
	if err != nil {
		return nil, fmt.Errorf("invalid stored graph privilege path selector: %w", err)
	}
	if !samePathBindings(selector.bindings, privilege.PathBindings) {
		return nil, fmt.Errorf("stored graph privilege path bindings do not match its pattern")
	}
	return selector.query, nil
}

func privilegePathEntityBindings(g *graph.Graph, entity any, query *cypher.Query, pathBindings []PrivilegePathBinding, predicate *cypher.Query, params cypher.Params) (map[string]any, bool, error) {
	if query == nil {
		return nil, false, nil
	}
	result, err := cypher.ExecParams(g, query, params)
	if err != nil {
		return nil, false, fmt.Errorf("evaluate graph privilege path: %w", err)
	}
	for _, values := range result.RawRows {
		if len(values) < len(pathBindings) {
			continue
		}
		binding := make(map[string]any, len(pathBindings))
		matches := false
		for i, variable := range pathBindings {
			value := values[i]
			binding[variable.Name] = value
			matches = matches || privilegePathBindingContainsEntity(value, variable.Kind, entity)
		}
		if matches {
			if predicate != nil {
				checked, err := cypher.ExecParamsFromRows(g, predicate, params, []map[string]any{binding})
				if err != nil {
					return nil, false, fmt.Errorf("evaluate graph privilege path predicate: %w", err)
				}
				if len(checked.Rows) == 0 || len(checked.Rows[0]) == 0 {
					continue
				}
				allowed, _ := checked.Rows[0][0].(bool)
				if !allowed {
					continue
				}
			}
			return binding, true, nil
		}
	}
	return nil, false, nil
}

func privilegePathBindingContainsEntity(value any, kind string, entity any) bool {
	if entities, ok := value.([]any); ok {
		for _, candidate := range entities {
			if privilegePathBindingContainsEntity(candidate, kind, entity) {
				return true
			}
		}
		return false
	}
	if strings.EqualFold(kind, "NODE") {
		candidate, ok := value.(*graph.Node)
		current, targetOK := entity.(*graph.Node)
		return ok && targetOK && candidate.ID == current.ID
	}
	candidate, ok := value.(*graph.Relationship)
	current, targetOK := entity.(*graph.Relationship)
	return ok && targetOK && candidate.ID == current.ID
}

func privilegeEntityBindings(g *graph.Graph, entity any, variable, startVariable string, startLabels []string, endVariable string, endLabels []string, direction string) (map[string]any, bool) {
	bindings := map[string]any{}
	if variable != "" {
		bindings[variable] = entity
	}
	if len(startLabels) == 0 && len(endLabels) == 0 && startVariable == "" && endVariable == "" && direction == "" {
		return bindings, true
	}
	relationship, ok := entity.(*graph.Relationship)
	if !ok || g == nil {
		return nil, false
	}
	start, end := g.Node(relationship.Start), g.Node(relationship.End)
	labelsMatch := func(node *graph.Node, wanted []string) bool {
		if len(wanted) == 0 {
			return node != nil && !node.Deleted
		}
		if node == nil || node.Deleted {
			return false
		}
		for _, label := range node.Labels {
			if caseSensitiveListCovers(wanted, label) {
				return true
			}
		}
		return false
	}
	makeBindings := func(left, right *graph.Node) map[string]any {
		result := make(map[string]any, 3)
		if variable != "" {
			result[variable] = relationship
		}
		if startVariable != "" {
			result[startVariable] = left
		}
		if endVariable != "" {
			result[endVariable] = right
		}
		return result
	}
	switch direction {
	case "<-":
		if labelsMatch(end, startLabels) && labelsMatch(start, endLabels) {
			return makeBindings(end, start), true
		}
	case "-":
		if labelsMatch(start, startLabels) && labelsMatch(end, endLabels) {
			return makeBindings(start, end), true
		}
		if labelsMatch(end, startLabels) && labelsMatch(start, endLabels) {
			return makeBindings(end, start), true
		}
	default:
		if labelsMatch(start, startLabels) && labelsMatch(end, endLabels) {
			return makeBindings(start, end), true
		}
	}
	return nil, false
}

func privilegeEndpointNodeBindings(g *graph.Graph, entity any, variable, startVariable string, startLabels []string, endVariable string, endLabels []string, direction string) (map[string]any, bool) {
	node, ok := entity.(*graph.Node)
	if !ok || node == nil || g == nil {
		return nil, false
	}
	incident := append(g.Neighbors(node.ID, graph.Outgoing, ""), g.Neighbors(node.ID, graph.Incoming, "")...)
	for _, relationship := range incident {
		if relationship == nil || relationship.Deleted {
			continue
		}
		bindings, matches := privilegeEntityBindings(g, relationship, variable, startVariable, startLabels, endVariable, endLabels, direction)
		if !matches {
			continue
		}
		start, startOK := bindings[startVariable].(*graph.Node)
		end, endOK := bindings[endVariable].(*graph.Node)
		if startOK && start.ID == node.ID || endOK && end.ID == node.ID {
			return bindings, true
		}
	}
	return nil, false
}

func entityPropertyMap(entity any) map[string]any {
	switch value := entity.(type) {
	case *graph.Node:
		return value.Props
	case *graph.Relationship:
		return value.Props
	default:
		return nil
	}
}

// privilegePredicateListMembershipApplies models the documented ABAC rule
// semantics for `value IN entity.listProperty`: a missing property or a
// non-list value makes the rule not match. Ordinary Cypher still reports its
// normal type error for `IN` with a scalar right operand.
func privilegePredicateListMembershipApplies(query *cypher.Query, bindings map[string]any) bool {
	if query == nil {
		return true
	}
	valid := true
	var visitQuery func(*cypher.Query)
	var visitExpr func(cypher.Expr)
	var visitPattern func(cypher.Pattern)
	var visitLabelExpr func(*cypher.LabelExpr)
	var visitProjection func(cypher.Projection, func(cypher.Expr))
	var visitItems func([]cypher.ReturnItem, func(cypher.Expr))
	var visitExprs func([]cypher.Expr, func(cypher.Expr))
	var visitSetItems func([]cypher.SetItem, func(cypher.Expr))
	visitLabelExpr = func(label *cypher.LabelExpr) {
		if label == nil {
			return
		}
		visitExpr(label.Dynamic)
		visitLabelExpr(label.Left)
		visitLabelExpr(label.Right)
	}
	visitPattern = func(pattern cypher.Pattern) {
		visitExpr(pattern.PathSelectorCountExpr)
		visitExpr(pattern.Where)
		if pattern.Prefix != nil {
			visitPattern(*pattern.Prefix)
		}
		if pattern.Quantified != nil {
			visitPattern(pattern.Quantified.Pattern)
			visitExpr(pattern.Quantified.Where)
		}
		for _, element := range pattern.Elements {
			switch value := element.(type) {
			case cypher.NodeElem:
				visitLabelExpr(value.LabelExpr)
				visitExpr(value.Where)
				for _, expr := range value.Props {
					visitExpr(expr)
				}
				for _, expr := range value.DynamicLabels {
					visitExpr(expr)
				}
			case cypher.RelElem:
				visitExpr(value.Where)
				for _, expr := range value.Props {
					visitExpr(expr)
				}
				for _, expr := range value.DynamicTypes {
					visitExpr(expr)
				}
			}
		}
	}
	visitExpr = func(expression cypher.Expr) {
		if !valid || expression == nil {
			return
		}
		switch value := expression.(type) {
		case cypher.BinExpr:
			if strings.EqualFold(value.Op, "IN") {
				if property, ok := value.R.(cypher.PropExpr); ok {
					if variable, ok := property.Target.(cypher.VarExpr); ok {
						entity, bound := bindings[variable.Name]
						properties := entityPropertyMap(entity)
						list, exists := properties[property.Key].([]any)
						if !bound || properties == nil || !exists || list == nil {
							valid = false
						}
					}
				}
			}
			visitExpr(value.L)
			visitExpr(value.R)
		case cypher.UnExpr:
			visitExpr(value.X)
		case cypher.CallExpr:
			for _, argument := range value.Args {
				if strings.EqualFold(value.Name, "coll.hasAnyOf") && isRuleProperty(argument) {
					property := argument.(cypher.PropExpr)
					entity := bindings[property.Target.(cypher.VarExpr).Name]
					if _, isList := entityPropertyMap(entity)[property.Key].([]any); !isList {
						valid = false
					}
				}
				visitExpr(argument)
			}
		case cypher.PropExpr:
			visitExpr(value.Target)
		case cypher.IndexExpr:
			visitExpr(value.Target)
			visitExpr(value.Index)
		case cypher.SliceExpr:
			visitExpr(value.Target)
			visitExpr(value.From)
			visitExpr(value.To)
		case cypher.ListExpr:
			for _, item := range value.Elems {
				visitExpr(item)
			}
		case cypher.MapExpr:
			for _, item := range value.Vals {
				visitExpr(item)
			}
		case cypher.MapProjectionExpr:
			visitExpr(value.Source)
			for _, entry := range value.Entries {
				visitExpr(entry.Expr)
			}
		case cypher.ListCompExpr:
			visitExpr(value.In)
			visitExpr(value.Where)
			visitExpr(value.Result)
		case cypher.MapCompExpr:
			visitExpr(value.In)
			visitExpr(value.Where)
			visitExpr(value.Key)
			visitExpr(value.Value)
		case cypher.PatternCompExpr:
			visitPattern(value.Pattern)
			visitExpr(value.Where)
			visitExpr(value.Result)
		case cypher.CaseExpr:
			visitExpr(value.Operand)
			for _, branch := range value.Whens {
				visitExpr(branch.When)
				visitLabelExpr(branch.Labeled)
				for _, comparison := range branch.Comparisons {
					visitExpr(comparison.Value)
					for _, dynamic := range labelExprDynamicExpressions(comparison.Labeled) {
						visitExpr(dynamic)
					}
				}
				visitExpr(branch.Then)
			}
			visitExpr(value.Else)
		case cypher.ExistsExpr:
			visitExpr(value.Arg)
		case cypher.PredCallExpr:
			visitExpr(value.List)
			visitExpr(value.Where)
		case cypher.SubqueryExpr:
			visitQuery(&cypher.Query{Clauses: value.Clauses})
		case cypher.ReduceExpr:
			visitExpr(value.Init)
			visitExpr(value.List)
			visitExpr(value.Body)
		case cypher.AllReduceExpr:
			visitExpr(value.Init)
			visitExpr(value.List)
			visitExpr(value.Step)
			visitExpr(value.Predicate)
		case cypher.LabeledExpr:
			visitExpr(value.Value)
			visitLabelExpr(&value.Expr)
		case cypher.TypePredicate:
			visitExpr(value.Value)
		case cypher.PatternExpr:
			visitPattern(value.Pattern)
		}
	}
	var visitClauses func([]cypher.Clause)
	visitClauses = func(clauses []cypher.Clause) {
		for _, clause := range clauses {
			if !valid {
				return
			}
			switch value := clause.(type) {
			case cypher.MatchClause:
				visitExpr(value.Where)
				visitExpr(value.QuantifiedPruneWhere)
				if value.Search != nil {
					visitExpr(value.Search.Query)
					visitExpr(value.Search.Where)
					visitExpr(value.Search.Analyzer)
					visitExpr(value.Search.Skip)
					visitExpr(value.Search.Limit)
				}
				for _, pattern := range value.Patterns {
					visitPattern(pattern)
				}
			case cypher.ReturnClause:
				visitProjection(value.Projection, visitExpr)
			case cypher.WithClause:
				visitProjection(value.Projection, visitExpr)
			case cypher.WhereClause:
				visitExpr(value.Expr)
			case cypher.CreateClause:
				for _, pattern := range value.Patterns {
					visitPattern(pattern)
				}
			case cypher.MergeClause:
				visitPattern(value.Pattern)
				visitSetItems(value.OnMatch, visitExpr)
				visitSetItems(value.OnCreate, visitExpr)
			case cypher.SetClause:
				visitSetItems(value.Items, visitExpr)
			case cypher.RemoveClause:
				for _, item := range value.Items {
					visitExpr(item.Target)
					visitExpr(item.DynamicKey)
					for _, expr := range item.DynamicLabels {
						visitExpr(expr)
					}
				}
			case cypher.DeleteClause:
				for _, expr := range value.Items {
					visitExpr(expr)
				}
			case cypher.UnwindClause:
				visitExpr(value.Expr)
			case cypher.UseClause:
				visitExpr(value.Graph)
			case cypher.LoadCSVClause:
				visitExpr(value.URL)
				visitExpr(value.FieldTerminator)
			case cypher.LetClause:
				visitItems(value.Items, visitExpr)
			case cypher.ForClause:
				visitExpr(value.List)
			case cypher.FilterClause:
				visitExpr(value.Expr)
			case cypher.ForeachClause:
				visitExpr(value.List)
				visitClauses(value.Updates)
			case cypher.CallClause:
				visitExprs(value.Args, visitExpr)
			case cypher.UnionClause:
				for _, part := range value.Parts() {
					visitClauses([]cypher.Clause{part})
				}
			case cypher.SubqueryClause:
				visitExpr(value.BatchSize)
				visitExpr(value.Concurrency)
				visitExpr(value.RetryFor)
				visitExprs(value.DisjointBy, visitExpr)
				visitClauses(value.Clauses)
			case cypher.ConditionalClause:
				for _, branch := range value.Branches {
					visitExpr(branch.Condition)
					if branch.Query != nil {
						visitQuery(branch.Query)
					}
				}
				if value.Else != nil {
					visitQuery(value.Else)
				}
			}
		}
	}
	visitProjection = func(projection cypher.Projection, visit func(cypher.Expr)) {
		visit(projection.Where)
		for _, item := range projection.Items {
			visit(item.Expr)
		}
		for _, expr := range projection.GroupBy {
			visit(expr)
		}
		visitOrder := projection.Order
		if visitOrder != nil {
			for _, item := range visitOrder.Items {
				visit(item.Expr)
			}
		}
		visit(projection.Skip)
		visit(projection.Limit)
	}
	visitItems = func(items []cypher.ReturnItem, visit func(cypher.Expr)) {
		for _, item := range items {
			visit(item.Expr)
		}
	}
	visitExprs = func(expressions []cypher.Expr, visit func(cypher.Expr)) {
		for _, expression := range expressions {
			visit(expression)
		}
	}
	visitSetItems = func(items []cypher.SetItem, visit func(cypher.Expr)) {
		for _, item := range items {
			visit(item.Target)
			visit(item.DynamicKey)
			visit(item.Value)
			visitExprs(item.DynamicLabels, visit)
		}
	}
	visitQuery = func(query *cypher.Query) {
		if query == nil || !valid {
			return
		}
		visitClauses(query.Clauses)
		visitQuery(query.NextQuery)
		visitQuery(query.UnionLeft)
		visitQuery(query.Union)
	}
	visitQuery(query)
	return valid
}

func graphTypeAdminPrivilegeRequirements(query string, needsNameManagement, needsDropConstraint bool) []privilegeRequirement {
	action := "SET"
	if match := regexp.MustCompile(`(?is)^ALTER CURRENT GRAPH TYPE\s+(SET|ADD|ALTER|DROP)\b`).FindStringSubmatch(query); match != nil {
		action = strings.ToUpper(match[1])
	}
	makeReq := func(name string) privilegeRequirement {
		return privilegeRequirement{Scope: "DATABASE", Action: name, Element: "*"}
	}
	withNameManagement := func(requirements []privilegeRequirement) []privilegeRequirement {
		if needsNameManagement {
			return append(requirements, makeReq("NAME MANAGEMENT"))
		}
		return requirements
	}
	switch action {
	case "SET", "ALTER":
		requirements := []privilegeRequirement{makeReq("CREATE CONSTRAINT")}
		if needsDropConstraint {
			requirements = append(requirements, makeReq("DROP CONSTRAINT"))
		}
		return withNameManagement(requirements)
	case "ADD":
		return withNameManagement([]privilegeRequirement{makeReq("CREATE CONSTRAINT")})
	default:
		return []privilegeRequirement{makeReq("DROP CONSTRAINT")}
	}
}

// anyDenied reports whether a privilege of the roles denies something.
func (s *Server) anyDenied(roles ...string) bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	return slices.ContainsFunc(roles, func(role string) bool {
		return slices.ContainsFunc(s.rolePrivileges[roleKey(role)], func(privilege Privilege) bool { return privilege.Effect == "DENY" })
	})
}

// writesAnything reports whether the user may write every label, type and
// property, so that the names in a query do not matter.
func (s *Server) writesAnything(cs *connState) bool {
	return !s.anyDenied(append([]string{"public"}, cs.roles...)...) && s.hasRole(cs, "publisher")
}

type privilegeRequirement struct {
	Scope, Action, EntityKind, Element, Property, TargetElement string
	localAliasManagementOnly                                    bool
}

// restrictLocalAliasManagementInheritance keeps DATABASE MANAGEMENT from
// implicitly authorizing local alias operations. Neo4j permits that broader
// privilege for remote aliases; local aliases require ALIAS MANAGEMENT or
// the specific CREATE/ALTER/DROP ALIAS privilege.
func restrictLocalAliasManagementInheritance(requirements []privilegeRequirement, query string, params cypher.Params, manager *db.Manager) {
	command, _ := cypher.ParseAliasCommand(query)
	if command == nil {
		return
	}
	name, _ := command.Name.Value(params) // a wrong parameter stops the command later
	isLocal := aliasIsLocalOrUnknown(manager, name)
	localActions := map[string]bool{
		"CREATE ALIAS": !command.IsRemote(),
		"ALTER ALIAS":  isLocal,
		"DROP ALIAS":   isLocal,
	}
	for index := range requirements {
		requirements[index].localAliasManagementOnly = localActions[requirements[index].Action]
	}
}

func aliasIsLocalOrUnknown(manager *db.Manager, alias string) bool {
	return manager == nil || !manager.IsRemoteAlias(alias)
}

func adminPrivilegeRequirement(query string) (privilegeRequirement, bool) {
	query = showServerSingularRE.ReplaceAllString(query, `${1}SERVERS${2}`)
	if show, _ := cypher.ParseShowAccess(query); show != nil {
		if requirements := showAccessRequirements(&connState{}, show, nil); len(requirements) > 0 {
			return requirements[0], true
		}
		return privilegeRequirement{}, false
	}
	if command, _ := cypher.ParsePrivilegeCommand(query); command != nil {
		if command.Verb == "REVOKE" {
			return privilegeRequirement{Scope: "DBMS", Action: "REMOVE PRIVILEGE"}, true
		}
		return privilegeRequirement{Scope: "DBMS", Action: "ASSIGN PRIVILEGE"}, true
	}
	if command, _ := cypher.ParseAuthRuleCommand(query); command != nil {
		return authRuleCommandRequirements(command)[0], true
	}
	if command, _ := cypher.ParseRoleCommand(query); command != nil {
		return roleCommandRequirements(command)[0], true
	}
	if command, _ := cypher.ParseDatabaseCommand(query); command != nil {
		return databaseCommandRequirements(command, nil, nil)[0], true
	}
	if command, _ := cypher.ParseServerCommand(query); command != nil {
		return serverCommandRequirement(command), true
	}
	if command, _ := cypher.ParseUserCommand(query); command != nil {
		if requirements := userCommandRequirements(command); len(requirements) > 0 {
			return requirements[0], true
		}
		return privilegeRequirement{}, false
	}
	upper := strings.ToUpper(strings.TrimSpace(query))
	if showSettingsRE.MatchString(query) {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW SETTING"}, true
	}
	if match := showFunctionsExecutableRE.FindStringSubmatch(query); len(match) == 3 && match[2] != "" && !strings.EqualFold(match[2], "CURRENT USER") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"}, true
	}
	if match := showProceduresExecutableRE.FindStringSubmatch(query); len(match) == 3 && match[2] != "" && !strings.EqualFold(match[2], "CURRENT USER") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW USER"}, true
	}
	if strings.HasPrefix(upper, "SHOW DATABASE") || strings.HasPrefix(upper, "SHOW DEFAULT DATABASE") || strings.HasPrefix(upper, "SHOW HOME DATABASE") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW DATABASE"}, true
	}

	if strings.HasPrefix(upper, "SHOW TRANSACTIONS") {
		return privilegeRequirement{Scope: "DATABASE", Action: "SHOW TRANSACTION", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "SHOW SERVERS") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW SERVERS"}, true
	}
	if showIndexQueryRE.MatchString(query) {
		return privilegeRequirement{Scope: "DATABASE", Action: "SHOW INDEX", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "SHOW ALIAS") {
		return privilegeRequirement{Scope: "DBMS", Action: "SHOW ALIAS", Element: "*"}, true
	}
	if showConstraintQueryRE.MatchString(query) || strings.HasPrefix(upper, "SHOW CURRENT GRAPH TYPE") {
		return privilegeRequirement{Scope: "DATABASE", Action: "SHOW CONSTRAINT", Element: "*"}, true
	}
	if command, _ := cypher.ParseAliasCommand(query); command != nil {
		name := command.Name
		if command.Verb == "CREATE" {
			name = *command.Target
		}
		element, err := name.Value(nil)
		if err != nil {
			element = "*"
		}
		return privilegeRequirement{Scope: "DBMS", Action: command.Verb + " ALIAS", Element: element}, true
	}
	if strings.HasPrefix(upper, "CREATE INDEX") || strings.HasPrefix(upper, "CREATE RANGE INDEX") ||
		strings.HasPrefix(upper, "CREATE TEXT INDEX") || strings.HasPrefix(upper, "CREATE POINT INDEX") ||
		strings.HasPrefix(upper, "CREATE LOOKUP INDEX") || strings.HasPrefix(upper, "CREATE FULLTEXT INDEX") ||
		strings.HasPrefix(upper, "CREATE VECTOR INDEX") {
		return privilegeRequirement{Scope: "DATABASE", Action: "CREATE INDEX", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "DROP INDEX") {
		return privilegeRequirement{Scope: "DATABASE", Action: "DROP INDEX", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "CREATE CONSTRAINT") {
		return privilegeRequirement{Scope: "DATABASE", Action: "CREATE CONSTRAINT", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "DROP CONSTRAINT") {
		return privilegeRequirement{Scope: "DATABASE", Action: "DROP CONSTRAINT", Element: "*"}, true
	}
	if strings.HasPrefix(upper, "ALTER CURRENT GRAPH TYPE") {
		return privilegeRequirement{Scope: "DATABASE", Action: "CREATE CONSTRAINT", Element: "*"}, true
	}
	return privilegeRequirement{}, false
}

func compositeReplacementDropRequirement(manager *db.Manager, databaseName string) privilegeRequirement {
	action := "DROP COMPOSITE DATABASE"
	if manager != nil && manager.HasDatabase(databaseName) && !manager.IsCompositeDatabase(databaseName) {
		action = "DROP DATABASE"
	}
	return privilegeRequirement{Scope: "DBMS", Action: action, Element: databaseName}
}

// deniesItself reports whether one of the roles has a DENY for this very
// action, and not for one that includes it.
func (s *Server) deniesItself(roles []string, action string) bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	return slices.ContainsFunc(append(slices.Clone(roles), "public"), func(role string) bool {
		return slices.ContainsFunc(s.rolePrivileges[roleKey(role)], func(privilege Privilege) bool {
			return privilege.Effect == "DENY" && privilege.Action == action
		})
	})
}

func databaseManagementPrivilegeCanBeDBMSScoped(action string) bool {
	switch strings.ToUpper(strings.TrimSpace(action)) {
	case "ALTER DATABASE", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "ALTER COMPOSITE DATABASE":
		return true
	default:
		return false
	}
}

// conditionalAuthorizationBranches selects a statically known WHEN arm so an
// unselected branch does not impose graph privileges. When a condition depends
// on row data (or cannot be evaluated safely during preflight), every remaining
// reachable arm is returned and authorization remains fail-closed.
func conditionalAuthorizationBranches(clause cypher.ConditionalClause, params cypher.Params) []*cypher.Query {
	for index, branch := range clause.Branches {
		value, constant, err := cypher.EvaluateConstantExpression(branch.Condition, params)
		condition, isBoolean := value.(bool)
		if !constant || err != nil || !isBoolean {
			branches := make([]*cypher.Query, 0, len(clause.Branches)-index+1)
			for _, possible := range clause.Branches[index:] {
				branches = append(branches, possible.Query)
			}
			if clause.Else != nil {
				branches = append(branches, clause.Else)
			}
			return branches
		}
		if condition {
			return []*cypher.Query{branch.Query}
		}
	}
	if clause.Else != nil {
		return []*cypher.Query{clause.Else}
	}
	return nil
}

func labelExprDynamicExpressions(expr *cypher.LabelExpr) []cypher.Expr {
	if expr == nil {
		return nil
	}
	if expr.Op == "dynamic" {
		return []cypher.Expr{expr.Dynamic}
	}
	values := append(labelExprDynamicExpressions(expr.Left), labelExprDynamicExpressions(expr.Right)...)
	return values
}

func (s *Server) rolePrivilegeFlagsFor(roles []string, graphName string, requirement privilegeRequirement) (bool, bool) {
	return s.rolePrivilegeFlagsForUser(roles, "", graphName, requirement)
}

// applyBoltImpersonation applies the per-transaction Bolt imp_user selector.
// The authenticated identity remains separate so a delegated user cannot
// inherit the caller's privileges or use a delegated context to authorize a
// second impersonation.
func (s *Server) applyBoltImpersonation(cs *connState, metadata any) (func(), error) {
	values, ok := metadata.(map[string]any)
	if !ok {
		return nil, nil
	}
	rawTarget, present := values["imp_user"]
	if !present || rawTarget == nil {
		return nil, nil
	}
	target, ok := rawTarget.(string)
	if !ok || strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("Bolt imp_user must be a non-empty username")
	}
	if cs.impersonatedUser != "" {
		if cs.impersonatedUser == target {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot change impersonated user within a Bolt transaction")
	}
	principal := cs.authPrincipal
	roles := append([]string(nil), cs.authRoles...)
	if principal == "" {
		principal = cs.principal
		roles = append(roles[:0], cs.roles...)
	}
	if principal == "" || !s.restricts(cs) {
		return nil, fmt.Errorf("Bolt impersonation requires an authenticated principal")
	}
	// Refresh the authenticated principal's role set before checking the
	// delegation grant so revocations take effect on an already-open session.
	if authenticated, exists := s.sessionUser(cs); exists {
		roles = append(roles[:0], authenticated.Roles...)
		cs.authRoles = append(cs.authRoles[:0], authenticated.Roles...)
	}
	if principal == target {
		cs.principal = principal
		cs.roles = roles
		return func() {}, nil
	}
	user, exists := s.lookupUser(target)
	if !exists || user.Suspended {
		return nil, fmt.Errorf("user %q does not exist or cannot be impersonated", target)
	}
	granted, denied := s.rolePrivilegeFlagsForUser(roles, principal, "", privilegeRequirement{
		Scope: "DBMS", Action: "IMPERSONATE", Element: target,
	})
	if denied || !granted {
		return nil, fmt.Errorf("principal %q is not authorized to impersonate user %q", principal, target)
	}
	cs.authPrincipal = principal
	cs.authRoles = append(cs.authRoles[:0], roles...)
	cs.impersonatedUser = target
	cs.principal = target
	cs.roles = append(cs.roles[:0], user.Roles...)
	return func() {
		s.clearBoltImpersonation(cs)
		s.updateConnection(cs)
	}, nil
}

func (s *Server) clearBoltImpersonation(cs *connState) {
	if cs == nil || cs.impersonatedUser == "" {
		return
	}
	cs.impersonatedUser = ""
	cs.principal = cs.authPrincipal
	cs.roles = append(cs.roles[:0], cs.authRoles...)
}

func (s *Server) rolePrivilegeFlagsForUser(roles []string, principal, graphName string, requirement privilegeRequirement) (bool, bool) {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	homeGraph := s.homeGraphLocked(principal)
	if s.manager != nil {
		graphName = s.manager.CanonicalName(graphName)
	}
	var granted, denied bool
	effectiveRoles := append([]string(nil), roles...)
	publicIncluded := false
	for _, role := range effectiveRoles {
		if isPublicRole(role) {
			publicIncluded = true
			break
		}
	}
	if !publicIncluded {
		effectiveRoles = append(effectiveRoles, "public")
	}
	for _, role := range effectiveRoles {
		for _, privilege := range s.privilegesOf(role) {
			scope := requirement.Scope
			if scope == "" {
				scope = "GRAPH"
			}
			if privilege.Scope != scope || (scope != "DBMS" && !privilegeGraphCoversForHome(privilege.Graph, graphName, homeGraph)) {
				continue
			}
			if !privilegeActionCoversForRequirement(privilege.Action, requirement) || !privilegeEntityCovers(privilege, requirement) {
				continue
			}
			if strings.EqualFold(requirement.Action, "IMPERSONATE") && len(privilege.Users) > 0 && !caseSensitiveListCovers(privilege.Users, requirement.Element) {
				continue
			}
			if privilege.Effect == "DENY" {
				// A pattern predicate denies matching entities at execution time;
				// it must not reject the whole query before candidates are known.
				// Entity-scoped TRAVERSE denials have the same row-filtering
				// semantics even when expressed with NODES/RELATIONSHIPS rather
				// than a pattern predicate. The entity access filter applies the
				// denial to matching candidates after the query is planned.
				entityScopedTraversal := requirement.Scope == "GRAPH" &&
					strings.EqualFold(privilege.Action, "TRAVERSE") && len(privilege.Elements) > 0 &&
					!nameListCovers(privilege.Elements, "*")
				if !privilege.hasScopedGraphSelector() && !entityScopedTraversal {
					denied = true
				}
			} else if privilege.Effect == "GRANT" {
				granted = true
			}
		}
	}
	return granted, denied
}

func privilegeGraphCovers(selector, graphName string) bool {
	return privilegeGraphCoversForHome(selector, graphName, cypher.DefaultDatabaseName)
}

func privilegeGraphCoversForHome(selector, graphName, homeGraph string) bool {
	if strings.EqualFold(strings.TrimSpace(selector), "HOME") {
		return strings.EqualFold(strings.TrimSpace(graphName), strings.TrimSpace(homeGraph))
	}
	return nameListCovers(splitPrivilegeNames(selector), graphName)
}

func (privilege Privilege) hasScopedGraphSelector() bool {
	return privilege.Predicate != "" || privilege.PatternProperties != "" || privilege.PathPattern != "" ||
		privilege.StartVariable != "" || privilege.EndVariable != "" ||
		len(privilege.StartLabels) > 0 || len(privilege.EndLabels) > 0 || privilege.PatternDirection != ""
}

func privilegeActionCoversForRequirement(granted string, requirement privilegeRequirement) bool {
	if granted == "DATABASE MANAGEMENT" {
		switch requirement.Action {
		case "CREATE ALIAS", "ALTER ALIAS", "DROP ALIAS":
			return !requirement.localAliasManagementOnly
		}
	}
	return privilegeActionCovers(granted, requirement.Action)
}

func privilegeActionCovers(granted, required string) bool {
	if granted == "CREATE NEW NAME" && required == "CREATE NEW PROPERTY NAME" {
		return true
	}
	if granted == "SHOW SERVER" {
		granted = "SHOW SERVERS"
	}
	if required == "SHOW SERVER" {
		required = "SHOW SERVERS"
	}
	if granted == required {
		return true
	}
	if granted == "ALL GRAPH PRIVILEGES" && isGraphPrivilegeAction(required) {
		return true
	}
	if granted == "ALL DBMS PRIVILEGES" && isDBMSPrivilegeAction(required) {
		return true
	}
	for _, prefix := range []string{
		"EXECUTE PROCEDURE ", "EXECUTE BOOSTED PROCEDURE ",
		"EXECUTE USER DEFINED FUNCTION ", "EXECUTE BOOSTED USER DEFINED FUNCTION ",
	} {
		if strings.HasPrefix(granted, prefix) && strings.HasPrefix(required, prefix) {
			for _, pattern := range splitPrivilegeNames(strings.TrimSpace(strings.TrimPrefix(granted, prefix))) {
				if globPrivilegeNameMatches(pattern, strings.TrimSpace(strings.TrimPrefix(required, prefix))) {
					return true
				}
			}
		}
	}
	if granted == "ALL DATABASE PRIVILEGES" {
		switch required {
		case "ACCESS", "CREATE INDEX", "DROP INDEX", "SHOW INDEX", "INDEX MANAGEMENT",
			"CREATE CONSTRAINT", "DROP CONSTRAINT", "SHOW CONSTRAINT", "CONSTRAINT MANAGEMENT",
			"NAME MANAGEMENT", "CREATE NEW LABEL", "CREATE NEW TYPE", "CREATE NEW NAME", "CREATE NEW PROPERTY NAME":
			return true
		default:
			return false
		}
	}
	if granted == "TRANSACTION MANAGEMENT" && (required == "SHOW TRANSACTION" || required == "TERMINATE TRANSACTION") {
		return true
	}
	if granted == "INDEX MANAGEMENT" && (required == "CREATE INDEX" || required == "DROP INDEX" || required == "SHOW INDEX") {
		return true
	}
	if granted == "CONSTRAINT MANAGEMENT" && (required == "CREATE CONSTRAINT" || required == "DROP CONSTRAINT" || required == "SHOW CONSTRAINT") {
		return true
	}
	if granted == "NAME MANAGEMENT" && (required == "CREATE NEW LABEL" || required == "CREATE NEW TYPE" || required == "CREATE NEW NAME" || required == "CREATE NEW PROPERTY NAME") {
		return true
	}
	// MERGE is a compound graph privilege: it includes matching (traversal
	// and property reads), creation, and setting properties. Keep this
	// implication here so the ordinary per-action authorization path applies
	// the same graph/entity/property scopes to inherited permissions.
	if granted == "MERGE" && (required == "MATCH" || required == "TRAVERSE" || required == "READ" || required == "CREATE" || required == "SET PROPERTY" || required == "REMOVE PROPERTY") {
		return true
	}
	// Neo4j's SET PROPERTY privilege covers property removal as well as
	// assignment: REMOVE has no separate core graph privilege there. Keep the
	// local REMOVE PROPERTY action as a narrower accepted extension, while
	// honoring the standard SET PROPERTY grant/deny for REMOVE clauses.
	if propertyActionCovers(granted, required) {
		return true
	}
	if granted == "DATABASE MANAGEMENT" && (required == "CREATE DATABASE" || required == "DROP DATABASE" || required == "ALTER DATABASE" || required == "SET DATABASE ACCESS" || required == "SET DATABASE DEFAULT LANGUAGE" || required == "ALTER COMPOSITE DATABASE" || required == "CREATE COMPOSITE DATABASE" || required == "DROP COMPOSITE DATABASE" || required == "SHOW DATABASE") {
		return true
	}
	if granted == "ALTER DATABASE" && (required == "SET DATABASE ACCESS" || required == "SET DATABASE DEFAULT LANGUAGE") {
		return true
	}
	if granted == "ALIAS MANAGEMENT" && (required == "CREATE ALIAS" || required == "ALTER ALIAS" || required == "DROP ALIAS" || required == "SHOW ALIAS") {
		return true
	}
	if granted == "COMPOSITE DATABASE MANAGEMENT" && (required == "CREATE COMPOSITE DATABASE" || required == "DROP COMPOSITE DATABASE" || required == "ALTER COMPOSITE DATABASE") {
		return true
	}
	if granted == "SERVER MANAGEMENT" && (required == "CREATE SERVER" || required == "ENABLE SERVER" || required == "ALTER SERVER" || required == "DROP SERVER" || required == "RENAME SERVER" || required == "SHOW SERVERS" || required == "REALLOCATE DATABASE" || required == "DEALLOCATE DATABASE") {
		return true
	}
	if granted == "ALTER USER" && (required == "SET PASSWORDS" || required == "SET AUTH" || required == "SET USER STATUS" || required == "SET USER HOME DATABASE") {
		return true
	}
	if granted == "USER MANAGEMENT" && (required == "CREATE USER" || required == "ALTER USER" || required == "RENAME USER" || required == "DROP USER" || required == "SHOW USER" || required == "SHOW USER CREDENTIALS" || required == "SET PASSWORDS" || required == "SET AUTH" || required == "SET USER STATUS" || required == "SET USER HOME DATABASE") {
		return true
	}
	if granted == "ROLE MANAGEMENT" && (required == "CREATE ROLE" || required == "DROP ROLE" || required == "RENAME ROLE" || required == "ASSIGN ROLE" || required == "REMOVE ROLE" || required == "SHOW ROLE") {
		return true
	}
	if granted == "PRIVILEGE MANAGEMENT" && (required == "ASSIGN PRIVILEGE" || required == "REMOVE PRIVILEGE" || required == "SHOW PRIVILEGE") {
		return true
	}
	if granted == "AUTH RULE MANAGEMENT" && (required == "CREATE AUTH RULE" || required == "ALTER AUTH RULE" || required == "DROP AUTH RULE" || required == "RENAME AUTH RULE" || required == "SHOW AUTH RULE") {
		return true
	}
	if granted == "USER METADATA MANAGEMENT" && (required == "SET USER METADATA" || required == "SHOW USER METADATA") {
		return true
	}
	if granted == "SECRETS MANAGEMENT" && (required == "READ SECRETS" || required == "SHOW SECRETS" || required == "WRITE SECRETS") {
		return true
	}
	if granted == "WRITE" && isGraphPrivilegeAction(required) &&
		(required == "CREATE" || required == "DELETE" || required == "MERGE" || required == "SET PROPERTY" ||
			required == "REMOVE PROPERTY" || required == "SET LABEL" || required == "REMOVE LABEL") {
		return true
	}
	return granted == "MATCH" && (required == "READ" || required == "TRAVERSE")
}

func isGraphPrivilegeAction(action string) bool {
	switch action {
	case "TRAVERSE", "READ", "MATCH", "CREATE", "DELETE", "MERGE", "SET PROPERTY", "REMOVE PROPERTY",
		"SET LABEL", "REMOVE LABEL", "WRITE":
		return true
	default:
		return false
	}
}

func isDBMSPrivilegeAction(action string) bool {
	switch action {
	case "ALIAS MANAGEMENT", "ALL DBMS PRIVILEGES", "ALTER ALIAS", "ALTER AUTH RULE", "ALTER DATABASE",
		"ALTER COMPOSITE DATABASE", "ALTER USER", "ASSIGN PRIVILEGE", "ASSIGN ROLE", "AUTH RULE MANAGEMENT",
		"COMPOSITE DATABASE MANAGEMENT", "CREATE ALIAS", "CREATE AUTH RULE", "CREATE COMPOSITE DATABASE",
		"ALTER SERVER", "CREATE DATABASE", "CREATE ROLE", "CREATE SERVER", "CREATE USER", "DATABASE MANAGEMENT", "DEALLOCATE DATABASE", "DEBUG",
		"DROP ALIAS", "DROP AUTH RULE", "DROP COMPOSITE DATABASE", "DROP DATABASE", "DROP ROLE", "DROP SERVER",
		"DROP USER", "ENABLE SERVER", "EXECUTE ADMIN PROCEDURES", "IMPERSONATE", "PRIVILEGE MANAGEMENT",
		"READ SECRETS", "REALLOCATE DATABASE", "RENAME AUTH RULE", "RENAME ROLE", "RENAME SERVER", "RENAME USER",
		"REMOVE PRIVILEGE", "REMOVE ROLE", "ROLE MANAGEMENT", "SECRETS MANAGEMENT", "SERVER MANAGEMENT", "SET AUTH",
		"SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "SET PASSWORDS", "SET USER HOME DATABASE", "SET USER METADATA",
		"SET USER STATUS", "SHOW ALIAS", "SHOW AUTH RULE", "SHOW DATABASE", "SHOW PRIVILEGE", "SHOW ROLE", "SHOW SECRETS", "SHOW SERVERS",
		"SHOW SETTING", "SHOW USER", "SHOW USER CREDENTIALS", "SHOW USER METADATA", "USER MANAGEMENT", "USER METADATA MANAGEMENT",
		"WRITE SECRETS":
		return true
	default:
		for _, prefix := range []string{
			"EXECUTE PROCEDURE ", "EXECUTE BOOSTED PROCEDURE ",
			"EXECUTE USER DEFINED FUNCTION ", "EXECUTE BOOSTED USER DEFINED FUNCTION ",
		} {
			if strings.HasPrefix(action, prefix) && strings.TrimSpace(strings.TrimPrefix(action, prefix)) != "" {
				return true
			}
		}
		return false
	}
}

func propertyActionCovers(granted, required string) bool {
	return granted == "SET PROPERTY" && required == "REMOVE PROPERTY"
}

func globPrivilegeNameMatches(pattern, name string) bool {
	quoted := regexp.QuoteMeta(pattern)
	quoted = strings.ReplaceAll(quoted, `\*`, `.*`)
	quoted = strings.ReplaceAll(quoted, `\?`, `.`)
	matched, _ := regexp.MatchString("(?i)^"+quoted+"$", name)
	return matched
}

func privilegeEntityCovers(privilege Privilege, requirement privilegeRequirement) bool {
	if requirement.Action == "READ SECRETS" {
		if privilege.Action == "SECRETS MANAGEMENT" {
			return true
		}
		return caseSensitiveListCovers(privilege.Properties, requirement.Element)
	}
	if requirement.Action == "SHOW SETTING" {
		if requirement.Element == "" || len(privilege.Elements) == 0 {
			return true
		}
		for _, pattern := range privilege.Elements {
			if globPrivilegeNameMatches(pattern, requirement.Element) {
				return true
			}
		}
		return false
	}
	if requirement.Action == "SET LABEL" || requirement.Action == "REMOVE LABEL" {
		if privilege.EntityKind != "" && privilege.EntityKind != "ELEMENT" && !strings.EqualFold(privilege.EntityKind, requirement.EntityKind) {
			return false
		}
		if len(privilege.Properties) > 0 {
			if !caseSensitiveListCovers(privilege.Properties, requirement.Element) {
				return false
			}
			return len(privilege.Elements) == 0 || caseSensitiveListCovers(privilege.Elements, requirement.TargetElement)
		}
		// Preserve the earlier local syntax where the entity selector doubled
		// as the label selector (e.g. SET LABEL ON GRAPH g NODES NewLabel).
		return len(privilege.Elements) == 0 || caseSensitiveListCovers(privilege.Elements, requirement.Element)
	}
	if privilege.EntityKind != "" && privilege.EntityKind != "ELEMENT" && !strings.EqualFold(privilege.EntityKind, requirement.EntityKind) {
		return false
	}
	if len(privilege.Elements) > 0 {
		if !caseSensitiveListCovers(privilege.Elements, requirement.Element) {
			return false
		}
	}
	if requirement.Property != "" && len(privilege.Properties) > 0 && !caseSensitiveListCovers(privilege.Properties, requirement.Property) {
		return false
	}
	return true
}

func nameListCovers(names []string, value string) bool {
	if value == "*" {
		return len(names) == 1 && names[0] == "*"
	}
	for _, name := range names {
		if name == "*" || strings.EqualFold(name, value) {
			return true
		}
	}
	return false
}

// caseSensitiveListCovers matches labels, relationship types, property keys and
// users. The names of databases and roles ignore case.
func caseSensitiveListCovers(names []string, value string) bool {
	if value == "*" {
		return len(names) == 1 && names[0] == "*"
	}
	for _, name := range names {
		if name == "*" || name == value {
			return true
		}
	}
	return false
}
