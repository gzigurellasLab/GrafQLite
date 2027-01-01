package cypher

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	authenticationSetting = "dbms.security.authentication_providers"
	authorizationSetting  = "dbms.security.authorization_providers"
	localUserSetting      = "dbms.security.require_local_user"
	loginLifetimeSetting  = "dbms.security.auth_cache_ttl"
	singleSignOnSettings  = "dbms.security.oidc."

	// TokenForwardingSetting allows remote aliases with OIDC CREDENTIAL FORWARDING.
	TokenForwardingSetting = "dbms.security.allow_oidc_credential_forwarding_enabled"
)

const onlyForClients = " It is for clients such as Neo4j Browser. GrafQLite does not pass it on to them."

var aRoleMapping = validValues{"Groups and their roles such as group1=role1;group2=role2,role3.",
	func(value string) bool { _, err := ParseRoleMapping(value); return err == nil }}

var loginSettings = []setting{
	{name: authenticationSetting, value: "native", valid: someTexts, used: true,
		description: "Who checks the logins: native for the users of this server, ldap for a directory, and oidc-NAME for the identity provider of the settings " + singleSignOnSettings + "NAME. The server asks them in this order."},
	{name: authorizationSetting, value: "native", valid: someTexts, used: true,
		description: "Who gives roles to the users: native for the grants in this server, ldap for the groups of a directory, and oidc-NAME for the groups of the identity provider."},
	{name: localUserSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether only those can log in through another provider whom CREATE USER … SET AUTH names."},
	{name: loginLifetimeSetting, value: "10m", valid: aDuration("", 0), used: true,
		description: "How long the login of another provider holds. After that, the client has to log in again, which drivers do themselves. 0 stands for as long as the token."},
	{name: TokenForwardingSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether remote aliases with OIDC CREDENTIAL FORWARDING pass the token of a user on to the other server. Without it, such aliases cannot be used."},
}

// ForwardsTokens tells if remote aliases may pass on the tokens of users.
func ForwardsTokens() bool {
	return strings.EqualFold(settingNamed(TokenForwardingSetting).current(), "true")
}

// singleSignOnSettingsOf returns the settings of an identity provider.
func singleSignOnSettingsOf(provider string) []setting {
	all := []setting{
		{name: "audience", valid: someTexts, used: true, description: "For whom tokens have to be, which is the claim aud."},
		{name: "authorization.group_to_role_mapping", valid: aRoleMapping, used: true,
			description: "The roles of each group, such as group1=role1;group2=role2,role3. Without it, a group gives the role with its name."},
		{name: "claims.groups", valid: aText, used: true, description: "The claim with the groups of a user."},
		{name: "claims.username", value: "sub", valid: aText, used: true, description: "The claim with the name of a user."},
		{name: "get_groups_from_user_info", value: "false", valid: aBoolean, used: true,
			description: "Whether the groups come from the user info endpoint and not from the token."},
		{name: "get_username_from_user_info", value: "false", valid: aBoolean, used: true,
			description: "Whether the name comes from the user info endpoint and not from the token."},
		{name: "issuer", valid: aText, used: true, description: "Who issues the tokens, which is the claim iss. Without it, the discovery endpoint says so."},
		{name: "jwks_uri", valid: aText, used: true, description: "The address of the public keys for the tokens. Without it, the discovery endpoint says so."},
		{name: "user_info_uri", valid: aText, used: true, description: "The address of the user info endpoint. Without it, the discovery endpoint says so."},
		{name: "well_known_discovery_uri", valid: aText, used: true,
			description: "The address of the discovery endpoint, such as https://login.example.com/.well-known/openid-configuration."},
	}
	for name, description := range map[string]string{
		"auth_endpoint": "The address at which a user logs in.", "auth_flow": "How clients get a token.",
		"auth_params": "Parameters for the address at which a user logs in.", "client_id": "The name of a client.",
		"config": "More about how clients log in.", "display_name": "The name of the provider for users.",
		"params": "Parameters for clients.", "token_endpoint": "The address that gives clients tokens.",
		"token_params": "Parameters for the address that gives clients tokens.",
	} {
		one := setting{name: name, valid: aText, accepted: true, description: description + onlyForClients}
		if name == "auth_flow" {
			one.value, one.valid = "PKCE", oneOf("PKCE", "IMPLICIT")
		}
		all = append(all, one)
	}
	for i := range all {
		all[i].dynamic = all[i].used
		all[i].name = singleSignOnSettings + provider + "." + all[i].name
	}
	return all
}

var singleSignOnRE = regexp.MustCompile(`^(?i:` + regexp.QuoteMeta(singleSignOnSettings) + `)([A-Za-z0-9_-]+)\.`)

// SingleSignOn says how the server checks the tokens of an identity provider.
type SingleSignOn struct {
	Discovery, Issuer, Keys, UserInfo    string // "" for what the discovery endpoint says
	Audiences                            []string
	UserClaim, GroupsClaim               string
	UserFromEndpoint, GroupsFromEndpoint bool
	Mapping                              map[string][]string // the roles of the groups; nil if a group names its role
}

// SingleSignOnNamed returns the settings of an identity provider.
func SingleSignOnNamed(name string) (*SingleSignOn, error) {
	prefix := singleSignOnSettings + name + "."
	if settingNamed(prefix+"audience") == nil {
		return nil, fmt.Errorf("there are no settings %s*", prefix)
	}
	text := func(name string) string { return settingNamed(prefix + name).current() }
	isTrue := func(name string) bool { return strings.EqualFold(text(name), "true") }
	result := &SingleSignOn{
		Discovery: text("well_known_discovery_uri"), Issuer: text("issuer"), Keys: text("jwks_uri"), UserInfo: text("user_info_uri"),
		Audiences: namesIn(text("audience")), UserClaim: text("claims.username"), GroupsClaim: text("claims.groups"),
		UserFromEndpoint: isTrue("get_username_from_user_info"), GroupsFromEndpoint: isTrue("get_groups_from_user_info"),
	}
	switch {
	case len(result.Audiences) == 0:
		return nil, fmt.Errorf("%saudience is missing: without it, tokens for other applications would be accepted", prefix)
	case result.Discovery == "" && (result.Issuer == "" || result.Keys == ""):
		return nil, fmt.Errorf("%swell_known_discovery_uri is missing, or %sissuer and %sjwks_uri", prefix, prefix, prefix)
	}
	mapping, err := ParseRoleMapping(text("authorization.group_to_role_mapping"))
	result.Mapping = mapping
	return result, err
}

// LoginProviders says who checks the logins and who gives the roles.
type LoginProviders struct {
	Authentication, Authorization, Attributes []string // in lower case
	NeedsLocalUser                            bool
	Lifetime                                  time.Duration // 0 for that of a token
}

// CurrentLoginProviders returns what the settings say.
func CurrentLoginProviders() LoginProviders {
	names := func(name string) []string { return namesIn(strings.ToLower(settingNamed(name).current())) }
	return LoginProviders{
		Authentication: names(authenticationSetting), Authorization: names(authorizationSetting), Attributes: names(attributeSetting),
		NeedsLocalUser: strings.EqualFold(settingNamed(localUserSetting).current(), "true"), Lifetime: durationSetting(loginLifetimeSetting),
	}
}

var loginSettingsVersion atomic.Int64

// LoginSettingsVersion changes with each change of the settings about logins.
func LoginSettingsVersion() int64 { return loginSettingsVersion.Load() }

// ParseRoleMapping reads the roles of groups, such as
// group1=role1; "cn=two,dc=org","cn=three,dc=org" = role2,role3. It returns nil
// for an empty text.
func ParseRoleMapping(text string) (map[string][]string, error) {
	mapping := map[string][]string{}
	for _, entry := range splitOutsideQuotes(strings.ReplaceAll(text, "\\\n", " "), ';') {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		parts := splitOutsideQuotes(entry, '=')
		if len(parts) != 2 {
			return nil, fmt.Errorf("%q is not GROUP=ROLE; a group with = or ; needs quotes", strings.TrimSpace(entry))
		}
		roles := namesIn(parts[1])
		if len(roles) == 0 || slices.Contains(roles, "") {
			return nil, fmt.Errorf("%q has no role", strings.TrimSpace(entry))
		}
		for _, group := range splitOutsideQuotes(parts[0], ',') {
			if group = strings.Trim(strings.TrimSpace(group), `"'`); group == "" {
				return nil, fmt.Errorf("%q has no group", strings.TrimSpace(entry))
			}
			mapping[group] = append(mapping[group], roles...)
		}
	}
	if len(mapping) == 0 {
		return nil, nil
	}
	return mapping, nil
}

func splitOutsideQuotes(text string, separator rune) []string {
	var parts []string
	var quote rune
	start := 0
	for i, r := range text {
		switch {
		case r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			quote = r
		case quote == 0 && r == separator:
			parts = append(parts, text[start:i])
			start = i + 1
		}
	}
	return append(parts, text[start:])
}
