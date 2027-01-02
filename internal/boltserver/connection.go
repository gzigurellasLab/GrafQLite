package boltserver

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
)

// serveConn owns the protocol lifecycle for one client connection. Message-specific work is delegated to the existing
// query and streaming helpers so the network loop remains a small dispatcher.
func (s *Server) serveConn(conn net.Conn) { s.serve(conn, fromClient) }

// origin is where a connection comes from.
type origin int

const (
	fromClient  origin = iota
	fromServer         // another server of the cluster passes on a transaction
	fromTrusted        // whoever connects is allowed everything
)

// serve serves a client, or another server of the cluster.
func (s *Server) serve(conn net.Conn, from origin) {
	relayed := from == fromServer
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
		relayed:       relayed,
		trusted:       from == fromTrusted,
	}
	cs.database = s.homeDatabase(cs)
	if !relayed {
		s.activity.opened.Add(1)
		defer s.activity.closed.Add(1)
	}
	defer s.unregisterConnection(cs.connectionID)
	defer func() {
		if cs.remoteTxn != nil {
			_ = cs.remoteTxn.Rollback()
		}
		cs.relay.close()
		s.releaseGraph(cs)
		cs.closeTransaction()
		cs.clearResults()
	}()

	version, ok := handshake(r, w)
	if !ok {
		return
	}
	cs.version = version
	s.registerConnection(cs)

	cs.inbox = newInbox()
	if !relayed {
		cs.inbox.received = &s.activity.received
	}
	defer cs.inbox.close()
	go cs.inbox.read(r)
	loggedIn := false
	for {
		state := cs.state()
		if !cs.rest.begin(s, state != stateInTransaction && state != stateAutoCommit) {
			return
		}
		msg := cs.inbox.next()
		if msg == nil || !cs.rest.end() {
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
		if !s.activity.handle(cs, func() bool { return s.dispatchMessage(w, cs, ps, msg) }) {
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
			cs.inbox.allowLarge(now)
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
	case cs.relay.active():
		return cs.relay.state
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
	fields int
	states []string
}

var messageTypes = map[byte]messageType{
	msgHello:      {"HelloMessage", boltVersion{}, 1, []string{stateNegotiation}},
	msgLogon:      {"LogonMessage", boltVersion{5, 1}, 1, []string{stateAuthentication}},
	msgLogoff:     {"LogoffMessage", boltVersion{5, 1}, 0, []string{stateReady}},
	msgTelemetry:  {"TelemetryMessage", boltVersion{5, 4}, 1, []string{stateReady}},
	msgRoute:      {"RouteMessage", boltVersion{}, 3, []string{stateReady}},
	msgReset:      {"ResetMessage", boltVersion{}, 0, []string{stateReady, stateAutoCommit, stateInTransaction}},
	msgRun:        {"RunMessage", boltVersion{}, 3, []string{stateReady, stateInTransaction}},
	msgPullAll:    {"PullMessage", boltVersion{}, 1, []string{stateAutoCommit, stateInTransaction}},
	msgDiscardAll: {"DiscardMessage", boltVersion{}, 1, []string{stateAutoCommit, stateInTransaction}},
	msgBegin:      {"BeginMessage", boltVersion{}, 1, []string{stateReady}},
	msgCommit:     {"CommitMessage", boltVersion{}, 0, []string{stateInTransaction}},
	msgRollback:   {"RollbackMessage", boltVersion{}, 0, []string{stateInTransaction}},
}

// dispatchMessage handles one decoded Bolt message. It returns false when the connection should close.
func (s *Server) dispatchMessage(w *bufio.Writer, cs *connState, ps *bolt.PackStruct, raw []byte) bool {
	if ps.Tag == msgGoodbye {
		return false
	}
	message, known := messageTypes[ps.Tag]
	if !known || cs.version.before(message.since) {
		return false
	}
	if ps.Tag == msgReset && cs.inbox != nil {
		cs.inbox.interrupts.Add(-1)
	}
	if (cs.failed || cs.inbox.interrupted()) && ps.Tag != msgReset {
		s.sendIgnored(w)
		return true
	}
	if state := cs.state(); !slices.Contains(message.states, state) {
		s.sendFailure(w, cs, "Neo.ClientError.Request.Invalid", fmt.Sprintf("Message of type %s cannot be handled by a session in the %s state.", message.name, state))
		return false
	}
	if len(ps.Fields) != message.fields {
		s.sendFailure(w, cs, "Neo.ClientError.Request.InvalidFormat", fmt.Sprintf("Illegal struct size: Expected struct to be %d fields but got %d", message.fields, len(ps.Fields)))
		return true
	}
	if s.relayMessage(w, cs, ps, raw) {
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
// metadata. The current server exposes one durable database; rejecting
// unknown names is safer than silently executing against the wrong database.
func selectDatabase(cs *connState, metadata any) error {
	name, ok := databaseNameFromMetadata(metadata)
	if !ok {
		return nil
	}
	if !cypher.IsDefaultDatabaseName(name) {
		return &cypher.GraphNotFoundError{Name: name}
	}
	cs.database = cypher.DefaultDatabaseName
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
		return cypher.DefaultDatabaseName
	}
	if s.manager != nil {
		return s.manager.DefaultName()
	}
	return cypher.DefaultDatabaseName
}

// homeGraphLocked names the database that a user's home database stands for.
// The caller holds usersMu.
func (s *Server) homeGraphLocked(principal string) string {
	home := strings.TrimSpace(s.users[principal].HomeDatabase)
	switch {
	case s.manager != nil && home == "":
		return s.manager.CanonicalName(s.manager.DefaultName())
	case s.manager != nil:
		return s.manager.CanonicalName(home)
	case home == "" || cypher.IsDefaultDatabaseName(home):
		return cypher.DefaultDatabaseName
	}
	return home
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
		if _, err := s.manager.Session(name); err != nil {
			return err
		}
	}
	cs.database = s.manager.FoldName(name)
	s.updateConnection(cs)
	return nil
}

// queryNotifications returns the notifications that follow from the text of a
// query.
func (s *Server) queryNotifications(cs *connState, query string, params cypher.Params) []any {
	database, _, err := s.databaseForQuery(cs, query, params)
	if err != nil {
		database = nil
	}
	return database.Notifications(query, params)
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

// boltErrorCode returns the Neo4j code of an error.
func boltErrorCode(err error) string {
	var statement *statementError
	if errors.As(err, &statement) {
		return statement.code
	}
	return errorcode.Of(err)
}
