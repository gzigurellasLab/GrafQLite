package boltserver

import (
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// readCreateOptions checks the options of CREATE DATABASE. It returns the
// archive to create the database from, if any, and the options to store.
func readCreateOptions(name string, options map[string]any, cypher25 bool) (seed db.Seed, stored map[string]any, err error) {
	wrong := func(format string, args ...any) error {
		return argumentError("Failed to create the specified database '%s': "+format, append([]any{name}, args...)...)
	}
	stored = map[string]any{}
	given := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(options)) {
		value := options[key]
		option := strings.ToLower(key)
		if _, twice := given[option]; twice {
			return seed, nil, wrong("the option '%s' is given twice.", key)
		}
		text, isText := value.(string)
		given[option] = text
		if option == "txlogenrichment" {
			if err := db.ValidateDatabaseOption(key, value); err != nil {
				return seed, nil, wrong("%s.", err)
			}
			stored[key] = value
			continue
		}
		switch option {
		case "existingdataseedserver", "existingdataseedinstance":
			seed.Server = text
		case "seedrestoreuntil":
			return seed, nil, wrong("the option '%s' needs a chain of backups. Only a single archive is supported.", key)
		case "seedsourcedatabase":
			if !cypher25 {
				return seed, nil, wrong("the option '%s' needs Cypher 25.", key)
			}
			seed.Database = text
		case "existingdata", "seeduri", "seedconfig", "seedcredentials", "storeformat":
		default:
			return seed, nil, wrong("the option '%s' is unknown.", key)
		}
		if (option == "seedcredentials" || option == "existingdataseedinstance") && cypher25 {
			return seed, nil, wrong("the option '%s' is not part of Cypher 25.", key)
		}
		if !isText || strings.TrimSpace(text) == "" {
			return seed, nil, wrong("the option '%s' must be a text that is not empty.", key)
		}
	}
	if use, found := given["existingdata"]; found && !strings.EqualFold(use, "use") {
		return seed, nil, wrong("the option 'existingData' must be 'use', not '%s'.", use)
	}
	switch format := given["storeformat"]; strings.ToLower(format) {
	case "", "aligned", "standard", "high_limit", "block": // there is one format here
	default:
		return seed, nil, wrong("the option 'storeFormat' must be 'aligned', 'standard', 'high_limit' or 'block', not '%s'.", format)
	}
	uri, found := given["seeduri"]
	if found && seed.Server != "" {
		return seed, nil, wrong("the options 'seedURI' and 'existingDataSeedServer' exclude each other.")
	}
	if !found {
		for _, option := range []string{"existingData", "seedConfig", "seedCredentials", "seedSourceDatabase"} {
			if _, alone := given[strings.ToLower(option)]; alone && !(option == "existingData" && (cypher25 || seed.Server != "")) {
				return seed, nil, wrong("the option '%s' needs 'seedURI'.", option)
			}
		}
		return seed, stored, nil
	}
	seed.URI = uri
	parsed, err := url.Parse(uri)
	if err == nil && parsed.Scheme == "" {
		err = cypher.CheckSeedURI("file:///")
	} else if err = cypher.CheckSeedURI(uri); err == nil && strings.EqualFold(parsed.Scheme, "file") {
		if seed.URI = parsed.Path; parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") || parsed.Path == "" {
			err = errors.New("it must name a local file")
		}
	}
	if err != nil {
		return seed, nil, wrong("the option 'seedURI' is not possible: %s.", err)
	}
	if seed.Database != "" && (!strings.EqualFold(parsed.Scheme, "server") || strings.Trim(parsed.Path, "/") != "") {
		return seed, nil, wrong("the option 'seedSourceDatabase' needs a folder of a server, such as server://name/.")
	}
	for _, entry := range strings.Split(given["seedconfig"], ",") {
		if key, value, _ := strings.Cut(strings.TrimSpace(entry), "="); strings.EqualFold(key, "region") {
			seed.Options.Region = value
		}
	}
	if credentials := given["seedcredentials"]; credentials != "" && strings.EqualFold(parsed.Scheme, "s3") {
		key, secret, found := strings.Cut(credentials, ";")
		if !found || key == "" || secret == "" {
			return seed, nil, wrong("the option 'seedCredentials' must be a key and a secret with ; between them.")
		}
		seed.Options.Key, seed.Options.Secret = key, secret
	}
	return seed, stored, nil
}

func isCypher25(params cypher.Params) bool {
	version, _ := params[cypher.CypherVersionParam].(string)
	return version == "25"
}
