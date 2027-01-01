package cypher

import (
	"fmt"
	"strings"
)

const (
	defaultLanguageSetting = "db.query.default_language"
	cypher25Prefix         = "CYPHER 25 "
)

// SetDefaultLanguage sets the version of Cypher, 5 or 25, of queries that name
// none; "" stands for no default. A server with several databases gives it to
// new ones. Call it before the first query runs.
func SetDefaultLanguage(version string) error {
	value, known := map[string]string{"": "", "5": "CYPHER_5", "25": "CYPHER_25"}[version]
	if !known {
		return fmt.Errorf("the default language must be 5 or 25, got %q", version)
	}
	settingNamed(defaultLanguageSetting).startup = value
	return nil
}

// DefaultLanguage returns the version that SetDefaultLanguage set, or "".
func DefaultLanguage() string {
	return strings.TrimPrefix(strings.ToUpper(settingNamed(defaultLanguageSetting).startup), "CYPHER_")
}

// InLanguage returns a query that names no version with a prefix for the given
// one. Cypher 5 needs none. ErrorPlace finds the places of errors in the text
// without the prefix.
func InLanguage(query, version string) string {
	if prefix, _, err := SplitPrefix(query); version != "25" || err != nil || prefix.Version != "" {
		return query
	}
	return cypher25Prefix + query
}
