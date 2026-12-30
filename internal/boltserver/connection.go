package boltserver

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// serveConn owns the protocol lifecycle for one client connection. Message-specific work is delegated to the existing
// query and streaming helpers so the network loop remains a small dispatcher.
func (s *Server) serveConn(conn net.Conn) {
	defer conn.Close()
	loginTimeout := s.loginTimeout
	if loginTimeout == 0 {
		loginTimeout = defaultLoginTimeout
	}
	_ = conn.SetDeadline(time.Now().Add(loginTimeout))
	r := bufio.NewReaderSize(conn, 64*1024)
	w := bufio.NewWriterSize(conn, 256*1024)
	acceptedAt := time.Now().UTC()
	cs := &connState{
		netConn:       conn,
		connectionID:  fmt.Sprintf("bolt-%d", s.connectionSequence.Add(1)),
		connectTime:   acceptedAt.Format(time.RFC3339Nano),
		connector:     "bolt",
		serverAddress: conn.LocalAddr().String(),
		clientAddress: conn.RemoteAddr().String(),
	}
	cs.database = s.homeDatabase(cs)
	defer s.unregisterConnection(cs.connectionID)
	defer func() {
		if cs.remoteTxn != nil {
			_ = cs.remoteTxn.Rollback()
		}
		if cs.txn != nil {
			if d, err := s.selectedDB(cs); err == nil {
				d.ReleaseWorkingTxnLocks(cs.txn)
			}
		}
	}()

	var hs [20]byte
	if _, err := io.ReadFull(r, hs[:]); err != nil {
		return
	}
	for i, b := range handshakeMagic {
		if hs[i] != b {
			return
		}
	}
	chosen := s.negotiate(hs[4:])
	resp := [4]byte{0x00, 0x00, chosen.minor, chosen.major}
	if _, err := w.Write(resp[:]); err != nil || w.Flush() != nil {
		return
	}
	cs.version = chosen
	s.registerConnection(cs)

	loggedIn := false
	for {
		msg, err := bolt.ReadMessage(r)
		if err != nil {
			return
		}
		u := bolt.NewUnpacker(msg)
		v, derr := u.ReadValue()
		if derr != nil {
			s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", derr.Error())
			continue
		}
		ps, ok := v.(*bolt.PackStruct)
		if !ok || ps == nil {
			s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", "Bolt message must be a PackStream structure")
			continue
		}
		if !s.dispatchMessage(w, cs, ps) {
			return
		}
		if now := cs.authenticated(); now != loggedIn {
			// Drivers keep idle connections in a pool. TCP keep-alive, which Go
			// enables, detects clients that are gone.
			deadline := time.Time{}
			if !now {
				deadline = time.Now().Add(loginTimeout) // after a LOGOFF
			}
			loggedIn = now
			_ = conn.SetDeadline(deadline)
		}

	}
}

// The states of a connection, with the names of Neo4j. A failure or a RESET
// does not change them.
const (
	stateNegotiation    = "NEGOTIATION"
	stateAuthentication = "AUTHENTICATION"
	stateReady          = "READY"
	stateAutoCommit     = "AUTO_COMMIT"
	stateInTransaction  = "IN_TRANSACTION"
)

func (cs *connState) state() string {
	switch {
	case !cs.helloComplete:
		return stateNegotiation
	case !cs.authenticated():
		return stateAuthentication
	case cs.inTransaction():
		return stateInTransaction
	case len(cs.results) != 0:
		return stateAutoCommit
	}
	return stateReady
}

func (cs *connState) authenticated() bool {
	return cs.helloComplete && (cs.logonComplete || !cs.requiresLogon)
}

// messageType is what the protocol says about a message from a client.
type messageType struct {
	name   string
	since  boltVersion
	fields int // the number of fields, or -1 if the handler checks them
	states []string
}

