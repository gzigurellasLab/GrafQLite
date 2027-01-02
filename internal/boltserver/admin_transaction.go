package boltserver

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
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

// openTransaction notes that an explicit transaction has begun.
func (s *Server) openTransaction(cs *connState) {
	cs.transactionLogged = s.queryLog.transactionStarted(cs, s.sessionDatabaseName(cs))
	cs.txOpen.Store(true)
	cs.terminated.Store(false)
	cs.clearResults()
	s.updateConnection(cs)
}

// closeTransaction forgets the state that ends with an explicit transaction.
func (cs *connState) closeTransaction() {
	if cs.transactionEnded != nil {
		cs.transactionEnded()
		cs.transactionEnded = nil
	}
	if cs.transactionLogged != nil {
		cs.transactionLogged()
		cs.transactionLogged = nil
	}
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
	return text, systemCommand(text) || adminQueryRE.MatchString(text)
}

// forSystem tells whether a query is a command for the catalogs.
func forSystem(query string) bool {
	text, err := cypher.StripComments(query)
	if err != nil {
		return false
	}
	prefix, text, _ := cypher.SplitPrefix(text)
	return !prefix.Explain && systemCommand(strings.TrimSpace(cypher.CanonicalShowCommand(text, "")))
}

func systemCommand(text string) bool {
	if command, err := cypher.ParseShowAccess(text); command != nil || err != nil {
		return true
	}
	if command, err := cypher.ParseUserCommand(text); command != nil || err != nil {
		return true
	}
	if command, err := cypher.ParseRoleCommand(text); command != nil || err != nil {
		return true
	}
	if command, err := cypher.ParseAuthRuleCommand(text); command != nil || err != nil {
		return true
	}
	if command, err := cypher.ParsePrivilegeCommand(text); command != nil || err != nil {
		return true
	}
	if command, err := cypher.ParseDatabaseCommand(text); command != nil || err != nil {
		return true
	}
	if command, err := cypher.ParseServerCommand(text); command != nil || err != nil {
		return true
	}
	return false
}

func transactionTypeError(next, previous string) error {
	return newStatementError("Neo.ClientError.Transaction.ForbiddenDueToTransactionType",
		fmt.Sprintf("Tried to execute %s after executing %s", next, previous))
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
	if databaseCommandRE.MatchString(text) && !canRunInTransaction(text) {
		return nil, true, newStatementError("Neo.ClientError.Transaction.ForbiddenDueToTransactionType",
			"This command cannot run in an explicit transaction. Use an auto-commit transaction: "+text)
	}
	if cs.adminTxn == nil {
		cs.adminTxn = &adminTransaction{}
	}
	if cs.adminTxn.view == nil {
		s.usersMu.RLock()
		cs.adminTxn.view = s.administrationViewLocked()
		s.usersMu.RUnlock()
	}
	result, handled, err := cs.adminTxn.view.administer(cs, query, params)
	if err == nil && handled && !strings.HasPrefix(strings.ToUpper(text), "SHOW") {
		cs.adminTxn.commands = append(cs.adminTxn.commands, adminCommand{query, params})
	}
	return result, handled, err
}

// canRunInTransaction reports whether a command on the catalog can run in an
// explicit transaction: one on a database or on an alias that does not wait.
func canRunInTransaction(text string) bool {
	if command, err := cypher.ParseDatabaseCommand(text); command != nil || err != nil {
		return err != nil || command.Wait == nil
	}
	command, err := cypher.ParseAliasCommand(text)
	return command != nil || err != nil
}

// administer executes a command on the view of a transaction. Commands on the
// catalog are only checked.
func (view *Server) administer(cs *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	text, _ := administrationCommand(query)
	if handled, err := view.catalog.add(text, params); handled {
		return &cypher.Result{}, true, err
	}
	return view.executeAdminQueryWithParams(cs, query, params)
}

