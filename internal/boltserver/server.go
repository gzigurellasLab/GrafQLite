// Package boltserver implements a Bolt wire-protocol (v3/v4/v5) TCP server that is compatible with standard neo4j
// drivers, acting as a thin networking layer over a graphdb database and the existing Cypher executor. It contains no
// business logic: it negotiates the protocol, maps RUN/BEGIN/COMMIT/ROLLBACK/PULL onto the DB's transaction primitives,
// and streams result rows back in blocks so the full result set is never held in the server beyond what a single pull
// requests. Each connection runs in its own goroutine with private buffered I/O for low per-message latency under many
// concurrent sessions.
package boltserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

const (
	msgHello      byte = 0x01
	msgGoodbye    byte = 0x02
	msgLogon      byte = 0x6a
	msgLogoff     byte = 0x6b
	msgTelemetry  byte = 0x54
	msgReset      byte = 0x0f
	msgRun        byte = 0x10
	msgBegin      byte = 0x11
	msgCommit     byte = 0x12
	msgRollback   byte = 0x13
	msgRoute      byte = 0x66
	msgDiscardAll byte = 0x2f
	msgPullAll    byte = 0x3f
	msgSuccess    byte = 0x70
	msgRecord     byte = 0x71
	msgIgnored    byte = 0x7e
	msgFailure    byte = 0x7f
)

// handshakeMagic is the fixed 4-byte "GoGoBolt" prefix of the client's binary version-negotiation packet.
var handshakeMagic = [4]byte{0x60, 0x60, 0xb0, 0x17}

// defaultLoginTimeout is Neo4j's default.
const defaultLoginTimeout = 30 * time.Second

type boltVersion struct {
	major, minor byte
}

func (v boltVersion) before(other boltVersion) bool {
	return v.major < other.major || v.major == other.major && v.minor < other.minor
}

// User configures one Bolt principal. Admin users may run catalog and schema
// administration; writer users may mutate graph data; reader users are limited
// to read-only queries. A role implies all capabilities below it.
type User struct {
	Password      string `json:"-"`
	Roles         []string
	Tags          []string           `json:"tags,omitempty"`
	AuthProviders []UserAuthProvider `json:"authProviders,omitempty"`
	// AuthProvider and AuthProviderID are retained for older auth catalogs.
	// New mutations keep them synchronized with the first AuthProviders entry.
	AuthProvider   string `json:"authProvider,omitempty"`
	AuthProviderID string `json:"authProviderId,omitempty"`
	// OIDCClaims are trusted runtime identity attributes; they are never stored
	// in the local auth catalog and must only be populated by the server host.
	OIDCClaims             map[string]any `json:"-"`
	PasswordChangeRequired bool
	Suspended              bool
	HomeDatabase           string `json:"homeDatabase,omitempty"`
	PasswordHash           string `json:"passwordHash,omitempty"`
	PasswordSalt           string `json:"passwordSalt,omitempty"`
	// PasswordVersion is how the password is hashed, see passwordDigest.
	PasswordVersion string `json:"passwordVersion,omitempty"`
}

// Privilege is a local, durable authorization rule attached to a role. Effect
// is GRANT or DENY; Action is a normalized capability such as READ, WRITE,
// SCHEMA, or ADMIN; Graph is a database name or "*".
type Privilege struct {
	Effect            string                 `json:"effect"`
	Immutable         bool                   `json:"immutable,omitempty"`
	Action            string                 `json:"action"`
	Scope             string                 `json:"scope"`
	Graph             string                 `json:"graph"`
	EntityKind        string                 `json:"entityKind,omitempty"`
	Elements          []string               `json:"elements,omitempty"`
	Properties        []string               `json:"properties,omitempty"`
	Users             []string               `json:"users,omitempty"`
	PredicateVariable string                 `json:"predicateVariable,omitempty"`
	Predicate         string                 `json:"predicate,omitempty"`
	PatternProperties string                 `json:"patternProperties,omitempty"`
	StartVariable     string                 `json:"startVariable,omitempty"`
	StartLabels       []string               `json:"startLabels,omitempty"`
	EndVariable       string                 `json:"endVariable,omitempty"`
	EndLabels         []string               `json:"endLabels,omitempty"`
	PatternDirection  string                 `json:"patternDirection,omitempty"`
	PathPattern       string                 `json:"pathPattern,omitempty"`
	PathBindings      []PrivilegePathBinding `json:"pathBindings,omitempty"`
}

