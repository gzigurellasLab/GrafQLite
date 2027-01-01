package db

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// storeFormat is the format that SHOW DATABASES gives for a database.
const storeFormat = "native-1"

// DatabaseStatus is what SHOW DATABASES tells about one database.
type DatabaseStatus struct {
	Name            string
	Type            string // standard, composite or system
	Aliases         []string
	ReadOnly        bool
	ID              string
	ServerID        string
	Address         string // empty for the server that answers
	Role            string
	Writer          bool
	RequestedStatus string
	CurrentStatus   string
	StatusMessage   string
	Default         bool
	Home            bool
	Primaries       int
	Secondaries     int
	// The following are only known in a cluster.
	RequestedPrimaries, RequestedSecondaries int
	Transaction                              uint64 // the last one of the copy
	Lag                                      int64
	Created                                  time.Time
	Started                                  time.Time
	Constituents                             []string
	DefaultLanguage                          string
	Options                                  map[string]any
}

// Status describes the database when no manager holds it.
func (d *DB) Status() DatabaseStatus {
	status := DatabaseStatus{
		Name: cypher.DefaultDatabaseName, Type: "standard", Role: "primary", Writer: true,
		RequestedStatus: "online", CurrentStatus: "online", Default: true, Home: true, Primaries: 1,
	}
	if language := cypher.DefaultLanguage(); language != "" {
		status.DefaultLanguage = "CYPHER " + language
	}
	status.describe(d)
	return status
}

func (status *DatabaseStatus) describe(database *DB) {
	status.ReadOnly = database.ReadOnly()
	status.ID = database.Info().ID
	status.Created, _ = time.Parse(time.RFC3339Nano, database.Info().CreationDate)
	status.Started = database.started
}

// SystemDatabaseStatus describes the system database of the server that has
// the given databases. It keeps no graph, so its ID comes from the server.
func SystemDatabaseStatus(serverID string, databases []DatabaseStatus) DatabaseStatus {
	status := DatabaseStatus{
		Name: "system", Type: "system", Role: "primary", Writer: true, ServerID: serverID,
		ID:              fmt.Sprintf("%X", sha256.Sum256([]byte("system:"+serverID))),
		RequestedStatus: "online", CurrentStatus: "online", Primaries: 1,
	}
	for _, database := range databases {
		if !database.Created.IsZero() && (status.Created.IsZero() || database.Created.Before(status.Created)) {
			status.Created = database.Created
		}
		if !database.Started.IsZero() && (status.Started.IsZero() || database.Started.Before(status.Started)) {
			status.Started = database.Started
		}
	}
	return status
}

// DatabaseStatuses describes the databases of the catalog. The state comes from
// the open database, not from a directory scan.
func (m *Manager) DatabaseStatuses() []DatabaseStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := m.namesLocked()
	localServer := m.localServerIDLocked()
	var statuses []DatabaseStatus
	for _, name := range names {
		status := DatabaseStatus{
			Name: name, Type: "standard", Role: "primary", Writer: true, ServerID: localServer,
			RequestedStatus: "online", CurrentStatus: "online", Default: name == m.resolveNameLocked(m.defaultName),
			Primaries: 1, Secondaries: len(m.topology.Replicas[name]),
			DefaultLanguage: m.defaultLanguages[name], Options: maps.Clone(m.databaseOptions[name]),
		}
		for alias, target := range m.aliases {
			if target == name {
				status.Aliases = append(status.Aliases, alias)
			}
		}
		slices.Sort(status.Aliases)
		if database := m.topology.Databases[name]; database != nil {
			statuses = append(statuses, m.clusterStatusesLocked(status, database, database.ID)...)
			continue
		}
		if database := m.dbs[name]; database != nil {
			status.describe(database)
		}
		if index := findManagedServer(m.topology, m.topology.Allocations[name]); index >= 0 {
			if server := m.topology.Servers[index]; !server.Local {
				status.ServerID, status.Address = server.ID, server.Address
			}
		}
		if entry, quarantined := m.quarantined[name]; quarantined {
			status.quarantine(entry)
		} else if err := m.failed[name]; err != nil {
			status.fail(err)
		} else if m.offline[name] {
			status.stop()
		}
		statuses = append(statuses, status)
	}
	for _, name := range slices.Sorted(maps.Keys(m.composites)) {
		status := DatabaseStatus{
			Name: name, Type: "composite", Role: "primary", Writer: true, ServerID: localServer,
			RequestedStatus: "online", CurrentStatus: "online", Primaries: 1, DefaultLanguage: m.defaultLanguages[name],
		}
		for _, alias := range slices.Concat(slices.Collect(maps.Keys(m.compositeAliases)), slices.Collect(maps.Keys(m.remoteAliases))) {
			if strings.HasPrefix(alias, name+".") {
				status.Constituents = append(status.Constituents, alias)
			}
		}
		slices.Sort(status.Constituents)
		if m.stoppedComposites[name] {
			status.stop()
		}
		statuses = append(statuses, status)
	}
	return statuses
}