// administrationViewLocked returns a server with a private copy of the users,
// roles and privileges. It saves nothing. The caller holds usersMu.
func (s *Server) administrationViewLocked() *Server {
	view := &Server{
		db: s.db, manager: s.manager, version: s.version,
		catalog:                    &catalogChanges{server: s, kinds: map[string]nameKind{}},
		users:                      copyUsers(s.users),
		rolePrivileges:             make(map[string][]Privilege, len(s.rolePrivileges)),
		immutableRoles:             make(map[string]bool, len(s.immutableRoles)),
		changedRoles:               maps.Clone(s.changedRoles),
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

// commitAdministration executes the commands of a transaction. It first checks
// them all again, as the users and the databases may have changed. Those on
// users take effect together. Those on databases run one after the other, and
// before them.
func (s *Server) commitAdministration(cs *connState) error {
	if cs.adminTxn == nil || len(cs.adminTxn.commands) == 0 {
		return nil
	}
	var catalog, users []adminCommand
	for _, command := range cs.adminTxn.commands {
		if text, _ := administrationCommand(command.query); databaseCommandRE.MatchString(text) {
			catalog = append(catalog, command)
		} else {
			users = append(users, command)
		}
	}
	if len(catalog) != 0 {
		s.usersMu.RLock()
		_, err := s.repeatAdministrationLocked(cs, cs.adminTxn.commands)
		s.usersMu.RUnlock()
		if err != nil {
			return err
		}
		for _, command := range catalog {
			if _, _, err := s.executeAdminQueryWithParams(cs, command.query, command.params); err != nil {
				return err
			}
		}
	}
	if len(users) == 0 {
		return nil
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	view, err := s.repeatAdministrationLocked(cs, users)
	if err != nil {
		return err
	}
	restore := s.rolesLocked()
	s.users, s.rolePrivileges, s.immutableRoles, s.authRules = view.users, view.rolePrivileges, view.immutableRoles, view.authRules
	s.changedRoles = view.changedRoles
	if err := s.persistUsersLocked(); err != nil {
		restore()
		return fmt.Errorf("persist user catalog: %w", err)
	}
	return nil
}

// repeatAdministrationLocked executes commands on a new view. The caller holds
// usersMu.
func (s *Server) repeatAdministrationLocked(cs *connState, commands []adminCommand) (*Server, error) {
	view := s.administrationViewLocked()
	for _, command := range commands {
		if _, _, err := view.administer(cs, command.query, command.params); err != nil {
			return nil, err
		}
	}
	return view, nil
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
		return "", restore, &statementError{"Neo.ClientError.Statement.SyntaxError", message, gqlstatus.New("42N79")}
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
		if cs.composite != nil && !strings.EqualFold(canonical, current) {
			selected, err := s.selectGraphOfComposite(cs, name, command)
			if err != nil {
				return "", restore, err
			}
			return command, selected, nil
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

// beginOnGraph starts a transaction on the graph of the session.
func (s *Server) beginOnGraph(cs *connState) error {
	if s.manager != nil && s.manager.IsCompositeDatabase(cs.database) {
		transaction, err := s.manager.BeginComposite(cs.database, cs.transactionID(), cs.txMetadata, cs.remoteBearerToken)
		if err != nil {
			return err
		}
		cs.composite, cs.txn, cs.txnDatabase = transaction, transaction.Root, cs.database
		return nil
	}
	database, err := s.selectedDB(cs)
	if err != nil {
		return err
	}
	cs.txn, cs.txnDatabase = database.BeginWorking(cs.transactionID()), cs.database
	return nil
}

// commitOnGraph commits a transaction. It returns the name of the database that
// can have changed, or "" if none has.
func (s *Server) commitOnGraph(cs *connState) (name string, err error) {
	transaction, composite := cs.txn, cs.composite
	cs.txn, cs.composite = nil, nil
	if composite != nil {
		return composite.Commit()
	}
	database, err := s.databaseNamed(cs.txnDatabase)
	if err != nil {
		return "", err
	}
	return cs.txnDatabase, database.CommitWorking(transaction)
}

// selectGraphOfComposite moves a transaction on a composite database to one of
// its graphs for a command.
func (s *Server) selectGraphOfComposite(cs *connState, name, command string) (restore func(), err error) {
	if s.manager.IsRemoteAlias(name) {
		return nil, errOtherDatabase
	}
	transaction, err := cs.composite.On(name)
	if err != nil {
		return nil, err
	}
	if !db.IsShowCommand(command) {
		if err := cs.composite.StartChange(name); err != nil {
			return nil, err
		}
	}
	root, session := cs.txn, cs.database
	cs.txn, cs.database = transaction, s.manager.CanonicalName(name)
	return func() { cs.txn, cs.database = root, session }, nil
}

// releaseGraph ends the use of a graph in a transaction without a commit.
func (s *Server) releaseGraph(cs *connState) {
	if cs.txn == nil {
		return
	}
	if cs.composite != nil {
		cs.composite.Rollback()
	} else if database, err := s.databaseNamed(cs.txnDatabase); err == nil {
		database.ReleaseWorkingTxnLocks(cs.txn)
	}
	cs.txn, cs.composite = nil, nil
}
