package boltserver

import "strings"

// UserAuthProvider records one authentication-provider identity. Native
// password material remains on User for compatibility with existing auth
// catalogs; external providers carry their provider-specific identifier here.
type UserAuthProvider struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

func authProvidersForUser(user User) []UserAuthProvider {
	if len(user.AuthProviders) != 0 {
		return append([]UserAuthProvider(nil), user.AuthProviders...)
	}
	provider := strings.TrimSpace(user.AuthProvider)
	if provider == "" {
		provider = "native"
	}
	return []UserAuthProvider{{Name: provider, ID: user.AuthProviderID}}
}

func userHasAuthProvider(user User, provider string) bool {
	for _, configured := range authProvidersForUser(user) {
		if strings.EqualFold(configured.Name, provider) {
			return true
		}
	}
	return false
}

func setUserAuthProviders(user *User, providers []UserAuthProvider) {
	if user == nil {
		return
	}
	user.AuthProviders = append([]UserAuthProvider(nil), providers...)
	if len(providers) == 0 {
		user.AuthProvider, user.AuthProviderID = "", ""
		return
	}
	legacyName := providers[0].Name
	if provider, isOIDC := oidcProviderNameForUserAuth(legacyName); isOIDC {
		legacyName = provider
	}
	user.AuthProvider, user.AuthProviderID = legacyName, providers[0].ID
}

func upsertUserAuthProvider(providers []UserAuthProvider, provider UserAuthProvider) []UserAuthProvider {
	for index := range providers {
		if strings.EqualFold(providers[index].Name, provider.Name) {
			providers[index] = provider
			return providers
		}
	}
	return append(providers, provider)
}

func removeUserAuthProviders(providers []UserAuthProvider, names []string, removeAll bool) []UserAuthProvider {
	if removeAll {
		return nil
	}
	kept := make([]UserAuthProvider, 0, len(providers))
	for _, provider := range providers {
		remove := false
		for _, name := range names {
			if strings.EqualFold(provider.Name, name) {
				remove = true
				break
			}
		}
		if !remove {
			kept = append(kept, provider)
		}
	}
	return kept
}
