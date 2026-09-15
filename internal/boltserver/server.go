// Package boltserver implements a Bolt wire-protocol (v3/v4/v5) TCP server that is compatible with standard neo4j
// drivers, acting as a thin networking layer over a graphdb database and the existing Cypher executor. It contains no
// business logic: it negotiates the protocol, maps RUN/BEGIN/COMMIT/ROLLBACK/PULL onto the DB's transaction primitives,
// and streams result rows back in blocks so the full result set is never held in the server beyond what a single pull
// requests. Each connection runs in its own goroutine with private buffered I/O for low per-message latency under many
// concurrent sessions.
package boltserver

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bolt "github.com/gzigurella/GrafQLite/internal/bolt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
)

// Bolt message struct tags, shared across versions 3/4/5.
const (
	msgHello      byte = 0x01
	msgGoodbye    byte = 0x02
	msgReset      byte = 0x0f
	msgRun        byte = 0x10
	msgBegin      byte = 0x11
	msgCommit     byte = 0x12
	msgRollback   byte = 0x13
	msgDiscardAll byte = 0x2f // DISCARD_ALL (<4.0) / DISCARD_N (>=4.0), tag shared with PULL via field count
	msgPullAll    byte = 0x3f // PULL_ALL (<4.0) / PULL_N (>=4.0); 0 fields = pull all, 1 field = pull N
	msgSuccess    byte = 0x70
	msgRecord     byte = 0x71
	msgIgnored    byte = 0x7e
	msgFailure    byte = 0x7f
)

// handshakeMagic is the fixed 4-byte "GoGoBolt" prefix of the client's binary version-negotiation packet.
var handshakeMagic = [4]byte{0x60, 0x60, 0xb0, 0x17}

type boltVersion struct {
	major, minor byte
}

type queryCancellation struct{ atomic.Bool }

func (c *queryCancellation) IsCancelled() bool { return c.Load() }

// User configures one Bolt principal. Admin users may run catalog and schema
// administration; writer users may mutate graph data; reader users are limited
// to read-only queries. A role implies all capabilities below it.
type User struct {
	Password               string `json:"-"`
	Roles                  []string
	PasswordChangeRequired bool
	Suspended              bool
	PasswordHash           string `json:"passwordHash,omitempty"`
	PasswordSalt           string `json:"passwordSalt,omitempty"`
}

// supportedVersions are the Bolt versions this server can speak, in preference
// order. Prefer modern Bolt so drivers can use database selection, metadata
// and status notifications; retain Bolt 3 as a legacy fallback.
var supportedVersions = []boltVersion{{major: 5, minor: 0}, {major: 4, minor: 1}, {major: 3, minor: 0}}

// Server is a Bolt protocol server backed by a *db.DB. It is safe for concurrent use; each accepted connection is
// handled in its own goroutine with private buffered I/O and independent session/transaction state.
type Server struct {
	db               *db.DB
	manager          *db.Manager
	version          string // advertised to clients in the HELLO response
	users            map[string]User
	usersMu          sync.RWMutex
	usersPath        string
	connectionsMu    sync.RWMutex
	connections      map[string]map[string]any
	connectionStates map[string]*connState
}

// NewServer constructs a Bolt server over d, advertising versionString (e.g. "graphdb 1.0").
func NewServer(d *db.DB, versionString string) *Server { return &Server{db: d, version: versionString} }

// neo4jServerAgent returns the product identifier expected by Neo4j drivers in
// the Bolt HELLO response. Keep the configurable version in the suffix while
// preserving the Neo4j-compatible product prefix used by the driver protocol.
func neo4jServerAgent(version string) string {
	version = strings.TrimSpace(version)
	if strings.HasPrefix(version, "Neo4j/") {
		return version
	}
	if version == "" {
		return "Neo4j/GrafQLite"
	}
	return "Neo4j/" + version
}

// NewServerWithAuth enables simple username/password authentication in the Bolt HELLO exchange.
// It is intentionally opt-in so embedded users retain the historical unauthenticated behavior.
func NewServerWithAuth(d *db.DB, versionString, username, password string) *Server {
	return NewServerWithUsers(d, versionString, map[string]User{username: {Password: password, Roles: []string{"admin"}}})
}

