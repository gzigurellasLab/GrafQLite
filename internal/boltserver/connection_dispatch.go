package boltserver

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func (s *Server) dispatchHello(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) bool {
	auth := helloAuth(ps)
	cs.requiresLogon = !cs.version.before(boltVersion{5, 1})
	cs.remoteBearerToken = ""
	if !cs.requiresLogon {
		if err := s.authenticateBolt(cs, auth); err != nil {
			s.sendFailure(w, cs, boltAuthErrorCode(err), err.Error())
			return false
		}
		cs.logonComplete = true
	}
	if userAgent, ok := auth["user_agent"].(string); ok {
		cs.userAgent = userAgent
		s.updateConnection(cs)
	}
	cs.helloComplete = true
	answer := map[string]any{
		"server":        neo4jServerAgent(s.version),
		"connection_id": cs.connectionID,
	}
	if cs.namesHomeDatabase() {
		answer["hints"] = map[string]any{"ssr.enabled": true}
	}
	cs.dialect = bolt.DialectFor(cs.version.major)
	if patches, _ := auth["patch_bolt"].([]any); cs.version.major == 4 && slices.Contains(patches, any("utc")) {
		cs.dialect.UTCDateTimes = true
		answer["patch_bolt"] = []any{"utc"}
	}
	s.sendSuccessMap(w, answer)
	return true
}

// namesHomeDatabase reports whether the server tells a client which database it
// used for a request that names none. Drivers then need no extra request.
func (cs *connState) namesHomeDatabase() bool {
	return !cs.version.before(boltVersion{5, 8})
}

// databaseNotice returns the metadata that names the database of a RUN or BEGIN.
func (s *Server) databaseNotice(cs *connState, request any) map[string]any {
	metadata := map[string]any{}
	if _, named := databaseNameFromMetadata(request); !named && cs.namesHomeDatabase() {
		metadata["db"] = s.sessionDatabaseName(cs)
	}
	return metadata
}

func (s *Server) dispatchLogon(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) bool {
	auth, _ := fieldAt(ps, 0).(map[string]any)
	if err := s.authenticateBolt(cs, auth); err != nil {
		s.sendFailure(w, cs, boltAuthErrorCode(err), err.Error())
		return false
	}
	cs.logonComplete = true
	s.sendSuccessMap(w, map[string]any{})
	return true
}

// dispatchLogoff ends the authentication, so that another user can log on.
func (s *Server) dispatchLogoff(w *bufio.Writer, cs *connState) {
	cs.logonComplete = false
	cs.principal, cs.authPrincipal, cs.remoteBearerToken = "", "", ""
	cs.roles, cs.authRoles = nil, nil
	cs.database = s.homeDatabase(cs)
	s.updateConnection(cs)
	s.sendSuccessMap(w, map[string]any{})
}

// dispatchTelemetry accepts the report of the driver API that a client uses.
// The server does not keep it.
func (s *Server) dispatchTelemetry(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) {
	if api, ok := ps.Fields[0].(int64); !ok || api < 0 || api > 3 {
		s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", fmt.Sprintf("Unknown driver interface type %v", ps.Fields[0]))
		return
	}
	s.sendSuccessMap(w, map[string]any{})
}

func (s *Server) authenticateBolt(cs *connState, auth map[string]any) error {
	if !s.authEnabled() {
		return nil
	}
	principal, _ := auth["principal"].(string)
	credentials, _ := auth["credentials"].(string)
	scheme, _ := auth["scheme"].(string)
	var user User
	var ok bool
	if strings.EqualFold(scheme, "bearer") {
		realm, _ := auth["realm"].(string)
		authCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		provider, claims, verified := s.verifyOIDCBearer(authCtx, realm, credentials)
		cancel()
		if verified {
			if subject, valid := claims["sub"].(string); valid {
				principal, user, ok = s.lookupOIDCUser(provider, subject, claims)
			}
		}
	} else {
		user, ok = s.lookupUser(principal)
		ok = ok && verifyPassword(user, credentials)
	}
	if !ok || user.Suspended {
		return fmt.Errorf("invalid credentials")
	}
	if strings.EqualFold(scheme, "bearer") {
		cs.remoteBearerToken = credentials
	}
	if home := strings.TrimSpace(user.HomeDatabase); home != "" {
		if s.manager == nil {
			if !strings.EqualFold(home, "gql") {
				return fmt.Errorf("home database is unavailable")
			}
		} else if _, err := s.manager.Get(home); err != nil {
			return fmt.Errorf("home database is unavailable")
		}
	}
	cs.principal = principal
	cs.roles = append([]string(nil), user.Roles...)
	cs.authPrincipal = principal
	cs.authRoles = append([]string(nil), user.Roles...)
	if strings.TrimSpace(user.HomeDatabase) != "" {
		cs.database = s.homeDatabase(cs)
	}
	s.updateConnection(cs)
	return nil
}

