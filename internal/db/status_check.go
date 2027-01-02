package db

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// MemberStatus is what a server says about its copy in a group.
type MemberStatus struct {
	State  string // APPLYING, REPLICATING, or UNAVAILABLE
	Leader uint64 // the number of the member that leads, or 0
	Term   uint64
}

// ReplicationCheck is a row of dbms.cluster.statusCheck. With an error, it has
// no more than the database and the server that was asked.
type ReplicationCheck struct {
	Database   string
	Server     ManagedServer
	Successful bool
	Status     string
	Leader     string // the ID of a server
	Term       uint64
	Requester  bool
	Error      string
}

// Row returns the columns of the procedure.
func (c ReplicationCheck) Row() []any {
	row := []any{c.Database, c.Server.ID, c.Server.Name, c.Server.Address, c.Successful, nil, nil, nil, c.Requester, nil}
	if c.Error != "" {
		row[9] = c.Error
		return row
	}
	row[5] = c.Status
	if c.Leader != "" {
		row[6], row[7] = c.Leader, int64(c.Term)
	}
	return row
}

// StatusCheck finds out whether the groups of databases can confirm writes. It
// returns a row for each primary. Without names, it checks the databases that
// have a primary on this server and others.
func (m *Manager) StatusCheck(names []string, timeout time.Duration) []ReplicationCheck {
	m.mu.RLock()
	topology, own := cloneTopology(m.topology), m.localServerIDLocked()
	m.mu.RUnlock()
	databases := maps.Clone(topology.Databases)
	if !m.InCluster() {
		databases = map[string]*ClusterDatabase{}
		alone := &ClusterDatabase{Members: []ClusterMember{{Server: own, Primary: true}}}
		for _, name := range append(m.Names(), CatalogCopy) {
			databases[name] = alone
		}
	} else if topology.System != nil {
		system := topology.System.clone()
		system.ID = CatalogCopy
		databases[CatalogCopy] = system
	}
	primaries := func(database *ClusterDatabase) (count int, here bool) {
		for _, member := range database.Members {
			if member.Primary {
				count++
				here = here || member.Server == own
			}
		}
		return count, here
	}
	if len(names) == 0 {
		for _, name := range slices.Sorted(maps.Keys(databases)) {
			if count, here := primaries(databases[name]); here && count > 1 {
				names = append(names, name)
			}
		}
	}
	checks := make([][]ReplicationCheck, len(names))
	done := make(chan struct{})
	for i, given := range names {
		go func() {
			defer func() { done <- struct{}{} }()
			name := CatalogCopy
			if !strings.EqualFold(given, CatalogCopy) {
				name = m.CanonicalName(m.FoldName(given))
			}
			fail := func(format string, args ...any) {
				checks[i] = []ReplicationCheck{{Database: given, Server: topology.server(own), Requester: true, Error: fmt.Sprintf(format, args...)}}
			}
			database := databases[name]
			if database == nil {
				fail("The database '%s' does not exist on this server.", given)
				return
			}
			count, here := primaries(database)
			if count == 1 {
				fail("The database '%s' has only one primary.", given)
				return
			}
			if !here {
				fail("The database '%s' has no primary on this server.", given)
				return
			}
			confirmed, members := m.cluster.view.Confirm(database.ID, timeout)
			for _, member := range database.Members {
				if !member.Primary {
					continue
				}
				check := ReplicationCheck{
					Database: name, Server: topology.server(member.Server), Successful: confirmed,
					Status: "UNAVAILABLE", Requester: member.Server == own,
				}
				if status, answers := members[member.Server]; answers {
					check.Status, check.Term = status.State, status.Term
					for _, other := range database.Members {
						if other.Number == status.Leader {
							check.Leader = other.Server
						}
					}
				}
				checks[i] = append(checks[i], check)
			}
		}()
	}
	for range names {
		<-done
	}
	return slices.Concat(checks...)
}
