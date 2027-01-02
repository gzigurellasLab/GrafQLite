package db

import (
	"cmp"
	"context"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// ClusterView tells what the servers of a cluster say about themselves.
type ClusterView interface {
	// Live tells whether a server answers.
	Live(server string) bool
	// Copy returns the state of a copy that a server has. The catalogs have the
	// ID CatalogCopy.
	Copy(server, id string) (CopyState, bool)
	// HasFiles tells whether a server has the files of a copy, also of one that
	// is not open.
	HasFiles(server, id string) bool
	// Ends asks the servers that have files of a copy, also of one that is not
	// open, how far they are.
	Ends(id string) map[string]CopyEnd
	// Confirm lets the group of a copy confirm something that changes nothing,
	// and tells whether this server has seen it in time. It returns what the
	// servers that answer say, by their IDs.
	Confirm(id string, timeout time.Duration) (confirmed bool, members map[string]MemberStatus)
	// Member describes a copy on this server for the one who watches the cluster.
	Member(id string) (RaftMember, bool)
	// PauseCopy stops and continues the changes of a secondary on this server.
	PauseCopy(id string, pause bool) error
	// CheckConnection tries a port of another server, and Connections returns
	// what is connected now.
	CheckConnection(server ManagedServer, port ClusterPort) error
	Connections() []ClusterConnection
	// FetchUpstream writes a file with a database of another cluster, and
	// CheckUpstream returns an error if that is not possible, and otherwise the
	// ID of the copies.
	FetchUpstream(ctx context.Context, from ReplicaSource, path string) error
	CheckUpstream(ctx context.Context, from ReplicaSource) (id string, err error)
	// Seeds returns the archives in a folder of the seeds directory of a
	// server, and ReadSeed reads one.
	Seeds(ctx context.Context, server, folder string) ([]cypher.SeedFile, error)
	ReadSeed(ctx context.Context, server, file string) (io.ReadCloser, error)
}

// CatalogCopy is the ID of the copies of the catalogs.
const CatalogCopy = "system"

// CopyEnd is the last change that a copy has. One with a higher term, or with
// a higher index in the same term, has all confirmed changes of another.
type CopyEnd struct {
	Known       bool // the server has read it
	Leads       bool
	Term, Index uint64
}

// CopyState is what a server says about a copy.
type CopyState struct {
	Online  bool   `json:"online,omitempty"` // queries can use it
	Leads   bool   `json:"leads,omitempty"`
	Votes   bool   `json:"votes,omitempty"`   // it is a primary for the others too
	Version uint64 `json:"version,omitempty"` // see DB.Version
	// Upstream is the version that a replica has of the database in the other
	// cluster.
	Upstream uint64       `json:"upstream,omitempty"`
	Info     DatabaseInfo `json:"info"`
	Started  time.Time    `json:"started,omitzero"`
	Failure  string       `json:"failure,omitempty"`
	Capture  string       `json:"capture,omitempty"` // see DB.ChangeCaptureMode
}

// RaftMember is a copy on this server as a member of its group. Servers are
// named by their IDs.
type RaftMember struct {
	Applied           uint64
	Voters            []string // that answer
	Leader            string   // "" if there is none
	Primary, Votes    bool
	Healthy           bool
	SinceLeader       time.Duration // the last message
	HeardLeader       bool          // SinceLeader is known
	CommandsPerSecond float64

	// The last entry of the log, the last confirmed one, and the term.
	Appended, Committed, Term uint64
	// Commands that this server gave to the group since its start, what became
	// of them, and elections that it started.
	Proposed, Confirmed, Failed, Unknown, Elections, Attempts uint64
}

// HostedDatabase is a database with a copy on this server.
type HostedDatabase struct {
	Name, ID string
	Member   RaftMember
}

// ServersInReach counts the servers of the cluster that answer, and the others.
func (m *Manager) ServersInReach() (reachable, unreachable int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cluster == nil {
		return 0, 0
	}
	for _, server := range m.topology.Servers {
		if m.cluster.isLive(server.ID) {
			reachable++
		} else {
			unreachable++
		}
	}
	return reachable, unreachable
}

// HostedDatabases returns the databases of a cluster that this server has, in
// the order of their names.
func (m *Manager) HostedDatabases() []HostedDatabase {
	if m.cluster == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	ids := map[string]string{"system": CatalogCopy}
	for name, database := range m.topology.Databases {
		if !m.offline[name] {
			ids[name] = database.ID
		}
	}
	var hosted []HostedDatabase
	for _, name := range slices.Sorted(maps.Keys(ids)) {
		if member, here := m.cluster.raftMember(ids[name]); here {
			if name == "system" && m.topology.System != nil {
				ids[name] = m.topology.System.ID
			}
			hosted = append(hosted, HostedDatabase{Name: name, ID: ids[name], Member: member})
		}
	}
	return hosted
}

// CopyState describes an open copy.
func (d *DB) CopyState() CopyState {
	version, _ := d.Version()
	var upstream uint64
	if file, ok := d.ds.(*storage.SingleFileStore); ok {
		_, upstream = file.Upstream()
	}
	return CopyState{Version: version, Upstream: upstream, Info: d.Info(), Started: d.started, Capture: d.ChangeCaptureMode()}
}

// clusterStatusesLocked describes the copies of a database, each on its server.
func (m *Manager) clusterStatusesLocked(status DatabaseStatus, database *ClusterDatabase, id string) []DatabaseStatus {
	status.ReadOnly = m.topology.readOnly(status.Name)
	if source := database.Replica; source != nil {
		status.Type = "replica"
		status.Options = maps.Clone(status.Options)
		if status.Options == nil {
			status.Options = map[string]any{}
		}
		status.Options["replicaConfig"] = source.options()
	}
	status.RequestedPrimaries, status.RequestedSecondaries = database.Primaries, database.Secondaries
	status.Primaries, status.Secondaries = 0, 0
	stopped := m.offline[status.Name] && id != CatalogCopy
	latest := uint64(0)
	var statuses []DatabaseStatus
	for _, member := range database.Members {
		one := status
		one.ServerID = member.Server
		state, known := m.cluster.copyOn(member.Server, id)
		if database.Replica != nil {
			state.Version = state.Upstream
		}
		if known {
			latest = max(latest, state.Version)
		}
		switch {
		case !m.cluster.isLive(member.Server):
			one.Role, one.Writer = "unknown", false
			one.CurrentStatus, one.StatusMessage = "unknown", "Server is unavailable"
		case stopped && !known:
			one.stop()
			one.Role, one.RequestedStatus = "unknown", "offline"
		case stopped:
			one.stop()
			one.Role, one.CurrentStatus = "unknown", "stopping"
		default:
			one.Role, one.Writer = "secondary", state.Leads && !status.ReadOnly
			if member.Primary {
				one.Role = "primary"
				if state.Votes {
					status.Primaries++
				}
			} else {
				status.Secondaries++
			}
			one.ID, one.Started, one.StatusMessage, one.Transaction = state.Info.ID, state.Started, state.Failure, state.Version
			one.Created, _ = time.Parse(time.RFC3339Nano, state.Info.CreationDate)
			switch {
			case state.Failure != "" && state.Started.IsZero():
				one.Role, one.CurrentStatus = "unknown", "offline"
			case state.Failure != "":
				one.CurrentStatus = "dirty"
			case !known:
				one.CurrentStatus = "starting"
			case !state.Online, member.Primary && !state.Votes:
				one.CurrentStatus = "store copying"
			}
		}
		if index := findManagedServer(m.topology, member.Server); index >= 0 && m.cluster.isLive(member.Server) {
			one.Address = m.topology.Servers[index].Address
		}
		statuses = append(statuses, one)
	}
	for i := range statuses {
		statuses[i].Primaries, statuses[i].Secondaries = status.Primaries, status.Secondaries
		if statuses[i].CurrentStatus == "online" {
			statuses[i].Lag = int64(statuses[i].Transaction) - int64(latest)
		}
	}
	return statuses
}

// SystemStatuses describes the system database, with a row for each server in
// a cluster.
func (m *Manager) SystemStatuses(databases []DatabaseStatus) []DatabaseStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	status := SystemDatabaseStatus(m.localServerIDLocked(), databases)
	if m.cluster == nil || m.topology.System == nil {
		return []DatabaseStatus{status}
	}
	system := m.topology.System.clone()
	system.Primaries, system.Secondaries = 0, 0
	for _, member := range system.Members {
		if member.Primary {
			system.Primaries++
		} else {
			system.Secondaries++
		}
	}
	statuses := m.clusterStatusesLocked(status, system, CatalogCopy)
	for i := range statuses {
		statuses[i].ID = strings.ToUpper(strings.ReplaceAll(system.ID, "-", ""))
		statuses[i].Created = status.Created
	}
	return statuses
}