// NewServerWithUsers enables username/password authentication with explicit
// roles. The map is copied so callers may safely reuse their configuration.
func NewServerWithUsers(d *db.DB, versionString string, users map[string]User) *Server {
	s := &Server{db: d, version: versionString, users: copyUsers(users)}
	if d != nil {
		s.usersPath = d.Path() + ".auth.json"
	}
	s.loadUsers()
	s.persistUsers()
	return s
}

// NewServerWithManager serves all databases owned by m. Existing connections
// that omit database metadata use the manager's default database.
func NewServerWithManager(m *db.Manager, versionString string) *Server {
	if m == nil {
		return &Server{version: versionString}
	}
	d, _ := m.Get(m.DefaultName())
	return &Server{db: d, manager: m, version: versionString}
}

// NewServerWithManagerAndAuth is the authenticated counterpart of
// NewServerWithManager.
func NewServerWithManagerAndAuth(m *db.Manager, versionString, username, password string) *Server {
	return NewServerWithManagerUsers(m, versionString, map[string]User{username: {Password: password, Roles: []string{"admin"}}})
}

// NewServerWithManagerUsers is the role-aware counterpart for a named-database
// catalog server.
func NewServerWithManagerUsers(m *db.Manager, versionString string, users map[string]User) *Server {
	s := NewServerWithManager(m, versionString)
	s.users = copyUsers(users)
	if m != nil {
		s.usersPath = filepath.Join(m.Root(), "auth.json")
	}
	s.loadUsers()
	s.persistUsers()
	return s
}

func copyUsers(users map[string]User) map[string]User {
	if len(users) == 0 {
		return nil
	}
	out := make(map[string]User, len(users))
	for name, user := range users {
		user.Roles = append([]string(nil), user.Roles...)
		out[name] = user
	}
	return out
}

func (s *Server) authEnabled() bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	return len(s.users) != 0
}

func (s *Server) lookupUser(name string) (User, bool) {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	user, ok := s.users[name]
	user.Roles = append([]string(nil), user.Roles...)
	return user, ok
}

func (s *Server) loadUsers() {
	if s.usersPath == "" {
		return
	}
	data, err := os.ReadFile(s.usersPath)
	if err != nil {
		return
	}
	var persisted map[string]User
	if json.Unmarshal(data, &persisted) != nil {
		return
	}
	if s.users == nil {
		s.users = make(map[string]User)
	}
	for name, user := range persisted {
		if _, configured := s.users[name]; !configured {
			s.users[name] = user
		}
	}
}

func (s *Server) persistUsers() {
	if s.usersPath == "" {
		return
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	s.persistUsersLocked()
}

func (s *Server) persistUsersLocked() error {
	if s.usersPath == "" || len(s.users) == 0 {
		return nil
	}
	for name, user := range s.users {
		if user.PasswordHash == "" && user.Password != "" {
			user.PasswordHash, user.PasswordSalt = hashPassword(user.Password)
			user.Password = ""
			s.users[name] = user
		}
	}
	data, err := json.MarshalIndent(s.users, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.usersPath + ".tmp"
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(tmp)
		}
	}()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.usersPath); err != nil {
		return err
	}
	installed = true
	dir, err := os.Open(filepath.Dir(s.usersPath))
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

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

