package boltserver

import (
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func verifyPassword(user User, password string) bool {
	if !userHasAuthProvider(user, "native") {
		return false
	}
	if user.PasswordHash == "" {
		return subtle.ConstantTimeCompare([]byte(user.Password), []byte(password)) == 1
	}
	salt, err := hex.DecodeString(user.PasswordSalt)
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(user.PasswordHash)
	return err == nil && subtle.ConstantTimeCompare(want, passwordDigest(user.PasswordVersion, password, salt)) == 1
}

func (s *Server) registerConnection(cs *connState) {
	if cs == nil {
		return
	}
	s.connectionsMu.Lock()
	defer s.connectionsMu.Unlock()
	if s.connections == nil {
		s.connections = make(map[string]map[string]any)
		s.connectionStates = make(map[string]*connState)
	}
	s.connections[cs.connectionID] = connectionMetadata(cs)
	s.connectionStates[cs.connectionID] = cs
}

func (s *Server) updateConnection(cs *connState) { s.registerConnection(cs) }

func (s *Server) unregisterConnection(id string) {
	s.connectionsMu.Lock()
	if state := s.connectionStates[id]; state != nil {
		state.remoteBearerToken = ""
	}
	delete(s.connections, id)
	delete(s.connectionStates, id)
	s.connectionsMu.Unlock()
}

func (s *Server) connectionSnapshot() []map[string]any {
	s.connectionsMu.RLock()
	defer s.connectionsMu.RUnlock()
	rows := make([]map[string]any, 0, len(s.connections))
	for id, values := range s.connections {
		copy := make(map[string]any, len(values))
		for key, value := range values {
			if key == "currentQueryProgress" {
				if progress, ok := value.(*cypher.QueryProgress); ok {
					value = progress.Snapshot()
				}
			}
			copy[key] = value
		}
		if state := s.connectionStates[id]; state != nil {
			copy["endedWith"], _ = state.endReason()
		}
		rows = append(rows, copy)
	}
	return rows
}

// visibleConnections returns the user's own connections, and those of other
// users whose transactions the user may see.
func (s *Server) visibleConnections(cs *connState) []map[string]any {
	visible := make([]map[string]any, 0)
	for _, connection := range s.connectionSnapshot() {
		database, _ := connection["database"].(string)
		username, _ := connection["username"].(string)
		if s.transactionPrivilegeAllows(cs, database, username, "SHOW TRANSACTION") {
			visible = append(visible, connection)
		}
	}
	return visible
}

func (s *Server) killConnections(requester *connState, ids []string) ([][]any, error) {
	rows := make([][]any, 0, len(ids))
	for _, id := range ids {
		s.connectionsMu.RLock()
		state := s.connectionStates[id]
		s.connectionsMu.RUnlock()
		if state == nil {
			rows = append(rows, []any{id, "n/a", "No connection found with this id"})
			continue
		}
		if requester != nil && requester.principal != state.principal &&
			!s.transactionPrivilegeAllows(requester, state.database, state.principal, "TERMINATE TRANSACTION") {
			return nil, fmt.Errorf("connection privilege does not cover user %q on database %q", state.principal, state.database)
		}
		state.terminate()
		rows = append(rows, []any{id, state.principal, "Connection found"})
	}
	return rows, nil
}

func connectionMetadata(cs *connState) map[string]any {
	metadata := make(map[string]any, len(cs.txMetadata))
	for key, value := range cs.txMetadata {
		metadata[key] = value
	}
	connection := map[string]any{
		"database":             cs.database,
		"connectionId":         cs.connectionID,
		"connectTime":          cs.connectTime,
		"connector":            cs.connector,
		"username":             cs.principal,
		"userAgent":            cs.userAgent,
		"serverAddress":        cs.serverAddress,
		"clientAddress":        cs.clientAddress,
		"currentQuery":         "",
		"idle":                 !cs.running && !cs.inTransaction(),
		"transactionNumber":    cs.transactionNumber.Load(),
		"transactionStarted":   cs.transactionStarted,
		"currentQueryProgress": cs.queryProgress,
		"metaData":             metadata,
	}
	if cs.running || len(cs.results) != 0 {
		connection["currentQuery"], connection["queryStarted"] = cs.currentQuery, cs.queryStarted
		connection["currentQueryId"], connection["parameters"] = cs.queryID, cs.currentParameters
	}
	return connection
}

// setCurrentQuery keeps a query and its parameters for the lists of
// transactions and for the query log.
func (cs *connState) setCurrentQuery(query string, parameters map[string]any) {
	cs.currentQuery, cs.currentParameters = cypher.HidePasswords(query, parameters)
	cs.hasPassword, cs.parameters = cs.currentQuery != query, parameters
	if cypher.HidesLiterals() {
		cs.currentQuery = cypher.HideLiterals(query)
	}
}

func (cs *connState) startTransaction() {
	cs.transactionNumber.Store(db.NextTransactionNumber())
	cs.transactionStarted = time.Now().UTC()
}

// transactionID identifies the most recent transaction of the connection.
func (cs *connState) transactionID() string {
	return db.TransactionID(cs.database, cs.connectionID, cs.transactionNumber.Load())
}

// findTransaction returns the connection whose most recent transaction has the
// given ID. That transaction may already be closed.
func (s *Server) findTransaction(id string) (connectionID string, state *connState) {
	s.connectionsMu.RLock()
	defer s.connectionsMu.RUnlock()
	for connectionID, state := range s.connectionStates {
		if strings.EqualFold(id, db.TransactionID(state.database, connectionID, state.transactionNumber.Load())) {
			return connectionID, state
		}
	}
	return "", nil
}

func (s *Server) listActiveLocksForQuery(requester *connState, database *db.DB, databaseName, queryID string) ([][]any, error) {
	for _, connection := range s.visibleConnections(requester) {
		connectionDatabase, _ := connection["database"].(string)
		if queryID == "" || connection["currentQueryId"] != queryID || !strings.EqualFold(connectionDatabase, databaseName) {
			continue
		}
		connectionID, _ := connection["connectionId"].(string)
		number, _ := connection["transactionNumber"].(uint64)
		return database.ListActiveLocks(db.TransactionID(connectionDatabase, connectionID, number)), nil
	}
	return [][]any{}, nil
}

// Serve accepts connections on l until the listener is closed or an accept error occurs; each connection is served in a
// new goroutine and does not block the others.
func (s *Server) Serve(l net.Listener) error { return s.serveAll(l, fromClient) }

// ServeWithoutLogin is Serve for a listener that only an administrator can
// reach. Its clients need no password and have all privileges.
func (s *Server) ServeWithoutLogin(l net.Listener) error { return s.serveAll(l, fromTrusted) }

func (s *Server) serveAll(l net.Listener, from origin) error {
	if s.loadError != nil {
		return s.loadError
	}
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go s.serve(conn, from)
	}
}

