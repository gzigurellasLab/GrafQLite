package db

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

const (
	maximumPrimaries   = 11
	maximumSecondaries = 20
)

// changeClusterLocked lets a function change the catalogs in memory and on
// disk. Either all of it is done, on all servers, or nothing.
func (m *Manager) changeClusterLocked(change func() error) error {
	store := m.catalogs
	err := saveTogether(store, func(next schemaStore) error {
		m.catalogs = next
		defer func() { m.catalogs = store }()
		return change()
	})
	if err != nil {
		if failure := m.readCatalogsLocked(); failure != nil {
			return fmt.Errorf("%w; read the catalogs again: %w", err, failure)
		}
	}
	return err
}

// ClusterCreation describes a new database in a cluster.
type ClusterCreation struct {
	Name                   string
	Primaries, Secondaries int
	Language               string // such as "CYPHER 5", or "" for the default
	Options                map[string]any
	Seed                   Seed
	Replica                *ReplicaSource
	// Replace drops the database with this name before, and its aliases.
	Replace bool
}

// CreateInCluster puts a database into the catalogs. The servers that get a
// copy see this and create it.
func (m *Manager) CreateInCluster(c ClusterCreation) error {
	name := m.FoldName(c.Name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	replaced := c.Replace && m.topology.Databases[name] != nil
	if !replaced && m.knownNameLocked(name) {
		return fmt.Errorf("database %q already exists", name)
	}
	if !replaced {
		if err := m.checkAmbiguousNameLocked(name, false); err != nil {
			return err
		}
	}
	return m.changeClusterLocked(func() error {
		if replaced {
			aliases, compositeAliases := m.aliasesOfLocked(name)
			if err := m.removeFromClusterLocked(name, aliases, compositeAliases, false); err != nil {
				return err
			}
		}
		next := cloneTopology(m.topology)
		if err := next.createDatabase(name, c, m.cluster.isLive); err != nil {
			return err
		}
		if c.Language != "" {
			m.defaultLanguages[name] = c.Language
			if err := saveCatalog(m.catalogs, defaultLanguagesCatalog, m.defaultLanguages); err != nil {
				return err
			}
		}
		if len(c.Options) != 0 {
			m.databaseOptions[name] = maps.Clone(c.Options)
			if err := m.persistDatabaseOptionsLocked(m.databaseOptions); err != nil {
				return err
			}
		}
		return m.saveTopologyLocked(next)
	})
}

func (t *topologyCatalog) createDatabase(name string, c ClusterCreation, live func(server string) bool) error {
	if err := checkCopies("create", c.Primaries, c.Secondaries); err != nil {
		return err
	}
	database := &ClusterDatabase{ID: newCopyID(), Primaries: c.Primaries, Secondaries: c.Secondaries, Replica: c.Replica}
	if c.Seed != (Seed{}) {
		database.Seed = &c.Seed
	}
	var roles []copyRole
	var err error
	if c.Seed.Server != "" {
		roles, database.Seed.Server, err = t.allocateFrom(c.Seed.Server, name, c.Primaries, c.Secondaries, live)
	} else {
		roles, err = t.allocate(name, nil, c.Primaries, c.Secondaries, live)
	}
	if err != nil {
		return err
	}
	database.setRoles(roles)
	t.Databases[name] = database
	return nil
}

// checkCopies returns the error for a number of copies that no cluster can have.
func checkCopies(action string, primaries, secondaries int) error {
	if primaries < 1 || primaries > maximumPrimaries {
		return topologyError(gqlstatus.New("51N52", action, primaries, maximumPrimaries))
	}
	if secondaries < 0 || secondaries > maximumSecondaries {
		return topologyError(gqlstatus.New("51N53", action, secondaries, maximumSecondaries))
	}
	return nil
}

func topologyError(status *gqlstatus.Status) error {
	return NewCommandError(invalidArguments, status.Message, status)
}

// SetClusterTopology gives a database another number of copies.
func (m *Manager) SetClusterTopology(name string, primaries, secondaries int) error {
	name = m.CanonicalName(m.FoldName(name))
	if err := checkCopies("alter", primaries, secondaries); err != nil {
		return err
	}
	return m.changeTopology(func(t *topologyCatalog) error {
		database := t.Databases[name]
		if database == nil {
			return fmt.Errorf("database %q does not exist", name)
		}
		if primaries == 1 && database.Primaries > 1 {
			return topologyError(gqlstatus.New("51N57", "It is not possible to change from several primaries to a single one. Create the database again from a backup instead."))
		}
		return m.cluster.setCopies(t, name, primaries, secondaries)
	})
}

// setCopies chooses the servers for another number of copies.
func (c *clusterMember) setCopies(t *topologyCatalog, name string, primaries, secondaries int) error {
	database := t.Databases[name]
	roles, err := t.allocate(name, database.Members, primaries, secondaries, c.mayGet(database.ID))
	if err != nil {
		return err
	}
	database.Primaries, database.Secondaries = primaries, secondaries
	database.setRoles(roles)
	return nil
}

type copyRole struct {
	server  string
	primary bool
}

// setRoles changes the members. Those that stay keep their numbers.
func (d *ClusterDatabase) setRoles(roles []copyRole) {
	old := d.Members
	d.Members = nil
	for _, role := range roles {
		index := slices.IndexFunc(old, func(m ClusterMember) bool { return m.Server == role.server })
		if index < 0 {
			d.add(role.server, role.primary)
			continue
		}
		member := old[index]
		member.Primary = role.primary
		d.Members = append(d.Members, member)
	}
}

// allocate chooses the servers for a database. Copies stay where they are if
// that is possible, and new ones go to the servers that have the fewest of
// those that may get one.
func (t *topologyCatalog) allocate(name string, current []ClusterMember, primaries, secondaries int, mayGet func(server string) bool) ([]copyRole, error) {
	load := t.load()
	var roles []copyRole
	for _, primary := range []bool{true, false} {
		mode, wanted := modeName(primary), primaries
		if !primary {
			wanted = secondaries
		}
		servers := slices.DeleteFunc(slices.Clone(t.Servers), func(s ManagedServer) bool {
			holds := slices.ContainsFunc(current, func(m ClusterMember) bool { return m.Server == s.ID })
			return slices.ContainsFunc(roles, func(r copyRole) bool { return r.server == s.ID }) ||
				!mayHost(s, name, primary) ||
				!holds && (s.State != "Enabled" || !mayGet(s.ID)) || holds && s.State == "Deallocating"
		})
		rank := func(s ManagedServer) int {
			index := slices.IndexFunc(current, func(m ClusterMember) bool { return m.Server == s.ID })
			switch {
			case index >= 0 && current[index].Primary == primary && s.State == "Enabled":
				return 0
			case index >= 0 && current[index].Primary == primary:
				return 1
			case index >= 0:
				return 2
			case strings.EqualFold(s.ModeConstraint, mode): // the others can have the other role
				return 3
			}
			return 4
		}
		slices.SortFunc(servers, func(a, b ManagedServer) int {
			return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(load[a.ID], load[b.ID]), cmp.Compare(a.ID, b.ID))
		})
		if len(servers) < wanted {
			return nil, topologyError(gqlstatus.New("51N57", fmt.Sprintf(
				"Database '%s' needs %d servers that can have a %s, and there are %d.", name, wanted, mode, len(servers))))
		}
		for _, server := range servers[:wanted] {
			roles = append(roles, copyRole{server.ID, primary})
		}
	}
	return roles, nil
}

