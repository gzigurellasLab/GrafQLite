package db

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// This file moves databases between the servers of a cluster. It changes the
// catalogs only, and the servers then follow them: a new copy has everything
// before an old one goes.

// moveColumns are the columns of the commands that move databases.
var moveColumns = []string{"database", "fromServerName", "fromServerId", "toServerName", "toServerId", "mode"}

// moveInCluster does a change that moves databases, or only tells what it would
// move.
func (m *Manager) moveInCluster(dryRun bool, change func(next *topologyCatalog) error) (*cypher.Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	if err := change(&next); err != nil {
		return nil, err
	}
	result := &cypher.Result{Columns: moveColumns, Rows: movesBetween(m.topology, next)}
	result.RawRows = result.Rows
	if dryRun {
		return result, nil
	}
	return result, m.saveTopologyLocked(next)
}

// movesBetween returns a row for each copy that is on another server.
func movesBetween(before, after topologyCatalog) [][]any {
	var rows [][]any
	for _, name := range slices.Sorted(maps.Keys(after.Databases)) {
		old, now := before.Databases[name], after.Databases[name]
		for _, primary := range []bool{true, false} {
			from, to := old.without(now, primary), now.without(old, primary)
			for i := range min(len(from), len(to)) {
				source, target := before.server(from[i]), after.server(to[i])
				rows = append(rows, []any{name, source.Name, source.ID, target.Name, target.ID, modeName(primary)})
			}
		}
	}
	return rows
}

func modeName(primary bool) string {
	if primary {
		return "primary"
	}
	return "secondary"
}

// without returns the servers with a role that they do not have in other.
func (d *ClusterDatabase) without(other *ClusterDatabase, primary bool) (servers []string) {
	for _, member := range d.Members {
		if there, here := other.On(member.Server); member.Primary == primary && !(here && there.Primary == primary) {
			servers = append(servers, member.Server)
		}
	}
	return servers
}

func (t *topologyCatalog) server(id string) ManagedServer {
	if index := findManagedServer(*t, id); index >= 0 {
		return t.Servers[index]
	}
	return ManagedServer{ID: id, Name: id}
}

// serversNamed returns the IDs of servers.
func (t *topologyCatalog) serversNamed(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, refused("At least one server must be specified")
	}
	return deallocationServerIDs(*t, names)
}

// moveAwayLocked gives the databases that are on some of the servers other
// ones. The servers that only lose these databases keep their states.
func (m *Manager) moveAwayLocked(next *topologyCatalog, databases, servers []string) error {
	var single []string
	for _, name := range databases {
		for _, member := range next.Databases[name].Members {
			if member.Primary && next.Databases[name].Primaries == 1 && slices.Contains(servers, member.Server) {
				single = append(single, name)
			}
		}
	}
	if len(single) != 0 {
		return refused("Can't move databases with only one primary: [%s]", strings.Join(single, ","))
	}
	for _, name := range databases {
		database := next.Databases[name]
		if !slices.ContainsFunc(database.Members, func(member ClusterMember) bool { return slices.Contains(servers, member.Server) }) {
			continue
		}
		if err := m.checkMoveLocked(next, name); err != nil {
			return err
		}
		plan := cloneTopology(*next)
		for i := range plan.Servers {
			if slices.Contains(servers, plan.Servers[i].ID) {
				plan.Servers[i].State = "Deallocating"
			}
		}
		roles, err := plan.allocate(name, database.Members, database.Primaries, database.Secondaries, m.cluster.mayGet(database.ID))
		if err != nil {
			return asRefusal(err)
		}
		database.setRoles(roles)
	}
	return nil
}

// asRefusal makes the error of an allocation the reason why a command about
// servers is not possible.
func asRefusal(err error) error {
	var described *CommandError
	if errors.As(err, &described) {
		return refused("%s", strings.TrimSuffix(described.Message, "."))
	}
	return err
}

// checkMoveLocked returns an error if the copies of a database must stay. A
// stopped one cannot give a new copy its data.
func (m *Manager) checkMoveLocked(t *topologyCatalog, name string) error {
	if m.offline[name] {
		return refused("Database '%s' is offline", name)
	}
	cordoned := 0
	for _, member := range t.Databases[name].Members {
		if member.Primary && t.server(member.Server).State == "Cordoned" {
			cordoned++
		}
	}
	if cordoned > t.Databases[name].Primaries/2 {
		return refused("Most servers with a primary of database '%s' are cordoned", name)
	}
	return nil
}

func (t *topologyCatalog) databaseNames() []string { return slices.Sorted(maps.Keys(t.Databases)) }

func (m *Manager) deallocateServersInCluster(names []string, dryRun bool) (*cypher.Result, error) {
	return m.moveInCluster(dryRun, func(next *topologyCatalog) error {
		servers, err := next.serversNamed(names)
		if err != nil {
			return err
		}
		for _, id := range servers {
			if state := next.server(id).State; state == "Dropped" {
				return refused("Server '%s' is dropped", next.server(id).Name)
			}
		}
		if err := m.moveAwayLocked(next, next.databaseNames(), servers); err != nil {
			return err
		}
		for i := range next.Servers {
			if slices.Contains(servers, next.Servers[i].ID) {
				next.Servers[i].State = "Deallocating"
			}
		}
		return nil
	})
}