var messageTypes = map[byte]messageType{
	msgHello:      {"HelloMessage", boltVersion{}, -1, []string{stateNegotiation}},
	msgLogon:      {"LogonMessage", boltVersion{5, 1}, 1, []string{stateAuthentication}},
	msgLogoff:     {"LogoffMessage", boltVersion{5, 1}, 0, []string{stateReady}},
	msgTelemetry:  {"TelemetryMessage", boltVersion{5, 4}, 1, []string{stateReady}},
	msgRoute:      {"RouteMessage", boltVersion{}, -1, []string{stateReady}},
	msgReset:      {"ResetMessage", boltVersion{}, 0, []string{stateReady, stateAutoCommit, stateInTransaction}},
	msgRun:        {"RunMessage", boltVersion{}, -1, []string{stateReady, stateInTransaction}},
	msgPullAll:    {"PullMessage", boltVersion{}, -1, []string{stateAutoCommit, stateInTransaction}},
	msgDiscardAll: {"DiscardMessage", boltVersion{}, -1, []string{stateAutoCommit, stateInTransaction}},
	msgBegin:      {"BeginMessage", boltVersion{}, -1, []string{stateReady}},
	msgCommit:     {"CommitMessage", boltVersion{}, 0, []string{stateInTransaction}},
	msgRollback:   {"RollbackMessage", boltVersion{}, 0, []string{stateInTransaction}},
}

// dispatchMessage handles one decoded Bolt message. It returns false when the connection should close.
func (s *Server) dispatchMessage(w *bufio.Writer, cs *connState, ps *bolt.PackStruct) bool {
	if ps.Tag == msgGoodbye {
		return false
	}
	message, known := messageTypes[ps.Tag]
	if !known || cs.version.before(message.since) {
		return false
	}
	if cs.failed && ps.Tag != msgReset {
		s.sendIgnored(w)
		return true
	}
	if state := cs.state(); !slices.Contains(message.states, state) {
		s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", fmt.Sprintf("Message of type %s cannot be handled by a session in the %s state.", message.name, state))
		return false
	}
	if message.fields >= 0 && len(ps.Fields) != message.fields {
		s.sendFailure(w, cs, "Neo.ClientError.Request.InvalidFormat", fmt.Sprintf("Illegal struct size: Expected struct to be %d fields but got %d", message.fields, len(ps.Fields)))
		return true
	}
	switch ps.Tag {
	case msgHello:
		return s.dispatchHello(w, cs, ps)
	case msgLogon:
		return s.dispatchLogon(w, cs, ps)
	case msgLogoff:
		s.dispatchLogoff(w, cs)
	case msgTelemetry:
		s.dispatchTelemetry(w, cs, ps)
	case msgRoute:
		return s.dispatchRoute(w, cs, ps)
	case msgRun:
		return s.dispatchRun(w, cs, ps)
	case msgPullAll, msgDiscardAll:
		s.dispatchStreaming(w, cs, ps)
	default:
		return s.dispatchTransaction(w, cs, ps)
	}
	return true
}

// selectDatabase validates the optional database name carried in RUN/BEGIN
// metadata. The current server exposes one durable database, gql; rejecting
// unknown names is safer than silently executing against the wrong database.
func selectDatabase(cs *connState, metadata any) error {
	name, ok := databaseNameFromMetadata(metadata)
	if !ok {
		return nil
	}
	if !strings.EqualFold(name, "gql") {
		return fmt.Errorf("database %q does not exist", name)
	}
	cs.database = "gql"
	return nil
}

func databaseNameFromMetadata(metadata any) (string, bool) {
	m, ok := metadata.(map[string]any)
	if !ok {
		return "", false
	}
	name, ok := m["db"].(string)
	if !ok || strings.TrimSpace(name) == "" {
		return "", false
	}
	return strings.TrimSpace(name), true
}

// homeDatabase names the database for requests that do not choose one: the
// current user's home database, or else the server default.
func (s *Server) homeDatabase(cs *connState) string {
	s.usersMu.RLock()
	home := strings.TrimSpace(s.users[cs.principal].HomeDatabase)
	s.usersMu.RUnlock()
	if home != "" && s.manager != nil {
		return s.manager.FoldName(home)
	}
	if home != "" {
		return "gql"
	}
	if s.manager != nil {
		return s.manager.DefaultName()
	}
	return "gql"
}

