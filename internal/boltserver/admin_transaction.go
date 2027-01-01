package boltserver

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

var (
	// These commands read a graph or the running server, not the system database.
	graphShowCommandRE = regexp.MustCompile(`(?is)^\s*(?:SHOW\s+(?:(?:ALL|BUILT\s+IN|USER\s+DEFINED)\s+)?(?:FUNCTIONS?|PROCEDURES?|TRANSACTIONS?|SETTINGS?)\b|SHOW\s+CURRENT\s+GRAPH\s+TYPE\b)`)
	databaseCommandRE  = regexp.MustCompile(`(?is)^\s*(?:(?:START|STOP)\s+DATABASE|(?:DRYRUN\s+)?(?:REALLOCATE|DEALLOCATE)|(?:CREATE|ALTER|DROP|ENABLE|RENAME)\s+(?:OR\s+REPLACE\s+)?(?:COMPOSITE\s+)?(?:DATABASE|ALIAS|SERVER))\b`)
)

var errOtherDatabase = errors.New("cannot switch databases inside an explicit transaction")

// adminTransaction holds the administration commands of an explicit transaction.
type adminTransaction struct {
	view     *Server // executes the commands on a private copy of the users
	commands []adminCommand
}

type adminCommand struct {
	query  string
	params cypher.Params
}

func (cs *connState) inTransaction() bool {
	return cs.txn != nil || cs.remoteTxn != nil || cs.adminTxn != nil
}

// closeTransaction forgets the state that ends with an explicit transaction.
func (cs *connState) closeTransaction() {
	cs.adminTxn, cs.usedGraph = nil, false
	cs.txOpen.Store(false)
	cs.startTimeLimit(0, nil)
}

// administrationCommand returns the text of a command that Neo4j executes on
// the system database.
func administrationCommand(query string) (string, bool) {
	text, err := cypher.StripComments(query)
	if err != nil {
		return "", false
	}
	prefix, text, _ := cypher.SplitPrefix(text) // the execution reports a wrong prefix
	if prefix.Explain {
		return "", false
	}
	text = strings.TrimSpace(cypher.CanonicalShowCommand(text, ""))
	if _, schema := db.SchemaCommandText(text); schema || graphShowCommandRE.MatchString(text) ||
		showIndexQueryRE.MatchString(text) || showConstraintQueryRE.MatchString(text) {
		return "", false
	}
	for _, re := range []*regexp.Regexp{adminQueryRE, alterCurrentUserRE, showPrivilegesRE, showUserPrivilegesRE, showRolesRE, showAuthRulePrivilegesRE} {
		if re.MatchString(text) {
			return text, true
		}
	}
	return "", false
}

func transactionTypeError(next, previous string) error {
	return &statementError{
		"Neo.ClientError.Transaction.ForbiddenDueToTransactionType",
		fmt.Sprintf("Tried to execute %s after executing %s", next, previous),
	}
}

func queryKind(query string) string {
	switch cypher.QueryType(query, true) {
	case "s":
		return "Schema modification"
	case "w", "rw":
		return "Write query"
	}
	return "Read query"
}

// executeAdministrationInTransaction executes an administration command inside
// an explicit transaction. It also rejects a graph query after such a command.
func (s *Server) executeAdministrationInTransaction(cs *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	text, administration := administrationCommand(query)
	if !administration {
		if cs.adminTxn != nil && cs.adminTxn.view != nil {
			return nil, true, transactionTypeError(queryKind(query), "Administration command")
		}
		return nil, false, nil
	}
	if cs.usedGraph {
		return nil, true, transactionTypeError("Administration command", cs.txn.Kind())
	}
	if databaseCommandRE.MatchString(text) {
		return nil, true, &statementError{
			"Neo.ClientError.Transaction.ForbiddenDueToTransactionType",
			"This command cannot run in an explicit transaction. Use an auto-commit transaction: " + text,
		}
	}
	if cs.adminTxn == nil {
		cs.adminTxn = &adminTransaction{}
	}
	if cs.adminTxn.view == nil {
		s.usersMu.RLock()
		cs.adminTxn.view = s.administrationViewLocked()
		s.usersMu.RUnlock()
	}
	result, handled, err := cs.adminTxn.view.executeAdminQueryWithParams(cs, query, params)
	if err == nil && handled && !strings.HasPrefix(strings.ToUpper(text), "SHOW") {
		cs.adminTxn.commands = append(cs.adminTxn.commands, adminCommand{query, params})
	}
	return result, handled, err
}

// administrationViewLocked returns a server with a private copy of the users,
// roles and privileges. It saves nothing. The caller holds usersMu.
func (s *Server) administrationViewLocked() *Server {
	view := &Server{
		db: s.db, manager: s.manager, version: s.version,
		users:                      copyUsers(s.users),
		rolePrivileges:             make(map[string][]Privilege, len(s.rolePrivileges)),
		immutableRoles:             make(map[string]bool, len(s.immutableRoles)),
		authRules:                  make(map[string]AuthRule, len(s.authRules)),
		oidcProviders:              s.oidcProviders,
		abacAuthorizationProviders: s.abacAuthorizationProviders,
	}
	for role, privileges := range s.rolePrivileges {
		view.rolePrivileges[role] = append([]Privilege(nil), privileges...)
	}
	for role, immutable := range s.immutableRoles {
		view.immutableRoles[role] = immutable
	}
	for name, rule := range s.authRules {
		rule.Roles = append([]string(nil), rule.Roles...)
		view.authRules[name] = rule
	}
	return view
}