func (s *Server) selectedDB(cs *connState) (*db.DB, error) { return s.databaseNamed(cs.database) }

func (s *Server) databaseNamed(name string) (*db.DB, error) {
	if s.manager != nil {
		return s.manager.Session(name)
	}
	if s.db == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	return s.db, nil
}

func (s *Server) databaseForQuery(cs *connState, query string, params cypher.Params) (*db.DB, string, error) {
	fields := strings.Fields(strings.TrimSpace(query))
	startsWithUse := len(fields) > 0 && strings.EqualFold(fields[0], "USE")
	if len(fields) > 0 && (strings.EqualFold(fields[0], "CYPHER") || strings.EqualFold(fields[0], "EXPLAIN") || strings.EqualFold(fields[0], "PROFILE")) {
		if parsed, err := cypher.Parse(query); err == nil {
			_, startsWithUse, _ = cypher.ResolveUseDatabase(parsed, params)
		}
	}
	if !startsWithUse {
		name := cs.database
		if strings.TrimSpace(name) == "" {
			name = cypher.DefaultDatabaseName
		}
		if s.manager != nil {
			if s.manager.IsRemoteAlias(name) {
				return nil, name, nil
			}
			canonical := s.manager.CanonicalName(name)
			database, err := s.manager.Session(name)
			return database, canonical, err
		}
		database, err := s.selectedDB(cs)
		return database, name, err
	}
	q, err := cypher.Parse(query)
	if err != nil {
		return nil, "", err
	}
	name, hasUse, err := cypher.ResolveUseDatabase(q, params)
	if err != nil {
		// A top-level UNION may route each branch to a different constituent
		// database. Leave the session database selected here; Manager.QueryParams
		// performs branch-level routing after authorization. Other USE errors
		// (invalid parameters, malformed placement, etc.) remain fatal.
		if q.Union == nil || !cypher.UsesSeveralGraphs(err) {
			return nil, "", err
		}
		name, hasUse = cs.database, false
	}
	if !hasUse {
		name = cs.database
	}
	if strings.TrimSpace(name) == "" {
		name = cypher.DefaultDatabaseName
	}
	if s.manager != nil {
		if s.manager.IsRemoteAlias(name) {
			return nil, name, nil
		}
		canonical := s.manager.CanonicalName(name)
		database, err := s.manager.Session(name)
		return database, canonical, err
	}
	if hasUse && !cypher.IsDefaultDatabaseName(name) {
		return nil, "", &cypher.GraphNotFoundError{Name: name}
	}
	if hasUse {
		name = cypher.DefaultDatabaseName
	}
	database, err := s.selectedDB(cs)
	return database, name, err
}

