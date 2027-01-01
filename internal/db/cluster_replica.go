package db

import (
	"context"
	"errors"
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
	return m.cluster.view.CheckUpstream(ctx, source)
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