// PrivilegePathBinding identifies a named node or relationship variable in a
// graph privilege path selector.
type PrivilegePathBinding struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type persistedAuth struct {
	Users          map[string]User        `json:"users"`
	RolePrivileges map[string][]Privilege `json:"rolePrivileges,omitempty"`
	ImmutableRoles map[string]bool        `json:"immutableRoles,omitempty"`
	ChangedRoles   map[string]bool        `json:"changedRoles,omitempty"`
	AuthRules      map[string]AuthRule    `json:"authRules,omitempty"`
}

// AuthRule is a native local ABAC rule. Conditions are pure Cypher predicates;
// `abac.native.user_tags()` resolves to the user's persisted tag set.
type AuthRule struct {
	Name      string   `json:"name"`
	Condition string   `json:"condition"`
	Enabled   bool     `json:"enabled"`
	Roles     []string `json:"roles,omitempty"`
}

// supportedVersions are the Bolt versions of Neo4j 5.26 and 2026.x. Each entry
// covers the minor versions from one to another. Bolt 5.5 was never released.
var supportedVersions = []struct{ major, from, to byte }{{4, 0, 4}, {5, 0, 4}, {5, 6, 8}, {6, 0, 1}}

// manifestVersion is what a client offers to ask for the supported versions.
var manifestVersion = boltVersion{255, 1}

// Server is a Bolt protocol server backed by a *db.DB. It is safe for concurrent use; each accepted connection is
// handled in its own goroutine with private buffered I/O and independent session/transaction state.
type Server struct {
	// loginTimeout limits how long a client may take to authenticate. Zero
	// means defaultLoginTimeout.
	loginTimeout   time.Duration
	db             *db.DB
	manager        *db.Manager
	version        string // advertised to clients in the HELLO response
	users          map[string]User
	usersMu        sync.RWMutex
	logins         loginLimit
	transactions   openTransactions
	usersPath      string
	sharedUsers    *db.SharedEntry // instead of the path in a cluster
	loadError      error           // the stored users cannot be read
	rolePrivileges map[string][]Privilege
	immutableRoles map[string]bool
	changedRoles   map[string]bool // see built_in_roles.go
	authRules      map[string]AuthRule
	oidcProviders  map[string]configuredOIDCProvider
	// nil preserves the local profile's legacy behavior; a non-nil map is an
	// explicit ABAC provider allowlist, and an empty map disables ABAC rules.
	abacAuthorizationProviders map[string]bool
	connectionsMu              sync.RWMutex
	connections                map[string]map[string]any
	connectionStates           map[string]*connState
	connectionSequence         atomic.Uint64
	querySequence              atomic.Uint64
	queryLog                   *queryLog
	securityLog                *securityLog
	relays                     *relayDialer // nil without server-side routing
	tlsReloadMu                sync.RWMutex
	tlsReloader                func() error
	catalog                    *catalogChanges // only in the view of a transaction
	lifecycleMu                sync.Mutex
	lifecycleTail              <-chan struct{}
	lifecycleDatabaseTails     map[string]<-chan struct{}
	lifecyclePending           map[string]<-chan struct{} // jobs that later statements on a database wait for
	lifecycleNextID            uint64
	lifecycleStates            map[string]databaseLifecycleState
}

// NewServer constructs a Bolt server over d, advertising versionString (e.g. "graphdb 1.0").
func NewServer(d *db.DB, versionString string) *Server { return &Server{db: d, version: versionString} }

// SetTLSReloader attaches the listener's atomic certificate-reload operation
// to DBMS procedures. It is configured by the host before Serve starts.
func (s *Server) SetTLSReloader(reload func() error) {
	s.tlsReloadMu.Lock()
	s.tlsReloader = reload
	s.tlsReloadMu.Unlock()
}

