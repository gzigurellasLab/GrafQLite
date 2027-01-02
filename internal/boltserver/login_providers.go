package boltserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

var (
	errTokenExpired         = errors.New("The token has expired. Log in again with a new one.")
	errLoginExpired         = errors.New("The login has expired, as the groups of the user can have changed. Log in again.")
	errAuthProviderFailed   = errors.New("The auth provider does not work, so that nobody can log in through it.")
	errAuthProviderTimeout  = errors.New("The auth provider does not answer in time.")
	errNotDefinedAsProvider = errors.New("unknown auth provider")
)

const native = "native" // is the provider for the users of this server

// loginProviders check the logins and give roles to the users.
type loginProviders struct {
	cypher.LoginProviders
	identity  map[string]*identityProvider // by names such as oidc-okta
	directory *directory                   // nil without the provider ldap
	version   int64                        // of the settings
	fixed     bool                         // the settings do not matter
}

// UseLoginSettings lets the providers of the settings check the logins. Without
// this call, only the users of this server can log in.
func (s *Server) UseLoginSettings() error {
	version := cypher.LoginSettingsVersion()
	providers := loginProviders{LoginProviders: cypher.CurrentLoginProviders(), version: version, identity: map[string]*identityProvider{}}
	for _, name := range slices.Concat(providers.Authentication, providers.Authorization) {
		short, found := strings.CutPrefix(name, singleSignOn)
		switch {
		case name == native:
		case found:
			settings, err := cypher.SingleSignOnNamed(short)
			if err != nil {
				return fmt.Errorf("the auth provider %s: %w", name, err)
			}
			providers.identity[name] = newIdentityProvider(settings)
		case name == ldapProvider:
			settings, err := cypher.CurrentDirectory()
			if err != nil {
				return fmt.Errorf("the auth provider %s: %w", name, err)
			}
			providers.directory = &directory{settings}
		default:
			return fmt.Errorf("%w %q: use native, ldap, or oidc-NAME", errNotDefinedAsProvider, name)
		}
	}
	if len(providers.Authentication) == 0 {
		return errors.New("without an authentication provider, nobody can log in")
	}
	for _, name := range providers.Attributes {
		if !slices.Contains(providers.Authorization, name) {
			return fmt.Errorf("the provider %s of attributes is not one of the authorization providers", name)
		}
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	s.providers = providers
	return nil
}

// currentProviders returns the providers, and first reads the settings again if
// dbms.setConfigValue changed them.
func (s *Server) currentProviders() (loginProviders, error) {
	s.usersMu.RLock()
	providers := s.providers
	s.usersMu.RUnlock()
	if providers.fixed || providers.version == cypher.LoginSettingsVersion() {
		return providers, nil
	}
	if err := s.UseLoginSettings(); err != nil {
		return providers, err
	}
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	return s.providers, nil
}

func (p *loginProviders) authenticates(name string) bool {
	return p.Authentication == nil && name == native || slices.Contains(p.Authentication, name)
}

func (p *loginProviders) authorizes(name string) bool {
	return p.Authorization == nil && name == native || slices.Contains(p.Authorization, name)
}

// definesAuthProvider reports whether users of an auth provider can log in.
func (s *Server) definesAuthProvider(name string) bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	return s.providers.authenticates(strings.ToLower(name))
}

// needsLocalUser tells if logins of other systems belong to users of this server.
func (s *Server) needsLocalUser() bool {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	return s.providers.NeedsLocalUser
}

// outsider is a client whose login another system has checked.
type outsider struct {
	Provider string         `json:"provider"` // such as oidc-okta
	Roles    []string       `json:"roles"`    // that its groups have
	Claims   map[string]any `json:"claims,omitempty"`
	Until    time.Time      `json:"until"` // when it has to log in again
	version  int64          // of the settings
	name     string         // in the directory that can be asked for the roles again
}