// requestedDatabase names the database a request outside a transaction runs
// against: the one in its metadata, or else the home database.
func (s *Server) requestedDatabase(cs *connState, metadata any) string {
	if name, ok := databaseNameFromMetadata(metadata); ok {
		return name
	}
	return s.homeDatabase(cs)
}

func (s *Server) selectDatabase(cs *connState, metadata any) error {
	name, ok := databaseNameFromMetadata(metadata)
	if !ok {
		// Clients reuse connections, so an earlier request's database must not
		// carry over. Statements in a transaction stay on the one it began with.
		// An unavailable home database is reported when it is used, so that
		// administration commands can still repair it.
		if !cs.inTransaction() {
			if home := s.homeDatabase(cs); home != cs.database {
				cs.database = home
				s.updateConnection(cs)
			}
		}
		return nil
	}
	if cs.inTransaction() && !strings.EqualFold(cs.database, name) {
		return fmt.Errorf("cannot change database while a transaction is open")
	}
	// Administration commands are routed through Neo4j's system database.
	// GrafQLite does not expose system as a data database, but accepting it as
	// a Bolt session selection lets the server's admin-query dispatcher handle
	// START/STOP and other DBMS commands without misrouting them to graph data.
	if strings.EqualFold(name, "system") {
		cs.database = "system"
		s.updateConnection(cs)
		return nil
	}
	if s.manager == nil {
		return selectDatabase(cs, metadata)
	}
	if !s.manager.IsRemoteAlias(name) {
		if _, err := s.manager.Get(name); err != nil {
			return err
		}
	}
	cs.database = s.manager.FoldName(name)
	s.updateConnection(cs)
	return nil
}

var relationshipTypeRe = regexp.MustCompile(`\[\s*(?:[A-Za-z_][A-Za-z0-9_]*\s*)?:\s*([A-Za-z_][A-Za-z0-9_]*)`)
var introducedRelationshipTypeRe = regexp.MustCompile(`(?is)\b(?:CREATE|MERGE)\b[^;]*?-\[\s*(?:[A-Za-z_][A-Za-z0-9_]*\s*)?:\s*([A-Za-z_][A-Za-z0-9_]*)`)

// queryNotifications implements the stable warning Neo4j emits when a query
// refers to a relationship type that is absent from the current database.
// It is deliberately generated before execution so it remains a query
// notification, not an execution error.
func (s *Server) queryNotifications(cs *connState, query string, params cypher.Params) []any {
	var out []any
	parsed, parseErr := cypher.Parse(query)
	if parseErr == nil && parsed != nil {
		version := parsed.CypherVersion
		if version == "" {
			version, _ = params[cypher.CypherVersionParam].(string)
		}
		for _, clause := range parsed.Clauses {
			call, ok := clause.(cypher.CallClause)
			if !ok {
				continue
			}
			procedure, found := cypher.ProcedureForCypherVersion(call.Proc, version)
			if !found || !procedure.IsDeprecated {
				continue
			}
			description := fmt.Sprintf("The query used a deprecated procedure. ('%s' has been replaced by '%s')", call.Proc, procedure.DeprecatedBy)
			at := strings.Index(strings.ToLower(query), strings.ToLower(call.Proc))
			if at < 0 {
				at = 0
			}
			out = append(out, map[string]any{
				"gql_status":         "01N00",
				"neo4j_code":         featureDeprecationCode,
				"title":              "This feature is deprecated and will be removed in future versions.",
				"description":        description,
				"status_description": "warn: feature deprecated. " + description,
				"diagnostic_record": map[string]any{
					"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
					"_classification": "DEPRECATION", "_severity": "WARNING",
					"_position": notificationPosition(query, at),
				},
			})
		}
		out = append(out, unscopedSubqueryDeprecationNotifications(query, parsed)...)
	}
	known := map[string]bool{}
	d, _, err := s.databaseForQuery(cs, query, params)
	if err != nil {
		return out
	}
	if d == nil {
		return out
	}
	for _, typ := range d.Stats().Types {
		known[typ] = true
	}
	code := maskCypherStringsCommentsAndIdentifiers(query)
	// Types introduced by CREATE/MERGE in the same statement already exist
	// when the query's later MATCH/DETACH DELETE clauses are planned. Neo4j
	// therefore does not emit the missing-type warning for those references;
	// account for them before scanning all relationship patterns.
	for _, match := range introducedRelationshipTypeRe.FindAllStringSubmatch(code, -1) {
		known[match[1]] = true
	}
	for _, match := range relationshipTypeRe.FindAllStringSubmatchIndex(code, -1) {
		typ := query[match[2]:match[3]]
		if known[typ] {
			continue
		}
		out = append(out, map[string]any{
			"gql_status":         "01N51",
			"neo4j_code":         unknownRelationshipTypeCode,
			"title":              unknownRelationshipTypeTitle,
			"description":        fmt.Sprintf(unknownRelationshipTypeText, typ),
			"status_description": fmt.Sprintf("warn: relationship type does not exist. The relationship type `%s` does not exist. Verify that the spelling is correct.", typ),
			"diagnostic_record": map[string]any{
				"OPERATION":       "",
				"OPERATION_CODE":  "0",
				"CURRENT_SCHEMA":  "/",
				"_classification": "UNRECOGNIZED",
				"_severity":       "WARNING",
				"_position":       notificationPosition(query, match[2]),
			},
		})
	}
	return out
}