func (s *Server) configuredTLSReloader() func() error {
	s.tlsReloadMu.RLock()
	defer s.tlsReloadMu.RUnlock()
	return s.tlsReloader
}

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
	s := &Server{db: d, version: versionString, users: copyUsers(users), rolePrivileges: map[string][]Privilege{"public": defaultPublicPrivileges()}, immutableRoles: map[string]bool{}}
	if d != nil {
		s.usersPath = d.Path() + ".auth.json"
	}
	if s.loadError = s.loadUsers(); s.loadError == nil {
		s.persistUsers()
	}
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
	s.rolePrivileges = map[string][]Privilege{"public": defaultPublicPrivileges()}
	s.immutableRoles = map[string]bool{}
	if m != nil {
		s.usersPath = filepath.Join(m.Root(), "auth.json")
		s.sharedUsers = m.ShareEntry("auth.json", s.loadSharedUsers, s.encodeUsers)
	}
	if s.sharedUsers != nil {
		s.loadError = s.loadSharedUsers()
		return s
	}
	if s.loadError = s.loadUsers(); s.loadError == nil {
		s.persistUsers()
	}
	return s
}

func defaultPublicPrivileges() []Privilege {
	return []Privilege{
		{Effect: "GRANT", Action: "ACCESS", Scope: "DATABASE", Graph: "HOME"},
		{Effect: "GRANT", Action: "EXECUTE PROCEDURE *", Scope: "DBMS"},
		{Effect: "GRANT", Action: "EXECUTE USER DEFINED FUNCTION *", Scope: "DBMS"},
		{Effect: "GRANT", Action: "LOAD", Scope: "FILE", Graph: "ALL DATA"},
	}
}