func boltAuthErrorCode(err error) string {
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "invalid credentials") {
		return "Neo.ClientError.Security.Unauthorized"
	}
	if strings.Contains(message, "home database is unavailable") {
		return "Neo.ClientError.Database.DatabaseNotFound"
	}
	return boltErrorCode(err)
}

// dispatchRoute implements Bolt 4.3+'s ROUTE message. Drivers using neo4j://
// request this metadata directly; the older CALL dbms.routing procedure is a
// separate Cypher entry point over RUN/PULL.
func (s *Server) dispatchRoute(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) bool {
	context, ok := ps.Fields[0].(map[string]any)
	if !ok {
		s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", "ROUTE routing context must be a dictionary")
		return true
	}
	namesDatabase := !cs.version.before(boltVersion{4, 4})
	if name, ok := ps.Fields[2].(string); ok && !namesDatabase {
		ps.Fields[2] = map[string]any{"db": name}
	}
	if ps.Fields[2] != nil {
		metadata, ok := ps.Fields[2].(map[string]any)
		if !ok {
			s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", "ROUTE metadata must be a dictionary")
			return true
		}
		restoreIdentity, err := s.applyBoltImpersonation(cs, metadata)
		if err != nil {
			s.sendFailure(w, cs, "Neo.ClientError.Security.Forbidden", err.Error())
			return true
		}
		if restoreIdentity != nil {
			defer restoreIdentity()
		}
	}
	databaseName := s.requestedDatabase(cs, fieldAt(ps, 2))
	if s.authEnabled() && !s.databaseNameVisibleTo(cs, databaseName) {
		s.sendFailure(w, cs, "Neo.ClientError.Database.DatabaseNotFound", fmt.Sprintf("database %q does not exist", databaseName))
		return true
	}
	s.awaitPendingDatabases(databaseName)
	if err := s.selectDatabase(cs, map[string]any{"db": databaseName}); err != nil {
		s.sendFailure(w, cs, boltErrorCode(err), err.Error())
		return true
	}
	address, _ := context["address"].(string)
	if strings.TrimSpace(address) == "" {
		address = cs.serverAddress
	}
	var ttl int64 = 300
	var servers []map[string]any
	if s.manager != nil {
		var err error
		ttl, servers, err = s.manager.RoutingTable(databaseName, address)
		if err != nil {
			s.sendFailure(w, cs, boltErrorCode(err), err.Error())
			return true
		}
	} else {
		if s.db == nil {
			s.sendFailure(w, cs, "Neo.ClientError.Database.DatabaseNotFound", "database is unavailable")
			return true
		}
		addresses := []any{address}
		writers := addresses
		if s.db.ReadOnly() {
			writers = []any{}
		}
		servers = []map[string]any{{"role": "ROUTE", "addresses": addresses}, {"role": "READ", "addresses": addresses}, {"role": "WRITE", "addresses": writers}}
	}
	serverValues := make([]any, len(servers))
	for index := range servers {
		serverValues[index] = servers[index]
	}
	table := map[string]any{"ttl": ttl, "servers": serverValues}
	if namesDatabase {
		table["db"] = databaseName
	}
	s.sendSuccessMap(w, map[string]any{"rt": table})
	return true
}