// maskCypherStringsCommentsAndIdentifiers keeps source offsets stable while
// preventing text that merely resembles a relationship pattern from causing
// an unknown-type warning. Newlines are retained so later diagnostic columns
// can still be calculated from the original query.
func maskCypherStringsCommentsAndIdentifiers(query string) string {
	masked := []byte(query)
	mask := func(start, end int) {
		for index := start; index < end; index++ {
			if masked[index] != '\n' && masked[index] != '\r' {
				masked[index] = ' '
			}
		}
	}
	for index := 0; index < len(query); {
		switch {
		case query[index] == '/' && index+1 < len(query) && query[index+1] == '/':
			end := index + 2
			for end < len(query) && query[end] != '\n' && query[end] != '\r' {
				end++
			}
			mask(index, end)
			index = end
		case query[index] == '/' && index+1 < len(query) && query[index+1] == '*':
			end := index + 2
			for end+1 < len(query) && !(query[end] == '*' && query[end+1] == '/') {
				end++
			}
			if end+1 < len(query) {
				end += 2
			} else {
				end = len(query)
			}
			mask(index, end)
			index = end
		case query[index] == '\'' || query[index] == '"' || query[index] == '`':
			quote := query[index]
			end := index + 1
			for end < len(query) {
				if query[end] == '\\' && quote != '`' && end+1 < len(query) {
					end += 2
					continue
				}
				if query[end] == quote {
					if end+1 < len(query) && query[end+1] == quote {
						end += 2
						continue
					}
					end++
					break
				}
				end++
			}
			mask(index, end)
			index = end
		default:
			index++
		}
	}
	return string(masked)
}

var unscopedSubqueryCallRE = regexp.MustCompile(`(?i)\bCALL\s*\{`)

func unscopedSubqueryDeprecationNotifications(query string, parsed *cypher.Query) []any {
	if parsed == nil {
		return nil
	}
	searchFrom := 0
	var notifications []any
	for _, clause := range parsed.Clauses {
		subquery, ok := clause.(cypher.SubqueryClause)
		if !ok || subquery.Scope != nil {
			continue
		}
		match := unscopedSubqueryCallRE.FindStringIndex(query[searchFrom:])
		if match == nil {
			break
		}
		at := searchFrom + match[0]
		searchFrom = searchFrom + match[1]
		if at < 0 || at >= len(query) {
			continue
		}
		scope := suggestedSubqueryScope(subquery)
		advice := "deprecated. Use CALL " + scope + " { ... }"
		notifications = append(notifications, map[string]any{
			"gql_status":         "01N00",
			"neo4j_code":         featureDeprecationCode,
			"title":              "This feature is deprecated and will be removed in future versions.",
			"description":        "CALL subquery without a variable scope clause is now " + advice,
			"status_description": "warn: feature deprecated. CALL subquery without a variable scope clause is " + advice,
			"diagnostic_record": map[string]any{
				"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
				"_classification": "DEPRECATION", "_severity": "WARNING",
				"_position": notificationPosition(query, at),
			},
		})
	}
	return notifications
}

