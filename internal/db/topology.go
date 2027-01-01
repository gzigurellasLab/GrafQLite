package db

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const topologyCatalogFile = "topology.json"
const managedServerProbeTimeout = 300 * time.Millisecond

// ManagedServer is a durable topology-catalog entry and authenticated Bolt
// endpoint. The manager can copy primary snapshots to remote secondary
// databases and synchronously refresh them after commits. Explicit, source-
// fenced promotion can occur during deallocation; it does not provide
// consensus, a replicated transaction log, or automatic failover.
type ManagedServer struct {
	ID                 string         `json:"serverId"`
	Name               string         `json:"name"`
	Address            string         `json:"address,omitempty"`
	Username           string         `json:"username,omitempty"`
	Password           []byte         `json:"-"`
	PasswordCiphertext string         `json:"password,omitempty"`
	Driver             map[string]any `json:"driver,omitempty"`
	State              string         `json:"state"`
	Health             string         `json:"health"`
	Tags               []string       `json:"tags,omitempty"`
	ModeConstraint     string         `json:"modeConstraint,omitempty"`
	AllowedDatabases   []string       `json:"allowedDatabases,omitempty"`
	DeniedDatabases    []string       `json:"deniedDatabases,omitempty"`
	Local              bool           `json:"local,omitempty"`
	Options            map[string]any `json:"options,omitempty"`

	// Where the other servers of a cluster reach this one.
	ClusterAddress string `json:"clusterAddress,omitempty"`
	RaftAddress    string `json:"raftAddress,omitempty"`
	RoutingAddress string `json:"routingAddress,omitempty"`
	Version        string `json:"version,omitempty"`

	// Where load balancers ask it about the cluster.
	HTTPAddress  string `json:"httpAddress,omitempty"`
	HTTPSAddress string `json:"httpsAddress,omitempty"`
}

type topologyCatalog struct {
	// Origins has the clusters whose catalogs this one has taken over.
	Origins []string `json:"origins,omitempty"`
	// Dumps has the names of dropped databases that servers have to dump before
	// they remove their copies, by the IDs of these.
	Dumps                   map[string]string   `json:"dumps,omitempty"`
	Servers                 []ManagedServer     `json:"servers"`
	Allocations             map[string]string   `json:"allocations"`           // database -> server ID
	Replicas                map[string][]string `json:"replicas,omitempty"`    // database -> secondary server IDs
	AccessModes             map[string]bool     `json:"accessModes,omitempty"` // database -> read-only
	AutoEnableFreeServers   bool                `json:"autoEnableFreeServers,omitempty"`
	DefaultPrimariesCount   int                 `json:"defaultPrimariesCount,omitempty"`
	DefaultSecondariesCount int                 `json:"defaultSecondariesCount,omitempty"`
	PropertyShardReplicas   int                 `json:"propertyShardReplicas,omitempty"`
	Allocator               string              `json:"allocator,omitempty"`

	// Databases is what a cluster has instead of Allocations and Replicas.
	Databases map[string]*ClusterDatabase `json:"databases,omitempty"`
	// System says the same about the catalogs themselves.
	System *ClusterDatabase `json:"system,omitempty"`
	// InitialServers is how many servers the cluster needs to begin. They are
	// enabled without a command.
	InitialServers int  `json:"initialServers,omitempty"`
	Begun          bool `json:"begun,omitempty"`
}

var topologyColumns = []string{
	"serverId", "name", "address", "state", "health", "hosting", "tags",
	"modeConstraint", "allowedDatabases", "deniedDatabases",
}

func (m *Manager) loadTopology() error {
	data, err := m.catalogs.Load(topologyCatalogFile)
	changed := false
	missingFile := errors.Is(err, os.ErrNotExist)
	if err == nil {
		if err := json.Unmarshal(data, &m.topology); err != nil {
			return fmt.Errorf("load server topology catalog: %w", err)
		}
		needsKey := false
		for i := range m.topology.Servers {
			needsKey = needsKey || m.topology.Servers[i].PasswordCiphertext != ""
		}
		if needsKey {
			key, err := remotePasswordKey(m.catalogs, m.root, false)
			if err != nil {
				return fmt.Errorf("read managed server credential key: %w", err)
			}
			for i := range m.topology.Servers {
				server := &m.topology.Servers[i]
				if server.PasswordCiphertext == "" {
					continue
				}
				password, err := decryptRemotePassword(key, server.PasswordCiphertext)
				if err != nil {
					return fmt.Errorf("decrypt credentials for managed server %q: %w", server.Name, err)
				}
				server.Password = password
			}
		}
	} else if !missingFile {
		return err
	}
	if m.topology.Allocations == nil {
		m.topology.Allocations = map[string]string{}
		changed = true
	}
	if m.topology.Replicas == nil {
		m.topology.Replicas = map[string][]string{}
		changed = true
	}
	if m.topology.AccessModes == nil {
		m.topology.AccessModes = map[string]bool{}
		changed = true
	}
	if m.topology.DefaultPrimariesCount == 0 {
		m.topology.DefaultPrimariesCount = 1
		changed = true
	}
	if m.topology.PropertyShardReplicas == 0 {
		m.topology.PropertyShardReplicas = 1
		changed = true
	}
	if m.topology.Allocator == "" {
		m.topology.Allocator = "EQUAL_NUMBERS"
		changed = true
	}
	if len(m.topology.Servers) == 0 {
		localID := localServerID(m.root)
		m.topology.Servers = []ManagedServer{{ID: localID, Name: "local", State: "Enabled", Health: "Available", ModeConstraint: "NONE", Local: true}}
		changed = true
	}
	local := -1
	known := map[string]bool{}
	for i := range m.topology.Servers {
		server := &m.topology.Servers[i]
		server.Driver = normalizeRemoteDriver(server.Driver)
		if server.ID == "" || known[server.ID] {
			return fmt.Errorf("invalid or duplicate server ID in topology catalog")
		}
		known[server.ID] = true
		if server.Local {
			if local >= 0 {
				return fmt.Errorf("topology catalog has multiple local servers")
			}
			local = i
		}
		if server.State == "" {
			server.State = "Free"
			changed = true
		}
		if server.Health == "" {
			server.Health = "Available"
			changed = true
		}
		if server.ModeConstraint == "" {
			server.ModeConstraint = "NONE"
			changed = true
		}
	}
	if local < 0 {
		return fmt.Errorf("topology catalog has no local server")
	}
	localID := m.topology.Servers[local].ID
	databases := m.namesLocked()
	validDatabases := make(map[string]bool, len(databases))
	for _, database := range databases {
		validDatabases[database] = true
		if _, assigned := m.topology.Allocations[database]; !assigned {
			m.topology.Allocations[database] = localID
			changed = true
		}
	}
	for database, serverID := range m.topology.Allocations {
		if !validDatabases[database] {
			delete(m.topology.Allocations, database)
			changed = true
			continue
		}
		serverIndex := findManagedServer(m.topology, serverID)
		if serverIndex < 0 || !allocationValidForExisting(m.topology.Servers[serverIndex], database) {
			m.topology.Allocations[database] = localID
			changed = true
		}
	}
	for database, replicaIDs := range m.topology.Replicas {
		if !validDatabases[database] {
			delete(m.topology.Replicas, database)
			changed = true
			continue
		}
		primaryID := m.topology.Allocations[database]
		seen := map[string]bool{}
		valid := make([]string, 0, len(replicaIDs))
		for _, replicaID := range replicaIDs {
			index := findManagedServer(m.topology, replicaID)
			if index < 0 || replicaID == primaryID || seen[replicaID] || !replicaValidForExisting(m.topology.Servers[index], database) {
				changed = true
				continue
			}
			seen[replicaID] = true
			valid = append(valid, m.topology.Servers[index].ID)
		}
		if len(valid) == 0 {
			delete(m.topology.Replicas, database)
			changed = changed || len(replicaIDs) != 0
		} else if !sameStringList(replicaIDs, valid) {
			m.topology.Replicas[database] = valid
			changed = true
		}
	}
	for database := range m.topology.AccessModes {
		if !validDatabases[database] {
			delete(m.topology.AccessModes, database)
			changed = true
		}
	}
	for _, database := range databases {
		readOnly, exists := m.topology.AccessModes[database]
		if serverIndex := findManagedServer(m.topology, m.topology.Allocations[database]); serverIndex >= 0 && m.topology.Servers[serverIndex].Local {
			// The local database sidecar is authoritative while the allocation is
			// local; this also repairs a crash between persisting SetAccess's two
			// durable representations.
			readOnly = m.dbs[database] != nil && m.dbs[database].readOnly.Load()
			if exists && m.topology.AccessModes[database] == readOnly {
				continue
			}
		}
		m.topology.AccessModes[database] = readOnly
		changed = true
	}
	if missingFile || changed {
		if err := persistTopology(m.catalogs, m.root, m.topology); err != nil {
			return err
		}
	}
	return nil
}

func localServerID(root string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return uuidFromBytes(sum[:16], 5)
}

func randomServerID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return uuidFromBytes(bytes, 4), nil
}

func uuidFromBytes(bytes []byte, version byte) string {
	bytes = append([]byte(nil), bytes...)
	bytes[6] = (bytes[6] & 0x0f) | version<<4
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	value := hex.EncodeToString(bytes)
	return value[:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:]
}

