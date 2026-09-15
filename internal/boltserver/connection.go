package boltserver

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"time"

	bolt "github.com/gzigurella/GrafQLite/internal/bolt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
)

// serveConn owns the protocol lifecycle for one client connection. Message-specific work is delegated to the existing
// query and streaming helpers so the network loop remains a small dispatcher.
func (s *Server) serveConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	r := bufio.NewReaderSize(conn, 64*1024)
	w := bufio.NewWriterSize(conn, 256*1024)
	selected := "gql"
	if s.manager != nil {
		selected = s.manager.DefaultName()
	}
	acceptedAt := time.Now().UTC()
	cs := &connState{
		database:      selected,
		connectionID:  "bolt-" + conn.RemoteAddr().String(),
		connectTime:   acceptedAt.Format(time.RFC3339Nano),
		connector:     "bolt",
		serverAddress: conn.LocalAddr().String(),
		clientAddress: conn.RemoteAddr().String(),
	}
	defer s.unregisterConnection(cs.connectionID)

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
	s.registerConnection(cs)

	for {
		msg, err := bolt.ReadMessage(r)
		if err != nil {
			return
		}
		u := bolt.NewUnpacker(msg)
		v, derr := u.ReadValue()
		if derr != nil {
			s.sendFailure(w, "Neo.ClientError.Request.Invalid", derr.Error())
			continue
		}
		ps, ok := v.(*bolt.PackStruct)
		if !ok || ps == nil {
			s.sendFailure(w, "Neo.ClientError.Request.Invalid", "Bolt message must be a PackStream structure")
			continue
		}
		if !s.dispatchMessage(w, cs, chosen, ps) {
			return
		}
	}
}