// dropInClusterLocked removes a database and what the catalogs say about it.
// The servers see this and remove their copies, after a dump if that is wanted.
func (m *Manager) dropInClusterLocked(name string, aliases, compositeAliases []string, dump bool) error {
	return m.changeClusterLocked(func() error { return m.removeFromClusterLocked(name, aliases, compositeAliases, dump) })
}

func (m *Manager) removeFromClusterLocked(name string, aliases, compositeAliases []string, dump bool) error {
	for _, alias := range aliases {
		delete(m.aliases, alias)
	}
	for _, alias := range compositeAliases {
		delete(m.compositeAliases, alias)
		delete(m.compositeAliasProperties, alias)
	}
	delete(m.offline, name)
	delete(m.quarantined, name)
	delete(m.databaseOptions, name)
	delete(m.defaultLanguages, name)
	next := cloneTopology(m.topology)
	if dump {
		if next.Dumps == nil {
			next.Dumps = map[string]string{}
		}
		next.Dumps[next.Databases[name].ID] = name
	}
	delete(next.Databases, name)
	delete(next.AccessModes, name)
	for _, save := range []func() error{
		func() error { return saveCatalog(m.catalogs, aliasesCatalog, m.aliases) },
		m.persistCompositesLocked, m.persistOfflineLocked,
		func() error { return saveCatalog(m.catalogs, quarantineCatalog, m.quarantined) },
		func() error { return m.persistDatabaseOptionsLocked(m.databaseOptions) },
		func() error { return saveCatalog(m.catalogs, defaultLanguagesCatalog, m.defaultLanguages) },
		func() error { return m.saveTopologyLocked(next) },
	} {
		if err := save(); err != nil {
			return err
		}
	}
	return nil
}