// sessionDatabaseName returns the name of the database selected for the session,
// with a local alias resolved to its target.
func (s *Server) sessionDatabaseName(cs *connState) string {
	name := cs.database
	if strings.TrimSpace(name) == "" {
		name = cypher.DefaultDatabaseName
	}
	if s.manager != nil && !s.manager.IsRemoteAlias(name) {
		name = s.manager.CanonicalName(name)
	}
	return name
}

// connState is the per-connection session state: an optional explicit transaction and a buffered result awaiting PULL.
type connState struct {
	rest               rest
	transaction        *countedTransaction
	transactionLogged  func() // logs the end of the explicit transaction
	netConn            net.Conn
	database           string // selected database for this connection; the embedded store is named "neo4j"
	failed             bool   // a FAILURE was sent; messages are ignored until RESET
	failure            string // the message of the last FAILURE
	failureCode        string // its code
	helloComplete      bool   // HELLO succeeded on this Bolt connection
	statement          string // text of the last RUN
	version            boltVersion
	dialect            bolt.Dialect
	principal          string    // authenticated principal, empty for unauthenticated compatibility servers
	authPrincipal      string    // identity authenticated at HELLO, retained across Bolt impersonation
	remoteBearerToken  string    // verified Bolt bearer credential, held only for this connection lifetime
	outsider           *outsider // nil for a user with a password of this server
	roles              []string  // copied role names for the authenticated principal
	authRoles          []string  // authenticated roles retained while acting as another user
	impersonatedUser   string    // effective transaction principal selected via Bolt imp_user
	connectionID       string    // stable identifier for this accepted Bolt connection
	connectTime        string    // RFC3339 timestamp captured at accept time
	connector          string    // protocol connector name
	userAgent          string    // driver user agent announced in HELLO
	requiresLogon      bool      // Bolt 5.1+ separates authentication into LOGON
	logonComplete      bool      // LOGON succeeded on this Bolt connection
	serverAddress      string    // listener address
	clientAddress      string    // remote client address
	hasPassword        bool      // the current query has one
	currentQuery       string    // most recent RUN statement, for SHOW TRANSACTIONS introspection
	currentParameters  map[string]any
	parameters         map[string]any // of the most recent RUN statement, with its passwords
	queryStarted       time.Time      // start of the most recent RUN statement
	running            bool           // the most recent RUN statement has not finished
	transactionStarted time.Time      // start of the most recent transaction
	transactionNumber  atomic.Uint64  // unique number of the most recent transaction
	queryID            string         // unique ID of the most recent RUN statement
	queryProgress      *cypher.QueryProgress
	queryCancel        atomic.Pointer[queryCancellation]
	inbox              *inbox
	relayed            bool           // the client is another server of the cluster
	trusted            bool           // the client needs no login and has all privileges
	wantsRouting       bool           // the client lets the server pass its transactions to others
	hello              map[string]any // without the login
	relay              *relay         // nil before the first transaction on another server
	txMetadata         map[string]any
	notifications      notificationFilter       // for the current transaction
	txn                *db.WorkingTxn           // non-nil while inside BEGIN..COMMIT/ROLLBACK
	txnDatabase        string                   // the database of txn; a transaction on system can have one
	composite          *db.CompositeTransaction // has txn as its Root, on a composite database
	adminTxn           *adminTransaction        // non-nil on system, or after an administration command
	seen               seenByParts              // what parts of the transaction have seen on other graphs
	onlyReads          bool                     // the client began the transaction with the access mode READ
	usedGraph          bool                     // the transaction executed a query on a graph
	remoteTxn          db.RemoteTransaction
	remoteTxCancel     atomic.Pointer[remoteTransactionHandle]
	txOpen             atomic.Bool // transaction lifecycle visible to the admin registry
	timeLimit          atomic.Pointer[timeLimit]
	terminated         atomic.Bool              // set by TERMINATE TRANSACTIONS until rollback/reset
	results            map[int64]*pendingResult // results that are not fully read, by query ID
	bookmark           bolt.Bookmark            // what the client knew when the current transaction began
	queries            int64                    // queries run in this transaction; the last one has the ID queries-1
}

