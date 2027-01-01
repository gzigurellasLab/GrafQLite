package boltserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const singleSignOn = "oidc-" // is what the names of these providers begin with

// identityProvider checks the tokens of an OpenID Connect provider.
type identityProvider struct {
	settings *cypher.SingleSignOn
	client   *http.Client

	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier // nil before the first token
	userInfo string
}

func newIdentityProvider(settings *cypher.SingleSignOn) *identityProvider {
	return &identityProvider{settings: settings, client: &http.Client{Timeout: 10 * time.Second}}
}

var oidcProviderNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*$`)

// oidcProviderNameForUserAuth reads the provider of a user: oidc-name, as in
// Neo4j, or oidc:name.
func oidcProviderNameForUserAuth(authProvider string) (string, bool) {
	provider := strings.ToLower(strings.TrimSpace(authProvider))
	if provider == "oidc" {
		return "oidc", true
	}
	name, ok := strings.CutPrefix(strings.Replace(provider, singleSignOn, "oidc:", 1), "oidc:")
	return name, ok && oidcProviderNameRE.MatchString(name)
}

// open asks the discovery endpoint for what the settings do not say. It is
// called with the first token, so that the server starts without the provider.
func (p *identityProvider) open(ctx context.Context) (*oidc.IDTokenVerifier, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.verifier != nil {
		return p.verifier, p.userInfo, nil
	}
	found := struct {
		Issuer     string   `json:"issuer"`
		Keys       string   `json:"jwks_uri"`
		UserInfo   string   `json:"userinfo_endpoint"`
		Algorithms []string `json:"id_token_signing_alg_values_supported"`
	}{}
	if p.settings.Discovery != "" {
		if err := p.get(ctx, p.settings.Discovery, "", &found); err != nil {
			return nil, "", err
		}
	}
	issuer, keys := cmp.Or(p.settings.Issuer, found.Issuer), cmp.Or(p.settings.Keys, found.Keys)
	if issuer == "" || keys == "" {
		return nil, "", fmt.Errorf("%w: the discovery endpoint does not name the issuer and the address of its keys", errAuthProviderFailed)
	}
	// Never one with a shared secret, whatever the provider says.
	algorithms := []string{oidc.RS256, oidc.RS384, oidc.RS512, oidc.ES256, oidc.ES384, oidc.ES512, oidc.PS256, oidc.PS384, oidc.PS512, oidc.EdDSA}
	if len(found.Algorithms) != 0 {
		algorithms = slices.DeleteFunc(algorithms, func(one string) bool { return !slices.Contains(found.Algorithms, one) })
	}
	background := oidc.ClientContext(context.Background(), p.client)
	p.verifier = oidc.NewVerifier(issuer, oidc.NewRemoteKeySet(background, keys), &oidc.Config{
		SkipClientIDCheck:    true, // there can be several, see check
		SupportedSigningAlgs: algorithms,
	})
	p.userInfo = cmp.Or(p.settings.UserInfo, found.UserInfo)
	return p.verifier, p.userInfo, nil
}

func (p *identityProvider) get(ctx context.Context, address, token string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return fmt.Errorf("%w: %w", errAuthProviderFailed, err)
	}
	request.Header.Set("Accept", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := p.client.Do(request)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %w", errAuthProviderTimeout, err)
		}
		return fmt.Errorf("%w: %w", errAuthProviderFailed, err)
	}
	defer response.Body.Close() //nolint:errcheck
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %s answers %s", errAuthProviderFailed, address, response.Status)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(into); err != nil {
		return fmt.Errorf("%w: %s: %w", errAuthProviderFailed, address, err)
	}
	return nil
}

// externalLogin is what another system says about a user.
type externalLogin struct {
	id      string // that CREATE USER … SET AUTH names
	groups  []string
	claims  map[string]any
	expires time.Time
}

// check verifies a token, and reads the user and the groups.
func (p *identityProvider) check(ctx context.Context, raw string) (*externalLogin, error) {
	verifier, userInfo, err := p.open(ctx)
	if err != nil {
		return nil, err
	}
	token, err := verifier.Verify(ctx, raw)
	var expired *oidc.TokenExpiredError
	switch {
	case errors.As(err, &expired):
		return nil, errTokenExpired
	case err != nil:
		return nil, fmt.Errorf("%w: %w", errWrongCredentials, err)
	case !slices.ContainsFunc(token.Audience, func(one string) bool { return slices.Contains(p.settings.Audiences, one) }):
		return nil, fmt.Errorf("%w: the token is for %q", errWrongCredentials, token.Audience)
	}
	login := &externalLogin{claims: map[string]any{}, expires: token.Expiry}
	if err := token.Claims(&login.claims); err != nil {
		return nil, fmt.Errorf("%w: %w", errWrongCredentials, err)
	}
	fromEndpoint := map[string]any{}
	if p.settings.UserFromEndpoint || p.settings.GroupsFromEndpoint {
		if userInfo == "" {
			return nil, fmt.Errorf("%w: no setting names the user info endpoint", errAuthProviderFailed)
		}
		if err := p.get(ctx, userInfo, raw, &fromEndpoint); err != nil {
			return nil, err
		}
		if subject, _ := fromEndpoint["sub"].(string); token.Subject != "" && subject != token.Subject {
			return nil, fmt.Errorf("%w: the user info endpoint answers about another user", errWrongCredentials)
		}
	}
	claimsOf := func(endpoint bool) map[string]any {
		if endpoint {
			return fromEndpoint
		}
		return login.claims
	}
	login.id, _ = claimsOf(p.settings.UserFromEndpoint)[p.settings.UserClaim].(string)
	if login.id == "" {
		return nil, fmt.Errorf("%w: the claim %q has no name of a user", errWrongCredentials, p.settings.UserClaim)
	}
	switch groups := claimsOf(p.settings.GroupsFromEndpoint)[p.settings.GroupsClaim].(type) {
	case string:
		login.groups = []string{groups}
	case []any:
		for _, group := range groups {
			if name, ok := group.(string); ok {
				login.groups = append(login.groups, name)
			}
		}
	}
	return login, nil
}