func persistTopology(store schemaStore, root string, catalog topologyCatalog) error {
	persisted := cloneTopology(catalog)
	needsKey := false
	for i := range persisted.Servers {
		needsKey = needsKey || len(persisted.Servers[i].Password) > 0
	}
	var key []byte
	var err error
	if needsKey {
		key, err = remotePasswordKey(store, root, true)
		if err != nil {
			return fmt.Errorf("read managed server credential key: %w", err)
		}
	}
	for i := range persisted.Servers {
		server := &persisted.Servers[i]
		if len(server.Password) > 0 {
			server.PasswordCiphertext, err = encryptRemotePassword(key, server.Password)
			if err != nil {
				return fmt.Errorf("encrypt credentials for managed server %q: %w", server.Name, err)
			}
		}
	}
	return saveCatalog(store, topologyCatalogFile, persisted)
}

func (m *Manager) saveTopologyLocked(next topologyCatalog) error {
	if err := persistTopology(m.catalogs, m.root, next); err != nil {
		return fmt.Errorf("persist server topology: %w", err)
	}
	m.topology = next
	return nil
}

func (m *Manager) setManagedServerHealth(serverID, health string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	index := findManagedServer(m.topology, serverID)
	if index < 0 {
		return fmt.Errorf("managed server %q does not exist", serverID)
	}
	if strings.EqualFold(m.topology.Servers[index].Health, health) {
		return nil
	}
	next := cloneTopology(m.topology)
	next.Servers[index].Health = health
	return m.saveTopologyLocked(next)
}

func cloneTopology(current topologyCatalog) topologyCatalog {
	next := topologyCatalog{
		Servers:                 make([]ManagedServer, len(current.Servers)),
		Allocations:             make(map[string]string, len(current.Allocations)),
		Replicas:                make(map[string][]string, len(current.Replicas)),
		AccessModes:             make(map[string]bool, len(current.AccessModes)),
		AutoEnableFreeServers:   current.AutoEnableFreeServers,
		DefaultPrimariesCount:   current.DefaultPrimariesCount,
		DefaultSecondariesCount: current.DefaultSecondariesCount,
		PropertyShardReplicas:   current.PropertyShardReplicas,
		Allocator:               current.Allocator,
		InitialServers:          current.InitialServers,
		Begun:                   current.Begun,
		Dumps:                   maps.Clone(current.Dumps),
		Origins:                 slices.Clone(current.Origins),
		Databases:               make(map[string]*ClusterDatabase, len(current.Databases)),
	}
	if current.System != nil {
		next.System = current.System.clone()
	}
	for name, database := range current.Databases {
		next.Databases[name] = database.clone()
	}
	for i, server := range current.Servers {
		next.Servers[i] = server
		next.Servers[i].Tags = append([]string(nil), server.Tags...)
		next.Servers[i].Password = append([]byte(nil), server.Password...)
		next.Servers[i].AllowedDatabases = append([]string(nil), server.AllowedDatabases...)
		next.Servers[i].DeniedDatabases = append([]string(nil), server.DeniedDatabases...)
		if server.Driver != nil {
			next.Servers[i].Driver = cloneTopologyValue(server.Driver).(map[string]any)
		}
		if server.Options != nil {
			next.Servers[i].Options = make(map[string]any, len(server.Options))
			for k, v := range server.Options {
				next.Servers[i].Options[k] = cloneTopologyValue(v)
			}
		}
	}
	for database, serverID := range current.Allocations {
		next.Allocations[database] = serverID
	}
	for database, serverIDs := range current.Replicas {
		next.Replicas[database] = append([]string(nil), serverIDs...)
	}
	for database, readOnly := range current.AccessModes {
		next.AccessModes[database] = readOnly
	}
	return next
}

// ShowServers returns the persistent server catalog and current logical
// allocations. Remote health is sampled from Bolt connectivity for this view;
// the transient probe result is not written back to the durable catalog.
func (m *Manager) ShowServers() *cypher.Result {
	if m.cluster != nil {
		m.mu.RLock()
		defer m.mu.RUnlock()
		return m.showClusterServersLocked()
	}
	m.mu.RLock()
	servers := append([]ManagedServer(nil), m.topology.Servers...)
	m.mu.RUnlock()
	health := probeManagedServers(servers)

	m.mu.RLock()
	catalog := cloneTopology(m.topology)
	for index := range catalog.Servers {
		server := &catalog.Servers[index]
		if current, ok := health[server.ID]; ok {
			server.Health = current
		}
	}
	result := m.showServersLocked(catalog)
	m.mu.RUnlock()
	return result
}

func probeManagedServers(servers []ManagedServer) map[string]string {
	health := make(map[string]string, len(servers))
	remote := make([]ManagedServer, 0, len(servers))
	for _, server := range servers {
		if server.Local {
			health[server.ID] = "Available"
		} else if strings.EqualFold(server.Health, "Unavailable") {
			// A replica marked stale after a failed full-copy synchronization is
			// not eligible for reads merely because its Bolt socket is reachable.
			// A later successful synchronization explicitly clears this state.
			health[server.ID] = "Unavailable"
		} else {
			remote = append(remote, server)
		}
	}
	if len(remote) == 0 {
		return health
	}

	const maxConcurrentProbes = 8
	workers := min(len(remote), maxConcurrentProbes)
	jobs := make(chan ManagedServer)
	var probes sync.WaitGroup
	var resultMu sync.Mutex
	for range workers {
		probes.Add(1)
		go func() {
			defer probes.Done()
			for server := range jobs {
				status := "Unavailable"
				if verifyManagedServerConnectivity(server, managedServerProbeTimeout) == nil {
					status = "Available"
				}
				resultMu.Lock()
				health[server.ID] = status
				resultMu.Unlock()
			}
		}()
	}
	for _, server := range remote {
		jobs <- server
	}
	close(jobs)
	probes.Wait()
	return health
}