// commitAdministration applies the commands of a transaction to the current
// users and saves the result once. After an error nothing has changed.
func (s *Server) commitAdministration(cs *connState) error {
	if cs.adminTxn == nil || len(cs.adminTxn.commands) == 0 {
		return nil
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	view := s.administrationViewLocked()
	for _, command := range cs.adminTxn.commands {
		if _, _, err := view.executeAdminQueryWithParams(cs, command.query, command.params); err != nil {
			return err
		}
	}
	users, privileges, immutable, rules := s.users, s.rolePrivileges, s.immutableRoles, s.authRules
	s.users, s.rolePrivileges, s.immutableRoles, s.authRules = view.users, view.rolePrivileges, view.immutableRoles, view.authRules
	if err := s.persistUsersLocked(); err != nil {
		s.users, s.rolePrivileges, s.immutableRoles, s.authRules = users, privileges, immutable, rules
		return fmt.Errorf("persist user catalog: %w", err)
	}
	return nil
}

var showClauseRE = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:(?:DEFAULT\s+|HOME\s+)?DATABASES?|CURRENT\s+USER)\b`)

// isShowClause reports whether a query is USE and one of the administration
// commands that Cypher 25 also has as clauses.
func isShowClause(query string) bool {
	_, _, after, used := cypher.SplitUse(query)
	prefix, _, err := cypher.SplitPrefix(query)
	return used && err == nil && prefix.Version == "25" && showClauseRE.MatchString(after)
}

// selectSystem moves the connection to the system database for one query.
func (s *Server) selectSystem(cs *connState, query string) (string, func(), error) {
	session := cs.database
	cs.database = "system"
	return query, func() { cs.database = session }, nil
}

// selectCommandDatabase moves the connection to the database that USE names
// before a schema or SHOW command, so that its privileges are checked there. It
// returns the command without USE. The caller calls restore after the command.
func (s *Server) selectCommandDatabase(cs *connState, query string) (command string, restore func(), err error) {
	restore = func() {}
	if cs.remoteTxn != nil {
		return query, restore, nil // the remote server runs the original text
	}
	command, name := db.NormalizeCommand(query)
	inSystem := cs.adminTxn != nil && strings.EqualFold(cs.database, "system")
	if name == "" {
		if _, use, _, found := cypher.SplitUse(query); found {
			if used, err := use.Database(nil); err == nil && strings.EqualFold(used, "system") {
				return s.selectSystem(cs, query)
			} else if err == nil && inSystem {
				name = used
			}
		}
	}
	if name == "" {
		return command, restore, nil
	}
	system := strings.EqualFold(name, "system")
	if system && isShowClause(query) {
		return s.selectSystem(cs, query)
	}
	if _, administration := administrationCommand(command); administration {
		prefix, _, _ := cypher.SplitPrefix(command)
		message := "The `USE` clause is not required for Administration Commands. Retry your query omitting the `USE` clause and it will be routed automatically."
		if prefix.Version == "25" {
			message = "The `USE` clause is not required for administration commands. Retry your query without the `USE` clause, and it will be routed automatically."
		}
		return "", restore, &statementError{"Neo.ClientError.Statement.SyntaxError", message}
	}
	if system {
		return s.selectSystem(cs, command)
	}
	current := cs.database
	if s.manager == nil {
		if !cypher.IsDefaultDatabaseName(name) {
			return "", restore, &cypher.GraphNotFoundError{Name: name}
		}
	} else if !s.manager.HasDatabase(name) && !s.manager.IsRemoteAlias(name) {
		return "", restore, &cypher.GraphNotFoundError{Name: name}
	} else {
		current = s.manager.CanonicalName(current)
	}
	if cs.inTransaction() && !inSystem {
		canonical := name
		if s.manager != nil {
			canonical = s.manager.CanonicalName(name)
		}
		if !strings.EqualFold(canonical, current) || s.manager != nil && s.manager.IsRemoteAlias(name) {
			return "", restore, errOtherDatabase
		}
		return command, restore, nil
	}
	if s.authEnabled() {
		if user, ok := s.lookupUser(cs.principal); ok {
			cs.roles = append(cs.roles[:0], user.Roles...) // another session may have changed them
		}
		database := name
		if s.manager != nil {
			database = s.manager.CanonicalName(name)
		}
		granted, denied := s.rolePrivilegeFlagsForUser(cs.roles, cs.principal, database, privilegeRequirement{Scope: "DATABASE", Action: "ACCESS"})
		if denied || !granted {
			return "", restore, s.databaseAccessDenied(cs, name)
		}
	}
	database := name
	if s.manager != nil {
		database = s.manager.FoldName(name)
	}
	if inSystem {
		if err := s.openGraph(cs, database, query); err != nil {
			return "", restore, err
		}
	}
	session := cs.database
	cs.database = database
	return command, func() { cs.database = session }, nil
}

// openGraph gives a transaction on system the graph that a query uses. It can
// have one.
func (s *Server) openGraph(cs *connState, name, query string) error {
	if cs.adminTxn.view != nil {
		return transactionTypeError(queryKind(query), "Administration command")
	}
	if s.manager != nil {
		if s.manager.IsRemoteAlias(name) {
			return errOtherDatabase
		}
		name = s.manager.CanonicalName(name)
	}
	if cs.txn != nil {
		if !strings.EqualFold(name, cs.txnDatabase) {
			return errOtherDatabase
		}
		return nil
	}
	database, err := s.databaseNamed(name)
	if err != nil {
		return err
	}
	cs.txn, cs.txnDatabase = database.BeginWorking(cs.transactionID()), name
	return nil
}

// releaseGraph ends the use of a graph in a transaction without a commit.
func (s *Server) releaseGraph(cs *connState) {
	if cs.txn == nil {
		return
	}
	if database, err := s.databaseNamed(cs.txnDatabase); err == nil {
		database.ReleaseWorkingTxnLocks(cs.txn)
	}
	cs.txn = nil
}
