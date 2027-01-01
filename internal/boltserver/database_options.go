package boltserver

import (
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// readCreateOptions checks the options of CREATE DATABASE. It returns the
// archive to create the database from, if any, and the options to store.
func readCreateOptions(name string, options map[string]any, cypher25 bool) (seed string, stored map[string]any, err error) {
	wrong := func(format string, args ...any) error {
		return argumentError("Failed to create the specified database '%s': "+format, append([]any{name}, args...)...)
	}
	stored = map[string]any{}
	given := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(options)) {
		value := options[key]
		option := strings.ToLower(key)
		if _, twice := given[option]; twice {
			return "", nil, wrong("the option '%s' is given twice.", key)
		}
		text, isText := value.(string)
		given[option] = text
		if option == "txlogenrichment" {
			if err := db.ValidateDatabaseOption(key, value); err != nil {
				return "", nil, wrong("%s.", err)
			}
			stored[key] = value
			continue
		}
		switch option {
		case "existingdataseedserver", "existingdataseedinstance":
			return "", nil, wrong("the option '%s' needs a cluster.", key)
		case "seedrestoreuntil", "seedsourcedatabase":
			return "", nil, wrong("the option '%s' needs a chain or a folder of backups. Only a single archive is supported.", key)
		case "existingdata", "seeduri", "seedconfig", "seedcredentials", "storeformat":
		default:
			return "", nil, wrong("the option '%s' is unknown.", key)
		}
		if option == "seedcredentials" && cypher25 {
			return "", nil, wrong("the option '%s' is not part of Cypher 25.", key)
		}
		if !isText || strings.TrimSpace(text) == "" {
			return "", nil, wrong("the option '%s' must be a text that is not empty.", key)
		}
	}
	if use, found := given["existingdata"]; found && !strings.EqualFold(use, "use") {
		return "", nil, wrong("the option 'existingData' must be 'use', not '%s'.", use)
	}
	switch format := given["storeformat"]; strings.ToLower(format) {
	case "", "aligned", "standard", "high_limit", "block": // there is one format here
	default:
		return "", nil, wrong("the option 'storeFormat' must be 'aligned', 'standard', 'high_limit' or 'block', not '%s'.", format)
	}
	uri, found := given["seeduri"]
	if !found {
		for _, option := range []string{"existingData", "seedConfig", "seedCredentials"} {
			if _, alone := given[strings.ToLower(option)]; alone && !(option == "existingData" && cypher25) {
				return "", nil, wrong("the option '%s' needs 'seedURI'.", option)
			}
		}
		return "", stored, nil
	}
	parsed, err := url.Parse(uri)
	switch {
	case err != nil:
		return "", nil, wrong("the option 'seedURI' is not a URI.")
	case parsed.Scheme == "":
		return uri, stored, nil
	case !strings.EqualFold(parsed.Scheme, "file") || parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") || parsed.Path == "":
		return "", nil, wrong("the option 'seedURI' must name a local file.")
	}
	return parsed.Path, stored, nil
}

func isCypher25(params cypher.Params) bool {
	version, _ := params[cypher.CypherVersionParam].(string)
	return version == "25"
}