// DumpCopy writes the copy of a dropped database on this server to an archive.
func (m *Manager) DumpCopy(id, name string) error {
	if _, err := os.Stat(m.copyPath(id)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	database, err := OpenSingleFile(m.copyPath(id))
	if err != nil {
		return fmt.Errorf("dump database %q before drop: %w", name, err)
	}
	return errors.Join(m.writeDump(name, database), database.Close())
}

// ClusterDumps returns the names of the dropped databases of which servers can
// still have to write a dump, by the IDs of the copies.
func (m *Manager) ClusterDumps() map[string]string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return maps.Clone(m.topology.Dumps)
}

// ForgetDumps ends what DROP DATABASE ... DUMP DATA began, once every server
// has done it.
func (m *Manager) ForgetDumps(ids []string) error {
	return m.changeTopology(func(t *topologyCatalog) error {
		for _, id := range ids {
			delete(t.Dumps, id)
		}
		return nil
	})
}

// ServerProgress tells whether a server has done what the catalogs want for a
// database.
type ServerProgress struct {
	Server, Address string
	Copy            bool // it has one, or has to get one
	Done            bool
	Live            bool
}

// ClusterProgress returns the progress of every server with a database, which
// it finds by the ID of its copies.
func (m *Manager) ClusterProgress(id string) []ServerProgress {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var wanted ClusterDatabase // without members for a dropped database
	stopped, capture := false, "OFF"
	for name, database := range m.topology.Databases {
		if database.ID == id {
			wanted, stopped, capture = *database, m.offline[name], m.captureModeLocked(name)
		}
	}
	var progress []ServerProgress
	for _, server := range m.topology.Servers {
		copy, member := wanted.On(server.ID)
		state, open := m.cluster.copyOn(server.ID, id)
		files := m.cluster.hasFiles(server.ID, id)
		one := ServerProgress{Server: server.ID, Address: server.Address, Copy: member || files, Live: m.cluster.isLive(server.ID)}
		switch {
		case member && !stopped:
			one.Done = state.Online && state.Failure == "" && state.Votes == copy.Primary &&
				(cmp.Or(state.Capture, "OFF") == capture || wanted.Replica != nil)
		case member:
			one.Done = !open && one.Live
		default:
			one.Done = !files && one.Live
		}
		progress = append(progress, one)
	}
	return progress
}

// CopiesOf returns the ID of the copies of a database, or "".
func (m *Manager) CopiesOf(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if database := m.topology.Databases[m.resolveNameLocked(name)]; database != nil {
		return database.ID
	}
	return ""
}

func (m *Manager) setAccessInCluster(name string, readOnly bool) error {
	return m.changeAccess(func(t *topologyCatalog) error {
		if t.Databases[name] == nil {
			return fmt.Errorf("database %q does not exist", name)
		}
		if t.Databases[name].Replica != nil {
			return nil // it stays read-only
		}
		if t.AccessModes == nil {
			t.AccessModes = map[string]bool{}
		}
		t.AccessModes[name] = readOnly
		return nil
	})
}

