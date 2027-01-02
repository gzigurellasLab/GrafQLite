package boltserver

import (
	"bufio"
	"crypto/tls"
	"errors"
	"maps"
	"net"
	"strings"
	"time"

	bolt "github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
)

// Server-side routing: in a cluster, a server passes a transaction that it
// cannot run to the one that can. It opens a connection with the same version
// of the protocol, and passes the messages as they are in both directions.

// relayScheme is the scheme in the login of a server for one of its clients.
const relayScheme = "grafqlite-relay"

// relayIdle is after which time a server checks a connection before it uses it
// again.
const relayIdle = time.Second

// relayDialer connects a server with the others.
type relayDialer struct {
	tls     *tls.Config
	timeout time.Duration
}

func (d *relayDialer) deadline() time.Time {
	if d.timeout == 0 {
		return time.Time{}
	}
	return time.Now().Add(d.timeout)
}

// RelayTo lets the server pass transactions to other servers of the cluster.
// It is called before Serve.
func (s *Server) RelayTo(config *tls.Config, timeout time.Duration) {
	s.relays = &relayDialer{config, timeout}
}

// ServeRelays is Serve for the transactions that other servers pass. They say
// who their clients are, so only servers may reach the listener.
func (s *Server) ServeRelays(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go s.serve(conn, fromServer)
	}
}

// relay is a connection with another server for one client.
type relay struct {
	address  string
	conn     net.Conn
	r        *bufio.Reader
	w        *bufio.Writer
	lastUsed time.Time
	// state is stateAutoCommit or stateInTransaction, or "" if the client has no
	// transaction on the other server.
	state string
	// closed tells that the client has interrupted it.
	closed bool
}

// active tells whether the client has a transaction on another server.
func (r *relay) active() bool { return r != nil && r.state != "" }

func (r *relay) close() {
	if r != nil {
		_ = r.conn.Close()
	}
}

// endRelay ends the transaction on another server, if there is one.
func (cs *connState) endRelay() {
	if cs.relay.active() {
		cs.relay.close()
		cs.relay = nil
	}
}

// relayMessage passes a message of the client to another server, if that has
// the transaction or must get it. Otherwise, it returns false.
func (s *Server) relayMessage(w *bufio.Writer, cs *connState, ps *bolt.PackStruct, message []byte) bool {
	if s.relays == nil || !cs.wantsRouting || cs.relayed {
		return false
	}
	switch ps.Tag {
	case msgRun, msgBegin:
		if cs.relay.active() {
			break
		}
		if cs.inTransaction() {
			return false
		}
		target := s.relayTarget(cs, ps)
		if target == "" {
			return false
		}
		cs.clearResults()
		if err := s.openRelay(cs, target); err != nil {
			s.sendError(w, cs, db.ErrNotLeader)
			return true
		}
	case msgPullAll, msgDiscardAll, msgCommit, msgRollback:
		if !cs.relay.active() {
			return false
		}
	default:
		return false
	}
	if ps.Tag == msgRun {
		s.activity.passed.Add(1)
	}
	lost := db.ErrLeaderChanged
	if ps.Tag == msgCommit || ps.Tag != msgBegin && cs.relay.state != stateInTransaction {
		lost = db.ErrNotConfirmed // the other server can have done it
	}
	if err := s.passMessage(w, cs, ps.Tag, message); err != nil {
		cs.relay.close()
		cs.relay = nil
		if !cs.failed {
			s.sendError(w, cs, lost)
		}
	}
	return true
}

// relayTarget returns the address of the server that must run a transaction,
// or "" if this one does.
func (s *Server) relayTarget(cs *connState, ps *bolt.PackStruct) (address string) {
	if s.manager == nil || !s.manager.InCluster() {
		return ""
	}
	metadata, _ := fieldAt(ps, 0).(map[string]any)
	if ps.Tag == msgRun {
		metadata, _ = fieldAt(ps, 2).(map[string]any)
	}
	database := s.requestedDatabase(cs, metadata)
	if query, _ := fieldAt(ps, 0).(string); ps.Tag == msgRun {
		if forSystem(query) {
			database = "system"
		} else if strings.Contains(strings.ToUpper(query), "USE") {
			params, _ := fieldAt(ps, 1).(map[string]any)
			if parsed, err := cypher.Parse(query); err == nil {
				if name, named, err := cypher.ResolveUseDatabase(parsed, params); err == nil && named {
					database = name
				}
			}
		}
	}
	if bookmark, _, err := requestedBookmarks(metadata); err == nil {
		cs.bookmark = bookmark
		_ = s.awaitCatalogs(cs) // the transaction reports it
	}
	mode, _ := metadata["mode"].(string)
	return s.manager.RelayTarget(database, mode != "r")
}