var (
	createDatabaseRE        = regexp.MustCompile(`(?is)^\s*CREATE\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s*(IF\s+NOT\s+EXISTS)?\s*;?\s*$`)
	dropDatabaseRE          = regexp.MustCompile(`(?is)^\s*DROP\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s*(IF\s+EXISTS)?\s*;?\s*$`)
	createAliasRE           = regexp.MustCompile(`(?is)^\s*CREATE\s+ALIAS\s+([A-Za-z_][A-Za-z0-9_]*)\s+FOR\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s*;?\s*$`)
	dropAliasRE             = regexp.MustCompile(`(?is)^\s*DROP\s+ALIAS\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	alterAccessRE           = regexp.MustCompile(`(?is)^\s*ALTER\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s+SET\s+ACCESS\s+(READ\s+ONLY|READ\s+WRITE)\s*;?\s*$`)
	showUsersRE             = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS\s*;?\s*$`)
	showUsersPipelineRE     = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS\s+YIELD\b`)
	showCurrentUserRE       = regexp.MustCompile(`(?is)^\s*SHOW\s+CURRENT\s+USER\s*;?\s*$`)
	showCurrentUserPipeRE   = regexp.MustCompile(`(?is)^\s*SHOW\s+CURRENT\s+USER\s+YIELD\b`)
	createUserRE            = regexp.MustCompile(`(?is)^\s*CREATE\s+(OR\s+REPLACE\s+)?USER\s+([A-Za-z_][A-Za-z0-9_]*)\s*(IF\s+NOT\s+EXISTS\s*)?SET\s+PASSWORD\s+'([^']*)'(?:\s+CHANGE\s+(REQUIRED|NOT\s+REQUIRED))?\s*;?\s*$`)
	alterUserPasswordRE     = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+([A-Za-z_][A-Za-z0-9_]*)\s+SET\s+PASSWORD\s+'([^']*)'(?:\s+CHANGE\s+(REQUIRED|NOT\s+REQUIRED))?\s*;?\s*$`)
	alterUserStatusRE       = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+([A-Za-z_][A-Za-z0-9_]*)\s+SET\s+STATUS\s+(ACTIVE|SUSPENDED)\s*;?\s*$`)
	alterCurrentUserRE      = regexp.MustCompile(`(?is)^\s*ALTER\s+CURRENT\s+USER\s+SET\s+PASSWORD\s+FROM\s+'([^']*)'\s+TO\s+'([^']*)'\s*;?\s*$`)
	dropUserRE              = regexp.MustCompile(`(?is)^\s*DROP\s+USER\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	grantRoleRE             = regexp.MustCompile(`(?is)^\s*GRANT\s+ROLE\s+([A-Za-z_][A-Za-z0-9_]*)\s+TO\s+([A-Za-z_][A-Za-z0-9_]*)\s*;?\s*$`)
	revokeRoleRE            = regexp.MustCompile(`(?is)^\s*REVOKE\s+ROLE\s+([A-Za-z_][A-Za-z0-9_]*)\s+FROM\s+([A-Za-z_][A-Za-z0-9_]*)\s*;?\s*$`)
	unsupportedAdminRE      = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:ROLES|PRIVILEGES|ROLE\b).*?;?\s*$`)
	adminQueryRE            = regexp.MustCompile(`(?is)^\s*(?:SHOW\s+(?:DATABASES|PROCEDURES|TRANSACTIONS|USERS)|TERMINATE\s+TRANSACTIONS?|(?:CREATE|DROP|ALTER)\s+(?:DATABASE|ALIAS|INDEX|CONSTRAINT|FULLTEXT\s+INDEX|VECTOR\s+INDEX|USER)|(?:GRANT|REVOKE)\s+ROLE)`)
	schemaAdminQueryRE      = regexp.MustCompile(`(?is)^\s*(?:CREATE|DROP|ALTER)\s+(?:INDEX|CONSTRAINT|FULLTEXT\s+INDEX|VECTOR\s+INDEX)`)
	schemaShowQueryRE       = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:INDEXES|FULLTEXT\s+INDEXES|VECTOR\s+INDEXES|RANGE\s+INDEXES|TEXT\s+INDEXES|LOOKUP\s+INDEXES|CONSTRAINTS)`)
	terminateTransactionsRE = regexp.MustCompile(`(?is)^\s*TERMINATE\s+TRANSACTIONS?\s+(.+?)\s*;?\s*$`)
	callProcedureRE         = regexp.MustCompile(`(?is)^\s*CALL\s+([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+)`)
)

func hasRole(cs *connState, wanted string) bool {
	for _, role := range cs.roles {
		if wanted == "writer" && strings.EqualFold(role, "writer") {
			return true
		}
		if strings.EqualFold(role, "writer") {
			continue
		}
		rank := func(name string) int {
			switch {
			case strings.EqualFold(name, "admin"):
				return 5
			case strings.EqualFold(name, "architect"):
				return 4
			case strings.EqualFold(name, "publisher"):
				return 3
			case strings.EqualFold(name, "editor"):
				return 2
			case strings.EqualFold(name, "reader"):
				return 1
			default:
				return 0
			}
		}
		if (wanted == "writer" && rank(role) >= 2) || (wanted != "writer" && rank(role) >= rank(wanted)) {
			return true
		}
	}
	return false
}

func hasSchemaManagementRole(cs *connState) bool {
	for _, role := range cs.roles {
		if strings.EqualFold(role, "admin") || strings.EqualFold(role, "architect") {
			return true
		}
	}
	return false
}

func hasReadRole(cs *connState) bool {
	return hasRole(cs, "reader") || hasRole(cs, "writer")
}

func (s *Server) authorizeQuery(cs *connState, query string) error {
	return s.authorizeQueryWithParams(cs, query, nil)
}