// dispatchMessage handles one decoded Bolt message. It returns false when the connection should close.
func (s *Server) dispatchMessage(w *bufio.Writer, cs *connState, chosen boltVersion, ps *bolt.PackStruct) bool {
	switch ps.Tag {
	case msgHello:
		auth := helloAuth(ps)
		if s.authEnabled() {
			principal, _ := auth["principal"].(string)
			credentials, _ := auth["credentials"].(string)
			user, ok := s.lookupUser(principal)
			if !ok || user.Suspended || !verifyPassword(user, credentials) {
				s.sendFailure(w, "Neo.ClientError.Security.Unauthorized", "invalid credentials")
				return false
			}
			cs.principal = principal
			cs.roles = append([]string(nil), user.Roles...)
			s.updateConnection(cs)
		}
		if userAgent, ok := auth["user_agent"].(string); ok {
			cs.userAgent = userAgent
			s.updateConnection(cs)
		}
		s.sendSuccessMap(w, map[string]any{
			"server_version":   s.version,
			"connection_id":    "graphdb",
			"protocol_version": int(chosen.major)*100 + int(chosen.minor),
		})

	case msgRun:
		cs.pend = nil
		if cs.terminated.Load() {
			s.sendFailure(w, "Neo.ClientError.Transaction.Terminated", "The transaction has been terminated.")
			return true
		}
		if err := s.selectDatabase(cs, fieldAt(ps, 2)); err != nil {
			s.sendFailure(w, boltErrorCode(err), err.Error())
			return true
		}
		query, _ := fieldAt(ps, 0).(string)
		cs.currentQuery = query
		cs.queryStarted = time.Now().UTC()
		s.updateConnection(cs)
		params := cypher.Params{}
		if m, ok := fieldAt(ps, 1).(map[string]any); ok {
			params = bolt.NormalizeValue(m).(map[string]any)
		}
		if err := s.authorizeQueryWithParams(cs, query, params); err != nil {
			s.sendFailure(w, boltErrorCode(err), err.Error())
			return true
		}
		// Reserved server-owned context consumed by introspection procedures.
		params["__gql.principal"] = cs.principal
		if cs.principal != "" {
			params["__gql.roles"] = append([]string(nil), cs.roles...)
		}
		if database, err := s.selectedDB(cs); err == nil {
			info := database.Info()
			params["__gql.databaseInfo"] = map[string]any{
				"id":           info.ID,
				"name":         cs.database,
				"creationDate": info.CreationDate,
			}
		}
		params["__gql.connection"] = map[string]any{
			"connectionId":  cs.connectionID,
			"connectTime":   cs.connectTime,
			"connector":     cs.connector,
			"username":      cs.principal,
			"userAgent":     cs.userAgent,
			"serverAddress": cs.serverAddress,
			"clientAddress": cs.clientAddress,
		}
		params["__gql.currentQuery"] = query
		params["__gql.connections"] = s.connectionSnapshot()
		cancel := &queryCancellation{}
		cs.queryCancel.Store(cancel)
		params["__gql.cancel"] = cancel
		res, qerr := s.executeQuery(cs, query, params)
		cs.queryCancel.Store(nil)
		if qerr != nil {
			s.sendFailure(w, boltErrorCode(qerr), qerr.Error())
			return true
		}
		cs.pend = &pendingResult{cols: res.Columns, rows: res.WireRows(), major: chosen.major}
		fields := make([]any, len(res.Columns))
		for i, c := range res.Columns {
			fields[i] = c
		}
		meta := map[string]any{"fields": fields}
		if notifications := s.queryNotifications(cs, query); len(notifications) != 0 {
			meta["statuses"] = notifications
		}
		s.sendSuccessMap(w, meta)

	case msgPullAll:
		n := -1
		if len(ps.Fields) > 0 {
			if iv, ok := ps.Fields[0].(int64); ok {
				n = int(iv)
			}
		}
		s.stream(cs, w, n)

	case msgDiscardAll:
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgBegin:
		if err := s.selectDatabase(cs, fieldAt(ps, 0)); err != nil {
			s.sendFailure(w, boltErrorCode(err), err.Error())
			return true
		}
		d, err := s.selectedDB(cs)
		if err != nil {
			s.sendFailure(w, boltErrorCode(err), err.Error())
			return true
		}
		cs.txn = d.BeginWorking()
		cs.txOpen.Store(true)
		cs.terminated.Store(false)
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgCommit:
		if cs.terminated.Load() {
			cs.txn = nil
			cs.txOpen.Store(false)
			cs.terminated.Store(false)
			s.sendFailure(w, "Neo.ClientError.Transaction.Terminated", "The transaction has been terminated.")
			return true
		}
		if cs.txn != nil {
			d, err := s.selectedDB(cs)
			if err != nil {
				s.sendFailure(w, boltErrorCode(err), err.Error())
				return true
			}
			if err := d.CommitWorking(cs.txn); err != nil {
				cs.txn = nil
				cs.txOpen.Store(false)
				s.sendFailure(w, boltErrorCode(err), err.Error())
				return true
			}
			cs.txn = nil
			cs.txOpen.Store(false)
		}
		s.sendSuccessMap(w, map[string]any{})

	case msgRollback:
		cs.txn = nil
		cs.txOpen.Store(false)
		cs.terminated.Store(false)
		cs.pend = nil
		s.sendSuccessMap(w, map[string]any{})

	case msgReset:
		cs.txn = nil
		cs.txOpen.Store(false)
		cs.terminated.Store(false)
		cs.pend = nil
		// RESET is the driver's recovery boundary after a FAILURE. Neo4j
		// acknowledges it with SUCCESS, allowing the session to issue the
		// next RUN; IGNORE is only valid for messages discarded while a
		// stream is already failed.
		s.sendSuccessMap(w, map[string]any{})

	case msgGoodbye:
		return false

	default:
		s.sendFailure(w, "Neo.ClientError.Request.Invalid", fmt.Sprintf("unsupported Bolt message tag 0x%02X", ps.Tag))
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

func (s *Server) selectDatabase(cs *connState, metadata any) error {
	name, ok := databaseNameFromMetadata(metadata)
	if !ok {
		return nil
	}
	if cs.txn != nil && !strings.EqualFold(cs.database, name) {
		return fmt.Errorf("cannot change database while a transaction is open")
	}
	if s.manager == nil {
		return selectDatabase(cs, metadata)
	}
	if _, err := s.manager.Get(name); err != nil {
		return err
	}
	cs.database = name
	s.updateConnection(cs)
	return nil
}

var relationshipTypeRe = regexp.MustCompile(`\[\s*(?:[A-Za-z_][A-Za-z0-9_]*\s*)?:\s*([A-Za-z_][A-Za-z0-9_]*)`)
var introducedRelationshipTypeRe = regexp.MustCompile(`(?is)\b(?:CREATE|MERGE)\b[^;]*?-\[\s*(?:[A-Za-z_][A-Za-z0-9_]*\s*)?:\s*([A-Za-z_][A-Za-z0-9_]*)`)

// queryNotifications implements the stable warning Neo4j emits when a query
// refers to a relationship type that is absent from the current database.
// It is deliberately generated before execution so it remains a query
// notification, not an execution error.
func (s *Server) queryNotifications(cs *connState, query string) []any {
	known := map[string]bool{}
	d, err := s.selectedDB(cs)
	if err != nil {
		return nil
	}
	for _, typ := range d.Stats().Types {
		known[typ] = true
	}
	// Types introduced by CREATE/MERGE in the same statement already exist
	// when the query's later MATCH/DETACH DELETE clauses are planned. Neo4j
	// therefore does not emit the missing-type warning for those references;
	// account for them before scanning all relationship patterns.
	for _, match := range introducedRelationshipTypeRe.FindAllStringSubmatch(query, -1) {
		known[match[1]] = true
	}
	var out []any
	for _, match := range relationshipTypeRe.FindAllStringSubmatchIndex(query, -1) {
		typ := query[match[2]:match[3]]
		if known[typ] {
			continue
		}
		column := 1
		for i, line := range strings.Split(query[:match[0]], "\n") {
			if i == len(strings.Split(query[:match[0]], "\n"))-1 {
				column = len(line) + 1
			}
		}
		out = append(out, map[string]any{
			"gql_status":         "01N51",
			"status_description": fmt.Sprintf("warn: relationship type does not exist. The relationship type `%s` does not exist. Verify that the spelling is correct.", typ),
			"diagnostic_record": map[string]any{
				"OPERATION":       "",
				"OPERATION_CODE":  "0",
				"CURRENT_SCHEMA":  "/",
				"_classification": "UNRECOGNIZED",
				"_severity":       "WARNING",
				"_position": map[string]any{
					"line":   int64(strings.Count(query[:match[0]], "\n") + 1),
					"column": int64(column),
				},
			},
		})
	}
	// Neo4j 5 warns that a correlated CALL { ... } without an explicit scope
	// clause is deprecated. Emit the same stable status so differential clients
	// can compare notifications rather than treating this as an implementation
	// detail of the reference planner.
	lower := strings.ToLower(query)
	if strings.Contains(lower, "call {") && !strings.Contains(lower, "call (") {
		at := strings.Index(lower, "call {") + len("call ")
		out = append(out, map[string]any{
			"gql_status":         "01N00",
			"status_description": "warn: feature deprecated. CALL subquery without a variable scope clause is deprecated. Use CALL (x) { ... }",
			"diagnostic_record": map[string]any{
				"OPERATION":       "",
				"OPERATION_CODE":  "0",
				"CURRENT_SCHEMA":  "/",
				"_classification": "DEPRECATION",
				"_severity":       "WARNING",
				"_position": map[string]any{
					"line":   int64(strings.Count(query[:at], "\n") + 1),
					"column": int64(len(query[:at]) - strings.LastIndex(query[:at], "\n")),
				},
			},
		})
	}
	return out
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
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "query terminated"):
		return "Neo.ClientError.Transaction.Terminated"
	case strings.Contains(msg, "division by zero"):
		return "Neo.ClientError.Statement.ArithmeticError"
	case strings.Contains(msg, "invalid datetime") || strings.Contains(msg, "invalid date") || strings.Contains(msg, "unknown timezone"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "timezone and offset do not match"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "mutually exclusive") || strings.Contains(msg, "cannot be selected together") || strings.Contains(msg, "hour must be specified"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "no such field"):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "unknown field"):
		return "Neo.DatabaseError.Statement.ExecutionFailed"
	case strings.Contains(msg, "not supported"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "dynamic label must evaluate") || strings.Contains(msg, "dynamic relationship type must evaluate") || strings.Contains(msg, "dynamic token must evaluate"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "srid") && (strings.Contains(msg, "does not support") || strings.Contains(msg, "cannot create point")):
		return "Neo.ClientError.Statement.ArgumentError"
	case strings.Contains(msg, "unsupported property value type"):
		return "Neo.ClientError.Statement.TypeError"
	case strings.Contains(msg, "constraint") && strings.Contains(msg, "already exists"):
		return "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
	case strings.Contains(msg, "constraint") && strings.Contains(msg, "does not exist"):
		return "Neo.DatabaseError.Schema.ConstraintDropFailed"
	case strings.Contains(msg, "index") && strings.Contains(msg, "already exists"):
		return "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"
	case strings.Contains(msg, "index") && strings.Contains(msg, "does not exist"):
		return "Neo.DatabaseError.Schema.IndexDropFailed"
	case strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint validation") || strings.Contains(msg, "constraint `") || strings.Contains(msg, "node key constraint"):
		return "Neo.ClientError.Schema.ConstraintValidationFailed"
	case strings.Contains(msg, "does not exist") && strings.Contains(msg, "database"):
		return "Neo.ClientError.Database.DatabaseNotFound"
	case strings.Contains(msg, "database is read-only"):
		return "Neo.ClientError.General.ForbiddenOnReadOnlyDatabase"
	case strings.Contains(msg, "requires admin role") || strings.Contains(msg, "requires writer role") || strings.Contains(msg, "publisher role required") || strings.Contains(msg, "editor role cannot"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "password change required"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "user is suspended"):
		return "Neo.ClientError.Security.Forbidden"
	case strings.Contains(msg, "invalid current password"):
		return "Neo.ClientError.Security.Unauthorized"
	case strings.Contains(msg, "dbms.queryjmx:"):
		return "Neo.ClientError.Procedure.ProcedureCallFailed"
	case strings.Contains(msg, "unsupported administration command"):
		return "Neo.ClientError.Statement.UnsupportedAdministrationCommand"
	case strings.Contains(msg, "expected") || strings.Contains(msg, "unexpected") || strings.Contains(msg, "malformed") || strings.Contains(msg, "unknown function") || strings.Contains(msg, "takes exactly") || strings.Contains(msg, "sum/avg require numeric values") || strings.Contains(msg, "unsupported index syntax") || strings.Contains(msg, "unsupported constraint syntax") || strings.Contains(msg, "unsupported full-text index syntax") || strings.Contains(msg, "unsupported vector index syntax"):
		return "Neo.ClientError.Statement.SyntaxError"
	case strings.Contains(msg, "not defined") || strings.Contains(msg, "semantic") || strings.Contains(msg, "cannot use"):
		return "Neo.ClientError.Statement.SemanticError"
	default:
		return "Neo.ClientError.Statement.ExecutionFailed"
	}
}