// openRelay makes the connection with another server ready for a transaction.
func (s *Server) openRelay(cs *connState, address string) error {
	if old := cs.relay; old != nil {
		if old.address == address && !old.closed && (time.Since(old.lastUsed) < relayIdle || old.reset(s.relays.deadline()) == nil) {
			return nil
		}
		old.close()
		cs.relay = nil
	}
	opened, err := s.relays.dial(address)
	if err != nil {
		return err
	}
	if err = opened.agree(cs.version); err == nil {
		err = opened.login(cs)
	}
	if err != nil {
		opened.close()
		return err
	}
	_ = opened.conn.SetDeadline(time.Time{})
	cs.relay = opened
	return nil
}

func (d *relayDialer) dial(address string) (*relay, error) {
	conn, err := net.DialTimeout("tcp", address, d.timeout)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(d.deadline())
	if d.tls != nil {
		config := d.tls.Clone()
		config.ServerName, _, _ = net.SplitHostPort(address)
		secured := tls.Client(conn, config)
		if err := secured.Handshake(); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = secured
	}
	return &relay{address: address, conn: conn, r: bufio.NewReaderSize(conn, 64*1024), w: bufio.NewWriterSize(conn, 64*1024)}, nil
}

// checkRelay finds out whether another server takes transactions.
func (s *Server) checkRelay(address string) error {
	if s.relays == nil {
		return errors.New("this server does not pass transactions")
	}
	opened, err := s.relays.dial(address)
	if err != nil {
		return err
	}
	defer opened.close()
	return opened.agree(boltVersion{5, 4})
}

// agree asks the other server for a version of the protocol.
func (r *relay) agree(wanted boltVersion) error {
	request := append(handshakeMagic[:len(handshakeMagic):len(handshakeMagic)], 0, 0, wanted.minor, wanted.major)
	if _, err := r.conn.Write(append(request, make([]byte, 12)...)); err != nil {
		return err
	}
	var version [4]byte
	for i := range version {
		one, err := r.r.ReadByte()
		if err != nil {
			return err
		}
		version[i] = one
	}
	if version != [4]byte{0, 0, wanted.minor, wanted.major} {
		return errors.New("the other server does not have this version of the protocol")
	}
	return nil
}

// login begins a session of the client on the other server.
func (r *relay) login(cs *connState) error {
	auth := map[string]any{
		"scheme": relayScheme, "principal": cs.authPrincipal, "credentials": cs.remoteBearerToken, "client": cs.clientAddress,
	}
	if cs.outsider != nil {
		auth["outsider"] = cs.outsider.text()
	}
	hello := maps.Clone(cs.hello)
	if !cs.requiresLogon {
		maps.Copy(hello, auth)
	}
	if err := r.request(msgHello, hello); err != nil || !cs.requiresLogon {
		return err
	}
	return r.request(msgLogon, auth)
}

// request sends a message of this server and waits for SUCCESS.
func (r *relay) request(tag byte, fields ...map[string]any) error {
	p := bolt.NewPacker()
	p.PackStructStart(tag, len(fields))
	for _, field := range fields {
		bolt.Dialect{}.Encode(p, field)
	}
	if err := bolt.WriteMessage(r.w, p.Bytes()); err != nil {
		return err
	}
	answer, err := bolt.ReadMessage(r.r)
	if err == nil && !isMessage(answer, msgSuccess) {
		err = errors.New("the other server refuses the connection")
	}
	return err
}

func (r *relay) reset(deadline time.Time) error {
	_ = r.conn.SetDeadline(deadline)
	defer func() { _ = r.conn.SetDeadline(time.Time{}) }()
	return r.request(msgReset)
}