func (s *Server) dispatchRun(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) bool {
	if !cs.inTransaction() {
		cs.clearResults()
	}
	if cs.terminated.Load() {
		s.sendFailure(w, cs, "Neo.ClientError.Transaction.Terminated", "The transaction has been terminated.")
		return true
	}
	// Privilege checks read the text of a query, so they have to see it as the
	// parser does.
	if text, ok := fieldAt(ps, 0).(string); ok {
		decoded, err := cypher.DecodeUnicodeEscapes(text)
		if err != nil {
			s.sendFailure(w, cs, boltErrorCode(err), err.Error())
			return true
		}
		ps.Fields[0] = decoded
	}
	implicitTransaction := !cs.inTransaction()
	if implicitTransaction && !s.receiveBookmarks(w, cs, fieldAt(ps, 2), `Illegal value for field "metadata": `) {
		return true
	}
	restoreIdentity, err := s.applyBoltImpersonation(cs, fieldAt(ps, 2))
	if err != nil {
		s.sendFailure(w, cs, "Neo.ClientError.Security.Forbidden", err.Error())
		return true
	}
	if implicitTransaction && restoreIdentity != nil {
		defer restoreIdentity()
	}
	if implicitTransaction {
		statement, _ := fieldAt(ps, 0).(string)
		parameters, _ := fieldAt(ps, 1).(map[string]any)
		s.awaitStatementDatabases(s.requestedDatabase(cs, fieldAt(ps, 2)), statement, parameters)
	}
	err = s.selectDatabase(cs, fieldAt(ps, 2))
	if err == nil && implicitTransaction {
		err = s.checkBookmark(cs)
	}
	if err != nil {
		s.sendFailure(w, cs, boltErrorCode(err), err.Error())
		return true
	}
	query, _ := fieldAt(ps, 0).(string)
	params := cypher.Params{}
	if m, ok := fieldAt(ps, 1).(map[string]any); ok {
		decoded, err := cs.dialect.Decode(m)
		if err != nil {
			s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", "Illegal value for field \"params\": "+err.Error())
			return true
		}
		params = decoded.(map[string]any)
	}
	cs.setCurrentQuery(query, maps.Clone(params))
	cs.queryID = fmt.Sprintf("query-%d", s.querySequence.Add(1))
	cs.queryStarted = time.Now().UTC()
	if implicitTransaction {
		cs.startTransaction()
	}
	cs.queryProgress = &cypher.QueryProgress{}
	cs.running = true
	s.updateConnection(cs)
	defer func() {
		cs.running = false
		cs.queryProgress = nil
		s.updateConnection(cs)
	}()
	if implicitTransaction {
		cs.txMetadata = boltTransactionMetadata(fieldAt(ps, 2))
	} else if cs.txMetadata == nil {
		cs.txMetadata = map[string]any{}
	}
	s.updateConnection(cs)
	if reloadTLS := s.configuredTLSReloader(); reloadTLS != nil {
		params[cypher.DatabaseTLSReloadParam] = reloadTLS
	}
	params[cypher.TransactionMetadataParam] = cs.txMetadata
	delete(params, cypher.RemoteBearerTokenParam)
	if cs.remoteBearerToken != "" {
		params[cypher.RemoteBearerTokenParam] = cs.remoteBearerToken
	}
	delete(params, cypher.LoadCSVSourceCacheParam)
	if s.authEnabled() {
		if parsed, err := cypher.Parse(query); err == nil && cypher.HasLoadCSV(parsed) && cypher.WriteTokens(parsed).DynamicLabelOrType {
			cache := cypher.NewLoadCSVSourceCache()
			params[cypher.LoadCSVSourceCacheParam] = cache
			defer func() { _ = cache.Close() }()
		}
	}
	command, restoreDatabase, err := s.selectCommandDatabase(cs, query)
	if err != nil {
		if implicitTransaction {
			cs.txMetadata = nil
			s.updateConnection(cs)
		}
		s.sendFailure(w, cs, boltErrorCode(err), err.Error())
		return true
	}
	defer restoreDatabase()
	query = command
	if err := s.authorizeQueryWithParams(cs, query, params); err != nil {
		if implicitTransaction {
			cs.txMetadata = nil
			s.updateConnection(cs)
		}
		s.sendFailure(w, cs, boltErrorCode(err), err.Error())
		return true
	}
	// Authorization may try the query on a snapshot. Those changes do not count.
	params[cypher.QueryProgressParam] = cs.queryProgress
	// Reserved server-owned context consumed by introspection procedures.
	params["__gql.principal"] = cs.principal
	if cs.principal != "" {
		params["__gql.roles"] = append([]string(nil), cs.roles...)
	}
	if s.authEnabled() {
		// Roles belong to the authenticated principal, independently of whether
		// the server routes to one standalone file or a managed file catalog.
		params["__gql.showCurrentUserRoles"] = true
	}
	if database, databaseName, err := s.databaseForQuery(cs, query, params); err == nil && database != nil {
		info := database.Info()
		params["__gql.databaseInfo"] = map[string]any{
			"id":           info.ID,
			"name":         databaseName,
			"creationDate": info.CreationDate,
		}
		params["__gql.indexNames"] = database.IndexNames()
		params[cypher.DatabaseListActiveLocksParam] = func(queryID string) ([][]any, error) {
			return s.listActiveLocksForQuery(cs, database, databaseName, queryID)
		}
	}
	params["__gql.connection"] = map[string]any{
		"connectionId":      cs.connectionID,
		"transactionNumber": cs.transactionNumber.Load(),
		"connectTime":       cs.connectTime,
		"connector":         cs.connector,
		"username":          cs.principal,
		"userAgent":         cs.userAgent,
		"serverAddress":     cs.serverAddress,
		"clientAddress":     cs.clientAddress,
	}
	params["__gql.currentQuery"] = query
	params["__gql.connections"] = s.visibleConnections(cs)
	params[db.ActiveLockCountParam] = func(name, transactionID string) int64 {
		database := s.db
		if s.manager != nil {
			database, _ = s.manager.Get(name)
		}
		if database == nil {
			return 0
		}
		return int64(len(database.ListActiveLocks(transactionID)))
	}
	params["__gql.listTransactions"] = func() ([][]any, error) {
		rows := make([][]any, 0)
		for _, connection := range s.visibleConnections(cs) {
			if connection["idle"] == true {
				continue
			}
			database, _ := connection["database"].(string)
			username, _ := connection["username"].(string)
			connectionID, _ := connection["connectionId"].(string)
			number, _ := connection["transactionNumber"].(uint64)
			elapsedMillis := int64(0)
			if started, ok := connection["transactionStarted"].(time.Time); ok && !started.IsZero() {
				elapsedMillis = time.Since(started).Milliseconds()
				if elapsedMillis < 0 {
					elapsedMillis = 0
				}
			}
			metadata, _ := connection["metaData"].(map[string]any)
			if metadata == nil {
				metadata = map[string]any{}
			}
			rows = append(rows, []any{
				db.TransactionID(database, connectionID, number), username, metadata,
				db.TransactionStartTime(connection), connection["connector"], connection["clientAddress"], nil,
				connection["currentQueryId"], connection["currentQuery"], int64(0), "Running", map[string]any{},
				elapsedMillis, nil, nil, nil, nil, nil, nil, nil, connectionID, nil, database, nil,
			})
		}
		return rows, nil
	}
	params["__gql.killConnections"] = func(ids []string) ([][]any, error) {
		return s.killConnections(cs, ids)
	}
	params["__gql.killTransactions"] = func(ids []string, kind string) ([][]any, error) {
		rows := make([][]any, 0, len(ids))
		for _, id := range ids {
			connectionID := ""
			for _, connection := range s.connectionSnapshot() {
				database, _ := connection["database"].(string)
				current, _ := connection["connectionId"].(string)
				number, _ := connection["transactionNumber"].(uint64)
				if connection["idle"] == true {
					continue
				}
				if kind == "transaction" && strings.EqualFold(id, db.TransactionID(database, current, number)) ||
					kind == "query" && connection["currentQueryId"] == id {
					connectionID = current
				}
			}
			if connectionID == "" {
				rows = append(rows, []any{id, "n/a", "No transaction found with this id"})
				continue
			}
			killed, err := s.killConnections(cs, []string{connectionID})
			if err != nil {
				return nil, err
			}
			if len(killed) == 0 {
				rows = append(rows, []any{id, "n/a", "No transaction found with this id"})
				continue
			}
			message := "Transaction terminated"
			if strings.Contains(fmt.Sprint(killed[0][2]), "No connection found") {
				message = "No transaction found with this id"
			} else if fmt.Sprint(killed[0][2]) == "Connection found" {
				message = "Transaction found"
			}
			rows = append(rows, []any{id, killed[0][1], message})
		}
		return rows, nil
	}
	cancel := &queryCancellation{}
	cs.queryCancel.Store(cancel)
	params["__gql.cancel"] = cancel
	res, qerr := s.executeQuery(cs, query, params)
	cs.queryCancel.Store(nil)
	restoreDatabase()
	if implicitTransaction {
		cs.txMetadata = nil
	}
	s.updateConnection(cs)
	if qerr != nil {
		s.sendFailure(w, cs, boltErrorCode(qerr), qerr.Error())
		return true
	}
	// The summary names the session database, even when the query has a USE clause.
	summary := map[string]any{
		"db":   s.sessionDatabaseName(cs),
		"type": cypher.QueryType(query, len(res.Columns) != 0),
	}
	if counts := cs.queryProgress.UpdateCounts(); counts != nil {
		if cs.version.major < 5 {
			delete(counts, "contains-updates")
		}
		summary["stats"] = counts
	} else if res.SystemUpdates != 0 {
		summary["stats"] = map[string]any{"system-updates": int64(res.SystemUpdates), "contains-system-updates": true}
	}
	if res.Profile != nil {
		summary["profile"] = boltProfileMetadata(res.Profile)
	} else if res.Plan != nil {
		summary["plan"] = res.Plan
	}
	statuses := append([]any(nil), res.Statuses...)
	statuses = append(statuses, s.queryNotifications(cs, query, params)...)
	// Notifications are result-summary metadata, so they travel with the
	// terminal PULL SUCCESS rather than the RUN SUCCESS response.
	rows := res.WireRows()
	addStatuses(summary, cs.version, statuses, len(res.Columns), len(rows), res.Plan != nil && res.Profile == nil)
	result := &pendingResult{cols: res.Columns, rows: rows, summary: summary, dialect: cs.dialect, available: time.Now()}
	fields := make([]any, len(res.Columns))
	for i, c := range res.Columns {
		fields[i] = c
	}
	meta := map[string]any{}
	if implicitTransaction {
		meta = s.databaseNotice(cs, fieldAt(ps, 2))
	}
	meta["fields"], meta["t_first"] = fields, result.available.Sub(cs.queryStarted).Milliseconds()
	if cs.results == nil {
		cs.results = make(map[int64]*pendingResult)
	}
	cs.results[cs.queries] = result
	if implicitTransaction {
		s.addBookmark(cs, summary, query)
	} else {
		meta["qid"] = cs.queries
	}
	cs.queries++
	s.sendSuccessMap(w, meta)
	return true
}

