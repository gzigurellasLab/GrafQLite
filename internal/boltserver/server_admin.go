package boltserver

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
	"sort"
	"strings"
)

func (s *Server) executeAdminQuery(query string) (*cypher.Result, bool, error) {
	return s.executeAdminQueryWithParams(nil, query, nil)
}

func (s *Server) executeAdminQueryFor(requester *connState, query string) (*cypher.Result, bool, error) {
	return s.executeAdminQueryWithParams(requester, query, nil)
}

func (s *Server) executeAdminQueryWithParams(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	if match := terminateTransactionsRE.FindStringSubmatch(query); match != nil {
		return s.terminateTransactions(match[1], requester, params)
	}
	trimmed := strings.TrimSpace(strings.TrimSuffix(query, ";"))
	if m := alterCurrentUserRE.FindStringSubmatch(query); m != nil {
		return s.alterCurrentUser(requester, m[1], m[2])
	}
	if unsupportedAdminRE.MatchString(query) {
		return nil, true, fmt.Errorf("unsupported administration command: %s", trimmed)
	}
	if (showUsersRE.MatchString(query) || showUsersPipelineRE.MatchString(query) || createUserRE.MatchString(query) || alterUserPasswordRE.MatchString(query) || alterUserStatusRE.MatchString(query) || dropUserRE.MatchString(query) || grantRoleRE.MatchString(query) || revokeRoleRE.MatchString(query)) && !s.authEnabled() {
		return nil, true, fmt.Errorf("user administration requires authentication")
	}
	if showUsersRE.MatchString(query) {
		return s.showUsers(), true, nil
	}
	if showUsersPipelineRE.MatchString(query) {
		return db.ShowAdminPipeline(query, "SHOW USERS YIELD ", s.showUsers())
	}
	if showCurrentUserRE.MatchString(query) {
		return s.showCurrentUser(requester), true, nil
	}
	if showCurrentUserPipeRE.MatchString(query) {
		return db.ShowAdminPipeline(query, "SHOW CURRENT USER YIELD ", s.showCurrentUser(requester))
	}
	if m := createUserRE.FindStringSubmatch(query); m != nil {
		return s.createUser(m[1] != "", m[2], m[3] != "", m[4], optionalChangeRequired(m[5]))
	}
	if m := alterUserPasswordRE.FindStringSubmatch(query); m != nil {
		return s.alterUserPassword(m[1], m[2], optionalChangeRequired(m[3]))
	}
	if m := alterUserStatusRE.FindStringSubmatch(query); m != nil {
		return s.alterUserStatus(m[1], strings.EqualFold(m[2], "SUSPENDED"))
	}
	if m := dropUserRE.FindStringSubmatch(query); m != nil {
		return s.dropUser(m[1], m[2] != "")
	}
	if m := grantRoleRE.FindStringSubmatch(query); m != nil {
		return s.changeRole(m[1], m[2], true)
	}
	if m := revokeRoleRE.FindStringSubmatch(query); m != nil {
		return s.changeRole(m[1], m[2], false)
	}
	if strings.EqualFold(trimmed, "SHOW DATABASES") {
		if s.manager != nil {
			return s.manager.ShowDatabases(), true, nil
		}
		// A single-database server still exposes the current database catalog.
		// Neo4j accepts SHOW DATABASES on an authenticated standalone endpoint;
		// do not route it through the optional multi-database manager.
		if s.db != nil {
			result, err := s.db.Query(trimmed)
			return result, true, err
		}
		return nil, true, fmt.Errorf("database catalog is unavailable")
	}
	if m := createDatabaseRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		err := s.manager.Create(m[1])
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "already exists") {
			err = nil
		}
		return &cypher.Result{}, true, err
	}
	if m := dropDatabaseRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		err := s.manager.Drop(m[1])
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "does not exist") {
			err = nil
		}
		return &cypher.Result{}, true, err
	}
	if m := createAliasRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		return &cypher.Result{}, true, s.manager.CreateAlias(m[1], m[2])
	}
	if m := dropAliasRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		err := s.manager.DropAlias(m[1])
		if err != nil && m[2] != "" && strings.Contains(err.Error(), "does not exist") {
			err = nil
		}
		return &cypher.Result{}, true, err
	}
	if m := alterAccessRE.FindStringSubmatch(query); m != nil {
		if s.manager == nil {
			return nil, true, fmt.Errorf("database administration requires a catalog server")
		}
		readOnly := strings.EqualFold(strings.ReplaceAll(m[2], " ", ""), "READONLY")
		return &cypher.Result{}, true, s.manager.SetAccess(m[1], readOnly)
	}
	return nil, false, nil
}