func suggestedSubqueryScope(subquery cypher.SubqueryClause) string {
	parts := []cypher.SubqueryClause{subquery}
	if union, ok := subquery.Clauses[0].(cypher.UnionClause); ok {
		parts = union.Parts()
	}
	var names []string
	for _, part := range parts {
		imports, ok := part.Clauses[0].(cypher.WithClause)
		if !ok || imports.Star {
			continue
		}
		for _, item := range imports.Items {
			variable, ok := item.Expr.(cypher.VarExpr)
			if !ok || item.Alias != "" {
				return "()"
			}
			if !slices.Contains(names, variable.Name) {
				names = append(names, variable.Name)
			}
		}
	}
	return "(" + strings.Join(names, ", ") + ")"
}

func notificationMetadata(statuses []any) []any {
	result := make([]any, 0, len(statuses))
	for _, value := range statuses {
		status, ok := value.(map[string]any)
		if !ok {
			continue
		}
		diagnostic, _ := status["diagnostic_record"].(map[string]any)
		notification := map[string]any{
			"code":        status["neo4j_code"],
			"title":       status["title"],
			"description": status["description"],
			"severity":    diagnostic["_severity"],
			"category":    diagnostic["_classification"],
		}
		if position, ok := diagnostic["_position"]; ok {
			notification["position"] = position
		}
		result = append(result, notification)
	}
	return result
}

// gqlStatusMetadata preserves the full GQL status surface for Bolt 5.7+
// clients.
func gqlStatusMetadata(statuses []any) []any {
	result := make([]any, 0, len(statuses))
	for _, value := range statuses {
		status, ok := value.(map[string]any)
		if !ok {
			continue
		}
		result = append(result, status)
	}
	return result
}

// helloAuth locates the authentication metadata across Bolt generations. The
// legacy HELLO layout carries metadata as its first field; some drivers add a
// preceding user-agent field, so scanning maps is safer than assuming one
// fixed positional layout.
func helloAuth(ps *bolt.PackStruct) map[string]any {
	if ps == nil {
		return nil
	}
	for _, field := range ps.Fields {
		if auth, ok := field.(map[string]any); ok {
			return auth
		}
	}
	return nil
}