// Cypher's internal PROFILE measurements are accumulated in microseconds.
// Bolt plan metadata represents per-operator time in milliseconds, so convert
// only at the wire boundary and leave the embedded Result API precise. Copy
// recursively so adapting protocol metadata never mutates the Cypher result.
func boltProfileMetadata(profile map[string]any) map[string]any {
	converted := make(map[string]any, len(profile))
	for key, value := range profile {
		switch typed := value.(type) {
		case int64:
			if key == "time" {
				converted[key] = typed / 1000
			} else {
				converted[key] = typed
			}
		case map[string]any:
			if key == "args" {
				arguments := make(map[string]any, len(typed))
				for argument, value := range typed {
					arguments[argument] = value
				}
				converted[key] = arguments
			} else {
				converted[key] = boltProfileMetadata(typed)
			}
		case []any:
			children := make([]any, len(typed))
			for index, child := range typed {
				if childProfile, ok := child.(map[string]any); ok {
					children[index] = boltProfileMetadata(childProfile)
				} else {
					children[index] = child
				}
			}
			converted[key] = children
		default:
			converted[key] = value
		}
	}
	// Neo4j exposes runtime counters both through ProfiledPlan's typed fields
	// and in the operator's Arguments map. Keep the typed fields above, and
	// mirror the counters into Bolt arguments so drivers inspecting Arguments()
	// see the same metadata shape. Page-cache values are explicitly zero for
	// this in-memory query execution path.
	if args, ok := converted["args"].(map[string]any); ok {
		for source, target := range map[string]string{
			"rows": "Rows", "dbHits": "DbHits",
			"pageCacheHits": "PageCacheHits", "pageCacheMisses": "PageCacheMisses",
		} {
			if value, exists := converted[source]; exists {
				args[target] = value
			}
		}
		converted["args"] = args
	}
	assignBoltProfilePlanIDs(converted)
	return converted
}