type remoteTransactionHandle struct{ transaction db.RemoteTransaction }

// clearResults forgets open results. Query IDs start again from zero.
func (cs *connState) clearResults() {
	for _, result := range cs.results {
		result.close()
	}
	cs.results, cs.queries = nil, 0
}

// pendingResult holds one result set and its streaming cursor so PULL_N can emit it in blocks rather than all at once.
type pendingResult struct {
	cols    []string
	rows    [][]any
	summary map[string]any
	off     int
	dialect bolt.Dialect
	// available is when the query finished and its rows became available.
	available time.Time
	// live makes the rows after those in rows, or is nil.
	live *cypher.LiveRows
	// failure comes in place of the rows, or is nil.
	failure error
}

func (r *pendingResult) close() {
	if r.live != nil {
		r.live.Close()
		r.live = nil
	}
}

// executeQuery runs a statement either inside the active explicit transaction (against its working copy, so writes are
// buffered and visible to later statements in the same transaction) or as an auto-commit statement.
// executeTransactionCommand runs a schema or SHOW command in an explicit
// transaction.
func (s *Server) executeTransactionCommand(cs *connState, query string, params cypher.Params) (*cypher.Result, error) {
	if db.IsShowCommand(query) {
		if result, handled, err := s.executeAdminQueryWithParams(cs, query, params); handled {
			return result, err
		}
	}
	database, err := s.selectedDB(cs)
	if err != nil {
		return nil, err
	}
	if cs.composite != nil && !db.IsShowCommand(query) {
		if err := cs.composite.StartChange(s.sessionDatabaseName(cs)); err != nil {
			return nil, err
		}
	}
	return database.QueryWorkingCommand(cs.txn, query, params)
}