// clusterRoutingTable returns where clients write to, read from, and ask for
// the next table. A routing policy chooses from where they read.
func (m *Manager) clusterRoutingTable(name, clientAddress, policyName string) ([]map[string]any, error) {
	host, _, _ := net.SplitHostPort(clientAddress)
	settings := cypher.CurrentRoutingSettings(host)
	if settings.ByServer {
		own := []any{clientAddress}
		return []map[string]any{{"role": "ROUTE", "addresses": own}, {"role": "READ", "addresses": own}, {"role": "WRITE", "addresses": own}}, nil
	}
	policy, err := cypher.RoutingPolicyNamed(policyName)
	if err != nil {
		return nil, NewCommandError("Neo.ClientError.Procedure.ProcedureCallFailed", err.Error(), nil)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	database, id := m.topology.System, CatalogCopy
	if name != "system" {
		if database = m.topology.Databases[m.resolveNameLocked(name)]; database == nil {
			return nil, &cypher.GraphNotFoundError{Name: name}
		}
		id = database.ID
	}
	var writers, primaries, secondaries []string
	var copies []cypher.RoutingCandidate
	if database != nil {
		for _, member := range database.Members {
			state, _ := m.cluster.copyOn(member.Server, id)
			index := findManagedServer(m.topology, member.Server)
			if !state.Online || index < 0 || m.topology.Servers[index].Address == "" || !m.cluster.isLive(member.Server) {
				continue
			}
			address, role := m.topology.Servers[index].Address, "secondary"
			switch {
			case state.Leads:
				role = "writer"
				writers = append(writers, address)
			case member.Primary:
				role = "follower"
				primaries = append(primaries, address)
			default:
				secondaries = append(secondaries, address)
			}
			copies = append(copies, cypher.RoutingCandidate{Address: address, Role: role, Tags: m.topology.Servers[index].Tags})
		}
	}
	if m.topology.readOnly(m.resolveNameLocked(name)) { // nobody takes writes
		primaries, writers = slices.Concat(primaries, writers), nil
	}
	routers := slices.Concat(writers, primaries, secondaries)
	readers := secondaries
	if settings.ReadsOnPrimaries || len(secondaries) == 0 {
		readers = slices.Concat(primaries, secondaries)
	}
	if len(routers) == 0 {
		return nil, NewCommandError("Neo.TransientError.General.DatabaseUnavailable",
			"Unable to get a routing table for database '"+name+"' because this database is unavailable", gqlstatus.New("08N09", name))
	}
	if len(readers) == 0 || settings.ReadsOnWriters {
		readers = slices.Concat(writers, readers)
	}
	if policy != nil {
		readers = nil
		for _, chosen := range policy.Choose(copies) {
			readers = append(readers, chosen.Address)
		}
		if len(readers) == 0 {
			return nil, NewCommandError("Neo.TransientError.General.DatabaseUnavailable",
				"Unable to get a routing table for database '"+name+"' because the routing policy allows none of its servers", gqlstatus.New("08N09", name))
		}
	}
	if settings.Shuffle {
		for _, servers := range [][]string{readers, routers} {
			rand.Shuffle(len(servers), func(i, j int) { servers[i], servers[j] = servers[j], servers[i] })
		}
	}
	return []map[string]any{
		{"role": "ROUTE", "addresses": anyValues(routers)},
		{"role": "READ", "addresses": anyValues(readers)},
		{"role": "WRITE", "addresses": anyValues(writers)},
	}, nil
}

func anyValues(values []string) []any {
	list := make([]any, len(values))
	for i, value := range values {
		list[i] = value
	}
	return list
}

// showClusterServersLocked is the table of SHOW SERVERS YIELD *.
// RelayTarget returns where the server waits that can run a transaction on a
// database, or "" if this one can, or if no server is known that can.
func (m *Manager) RelayTarget(name string, write bool) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	group, id := m.topology.System, CatalogCopy
	if !strings.EqualFold(name, "system") {
		if group = m.topology.Databases[m.resolveNameLocked(m.foldNameLocked(name))]; group == nil {
			return ""
		}
		id = group.ID
	}
	if group == nil {
		return ""
	}
	can := func(server string) bool {
		state, has := m.cluster.copyOn(server, id)
		return has && (write && state.Leads || !write && state.Online)
	}
	if can(m.cluster.server) {
		return ""
	}
	for _, member := range group.Members {
		if can(member.Server) {
			return m.topology.server(member.Server).RoutingAddress
		}
	}
	return ""
}