// loginWithToken asks the identity providers about a token. The realm can name
// one of them.
func (s *Server) loginWithToken(ctx context.Context, realm, token string) (string, *outsider, error) {
	providers, err := s.currentProviders()
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errAuthProviderFailed, err)
	}
	realm = strings.ToLower(strings.TrimSpace(realm))
	failure := errWrongCredentials
	for _, name := range providers.Authentication {
		provider := providers.identity[name]
		if provider == nil || realm != "" && realm != name && singleSignOn+realm != name {
			continue
		}
		login, err := provider.check(ctx, token)
		if err != nil {
			if !errors.Is(err, errWrongCredentials) {
				failure = err
			}
			continue
		}
		user, err := s.userOfLogin(name, login.id)
		if err != nil {
			return login.id, nil, err
		}
		client := &outsider{version: providers.version, Provider: name, Claims: login.claims, Until: login.expires}
		if providers.Lifetime != 0 {
			client.Until = time.Now().Add(providers.Lifetime)
		}
		if providers.authorizes(name) {
			client.Roles = rolesOfGroups(login.groups, provider.settings.Mapping)
		}
		return user, client, nil
	}
	return "", nil, failure
}

// loginWithPassword asks the providers about a password, in their order. The
// realm can name one of them.
func (s *Server) loginWithPassword(realm, principal, password string) (string, *outsider, error) {
	providers, err := s.currentProviders()
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", errAuthProviderFailed, err)
	}
	names := providers.Authentication
	if names == nil {
		names = []string{native}
	}
	realm = strings.ToLower(strings.TrimSpace(realm))
	failure := errWrongCredentials
	for _, name := range names {
		if realm != "" && (realm == native || realm == ldapProvider) && realm != name {
			continue
		}
		var client *outsider
		user, err := principal, errWrongCredentials
		switch name {
		case native:
			if err = s.checkPassword(principal, password); err == nil {
				client = s.fromDirectory(&providers, native, principal)
			}
		case ldapProvider:
			user, client, err = s.loginWithDirectory(&providers, principal, password)
		}
		if err == nil {
			return user, client, nil
		}
		if !errors.Is(err, errWrongCredentials) {
			failure = err
		}
	}
	return "", nil, failure
}

func (s *Server) loginWithDirectory(providers *loginProviders, principal, password string) (string, *outsider, error) {
	login, err := providers.directory.check(principal, password)
	if err != nil {
		return "", nil, err
	}
	user := principal
	if providers.NeedsLocalUser {
		if user, err = s.userOfLogin(ldapProvider, login.id); err != nil {
			return "", nil, err
		}
	}
	return user, providers.outsiderOf(ldapProvider, principal, login), nil
}

// outsiderOf returns a client with the roles that the directory gives.
func (p *loginProviders) outsiderOf(provider, principal string, login *externalLogin) *outsider {
	client := &outsider{version: p.version, Provider: provider, Until: time.Now().Add(p.Lifetime)}
	if p.authorizes(ldapProvider) {
		client.Roles = p.directory.roles(login.groups)
	}
	if p.directory.settings.UseSystemAccount {
		client.name = principal
	} else if p.Lifetime == 0 {
		client.Until = time.Now().AddDate(100, 0, 0)
	}
	return client
}

// fromDirectory gives the roles of the directory to a user whom another provider
// has checked. That needs the system account. It returns nil if the directory
// does not know the user, or does not answer.
func (s *Server) fromDirectory(providers *loginProviders, provider, principal string) *outsider {
	if !providers.authorizes(ldapProvider) || !providers.directory.settings.UseSystemAccount {
		return nil
	}
	login, err := providers.directory.groupsOf(principal)
	if err != nil {
		return nil
	}
	return providers.outsiderOf(provider, principal, login)
}

// rolesOfGroups returns the roles of groups. Without a mapping, each group
// stands for the role with its name.
func rolesOfGroups(groups []string, mapping map[string][]string) []string {
	if mapping == nil {
		return groups
	}
	var roles []string
	for _, group := range groups {
		roles = appendUniqueRoleNames(roles, mapping[group]...)
	}
	return roles
}