func (status *DatabaseStatus) stop() {
	status.RequestedStatus, status.CurrentStatus = "offline", "offline"
	status.Role, status.Writer, status.Address, status.Primaries, status.Secondaries = "", false, "", 0, 0
	status.Started = time.Time{}
}

// LocalServerID returns the ID of this server.
func (m *Manager) LocalServerID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.localServerIDLocked()
}

func (m *Manager) localServerIDLocked() string {
	for _, server := range m.topology.Servers {
		if server.Local {
			return server.ID
		}
	}
	return ""
}

// databaseColumns has the value of each column of SHOW DATABASES YIELD *, in
// their order.
var databaseColumns = []struct {
	name     string
	cypher25 bool // Cypher 5 does not have it
	scoped   bool // SHOW DEFAULT DATABASE and SHOW HOME DATABASE have it
	value    func(DatabaseStatus) any
}{
	{"name", false, true, func(d DatabaseStatus) any { return d.Name }},
	{"type", false, true, func(d DatabaseStatus) any { return d.Type }},
	{"aliases", false, true, func(d DatabaseStatus) any { return textList(d.Aliases) }},
	{"access", false, true, func(d DatabaseStatus) any {
		if d.ReadOnly {
			return "read-only"
		}
		return "read-write"
	}},
	{"databaseID", false, true, func(d DatabaseStatus) any { return nullableString(d.ID) }},
	{"serverID", false, true, func(d DatabaseStatus) any { return nullableString(d.ServerID) }},
	{"address", false, true, func(d DatabaseStatus) any { return nullableString(d.Address) }},
	{"role", false, true, func(d DatabaseStatus) any { return d.Role }},
	{"writer", false, true, func(d DatabaseStatus) any { return d.Writer }},
	{"requestedStatus", false, true, func(d DatabaseStatus) any { return d.RequestedStatus }},
	{"currentStatus", false, true, func(d DatabaseStatus) any { return d.CurrentStatus }},
	{"statusMessage", false, true, func(d DatabaseStatus) any { return d.StatusMessage }},
	{"default", false, false, func(d DatabaseStatus) any { return d.Default }},
	{"home", false, false, func(d DatabaseStatus) any { return d.Home }},
	{"currentPrimariesCount", false, true, func(d DatabaseStatus) any { return int64(d.Primaries) }},
	{"currentSecondariesCount", false, true, func(d DatabaseStatus) any { return int64(d.Secondaries) }},
	{"currentPropertyShardReplicas", true, true, null},
	{"requestedPrimariesCount", false, true, func(d DatabaseStatus) any { return requestedCount(d, d.RequestedPrimaries) }},
	{"requestedSecondariesCount", false, true, func(d DatabaseStatus) any { return requestedCount(d, d.RequestedSecondaries) }},
	{"requestedPropertyShardReplicas", true, true, null},
	{"creationTime", false, true, func(d DatabaseStatus) any { return timeOrNull(d.Created) }},
	{"lastStartTime", false, true, func(d DatabaseStatus) any { return timeOrNull(d.Started) }},
	{"lastStopTime", false, true, null},
	{"store", false, true, func(DatabaseStatus) any { return storeFormat }},
	{"lastCommittedTxn", false, true, func(d DatabaseStatus) any {
		if d.Transaction == 0 {
			return nil
		}
		return int64(d.Transaction)
	}},
	{"replicationLag", false, true, func(d DatabaseStatus) any { return d.Lag }},
	{"shardTxnLag", true, true, null},
	{"constituents", false, true, func(d DatabaseStatus) any { return textList(d.Constituents) }},
	{"graphShards", true, true, func(d DatabaseStatus) any {
		if d.Type != "standard" {
			return nil
		}
		return []any{d.Name}
	}},
	{"propertyShards", true, true, func(d DatabaseStatus) any {
		if d.Type != "standard" {
			return nil
		}
		return []any{}
	}},
	{"defaultLanguage", false, true, func(d DatabaseStatus) any {
		if d.DefaultLanguage == "" {
			return "CYPHER 5"
		}
		return d.DefaultLanguage
	}},
	{"options", false, true, func(d DatabaseStatus) any {
		if d.Options == nil {
			return map[string]any{}
		}
		return d.Options
	}},
}