func (m *Manager) showClusterServersLocked() *cypher.Result {
	result := &cypher.Result{Columns: []string{
		"serverId", "name", "address", "httpAddress", "httpsAddress", "state", "health", "hosting", "requestedHosting", "tags",
		"allowedDatabases", "deniedDatabases", "modeConstraint", "version",
	}}
	groups := maps.Clone(m.topology.Databases)
	if groups == nil {
		groups = map[string]*ClusterDatabase{}
	}
	if m.topology.System != nil {
		groups["system"] = m.topology.System
	}
	servers := slices.Clone(m.topology.Servers)
	slices.SortFunc(servers, func(a, b ManagedServer) int { return cmp.Compare(a.Name, b.Name) })
	for _, server := range servers {
		var hosting, requested []string
		for _, name := range slices.Sorted(maps.Keys(groups)) {
			if m.offline[name] {
				continue
			}
			id := groups[name].ID
			if name == "system" {
				id = CatalogCopy
			}
			if _, here := groups[name].On(server.ID); here {
				requested = append(requested, name)
			}
			if _, here := m.cluster.copyOn(server.ID, id); here {
				hosting = append(hosting, name)
			}
		}
		health := "Available"
		if !m.cluster.isLive(server.ID) {
			health, hosting = "Unavailable", nil
		}
		row := []any{
			server.ID, server.Name, nullableString(server.Address), nullableString(server.HTTPAddress), nullableString(server.HTTPSAddress), m.serverStateLocked(server), health, anyValues(hosting), anyValues(requested),
			anyValues(server.Tags), anyValues(server.AllowedDatabases), anyValues(server.DeniedDatabases), server.ModeConstraint, nullableString(server.Version),
		}
		result.Rows = append(result.Rows, row)
	}
	result.RawRows = result.Rows
	return result
}