func assignBoltProfilePlanIDs(profile map[string]any) {
	if profile == nil {
		return
	}
	var visit func(map[string]any)
	var id int64
	visit = func(operator map[string]any) {
		if operator == nil {
			return
		}
		args, _ := operator["args"].(map[string]any)
		if args == nil {
			args = make(map[string]any)
			operator["args"] = args
		}
		args["Id"] = id
		id++
		children, _ := operator["children"].([]any)
		// Outer hash-join plan arguments are numbered from the bound input
		// side first, even when the PROFILE tree exposes the optional branch
		// first in Children(). Neo4j assigns IDs in depth-first pre-order, so
		// visit the complete bound subtree before the optional subtree.
		if operator["operatorType"] == "NodeRightOuterHashJoin" && len(children) == 2 {
			children = []any{children[1], children[0]}
		}
		// Cartesian-product inputs are numbered in reverse of the displayed
		// child order by Neo4j's logical plan builder.
		if operator["operatorType"] == "CartesianProduct" && len(children) == 2 {
			children = []any{children[1], children[0]}
		}
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				visit(nested)
			}
		}
	}
	visit(profile)
}

// dispatchStreaming handles PULL and DISCARD.
func (s *Server) dispatchStreaming(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) {
	n, qid, err := streamingRequest(ps)
	if err != nil {
		// As in Neo4j, a malformed request does not affect the open result.
		s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", err.Error())
		cs.failed = false
		return
	}
	if qid == lastQuery {
		qid = max(cs.queries-1, 0)
	}
	result := cs.results[qid]
	if result == nil {
		s.sendFailure(w, cs, "Neo.ClientError.Request.InvalidFormat", fmt.Sprintf("No such statement: %d", qid))
		return
	}
	if s.stream(w, result, n, ps.Tag == msgDiscardAll) {
		delete(cs.results, qid)
		if cs.inTransaction() {
			s.updateConnection(cs) // the query is not the current one any more
		}
	}
}