func (s *Server) executeQuery(cs *connState, query string, params cypher.Params) (*cypher.Result, error) {
	if params == nil {
		params = cypher.Params{}
	}
	params[cypher.ShowTableParam] = cypher.ShowTable(func(command string, params cypher.Params) (*cypher.Result, error) {
		return s.showTableOf(cs, command, params)
	})
	if s.restricts(cs) {
		params[cypher.ExecutionCatalogParam] = s.executionCatalog(cs)
	}
	if result, handled, err := s.planAdministration(cs, query, params); handled {
		return result, err
	}
	if cs.remoteTxn == nil && cs.inTransaction() {
		if res, handled, err := s.executeAdministrationInTransaction(cs, query, params); handled {
			return res, err
		}
	}
	// A transaction on system has no graph, so other commands execute as usual.
	_, upgrades := systemUpgradeProcedureCall(query)
	if !cs.inTransaction() || upgrades || strings.EqualFold(cs.database, "system") {
		if res, handled, err := s.executeAdminQueryWithParams(cs, query, params); handled {
			return res, err
		}
	}
	if strings.EqualFold(cs.database, "system") {
		if result, handled, err := s.executeOnSystem(cs, query, params); handled {
			return result, err
		}
	}
	if cs.txn != nil {
		cs.usedGraph = true
		if db.IsDatabaseCommand(query) {
			return s.executeTransactionCommand(cs, query, params)
		}
		q, err := cypher.Parse(query)
		if err != nil {
			return nil, err
		}
		if err := db.CheckWorkingQuery(q); err != nil {
			return nil, err
		}
		if cs.composite != nil {
			return cs.composite.Query(q, query, s.withRoutedDatabaseAuthorization(cs, params))
		}
		name, hasUse, err := cypher.ResolveUseDatabase(q, params)
		if q.Union != nil && s.manager != nil && cypher.UsesSeveralGraphs(err) {
			if err := s.extendTransaction(cs); err != nil {
				return nil, err
			}
			return cs.composite.Query(q, query, s.withRoutedDatabaseAuthorization(cs, params))
		}
		if err != nil {
			return nil, err
		}
		if hasUse {
			current := cs.database
			if s.manager != nil {
				current = s.manager.CanonicalName(current)
				name = s.manager.CanonicalName(name)
			}
			if !strings.EqualFold(name, current) {
				if known := s.manager != nil && (s.manager.HasDatabase(name) || s.manager.IsRemoteAlias(name)); !known {
					return nil, &cypher.GraphNotFoundError{Name: name}
				}
				if err := s.extendTransaction(cs); err != nil {
					return nil, err
				}
				return cs.composite.Query(q, query, s.withRoutedDatabaseAuthorization(cs, params))
			}
		}
		params[cypher.ResolvedDatabaseParam] = s.sessionDatabaseName(cs)
		database, dbErr := s.selectedDB(cs)
		if dbErr != nil {
			return nil, dbErr
		}
		params[cypher.DatabaseListActiveLocksParam] = func(queryID string) ([][]any, error) {
			return s.listActiveLocksForQuery(cs, database, cs.database, queryID)
		}
		// The router reads the authorization from params, so it comes second.
		params = s.withRoutedDatabaseAuthorization(cs, params)
		if s.manager != nil {
			params = s.manager.WithSubqueryRouter(params)
		}
		return database.RunWorking(cs.txn, q, query, params)
	}
	if cs.remoteTxn != nil {
		q, err := cypher.Parse(query)
		if err != nil {
			return nil, err
		}
		if err := db.CheckWorkingQuery(q); err != nil {
			return nil, err
		}
		name, hasUse, err := cypher.ResolveUseDatabase(q, params)
		if err != nil {
			return nil, err
		}
		if hasUse && !strings.EqualFold(name, cs.database) {
			return nil, errOtherDatabase
		}
		return cs.remoteTxn.Query(query, params)
	}
	d, _, err := s.databaseForQuery(cs, query, params)
	if err != nil {
		return nil, err
	}
	params = s.withRoutedDatabaseAuthorization(cs, params)
	if s.manager != nil {
		return s.manager.QueryParams(cs.database, query, params)
	}
	return d.QueryParams(query, params)
}