func copyUsers(users map[string]User) map[string]User {
	if len(users) == 0 {
		return nil
	}
	out := make(map[string]User, len(users))
	for name, user := range users {
		user.Roles = append([]string(nil), user.Roles...)
		user.Tags = append([]string(nil), user.Tags...)
		user.AuthProviders = append([]UserAuthProvider(nil), user.AuthProviders...)
		user.OIDCClaims = cloneAuthAttributes(user.OIDCClaims)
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
	user, ok := s.users[name]
	user.Roles = append([]string(nil), user.Roles...)
	user.Tags = append([]string(nil), user.Tags...)
	user.AuthProviders = append([]UserAuthProvider(nil), user.AuthProviders...)
	user.OIDCClaims = cloneAuthAttributes(user.OIDCClaims)
	rules := make([]AuthRule, 0, len(s.authRules))
	for _, rule := range s.authRules {
		rule.Roles = append([]string(nil), rule.Roles...)
		rules = append(rules, rule)
	}
	providers := cloneABACAuthorizationProviders(s.abacAuthorizationProviders)
	s.usersMu.RUnlock()
	sort.Slice(rules, func(i, j int) bool { return rules[i].Name < rules[j].Name })
	if ok {
		user.Roles = authRuleGrantedRoles(rules, user, providers, time.Now())
	}
	return user, ok
}

func (s *Server) lookupOIDCUser(provider, subject string, claims map[string]any) (string, User, bool) {
	s.usersMu.RLock()
	var name string
	var user User
	for candidate, configured := range s.users {
		for _, authProvider := range authProvidersForUser(configured) {
			configuredProvider, isOIDC := oidcProviderNameForUserAuth(authProvider.Name)
			if isOIDC && strings.EqualFold(configuredProvider, provider) && authProvider.ID == subject && authProvider.ID != "" {
				name, user = candidate, configured
				break
			}
		}
		if name != "" {
			break
		}
	}
	if name == "" {
		s.usersMu.RUnlock()
		return "", User{}, false
	}
	user.Roles = append([]string(nil), user.Roles...)
	user.Tags = append([]string(nil), user.Tags...)
	user.AuthProviders = append([]UserAuthProvider(nil), user.AuthProviders...)
	user.OIDCClaims = cloneAuthAttributes(claims)
	rules := make([]AuthRule, 0, len(s.authRules))
	for _, rule := range s.authRules {
		rule.Roles = append([]string(nil), rule.Roles...)
		rules = append(rules, rule)
	}
	providers := cloneABACAuthorizationProviders(s.abacAuthorizationProviders)
	s.usersMu.RUnlock()
	sort.Slice(rules, func(i, j int) bool { return rules[i].Name < rules[j].Name })
	user.Roles = authRuleGrantedRoles(rules, user, providers, time.Now())
	return name, user, true
}

// loadUsers reads the stored users, roles, privileges, and rules. After an
// error, the server must not start: it would not know what it has to deny.
func (s *Server) loadUsers() error {
	if s.usersPath == "" {
		return nil
	}
	data, err := os.ReadFile(s.usersPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return s.decodeUsers(data, err)
}

// loadSharedUsers reads the users that all servers of a cluster have. They
// replace those of the configuration, which only a new cluster gets.
func (s *Server) loadSharedUsers() error {
	data, err := s.sharedUsers.Load()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	next := &Server{manager: s.manager, usersPath: s.usersPath}
	if err := next.decodeUsers(data, err); err != nil {
		return err
	}
	s.users, s.rolePrivileges, s.immutableRoles = next.users, next.rolePrivileges, next.immutableRoles
	s.changedRoles, s.authRules = next.changedRoles, next.authRules
	return nil
}

// decodeUsers adds the stored users to those of the configuration. The error is
// the one of the reading.
func (s *Server) decodeUsers(data []byte, err error) error {
	var state persistedAuth
	if err == nil {
		err = json.Unmarshal(data, &state)
	}
	if err != nil {
		return s.unreadableUsers(err)
	}
	if state.Users == nil {
		// Backward compatibility with the original auth.json shape, which was
		// a plain username-to-user map.
		var legacy map[string]User
		if err := json.Unmarshal(data, &legacy); err != nil {
			return s.unreadableUsers(err)
		}
		state.Users = legacy
	}
	if s.rolePrivileges == nil {
		s.rolePrivileges = map[string][]Privilege{}
	}
	for role, privileges := range state.RolePrivileges {
		stored := privileges
		privileges = nil
		for _, privilege := range stored {
			privileges = append(privileges, singlePrivileges(privilege)...)
		}
		if s.manager == nil {
			for index := range privileges {
				privileges[index].Graph = strings.Join(currentDefaultName(strings.Split(privileges[index].Graph, ",")), ",")
			}
		}
		s.rolePrivileges[role] = privileges
	}
	if s.immutableRoles == nil {
		s.immutableRoles = map[string]bool{}
	}
	for role, immutable := range state.ImmutableRoles {
		if immutable {
			s.immutableRoles[roleKey(role)] = true
		}
	}
	s.changedRoles = state.ChangedRoles
	s.restoreRolesOfConfiguredUsers()
	if s.authRules == nil {
		s.authRules = map[string]AuthRule{}
	}
	for name, rule := range state.AuthRules {
		if _, exists := s.authRules[name]; !exists {
			rule.Roles = s.storedRoles(rule.Roles)
			s.authRules[name] = rule
		}
	}
	if s.users == nil {
		s.users = make(map[string]User)
	}
	for name, user := range state.Users {
		if _, configured := s.users[name]; !configured {
			user.Roles = s.storedRoles(user.Roles)
			s.users[name] = user
		}
	}
	return nil
}

func (s *Server) unreadableUsers(err error) error {
	return fmt.Errorf("read the stored users, roles, and privileges: %w. Restore %s from a backup. If you remove it, all of them are lost", err, s.usersPath)
}

// currentDefaultName replaces the name that the database of a single file had
// in version 0.1.
func currentDefaultName(names []string) []string {
	names = slices.Clone(names)
	for index, name := range names {
		if cypher.IsDefaultDatabaseName(name) {
			names[index] = cypher.DefaultDatabaseName
		}
	}
	return names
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
	if s.loadError != nil {
		return s.loadError
	}
	if s.usersPath == "" {
		return nil
	}
	data, err := s.encodeUsersLocked()
	if err != nil || data == nil {
		return err
	}
	if s.sharedUsers != nil {
		return s.sharedUsers.Save(data)
	}
	return storage.ReplaceFile(s.usersPath, data)
}

func (s *Server) encodeUsers() ([]byte, error) {
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	return s.encodeUsersLocked()
}

// encodeUsersLocked returns nil if there is nothing to store.
func (s *Server) encodeUsersLocked() ([]byte, error) {
	if len(s.users) == 0 && len(s.rolePrivileges) == 0 && len(s.immutableRoles) == 0 && len(s.authRules) == 0 {
		return nil, nil
	}
	if s.users == nil {
		s.users = map[string]User{}
	}
	for name, user := range s.users {
		if user.PasswordHash == "" && user.Password != "" {
			(&passwordValue{text: user.Password}).setOn(&user)
			s.users[name] = user
		}
	}
	return json.MarshalIndent(persistedAuth{Users: s.users, RolePrivileges: s.rolePrivileges, ImmutableRoles: s.immutableRoles, ChangedRoles: s.changedRoles, AuthRules: s.authRules}, "", "  ")
}
