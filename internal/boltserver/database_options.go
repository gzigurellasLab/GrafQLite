package boltserver

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// readCreateOptions checks the options of CREATE DATABASE. It returns the
// archive to create the database from, if any, and the options to store.
func readCreateOptions(name string, options map[string]any, cypher25 bool) (seed db.Seed, stored map[string]any, err error) {
	wrong := func(format string, args ...any) error {
		return argumentError("Failed to create the specified database '%s': "+format, append([]any{name}, args...)...)
	}
	stored = map[string]any{}
	var until storage.Until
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
			if until, err = readUntil(value); err != nil {
				return seed, nil, wrong("%s.", err)
			}
			continue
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
		for _, option := range []string{"existingData", "seedConfig", "seedCredentials", "seedRestoreUntil", "seedSourceDatabase"} {
			if _, alone := given[strings.ToLower(option)]; alone && !(option == "existingData" && (cypher25 || seed.Server != "")) {
				return seed, nil, wrong("the option '%s' needs 'seedURI'.", option)
			}
		}
		return seed, stored, nil
	}
	read, err := db.ReadSeed(uri, seed.Database, given["seedconfig"], given["seedcredentials"])
	if err != nil {
		return seed, nil, wrong("%s.", err)
	}
	read.Until = until
	return read, stored, nil
}

// readUntil reads the end of the transactions that a new database takes from a
// chain of archives.
func readUntil(value any) (storage.Until, error) {
	switch value := value.(type) {
	case int64:
		if value > 0 {
			return storage.Until{Transaction: uint64(value)}, nil
		}
	case cypher.DateTimeValue:
		return storage.Until{Time: value.Time()}, nil
	}
	return storage.Until{}, errors.New("the option 'seedRestoreUntil' must be a datetime, or the position of a transaction, which is above 0")
}

func isCypher25(params cypher.Params) bool {
	version, _ := params[cypher.CypherVersionParam].(string)
	return version == "25"
}