func (m *Manager) deallocateDatabaseInCluster(names []string, database string, dryRun bool) (*cypher.Result, error) {
	return m.moveInCluster(dryRun, func(next *topologyCatalog) error {
		servers, err := next.serversNamed(names)
		if err != nil {
			return err
		}
		name := m.resolveNameLocked(database)
		if next.Databases[name] == nil {
			return fmt.Errorf("database %q does not exist", database)
		}
		return m.moveAwayLocked(next, []string{name}, servers)
	})
}

func (m *Manager) deallocateNumberInCluster(server string, number int, dryRun bool) (*cypher.Result, error) {
	return m.moveInCluster(dryRun, func(next *topologyCatalog) error {
		servers, err := next.serversNamed([]string{server})
		if err != nil {
			return err
		}
		databases := slices.DeleteFunc(next.databaseNames(), func(name string) bool {
			_, here := next.Databases[name].On(servers[0])
			return !here
		})
		return m.moveAwayLocked(next, databases[:min(number, len(databases))], servers)
	})
}

// reallocateInCluster moves copies from the servers that have the most to those
// that have the fewest: all databases, or up to a number of them, or one.
func (m *Manager) reallocateInCluster(number int, only string, dryRun bool) (*cypher.Result, error) {
	return m.moveInCluster(dryRun, func(next *topologyCatalog) error {
		names := next.databaseNames()
		if only != "" {
			name := m.resolveNameLocked(only)
			if next.Databases[name] == nil {
				return fmt.Errorf("database %q does not exist", only)
			}
			names = []string{name}
		}
		names = slices.DeleteFunc(names, func(name string) bool { return m.checkMoveLocked(next, name) != nil })
		moved := map[string]bool{}
		for {
			name := m.balanceStepLocked(next, slices.DeleteFunc(slices.Clone(names), func(name string) bool {
				return number > 0 && len(moved) == number && !moved[name]
			}))
			if name == "" {
				return nil
			}
			moved[name] = true
		}
	})
}

// balanceStepLocked moves the copy that makes the biggest difference, and
// returns its database.
func (m *Manager) balanceStepLocked(next *topologyCatalog, names []string) string {
	load := next.load()
	best, bestName, bestMember, bestServer := 1, "", 0, ""
	for _, name := range names {
		database := next.Databases[name]
		for i, member := range database.Members {
			if member.Primary && database.Primaries == 1 {
				continue // it must stay
			}
			for _, server := range next.Servers {
				if _, here := database.On(server.ID); here || server.State != "Enabled" || !m.cluster.mayGet(database.ID)(server.ID) || !mayHost(server, name, member.Primary) {
					continue
				}
				if difference := load[member.Server] - load[server.ID]; difference > best {
					best, bestName, bestMember, bestServer = difference, name, i, server.ID
				}
			}
		}
	}
	if bestName == "" {
		return ""
	}
	database := next.Databases[bestName]
	var roles []copyRole
	for i, member := range database.Members {
		if i == bestMember {
			member.Server = bestServer
		}
		roles = append(roles, copyRole{member.Server, member.Primary})
	}
	database.setRoles(roles)
	return bestName
}

// load returns how many copies the servers have.
func (t *topologyCatalog) load() map[string]int {
	load := map[string]int{}
	for _, database := range t.Databases {
		for _, member := range database.Members {
			load[member.Server]++
		}
	}
	return load
}

// mayHost tells whether the options of a server allow a copy.
func mayHost(server ManagedServer, name string, primary bool) bool {
	return (cmp.Or(server.ModeConstraint, "NONE") == "NONE" || strings.EqualFold(server.ModeConstraint, modeName(primary))) &&
		replicaDatabaseAllowed(server, name)
}

// alterServerInCluster gives a server new options. The databases that it must
// not have anymore move.
func (m *Manager) alterServerInCluster(next *topologyCatalog, changed ManagedServer) error {
	var databases []string
	for _, name := range next.databaseNames() {
		if member, here := next.Databases[name].On(changed.ID); here && !mayHost(changed, name, member.Primary) {
			databases = append(databases, name)
		}
	}
	return m.moveAwayLocked(next, databases, []string{changed.ID})
}

// serverStateLocked returns the state of a server. One that is deallocating is
// deallocated as soon as it has no databases.
func (m *Manager) serverStateLocked(server ManagedServer) string {
	if server.State != "Deallocating" {
		return server.State
	}
	for _, database := range m.topology.Databases {
		_, member := database.On(server.ID)
		if member || m.cluster.hasFiles(server.ID, database.ID) {
			return server.State
		}
	}
	return "Deallocated"
}

// dropServerInCluster removes a server from the groups. It stays visible until
// it stops.
func (m *Manager) dropServerInCluster(selector string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	server := &next.Servers[index]
	switch m.serverStateLocked(*server) {
	case "Dropped":
		return nil
	case "Free", "Deallocated":
	default:
		return refused("Server '%s' must be deallocated before it can be dropped", selector)
	}
	next.System.Members = slices.DeleteFunc(next.System.Members, func(member ClusterMember) bool { return member.Server == server.ID })
	if len(next.System.Members) == 0 {
		return refused("Server '%s' is the only one", selector)
	}
	server.State = "Dropped"
	return m.saveTopologyLocked(next)
}

// ForgetServer removes a dropped server that has stopped.
func (m *Manager) ForgetServer(id string) error {
	return m.changeTopology(func(t *topologyCatalog) error {
		t.Servers = slices.DeleteFunc(t.Servers, func(server ManagedServer) bool { return server.ID == id && server.State == "Dropped" })
		return nil
	})
}