// passMessage sends a message to the other server and passes its answer to the
// client.
func (s *Server) passMessage(w *bufio.Writer, cs *connState, tag byte, message []byte) error {
	r := cs.relay
	if err := bolt.WriteMessage(r.w, message); err != nil {
		return err
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		r.closeWhenInterrupted(cs, done)
	}()
	defer func() {
		close(done)
		<-stopped
	}()
	for {
		answer, err := bolt.ReadMessage(r.r)
		switch {
		case err != nil && cs.inbox.interrupted():
			cs.failed = true
			s.sendIgnored(w)
			return err
		case err != nil:
			return err
		case len(answer) == 0:
			continue
		}
		s.flushMsg(w, answer)
		if isMessage(answer, msgRecord) {
			continue
		}
		r.lastUsed = time.Now()
		return r.follow(cs, tag, answer)
	}
}

// closeWhenInterrupted closes the connection if the client sends a RESET or
// leaves. The other server notices that and stops the query.
func (r *relay) closeWhenInterrupted(cs *connState, done <-chan struct{}) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			if cs.inbox.interrupted() {
				r.closed = true
				r.close()
				return
			}
		}
	}
}

var errRelayFailed = errors.New("the transaction failed on the other server")

// follow notes what the answer to a message means for the transaction.
func (r *relay) follow(cs *connState, tag byte, answer []byte) error {
	value, err := bolt.NewUnpacker(answer).ReadValue()
	if err != nil {
		return err
	}
	structure, _ := value.(*bolt.PackStruct)
	metadata, _ := fieldAt(structure, 0).(map[string]any)
	if !isMessage(answer, msgSuccess) {
		cs.failed = true
		cs.failure, _ = metadata["message"].(string)
		return errRelayFailed
	}
	switch tag {
	case msgBegin:
		r.state = stateInTransaction
	case msgCommit, msgRollback:
		r.state = ""
	case msgRun:
		if r.state == "" {
			r.state = stateAutoCommit
		}
	case msgPullAll, msgDiscardAll:
		if more, _ := metadata["has_more"].(bool); !more && r.state == stateAutoCommit {
			r.state = ""
		}
	}
	return nil
}

// relayFor lets parts of the queries of a client run on other servers, such as
// graphs of a composite database that this server has no copy of. It returns nil
// if the client does not let the server pass transactions.
func (s *Server) relayFor(cs *connState) *db.Relay {
	if s.relays == nil || !cs.wantsRouting || s.manager == nil || !s.manager.InCluster() {
		return nil
	}
	parameters := map[string]any{}
	if cs.outsider != nil {
		parameters["outsider"] = cs.outsider.text()
	}
	relay := &db.Relay{
		Login:        neo4j.CustomAuth(relayScheme, cs.authPrincipal, cs.remoteBearerToken, "", parameters),
		Impersonated: cs.impersonatedUser, TLS: s.relays.tls, ConnectTimeout: s.relays.timeout, Write: !cs.onlyReads,
		Seen: cs.seen.add, Use: cs.useGraph,
	}
	if cs.relayed {
		relay.Here = s.sessionDatabaseName(cs)
	}
	if len(cs.bookmark) > 0 {
		relay.Bookmarks = neo4j.Bookmarks{cs.bookmark.String()}
	}
	return relay
}

// acceptRelay takes the client that another server names.
func (s *Server) acceptRelay(cs *connState, auth map[string]any) error {
	if scheme, _ := auth["scheme"].(string); scheme != relayScheme {
		return errWrongCredentials
	}
	if more, ok := auth["parameters"].(map[string]any); ok {
		auth = maps.Clone(auth) // from relayFor
		maps.Copy(auth, more)
	}
	cs.wantsRouting = true // or the other server would not have asked
	if client, _ := auth["client"].(string); client != "" {
		cs.clientAddress = client
	}
	cs.principal, _ = auth["principal"].(string)
	cs.remoteBearerToken, _ = auth["credentials"].(string)
	if s.authEnabled() {
		if text, _ := auth["outsider"].(string); text != "" {
			client, err := readOutsider(text)
			if err != nil {
				return err
			}
			cs.outsider = client
		}
		user, known := s.sessionUser(cs)
		if !known || user.Suspended {
			return errWrongCredentials
		}
		cs.roles = user.Roles
	}
	cs.authPrincipal, cs.authRoles = cs.principal, append([]string(nil), cs.roles...)
	cs.database = s.homeDatabase(cs)
	s.updateConnection(cs)
	return nil
}