func (s *Server) showUsers() *cypher.Result {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	names := make([]string, 0, len(s.users))
	for name := range s.users {
		names = append(names, name)
	}
	sort.Strings(names)
	result := &cypher.Result{Columns: []string{"user", "roles", "passwordChangeRequired", "suspended", "home"}}
	for _, name := range names {
		user := s.users[name]
		roles := append([]string(nil), user.Roles...)
		sort.Strings(roles)
		// Neo4j Community exposes suspended/home as null in SHOW USERS; the
		// local status remains authoritative for authentication enforcement.
		row := []any{name, roles, user.PasswordChangeRequired, nil, nil}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

// showCurrentUser exposes the Community-compatible SHOW CURRENT USER shape.
// Role details are intentionally omitted here: Community Neo4j returns null
// for roles, suspended and home in this projection; SHOW USERS remains the
// role-management view for gql's authenticated server.
func (s *Server) showCurrentUser(requester *connState) *cypher.Result {
	username := "neo4j"
	if requester != nil && requester.principal != "" {
		username = requester.principal
	}
	passwordChangeRequired := false
	s.usersMu.RLock()
	if user, ok := s.users[username]; ok {
		passwordChangeRequired = user.PasswordChangeRequired
	}
	s.usersMu.RUnlock()
	row := []any{username, nil, passwordChangeRequired, nil, nil}
	return &cypher.Result{
		Columns: []string{"user", "roles", "passwordChangeRequired", "suspended", "home"},
		Rows:    [][]any{row},
		RawRows: [][]any{row},
	}
}

func optionalChangeRequired(value string) *bool {
	if value == "" {
		return nil
	}
	required := strings.EqualFold(strings.TrimSpace(value), "REQUIRED")
	return &required
}

func (s *Server) createUser(replace bool, name string, ifNotExists bool, password string, changeRequired *bool) (*cypher.Result, bool, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	_, exists := s.users[name]
	if exists && !replace {
		if ifNotExists {
			return &cypher.Result{}, true, nil
		}
		return nil, true, fmt.Errorf("user %q already exists", name)
	}
	if s.users == nil {
		s.users = make(map[string]User)
	}
	hash, salt := hashPassword(password)
	user := User{PasswordHash: hash, PasswordSalt: salt}
	if changeRequired != nil {
		user.PasswordChangeRequired = *changeRequired
	}
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
}

func (s *Server) alterUserPassword(name, password string, changeRequired *bool) (*cypher.Result, bool, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	user, ok := s.users[name]
	if !ok {
		return nil, true, fmt.Errorf("user %q does not exist", name)
	}
	user.PasswordHash, user.PasswordSalt = hashPassword(password)
	user.Password = ""
	if changeRequired != nil {
		user.PasswordChangeRequired = *changeRequired
	}
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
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
	return &cypher.Result{}, true, nil
}

func (s *Server) alterCurrentUser(requester *connState, oldPassword, newPassword string) (*cypher.Result, bool, error) {
	if requester == nil || requester.principal == "" {
		return nil, true, fmt.Errorf("current user is not authenticated")
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	user, ok := s.users[requester.principal]
	if !ok || !verifyPassword(user, oldPassword) {
		return nil, true, fmt.Errorf("invalid current password")
	}
	user.PasswordHash, user.PasswordSalt = hashPassword(newPassword)
	user.Password = ""
	user.PasswordChangeRequired = false
	s.users[requester.principal] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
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
	return &cypher.Result{}, true, nil
}

func (s *Server) changeRole(role, name string, grant bool) (*cypher.Result, bool, error) {
	canonical := strings.ToLower(role)
	switch canonical {
	case "reader", "editor", "publisher", "architect", "admin", "writer":
	default:
		return nil, true, fmt.Errorf("role %q does not exist", role)
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	before := copyUsers(s.users)
	user, ok := s.users[name]
	if !ok {
		return nil, true, fmt.Errorf("user %q does not exist", name)
	}
	if grant {
		for _, existing := range user.Roles {
			if strings.EqualFold(existing, canonical) {
				return &cypher.Result{}, true, nil
			}
		}
		user.Roles = append(user.Roles, canonical)
	} else {
		roles := user.Roles[:0]
		for _, existing := range user.Roles {
			if !strings.EqualFold(existing, canonical) {
				roles = append(roles, existing)
			}
		}
		user.Roles = roles
	}
	s.users[name] = user
	if err := s.persistUsersLocked(); err != nil {
		s.users = before
		return nil, true, fmt.Errorf("persist user catalog: %w", err)
	}
	return &cypher.Result{}, true, nil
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
		username, message := "", "Transaction not found."
		if state != nil && state.txOpen.Load() {
			username = state.principal
			state.terminated.Store(true)
			message = "Transaction terminated."
		}
		if state != nil {
			if cancel := state.queryCancel.Load(); cancel != nil {
				cancel.Store(true)
				username = state.principal
				message = "Transaction terminated."
			}
		}
		if requester != nil && state == requester && username == "" {
			username = requester.principal
		}
		row := []any{id, username, message}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result, true, nil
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