func null(DatabaseStatus) any { return nil }

// requestedCount is null without a cluster.
func requestedCount(d DatabaseStatus, count int) any {
	if d.RequestedPrimaries == 0 {
		return nil
	}
	return int64(count)
}

func textList(values []string) []any {
	list := make([]any, len(values))
	for i, value := range values {
		list[i] = value
	}
	return list
}

func timeOrNull(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return cypher.NewDateTimeValue(at.UTC().Truncate(time.Millisecond))
}

// DatabaseTable returns the rows of a SHOW DATABASE command with all the
// columns that YIELD can use in a version of Cypher.
func DatabaseTable(statuses []DatabaseStatus, command cypher.ShowDatabasesCommand, version string) *cypher.Result {
	table := &cypher.Result{}
	cypher25 := strings.HasPrefix(strings.TrimSpace(version), "25")
	for _, column := range databaseColumns {
		// The Cypher 5 of Neo4j 5.26 does not have it.
		if column.name == "defaultLanguage" && !cypher25 && !namesColumn(command.Yield) {
			continue
		}
		if column.cypher25 && !cypher25 || command.Scope != "" && !column.scoped {
			continue
		}
		table.Columns = append(table.Columns, column.name)
	}
	for _, status := range statuses {
		row := make([]any, 0, len(table.Columns))
		for _, column := range databaseColumns {
			if slices.Contains(table.Columns, column.name) {
				row = append(row, column.value(status))
			}
		}
		table.Rows = append(table.Rows, row)
		table.RawRows = append(table.RawRows, row)
	}
	return table
}

func namesColumn(yield string) bool { return !strings.HasPrefix(strings.TrimSpace(yield), "*") }

// SelectDatabases keeps the databases that a SHOW DATABASE command names.
func SelectDatabases(statuses []DatabaseStatus, command cypher.ShowDatabasesCommand, params cypher.Params) ([]DatabaseStatus, error) {
	name, named, err := command.DatabaseName(params)
	if err != nil {
		return nil, err
	}
	var selected []DatabaseStatus
	for _, status := range statuses {
		switch {
		case command.Scope == "DEFAULT" && !status.Default, command.Scope == "HOME" && !status.Home:
		case named && !strings.EqualFold(status.Name, name) && !slices.ContainsFunc(status.Aliases, func(alias string) bool { return strings.EqualFold(alias, name) }):
		default:
			selected = append(selected, status)
		}
	}
	return selected, nil
}