func (s *Server) authorizeQueryWithParams(cs *connState, query string, params cypher.Params) error {
	// A server without an auth map is the historical embedded/unauthenticated
	// mode and intentionally keeps its previous behavior.
	if !s.authEnabled() {
		return nil
	}
	if user, ok := s.lookupUser(cs.principal); ok {
		// Roles are mutable through GRANT/REVOKE ROLE. Refresh the connection
		// snapshot before every authorization decision so an already-open Bolt
		// session observes revocations and grants without reconnecting.
		cs.roles = append(cs.roles[:0], user.Roles...)
		if user.Suspended {
			return fmt.Errorf("user is suspended")
		}
		if user.PasswordChangeRequired && !alterCurrentUserRE.MatchString(query) {
			return fmt.Errorf("password change required")
		}
	}
	if adminQueryRE.MatchString(query) && !hasRole(cs, "admin") {
		if schemaAdminQueryRE.MatchString(query) && hasSchemaManagementRole(cs) {
			// architect manages schema; admin is handled above.
		} else if schemaShowQueryRE.MatchString(query) && hasReadRole(cs) {
			// reader/editor/publisher/architect may inspect schema.
		} else {
			return fmt.Errorf("administrative query requires admin role")
		}
	}
	if match := callProcedureRE.FindStringSubmatch(query); len(match) == 2 && cypher.ProcedureIsAdmin(match[1]) && !hasRole(cs, "admin") {
		return fmt.Errorf("administrative procedure requires admin role")
	}
	parsed, err := cypher.Parse(query)
	if err != nil {
		return nil // preserve the parser's normal Bolt error classification
	}
	if cypher.HasWrite(parsed) {
		if !hasRole(cs, "writer") {
			return fmt.Errorf("write query requires writer role")
		}
	} else if !hasReadRole(cs) {
		return fmt.Errorf("read query requires reader role")
	}
	if cypher.HasWrite(parsed) && hasRole(cs, "editor") && !hasRole(cs, "publisher") {
		if err := s.authorizeEditorTokens(cs, parsed, params); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) authorizeEditorTokens(cs *connState, q *cypher.Query, params cypher.Params) error {
	d, err := s.selectedDB(cs)
	if err != nil {
		return err
	}
	labels, types, properties := d.SchemaTokens()
	known := func(values []string, want string) bool {
		for _, value := range values {
			if value == want {
				return true
			}
		}
		return false
	}
	tokens := cypher.WriteTokens(q)
	if tokens.DynamicPropertyKey {
		return fmt.Errorf("editor role cannot write a dynamic property key")
	}
	if tokens.DynamicLabelOrType {
		for _, expression := range tokens.DynamicLabelExpressions {
			value, ok := dynamicTokenParam(expression, params)
			if !ok || !allKnownSchemaTokens(value, labels) {
				return fmt.Errorf("editor role cannot write a dynamic label or relationship type")
			}
		}
		for _, expression := range tokens.DynamicTypeExpressions {
			value, ok := dynamicTokenParam(expression, params)
			if !ok || !allKnownSchemaTokens(value, types) {
				return fmt.Errorf("editor role cannot write a dynamic label or relationship type")
			}
		}
	}
	for _, label := range tokens.Labels {
		if !known(labels, label) {
			return fmt.Errorf("editor role cannot create label %q; publisher role required", label)
		}
	}
	for _, typ := range tokens.Types {
		if !known(types, typ) {
			return fmt.Errorf("editor role cannot create relationship type %q; publisher role required", typ)
		}
	}
	for _, property := range tokens.Properties {
		if !known(properties, property) {
			return fmt.Errorf("editor role cannot create property key %q; publisher role required", property)
		}
	}
	return nil
}

func dynamicTokenParam(expression cypher.Expr, params cypher.Params) (any, bool) {
	variable, ok := expression.(cypher.VarExpr)
	if !ok || params == nil {
		return nil, false
	}
	value, ok := params[variable.Name]
	return value, ok
}

func allKnownSchemaTokens(value any, knownTokens []string) bool {
	known := func(token string) bool {
		for _, candidate := range knownTokens {
			if candidate == token {
				return true
			}
		}
		return false
	}
	check := func(token any) bool {
		name, ok := token.(string)
		return ok && name != "" && known(name)
	}
	switch values := value.(type) {
	case string:
		return check(values)
	case []string:
		if len(values) == 0 {
			return false
		}
		for _, token := range values {
			if !check(token) {
				return false
			}
		}
		return true
	case []any:
		if len(values) == 0 {
			return false
		}
		for _, token := range values {
			if !check(token) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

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
func (s *Server) stream(cs *connState, w *bufio.Writer, n int) {
	p := cs.pend
	if p == nil || p.done {
		s.sendSuccessMap(w, map[string]any{}) // nothing left: complete the pull with an empty terminal success
		return
	}
	count := len(p.rows) - p.off
	if n >= 0 && n < count {
		count = n
	}
	for i := 0; i < count; i++ {
		s.sendRecord(w, p.rows[p.off+i], p.major)
	}
	p.off += count
	if p.off >= len(p.rows) {
		p.done = true
		s.sendSuccessMap(w, map[string]any{}) // terminal success: end of result stream
	}
}

// negotiate picks the highest mutually-supported Bolt version from the client's offered slots. Each slot is 4 bytes
// [0x00, back, minor, major]; a non-zero "back" means the client also accepts every minor from (minor-back) up to minor.
func (s *Server) negotiate(offered []byte) boltVersion {
	accepted := map[boltVersion]bool{}
	for i := 0; i+3 < len(offered); i += 4 {
		back, minor, major := offered[i+1], offered[i+2], offered[i+3]
		if major == 0 || int(minor) < int(back) {
			continue // malformed / reserved slot
		}
		// Drivers commonly offer a newer minor of a supported major (for
		// example Bolt 5.8). The wire features used here are compatible with
		// the supported major baseline, so negotiate that baseline rather than
		// incorrectly falling back to Bolt 3.
		if major == 5 || major == 4 || major == 3 {
			accepted[boltVersion{major: major, minor: 0}] = true
		}
		for m := int(minor) - int(back); m <= int(minor); m++ {
			accepted[boltVersion{major: major, minor: byte(m)}] = true
		}
	}
	for _, v := range supportedVersions {
		if accepted[v] {
			return v
		}
	}
	return boltVersion{major: 3, minor: 0} // no overlap: fall back to the lowest version we support
}

func fieldAt(ps *bolt.PackStruct, i int) any {
	if ps != nil && i >= 0 && i < len(ps.Fields) {
		return ps.Fields[i]
	}
	return nil
}

// sendSuccessMap writes a SUCCESS message whose single field is the given map.
func (s *Server) sendSuccessMap(w *bufio.Writer, m map[string]any) {
	p := bolt.NewPacker()
	p.PackStructStart(msgSuccess, 1)
	s.packMap(p, m)
	s.flushMsg(w, p.Bytes())
}

// sendRecord writes a RECORD message whose single field is the row's value list.
func (s *Server) sendRecord(w *bufio.Writer, row []any, major byte) {
	p := bolt.NewPacker()
	p.PackStructStart(msgRecord, 1)
	p.PackListStart(len(row))
	for _, v := range row {
		bolt.EncodeValueForVersion(p, v, major)
	}
	s.flushMsg(w, p.Bytes())
}

// sendIgnored writes an empty IGNORE message (used to acknowledge RESET).
func (s *Server) sendIgnored(w *bufio.Writer) {
	p := bolt.NewPacker()
	p.PackStructStart(msgIgnored, 0)
	s.flushMsg(w, p.Bytes())
}

// sendFailure writes a FAILURE message carrying a human-readable message and an error code.
func (s *Server) sendFailure(w *bufio.Writer, code, message string) {
	m := map[string]any{"message": message, "code": code}
	p := bolt.NewPacker()
	p.PackStructStart(msgFailure, 1)
	s.packMap(p, m)
	s.flushMsg(w, p.Bytes())
}

// packMap packs a PackStream MAP with the given key/value pairs. Map ordering is not significant on the wire.
func (s *Server) packMap(p *bolt.Packer, m map[string]any) {
	p.PackMapStart(len(m))
	for k, v := range m {
		p.PackString(k)
		bolt.EncodeValue(p, v)
	}
}

// flushMsg writes payload as a single-message chunk sequence (payload + terminating empty chunk) and flushes so the client
// observes it immediately.
func (s *Server) flushMsg(w *bufio.Writer, payload []byte) {
	if err := bolt.WriteChunk(w, payload); err != nil {
		return
	}
	if err := bolt.WriteEmptyChunk(w); err != nil {
		return
	}
}
