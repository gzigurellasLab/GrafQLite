package db

import (
	"encoding/json"
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Manager owns a collection of named durable databases under one directory.
// Each database remains an ordinary DB, so existing embedded users can keep
// using Open while Bolt deployments can route sessions by database name.
type Manager struct {
	root        string
	mu          sync.RWMutex
	dbs         map[string]*DB
	defaultName string
	aliases     map[string]string
}

// OpenManager opens every database directory below root and ensures that the
// default gql database exists. Database names are directory names and are
// deliberately restricted to portable, single-component identifiers.
func OpenManager(root string) (*Manager, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("database manager root must not be empty")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	aliases := make(map[string]string)
	if data, err := os.ReadFile(filepath.Join(root, "aliases.json")); err == nil {
		if err := json.Unmarshal(data, &aliases); err != nil {
			return nil, fmt.Errorf("load database aliases: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	m := &Manager{root: root, dbs: make(map[string]*DB), defaultName: "gql", aliases: aliases}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if err := validateDatabaseName(entry.Name()); err != nil {
			continue
		}
		d, err := Open(filepath.Join(root, entry.Name()))
		if err != nil {
			_ = m.Close()
			return nil, fmt.Errorf("open database %q: %w", entry.Name(), err)
		}
		m.dbs[entry.Name()] = d
	}
	if _, ok := m.dbs[m.defaultName]; !ok {
		d, err := Open(filepath.Join(root, m.defaultName))
		if err != nil {
			_ = m.Close()
			return nil, err
		}
		m.dbs[m.defaultName] = d
	}
	return m, nil
}

func validateDatabaseName(name string) error {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return fmt.Errorf("invalid database name %q", name)
	}
	return nil
}

// Root returns the manager's database directory.
func (m *Manager) Root() string { return m.root }

// Names returns all database names in stable order.
func (m *Manager) Names() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.dbs))
	for name := range m.dbs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// DefaultName returns the database selected when a Bolt session omits db.
func (m *Manager) DefaultName() string { return m.defaultName }

// Get resolves a database name. An empty name resolves to the configured default.
func (m *Manager) Get(name string) (*DB, error) {
	if strings.TrimSpace(name) == "" {
		name = m.defaultName
	}
	m.mu.RLock()
	if target, ok := m.aliases[name]; ok {
		name = target
	}
	d := m.dbs[name]
	m.mu.RUnlock()
	if d == nil {
		return nil, fmt.Errorf("database %q does not exist", name)
	}
	return d, nil
}

// CreateAlias adds a persistent routing alias for an existing database.
func (m *Manager) CreateAlias(alias, target string) error {
	if err := validateDatabaseName(alias); err != nil {
		return err
	}
	if err := validateDatabaseName(target); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.dbs[target]; !ok {
		return fmt.Errorf("database %q does not exist", target)
	}
	if _, ok := m.dbs[alias]; ok {
		return fmt.Errorf("database alias %q conflicts with a database", alias)
	}
	if existing, ok := m.aliases[alias]; ok {
		if existing == target {
			return nil
		}
		return fmt.Errorf("database alias %q already exists", alias)
	}
	next := make(map[string]string, len(m.aliases)+1)
	for k, v := range m.aliases {
		next[k] = v
	}
	next[alias] = target
	if err := persistAliases(filepath.Join(m.root, "aliases.json"), next); err != nil {
		return err
	}
	m.aliases = next
	return nil
}

// DropAlias removes a persistent database routing alias.
func (m *Manager) DropAlias(alias string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.aliases[alias]; !ok {
		return fmt.Errorf("database alias %q does not exist", alias)
	}
	next := make(map[string]string, len(m.aliases)-1)
	for k, v := range m.aliases {
		if k != alias {
			next[k] = v
		}
	}
	if err := persistAliases(filepath.Join(m.root, "aliases.json"), next); err != nil {
		return err
	}
	m.aliases = next
	return nil
}

// SetAccess changes the access mode of a named database. Aliases are not
// accepted here: Neo4j administration targets the database name itself.
func (m *Manager) SetAccess(name string, readOnly bool) error {
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	m.mu.RLock()
	d := m.dbs[name]
	m.mu.RUnlock()
	if d == nil {
		return fmt.Errorf("database %q does not exist", name)
	}
	return d.SetReadOnly(readOnly)
}

// Create creates and opens a named database. It is safe to call concurrently
// with Get and with other Create calls.
func (m *Manager) Create(name string) error {
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.dbs[name]; ok {
		return fmt.Errorf("database %q already exists", name)
	}
	d, err := Open(filepath.Join(m.root, name))
	if err != nil {
		return err
	}
	m.dbs[name] = d
	return nil
}

// Drop closes and removes a named database from the active catalog. The
// directory is moved aside instead of recursively deleted, so an operator can
// recover it manually if a drop was accidental.
func (m *Manager) Drop(name string) error {
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	if name == m.defaultName {
		return fmt.Errorf("cannot drop the default database %q", name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.dbs[name]
	if !ok {
		return fmt.Errorf("database %q does not exist", name)
	}
	if err := d.Close(); err != nil {
		return err
	}
	backup := filepath.Join(m.root, ".dropped-"+name+"-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.Rename(filepath.Join(m.root, name), backup); err != nil {
		return err
	}
	delete(m.dbs, name)
	for alias, target := range m.aliases {
		if target == name {
			delete(m.aliases, alias)
		}
	}
	if err := persistAliases(filepath.Join(m.root, "aliases.json"), m.aliases); err != nil {
		return err
	}
	return nil
}

// ShowDatabases returns Neo4j-shaped administrative rows for the active
// catalog. Status is deliberately derived from the open handle, not from a
// stale directory scan.
func (m *Manager) ShowDatabases() *cypher.Result {
	cols := []string{"name", "type", "aliases", "access", "address", "role", "writer", "requestedStatus", "currentStatus", "statusMessage", "default"}
	res := &cypher.Result{Columns: cols}
	m.mu.RLock()
	names := make([]string, 0, len(m.dbs))
	for name := range m.dbs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var aliases []any
		for alias, target := range m.aliases {
			if target == name {
				aliases = append(aliases, alias)
			}
		}
		sort.Slice(aliases, func(i, j int) bool { return aliases[i].(string) < aliases[j].(string) })
		access := "read-write"
		if m.dbs[name].ReadOnly() {
			access = "read-only"
		}
		row := []any{name, "standard", aliases, access, nil, "primary", true, "online", "online", "", name == m.defaultName}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	m.mu.RUnlock()
	return res
}

func persistAliases(path string, aliases map[string]string) error {
	data, err := json.MarshalIndent(aliases, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Close closes all managed databases.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var first error
	for name, d := range m.dbs {
		if err := d.Close(); err != nil && first == nil {
			first = fmt.Errorf("close database %q: %w", name, err)
		}
	}
	m.dbs = make(map[string]*DB)
	return first
}