// userOfLogin returns the name of somebody whom another system knows by an ID.
// It is the ID itself unless the setting for local users is on.
func (s *Server) userOfLogin(provider, id string) (string, error) {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	if !s.providers.NeedsLocalUser {
		return id, nil
	}
	for _, name := range slices.Sorted(maps.Keys(s.users)) {
		for _, one := range authProvidersForUser(s.users[name]) {
			same := one.ID == id || provider == ldapProvider && sameEntry(one.ID, id)
			if same && sameAuthProvider(one.Name, provider) {
				return name, nil
			}
		}
	}
	return "", fmt.Errorf("%w: no user has this ID of %s", errWrongCredentials, provider)
}

func sameAuthProvider(ofUser, provider string) bool {
	name, external := oidcProviderNameForUserAuth(ofUser)
	return external && singleSignOn+name == provider || strings.EqualFold(ofUser, provider)
}

// forClient returns what a client may know about a failed login. The security
// log has the whole error.
func forClient(err error) error {
	for _, known := range []error{errWrongCredentials, errTooManyLogins, errTokenExpired, errLoginExpired, errAuthProviderFailed, errAuthProviderTimeout} {
		if errors.Is(err, known) {
			return known
		}
	}
	return err
}

// checkLogin refuses a new transaction after the login of another system has
// expired, or after a change of the settings about it. With a system account, it
// asks the directory for the roles again instead.
func (s *Server) checkLogin(cs *connState) error {
	from := cs.outsider
	switch {
	case from == nil || from.version == cypher.LoginSettingsVersion() && time.Now().Before(from.Until):
		return nil
	case from.version != cypher.LoginSettingsVersion() || from.name == "":
		return errLoginExpired
	}
	s.usersMu.RLock()
	providers := s.providers
	s.usersMu.RUnlock()
	login, err := providers.directory.groupsOf(from.name)
	switch {
	case err == nil:
		cs.outsider = providers.outsiderOf(from.Provider, from.name, login)
	case errors.Is(err, errWrongCredentials) && from.Provider == native:
		cs.outsider = nil
	case errors.Is(err, errWrongCredentials):
		return errLoginExpired
	default:
		return forClient(err)
	}
	user, ok := s.userFrom(cs.authPrincipal, cs.outsider)
	if !ok || user.Suspended {
		return errLoginExpired
	}
	cs.authRoles = user.Roles
	if cs.impersonatedUser == "" {
		cs.roles = slices.Clone(user.Roles)
	}
	cs.relay.close() // another server has the old roles
	cs.relay = nil
	return nil
}

// sessionUser returns the user of a connection with the roles of the moment.
func (s *Server) sessionUser(cs *connState) (User, bool) {
	if cs.outsider == nil || cs.impersonatedUser != "" {
		return s.lookupUser(cs.principal)
	}
	return s.userFrom(cs.principal, cs.outsider)
}

func (s *Server) lookupUser(name string) (User, bool) { return s.userFrom(name, nil) }

// userFrom returns a user with all roles: those that were granted, those that
// the groups of the login have, and those of auth rules.
func (s *Server) userFrom(name string, from *outsider) (User, bool) {
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	user, ok := s.users[name]
	if !ok && (from == nil || s.providers.NeedsLocalUser) {
		return User{}, false
	}
	user = copyUser(user)
	attributes := map[string]bool{}
	for _, provider := range s.providers.Attributes {
		attributes[provider] = true
	}
	if !s.providers.authorizes(native) {
		user.Roles = nil
	}
	if from != nil {
		user.PasswordChangeRequired = user.PasswordChangeRequired && from.Provider == native
		user.OIDCClaims = from.Claims
		attributes["oidc"] = attributes["oidc"] || attributes[from.Provider]
		for _, role := range from.Roles {
			if s.roleExists(role) {
				user.Roles = appendUniqueRoleNames(user.Roles, role)
			}
		}
	}
	rules := slices.Collect(maps.Values(s.authRules))
	sort.Slice(rules, func(i, j int) bool { return rules[i].Name < rules[j].Name })
	user.Roles = authRuleGrantedRoles(rules, user, attributes, time.Now())
	return user, true
}

// text and readOutsider are for other servers of a cluster.
func (o *outsider) text() string {
	text, _ := json.Marshal(o)
	return string(text)
}

func readOutsider(text string) (*outsider, error) {
	client := outsider{version: cypher.LoginSettingsVersion()}
	return &client, json.Unmarshal([]byte(text), &client)
}
