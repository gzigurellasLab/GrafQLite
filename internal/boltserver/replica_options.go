package boltserver

import (
	"maps"
	"net"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// readReplicaOptions checks the options of CREATE REPLICA DATABASE.
func readReplicaOptions(name string, options map[string]any) (*db.ReplicaSource, db.Seed, error) {
	wrong := func(format string, args ...any) (*db.ReplicaSource, db.Seed, error) {
		return nil, db.Seed{}, argumentError("Failed to create the specified database '%s': "+format, append([]any{name}, args...)...)
	}
	for _, option := range slices.Sorted(maps.Keys(options)) {
		if option != "replicaConfig" {
			return wrong("the option '%s' is not possible for a replica.", option)
		}
	}
	source, err := readReplicaConfig(options["replicaConfig"])
	if err != nil {
		return wrong("%v.", err)
	}
	return source, db.Seed{Upstream: true}, nil
}

// readReplicaConfig reads the option that says where a replica comes from.
func readReplicaConfig(value any) (*db.ReplicaSource, error) {
	config, isMap := value.(map[string]any)
	if !isMap {
		return nil, argumentError("OPTIONS need 'replicaConfig', a map with 'remote' and 'addresses'")
	}
	source := &db.ReplicaSource{}
	for _, key := range slices.Sorted(maps.Keys(config)) {
		switch key {
		case "remote":
			source.Remote, _ = config[key].(string)
		case "addresses":
			list, _ := config[key].([]any)
			for _, one := range list {
				address, _ := one.(string)
				if _, _, err := net.SplitHostPort(address); err != nil {
					return nil, argumentError("'addresses' of 'replicaConfig' must be a list of addresses with a port, such as 'server01.example.com:6000'")
				}
				source.Addresses = append(source.Addresses, address)
			}
		default:
			return nil, argumentError("'replicaConfig' has no key '%s'", key)
		}
	}
	if source.Remote == "" {
		return nil, argumentError("'replicaConfig' needs 'remote', the name of the database in the other cluster")
	}
	if len(source.Addresses) == 0 {
		return nil, argumentError("'replicaConfig' needs 'addresses', the cluster endpoints of the other cluster")
	}
	return source, nil
}