// boltErrorCode preserves the stable Neo4j error taxonomy at the protocol
// boundary. The Cypher package intentionally returns ordinary Go errors, so
// classification belongs here rather than leaking Bolt concerns into the
// engine. Keep the fallback distinct: clients can still diagnose unsupported
// mappings while recognized classes remain driver-compatible.
func boltErrorCode(err error) string {
	var statement *statementError
	if errors.As(err, &statement) {
		return statement.code
	}
	if errors.Is(err, db.ErrSchemaAfterWrite) || errors.Is(err, db.ErrWriteAfterSchema) {
		return "Neo.ClientError.Transaction.ForbiddenDueToTransactionType"
	}
	var internal *cypher.InternalError
	if errors.As(err, &internal) {
		return "Neo.DatabaseError.General.UnknownError"
	}
	var argument *cypher.ArgumentError
	if errors.As(err, &argument) {
		return "Neo.ClientError.Statement.ArgumentError"
	}
	var typ *cypher.TypeError
	if errors.As(err, &typ) {
		return "Neo.ClientError.Statement.TypeError"
	}
	if errors.As(err, new(*cypher.ArithmeticError)) {
		return "Neo.ClientError.Statement.ArithmeticError"
	}
	var token *cypher.TokenNameError
	if errors.As(err, &token) {
		return "Neo.ClientError.Schema.TokenNameError"
	}
	var call *cypher.CallError
	if errors.As(err, &call) {
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	}
	if errors.Is(err, storage.ErrConflict) {
		return "Neo.TransientError.Transaction.Outdated" // drivers run the transaction again
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "load csv") && (strings.Contains(msg, "http status") || strings.Contains(msg, "open ")):
		return "Neo.ClientError.Statement.ExternalResourceFailed"
	case strings.Contains(msg, "load csv") && strings.Contains(msg, "parse error"):
		return "Neo.DatabaseError.Statement.ExecutionFailed"
	case strings.Contains(msg, "fieldterminator"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "dbms.recreatedatabase"), strings.Contains(msg, "could not recreate database"), strings.Contains(msg, "failed to recreate the specified database"):
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	case strings.Contains(msg, "configured timeout") && strings.Contains(msg, "locks"):
		return "Neo.TransientError.Transaction.LockAcquisitionTimeout"
	case strings.Contains(msg, "query terminated"):
		return "Neo.ClientError.Transaction.Terminated"
	case (strings.Contains(msg, "cannot deallocate") || strings.Contains(msg, "could not deallocate")) && strings.Contains(msg, "server"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "division by zero"), strings.Contains(msg, "integer overflow"):
		return "Neo.ClientError.Statement.ArithmeticError"
	case strings.Contains(msg, "invalid value for duration, will cause overflow"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "this command is not supported"),
		strings.Contains(msg, "argument to exists(...) is not a pattern"),
		strings.Contains(msg, "the property existence syntax"),
		strings.Contains(msg, "a pattern cannot be used in a return/with projection"),
		strings.Contains(msg, "a pattern cannot be used on the right-hand side of set"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "inaccessible variable"),
		strings.HasPrefix(msg, "cypher:") && strings.Contains(msg, "variable") &&
			(strings.Contains(msg, "already declared") || strings.Contains(msg, "reused") ||
				strings.Contains(msg, ", not a node") || strings.Contains(msg, ", not a relationship")):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "unsupported") && strings.Contains(msg, "format()") && strings.Contains(msg, "day-of-week field"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format() period-of-day field supports"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format() pattern contains unsupported field"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, `format() pattern field "zzzzz"`) && strings.Contains(msg, "invalid width"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format() field") && strings.Contains(msg, "pad width"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "format()") && strings.Contains(msg, "unquoted reserved character"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "vector.default_search_expansion_factor must be a finite number"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "indexprovider is not supported in cypher 25 point index options") ||
		strings.Contains(msg, "invalid point index provider option"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "unsupported point index configuration key") ||
		strings.Contains(msg, "point index configuration") && (strings.Contains(msg, "requires ") || strings.Contains(msg, "invalid coordinate")) ||
		strings.Contains(msg, "point index minimum exceeds maximum") ||
		strings.Contains(msg, "unsupported point index provider"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "'vector.") && strings.Contains(msg, "must be between") && strings.Contains(msg, "numeric value"):
		return "Neo.ClientError.General.InvalidArguments"
	case strings.Contains(msg, "unsupported vector similarity function"),
		strings.Contains(msg, "unsupported vector quantization type"):
		return "Neo.ClientError.General.InvalidArguments"
	case strings.Contains(msg, "vector.dimensions must be an integer"),
		strings.Contains(msg, "vector.hnsw.m must be an integer"),
		strings.Contains(msg, "vector.hnsw.ef_construction must be an integer"),
		strings.Contains(msg, "vector.default_search_expansion_factor must be a number"):
		return "Neo.ClientError.General.InvalidArguments"
	case strings.Contains(msg, "vector quantization type") && strings.Contains(msg, "conflicts with vector.quantization.enabled"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "unknown vector index configuration setting"),
		strings.Contains(msg, "vector.quantization.enabled must be a boolean"):
		return "Neo.ClientError.General.InvalidArguments"
	case strings.Contains(msg, "type mismatch") && strings.Contains(msg, "expected node or relationship"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(strings.ToLower(msg), "type mismatch:"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "type mismatch") && strings.Contains(msg, "expected list<t> but was map"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "type mismatch for parameter") && strings.Contains(msg, "expected string or list"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "type mismatch for operator ||"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "invalid datetime") || strings.Contains(msg, "invalid date") || strings.Contains(msg, "cannot parse date") || strings.Contains(msg, "cannot parse time") || strings.Contains(msg, "cannot parse localtime") || strings.Contains(msg, "cannot parse localdatetime") || strings.Contains(msg, "cannot parse datetime") || strings.Contains(msg, "unknown timezone") || strings.Contains(msg, "duration pattern") || strings.Contains(msg, "modified-julian-day") || strings.Contains(msg, "unsupported") && strings.Contains(msg, "pattern field"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "timezone and offset do not match"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "mutually exclusive") || strings.Contains(msg, "cannot be selected together") || strings.Contains(msg, "hour must be specified"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "no such field"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "unknown field"):
		// Only duration() reports "Unknown field"; Neo4j 5.x raises it as an
		// internal error, unlike "No such field" from the other constructors.
		return "Neo.DatabaseError.Statement.ExecutionFailed"
	case strings.Contains(msg, "constraint definitions are not supported in the alter current graph type alter operation"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "requires cypher 25"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "not supported"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "tointeger() invalidargumentvalue"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "dynamic label must evaluate") || strings.Contains(msg, "dynamic relationship type must evaluate") || strings.Contains(msg, "dynamic token must evaluate"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "cannot create point"), strings.Contains(msg, "a point must contain either"),
		strings.Contains(msg, "to point field"), strings.Contains(msg, "unknown coordinate reference system"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "srid") && strings.Contains(msg, "does not support"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "unsupported property value type"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "property arrays must contain values of the same type"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "unsupported graph type property type") ||
		strings.Contains(msg, "unsupported graph type constraint type") ||
		strings.Contains(msg, "failed to create graph type constraint: invalid property type"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "node graph type") && strings.Contains(msg, "does not exist") ||
		strings.Contains(msg, "relationship graph type") && strings.Contains(msg, "does not exist"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "invalid graph type declaration") ||
		strings.Contains(msg, "invalid graph type relationship declaration") ||
		strings.Contains(msg, "node element type requires an implied label or property declaration") ||
		strings.Contains(msg, "relationship element type requires a typed endpoint or property declaration"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "variable-length relationships cannot be part of a quantified path pattern"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "multiple path patterns cannot be used in the same clause with a selective path selector"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "repeatable elements requires every quantified pattern to have an upper bound"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "explicit path modes cannot be used with variable-length relationships"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "vector search index name cannot be a parameter"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "invalid search vector where predicate combination"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "graph type schema creation failed") || strings.Contains(msg, "constraint validation during schema creation"):
		return "Neo.DatabaseError.Schema.ConstraintCreationFailed"
	case strings.Contains(msg, "property uniqueness constraint violated") ||
		strings.Contains(msg, "must have the following properties") ||
		strings.Contains(msg, "with value type") ||
		strings.Contains(msg, "required the property") && strings.Contains(msg, "but was of type"):
		return "Neo.ClientError.Schema.ConstraintValidationFailed"
	case strings.Contains(msg, "constraint") && strings.Contains(msg, "already exists"):
		return "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
	case strings.Contains(msg, "constraint") && strings.Contains(msg, "does not exist"):
		return "Neo.DatabaseError.Schema.ConstraintDropFailed"
	case strings.Contains(msg, "index") && strings.Contains(msg, "already exists"):
		return "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
	case strings.Contains(msg, "no such index"):
		return "Neo.ClientError.Schema.IndexNotFound"
	case strings.Contains(msg, "index") && strings.Contains(msg, "does not exist"):
		return "Neo.DatabaseError.Schema.IndexDropFailed"
	case strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint validation") || strings.Contains(msg, "constraint `") || strings.Contains(msg, "node key constraint"):
		return "Neo.ClientError.Schema.ConstraintValidationFailed"
	case strings.Contains(msg, "required the property") && strings.Contains(msg, "but was of type"):
		return "Neo.ClientError.Schema.ConstraintValidationFailed"
	case strings.Contains(msg, "graph type violation"):
		return "Neo.ClientError.Schema.ConstraintValidationFailed"
	case strings.Contains(msg, "access on database") && strings.Contains(msg, "not allowed"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "does not exist") && strings.Contains(msg, "database"):
		return "Neo.ClientError.Database.DatabaseNotFound"
	case strings.Contains(msg, "database is read-only"):
		return "Neo.ClientError.General.ForbiddenOnReadOnlyDatabase"
	case strings.Contains(msg, "requires admin role") || strings.Contains(msg, "requires writer role") || strings.Contains(msg, "requires reader role") || strings.Contains(msg, "requires privilege") || strings.Contains(msg, "privilege denied") || strings.Contains(msg, "publisher role required") || strings.Contains(msg, "editor role cannot"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "password change required"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "user is suspended"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "invalid current password"):
		return "Neo.ClientError.Security.Unauthorized"
	case strings.Contains(msg, "old password and new password cannot be the same"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "dbms.queryjmx:"):
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	case strings.Contains(msg, "unsupported administration command"):
		return "Neo.ClientError.Statement.UnsupportedAdministrationCommand"
	case strings.Contains(msg, "graph type alter cannot define key or uniqueness constraints") ||
		strings.Contains(msg, "independent constraints cannot be defined on label") ||
		strings.Contains(msg, "independent constraints cannot be defined on relationship type") ||
		strings.Contains(msg, "create or replace auth rule cannot be combined with if not exists") ||
		strings.Contains(msg, "is referenced in a relationship type and cannot be dropped") ||
		strings.Contains(msg, "is different to the one specified in the query") ||
		strings.Contains(msg, "partial or mismatched definition cannot be used to drop") ||
		strings.Contains(msg, "graph type add cannot alter existing"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "expected") || strings.Contains(msg, "unexpected") || strings.Contains(msg, "malformed") || strings.Contains(msg, "invalid type predicate") || strings.Contains(msg, "inline where is not allowed in legacy variable-length relationships") || strings.Contains(msg, "unknown function") || strings.Contains(msg, "takes exactly") || strings.Contains(msg, "sum/avg require numeric values") || strings.Contains(msg, "unsupported index syntax") || strings.Contains(msg, "unsupported point index syntax") || strings.Contains(msg, "only single property point indexes are supported") || strings.Contains(msg, "unsupported constraint syntax") || strings.Contains(msg, "unsupported full-text index syntax") || strings.Contains(msg, "unsupported vector index syntax"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "batch size expression cannot reference variables"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "retry duration expression cannot reference variables"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "not defined"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "semantic") || strings.Contains(msg, "cannot use"):
		return "Neo.ClientError.Statement.SemanticError"
	case strings.Contains(msg, "missing parameter $"):
		return "Neo.ClientError.Statement.ParameterMissing"
	case strings.Contains(msg, "cypher: procedure ") && strings.HasSuffix(msg, " not found"):
		return "Neo.ClientError.Procedure.ProcedureNotFound"
	case strings.Contains(msg, "unsupported runtime"):
		return "Neo.ClientError.Statement.ArgumentError"
	case errors.As(err, new(*cypher.SyntaxError)),
		// The rest are errors of the query text that only its run finds.
		strings.Contains(msg, "union queries must return"),
		strings.Contains(msg, "union branches must select the same database"),
		strings.Contains(msg, "cypher: create relationship "),
		strings.Contains(msg, "cypher: create requires a relationship direction"),
		strings.Contains(msg, "cypher: create does not allow variable-length relationships"),
		strings.Contains(msg, "quantified path must contain at least one relationship"),
		strings.Contains(msg, "is only valid in return/with"),
		strings.Contains(msg, "in require does not match for variable"),
		strings.Contains(msg, "cypher: procedure ") && strings.Contains(msg, " argument(s), got "),
		strings.Contains(msg, "() takes at least"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "limit/skip "):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "cannot be stored in properties"):
		return "Neo.ClientError.Statement.TypeError"
	default:
		return "Neo.ClientError.Statement.ExecutionFailed"
	}
}
