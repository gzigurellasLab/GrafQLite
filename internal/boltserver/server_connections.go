package boltserver

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
	"net"
	"sync/atomic"
	"time"
)

func hashPassword(password string) (encoded, salt string) {
	rawSalt := make([]byte, 16)
	if _, err := rand.Read(rawSalt); err != nil {
		rawSalt = []byte("gql-fallback-salt")
	}
	salt = hex.EncodeToString(rawSalt)
	digest := []byte(password)
	for i := 0; i < 100_000; i++ {
		h := sha256.New()
		h.Write(rawSalt)
		h.Write(digest)
		digest = h.Sum(nil)
	}
	return hex.EncodeToString(digest), salt
}

func verifyPassword(user User, password string) bool {
	if user.PasswordHash == "" {
		return subtle.ConstantTimeCompare([]byte(user.Password), []byte(password)) == 1
	}
	rawSalt, err := hex.DecodeString(user.PasswordSalt)
	if err != nil {
		return false
	}
	digest := []byte(password)
	for i := 0; i < 100_000; i++ {
		h := sha256.New()
		h.Write(rawSalt)
		h.Write(digest)
		digest = h.Sum(nil)
	}
	got, err := hex.DecodeString(user.PasswordHash)
	return err == nil && subtle.ConstantTimeCompare(got, digest) == 1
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
	delete(s.connections, id)
	delete(s.connectionStates, id)
	s.connectionsMu.Unlock()
}

func (s *Server) connectionSnapshot() []map[string]any {
	s.connectionsMu.RLock()
	defer s.connectionsMu.RUnlock()
	rows := make([]map[string]any, 0, len(s.connections))
	for _, values := range s.connections {
		copy := make(map[string]any, len(values))
		for key, value := range values {
			copy[key] = value
		}
		rows = append(rows, copy)
	}
	return rows
}

func connectionMetadata(cs *connState) map[string]any {
	return map[string]any{
		"database":      cs.database,
		"connectionId":  cs.connectionID,
		"connectTime":   cs.connectTime,
		"connector":     cs.connector,
		"username":      cs.principal,
		"userAgent":     cs.userAgent,
		"serverAddress": cs.serverAddress,
		"clientAddress": cs.clientAddress,
		"currentQuery":  cs.currentQuery,
		"queryStarted":  cs.queryStarted,
	}
}

// Serve accepts connections on l until the listener is closed or an accept error occurs; each connection is served in a
// new goroutine and does not block the others.
func (s *Server) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go s.serveConn(conn)
	}
}

func (s *Server) selectedDB(cs *connState) (*db.DB, error) {
	if s.manager != nil {
		return s.manager.Get(cs.database)
	}
	if s.db == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	return s.db, nil
}

// connState is the per-connection session state: an optional explicit transaction and a buffered result awaiting PULL.
type connState struct {
	database      string    // selected database for this connection; the embedded store is named "gql"
	principal     string    // authenticated principal, empty for unauthenticated compatibility servers
	roles         []string  // copied role names for the authenticated principal
	connectionID  string    // stable identifier for this accepted Bolt connection
	connectTime   string    // RFC3339 timestamp captured at accept time
	connector     string    // protocol connector name
	userAgent     string    // driver user agent announced in HELLO
	serverAddress string    // listener address
	clientAddress string    // remote client address
	currentQuery  string    // most recent RUN statement, for SHOW TRANSACTIONS introspection
	queryStarted  time.Time // start of the most recent RUN statement
	queryCancel   atomic.Pointer[queryCancellation]
	txn           *db.WorkingTxn // non-nil while inside BEGIN..COMMIT/ROLLBACK
	txOpen        atomic.Bool    // transaction lifecycle visible to the admin registry
	terminated    atomic.Bool    // set by TERMINATE TRANSACTIONS until rollback/reset
	pend          *pendingResult // rows produced by the most recent RUN, streamed out on PULL
}

// pendingResult holds one result set and its streaming cursor so PULL_N can emit it in blocks rather than all at once.
type pendingResult struct {
	cols  []string
	rows  [][]any
	off   int
	done  bool // terminal SUCCESS already emitted
	major byte // negotiated Bolt major version for entity encoding
}

// executeQuery runs a statement either inside the active explicit transaction (against its working copy, so writes are
// buffered and visible to later statements in the same transaction) or as an auto-commit statement.
func (s *Server) executeQuery(cs *connState, query string, params cypher.Params) (*cypher.Result, error) {
	if cs.txn == nil {
		if res, handled, err := s.executeAdminQueryWithParams(cs, query, params); handled {
			return res, err
		}
	}
	d, err := s.selectedDB(cs)
	if err != nil {
		return nil, err
	}
	if cs.txn != nil {
		q, err := cypher.Parse(query)
		if err != nil {
			return nil, err
		}
		// ExecParams applies writes back into the working copy in place (via ReplaceInto), so successive statements see
		// each other's changes until COMMIT publishes them.
		res, err := cypher.ExecParams(cs.txn.Work, q, params)
		return res, err
	}
	return d.QueryParams(query, params)
}