const (
	allRecords = -1 // the value of "n" that asks for every record
	lastQuery  = -1 // the value of "qid" that means the most recent query
)

// streamingRequest reads how many records a PULL or DISCARD asks for, and from
// which query.
func streamingRequest(ps *bolt.PackStruct) (n, qid int64, err error) {
	metadata, ok := ps.Fields[0].(map[string]any)
	if !ok {
		return 0, 0, fmt.Errorf(`Illegal value for field "meta": Expected a map`)
	}
	value := metadata["n"]
	if value == nil {
		return 0, 0, fmt.Errorf(`Illegal value for field "meta": Illegal value for field "n": Expected value to be non-null`)
	}
	if n, ok = value.(int64); !ok {
		return 0, 0, fmt.Errorf(`Illegal value for field "meta": Illegal value for field "n": Expected long`)
	}
	if n < 1 && n != allRecords {
		return 0, 0, fmt.Errorf(`Illegal value for field "meta": Illegal value for field "n": Expecting size to be at least 1, but got: %d`, n)
	}
	qid = lastQuery
	if value := metadata["qid"]; value != nil {
		if qid, ok = value.(int64); !ok {
			return 0, 0, fmt.Errorf(`Illegal value for field "meta": Illegal value for field "qid": Expected long`)
		}
	}
	return n, qid, nil
}

