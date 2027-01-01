package db

import (
	"fmt"
	"slices"
)

// Only the leader of the catalogs can use the functions of this file that
// change something.

func (m *Manager) changeTopology(change func(*topologyCatalog) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	if err := change(&next); err != nil {
		return err
	}
	return m.saveTopologyLocked(next)
}

// ClusterCatalogs returns which servers have the catalogs, or nil if that is
// not known yet.
func (m *Manager) ClusterCatalogs() *ClusterDatabase {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.topology.System == nil {
		return nil
	}
	return m.topology.System.clone()
}

// ClusterServers returns the servers of the cluster.
func (m *Manager) ClusterServers() []ManagedServer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneTopology(m.topology).Servers
}

// ClusterBeginning describes a new cluster.
type ClusterBeginning struct {
	ID                     string
	First                  ManagedServer
	Servers                int // that it needs to begin
	Primaries, Secondaries int // of a database whose creation does not say it
	EnableServers          bool
	// Origin is the cluster that the catalogs of the server are from, if they
	// are not empty.
	Origin string
}

// FoundCluster puts the first server into the catalogs of a new cluster.
func (m *Manager) FoundCluster(c ClusterBeginning) error {
	return m.changeTopology(func(t *topologyCatalog) error {
		if t.System != nil {
			return fmt.Errorf("the cluster %s exists already", t.System.ID)
		}
		t.System = &ClusterDatabase{
			ID: c.ID, Members: []ClusterMember{{Number: 1, Server: c.First.ID, Primary: true}}, LastMember: 1, Formed: true,
		}
		if c.Origin != "" {
			t.Origins = append(t.Origins, c.Origin)
			if index := findManagedServer(*t, c.First.ID); index >= 0 && t.Servers[index].State != "Dropped" {
				t.Servers[index].setAddresses(c.First)
				return nil
			}
			return fmt.Errorf("the server %s does not belong to its own catalogs", c.First.ID)
		}
		c.First.State = "Enabled"
		c.First.Local = true
		t.Servers = []ManagedServer{c.First}
		t.InitialServers, t.AutoEnableFreeServers = c.Servers, c.EnableServers
		t.DefaultPrimariesCount, t.DefaultSecondariesCount = max(c.Primaries, 1), c.Secondaries
		return nil
	})
}

// JoinCluster gives a server a number among those with the catalogs. A server
// that joins again has lost what it had, and gets a new number.
//
// The origin is the cluster that the server was in before, if it still has the
// catalogs of that.
func (m *Manager) JoinCluster(server ManagedServer, primary bool, origin string) (ClusterMember, error) {
	var member ClusterMember
	err := m.changeTopology(func(t *topologyCatalog) error {
		if t.System == nil {
			return fmt.Errorf("the cluster is not founded yet")
		}
		if origin != "" && !slices.Contains(t.Origins, origin) {
			return fmt.Errorf("the server %s has other databases. Use gql unbind-server for it", server.ID)
		}
		if index := findManagedServer(*t, server.ID); index < 0 {
			server.State = "Free"
			if t.AutoEnableFreeServers || len(t.Servers) < t.InitialServers {
				server.State = "Enabled"
			}
			t.Servers = append(t.Servers, server)
		} else if t.Servers[index].State == "Dropped" {
			return fmt.Errorf("the server %s was dropped from the cluster", server.ID)
		} else {
			t.Servers[index].setAddresses(server)
		}
		t.System.Members = slices.DeleteFunc(t.System.Members, func(m ClusterMember) bool { return m.Server == server.ID })
		member = t.System.add(server.ID, primary)
		return nil
	})
	return member, err
}

// NewClusterServer describes a server before it joins a cluster, with the
// options of ENABLE SERVER.
func NewClusterServer(id string, options map[string]any) (ManagedServer, error) {
	server := ManagedServer{ID: id, Name: id, State: "Free", Health: "Available"}
	return server, applyServerOptions(&server, options)
}

// MoveServer notes the new addresses and the version of a server.
func (m *Manager) MoveServer(server ManagedServer) error {
	return m.changeTopology(func(t *topologyCatalog) error {
		if index := findManagedServer(*t, server.ID); index >= 0 {
			t.Servers[index].setAddresses(server)
		}
		return nil
	})
}

func (s *ManagedServer) setAddresses(from ManagedServer) {
	s.Address, s.ClusterAddress, s.RaftAddress = from.Address, from.ClusterAddress, from.RaftAddress
	s.RoutingAddress, s.Version = from.RoutingAddress, from.Version
	s.HTTPAddress, s.HTTPSAddress = from.HTTPAddress, from.HTTPSAddress
}

func (d *ClusterDatabase) add(server string, primary bool) ClusterMember {
	d.LastMember++
	member := ClusterMember{Number: d.LastMember, Server: server, Primary: primary}
	d.Members = append(d.Members, member)
	return member
}