// ShowServersDefault returns the default SHOW SERVERS projection. The full
// topology metadata remains available through SHOW SERVERS YIELD *.
func (m *Manager) ShowServersDefault() *cypher.Result {
	full := m.ShowServers()
	columns := []string{"name", "address", "state", "health", "hosting"}
	indices := make([]int, len(columns))
	for columnIndex, column := range columns {
		for sourceIndex, sourceColumn := range full.Columns {
			if sourceColumn == column {
				indices[columnIndex] = sourceIndex
				break
			}
		}
	}
	result := &cypher.Result{Columns: columns}
	for _, sourceRow := range full.Rows {
		row := make([]any, len(indices))
		for index, sourceIndex := range indices {
			if sourceIndex < len(sourceRow) {
				row[index] = sourceRow[sourceIndex]
			}
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

// ShowServersWithDetails returns the complete SHOW SERVERS YIELD * catalog.
// HTTP endpoint fields that the file-backed manager cannot discover remain
// null. The version is read from each reachable remote Bolt server; requested
// hosting reflects the durable logical placements managed by this catalog.
func (m *Manager) ShowServersWithDetails() *cypher.Result {
	full := m.ShowServers()
	if m.cluster != nil {
		return full
	}
	versions := m.showServerVersions()
	columns := []string{"serverId", "name", "address", "httpAddress", "httpsAddress", "state", "health", "hosting", "requestedHosting", "tags", "allowedDatabases", "deniedDatabases", "modeConstraint", "version"}
	indices := make(map[string]int, len(full.Columns))
	for index, column := range full.Columns {
		indices[column] = index
	}
	result := &cypher.Result{Columns: columns}
	for _, sourceRow := range full.Rows {
		row := make([]any, len(columns))
		for index, column := range columns {
			if sourceIndex, ok := indices[column]; ok && sourceIndex < len(sourceRow) {
				row[index] = sourceRow[sourceIndex]
			}
		}
		hostingIndex := indices["hosting"]
		if hostingIndex < len(sourceRow) {
			if hosting, ok := sourceRow[hostingIndex].([]any); ok {
				row[8] = append([]any{}, hosting...)
			}
		}
		if len(sourceRow) > 0 {
			if serverID, ok := sourceRow[0].(string); ok && versions[serverID] != "" {
				row[13] = versions[serverID]
			}
		}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}

func (m *Manager) showServerVersions() map[string]string {
	m.mu.RLock()
	servers := append([]ManagedServer(nil), m.topology.Servers...)
	m.mu.RUnlock()
	for index := range servers {
		servers[index].Password = append([]byte(nil), servers[index].Password...)
	}
	defer func() {
		for index := range servers {
			clear(servers[index].Password)
		}
	}()
	versions := make(map[string]string, len(servers))
	remote := make(chan ManagedServer)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for worker := 0; worker < min(len(servers), 8); worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for server := range remote {
				if server.Local || server.Address == "" || server.State == "Dropped" {
					continue
				}
				version, err := managedServerAgent(server, managedServerProbeTimeout)
				if err == nil && version != "" {
					mu.Lock()
					versions[server.ID] = version
					mu.Unlock()
				}
			}
		}()
	}
	for _, server := range servers {
		remote <- server
	}
	close(remote)
	wg.Wait()
	return versions
}

// RoutingTable returns the Bolt endpoints advertised for a managed database.
// The catalog models placements, not consensus: a configured primary is the
// writer and configured read-only replicas are readers, but the manager cannot
// elect a replacement primary or guarantee failover. clientAddress supplies
// the connected address for this manager's local server when it has no explicit
// advertised address.
func (m *Manager) RoutingTable(name, clientAddress, policy string) (int64, []map[string]any, error) {
	name = m.FoldName(name)
	name = m.CanonicalName(name)
	ttl := int64(cypher.RoutingTime() / time.Second)
	if m.cluster != nil {
		groups, err := m.clusterRoutingTable(name, clientAddress, policy)
		return ttl, groups, err
	}
	m.mu.RLock()
	if m.offline[name] {
		m.mu.RUnlock()
		return 0, nil, fmt.Errorf("database %q is unavailable", name)
	}
	if m.dbs[name] == nil {
		m.mu.RUnlock()
		return 0, nil, fmt.Errorf("database %q does not exist or has no local topology", name)
	}
	primaryID := m.topology.Allocations[name]
	if primaryID == "" {
		for _, server := range m.topology.Servers {
			if server.Local {
				primaryID = server.ID
				break
			}
		}
	}
	if primaryID == "" {
		m.mu.RUnlock()
		return 0, nil, fmt.Errorf("database %q has no primary allocation", name)
	}
	byID := make(map[string]ManagedServer, len(m.topology.Servers))
	for _, server := range m.topology.Servers {
		server.Password = append([]byte(nil), server.Password...)
		byID[server.ID] = server
	}
	defer func() {
		for _, server := range byID {
			clear(server.Password)
		}
	}()
	replicaIDs := append([]string(nil), m.topology.Replicas[name]...)
	m.mu.RUnlock()
	endpoint := func(id string) string {
		server, ok := byID[id]
		if !ok || (!server.Local && (!strings.EqualFold(server.State, "ENABLED") || !strings.EqualFold(server.Health, "AVAILABLE"))) {
			return ""
		}
		if !server.Local && verifyManagedServerConnectivity(server, managedServerProbeTimeout) != nil {
			return ""
		}
		address := server.Address
		if server.Local && strings.TrimSpace(clientAddress) != "" {
			address = clientAddress
		}
		address = strings.TrimSpace(address)
		if strings.Contains(address, "://") {
			parsed, err := url.Parse(address)
			if err == nil && parsed.Scheme != "" {
				address = parsed.Host
			}
		}
		return strings.TrimRight(address, "/")
	}
	primaryAddress := endpoint(primaryID)
	if primaryAddress == "" {
		return 0, nil, fmt.Errorf("database %q has no available enabled Bolt endpoint", name)
	}
	readers := make([]string, 0)
	routers := []string{primaryAddress}
	for _, replicaID := range replicaIDs {
		address := endpoint(replicaID)
		if address == "" {
			continue
		}
		readers = append(readers, address)
		routers = append(routers, address)
	}
	if len(readers) == 0 {
		readers = append(readers, primaryAddress)
	}
	return ttl, []map[string]any{
		{"role": "ROUTE", "addresses": uniqueSortedAddresses(routers)},
		{"role": "READ", "addresses": uniqueSortedAddresses(readers)},
		// A read-only database has one too: sessions of a driver ask for a writer
		// unless they say that they only read.
		{"role": "WRITE", "addresses": []any{primaryAddress}},
	}, nil
}

func uniqueSortedAddresses(addresses []string) []any {
	seen := make(map[string]bool, len(addresses))
	result := make([]any, 0, len(addresses))
	for _, address := range addresses {
		if address == "" || seen[address] {
			continue
		}
		seen[address] = true
		result = append(result, address)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].(string) < result[j].(string) })
	return result
}

