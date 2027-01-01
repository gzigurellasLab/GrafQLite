package boltserver

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
)

type oidcIDTokenVerifier interface {
	Verify(context.Context, string) (*oidc.IDToken, error)
}

type configuredOIDCProvider struct {
	issuer   string
	clientID string
	verifier oidcIDTokenVerifier
}

var oidcProviderNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)

// ConfigureOIDCProvider discovers and configures an OpenID Connect issuer for
// Bolt bearer-token authentication. Call it during server setup; discovery is
// performed with ctx and no token is retained by the server.
func (s *Server) ConfigureOIDCProvider(ctx context.Context, name, issuer, clientID string) error {
	name, issuer, clientID = strings.TrimSpace(name), strings.TrimSpace(issuer), strings.TrimSpace(clientID)
	if name == "" || issuer == "" || clientID == "" {
		return fmt.Errorf("OIDC provider name, issuer, and client ID are required")
	}
	if !oidcProviderNameRE.MatchString(name) {
		return fmt.Errorf("invalid OIDC provider name %q", name)
	}
	name = strings.ToLower(name)
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return fmt.Errorf("discover OIDC provider %q: %w", name, err)
	}
	configured := configuredOIDCProvider{
		issuer:   issuer,
		clientID: clientID,
		verifier: provider.Verifier(&oidc.Config{ClientID: clientID}),
	}
	s.usersMu.Lock()
	if s.oidcProviders == nil {
		s.oidcProviders = make(map[string]configuredOIDCProvider)
	}
	s.oidcProviders[name] = configured
	s.usersMu.Unlock()
	return nil
}

// ConfigureABACAuthorizationProviders restricts which identity providers may
// be read by ABAC rule accessors. Configure OIDC providers first, then pass
// "oidc" and/or "native" here. An empty list disables rule evaluation;
// leaving this API unused also disables rule evaluation, matching Neo4j's
// default empty dbms.security.abac.authorization_providers setting.
func (s *Server) ConfigureABACAuthorizationProviders(providers ...string) error {
	allowed := make(map[string]bool, len(providers))
	for _, provider := range providers {
		name := strings.ToLower(strings.TrimSpace(provider))
		if name != "native" && name != "oidc" {
			return fmt.Errorf("unsupported ABAC authorization provider %q", provider)
		}
		if allowed[name] {
			return fmt.Errorf("duplicate ABAC authorization provider %q", provider)
		}
		allowed[name] = true
	}
	s.usersMu.Lock()
	defer s.usersMu.Unlock()
	if allowed["oidc"] && len(s.oidcProviders) == 0 {
		return fmt.Errorf("ABAC OIDC provider requires at least one configured OIDC issuer")
	}
	s.abacAuthorizationProviders = allowed
	return nil
}

func cloneABACAuthorizationProviders(providers map[string]bool) map[string]bool {
	if providers == nil {
		return nil
	}
	copy := make(map[string]bool, len(providers))
	for provider, enabled := range providers {
		copy[provider] = enabled
	}
	return copy
}

// oidcProviderNameForUserAuth reads the provider of a user: oidc-name, as in
// Neo4j, or oidc:name.
func oidcProviderNameForUserAuth(authProvider string) (string, bool) {
	provider := strings.ToLower(strings.TrimSpace(authProvider))
	if provider == "oidc" {
		return "oidc", true
	}
	name, ok := strings.CutPrefix(strings.Replace(provider, "oidc-", "oidc:", 1), "oidc:")
	return name, ok && oidcProviderNameRE.MatchString(name)
}

// definesAuthProvider reports whether users of an auth provider can log in.
func (s *Server) definesAuthProvider(name string) bool {
	provider, isOIDC := oidcProviderNameForUserAuth(name)
	s.usersMu.RLock()
	defer s.usersMu.RUnlock()
	_, configured := s.oidcProviders[provider]
	return isOIDC && configured || strings.EqualFold(name, "native")
}

func (s *Server) verifyOIDCBearer(ctx context.Context, realm, rawToken string) (string, map[string]any, bool) {
	if strings.TrimSpace(rawToken) == "" {
		return "", nil, false
	}
	realm = strings.ToLower(strings.TrimSpace(realm))
	s.usersMu.RLock()
	providers := make(map[string]configuredOIDCProvider, len(s.oidcProviders))
	for name, provider := range s.oidcProviders {
		providers[name] = provider
	}
	s.usersMu.RUnlock()
	if realm != "" {
		provider, ok := providers[realm]
		if !ok {
			return "", nil, false
		}
		claims, ok := verifyOIDCToken(ctx, provider, rawToken)
		return realm, claims, ok
	}
	matchedName := ""
	var matchedClaims map[string]any
	for name, provider := range providers {
		if claims, ok := verifyOIDCToken(ctx, provider, rawToken); ok {
			if matchedName != "" {
				// An audience accepted by multiple configured identities cannot be
				// mapped safely without an explicit Bolt realm.
				return "", nil, false
			}
			matchedName, matchedClaims = name, claims
		}
	}
	if matchedName != "" {
		return matchedName, matchedClaims, true
	}
	return "", nil, false
}

func verifyOIDCToken(ctx context.Context, provider configuredOIDCProvider, rawToken string) (map[string]any, bool) {
	if provider.verifier == nil {
		return nil, false
	}
	token, err := provider.verifier.Verify(ctx, rawToken)
	if err != nil || token == nil || token.Subject == "" || token.Issuer != provider.issuer {
		return nil, false
	}
	claims := make(map[string]any)
	if err := token.Claims(&claims); err != nil {
		return nil, false
	}
	return claims, true
}
