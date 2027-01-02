package db

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// Recreation is what dbms.recreateDatabase has to do. The database keeps its
// name, privileges, options, and aliases.
type Recreation struct {
	Clear bool // it becomes empty
	Seed  Seed // the archive, if any
	// FromServers takes the newest copy of the database on the servers, or on
	// any that can be used if there are none. In the latter case, an archive
	// replaces copies that are lost.
	FromServers            bool
	Servers                []string
	Primaries, Secondaries int // as before if there are 0 primaries
	Replica                *ReplicaSource
}

// readRecreation reads the options of the procedure and the name of a database,
// which can be an alias.
func (m *Manager) readRecreation(database string, options map[string]any) (string, error) {
	name, _, err := m.recreationOf(database, options)
	return name, err
}

func (m *Manager) recreationOf(database string, options map[string]any) (name string, r Recreation, err error) {
	failed := func(format string, args ...any) (string, Recreation, error) {
		return "", r, fmt.Errorf("Could not recreate database '%s'. "+format, append([]any{database}, args...)...)
	}
	name = m.CanonicalName(m.FoldName(database))
	switch {
	case strings.EqualFold(name, "system"):
		return failed("The system database cannot be recreated.")
	case m.isComposite(name):
		return failed("It is a composite database.")
	case !m.Exists(name):
		return "", r, fmt.Errorf("An unexpected error has occurred: Failed to recreate the specified database '%s': No database exists with that name or alias.", database)
	}
	replica, err := m.replicaToRecreate(name, options)
	if err != nil {
		return failed("%w", err)
	}
	r.Replica = replica
	for _, option := range slices.Sorted(maps.Keys(options)) {
		value := options[option]
		switch option {
		case "clearData":
			clearData, isFlag := value.(bool)
			if !isFlag {
				return failed("The option 'clearData' must be true or false.")
			}
			r.Clear = clearData
		case "seedURI":
			uri, _ := value.(string)
			if r.Seed, err = ReadSeed(uri, "", "", ""); err != nil {
				return failed("%w.", err)
			}
		case "replicaConfig": // is read already
		case "seedingServers":
			list, isList := value.([]any)
			if !isList {
				return failed("The option 'seedingServers' must be a list of servers.")
			}
			r.FromServers = true
			for _, one := range list {
				server, _ := one.(string)
				r.Servers = append(r.Servers, server)
			}
		case "primaries", "secondaries":
			number, isNumber := value.(int64)
			if !isNumber {
				return failed("The option '%s' must be a whole number.", option)
			}
			primaries, secondaries := 1, int(number)
			if option == "primaries" {
				primaries, secondaries = int(number), 0
				r.Primaries = primaries
			} else {
				r.Secondaries = secondaries
			}
			if err := checkCopies("recreate", primaries, secondaries); err != nil {
				return "", r, err
			}
		case "storeFormat": // there is one format here
			format, _ := value.(string)
			if !slices.Contains([]string{"aligned", "standard", "high_limit", "block"}, strings.ToLower(format)) {
				return failed("The option 'storeFormat' must be 'aligned', 'standard', 'high_limit' or 'block'.")
			}
		default:
			return failed("The option '%s' is unknown.", option)
		}
	}
	_, format := options["storeFormat"]
	_, secondaries := options["secondaries"]
	switch {
	case r.Replica != nil:
		r.Seed.Upstream = r.Seed.URI == ""
	case !r.Clear && !r.FromServers && r.Seed.URI == "":
		return "", r, fmt.Errorf("An unexpected error has occurred: Could not recreate database '%s'. OPTIONS specify 'existingData' expecting 'seedingServers' and/or 'seedURI' to be present.", database)
	case r.Clear && (r.FromServers || r.Seed.URI != ""):
		return failed("The option 'clearData' excludes 'seedURI' and 'seedingServers'.")
	case len(r.Servers) != 0 && r.Seed.URI != "":
		return failed("The option 'seedingServers' must be empty if there is a 'seedURI'.")
	case format && !r.Clear:
		return failed("The option 'storeFormat' needs 'clearData'.")
	case secondaries && r.Primaries == 0:
		return failed("The option 'secondaries' needs 'primaries'.")
	}
	return name, r, nil
}

// Recreate gives a database another content and starts it.
func (m *Manager) Recreate(database string, options map[string]any) error {
	name, r, err := m.recreationOf(database, options)
	if err != nil {
		return err
	}
	if m.InCluster() {
		return m.recreateInCluster(name, r)
	}
	available, err := m.checkLocalRecreation(name, r)
	if err != nil {
		return err
	}
	if available {
		return m.Start(name)
	}
	archive := ""
	if !r.Clear {
		path, remove, err := m.FetchArchive(context.Background(), name, r.Seed)
		if err != nil {
			return fmt.Errorf("Could not recreate database '%s': %w", database, err)
		}
		defer remove()
		archive = path
	}
	if err := m.replaceDatabase(name, archive, nativeDatabaseRecreateFileOps()); err != nil {
		return fmt.Errorf("Could not recreate database '%s': %w", database, err)
	}
	return nil
}

// checkLocalRecreation checks the servers and the topology for a server alone.
// It tells whether the database keeps its content.
func (m *Manager) checkLocalRecreation(name string, r Recreation) (available bool, err error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, one := range []struct {
		wanted, possible int
		mode             string
	}{{r.Primaries, 1, "primary"}, {r.Secondaries, 0, "secondary"}} {
		if one.wanted > one.possible {
			return false, topologyError(gqlstatus.New("51N57", fmt.Sprintf(
				"Database '%s' needs %d servers that can have a %s, and there are %d.", name, one.wanted, one.mode, one.possible)))
		}
	}
	if !r.FromServers {
		return false, nil
	}
	for _, selector := range r.Servers {
		index := findManagedServer(m.topology, selector)
		if index < 0 {
			return false, fmt.Errorf("Could not recreate database '%s'. Server '%s' does not exist.", name, selector)
		}
		if !m.topology.Servers[index].Local {
			return false, fmt.Errorf("Could not recreate database '%s'. Server '%s' has no copy of it.", name, selector)
		}
	}
	if len(r.Servers) > 1 {
		return false, tooManySeeders(len(r.Servers), 1)
	}
	_, failed := m.failed[name]
	if failed && r.Seed.URI == "" {
		return false, fmt.Errorf("Could not recreate database '%s'. No server has a copy of it that can be used.", name)
	}
	return !failed, nil
}

// tooManySeeders is the error for more servers than the database gets copies.
func tooManySeeders(servers, copies int) error {
	return topologyError(gqlstatus.New("51N56", "available", servers, "total", cmp.Or(copies, 1)))
}
