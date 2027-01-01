package db

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// ReplicaSource is the database of another cluster that a replica follows.
type ReplicaSource struct {
	Remote    string   `json:"remote"`              // its name
	Addresses []string `json:"addresses,omitempty"` // the cluster ports of servers there
}

// options returns the source as the option of the command.
func (s *ReplicaSource) options() map[string]any {
	addresses := make([]any, len(s.Addresses))
	for i, address := range s.Addresses {
		addresses[i] = address
	}
	return map[string]any{"remote": s.Remote, "addresses": addresses}
}

// readOnly tells whether nobody can write to a database.
func (t *topologyCatalog) readOnly(name string) bool {
	database := t.Databases[name]
	return t.AccessModes[name] || database != nil && database.Replica != nil
}

// CheckReplicaSource returns an error if the other cluster does not answer, or
// does not have the database.
func (m *Manager) CheckReplicaSource(ctx context.Context, source ReplicaSource) error {
	_, err := m.cluster.view.CheckUpstream(ctx, source)
	return err
}

// restoreForReplica makes a file of an archive that comes from the other
// cluster. The changes after it can then follow.
func (m *Manager) restoreForReplica(ctx context.Context, archive, path string, source ReplicaSource) error {
	id, err := m.cluster.view.CheckUpstream(ctx, source)
	if err != nil {
		return err
	}
	unchanged := path + ".archive.gqlite"
	if err := storage.RemoveFile(unchanged); err != nil { // from before a crash
		return err
	}
	defer func() { _ = storage.RemoveFile(unchanged) }()
	if err := storage.RestoreNativeArchive(archive, unchanged); err != nil {
		return err
	}
	content, err := OpenSingleFile(unchanged)
	if err != nil {
		return err
	}
	group, version := content.ds.(*storage.SingleFileStore).Origin()
	if err := content.Close(); err != nil {
		return err
	}
	if group != id {
		return fmt.Errorf("the archive does not come from the database '%s' that the other cluster has now", source.Remote)
	}
	return restoreUpstream(unchanged, path, group, version)
}

// restoreUpstream makes a file for a replica of the file of a copy in another
// cluster.
func restoreUpstream(source, path, group string, version uint64) error {
	if err := RestoreSingleFile(source, path); err != nil {
		return err
	}
	restored, err := OpenSingleFile(path)
	if err != nil {
		return err
	}
	return errors.Join(restored.ds.(*storage.SingleFileStore).SetUpstream(group, version), restored.Close())
}

// ReadReplicasAgain makes the replicas with these IDs again from the whole
// database of the other cluster. Changes cannot bring them forward anymore.
func (m *Manager) ReadReplicasAgain(ids []string) error {
	return m.changeTopology(func(t *topologyCatalog) error {
		var failures []error
		for _, id := range ids {
			for name, old := range t.Databases {
				if old.ID == id && old.Replica != nil && old.Formed {
					failures = append(failures, t.readReplicaAgain(name, old))
				}
			}
		}
		return errors.Join(failures...)
	})
}

// readReplicaAgain puts a new database on the same servers in place of a
// replica.
func (t *topologyCatalog) readReplicaAgain(name string, old *ClusterDatabase) error {
	next := &ClusterDatabase{
		ID: newCopyID(), Primaries: old.Primaries, Secondaries: old.Secondaries, Replaces: old.ID,
		Replica: old.Replica, Seed: &Seed{Upstream: true},
	}
	for _, member := range old.Members {
		if member.Primary { // the first founds the group
			next.add(member.Server, true)
		}
	}
	for _, member := range old.Members {
		if !member.Primary {
			next.add(member.Server, false)
		}
	}
	t.Databases[name] = next
	return nil
}

// promoteInCluster ends the connection of a replica with the other cluster. It
// takes writes from then on. The group of its copies has all changes that a
// client has seen, so it goes on without waiting for servers that are away.
func (m *Manager) promoteInCluster(name string, options map[string]any) error {
	failed := func(format string, args ...any) error {
		return fmt.Errorf("Could not promote database '%s'. "+format, append([]any{name}, args...)...)
	}
	for option := range options {
		if option != "primaries" && option != "secondaries" {
			return failed("The option '%s' is unknown.", option)
		}
	}
	return m.changeAccess(func(t *topologyCatalog) error {
		name := m.resolveNameLocked(name)
		database := t.Databases[name]
		switch {
		case database == nil:
			return failed("No database exists with that name or alias.")
		case database.Replica == nil:
			return failed("It is not a replica of a database in another cluster.")
		case !database.Formed:
			return failed("It does not have the data of the other cluster yet.")
		}
		primaries, err := topologyCountOption(options, "primaries", database.Primaries)
		if err != nil {
			return err
		}
		secondaries, err := topologyCountOption(options, "secondaries", database.Secondaries)
		if err != nil {
			return err
		}
		if err := checkCopies("alter", primaries, secondaries); err != nil {
			return err
		}
		database.Replica = nil
		if primaries == database.Primaries && secondaries == database.Secondaries {
			return nil
		}
		return m.cluster.setCopies(t, name, primaries, secondaries)
	})
}

// ReadReplicaSource reads the option that says where a replica comes from.
func ReadReplicaSource(value any) (*ReplicaSource, error) {
	config, isMap := value.(map[string]any)
	if !isMap {
		return nil, errors.New("OPTIONS need 'replicaConfig', a map with 'remote' and 'addresses'")
	}
	source := &ReplicaSource{}
	for _, key := range slices.Sorted(maps.Keys(config)) {
		switch key {
		case "remote":
			source.Remote, _ = config[key].(string)
		case "addresses":
			list, _ := config[key].([]any)
			for _, one := range list {
				address, _ := one.(string)
				if _, _, err := net.SplitHostPort(address); err != nil {
					return nil, fmt.Errorf("'addresses' of 'replicaConfig' must be a list of addresses with a port, such as 'server01.example.com:6000'")
				}
				source.Addresses = append(source.Addresses, address)
			}
		default:
			return nil, fmt.Errorf("'replicaConfig' has no key '%s'", key)
		}
	}
	if source.Remote == "" {
		return nil, fmt.Errorf("'replicaConfig' needs 'remote', the name of the database in the other cluster")
	}
	if len(source.Addresses) == 0 {
		return nil, fmt.Errorf("'replicaConfig' needs 'addresses', the cluster endpoints of the other cluster")
	}
	return source, nil
}

// replicaToRecreate returns where the content of a replica comes from after
// dbms.recreateDatabase, or nil for a database that is none.
func (m *Manager) replicaToRecreate(name string, options map[string]any) (*ReplicaSource, error) {
	m.mu.RLock()
	database := m.topology.Databases[name]
	m.mu.RUnlock()
	config, given := options["replicaConfig"]
	switch {
	case database == nil || database.Replica == nil:
		if given {
			return nil, errors.New("The option 'replicaConfig' is not possible, as it is not a replica of a database in another cluster.")
		}
		return nil, nil
	case !given && len(options) == 0:
		return nil, errors.New("The options of a replica need 'replicaConfig'.")
	}
	for _, option := range slices.Sorted(maps.Keys(options)) {
		if option != "replicaConfig" && option != "seedURI" {
			return nil, fmt.Errorf("The option '%s' is not possible for a replica.", option)
		}
	}
	return ReadReplicaSource(config)
}
