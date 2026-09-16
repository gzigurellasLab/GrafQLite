// Package boltserver implements a Bolt wire-protocol (v3/v4/v5) TCP server that is compatible with standard neo4j
// drivers, acting as a thin networking layer over a graphdb database and the existing Cypher executor. It contains no
// business logic: it negotiates the protocol, maps RUN/BEGIN/COMMIT/ROLLBACK/PULL onto the DB's transaction primitives,
// and streams result rows back in blocks so the full result set is never held in the server beyond what a single pull
// requests. Each connection runs in its own goroutine with private buffered I/O for low per-message latency under many
// concurrent sessions.
package boltserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/gzigurella/GrafQLite/internal/db"
)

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
