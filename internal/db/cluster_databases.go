package db

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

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
	if m.knownNameLocked(name) {
		return fmt.Errorf("database %q already exists", name)
	}
	if err := m.checkAmbiguousNameLocked(name, false); err != nil {
		return err
	}
	return m.changeClusterLocked(func() error {
		next := cloneTopology(m.topology)
		if err := next.createDatabase(name, c.Primaries, c.Secondaries, m.cluster.isLive); err != nil {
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

func (t *topologyCatalog) createDatabase(name string, primaries, secondaries int, live func(server string) bool) error {
	if err := checkCopies("create", primaries, secondaries); err != nil {
		return err
	}
	database := &ClusterDatabase{ID: newCopyID(), Primaries: primaries, Secondaries: secondaries}
	roles, err := t.allocate(name, nil, primaries, secondaries, live)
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
		roles, err := t.allocate(name, database.Members, primaries, secondaries, m.cluster.isLive)
		if err != nil {
			return err
		}
		database.Primaries, database.Secondaries = primaries, secondaries
		database.setRoles(roles)
		return nil
	})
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
// that is possible, and new ones go to the servers that have the fewest.
func (t *topologyCatalog) allocate(name string, current []ClusterMember, primaries, secondaries int, live func(server string) bool) ([]copyRole, error) {
	load := map[string]int{}
	for _, database := range t.Databases {
		for _, member := range database.Members {
			load[member.Server]++
		}
	}
	var roles []copyRole
	for _, primary := range []bool{true, false} {
		mode, wanted := "PRIMARY", primaries
		if !primary {
			mode, wanted = "SECONDARY", secondaries
		}
		servers := slices.DeleteFunc(slices.Clone(t.Servers), func(s ManagedServer) bool {
			holds := slices.ContainsFunc(current, func(m ClusterMember) bool { return m.Server == s.ID })
			return slices.ContainsFunc(roles, func(r copyRole) bool { return r.server == s.ID }) ||
				s.ModeConstraint != "NONE" && s.ModeConstraint != mode || !replicaDatabaseAllowed(s, name) ||
				!holds && (s.State != "Enabled" || !live(s.ID)) || holds && s.State == "Deallocating"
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
			case s.ModeConstraint == mode: // the others can have the other role
				return 3
			}
			return 4
		}
		slices.SortFunc(servers, func(a, b ManagedServer) int {
			return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(load[a.ID], load[b.ID]), cmp.Compare(a.ID, b.ID))
		})
		if len(servers) < wanted {
			return nil, topologyError(gqlstatus.New("51N57", fmt.Sprintf(
				"Database '%s' needs %d servers that can have a %s, and there are %d.", name, wanted, map[bool]string{true: "primary", false: "secondary"}[primary], len(servers))))
		}
		for _, server := range servers[:wanted] {
			roles = append(roles, copyRole{server.ID, primary})
		}
	}
	return roles, nil
}

// dropInClusterLocked removes a database and what the catalogs say about it.
// The servers see this and remove their copies.
func (m *Manager) dropInClusterLocked(name string, aliases, compositeAliases []string) error {
	return m.changeClusterLocked(func() error {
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
	})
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
			_ = next.createDatabase(name, primaries, secondaries, m.cluster.isLive) // without enough servers, it gets fewer copies
		}
	}
	if language := cypher.DefaultLanguage(); language != "" {
		return m.changeClusterLocked(func() error {
			m.defaultLanguages[name] = "CYPHER " + language
			if err := saveCatalog(m.catalogs, defaultLanguagesCatalog, m.defaultLanguages); err != nil {
				return err
			}
			return m.saveTopologyLocked(next)
		})
	}
	return m.saveTopologyLocked(next)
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
				database.Formed = true
			}
		}
		return nil
	})
}