func (m *Manager) showServersLocked(catalog topologyCatalog) *cypher.Result {
	res := &cypher.Result{Columns: append([]string(nil), topologyColumns...)}
	hosting := make(map[string][]string, len(catalog.Servers))
	for database, serverID := range catalog.Allocations {
		if !m.isStandardLocked(database) {
			continue
		}
		hosting[serverID] = append(hosting[serverID], database)
	}
	for database, serverIDs := range catalog.Replicas {
		if !m.isStandardLocked(database) {
			continue
		}
		for _, serverID := range serverIDs {
			hosting[serverID] = append(hosting[serverID], database)
		}
	}
	for _, database := range m.namesLocked() {
		if _, assigned := catalog.Allocations[database]; !assigned {
			for _, server := range catalog.Servers {
				if server.Local {
					hosting[server.ID] = append(hosting[server.ID], database)
					break
				}
			}
		}
	}
	servers := append([]ManagedServer(nil), catalog.Servers...)
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	for _, server := range servers {
		databases := hosting[server.ID]
		sort.Strings(databases)
		row := []any{server.ID, server.Name, nil, server.State, server.Health, stringAnyValues(databases), stringAnyValues(server.Tags), server.ModeConstraint, stringAnyValues(server.AllowedDatabases), stringAnyValues(server.DeniedDatabases)}
		if server.Address != "" {
			row[2] = server.Address
		}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func stringAnyValues(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func sameStringList(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func findManagedServer(catalog topologyCatalog, selector string) int {
	for i, server := range catalog.Servers {
		if strings.EqualFold(server.ID, selector) || strings.EqualFold(server.Name, selector) {
			return i
		}
	}
	return -1
}

// CreateServer records a newly discovered, not-yet-enabled server. This is a
// local topology-catalog extension useful to manage test/deployment entries.
func (m *Manager) CreateServer(name, address string) (string, error) {
	return m.createServer(name, map[string]any{"address": address}, false)
}

// CreateServerWithOptions records a newly discovered server and its initial
// address and placement options in one atomic catalog update.
func (m *Manager) CreateServerWithOptions(name string, options map[string]any) (string, error) {
	return m.createServer(name, options, true)
}

func (m *Manager) createServer(name string, options map[string]any, requireAddress bool) (id string, err error) {
	defer describeRefusal(&err, "51N41")
	if m.cluster != nil {
		return "", refused("The servers of a cluster join it when they start")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", refused("Server name must not be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if findManagedServer(m.topology, name) >= 0 {
		return "", refused("Server '%s' already exists", name)
	}
	id, err = randomServerID()
	if err != nil {
		return "", err
	}
	next := cloneTopology(m.topology)
	state := "Free"
	if next.AutoEnableFreeServers {
		state = "Enabled"
	}
	server := ManagedServer{ID: id, Name: name, State: state, Health: "Available", ModeConstraint: "NONE"}
	if err := applyServerOptions(&server, options); err != nil {
		return "", err
	}
	if requireAddress && strings.TrimSpace(server.Address) == "" {
		return "", refused("CREATE SERVER OPTIONS requires a non-empty address")
	}
	next.Servers = append(next.Servers, server)
	if err := validateAllocations(next, m.namesLocked()); err != nil {
		return "", err
	}
	if err := m.saveTopologyLocked(next); err != nil {
		return "", err
	}
	return id, nil
}

// SetAutomaticallyEnableFreeServers persists whether newly discovered servers
// should enter the enabled state automatically.
func (m *Manager) SetAutomaticallyEnableFreeServers(enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.topology.AutoEnableFreeServers == enabled {
		return nil
	}
	next := cloneTopology(m.topology)
	next.AutoEnableFreeServers = enabled
	return m.saveTopologyLocked(next)
}

// SetDefaultAllocationNumbers changes the default topology used by manager
// database-creation commands. The local runtime has one primary allocation;
// secondary allocations are independent database-file replicas on configured
// managed servers. Property-shard replicas are not represented by this model.
func (m *Manager) SetDefaultAllocationNumbers(primaries, secondaries int, propertyShardReplicas *int) error {
	if m.cluster != nil {
		if err := checkCopies("alter", primaries, secondaries); err != nil {
			return err
		}
	} else if primaries != 1 {
		return fmt.Errorf("default topology requires %d primary allocation(s); this runtime supports one primary", primaries)
	}
	if secondaries < 0 {
		return fmt.Errorf("default secondary replica count must not be negative")
	}
	if propertyShardReplicas != nil && *propertyShardReplicas != 1 {
		return fmt.Errorf("propertyShardReplicas=%d is not supported by the file-per-database runtime", *propertyShardReplicas)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	next.DefaultPrimariesCount = primaries
	next.DefaultSecondariesCount = secondaries
	if propertyShardReplicas != nil {
		next.PropertyShardReplicas = *propertyShardReplicas
	}
	return m.saveTopologyLocked(next)
}

// TopologyGraphConfig returns the persisted logical topology defaults. It
// deliberately describes file-backed allocations, not physical cluster state.
func (m *Manager) TopologyGraphConfig() (allocator string, primaries, secondaries int, defaultDatabase string, autoEnable bool, propertyShardReplicas int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.topology.Allocator, m.topology.DefaultPrimariesCount, m.topology.DefaultSecondariesCount, m.defaultName, m.topology.AutoEnableFreeServers, m.topology.PropertyShardReplicas
}

func (m *Manager) EnableServer(selector string, options map[string]any) (err error) {
	defer describeRefusal(&err, "51N48", selector)
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	state := next.Servers[index].State
	if state != "Free" && state != "Enabled" && state != "Cordoned" {
		return refused("Server '%s' cannot be enabled from state %s", selector, state)
	}
	if state == "Enabled" && len(options) == 0 {
		return nil
	}
	if err := applyServerOptions(&next.Servers[index], options); err != nil {
		return err
	}
	next.Servers[index].State = "Enabled"
	if err := validateAllocations(next, m.namesLocked()); err != nil {
		return err
	}
	return m.saveTopologyLocked(next)
}

func (m *Manager) AlterServer(selector string, options map[string]any) (err error) {
	defer describeRefusal(&err, "51N46", selector)
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	if next.Servers[index].State != "Enabled" {
		return refused("Server '%s' is not enabled", selector)
	}
	// Neo4j's ALTER SERVER ... SET OPTIONS replaces the previous option set;
	// omitted placement options return to their defaults. Keep connection
	// metadata (address and credentials) intact unless explicitly changed.
	server := &next.Servers[index]
	server.ModeConstraint = "NONE"
	server.Tags = nil
	server.AllowedDatabases = nil
	server.DeniedDatabases = nil
	server.Driver = nil
	server.Options = map[string]any{}
	if err := applyServerOptions(&next.Servers[index], options); err != nil {
		return err
	}
	changed := next.Servers[index]
	if m.cluster != nil {
		if err := m.alterServerInCluster(&next, changed); err != nil {
			return err
		}
		return m.saveTopologyLocked(next)
	}
	type placementMove struct {
		database string
		source   ManagedServer
		target   ManagedServer
		replica  bool
	}
	var moves []placementMove
	// Plan every placement affected by the new options before transferring any
	// data. An impossible topology must reject ALTER SERVER without publishing
	// either the option change or a partial set of relocations.
	for _, database := range m.namesLocked() {
		if m.topology.Allocations[database] == changed.ID && !allocationEligible(changed, database) {
			target, ok := selectAlterPrimaryTarget(next, database, changed.ID)
			if !ok {
				return refused("No eligible primary host for database '%s'", database)
			}
			moves = append(moves, placementMove{database: database, source: m.topology.Servers[findManagedServer(m.topology, changed.ID)], target: target})
		}
		if !topologyContainsString(m.topology.Replicas[database], changed.ID) || replicaValidForExisting(changed, database) {
			continue
		}
		target, ok := selectAlterReplicaTarget(next, database, changed.ID)
		if !ok {
			return refused("No eligible secondary host for database '%s'", database)
		}
		moves = append(moves, placementMove{database: database, source: m.topology.Servers[findManagedServer(m.topology, changed.ID)], target: target, replica: true})
	}
	current := cloneTopology(m.topology)
	for _, move := range moves {
		if move.replica {
			if err := m.moveSecondaryReplica(move.database, move.source, move.target, &current); err != nil {
				return fmt.Errorf("move secondary replica of database %q while altering server %q: %w", move.database, changed.Name, err)
			}
			continue
		}
		if err := m.moveDatabaseLocked(move.database, move.source, move.target, current); err != nil {
			return fmt.Errorf("move primary allocation of database %q while altering server %q: %w", move.database, changed.Name, err)
		}
		current.Allocations[move.database] = move.target.ID
	}
	currentIndex := findManagedServer(current, changed.ID)
	if currentIndex < 0 {
		return refused("Server '%s' disappeared while applying altered options", changed.Name)
	}
	current.Servers[currentIndex] = changed
	if err := validateAllocations(current, m.namesLocked()); err != nil {
		return fmt.Errorf("alter server %q leaves an invalid database topology: %w", changed.Name, err)
	}
	return m.saveTopologyLocked(current)
}

func selectAlterPrimaryTarget(catalog topologyCatalog, database, excludedID string) (ManagedServer, bool) {
	if target, ok := primaryMoveTarget(catalog, database, map[string]bool{excludedID: true}); ok {
		return target, true
	}
	return ManagedServer{}, false
}

func selectAlterReplicaTarget(catalog topologyCatalog, database, excludedID string) (ManagedServer, bool) {
	primaryID := catalog.Allocations[database]
	var candidates []ManagedServer
	for _, server := range catalog.Servers {
		if server.ID == excludedID || server.ID == primaryID || topologyContainsString(catalog.Replicas[database], server.ID) || !replicaEligible(server, database) {
			continue
		}
		candidates = append(candidates, server)
	}
	return leastLoadedAlterTarget(catalog, candidates, true)
}

func leastLoadedAlterTarget(catalog topologyCatalog, candidates []ManagedServer, includeReplicas bool) (ManagedServer, bool) {
	if len(candidates) == 0 {
		return ManagedServer{}, false
	}
	sort.Slice(candidates, func(i, j int) bool {
		load := func(serverID string) int {
			count := len(serverHosting(catalog, serverID))
			if includeReplicas {
				count += len(serverReplicaHosting(catalog, serverID))
			}
			return count
		}
		left, right := load(candidates[i].ID), load(candidates[j].ID)
		if left != right {
			return left < right
		}
		return candidates[i].ID < candidates[j].ID
	})
	return candidates[0], true
}

func applyServerOptions(server *ManagedServer, options map[string]any) error {
	optionSpecified := func(name string) bool {
		for key := range options {
			if strings.EqualFold(key, name) {
				return true
			}
		}
		return false
	}
	if optionSpecified("allowedDatabases") && optionSpecified("deniedDatabases") {
		return refused("Server options allowedDatabases and deniedDatabases are mutually exclusive")
	}
	if server.ModeConstraint == "" {
		server.ModeConstraint = "NONE"
	}
	if server.Options == nil {
		server.Options = map[string]any{}
	}
	for key, value := range options {
		switch strings.ToLower(key) {
		case "modeconstraint":
			mode, ok := value.(string)
			if !ok {
				return refused("Server modeConstraint must be a string")
			}
			mode = strings.ToUpper(mode)
			if mode != "NONE" && mode != "PRIMARY" && mode != "SECONDARY" {
				return refused("Invalid server modeConstraint '%s'", mode)
			}
			server.ModeConstraint = mode
		case "tags":
			tags, err := readServerTags(value)
			if err != nil {
				return err
			}
			server.Tags = tags
		case "alloweddatabases":
			values, err := stringList(value, "allowedDatabases")
			if err != nil {
				return err
			}
			if err := validateDatabaseNamePatterns(values, "allowedDatabases"); err != nil {
				return err
			}
			server.AllowedDatabases = values
		case "denieddatabases":
			values, err := stringList(value, "deniedDatabases")
			if err != nil {
				return err
			}
			if err := validateDatabaseNamePatterns(values, "deniedDatabases"); err != nil {
				return err
			}
			server.DeniedDatabases = values
		case "address":
			address, ok := value.(string)
			if !ok {
				return refused("Server address must be a string")
			}
			server.Address = address
		case "username":
			username, ok := value.(string)
			if !ok {
				return refused("Server username must be a string")
			}
			server.Username = username
		case "password":
			password, ok := value.(string)
			if !ok {
				return refused("Server password must be a string")
			}
			server.Password = []byte(password)
			server.PasswordCiphertext = ""
		case "driver":
			driver, ok := value.(map[string]any)
			if !ok {
				return refused("Server driver must be a map")
			}
			server.Driver = cloneTopologyValue(driver).(map[string]any)
		default:
			return refused("Unsupported server option '%s'", key)
		}
		if strings.ToLower(key) != "username" && strings.ToLower(key) != "password" {
			server.Options[key] = cloneTopologyValue(value)
		}
	}
	if len(server.AllowedDatabases) > 0 && len(server.DeniedDatabases) > 0 {
		return refused("Server options allowedDatabases and deniedDatabases are mutually exclusive")
	}
	if server.Driver != nil {
		address := strings.TrimSpace(server.Address)
		if !strings.Contains(address, "://") {
			address = "bolt://" + address
		}
		driver, err := validateRemoteDriver(address, server.Driver)
		if err != nil {
			return refused("Server driver options: %v", err)
		}
		server.Driver = driver
	}
	return nil
}

func cloneTopologyValue(value any) any {
	switch typed := value.(type) {
	case []any:
		cloned := make([]any, len(typed))
		for i, item := range typed {
			cloned[i] = cloneTopologyValue(item)
		}
		return cloned
	case map[string]any:
		cloned := make(map[string]any, len(typed))
		for key, item := range typed {
			cloned[key] = cloneTopologyValue(item)
		}
		return cloned
	default:
		return value
	}
}

func stringList(value any, field string) ([]string, error) {
	values, ok := value.([]any)
	if !ok {
		return nil, refused("Server option %s must be a list of strings", field)
	}
	result := make([]string, len(values))
	for i, item := range values {
		name, ok := item.(string)
		if !ok {
			return nil, refused("Server option %s must contain only strings", field)
		}
		result[i] = name
	}
	sort.Strings(result)
	return result, nil
}

func validateDatabaseNamePatterns(values []string, option string) error {
	for _, pattern := range values {
		if len(pattern) == 0 || len(pattern) > 63 {
			return refused("Server option %s pattern '%s' must contain 1 to 63 characters", option, pattern)
		}
		for _, char := range pattern {
			if !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
				(char >= '0' && char <= '9') || char == '.' || char == '-' || char == '*' || char == '?') {
				return refused("Server option %s contains invalid database-name pattern '%s'", option, pattern)
			}
		}
	}
	return nil
}

func databaseNamePatternMatches(pattern, database string) bool {
	patternRunes := []rune(strings.ToLower(pattern))
	databaseRunes := []rune(strings.ToLower(database))
	previous := make([]bool, len(databaseRunes)+1)
	previous[0] = true
	for _, token := range patternRunes {
		current := make([]bool, len(databaseRunes)+1)
		if token == '*' {
			current[0] = previous[0]
			for index := 1; index <= len(databaseRunes); index++ {
				current[index] = previous[index] || current[index-1]
			}
		} else {
			for index := 1; index <= len(databaseRunes); index++ {
				current[index] = previous[index-1] && (token == '?' || token == databaseRunes[index-1])
			}
		}
		previous = current
	}
	return previous[len(databaseRunes)]
}

func (m *Manager) RenameServer(selector, newName string) (err error) {
	defer describeRefusal(&err, "51N47", selector)
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return refused("Server name must not be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	if next.Servers[index].State != "Enabled" {
		return refused("Server '%s' is not enabled", selector)
	}
	if conflict := findManagedServer(next, newName); conflict >= 0 && conflict != index {
		return refused("Server '%s' already exists", newName)
	}
	next.Servers[index].Name = newName
	return m.saveTopologyLocked(next)
}

func (m *Manager) DropServer(selector string) (err error) {
	defer describeRefusal(&err, "51N44", selector)
	if m.cluster != nil {
		return m.dropServerInCluster(selector)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	server := &next.Servers[index]
	if server.Local {
		return refused("The local server cannot be dropped")
	}
	if len(serverHosting(next, server.ID)) > 0 {
		return refused("Server '%s' still hosts databases", selector)
	}
	if len(serverReplicaHosting(next, server.ID)) > 0 {
		return refused("Server '%s' still hosts secondary replicas", selector)
	}
	if server.State != "Free" && server.State != "Deallocated" && server.State != "Dropped" {
		return refused("Server '%s' must be deallocated before it can be dropped", selector)
	}
	server.State = "Dropped"
	return m.saveTopologyLocked(next)
}

func serverHosting(catalog topologyCatalog, serverID string) []string {
	var names []string
	for database, host := range catalog.Allocations {
		if host == serverID {
			names = append(names, database)
		}
	}
	sort.Strings(names)
	return names
}

func serverReplicaHosting(catalog topologyCatalog, serverID string) []string {
	var names []string
	for database, replicas := range catalog.Replicas {
		if topologyContainsString(replicas, serverID) {
			names = append(names, database)
		}
	}
	sort.Strings(names)
	return names
}

// primaryMoveTarget prefers an unused primary host. If none is eligible, it
// may promote a healthy secondary, but the move protocol must fence the old
// primary and replace the replica's contents from that source before the
// allocation is committed.
func primaryMoveTarget(catalog topologyCatalog, database string, excluded map[string]bool) (ManagedServer, bool) {
	var primaryHosts, replicaHosts []ManagedServer
	for _, server := range catalog.Servers {
		if excluded[server.ID] || !allocationEligible(server, database) {
			continue
		}
		if topologyContainsString(catalog.Replicas[database], server.ID) {
			if strings.EqualFold(server.Health, "Available") {
				replicaHosts = append(replicaHosts, server)
			}
			continue
		}
		primaryHosts = append(primaryHosts, server)
	}
	candidates := primaryHosts
	if len(candidates) == 0 {
		candidates = replicaHosts
	}
	if len(candidates) == 0 {
		return ManagedServer{}, false
	}
	sort.Slice(candidates, func(i, j int) bool {
		leftLoad := len(serverHosting(catalog, candidates[i].ID))
		rightLoad := len(serverHosting(catalog, candidates[j].ID))
		if leftLoad != rightLoad {
			return leftLoad < rightLoad
		}
		return candidates[i].ID < candidates[j].ID
	})
	return candidates[0], true
}

func uniqueTopologyStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	sort.Strings(values)
	unique := values[:1]
	for _, value := range values[1:] {
		if value != unique[len(unique)-1] {
			unique = append(unique, value)
		}
	}
	return unique
}

func allocationEligible(server ManagedServer, database string) bool {
	return server.State == "Enabled" && allocationAddressUsable(server, database) && allocationOptionsEligible(server, database)
}

func allocationValidForExisting(server ManagedServer, database string) bool {
	return (server.State == "Enabled" || server.State == "Cordoned") && allocationAddressUsable(server, database) && allocationOptionsEligible(server, database)
}

func allocationAddressUsable(server ManagedServer, database string) bool {
	if server.Local {
		return true
	}
	address := strings.TrimSpace(server.Address)
	if address == "" {
		return false
	}
	if !strings.Contains(address, "://") {
		address = "bolt://" + address
	}
	return validateRemoteAlias(database, database, address) == nil
}

func allocationOptionsEligible(server ManagedServer, database string) bool {
	if server.ModeConstraint == "SECONDARY" {
		return false
	}
	for _, denied := range server.DeniedDatabases {
		if databaseNamePatternMatches(denied, database) {
			return false
		}
	}
	if len(server.AllowedDatabases) > 0 {
		for _, allowed := range server.AllowedDatabases {
			if databaseNamePatternMatches(allowed, database) {
				return true
			}
		}
		return false
	}
	return true
}

func replicaEligible(server ManagedServer, database string) bool {
	if server.State != "Enabled" || server.Local || server.ModeConstraint == "PRIMARY" || !allocationAddressUsable(server, database) {
		return false
	}
	for _, denied := range server.DeniedDatabases {
		if databaseNamePatternMatches(denied, database) {
			return false
		}
	}
	if len(server.AllowedDatabases) > 0 {
		for _, allowed := range server.AllowedDatabases {
			if databaseNamePatternMatches(allowed, database) {
				return true
			}
		}
		return false
	}
	return true
}

func replicaValidForExisting(server ManagedServer, database string) bool {
	return (server.State == "Enabled" || server.State == "Cordoned") && server.ModeConstraint != "PRIMARY" && !server.Local && allocationAddressUsable(server, database) && replicaDatabaseAllowed(server, database)
}

func replicaDatabaseAllowed(server ManagedServer, database string) bool {
	for _, denied := range server.DeniedDatabases {
		if databaseNamePatternMatches(denied, database) {
			return false
		}
	}
	if len(server.AllowedDatabases) == 0 {
		return true
	}
	for _, allowed := range server.AllowedDatabases {
		if databaseNamePatternMatches(allowed, database) {
			return true
		}
	}
	return false
}

func validateAllocations(catalog topologyCatalog, databases []string) error {
	for _, database := range databases {
		serverID, assigned := catalog.Allocations[database]
		if !assigned {
			continue
		}
		index := findManagedServer(catalog, serverID)
		if index < 0 || !allocationValidForExisting(catalog.Servers[index], database) {
			return fmt.Errorf("database %q allocation is incompatible with server %q", database, serverID)
		}
		for _, replicaID := range catalog.Replicas[database] {
			replicaIndex := findManagedServer(catalog, replicaID)
			if replicaIndex < 0 || replicaID == serverID || !replicaValidForExisting(catalog.Servers[replicaIndex], database) {
				return fmt.Errorf("database %q secondary allocation is incompatible with server %q", database, replicaID)
			}
		}
	}
	return nil
}

// CordonServer prevents new allocations to a server while preserving existing
// database placements. ENABLE SERVER transitions it back to Enabled.
func (m *Manager) CordonServer(selector string) (err error) {
	defer describeRefusal(&err, "51N45", selector)
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	if next.Servers[index].State == "Cordoned" {
		return nil
	}
	if next.Servers[index].State != "Enabled" {
		return refused("Server '%s' cannot be cordoned from state %s", selector, next.Servers[index].State)
	}
	next.Servers[index].State = "Cordoned"
	if err := validateAllocations(next, m.namesLocked()); err != nil {
		return err
	}
	return m.saveTopologyLocked(next)
}

// UncordonServer returns a cordoned server to the enabled state without
// changing its existing database placements or placement options.
func (m *Manager) UncordonServer(selector string) (err error) {
	defer describeRefusal(&err, "51N41")
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	index := findManagedServer(next, selector)
	if index < 0 {
		return refused("Server '%s' does not exist", selector)
	}
	state := next.Servers[index].State
	if state == "Enabled" {
		return nil
	}
	if state != "Cordoned" {
		return refused("Server '%s' cannot be uncordoned from state %s", selector, state)
	}
	next.Servers[index].State = "Enabled"
	if err := validateAllocations(next, m.namesLocked()); err != nil {
		return err
	}
	return m.saveTopologyLocked(next)
}

// DeallocateDatabaseFromServer moves one database placement away from a
// server without changing that server's lifecycle state. A dry run returns the
// proposed placement and leaves the catalog unchanged.
func (m *Manager) DeallocateDatabaseFromServer(selector, database string, dryRun bool) (*cypher.Result, error) {
	return m.DeallocateDatabaseFromServers([]string{selector}, database, dryRun)
}

// AddSecondaryReplica copies the current primary's graph and schema to an
// eligible managed server, then durably publishes the secondary placement.
// It never changes the query-routing primary.
func (m *Manager) AddSecondaryReplica(database, selector string) error {
	database = m.FoldName(database)
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	databaseName := ""
	for _, name := range m.namesLocked() {
		if strings.EqualFold(name, database) {
			databaseName = name
			break
		}
	}
	if databaseName == "" {
		return fmt.Errorf("database %q does not exist", database)
	}
	next := cloneTopology(m.topology)
	targetIndex := findManagedServer(next, selector)
	if targetIndex < 0 {
		return fmt.Errorf("server %q does not exist", selector)
	}
	target := next.Servers[targetIndex]
	if !replicaEligible(target, databaseName) {
		return fmt.Errorf("server %q is not eligible for a secondary replica of database %q", target.Name, databaseName)
	}
	primaryID := next.Allocations[databaseName]
	if target.ID == primaryID {
		return fmt.Errorf("server %q already hosts the primary of database %q", target.Name, databaseName)
	}
	for _, existing := range next.Replicas[databaseName] {
		if existing == target.ID {
			return nil
		}
	}
	primaryIndex := findManagedServer(next, primaryID)
	if primaryIndex < 0 {
		return fmt.Errorf("database %q has no valid primary allocation", databaseName)
	}
	primary := next.Servers[primaryIndex]
	if err := ensureManagedServerDatabase(databaseName, target); err != nil {
		return err
	}
	var snapshot *graph.Graph
	var schema topologySchemaSnapshot
	if primary.Local {
		d := m.dbs[databaseName]
		if d == nil {
			return fmt.Errorf("database %q is not open on its local primary", databaseName)
		}
		snapshot = d.GraphSnapshot()
		schema = snapshotTopologySchema(d)
	} else {
		alias, err := managedServerAlias(databaseName, primary)
		if err != nil {
			return err
		}
		snapshot, err = snapshotRemoteDatabase(alias, databaseName)
		if err != nil {
			return err
		}
		schema, err = snapshotRemoteSchema(alias, databaseName)
		if err != nil {
			return err
		}
	}
	if err := m.transferGraphSnapshotToServer(databaseName, snapshot, schema, target); err != nil {
		return fmt.Errorf("copy secondary replica to server %q: %w", target.Name, err)
	}
	if err := setManagedServerDatabaseReadOnly(databaseName, target, true); err != nil {
		return fmt.Errorf("make secondary replica on server %q read-only: %w", target.Name, err)
	}
	next.Replicas[databaseName] = append(next.Replicas[databaseName], target.ID)
	sort.Strings(next.Replicas[databaseName])
	if err := m.saveTopologyLocked(next); err != nil {
		accessErr := setManagedServerDatabaseReadOnly(databaseName, target, false)
		if accessErr != nil {
			return fmt.Errorf("persist secondary replica placement: %v (restore remote target to writable state: %v)", err, accessErr)
		}
		return err
	}
	return nil
}

// AddAnySecondaryReplica places one secondary on the least-loaded eligible
// managed server. A secondary's database must already exist on that server.
func (m *Manager) AddAnySecondaryReplica(database string) error {
	database = m.FoldName(database)
	m.mu.RLock()
	databaseName := m.resolveNameLocked(database)
	if databaseName == "" {
		m.mu.RUnlock()
		return fmt.Errorf("database %q does not exist", database)
	}
	primaryID := m.topology.Allocations[databaseName]
	loads := make(map[string]int, len(m.topology.Servers))
	for _, server := range m.topology.Servers {
		loads[server.ID] = len(serverHosting(m.topology, server.ID)) + len(serverReplicaHosting(m.topology, server.ID))
	}
	var candidates []ManagedServer
	for _, server := range m.topology.Servers {
		if server.ID != primaryID && replicaEligible(server, databaseName) && !topologyContainsString(m.topology.Replicas[databaseName], server.ID) {
			candidates = append(candidates, server)
		}
	}
	m.mu.RUnlock()
	sort.Slice(candidates, func(i, j int) bool {
		if loads[candidates[i].ID] != loads[candidates[j].ID] {
			return loads[candidates[i].ID] < loads[candidates[j].ID]
		}
		return candidates[i].ID < candidates[j].ID
	})
	var placementErrors []string
	for _, candidate := range candidates {
		if err := m.AddSecondaryReplica(databaseName, candidate.ID); err == nil {
			return nil
		} else {
			placementErrors = append(placementErrors, fmt.Sprintf("%s: %v", candidate.Name, err))
		}
	}
	if len(placementErrors) == 0 {
		return fmt.Errorf("no eligible secondary server is available for database %q", databaseName)
	}
	return fmt.Errorf("could not place a secondary replica for database %q (%s)", databaseName, strings.Join(placementErrors, "; "))
}

// AddSecondaryReplicas places count replicas on distinct least-loaded
// eligible managed servers. Each completed placement is durably recorded.
func (m *Manager) AddSecondaryReplicas(database string, count int) error {
	database = m.FoldName(database)
	if count < 0 {
		return fmt.Errorf("secondary replica count must not be negative")
	}
	m.mu.RLock()
	databaseName := m.resolveNameLocked(database)
	if databaseName == "" {
		m.mu.RUnlock()
		return fmt.Errorf("database %q does not exist", database)
	}
	primaryID := m.topology.Allocations[databaseName]
	available := 0
	for _, server := range m.topology.Servers {
		if server.ID != primaryID && replicaEligible(server, databaseName) && !topologyContainsString(m.topology.Replicas[databaseName], server.ID) {
			available++
		}
	}
	m.mu.RUnlock()
	if available < count {
		return fmt.Errorf("database %q requests %d secondary replicas but only %d eligible server(s) are available", databaseName, count, available)
	}
	for index := 0; index < count; index++ {
		if err := m.AddAnySecondaryReplica(database); err != nil {
			return fmt.Errorf("place secondary replica %d of %d: %w", index+1, count, err)
		}
	}
	return nil
}

// PromoteReplicaDatabase moves a managed database's primary placement onto an
// existing, healthy secondary using the same source-fenced, journaled move as
// explicit topology reallocation. The secondary data is retained; the old
// primary copy is removed after the placement commit. Options are restricted
// to the topology supported by this file-per-database runtime.
//
// In a cluster, it lets a replica of a database in another cluster take writes.
func (m *Manager) PromoteReplicaDatabase(database string, options map[string]any) error {
	database = m.FoldName(database)
	if m.InCluster() {
		return m.promoteInCluster(database, options)
	}
	primaries, err := topologyCountOption(options, "primaries", 1)
	if err != nil {
		return err
	}
	if primaries != 1 {
		return fmt.Errorf("requested database topology requires %d primary allocation(s); this runtime supports one primary", primaries)
	}
	var requestedSecondaries *int
	if _, exists := options["secondaries"]; exists {
		count, err := topologyCountOption(options, "secondaries", 0)
		if err != nil {
			return err
		}
		requestedSecondaries = &count
	}
	for option := range options {
		if option != "primaries" && option != "secondaries" {
			return fmt.Errorf("option %q is not supported by the file-per-database topology runtime", option)
		}
	}

	m.replicaMu.Lock()
	m.mu.Lock()
	databaseName := m.resolveNameLocked(database)
	if databaseName == "" || !m.hasDatabaseLocked(databaseName) {
		m.mu.Unlock()
		m.replicaMu.Unlock()
		return fmt.Errorf("database %q does not exist", database)
	}
	if m.composites[databaseName] {
		m.mu.Unlock()
		m.replicaMu.Unlock()
		return fmt.Errorf("composite database %q cannot be promoted", databaseName)
	}
	replicaIDs := append([]string(nil), m.topology.Replicas[databaseName]...)
	if len(replicaIDs) == 0 {
		m.mu.Unlock()
		m.replicaMu.Unlock()
		return fmt.Errorf("database %q has no managed secondary replica to promote", databaseName)
	}
	primaryIndex := findManagedServer(m.topology, m.topology.Allocations[databaseName])
	if primaryIndex < 0 {
		m.mu.Unlock()
		m.replicaMu.Unlock()
		return fmt.Errorf("database %q has no valid primary allocation", databaseName)
	}
	var target ManagedServer
	for _, replicaID := range replicaIDs {
		index := findManagedServer(m.topology, replicaID)
		if index < 0 {
			continue
		}
		candidate := m.topology.Servers[index]
		if strings.EqualFold(candidate.Health, "Available") && replicaEligible(candidate, databaseName) && allocationEligible(candidate, databaseName) {
			target = candidate
			break
		}
	}
	if target.ID == "" {
		m.mu.Unlock()
		m.replicaMu.Unlock()
		return fmt.Errorf("database %q has no healthy secondary eligible to become a primary", databaseName)
	}
	next := cloneTopology(m.topology)
	err = m.moveDatabaseLocked(databaseName, next.Servers[primaryIndex], target, next)
	m.mu.Unlock()
	m.replicaMu.Unlock()
	if err != nil {
		return err
	}
	if requestedSecondaries != nil {
		return m.SetDatabaseTopology(databaseName, 1, *requestedSecondaries)
	}
	return nil
}

func topologyCountOption(options map[string]any, name string, fallback int) (int, error) {
	value, exists := options[name]
	if !exists {
		return fallback, nil
	}
	var count int64
	switch number := value.(type) {
	case int:
		count = int64(number)
	case int32:
		count = int64(number)
	case int64:
		count = number
	case json.Number:
		parsed, err := number.Int64()
		if err != nil {
			return 0, fmt.Errorf("option %q must be a non-negative INTEGER", name)
		}
		count = parsed
	default:
		return 0, fmt.Errorf("option %q must be a non-negative INTEGER", name)
	}
	if count < 0 || int64(int(count)) != count {
		return 0, fmt.Errorf("option %q must be a non-negative INTEGER", name)
	}
	return int(count), nil
}

// SetDatabaseTopology applies the supported single-primary topology and
// reconciles the requested secondary count with the persisted placement.
// RequestedTopology returns how many copies a database should have. Without
// primaries there is no such database.
func (m *Manager) RequestedTopology(database string) (primaries, secondaries int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	name := m.resolveNameLocked(m.FoldName(database))
	if one := m.topology.Databases[name]; one != nil {
		return one.Primaries, one.Secondaries
	}
	if !m.isStandardLocked(name) {
		return 0, 0
	}
	return 1, len(m.topology.Replicas[name])
}

func (m *Manager) SetDatabaseTopology(database string, primaries, secondaries int) error {
	database = m.FoldName(database)
	if m.cluster != nil {
		return m.SetClusterTopology(database, primaries, secondaries)
	}
	if primaries != 1 {
		return fmt.Errorf("requested database topology requires %d primary allocation(s); this runtime supports one primary", primaries)
	}
	if secondaries < 0 {
		return fmt.Errorf("secondary replica count must not be negative")
	}
	m.mu.RLock()
	databaseName := m.resolveNameLocked(database)
	if !m.isStandardLocked(databaseName) {
		m.mu.RUnlock()
		return fmt.Errorf("database %q does not exist", databaseName)
	}
	current := len(m.topology.Replicas[databaseName])
	m.mu.RUnlock()
	if secondaries > current {
		return m.AddSecondaryReplicas(databaseName, secondaries-current)
	}
	for count := current; count > secondaries; count-- {
		if err := m.removeSecondaryReplica(databaseName); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) removeSecondaryReplica(database string) error {
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	databaseName := m.resolveNameLocked(database)
	replicas := m.topology.Replicas[databaseName]
	if len(replicas) == 0 {
		return nil
	}
	serverID := replicas[len(replicas)-1]
	serverIndex := findManagedServer(m.topology, serverID)
	if serverIndex < 0 {
		return fmt.Errorf("database %q has an unknown secondary server %q", databaseName, serverID)
	}
	next := cloneTopology(m.topology)
	next.Replicas[databaseName] = append([]string(nil), replicas[:len(replicas)-1]...)
	if len(next.Replicas[databaseName]) == 0 {
		delete(next.Replicas, databaseName)
	}
	if err := m.saveTopologyLocked(next); err != nil {
		return err
	}
	if err := dropManagedServerDatabase(databaseName, m.topology.Servers[serverIndex]); err != nil {
		if rollbackErr := m.saveTopologyLocked(mustCloneTopologyWithReplica(m.topology, databaseName, serverID)); rollbackErr != nil {
			return fmt.Errorf("remove secondary replica: %v; restore placement catalog: %w", err, rollbackErr)
		}
		return fmt.Errorf("remove secondary replica from server %q: %w", m.topology.Servers[serverIndex].Name, err)
	}
	return nil
}

func mustCloneTopologyWithReplica(catalog topologyCatalog, database, serverID string) topologyCatalog {
	next := cloneTopology(catalog)
	next.Replicas[database] = append(next.Replicas[database], serverID)
	sort.Strings(next.Replicas[database])
	return next
}

func setManagedServerDatabaseReadOnly(database string, target ManagedServer, readOnly bool) error {
	alias, err := managedServerAlias(database, target)
	if err != nil {
		return err
	}
	access := "READ WRITE"
	if readOnly {
		access = "READ ONLY"
	}
	quotedName := "`" + strings.ReplaceAll(database, "`", "``") + "`"
	return runRemoteDatabaseAdminCommand(alias, "ALTER DATABASE "+quotedName+" SET ACCESS "+access+" WAIT")
}

// SyncSecondaryReplicas atomically replaces each secondary's graph and schema
// from the currently routed primary. A read-only secondary is temporarily made
// writable for the replacement and returned to read-only mode before success.
func (m *Manager) SyncSecondaryReplicas(database string) error {
	database = m.FoldName(database)
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	m.mu.RLock()
	databaseName := m.resolveNameLocked(database)
	replicaIDs := append([]string(nil), m.topology.Replicas[databaseName]...)
	primaryID := m.topology.Allocations[databaseName]
	primaryIndex := findManagedServer(m.topology, primaryID)
	if len(replicaIDs) == 0 {
		m.mu.RUnlock()
		return nil
	}
	if primaryIndex < 0 {
		m.mu.RUnlock()
		return fmt.Errorf("database %q has no valid primary allocation", databaseName)
	}
	primary := m.topology.Servers[primaryIndex]
	var targets []ManagedServer
	for _, replicaID := range replicaIDs {
		index := findManagedServer(m.topology, replicaID)
		if index < 0 {
			m.mu.RUnlock()
			return fmt.Errorf("database %q has an unknown secondary server %q", databaseName, replicaID)
		}
		targets = append(targets, m.topology.Servers[index])
	}
	localPrimary := m.dbs[databaseName]
	m.mu.RUnlock()

	var snapshot *graph.Graph
	var schema topologySchemaSnapshot
	if primary.Local {
		if localPrimary == nil {
			return m.markReplicaSyncFailure(targets, fmt.Errorf("database %q is not open on its local primary", databaseName))
		}
		snapshot = localPrimary.GraphSnapshot()
		schema = snapshotTopologySchema(localPrimary)
	} else {
		alias, err := managedServerAlias(databaseName, primary)
		if err != nil {
			return m.markReplicaSyncFailure(targets, err)
		}
		snapshot, err = snapshotRemoteDatabase(alias, databaseName)
		if err != nil {
			return m.markReplicaSyncFailure(targets, err)
		}
		schema, err = snapshotRemoteSchema(alias, databaseName)
		if err != nil {
			return m.markReplicaSyncFailure(targets, err)
		}
	}
	var syncErrors []error
	for _, target := range targets {
		if err := setManagedServerDatabaseReadOnly(databaseName, target, false); err != nil {
			syncErrors = append(syncErrors, fmt.Errorf("enable secondary replica writes on server %q for synchronization: %w", target.Name, err))
			if healthErr := m.setManagedServerHealth(target.ID, "Unavailable"); healthErr != nil {
				syncErrors = append(syncErrors, healthErr)
			}
			continue
		}
		transferErr := m.transferGraphSnapshotToServerModeWithSchema(databaseName, snapshot, schema, target, true, true)
		accessErr := setManagedServerDatabaseReadOnly(databaseName, target, true)
		if transferErr != nil || accessErr != nil {
			syncErrors = append(syncErrors, fmt.Errorf("synchronize secondary replica on server %q: transfer=%v restore-read-only=%v", target.Name, transferErr, accessErr))
			if healthErr := m.setManagedServerHealth(target.ID, "Unavailable"); healthErr != nil {
				syncErrors = append(syncErrors, healthErr)
			}
			continue
		}
		if healthErr := m.setManagedServerHealth(target.ID, "Available"); healthErr != nil {
			syncErrors = append(syncErrors, fmt.Errorf("mark synchronized secondary %q available: %w", target.Name, healthErr))
		}
	}
	return errors.Join(syncErrors...)
}

func (m *Manager) markReplicaSyncFailure(targets []ManagedServer, cause error) error {
	errorsFound := []error{cause}
	for _, target := range targets {
		if err := m.setManagedServerHealth(target.ID, "Unavailable"); err != nil {
			errorsFound = append(errorsFound, err)
		}
	}
	return errors.Join(errorsFound...)
}

// DeallocateNumberOfDatabases moves at most number databases away from one
// server without changing that server's lifecycle state.
func (m *Manager) DeallocateNumberOfDatabases(selector string, number int, dryRun bool) (_ *cypher.Result, err error) {
	defer describeRefusal(&err, "51N41")
	if number < 1 {
		return nil, fmt.Errorf("number of databases to deallocate must be positive")
	}
	if m.cluster != nil {
		return m.deallocateNumberInCluster(selector, number, dryRun)
	}
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	sourceIndex := findManagedServer(next, selector)
	if sourceIndex < 0 {
		return nil, fmt.Errorf("server %q does not exist", selector)
	}
	source := next.Servers[sourceIndex]
	databases := serverHosting(next, source.ID)
	if len(databases) > number {
		databases = databases[:number]
	}
	result := &cypher.Result{Columns: []string{"database", "fromServerName", "fromServerId", "toServerName", "toServerId", "mode"}}
	for _, database := range databases {
		target, ok := primaryMoveTarget(next, database, map[string]bool{source.ID: true})
		if !ok {
			return nil, fmt.Errorf("cannot deallocate database %q from server %q: no eligible target", database, source.Name)
		}
		row := []any{database, source.Name, source.ID, target.Name, target.ID, "primary"}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
		if dryRun {
			next.Allocations[database] = target.ID
			continue
		}
		if err := m.moveDatabaseLocked(database, source, target, next); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// DeallocateDatabaseFromServers removes a database's placement from any of
// the selected servers, choosing an eligible destination outside that set.
func (m *Manager) DeallocateDatabaseFromServers(selectors []string, database string, dryRun bool) (_ *cypher.Result, err error) {
	defer describeRefusal(&err, "51N41")
	database = m.FoldName(database)
	if m.cluster != nil {
		return m.deallocateDatabaseInCluster(selectors, database, dryRun)
	}
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	if len(selectors) == 0 {
		return nil, fmt.Errorf("at least one server must be specified")
	}
	selectedServers := make(map[string]bool, len(selectors))
	for _, selector := range selectors {
		serverIndex := findManagedServer(next, selector)
		if serverIndex < 0 {
			return nil, fmt.Errorf("server %q does not exist", selector)
		}
		selectedServers[next.Servers[serverIndex].ID] = true
	}
	databaseName := ""
	for _, name := range m.namesLocked() {
		if strings.EqualFold(name, database) {
			databaseName = name
			break
		}
	}
	if databaseName == "" {
		return nil, fmt.Errorf("database %q does not exist", database)
	}
	result := &cypher.Result{Columns: []string{"database", "fromServerName", "fromServerId", "toServerName", "toServerId", "mode"}}
	sourceID := next.Allocations[databaseName]
	if !selectedServers[sourceID] {
		return result, nil
	}
	sourceIndex := findManagedServer(next, sourceID)
	if sourceIndex < 0 {
		return nil, fmt.Errorf("database %q is allocated to an unknown server", databaseName)
	}
	source := next.Servers[sourceIndex]
	target, ok := primaryMoveTarget(next, databaseName, selectedServers)
	if !ok {
		return nil, fmt.Errorf("cannot deallocate database %q from server %q: no eligible target", databaseName, source.Name)
	}
	row := []any{databaseName, source.Name, source.ID, target.Name, target.ID, "primary"}
	result.Rows = append(result.Rows, row)
	result.RawRows = append(result.RawRows, row)
	if dryRun {
		return result, nil
	}
	if err := m.moveDatabaseLocked(databaseName, source, target, next); err != nil {
		return nil, err
	}
	return result, nil
}

// ReallocateDatabases balances the logical single-primary placements across
// enabled eligible servers. A dry run returns proposed moves without mutation.
func (m *Manager) ReallocateDatabases(dryRun bool) (*cypher.Result, error) {
	return m.reallocateDatabases(0, "", dryRun)
}

// ReallocateNumberOfDatabases applies at most number placement changes while
// using the same balancing policy as ReallocateDatabases.
func (m *Manager) ReallocateNumberOfDatabases(number int, dryRun bool) (*cypher.Result, error) {
	if number < 1 {
		return nil, fmt.Errorf("number of databases to reallocate must be positive")
	}
	return m.reallocateDatabases(number, "", dryRun)
}

// ReallocateDatabase rebalances a single named database, if its current
// placement differs from the allocator's preferred eligible server.
func (m *Manager) ReallocateDatabase(database string, dryRun bool) (*cypher.Result, error) {
	database = m.FoldName(database)
	database = strings.TrimSpace(database)
	if database == "" {
		return nil, fmt.Errorf("database name must not be empty")
	}
	return m.reallocateDatabases(1, database, dryRun)
}

func (m *Manager) reallocateDatabases(maxMoves int, onlyDatabase string, dryRun bool) (_ *cypher.Result, err error) {
	defer describeRefusal(&err, "51N54")
	if m.cluster != nil {
		return m.reallocateInCluster(maxMoves, onlyDatabase, dryRun)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	databases := m.namesLocked()
	sort.Strings(databases)
	if onlyDatabase != "" {
		found := ""
		for _, database := range databases {
			if strings.EqualFold(database, onlyDatabase) {
				found = database
				break
			}
		}
		if found == "" {
			return nil, fmt.Errorf("database %q does not exist", onlyDatabase)
		}
		onlyDatabase = found
	}
	servers := make([]ManagedServer, 0, len(next.Servers))
	for _, server := range next.Servers {
		if server.State == "Enabled" && server.ModeConstraint != "SECONDARY" {
			servers = append(servers, server)
		}
	}
	if len(databases) > 0 && len(servers) == 0 {
		return nil, refused("No enabled server can host databases")
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].ID < servers[j].ID })
	capacity := make(map[string]int, len(servers))
	for _, database := range databases {
		for _, server := range servers {
			if !topologyContainsString(next.Replicas[database], server.ID) && allocationEligible(server, database) {
				capacity[server.ID]++
			}
		}
	}
	result := &cypher.Result{Columns: []string{"database", "fromServerName", "fromServerId", "toServerName", "toServerId", "mode"}}
	loads := map[string]int{}
	for _, database := range databases {
		fromID := next.Allocations[database]
		fromIndex := findManagedServer(next, fromID)
		best := -1
		for i, server := range servers {
			if topologyContainsString(next.Replicas[database], server.ID) || !allocationEligible(server, database) {
				continue
			}
			if best < 0 || loads[server.ID] < loads[servers[best].ID] ||
				(loads[server.ID] == loads[servers[best].ID] && capacity[server.ID] < capacity[servers[best].ID]) {
				best = i
			}
		}
		if best < 0 {
			return nil, refused("No enabled server is eligible to host database '%s'", database)
		}
		target := servers[best]
		loads[target.ID]++
		if onlyDatabase != "" && database != onlyDatabase {
			continue
		}
		if fromID == target.ID {
			continue
		}
		if maxMoves > 0 && len(result.Rows) >= maxMoves {
			break
		}
		var fromName any
		if fromIndex >= 0 {
			fromName = next.Servers[fromIndex].Name
		}
		row := []any{database, fromName, fromID, target.Name, target.ID, "primary"}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
		if dryRun {
			continue
		}
		if fromIndex < 0 {
			return nil, fmt.Errorf("database %q is allocated to an unknown server %q", database, fromID)
		}
		if err := m.moveDatabaseLocked(database, next.Servers[fromIndex], target, next); err != nil {
			return nil, err
		}
	}
	if dryRun {
		return result, nil
	}
	return result, nil
}

// DeallocateServers moves databases away from the named servers and marks
// those servers deallocating, then deallocated when no placements remain.
func (m *Manager) DeallocateServers(selectors []string, dryRun bool) (result *cypher.Result, err error) {
	defer describeRefusal(&err, "51N43", selectors...)
	if m.cluster != nil {
		return m.deallocateServersInCluster(selectors, dryRun)
	}
	m.replicaMu.Lock()
	defer m.replicaMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	sourceIDs, err := deallocationServerIDs(next, selectors)
	if err != nil {
		return nil, err
	}
	result = &cypher.Result{Columns: []string{"database", "fromServerName", "fromServerId", "toServerName", "toServerId", "mode"}}
	for _, sourceID := range sourceIDs {
		sourceIndex := findManagedServer(next, sourceID)
		for _, database := range serverHosting(next, sourceID) {
			excluded := make(map[string]bool, len(sourceIDs))
			for _, selectedID := range sourceIDs {
				excluded[selectedID] = true
			}
			target, ok := primaryMoveTarget(next, database, excluded)
			if !ok {
				blockedDatabases := make([]string, 0)
				for _, selectedServerID := range sourceIDs {
					blockedDatabases = append(blockedDatabases, serverHosting(next, selectedServerID)...)
				}
				blockedDatabases = uniqueTopologyStrings(blockedDatabases)
				return nil, refused("Can't move databases with only one primary: [%s]", strings.Join(blockedDatabases, ","))
			}
			row := []any{database, next.Servers[sourceIndex].Name, sourceID, target.Name, target.ID, "primary"}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
			if !dryRun {
				source := next.Servers[sourceIndex]
				if err := m.moveDatabaseLocked(database, source, target, next); err != nil {
					return nil, err
				}
			} else {
				next.Allocations[database] = target.ID
			}
		}
		for _, database := range serverReplicaHosting(next, sourceID) {
			best := -1
			primaryID := next.Allocations[database]
			for i, candidate := range next.Servers {
				if topologyContainsString(sourceIDs, candidate.ID) || candidate.ID == primaryID || !replicaEligible(candidate, database) || topologyContainsString(next.Replicas[database], candidate.ID) {
					continue
				}
				if best < 0 || len(serverHosting(next, candidate.ID))+len(serverReplicaHosting(next, candidate.ID)) < len(serverHosting(next, next.Servers[best].ID))+len(serverReplicaHosting(next, next.Servers[best].ID)) {
					best = i
				}
			}
			if best < 0 {
				return nil, refused("No eligible target for secondary replica of database '%s'", database)
			}
			target := next.Servers[best]
			row := []any{database, next.Servers[sourceIndex].Name, sourceID, target.Name, target.ID, "secondary"}
			result.Rows = append(result.Rows, row)
			result.RawRows = append(result.RawRows, row)
			if !dryRun {
				if err := m.moveSecondaryReplica(database, next.Servers[sourceIndex], target, &next); err != nil {
					return nil, fmt.Errorf("move secondary replica of database %q from server %q: %w", database, next.Servers[sourceIndex].Name, err)
				}
			}
		}
		if !dryRun {
			next.Servers[sourceIndex].State = "Deallocated"
		}
	}
	if !dryRun {
		if err := m.saveTopologyLocked(next); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func deallocationServerIDs(catalog topologyCatalog, selectors []string) ([]string, error) {
	ids := make([]string, 0, len(selectors))
	for _, selector := range selectors {
		index := findManagedServer(catalog, selector)
		if index < 0 {
			return nil, refused("Server '%s' does not exist", selector)
		}
		ids = append(ids, catalog.Servers[index].ID)
	}
	return ids, nil
}

func topologyContainsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