// changeAccess is changeTopology for who may write to a database.
func (m *Manager) changeAccess(change func(t *topologyCatalog) error) error {
	if err := m.changeTopology(change); err != nil {
		return err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	m.applyClusterOptionsLocked()
	return nil
}

// setOptionInCluster changes an option, or removes it for nil. The server that
// takes the writes of the database applies it.
func (m *Manager) setOptionInCluster(name, option string, value any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.topology.Databases[name] == nil {
		return fmt.Errorf("database %q does not exist", name)
	}
	if m.topology.Databases[name].Replica != nil {
		return fmt.Errorf("the option '%s' of '%s' cannot be changed, as it is a replica of a database in another cluster", option, name)
	}
	return m.changeClusterLocked(func() error {
		if m.databaseOptions[name] == nil {
			m.databaseOptions[name] = map[string]any{}
		}
		if m.databaseOptions[name][option] = value; value == nil {
			delete(m.databaseOptions, name) // there is only one
		}
		return m.persistDatabaseOptionsLocked(m.databaseOptions)
	})
}

// captureModeLocked returns how a database has to capture its changes.
func (m *Manager) captureModeLocked(name string) string {
	mode, _ := m.databaseOptions[name]["txLogEnrichment"].(string)
	return cmp.Or(mode, "OFF")
}

// ApplyOptions gives a database on the server that takes its writes the options
// of the catalogs.
func (m *Manager) ApplyOptions(name string, database *DB) error {
	m.mu.RLock()
	mode := m.captureModeLocked(name)
	m.mu.RUnlock()
	if database.ReadOnly() || database.ChangeCaptureMode() == mode {
		return nil
	}
	return database.SetChangeCaptureMode(mode)
}

// setStoppedInCluster starts or stops a database on all servers.
func (m *Manager) setStoppedInCluster(name string, stopped bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.topology.Databases[name] == nil {
		return fmt.Errorf("database %q does not exist", name)
	}
	if m.offline[name] == stopped {
		return nil
	}
	return m.changeClusterLocked(func() error {
		if delete(m.offline, name); stopped {
			m.offline[name] = true
		}
		return m.persistOfflineLocked()
	})
}

// BeginCluster makes the cluster ready for use: it creates the default database
// on up to as many servers as the defaults say.
func (m *Manager) BeginCluster() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.topology.Begun {
		return nil
	}
	next := cloneTopology(m.topology)
	next.Begun = true
	name := m.defaultName
	for primaries := next.DefaultPrimariesCount; primaries > 0 && next.Databases[name] == nil; primaries-- {
		for secondaries := next.DefaultSecondariesCount; secondaries >= 0 && next.Databases[name] == nil; secondaries-- {
			_ = next.createDatabase(name, ClusterCreation{Primaries: primaries, Secondaries: secondaries}, m.cluster.isLive) // without enough servers, it gets fewer copies
		}
	}
	return m.changeClusterLocked(func() error {
		if name != cypher.DefaultDatabaseName {
			if err := persistDefaultName(m.catalogs, name, false); err != nil {
				return err
			}
		}
		if language := cypher.DefaultLanguage(); language != "" {
			m.defaultLanguages[name] = "CYPHER " + language
			if err := saveCatalog(m.catalogs, defaultLanguagesCatalog, m.defaultLanguages); err != nil {
				return err
			}
		}
		return m.saveTopologyLocked(next)
	})
}

// HasBegun tells whether BeginCluster was called.
func (m *Manager) HasBegun() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.topology.Begun
}

// NoteFormed notes that the first copy of a database exists. Only then can it
// be used, as the server would create it again otherwise.
func (m *Manager) NoteFormed(ids []string) error {
	return m.changeTopology(func(t *topologyCatalog) error {
		for _, database := range t.Databases {
			if slices.Contains(ids, database.ID) {
				database.Formed, database.Seed = true, nil
			}
		}
		return nil
	})
}
