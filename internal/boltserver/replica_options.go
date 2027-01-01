package boltserver

import (
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// readReplicaOptions checks the options of CREATE REPLICA DATABASE.
func readReplicaOptions(name string, options map[string]any) (*db.ReplicaSource, db.Seed, error) {
	wrong := func(format string, args ...any) (*db.ReplicaSource, db.Seed, error) {
		return nil, db.Seed{}, argumentError("Failed to create the specified database '%s': "+format, append([]any{name}, args...)...)
	}
	seed := db.Seed{Upstream: true}
	for _, option := range slices.Sorted(maps.Keys(options)) {
		switch strings.ToLower(option) {
		case "replicaconfig":
			options["replicaConfig"] = options[option]
		case "seeduri":
			uri, _ := options[option].(string)
			var err error
			if seed, err = db.ReadSeed(uri, "", "", ""); err != nil {
				return wrong("%v.", err)
			}
		default:
			return wrong("the option '%s' is not possible for a replica.", option)
		}
	}
	source, err := db.ReadReplicaSource(options["replicaConfig"])
	if err != nil {
		return wrong("%v.", err)
	}
	return source, seed, nil
}