func (s *Server) dispatchTransaction(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) bool {
	switch ps.Tag {
	case msgBegin:
		cs.startTransaction()
		if !s.receiveBookmarks(w, cs, fieldAt(ps, 0), "") {
			return true
		}
		restoreIdentity, err := s.applyBoltImpersonation(cs, fieldAt(ps, 0))
		if err != nil {
			s.sendFailure(w, cs, "Neo.ClientError.Security.Forbidden", err.Error())
			return true
		}
		cs.txMetadata = boltTransactionMetadata(fieldAt(ps, 0))
		s.awaitPendingDatabases(s.requestedDatabase(cs, fieldAt(ps, 0)))
		err = s.selectDatabase(cs, fieldAt(ps, 0))
		if err == nil {
			err = s.checkBookmark(cs)
		}
		if err != nil {
			cs.txMetadata = nil
			if restoreIdentity != nil {
				restoreIdentity()
			}
			s.sendFailure(w, cs, boltErrorCode(err), err.Error())
			return true
		}
		if s.manager != nil && s.manager.IsRemoteAlias(cs.database) {
			transaction, err := s.manager.BeginRemoteTransactionWithMetadata(cs.database, cs.txMetadata, cs.remoteBearerToken)
			if err != nil {
				cs.txMetadata = nil
				if restoreIdentity != nil {
					restoreIdentity()
				}
				s.sendFailure(w, cs, boltErrorCode(err), err.Error())
				return true
			}
			cs.remoteTxn = transaction
			cs.remoteTxCancel.Store(&remoteTransactionHandle{transaction: transaction})
			cs.txOpen.Store(true)
			cs.terminated.Store(false)
			cs.clearResults()
			s.updateConnection(cs)
			s.sendSuccessMap(w, s.databaseNotice(cs, fieldAt(ps, 0)))
			return true
		}
		if strings.EqualFold(cs.database, "system") {
			cs.adminTxn = &adminTransaction{}
			cs.txOpen.Store(true)
			cs.terminated.Store(false)
			cs.clearResults()
			s.updateConnection(cs)
			s.sendSuccessMap(w, s.databaseNotice(cs, fieldAt(ps, 0)))
			return true
		}
		d, err := s.selectedDB(cs)
		if err != nil {
			cs.txMetadata = nil
			if restoreIdentity != nil {
				restoreIdentity()
			}
			s.sendFailure(w, cs, boltErrorCode(err), err.Error())
			return true
		}
		cs.txn = d.BeginWorking(cs.transactionID())
		cs.txOpen.Store(true)
		cs.terminated.Store(false)
		cs.clearResults()
		s.updateConnection(cs)
		s.sendSuccessMap(w, s.databaseNotice(cs, fieldAt(ps, 0)))

	case msgCommit:
		cs.clearResults() // a result cannot be read after its transaction
		if cs.terminated.Load() {
			if cs.remoteTxn != nil {
				_ = cs.remoteTxn.Rollback()
				cs.remoteTxn = nil
				cs.remoteTxCancel.Store(nil)
			}
			if cs.txn != nil {
				if d, err := s.selectedDB(cs); err == nil {
					d.ReleaseWorkingTxnLocks(cs.txn)
				}
			}
			cs.txn = nil
			cs.closeTransaction()
			cs.terminated.Store(false)
			cs.txMetadata = nil
			s.clearBoltImpersonation(cs)
			s.updateConnection(cs)
			s.sendFailure(w, cs, "Neo.ClientError.Transaction.Terminated", "The transaction has been terminated.")
			return true
		}
		if cs.remoteTxn != nil {
			transaction := cs.remoteTxn
			cs.remoteTxn = nil
			cs.remoteTxCancel.Store(nil)
			cs.closeTransaction()
			cs.txMetadata = nil
			s.clearBoltImpersonation(cs)
			s.updateConnection(cs)
			if err := transaction.Commit(); err != nil {
				s.sendFailure(w, cs, boltErrorCode(err), err.Error())
				return true
			}
			if s.manager != nil {
				if err := s.manager.SyncSecondaryReplicas(cs.database); err != nil {
					s.sendFailure(w, cs, boltErrorCode(err), fmt.Sprintf("primary transaction committed but secondary replication failed: %v", err))
					return true
				}
			}
			s.sendSuccessMap(w, map[string]any{})
			return true
		}
		if err := s.commitAdministration(cs); err != nil {
			if cs.txn != nil {
				if d, dbErr := s.selectedDB(cs); dbErr == nil {
					d.ReleaseWorkingTxnLocks(cs.txn)
				}
			}
			cs.txn = nil
			cs.closeTransaction()
			cs.txMetadata = nil
			s.clearBoltImpersonation(cs)
			s.updateConnection(cs)
			s.sendFailure(w, cs, boltErrorCode(err), err.Error())
			return true
		}
		if cs.txn == nil {
			cs.closeTransaction()
			cs.txMetadata = nil
			s.clearBoltImpersonation(cs)
			s.updateConnection(cs)
		}
		if cs.txn != nil {
			d, err := s.selectedDB(cs)
			if err != nil {
				cs.txn = nil
				cs.closeTransaction()
				cs.txMetadata = nil
				s.clearBoltImpersonation(cs)
				s.updateConnection(cs)
				s.sendFailure(w, cs, boltErrorCode(err), err.Error())
				return true
			}
			if err := d.CommitWorking(cs.txn); err != nil {
				cs.txn = nil
				cs.closeTransaction()
				cs.txMetadata = nil
				s.clearBoltImpersonation(cs)
				s.updateConnection(cs)
				s.sendFailure(w, cs, boltErrorCode(err), err.Error())
				return true
			}
			cs.txn = nil
			cs.closeTransaction()
			cs.txMetadata = nil
			s.clearBoltImpersonation(cs)
			s.updateConnection(cs)
			if s.manager != nil {
				if err := s.manager.SyncSecondaryReplicas(cs.database); err != nil {
					s.sendFailure(w, cs, boltErrorCode(err), fmt.Sprintf("primary transaction committed but secondary replication failed: %v", err))
					return true
				}
			}
		}
		metadata := map[string]any{}
		s.addBookmark(cs, metadata, "")
		s.sendSuccessMap(w, metadata)

	case msgRollback:
		if cs.remoteTxn != nil {
			_ = cs.remoteTxn.Rollback()
			cs.remoteTxn = nil
			cs.remoteTxCancel.Store(nil)
		}
		if cs.txn != nil {
			if d, err := s.selectedDB(cs); err == nil {
				d.ReleaseWorkingTxnLocks(cs.txn)
			}
		}
		cs.txn = nil
		cs.closeTransaction()
		cs.terminated.Store(false)
		cs.txMetadata = nil
		cs.clearResults()
		s.clearBoltImpersonation(cs)
		s.updateConnection(cs)
		s.sendSuccessMap(w, map[string]any{})

	case msgReset:
		cs.failed = false
		if cs.remoteTxn != nil {
			_ = cs.remoteTxn.Rollback()
			cs.remoteTxn = nil
			cs.remoteTxCancel.Store(nil)
		}
		if cs.txn != nil {
			if d, err := s.selectedDB(cs); err == nil {
				d.ReleaseWorkingTxnLocks(cs.txn)
			}
		}
		cs.txn = nil
		cs.closeTransaction()
		cs.terminated.Store(false)
		cs.txMetadata = nil
		cs.clearResults()
		s.clearBoltImpersonation(cs)
		s.updateConnection(cs)
		// RESET is the driver's recovery boundary after a FAILURE. Neo4j
		// acknowledges it with SUCCESS, allowing the session to issue the
		// next RUN; IGNORE is only valid for messages discarded while a
		// stream is already failed.
		s.sendSuccessMap(w, map[string]any{})
	}
	return true
}
