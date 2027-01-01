package db

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// recreateInCluster replaces a database by a new one with the same name. The
// servers keep the old copies until the new one has its content.
func (m *Manager) recreateInCluster(name string, r Recreation) error {
	failed := func(format string, args ...any) error {
		return fmt.Errorf("Could not recreate database '%s'. "+format, append([]any{name}, args...)...)
	}
	m.mu.RLock()
	old := m.topology.Databases[name].clone()
	_, quarantined := m.quarantined[name]
	m.mu.RUnlock()
	if quarantined {
		return inQuarantine(name)
	}
	content := old.ID
	if !old.Formed && old.Replaces != "" { // the last attempt has failed
		content = old.Replaces
	}
	var ends map[string]CopyEnd
	if r.FromServers {
		ends = m.cluster.view.Ends(content) // without a lock, as they can need one to answer
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	if now := next.Databases[name]; now == nil || now.ID != old.ID {
		return failed("Another command has changed it.")
	}
	created := &ClusterDatabase{ID: newCopyID(), Primaries: old.Primaries, Secondaries: old.Secondaries, Replaces: content, Replica: r.Replica}
	if r.Primaries != 0 {
		created.Primaries, created.Secondaries = r.Primaries, r.Secondaries
	}
	var seeders []string
	if r.FromServers {
		var err error
		if seeders, err = m.seedersLocked(name, old, r.Servers, ends); err != nil {
			return err
		}
	}
	if total := created.Primaries + created.Secondaries; len(seeders) > total {
		return tooManySeeders(len(seeders), total)
	}
	delete(next.Databases, name)
	var current []ClusterMember
	switch {
	case len(seeders) != 0:
		if !mayHost(next.server(seeders[0]), name, true) {
			return failed("Server '%s' has the newest copy, and its options do not allow a primary.", next.server(seeders[0]).Name)
		}
		created.Seed = &Seed{Server: seeders[0], Replaced: true}
		primaries := 0
		for _, server := range seeders {
			primary := primaries < created.Primaries && mayHost(next.server(server), name, true)
			if primary {
				primaries++
			}
			current = append(current, ClusterMember{Server: server, Primary: primary})
		}
	case r.Seed.URI != "", r.Replica != nil:
		created.Seed = &r.Seed
	case !r.Clear:
		return failed("No server has a copy of it that can be used.")
	}
	roles, err := next.allocate(name, current, created.Primaries, created.Secondaries, m.cluster.isLive)
	if err != nil {
		return err
	}
	if len(seeders) != 0 { // the first one founds the group
		index := slices.IndexFunc(roles, func(role copyRole) bool { return role.server == seeders[0] })
		if index < 0 {
			return failed("Server '%s' cannot have a primary.", next.server(seeders[0]).Name)
		}
		roles[0], roles[index] = roles[index], roles[0]
	}
	created.setRoles(roles)
	next.Databases[name] = created
	return m.changeClusterLocked(func() error {
		delete(m.offline, name)
		return errors.Join(m.persistOfflineLocked(), m.saveTopologyLocked(next))
	})
}

// seedersLocked returns the servers whose copies of a database can be used. The
// first one has the newest.
func (m *Manager) seedersLocked(name string, database *ClusterDatabase, wanted []string, ends map[string]CopyEnd) ([]string, error) {
	failed := func(format string, args ...any) error {
		return fmt.Errorf("Could not recreate database '%s'. "+format, append([]any{name}, args...)...)
	}
	var servers []string
	for _, selector := range wanted {
		index := findManagedServer(m.topology, selector)
		if index < 0 {
			return nil, failed("Server '%s' does not exist.", selector)
		}
		server := m.topology.Servers[index]
		if _, answers := ends[server.ID]; !answers || server.State != "Enabled" {
			return nil, failed("Server '%s' is not available, or has no copy of it.", selector)
		}
		if !slices.Contains(servers, server.ID) {
			servers = append(servers, server.ID)
		}
	}
	if len(wanted) == 0 {
		for _, member := range database.Members {
			server := m.topology.server(member.Server)
			if server.State != "Cordoned" && !m.cluster.isLive(server.ID) {
				return nil, failed("Server '%s' is not available. To go on without its copy, cordon it.", server.Name)
			}
		}
		for _, id := range slices.Sorted(maps.Keys(ends)) {
			if m.topology.server(id).State == "Enabled" {
				servers = append(servers, id)
			}
		}
	}
	for _, id := range servers {
		if !ends[id].Known {
			return nil, failed("Server '%s' has not read its copy yet. Try it again.", m.topology.server(id).Name)
		}
	}
	// Of the latest term, the leader has everything that it has confirmed since
	// the servers were asked.
	slices.SortStableFunc(servers, func(a, b string) int {
		x, y := ends[a], ends[b]
		leads := 0
		if x.Leads != y.Leads {
			leads = 1
			if x.Leads {
				leads = -1
			}
		}
		return cmp.Or(cmp.Compare(y.Term, x.Term), leads, cmp.Compare(y.Index, x.Index))
	})
	return servers, nil
}
