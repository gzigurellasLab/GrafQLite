package db

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Manager owns named databases under a catalog root. Newly managed databases
// are native single-file .gqlite stores; legacy directory-backed stores remain
// readable in place for backwards compatibility.
type Manager struct {
	root                     string
	mu                       sync.RWMutex
	replicaMu                sync.Mutex
	dbs                      map[string]*DB
	defaultName              string
	aliases                  map[string]string
	remoteAliases            map[string]remoteAlias
	composites               map[string]bool
	compositeRoots           map[string]*DB // see Session
	stoppedComposites        map[string]bool
	compositeAliases         map[string]string
	compositeAliasProperties map[string]map[string]any
	offline                  map[string]bool
	failed                   map[string]error // those in offline that could not be opened
	quarantined              map[string]quarantine
	defaultLanguages         map[string]string
	databaseOptions          map[string]map[string]any
	lifecycleStatuses        map[string]DatabaseLifecycleStatus
	topology                 topologyCatalog
}

type databaseRecreateQueue struct {
	names []string
}

type databasePromotionRequest struct {
	database string
	options  map[string]any
}

type databasePromotionQueue struct {
	requests []databasePromotionRequest
}

func (q *databasePromotionQueue) schedule(name string, options map[string]any) error {
	copyOptions := make(map[string]any, len(options))
	for key, value := range options {
		copyOptions[key] = value
	}
	q.requests = append(q.requests, databasePromotionRequest{database: name, options: copyOptions})
	return nil
}

type databaseRecreateFileOps struct {
	createTemp    func(string, string) (*os.File, error)
	remove        func(string) error
	rename        func(string, string) error
	open          func(string) (*DB, error)
	openSingle    func(string) (*DB, error)
	syncDirectory func(string) error
}

func nativeDatabaseRecreateFileOps() databaseRecreateFileOps {
	return databaseRecreateFileOps{
		createTemp: os.CreateTemp, remove: os.Remove, rename: os.Rename,
		open: Open, openSingle: OpenSingleFile, syncDirectory: syncManagedDirectory,
	}
}

func (q *databaseRecreateQueue) schedule(name string) error {
	q.names = append(q.names, name)
	return nil
}

// OpenManager opens legacy database directories and native single-file stores
// below root, then ensures that the default database exists.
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
	remoteAliases, err := loadRemoteAliases(root)
	if err != nil {
		return nil, fmt.Errorf("load remote database aliases: %w", err)
	}
	composites := make(map[string]bool)
	compositeAliases := make(map[string]string)
	compositeAliasProperties := make(map[string]map[string]any)
	var stoppedComposites map[string]bool
	if data, err := os.ReadFile(filepath.Join(root, "composites.json")); err == nil {
		var catalog struct {
			Databases  map[string]bool           `json:"databases"`
			Aliases    map[string]string         `json:"aliases"`
			Properties map[string]map[string]any `json:"aliasProperties"`
			Stopped    map[string]bool           `json:"stopped"`
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&catalog); err != nil {
			return nil, fmt.Errorf("load composite database catalog: %w", err)
		}
		stoppedComposites = catalog.Stopped
		if catalog.Databases != nil {
			composites = catalog.Databases
		}
		if catalog.Aliases != nil {
			compositeAliases = catalog.Aliases
		}
		if catalog.Properties != nil {
			compositeAliasProperties = catalog.Properties
			for alias, properties := range compositeAliasProperties {
				compositeAliasProperties[alias] = normalizeAliasProperties(properties)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	offline := make(map[string]bool)
	if data, err := os.ReadFile(filepath.Join(root, "offline.json")); err == nil {
		if err := json.Unmarshal(data, &offline); err != nil {
			return nil, fmt.Errorf("load database status catalog: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	var defaultName string
	defaultAbsent := false
	if data, err := os.ReadFile(filepath.Join(root, "default-database.json")); err == nil {
		var catalog struct {
			Version  int    `json:"version"`
			Database string `json:"database"`
			Absent   bool   `json:"absent"`
		}
		if err := json.Unmarshal(data, &catalog); err != nil {
			return nil, fmt.Errorf("load default database catalog: %w", err)
		}
		if catalog.Version != 1 || validateAliasName(catalog.Database) != nil {
			return nil, fmt.Errorf("invalid default database catalog")
		}
		defaultName, defaultAbsent = catalog.Database, catalog.Absent
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("load default database catalog: %w", err)
	}
	defaultLanguages := make(map[string]string)
	if data, err := os.ReadFile(filepath.Join(root, "default-languages.json")); err == nil {
		if err := json.Unmarshal(data, &defaultLanguages); err != nil {
			return nil, fmt.Errorf("load database default languages: %w", err)
		}
		for name, language := range defaultLanguages {
			if err := validateDatabaseName(name); err != nil || (language != "CYPHER 5" && language != "CYPHER 25") {
				return nil, fmt.Errorf("invalid database default language entry %q=%q", name, language)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	databaseOptions := make(map[string]map[string]any)
	if data, err := os.ReadFile(filepath.Join(root, "database-options.json")); err == nil {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&databaseOptions); err != nil {
			return nil, fmt.Errorf("load database options: %w", err)
		}
		for name, options := range databaseOptions {
			if err := validateDatabaseName(name); err != nil {
				return nil, fmt.Errorf("invalid database options entry %q: %w", name, err)
			}
			for option, value := range options {
				if err := validateDatabaseOption(option, value); err != nil {
					return nil, fmt.Errorf("invalid database option %q for %q: %w", option, name, err)
				}
				delete(options, option)
				options["txLogEnrichment"] = strings.ToUpper(strings.TrimSpace(value.(string)))
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	lifecycleStatuses, err := loadDatabaseLifecycleStatuses(root)
	if err != nil {
		return nil, err
	}
	m := &Manager{root: root, dbs: make(map[string]*DB), defaultName: defaultName, aliases: aliases, remoteAliases: remoteAliases, composites: composites, stoppedComposites: stoppedComposites, compositeAliases: compositeAliases, compositeAliasProperties: compositeAliasProperties, offline: offline, failed: map[string]error{}, defaultLanguages: defaultLanguages, databaseOptions: databaseOptions, lifecycleStatuses: lifecycleStatuses}
	if err := m.loadQuarantine(); err != nil {
		return nil, err
	}
	for name := range remoteAliases {
		if _, conflict := compositeAliases[name]; conflict {
			return nil, fmt.Errorf("remote alias %q conflicts with a local composite alias", name)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	known := make(map[string]string)
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		// The manager owns this directory for backup archives, not for a DB.
		if entry.Name() == "dumps" {
			continue
		}
		if err := validateDatabaseName(entry.Name()); err != nil {
			continue
		}
		known[entry.Name()] = filepath.Join(root, entry.Name())
	}
	nativeDirectory := filepath.Join(root, ".databases")
	nativeEntries, err := os.ReadDir(nativeDirectory)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read managed single-file databases: %w", err)
	}
	for _, entry := range nativeEntries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".gqlite") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".gqlite")
		if err := validateDatabaseName(name); err != nil {
			continue
		}
		if previous, exists := known[name]; exists {
			return nil, fmt.Errorf("database %q exists in both legacy location %q and native single-file location %q", name, previous, filepath.Join(nativeDirectory, entry.Name()))
		}
		known[name] = filepath.Join(nativeDirectory, entry.Name())
	}
	if m.defaultName == "" {
		if m.defaultName, err = firstDatabaseName(root, known, offline); err != nil {
			return nil, err
		}
	}
	for name, path := range known {
		if m.offline[name] {
			continue
		}
		if err := m.openDatabaseLocked(name, path); err != nil {
			_ = m.Close()
			return nil, fmt.Errorf("open database %q: %w", name, err)
		}
	}
	if _, ok := m.dbs[m.defaultName]; !ok && !m.offline[m.defaultName] && !defaultAbsent {
		d, err := Open(filepath.Join(nativeDirectory, m.defaultName+".gqlite"))
		if err != nil {
			_ = m.Close()
			return nil, err
		}
		d.databaseName = m.defaultName
		if err := applyStoredDatabaseOptions(d, databaseOptions[m.defaultName]); err != nil {
			_ = d.Close()
			_ = m.Close()
			return nil, fmt.Errorf("apply options for database %q: %w", m.defaultName, err)
		}
		m.dbs[m.defaultName] = d
		if language := cypher.DefaultLanguage(); language != "" {
			for _, name := range []string{m.defaultName, "system"} {
				if err := m.SetDefaultLanguage(name, "CYPHER "+language); err != nil {
					_ = m.Close()
					return nil, err
				}
			}
		}
	}
	for name := range m.remoteAliases {
		if _, exists := m.aliases[name]; exists {
			_ = m.Close()
			return nil, fmt.Errorf("remote alias %q conflicts with a local alias", name)
		}
		if _, exists := m.dbs[name]; exists {
			_ = m.Close()
			return nil, fmt.Errorf("remote alias %q conflicts with a database", name)
		}
		if m.composites[name] {
			_ = m.Close()
			return nil, fmt.Errorf("remote alias %q conflicts with a composite database", name)
		}
	}
	if err := m.loadTopology(); err != nil {
		_ = m.Close()
		return nil, err
	}
	if err := m.recoverTopologyMoveLocked(); err != nil {
		_ = m.Close()
		return nil, err
	}
	return m, nil
}

// managedDatabasePath returns the existing on-disk representation, preferring
// the legacy directory only when it is the sole representation. New databases
// always use the native single-file path.
func (m *Manager) managedDatabasePath(name string) (path string, exists bool, err error) {
	legacy := filepath.Join(m.root, name)
	native := filepath.Join(m.root, ".databases", name+".gqlite")
	legacyInfo, legacyErr := os.Stat(legacy)
	nativeInfo, nativeErr := os.Stat(native)
	legacyExists := legacyErr == nil
	nativeExists := nativeErr == nil
	if legacyErr != nil && !os.IsNotExist(legacyErr) {
		return "", false, legacyErr
	}
	if nativeErr != nil && !os.IsNotExist(nativeErr) {
		return "", false, nativeErr
	}
	if legacyExists && nativeExists {
		return "", false, fmt.Errorf("database %q exists in both legacy and native locations", name)
	}
	if legacyExists {
		if !legacyInfo.IsDir() {
			return "", false, fmt.Errorf("legacy database path %q is not a directory", legacy)
		}
		return legacy, true, nil
	}
	if nativeExists {
		if !nativeInfo.Mode().IsRegular() {
			return "", false, fmt.Errorf("native database path %q is not a regular file", native)
		}
		return native, true, nil
	}
	return native, false, nil
}

func validateDatabaseName(name string) error {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return fmt.Errorf("invalid database name %q", name)
	}
	return nil
}

// Root returns the manager's catalog root.
func (m *Manager) Root() string { return m.root }

// Names returns all database names in stable order.
func (m *Manager) Names() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.namesLocked()
}

func (m *Manager) namesLocked() []string {
	names := make([]string, 0, len(m.dbs)+len(m.offline))
	for name := range m.dbs {
		names = append(names, name)
	}
	for name := range m.offline {
		if _, ok := m.dbs[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// DefaultName returns the database selected when a Bolt session omits db.
func (m *Manager) DefaultName() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.defaultName
}

// firstDatabaseName names the default database of a root that does not record
// one. Version 0.1 recorded only a changed name, and its first name was "gql".
func firstDatabaseName(root string, known map[string]string, offline map[string]bool) (string, error) {
	const former = "gql"
	if known[former] != "" || offline[former] {
		return former, nil
	}
	return cypher.DefaultDatabaseName, persistDefaultName(root, cypher.DefaultDatabaseName, false)
}

// persistDefaultName records the default database. A start creates it if it is
// missing, unless it is absent because a user wants that.
func persistDefaultName(root, name string, absent bool) error {
	catalog, err := json.Marshal(struct {
		Version  int    `json:"version"`
		Database string `json:"database"`
		Absent   bool   `json:"absent,omitempty"`
	}{Version: 1, Database: name, Absent: absent})
	if err != nil {
		return err
	}
	return storage.ReplaceFile(filepath.Join(root, "default-database.json"), catalog)
}

// SetDefaultDatabase changes the default database. The name can be an alias, or
// the name of a database that does not exist yet.
func (m *Manager) SetDefaultDatabase(name string) (string, error) {
	name = m.FoldName(name)
	if err := validateAliasName(name); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case name == m.defaultName:
		return "Default database is already " + name, nil
	case name == "system":
		return "", fmt.Errorf("The system database cannot be the default database.")
	case m.composites[name]:
		return "", fmt.Errorf("The composite database '%s' cannot be the default database.", name)
	}
	isDatabase := m.dbs[name] != nil || m.offline[name]
	if err := persistDefaultName(m.root, name, !isDatabase); err != nil {
		return "", err
	}
	m.defaultName = name
	return "Default database changed to " + name, nil
}

// Get resolves a database name. An empty name resolves to the configured default.
func (m *Manager) Get(name string) (*DB, error) {
	m.mu.RLock()
	if strings.TrimSpace(name) == "" {
		name = m.defaultName
	}
	requested := name
	name = m.resolveNameLocked(name)
	d := m.dbs[name]
	err := m.checkStartedLocked(requested)
	m.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, &cypher.GraphNotFoundError{Name: requested}
	}
	return d, nil
}

// FoldName returns the stored spelling of a database or alias name. The case of
// letters does not matter, and new names are in lower case, as in Neo4j.
func (m *Manager) FoldName(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.foldNameLocked(name)
}

func (m *Manager) foldNameLocked(name string) string {
	lower := strings.ToLower(name)
	if m.knownNameLocked(name) {
		return name
	}
	if m.knownNameLocked(lower) {
		return lower
	}
	// Earlier versions kept the case of a new name.
	for _, known := range m.namesLocked() {
		if strings.EqualFold(known, name) {
			return known
		}
	}
	for known := range m.composites {
		if strings.EqualFold(known, name) {
			return known
		}
		// Only the first part of a new composite alias can exist.
		if at := len(known); at < len(name) && name[at] == '.' && strings.EqualFold(known, name[:at]) {
			lower = known + strings.ToLower(name[at:])
		}
	}
	for known := range m.aliases {
		if strings.EqualFold(known, name) {
			return known
		}
	}
	for known := range m.compositeAliases {
		if strings.EqualFold(known, name) {
			return known
		}
	}
	for known := range m.remoteAliases {
		if strings.EqualFold(known, name) {
			return known
		}
	}
	return lower
}

func (m *Manager) knownNameLocked(name string) bool {
	if m.dbs[name] != nil || m.offline[name] || m.composites[name] {
		return true
	}
	_, alias := m.aliases[name]
	_, compositeAlias := m.compositeAliases[name]
	_, remoteAlias := m.remoteAliases[name]
	return alias || compositeAlias || remoteAlias
}

// CanonicalName resolves a local alias to the name of its database. A remote
// alias keeps its name, because its database is not one of this manager.
func (m *Manager) CanonicalName(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.resolveNameLocked(name)
}

func (m *Manager) resolveNameLocked(name string) string {
	name = m.foldNameLocked(name)
	// The first database is "neo4j", or "gql" when version 0.1 created it. Each
	// name selects it as long as no other database has that name.
	if cypher.IsDefaultDatabaseName(name) && cypher.IsDefaultDatabaseName(m.defaultName) && !m.knownNameLocked(name) {
		return m.defaultName
	}
	if _, remote := m.remoteAliases[name]; remote {
		return name
	}
	if target, ok := m.aliases[name]; ok {
		return target
	}
	if target, ok := m.compositeAliases[name]; ok {
		return target
	}
	if m.compositeOfLocked(name) != "" {
		return m.compositeAliases[name]
	}
	return name
}

// compositeOfLocked returns the composite database that a name with dots names
// a constituent of. Without such a database the dots are part of the name.
func (m *Manager) compositeOfLocked(name string) string {
	for at := range len(name) {
		if name[at] == '.' && m.composites[name[:at]] {
			return name[:at]
		}
	}
	return ""
}

func validateAliasName(name string) error {
	if name == "" || strings.HasSuffix(name, ".") {
		return fmt.Errorf("invalid database alias name %q", name)
	}
	return nil
}

// checkAmbiguousNameLocked refuses a new database if a name could then mean a
// constituent of a composite database and something else.
func (m *Manager) checkAmbiguousNameLocked(name string, composite bool) error {
	other := m.compositeOfLocked(name)
	if composite && other == "" {
		names := m.namesLocked()
		for alias := range m.aliases {
			names = append(names, alias)
		}
		for alias := range m.remoteAliases {
			names = append(names, alias)
		}
		for known := range m.composites {
			names = append(names, known)
		}
		sort.Strings(names)
		for _, known := range names {
			if strings.HasPrefix(known, name+".") {
				other = known
				break
			}
		}
	}
	if other == "" {
		return nil
	}
	message := fmt.Sprintf("Cannot create database '%s' because another database '%s' exists with an ambiguous name.", name, other)
	return NewCommandError("Neo.ClientError.Database.ExistingDatabaseFound", message, gqlstatus.New("42001").Because("42N87", name, other))
}

// hasAliases refuses to drop a database that has aliases.
func hasAliases(object, name string, aliases []string) error {
	slices.Sort(aliases)
	message := fmt.Sprintf("Failed to delete the specified %s '%s': Database has one or more aliases. Drop the aliases '%s' before dropping the database.", object, name, strings.Join(aliases, "', '"))
	return NewCommandError("Neo.ClientError.Database.ExistingAliasFound", message, gqlstatus.New("42001").Because("42N82", name, strings.Join(aliases, ", ")))
}

// CreateComposite registers a local composite database. Its constituents are
// attached through local aliases and execute against their backing databases.
func (m *Manager) CreateComposite(name string) error {
	name = m.FoldName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.composites[name] {
		return nil
	}
	if _, ok := m.dbs[name]; ok {
		return fmt.Errorf("database %q already exists", name)
	}
	if _, ok := m.offline[name]; ok {
		return fmt.Errorf("database %q already exists", name)
	}
	if err := m.checkAmbiguousNameLocked(name, true); err != nil {
		return err
	}
	m.composites[name] = true
	if err := m.persistCompositesLocked(); err != nil {
		delete(m.composites, name)
		return err
	}
	if _, exists := m.defaultLanguages[name]; exists {
		nextLanguages := make(map[string]string, len(m.defaultLanguages)-1)
		for database, language := range m.defaultLanguages {
			if database != name {
				nextLanguages[database] = language
			}
		}
		data, err := json.MarshalIndent(nextLanguages, "", "  ")
		if err != nil {
			return err
		}
		if err := storage.ReplaceFile(filepath.Join(m.root, "default-languages.json"), data); err != nil {
			return err
		}
		m.defaultLanguages = nextLanguages
	}
	return nil
}

// DropComposite removes a composite catalog entry; aliases require cascade.
func (m *Manager) DropComposite(name string, cascade bool) error {
	name = m.FoldName(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.composites[name] {
		return fmt.Errorf("composite database %q does not exist", name)
	}
	var constituents []string
	for alias := range m.remoteAliases {
		if strings.HasPrefix(alias, name+".") {
			constituents = append(constituents, alias)
		}
	}
	for alias := range m.compositeAliases {
		if strings.HasPrefix(alias, name+".") {
			constituents = append(constituents, alias)
		}
	}
	if !cascade && len(constituents) > 0 {
		return hasAliases("composite database", name, constituents)
	}
	oldComposites, oldLocalAliases, oldAliasProperties, oldRemoteAliases := m.composites, m.compositeAliases, m.compositeAliasProperties, m.remoteAliases
	oldStopped := m.stoppedComposites
	m.stoppedComposites = maps.Clone(oldStopped)
	delete(m.stoppedComposites, name)
	nextComposites := make(map[string]bool, len(oldComposites)-1)
	for current, value := range oldComposites {
		if current != name {
			nextComposites[current] = value
		}
	}
	nextLocalAliases := make(map[string]string, len(oldLocalAliases))
	nextAliasProperties := make(map[string]map[string]any, len(oldAliasProperties))
	for alias := range m.compositeAliases {
		if !strings.HasPrefix(alias, name+".") {
			nextLocalAliases[alias] = oldLocalAliases[alias]
			if properties, ok := oldAliasProperties[alias]; ok {
				nextAliasProperties[alias] = properties
			}
		}
	}
	nextRemoteAliases := make(map[string]remoteAlias, len(oldRemoteAliases))
	for alias, value := range oldRemoteAliases {
		if !strings.HasPrefix(alias, name+".") {
			nextRemoteAliases[alias] = value
		}
	}
	m.composites, m.compositeAliases, m.compositeAliasProperties, m.remoteAliases = nextComposites, nextLocalAliases, nextAliasProperties, nextRemoteAliases
	delete(m.compositeRoots, name)
	if len(nextRemoteAliases) != len(oldRemoteAliases) {
		if err := persistRemoteAliases(m.root, nextRemoteAliases); err != nil {
			m.composites, m.compositeAliases, m.compositeAliasProperties, m.remoteAliases = oldComposites, oldLocalAliases, oldAliasProperties, oldRemoteAliases
			m.stoppedComposites = oldStopped
			return err
		}
	}
	if err := m.persistCompositesLocked(); err != nil {
		m.composites, m.compositeAliases, m.compositeAliasProperties, m.remoteAliases = oldComposites, oldLocalAliases, oldAliasProperties, oldRemoteAliases
		m.stoppedComposites = oldStopped
		if len(nextRemoteAliases) != len(oldRemoteAliases) {
			_ = persistRemoteAliases(m.root, oldRemoteAliases)
		}
		return err
	}
	return nil
}

// CreateCompositeAlias attaches a local database as a constituent graph.
func (m *Manager) CreateCompositeAlias(alias, target string) error {
	return m.CreateCompositeAliasWithProperties(alias, target, nil)
}

// CreateCompositeAliasWithProperties attaches a local database and its alias
// metadata as a constituent graph.
func (m *Manager) CreateCompositeAliasWithProperties(alias, target string, properties map[string]any) error {
	alias, target = m.FoldName(alias), m.FoldName(target)
	if err := validateDatabaseName(target); err != nil {
		return err
	}
	if err := validateAliasName(alias); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.compositeOfLocked(alias) == "" {
		composite, _, _ := strings.Cut(alias, ".")
		return fmt.Errorf("composite database %q does not exist", composite)
	}
	if _, exists := m.remoteAliases[alias]; exists {
		return fmt.Errorf("database alias %q already exists", alias)
	}
	if !m.isStandardLocked(target) {
		return fmt.Errorf("database %q does not exist", target)
	}
	if existing, ok := m.compositeAliases[alias]; ok {
		if existing == target {
			return nil
		}
		return fmt.Errorf("database alias %q already exists", alias)
	}
	next := make(map[string]string, len(m.compositeAliases)+1)
	for k, v := range m.compositeAliases {
		next[k] = v
	}
	next[alias] = target
	nextProperties := make(map[string]map[string]any, len(m.compositeAliasProperties)+1)
	for name, value := range m.compositeAliasProperties {
		nextProperties[name] = value
	}
	nextProperties[alias] = cloneAliasProperties(properties)
	old, oldProperties := m.compositeAliases, m.compositeAliasProperties
	m.compositeAliases = next
	m.compositeAliasProperties = nextProperties
	if err := m.persistCompositesLocked(); err != nil {
		m.compositeAliases, m.compositeAliasProperties = old, oldProperties
		return err
	}
	return nil
}

func (m *Manager) persistCompositesLocked() error {
	catalog := struct {
		Databases  map[string]bool           `json:"databases"`
		Aliases    map[string]string         `json:"aliases"`
		Properties map[string]map[string]any `json:"aliasProperties"`
		Stopped    map[string]bool           `json:"stopped,omitempty"`
	}{m.composites, m.compositeAliases, m.compositeAliasProperties, m.stoppedComposites}
	data, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return err
	}
	return storage.ReplaceFile(filepath.Join(m.root, "composites.json"), data)
}

func cloneAliasProperties(properties map[string]any) map[string]any {
	cloned := make(map[string]any, len(properties))
	for key, value := range properties {
		cloned[key] = cloneAliasPropertyValue(value)
	}
	return cloned
}

func cloneAliasPropertyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneAliasProperties(typed)
	case []any:
		cloned := make([]any, len(typed))
		for index, item := range typed {
			cloned[index] = cloneAliasPropertyValue(item)
		}
		return cloned
	default:
		return value
	}
}

func normalizeAliasProperties(properties map[string]any) map[string]any {
	normalized := make(map[string]any, len(properties))
	for key, value := range properties {
		normalized[key] = normalizeAliasPropertyValue(value)
	}
	return normalized
}

func normalizeAliasPropertyValue(value any) any {
	switch typed := value.(type) {
	case json.Number:
		if integer, err := typed.Int64(); err == nil {
			return integer
		}
		if floating, err := typed.Float64(); err == nil {
			return floating
		}
		return nil
	case map[string]any:
		return normalizeAliasProperties(typed)
	case []any:
		normalized := make([]any, len(typed))
		for index, item := range typed {
			normalized[index] = normalizeAliasPropertyValue(item)
		}
		return normalized
	default:
		return value
	}
}

// QueryParams executes a query against the session-selected database unless a
// USE clause selects another managed database (or routing alias). Routing is
// resolved from the parsed clause stream, so query prefixes such as CYPHER 25
// do not hide a following USE clause.
func (m *Manager) QueryParams(selectedDatabase, query string, params cypher.Params) (*cypher.Result, error) {
	query, err := cypher.DecodeUnicodeEscapes(query)
	if err != nil {
		return nil, err
	}
	selectedDatabase = m.FoldName(selectedDatabase)
	if command, database := NormalizeCommand(query); database != "" {
		selectedDatabase, query = database, command
	}
	parsed, err := cypher.Parse(query)
	if err != nil {
		if remote, ok, remoteErr := m.getRemoteAlias(selectedDatabase); remoteErr != nil {
			return nil, remoteErr
		} else if ok {
			// Preserve pass-through for syntax supported by the target server but
			// not by the local parser.
			result, queryErr := remote.query(query, params)
			if queryMayChangeSchema(query) {
				if syncErr := m.SyncSecondaryReplicas(selectedDatabase); syncErr != nil {
					if queryErr != nil {
						return result, fmt.Errorf("query failed: %v; secondary replication also failed: %w", queryErr, syncErr)
					}
					return result, fmt.Errorf("primary schema change committed but secondary replication failed: %w", syncErr)
				}
			}
			return result, queryErr
		}
		// Some database-level DDL is dispatched before Cypher parsing (for
		// example FULLTEXT/VECTOR indexes and graph types). Give the selected
		// local database that same opportunity before returning a parser error.
		database, getErr := m.Get(selectedDatabase)
		if getErr != nil {
			return nil, err
		}
		beforeSchema, _ := topologySchemaStatements(snapshotTopologySchema(database))
		result, queryErr := database.QueryParams(query, params)
		afterSchema, _ := topologySchemaStatements(snapshotTopologySchema(database))
		if !equalTopologySchemaStatements(beforeSchema, afterSchema) {
			if syncErr := m.SyncSecondaryReplicas(selectedDatabase); syncErr != nil {
				if queryErr != nil {
					return result, fmt.Errorf("query failed: %v; secondary replication also failed: %w", queryErr, syncErr)
				}
				return result, fmt.Errorf("primary schema change committed but secondary replication failed: %w", syncErr)
			}
		}
		return result, queryErr
	}
	if parsed.Union != nil {
		parts, err := m.UnionParts(selectedDatabase, parsed, params)
		if err != nil {
			return nil, err
		}
		if parts != nil {
			if cypher.HasWrite(parsed) && !parsed.Explain {
				return nil, fmt.Errorf("cypher: a top-level UNION across databases cannot contain writes; use CALL ... IN TRANSACTIONS for constituent writes")
			}
			return m.executeRoutedUnion(selectedDatabase, parsed, parts, params)
		}
	}
	databaseName, hasUse, err := cypher.ResolveUseDatabase(parsed, params)
	if err != nil {
		return nil, err
	}
	if !hasUse {
		databaseName = selectedDatabase
	}
	if remote, ok, err := m.getRemoteAlias(databaseName); err != nil {
		return nil, err
	} else if ok {
		result, queryErr := remote.query(query, params)
		if cypher.HasWrite(parsed) || queryMayChangeSchema(query) {
			if syncErr := m.SyncSecondaryReplicas(databaseName); syncErr != nil {
				if queryErr != nil {
					return result, fmt.Errorf("query failed: %v; secondary replication also failed: %w", queryErr, syncErr)
				}
				return result, fmt.Errorf("primary query committed but secondary replication failed: %w", syncErr)
			}
		}
		return result, queryErr
	}
	database, err := m.Session(databaseName)
	if err != nil {
		return nil, err
	}
	queryParams := m.withDatabaseLanguage(selectedDatabase, parsed, m.withDatabaseContext(databaseName, params))
	recreateQueue := &databaseRecreateQueue{}
	promotionQueue := &databasePromotionQueue{}
	queryParams[cypher.DatabaseRecreateParam] = recreateQueue.schedule
	queryParams[cypher.DatabasePromoteReplicaParam] = promotionQueue.schedule
	before := database.Begin().CommitID()
	beforeSchema, _ := topologySchemaStatements(snapshotTopologySchema(database))
	result, queryErr := database.QueryParams(query, m.WithSubqueryRouter(queryParams))
	afterSchema, _ := topologySchemaStatements(snapshotTopologySchema(database))
	if database.Begin().CommitID() != before || !equalTopologySchemaStatements(beforeSchema, afterSchema) || queryMayChangeSchema(query) {
		if syncErr := m.SyncSecondaryReplicas(databaseName); syncErr != nil {
			if queryErr != nil {
				return result, fmt.Errorf("query failed: %v; secondary replication also failed: %w", queryErr, syncErr)
			}
			return result, fmt.Errorf("primary query committed but secondary replication failed: %w", syncErr)
		}
	}
	if queryErr != nil {
		return result, queryErr
	}
	if err := m.runScheduledDatabaseRecreates(recreateQueue); err != nil {
		return result, err
	}
	return result, m.runScheduledDatabasePromotions(promotionQueue)
}

func (m *Manager) runScheduledDatabasePromotions(queue *databasePromotionQueue) error {
	if queue == nil {
		return nil
	}
	for _, request := range queue.requests {
		if err := m.PromoteReplicaDatabase(request.database, request.options); err != nil {
			return fmt.Errorf("dbms.promoteReplicaDatabase: %w", err)
		}
	}
	return nil
}

func (m *Manager) runScheduledDatabaseRecreates(queue *databaseRecreateQueue) error {
	if queue == nil {
		return nil
	}
	for _, name := range queue.names {
		if err := m.RecreateDatabaseClearData(name); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "does not exist") {
				return fmt.Errorf("An unexpected error has occurred: Failed to recreate the specified database '%s': No database exists with that name or alias.", name)
			}
			return fmt.Errorf("dbms.recreateDatabase: %w", err)
		}
	}
	return nil
}

func equalTopologySchemaStatements(left, right []string) bool {
	return strings.Join(left, "\n") == strings.Join(right, "\n")
}

func queryMayChangeSchema(query string) bool {
	query = stripQueryExecutionPrefix(query)
	query = strings.ToUpper(strings.TrimSpace(query))
	for _, prefix := range []string{
		"CREATE INDEX", "CREATE RANGE INDEX", "CREATE TEXT INDEX", "CREATE POINT INDEX",
		"CREATE FULLTEXT INDEX", "CREATE VECTOR INDEX", "CREATE CONSTRAINT",
		"DROP INDEX", "DROP CONSTRAINT", "ALTER CURRENT GRAPH TYPE",
	} {
		if strings.HasPrefix(query, prefix) {
			return true
		}
	}
	return false
}

// stripQueryExecutionPrefix removes the query-wide modes and CYPHER options
// before schema-change detection. Remote primaries receive the original text,
// so checking only its first token misses DDL such as
// `PROFILE CYPHER 25 CREATE INDEX ...` and leaves their secondaries stale.
// It returns a query with a wrong option as it is.
func stripQueryExecutionPrefix(query string) string {
	if _, text, err := cypher.SplitPrefix(query); err == nil {
		query = text
	}
	return strings.TrimSpace(query)
}

// UnionPart is a part of a UNION whose parts run on different databases. The
// database can be an alias. The text has the options of the whole query.
type UnionPart struct {
	Database, Source string
	Query            *cypher.Query
}

// UnionParts returns the parts of a UNION if they run on different databases.
func (m *Manager) UnionParts(selected string, query *cypher.Query, params cypher.Params) ([]UnionPart, error) {
	if query == nil || query.Union == nil {
		return nil, nil
	}
	parts, err := unionParts(selected, query, params, unionOptions{})
	if err != nil {
		return nil, err
	}
	for _, part := range parts[1:] {
		if !strings.EqualFold(m.CanonicalName(part.Database), m.CanonicalName(parts[0].Database)) {
			return parts, nil
		}
	}
	return nil, nil
}

// unionOptions are the options that a part takes from the query around it.
type unionOptions struct {
	version          string
	explain, profile bool
}

func (o unionOptions) with(query *cypher.Query) unionOptions {
	return unionOptions{
		version: cmp.Or(query.CypherVersion, o.version),
		explain: o.explain || query.Explain,
		profile: o.profile || query.Profile,
	}
}

func unionParts(selected string, query *cypher.Query, params cypher.Params, options unionOptions) ([]UnionPart, error) {
	options = options.with(query)
	var parts []UnionPart
	if query.UnionLeft != nil {
		left, err := unionParts(selected, query.UnionLeft, params, options)
		if err != nil {
			return nil, err
		}
		parts = left
	} else {
		part := *query
		part.Union = nil
		name, hasUse, err := cypher.ResolveUseDatabase(&part, params)
		if err != nil {
			return nil, err
		}
		if !hasUse {
			name = selected
		}
		source := prefixRoutedUnionBranch(query.Source, options.version, options.explain, options.profile)
		parts = []UnionPart{{Database: name, Source: source, Query: &part}}
	}
	if query.Union == nil {
		return parts, nil
	}
	right, err := unionParts(selected, query.Union, params, options)
	return append(parts, right...), err
}

// executeRoutedUnion runs the parts, each with the access that the user has to
// its database.
func (m *Manager) executeRoutedUnion(selected string, query *cypher.Query, parts []UnionPart, params cypher.Params) (*cypher.Result, error) {
	return executeUnionParts(query, parts, params, func(part UnionPart, params cypher.Params) (*cypher.Result, error) {
		return m.QueryParams(selected, part.Source, params)
	})
}

// executeUnionParts executes each part with execute and joins the results.
func executeUnionParts(query *cypher.Query, parts []UnionPart, params cypher.Params, execute func(UnionPart, cypher.Params) (*cypher.Result, error)) (*cypher.Result, error) {
	authorize, _ := params[cypher.RoutedDatabaseAuthorizerParam].(cypher.RoutedDatabaseAuthorizer)
	var run func(*cypher.Query) (*cypher.Result, error)
	run = func(query *cypher.Query) (left *cypher.Result, err error) {
		if query.UnionLeft != nil {
			left, err = run(query.UnionLeft)
		} else {
			part, own := parts[0], params
			parts = parts[1:]
			if authorize != nil {
				if own, err = authorize(part.Database, part.Query, part.Source, params); err != nil {
					return nil, err
				}
			}
			left, err = execute(part, own)
		}
		if err != nil || query.Union == nil {
			return left, err
		}
		right, err := run(query.Union)
		if err != nil {
			return nil, err
		}
		return cypher.MergeUnionResults(left, right, query.UnionAll)
	}
	return run(query)
}

// prefixRoutedUnionBranch carries query-wide modes and language into UNION
// branches whose retained source text starts after the original prefix. Keep
// the prefix order accepted by Cypher: EXPLAIN/PROFILE precede CYPHER options.
func prefixRoutedUnionBranch(source, version string, explain, profile bool) string {
	remainder := strings.TrimSpace(source)
	present := map[string]bool{}
	for {
		fields := strings.Fields(remainder)
		if len(fields) == 0 {
			break
		}
		mode := strings.ToUpper(fields[0])
		if mode != "EXPLAIN" && mode != "PROFILE" {
			break
		}
		present[mode] = true
		remainder = strings.TrimSpace(remainder[len(fields[0]):])
	}
	leading := make([]string, 0, 3)
	if explain || present["EXPLAIN"] {
		leading = append(leading, "EXPLAIN")
	}
	if profile || present["PROFILE"] {
		leading = append(leading, "PROFILE")
	}
	// If a branch has its own CYPHER clause, preserve its version and options.
	if !strings.HasPrefix(strings.ToUpper(remainder), "CYPHER ") && version != "" {
		leading = append(leading, "CYPHER "+version)
	}
	leading = append(leading, remainder)
	return strings.Join(leading, " ")
}

func (m *Manager) withDatabaseLanguage(name string, query *cypher.Query, params cypher.Params) cypher.Params {
	if query != nil && query.CypherVersion != "" {
		return params
	}
	if version, _ := params[cypher.CypherVersionParam].(string); version != "" {
		return params // the language of the session's database
	}
	version := m.DefaultLanguage(name)
	if version == "" {
		return params
	}
	out := make(cypher.Params, len(params)+1)
	for key, value := range params {
		out[key] = value
	}
	out[cypher.CypherVersionParam] = version
	return out
}

// DefaultLanguage returns the version of Cypher, 5 or 25, that is set for the
// queries of a session on a database. It is empty if none is set.
func (m *Manager) DefaultLanguage(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return strings.TrimPrefix(m.defaultLanguages[m.resolveNameLocked(name)], "CYPHER ")
}

// SetDefaultLanguage persists the default Cypher language for a managed
// database. Per-query CYPHER prefixes continue to override this setting.
func (m *Manager) SetDefaultLanguage(name, language string) error {
	name = m.FoldName(name)
	name = m.CanonicalName(name)
	language = strings.ToUpper(strings.Join(strings.Fields(language), " "))
	if language != "CYPHER 5" && language != "CYPHER 25" {
		return fmt.Errorf("default language must be CYPHER 5 or CYPHER 25")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasDatabaseLocked(name) && name != "system" {
		return fmt.Errorf("database %q does not exist", name)
	}
	next := make(map[string]string, len(m.defaultLanguages)+1)
	for current, value := range m.defaultLanguages {
		next[current] = value
	}
	next[name] = language
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := storage.ReplaceFile(filepath.Join(m.root, "default-languages.json"), data); err != nil {
		return err
	}
	m.defaultLanguages = next
	return nil
}

// SetDatabaseOption persists a supported standard-database option. The local
// catalog currently implements Neo4j's txLogEnrichment setting.
func (m *Manager) SetDatabaseOption(name, option string, value any) error {
	name = m.FoldName(name)
	name = m.CanonicalName(name)
	option = strings.TrimSpace(option)
	if err := validateDatabaseOption(option, value); err != nil {
		return err
	}
	option = "txLogEnrichment"
	value = strings.ToUpper(strings.TrimSpace(value.(string)))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dbs[name] == nil && !m.offline[name] {
		return fmt.Errorf("database %q does not exist", name)
	}
	if m.databaseOptions == nil {
		m.databaseOptions = make(map[string]map[string]any)
	}
	database := m.dbs[name]
	oldMode := "OFF"
	modeApplied := false
	if database != nil {
		if _, native := database.ds.(*storage.SingleFileStore); native {
			oldMode = database.ChangeCaptureMode()
			if err := database.SetChangeCaptureMode(value.(string)); err != nil {
				return err
			}
			modeApplied = true
		}
	}
	next := cloneDatabaseOptions(m.databaseOptions)
	if next[name] == nil {
		next[name] = make(map[string]any)
	}
	next[name][option] = value
	if err := m.persistDatabaseOptionsLocked(next); err != nil {
		if modeApplied {
			_ = database.SetChangeCaptureMode(oldMode)
		}
		return err
	}
	m.databaseOptions = next
	return nil
}

func applyStoredDatabaseOptions(database *DB, options map[string]any) error {
	if _, native := database.ds.(*storage.SingleFileStore); !native {
		return nil
	}
	value, exists := options["txLogEnrichment"]
	if !exists {
		return nil
	}
	mode, ok := value.(string)
	if !ok {
		return fmt.Errorf("database option txLogEnrichment must be a string")
	}
	return database.SetChangeCaptureMode(mode)
}

// RemoveDatabaseOption removes a persisted standard-database option.
func (m *Manager) RemoveDatabaseOption(name, option string) error {
	name = m.FoldName(name)
	name = m.CanonicalName(name)
	option = strings.TrimSpace(option)
	if !strings.EqualFold(option, "txLogEnrichment") {
		return fmt.Errorf("unsupported database option %q", option)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dbs[name] == nil && !m.offline[name] {
		return fmt.Errorf("database %q does not exist", name)
	}
	database := m.dbs[name]
	oldMode := "OFF"
	modeApplied := false
	if database != nil {
		if _, native := database.ds.(*storage.SingleFileStore); native {
			oldMode = database.ChangeCaptureMode()
			if err := database.SetChangeCaptureMode("OFF"); err != nil {
				return err
			}
			modeApplied = true
		}
	}
	next := cloneDatabaseOptions(m.databaseOptions)
	delete(next[name], "txLogEnrichment")
	if len(next[name]) == 0 {
		delete(next, name)
	}
	if err := m.persistDatabaseOptionsLocked(next); err != nil {
		if modeApplied {
			_ = database.SetChangeCaptureMode(oldMode)
		}
		return err
	}
	m.databaseOptions = next
	return nil
}

func validateDatabaseOption(option string, value any) error {
	if !strings.EqualFold(strings.TrimSpace(option), "txLogEnrichment") {
		return fmt.Errorf("unsupported database option %q", option)
	}
	text, ok := value.(string)
	if !ok {
		return fmt.Errorf("database option txLogEnrichment must be a string")
	}
	switch strings.ToUpper(strings.TrimSpace(text)) {
	case "FULL", "DIFF", "OFF":
		return nil
	default:
		return fmt.Errorf("txLogEnrichment must be FULL, DIFF, or OFF")
	}
}

// ValidateDatabaseOption checks a database option without changing catalog
// state. Administrative commands use it to reject invalid replacement options
// before moving an existing database out of the active catalog.
func ValidateDatabaseOption(option string, value any) error {
	return validateDatabaseOption(option, value)
}

func cloneDatabaseOptions(options map[string]map[string]any) map[string]map[string]any {
	clone := make(map[string]map[string]any, len(options))
	for name, values := range options {
		clone[name] = make(map[string]any, len(values))
		for key, value := range values {
			clone[name][key] = value
		}
	}
	return clone
}

func (m *Manager) persistDatabaseOptionsLocked(options map[string]map[string]any) error {
	data, err := json.MarshalIndent(options, "", "  ")
	if err != nil {
		return err
	}
	return storage.ReplaceFile(filepath.Join(m.root, "database-options.json"), data)
}

// HasDatabase reports whether name resolves to an existing standard or
// composite database, including a stopped standard database.
func (m *Manager) HasDatabase(name string) bool {
	return m.Exists(m.CanonicalName(name))
}

// Exists reports whether a database or an alias of one has the name. HasDatabase
// also accepts the other name of the default database.
func (m *Manager) Exists(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	name = m.foldNameLocked(name)
	return m.knownNameLocked(name) && m.hasDatabaseLocked(m.resolveNameLocked(name))
}

func (m *Manager) hasDatabaseLocked(name string) bool {
	return m.isStandardLocked(name) || m.composites[name]
}

// isStandardLocked reports whether a database that is not composite has the
// name, also if it is stopped.
func (m *Manager) isStandardLocked(name string) bool {
	return m.dbs[name] != nil || m.offline[name]
}

func (m *Manager) withDatabaseContext(name string, params cypher.Params) cypher.Params {
	context := m.withGraphNames(name, params)
	canonical := m.CanonicalName(name)
	context[cypher.ResolvedDatabaseParam] = canonical
	context[managerUseRoutingContextParam] = managerUseRoutingContext{database: canonical}
	return context
}

// DB.QueryParams is also callable directly, so its Cypher parameters cannot
// themselves prove that a USE target was resolved by this manager. The
// unexported value type makes this routing capability unavailable to ordinary
// query callers while still allowing manager-resolved local aliases.
const managerUseRoutingContextParam = "__gql.managerUseRoutingContext"

type managerUseRoutingContext struct {
	database string
}

func (m *Manager) isComposite(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.composites[name]
}

// IsCompositeDatabase reports whether name resolves to a managed composite
// database (as opposed to a constituent alias).
func (m *Manager) IsCompositeDatabase(name string) bool {
	name = m.FoldName(name)
	return m.isComposite(m.CanonicalName(name))
}

func (m *Manager) withGraphNames(name string, params cypher.Params) cypher.Params {
	m.mu.RLock()
	composite := name
	if !m.composites[name] {
		composite = m.compositeOfLocked(name)
	}
	isComposite := composite != ""
	names := make([]string, 0)
	properties := make(map[string]any)
	if isComposite {
		prefix := composite + "."
		for alias := range m.compositeAliases {
			if strings.HasPrefix(alias, prefix) {
				names = append(names, alias)
				properties[alias] = cloneAliasProperties(m.compositeAliasProperties[alias])
			}
		}
		for alias := range m.remoteAliases {
			if strings.HasPrefix(alias, prefix) {
				names = append(names, alias)
				properties[alias] = cloneAliasProperties(m.remoteAliases[alias].Properties)
			}
		}
	}
	m.mu.RUnlock()
	sort.Strings(names)
	copyParams := make(cypher.Params, len(params)+2)
	for key, value := range params {
		copyParams[key] = value
	}
	if isComposite {
		graphNames := make([]any, len(names))
		for i, alias := range names {
			graphNames[i] = alias
		}
		copyParams[cypher.GraphNamesParam] = graphNames
		copyParams[cypher.GraphPropertiesParam] = properties
	}
	return copyParams
}

// WithSubqueryRouter adds the manager's composite-constituent routing hook to
// query parameters. Protocol adapters use it when executing against a pinned
// local transaction graph instead of calling Manager.QueryParams directly.
func (m *Manager) WithSubqueryRouter(params cypher.Params) cypher.Params {
	return m.withSubqueryRouter(params, m.executeRoutedSubquery)
}

func (m *Manager) withSubqueryRouter(params cypher.Params, routedSubquery cypher.SubqueryRouter) cypher.Params {
	copyParams := make(cypher.Params, len(params)+3)
	for key, value := range params {
		copyParams[key] = value
	}
	copyParams[cypher.LocalDatabaseNameParam] = cypher.LocalDatabaseName(func(name string) string {
		if m.IsRemoteAlias(name) {
			return ""
		}
		return m.CanonicalName(name)
	})
	authorize, _ := params[cypher.RoutedDatabaseAuthorizerParam].(cypher.RoutedDatabaseAuthorizer)
	if authorize != nil {
		copyParams[cypher.SubqueryRouterParam] = cypher.SubqueryRouter(func(database string, query *cypher.Query, source string, routedParams cypher.Params, input map[string]any) (*cypher.Result, error) {
			authorizedParams, err := authorize(database, query, source, routedParams)
			if err != nil {
				return nil, err
			}
			return routedSubquery(database, query, source, authorizedParams, input)
		})
	} else {
		copyParams[cypher.SubqueryRouterParam] = routedSubquery
	}
	routedBatch := cypher.TransactionSubqueryRouter(m.executeRoutedTransactionBatch)
	if authorize != nil {
		copyParams[cypher.TransactionSubqueryRouterParam] = cypher.TransactionSubqueryRouter(func(database string, query *cypher.Query, source string, routedParams cypher.Params, inputs []map[string]any) ([]cypher.TransactionSubqueryRow, error) {
			authorizedParams, err := authorize(database, query, source, routedParams)
			if err != nil {
				return nil, err
			}
			return routedBatch(database, query, source, authorizedParams, inputs)
		})
	} else {
		copyParams[cypher.TransactionSubqueryRouterParam] = routedBatch
	}
	return copyParams
}

func (m *Manager) executeRoutedTransactionBatch(name string, query *cypher.Query, source string, params cypher.Params, inputs []map[string]any) ([]cypher.TransactionSubqueryRow, error) {
	if _, remote, err := m.getRemoteAlias(name); err != nil {
		return nil, err
	} else if remote {
		return m.executeRemoteTransactionalBatch(name, source, params, inputs)
	}
	database, err := m.Get(name)
	if err != nil {
		return nil, err
	}
	transaction := database.BeginWorking()
	routedParams := m.withDatabaseContext(name, params)
	var output []cypher.TransactionSubqueryRow
	for inputIndex, input := range inputs {
		result, err := cypher.ExecParamsFromRows(transaction.Work, query, routedParams, []map[string]any{input})
		if err != nil {
			return nil, err
		}
		if result == nil || len(result.Columns) == 0 {
			output = append(output, cypher.TransactionSubqueryRow{InputIndex: inputIndex})
			continue
		}
		values := result.RawRows
		if values == nil {
			values = result.Rows
		}
		for _, valuesRow := range values {
			next := make(map[string]any, len(result.Columns))
			for index, column := range result.Columns {
				if index < len(valuesRow) {
					next[column] = valuesRow[index]
				}
			}
			output = append(output, cypher.TransactionSubqueryRow{InputIndex: inputIndex, Values: next})
		}
	}
	if err := commitRoutedWorkingTransaction(database, transaction, params); err != nil {
		return nil, err
	}
	return output, nil
}

func (m *Manager) executeRoutedSubquery(name string, query *cypher.Query, source string, params cypher.Params, input map[string]any) (*cypher.Result, error) {
	if query == nil {
		return nil, fmt.Errorf("cypher: routed subquery is empty")
	}
	if alias, remote, err := m.getRemoteAlias(name); err != nil {
		return nil, err
	} else if remote {
		return executeRemoteSubquery(alias, source, m.withDatabaseContext(name, params), input)
	}
	database, err := m.Get(name)
	if err != nil {
		return nil, err
	}
	routedParams := m.withDatabaseContext(name, params)
	if cypher.HasWrite(query) {
		transaction := database.BeginWorking()
		result, err := cypher.ExecParamsFromRows(transaction.Work, query, routedParams, []map[string]any{input})
		if err != nil {
			return nil, err
		}
		if err := commitRoutedWorkingTransaction(database, transaction, params); err != nil {
			return nil, err
		}
		return result, nil
	}
	snapshot := database.Begin()
	return cypher.ExecParamsFromRows(snapshot.g, query, routedParams, []map[string]any{input})
}

func executeRemoteSubquery(alias remoteAlias, source string, params cypher.Params, input map[string]any) (*cypher.Result, error) {
	query, remoteInput, err := prepareRemoteSubquery(source, params, input)
	if err != nil {
		clear(alias.Password)
		return nil, err
	}
	return alias.query(query, remoteInput)
}

func prepareRemoteSubquery(source string, params cypher.Params, input map[string]any) (string, cypher.Params, error) {
	query := strings.TrimSpace(stripRemoteUseClause(source))
	if query == "" {
		return "", nil, fmt.Errorf("cypher: remote CALL subquery has no executable clauses")
	}
	if len(input) > 0 {
		keys := make([]string, 0, len(input))
		for key := range input {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		bindings := make([]string, 0, len(keys))
		remoteInput := make(cypher.Params, len(params)+len(keys))
		for key, value := range params {
			remoteInput[key] = value
		}
		for i, key := range keys {
			param := fmt.Sprintf("_gql_federated_scope_%d", i)
			for {
				if _, exists := remoteInput[param]; !exists {
					break
				}
				param += "_"
			}
			remoteInput[param] = input[key]
			bindings = append(bindings, "$"+param+" AS `"+strings.ReplaceAll(key, "`", "``")+"`")
		}
		query = "WITH " + strings.Join(bindings, ", ") + "\n" + query
		params = remoteInput
	}
	return query, params, nil
}

func (m *Manager) executeRemoteTransactionalBatch(name, source string, params cypher.Params, inputs []map[string]any) ([]cypher.TransactionSubqueryRow, error) {
	bearerToken, _ := params[cypher.RemoteBearerTokenParam].(string)
	transaction, err := m.BeginRemoteTransactionWithMetadata(name, nil, bearerToken)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = transaction.Rollback()
		}
	}()
	var output []cypher.TransactionSubqueryRow
	for inputIndex, input := range inputs {
		query, remoteParams, err := prepareRemoteSubquery(source, params, input)
		if err != nil {
			return nil, err
		}
		result, err := transaction.Query(query, remoteParams)
		if err != nil {
			return nil, err
		}
		if collector, ok := params[cypher.QueryStatusCollectorParam].(*cypher.QueryStatusCollector); ok && result != nil {
			collector.Add(result.Statuses...)
		}
		if result == nil || len(result.Columns) == 0 {
			output = append(output, cypher.TransactionSubqueryRow{InputIndex: inputIndex})
			continue
		}
		values := result.RawRows
		if values == nil {
			values = result.Rows
		}
		for _, row := range values {
			columns := make(map[string]any, len(result.Columns))
			for index, column := range result.Columns {
				if index < len(row) {
					columns[column] = row[index]
				}
			}
			output = append(output, cypher.TransactionSubqueryRow{InputIndex: inputIndex, Values: columns})
		}
	}
	if err := transaction.Commit(); err != nil {
		return nil, err
	}
	committed = true
	return output, nil
}

// CreateAlias adds a persistent routing alias for an existing database.
func (m *Manager) CreateAlias(alias, target string) error {
	return m.CreateAliasWithProperties(alias, target, nil)
}

// CreateAliasWithProperties creates a local alias and persists its metadata.
func (m *Manager) CreateAliasWithProperties(alias, target string, properties map[string]any) error {
	alias, target = m.FoldName(alias), m.FoldName(target)
	m.mu.RLock()
	composite := m.compositeOfLocked(alias)
	m.mu.RUnlock()
	if composite != "" {
		return m.CreateCompositeAliasWithProperties(alias, target, properties)
	}
	if err := validateAliasName(alias); err != nil {
		return err
	}
	if err := validateDatabaseName(target); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.isStandardLocked(target) {
		return fmt.Errorf("database %q does not exist", target)
	}
	if _, ok := m.remoteAliases[alias]; ok {
		return fmt.Errorf("database alias %q already exists", alias)
	}
	if m.isStandardLocked(alias) {
		return fmt.Errorf("database alias %q conflicts with a database", alias)
	}
	if m.composites[alias] {
		return fmt.Errorf("database alias %q conflicts with a composite database", alias)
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
	nextProperties := cloneAliasPropertiesMap(m.compositeAliasProperties)
	if properties != nil {
		nextProperties[alias] = cloneAliasProperties(properties)
	}
	if err := m.persistLocalAliasStateLocked(next, nextProperties, properties != nil); err != nil {
		return err
	}
	return nil
}

// CreateOrReplaceAliasWithProperties creates a local alias, replacing any
// existing local or remote alias with the same name. The catalog files are
// updated with rollback on failure so a failed replacement keeps the prior
// routing target intact.
func (m *Manager) CreateOrReplaceAliasWithProperties(alias, target string, properties map[string]any) error {
	alias, target = m.FoldName(alias), m.FoldName(target)
	if err := validateDatabaseName(target); err != nil {
		return err
	}
	if err := validateAliasName(alias); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	qualified := m.compositeOfLocked(alias) != ""
	if !m.isStandardLocked(target) {
		return fmt.Errorf("database %q does not exist", target)
	}
	if !qualified {
		if m.isStandardLocked(alias) {
			return fmt.Errorf("database alias %q conflicts with a database", alias)
		}
		if m.composites[alias] {
			return fmt.Errorf("database alias %q conflicts with a composite database", alias)
		}
	}

	oldAliases, oldCompositeAliases := m.aliases, m.compositeAliases
	oldProperties, oldRemoteAliases := m.compositeAliasProperties, m.remoteAliases
	newAliases := make(map[string]string, len(oldAliases)+1)
	for name, value := range oldAliases {
		if name != alias {
			newAliases[name] = value
		}
	}
	newCompositeAliases := make(map[string]string, len(oldCompositeAliases)+1)
	for name, value := range oldCompositeAliases {
		if name != alias {
			newCompositeAliases[name] = value
		}
	}
	newProperties := cloneAliasPropertiesMap(oldProperties)
	delete(newProperties, alias)
	newRemoteAliases := make(map[string]remoteAlias, len(oldRemoteAliases))
	for name, value := range oldRemoteAliases {
		if name != alias {
			newRemoteAliases[name] = value
		}
	}
	if qualified {
		newCompositeAliases[alias] = target
		newProperties[alias] = cloneAliasProperties(properties)
	} else {
		newAliases[alias] = target
		if properties != nil {
			newProperties[alias] = cloneAliasProperties(properties)
		}
	}

	remoteChanged := len(newRemoteAliases) != len(oldRemoteAliases)
	if remoteChanged {
		if err := persistRemoteAliases(m.root, newRemoteAliases); err != nil {
			return err
		}
	}
	if err := persistAliases(filepath.Join(m.root, "aliases.json"), newAliases); err != nil {
		if remoteChanged {
			if restoreErr := persistRemoteAliases(m.root, oldRemoteAliases); restoreErr != nil {
				return fmt.Errorf("persist alias replacement: %v; restore remote aliases: %w", err, restoreErr)
			}
		}
		return err
	}

	m.aliases, m.compositeAliases, m.compositeAliasProperties = newAliases, newCompositeAliases, newProperties
	if err := m.persistCompositesLocked(); err != nil {
		m.aliases, m.compositeAliases, m.compositeAliasProperties = oldAliases, oldCompositeAliases, oldProperties
		rollbackErrors := make([]string, 0, 2)
		if restoreErr := persistAliases(filepath.Join(m.root, "aliases.json"), oldAliases); restoreErr != nil {
			rollbackErrors = append(rollbackErrors, "restore aliases: "+restoreErr.Error())
		}
		if remoteChanged {
			if restoreErr := persistRemoteAliases(m.root, oldRemoteAliases); restoreErr != nil {
				rollbackErrors = append(rollbackErrors, "restore remote aliases: "+restoreErr.Error())
			}
		}
		if len(rollbackErrors) > 0 {
			return fmt.Errorf("persist alias replacement: %v; %s", err, strings.Join(rollbackErrors, "; "))
		}
		return err
	}
	m.remoteAliases = newRemoteAliases
	if previous, existed := oldRemoteAliases[alias]; existed {
		clear(previous.Password)
	}
	return nil
}

func cloneAliasPropertiesMap(properties map[string]map[string]any) map[string]map[string]any {
	cloned := make(map[string]map[string]any, len(properties))
	for alias, value := range properties {
		cloned[alias] = cloneAliasProperties(value)
	}
	return cloned
}

// persistLocalAliasStateLocked commits aliases.json and its companion property
// entries together. Both catalogs are individually atomic; if the second
// write fails, restore the previous alias catalog before returning.
func (m *Manager) persistLocalAliasStateLocked(aliases map[string]string, properties map[string]map[string]any, propertiesChanged bool) error {
	if err := persistAliases(filepath.Join(m.root, "aliases.json"), aliases); err != nil {
		return err
	}
	if propertiesChanged {
		previous := m.compositeAliasProperties
		m.compositeAliasProperties = properties
		if err := m.persistCompositesLocked(); err != nil {
			m.compositeAliasProperties = previous
			rollbackErrors := make([]string, 0, 2)
			if restoreErr := m.persistCompositesLocked(); restoreErr != nil {
				rollbackErrors = append(rollbackErrors, "restore alias properties catalog: "+restoreErr.Error())
			}
			if restoreErr := persistAliases(filepath.Join(m.root, "aliases.json"), m.aliases); restoreErr != nil {
				rollbackErrors = append(rollbackErrors, "restore aliases catalog: "+restoreErr.Error())
			}
			if len(rollbackErrors) > 0 {
				return fmt.Errorf("persist alias properties: %v; rollback failed: %s", err, strings.Join(rollbackErrors, "; "))
			}
			return err
		}
	}
	m.aliases = aliases
	return nil
}

// AlterAlias updates the persisted target and/or properties of an existing
// local or remote alias. Remote credentials are replaced only when supplied.
func (m *Manager) AlterAlias(alias string, target, uri, username *string, password *[]byte, properties, driver *map[string]any, defaultLanguage *string) error {
	alias = m.FoldName(alias)
	m.mu.Lock()
	defer m.mu.Unlock()
	if remote, ok := m.remoteAliases[alias]; ok {
		remote.Password = append([]byte(nil), remote.Password...)
		if target != nil {
			if err := validateDatabaseName(*target); err != nil {
				return err
			}
			remote.Database = *target
		}
		if uri != nil {
			if err := validateRemoteAlias(alias, remote.Database, *uri); err != nil {
				return err
			}
			remote.URI = *uri
		}
		if username != nil {
			remote.Username = *username
		}
		if password != nil {
			remote.Password = append([]byte(nil), (*password)...)
		}
		if properties != nil {
			remote.Properties = cloneAliasProperties(*properties)
		}
		if driver != nil {
			validatedDriver, err := validateRemoteDriver(remote.URI, *driver)
			if err != nil {
				return err
			}
			remote.Driver = validatedDriver
		}
		if defaultLanguage != nil {
			if *defaultLanguage != "5" && *defaultLanguage != "25" {
				return fmt.Errorf("remote alias default language must be CYPHER 5 or CYPHER 25")
			}
			remote.DefaultLanguage = *defaultLanguage
		}
		next := make(map[string]remoteAlias, len(m.remoteAliases))
		for name, value := range m.remoteAliases {
			if name != alias {
				next[name] = value
			}
		}
		next[alias] = remote
		if err := persistRemoteAliases(m.root, next); err != nil {
			return err
		}
		clear(m.remoteAliases[alias].Password)
		m.remoteAliases = next
		return nil
	}
	if uri != nil || username != nil || password != nil || driver != nil || defaultLanguage != nil {
		return fmt.Errorf("remote alias settings cannot be applied to a local alias")
	}
	if target != nil {
		stored := m.foldNameLocked(*target)
		target = &stored
	}
	if current, ok := m.compositeAliases[alias]; ok {
		if target != nil {
			if err := validateDatabaseName(*target); err != nil {
				return err
			}
			if !m.isStandardLocked(*target) {
				return fmt.Errorf("target database %q does not exist", *target)
			}
			current = *target
		}
		oldAliases, oldProperties := m.compositeAliases, m.compositeAliasProperties
		aliases := make(map[string]string, len(oldAliases))
		for name, value := range oldAliases {
			aliases[name] = value
		}
		aliases[alias] = current
		props := make(map[string]map[string]any, len(oldProperties)+1)
		for name, value := range oldProperties {
			props[name] = value
		}
		if properties != nil {
			props[alias] = cloneAliasProperties(*properties)
		}
		m.compositeAliases, m.compositeAliasProperties = aliases, props
		if err := m.persistCompositesLocked(); err != nil {
			m.compositeAliases, m.compositeAliasProperties = oldAliases, oldProperties
			return err
		}
		return nil
	}
	if _, ok := m.aliases[alias]; !ok {
		return fmt.Errorf("database alias %q does not exist", alias)
	}
	if target == nil && properties == nil {
		return nil
	}
	if target != nil {
		if err := validateDatabaseName(*target); err != nil {
			return err
		}
		if !m.isStandardLocked(*target) {
			return fmt.Errorf("target database %q does not exist", *target)
		}
	}
	next := make(map[string]string, len(m.aliases))
	for name, value := range m.aliases {
		next[name] = value
	}
	if target != nil {
		next[alias] = *target
	}
	nextProperties := cloneAliasPropertiesMap(m.compositeAliasProperties)
	if properties != nil {
		nextProperties[alias] = cloneAliasProperties(*properties)
	}
	if err := m.persistLocalAliasStateLocked(next, nextProperties, properties != nil); err != nil {
		return err
	}
	return nil
}

// DropAlias removes a persistent database routing alias.
func (m *Manager) DropAlias(alias string) error {
	alias = m.FoldName(alias)
	m.mu.Lock()
	defer m.mu.Unlock()
	if remote, ok := m.remoteAliases[alias]; ok {
		next := make(map[string]remoteAlias, len(m.remoteAliases)-1)
		for name, value := range m.remoteAliases {
			if name != alias {
				next[name] = value
			}
		}
		if err := persistRemoteAliases(m.root, next); err != nil {
			return err
		}
		clear(remote.Password)
		m.remoteAliases = next
		return nil
	}
	if _, ok := m.compositeAliases[alias]; ok {
		old := m.compositeAliases
		oldProperties := m.compositeAliasProperties
		next := make(map[string]string, len(old)-1)
		for k, v := range old {
			if k != alias {
				next[k] = v
			}
		}
		nextProperties := make(map[string]map[string]any, len(oldProperties))
		for name, properties := range oldProperties {
			if name != alias {
				nextProperties[name] = properties
			}
		}
		m.compositeAliases = next
		m.compositeAliasProperties = nextProperties
		if err := m.persistCompositesLocked(); err != nil {
			m.compositeAliases, m.compositeAliasProperties = old, oldProperties
			return err
		}
		return nil
	}
	if _, ok := m.aliases[alias]; !ok {
		return fmt.Errorf("database alias %q does not exist", alias)
	}
	next := make(map[string]string, len(m.aliases)-1)
	for k, v := range m.aliases {
		if k != alias {
			next[k] = v
		}
	}
	nextProperties := cloneAliasPropertiesMap(m.compositeAliasProperties)
	delete(nextProperties, alias)
	if err := m.persistLocalAliasStateLocked(next, nextProperties, len(nextProperties) != len(m.compositeAliasProperties)); err != nil {
		return err
	}
	return nil
}

// SetAccess changes the access mode of a named database. Aliases are not
// accepted here: Neo4j administration targets the database name itself.
func (m *Manager) SetAccess(name string, readOnly bool) error {
	name = m.FoldName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	m.mu.RLock()
	if m.composites[name] {
		m.mu.RUnlock()
		return fmt.Errorf("cannot change access mode of composite database %q; access is inherited from its constituent databases", name)
	}
	d := m.dbs[name]
	m.mu.RUnlock()
	if d == nil {
		return fmt.Errorf("database %q does not exist", name)
	}
	remote, remotelyAllocated, err := m.managedServerAlias(name)
	if err != nil {
		return err
	}
	if !remotelyAllocated {
		previous := d.readOnly.Load()
		if err := d.SetReadOnly(readOnly); err != nil {
			return err
		}
		if err := m.persistDatabaseAccessMode(name, readOnly); err != nil {
			if rollbackErr := d.SetReadOnly(previous); rollbackErr != nil {
				return fmt.Errorf("%w; local access-mode rollback failed: %v", err, rollbackErr)
			}
			return err
		}
		return nil
	}
	previousLogical := m.databaseAccessMode(name, false)
	access := "READ WRITE"
	if readOnly {
		access = "READ ONLY"
	}
	quotedName := "`" + strings.ReplaceAll(name, "`", "``") + "`"
	if err := runRemoteDatabaseAdminCommand(remote, "ALTER DATABASE "+quotedName+" SET ACCESS "+access+" WAIT"); err != nil {
		return fmt.Errorf("set access mode for database %q on its allocated server: %w", name, err)
	}
	if err := m.persistDatabaseAccessMode(name, readOnly); err != nil {
		rollback := "READ WRITE"
		if previousLogical {
			rollback = "READ ONLY"
		}
		quotedName := "`" + strings.ReplaceAll(name, "`", "``") + "`"
		rollbackCommand := "ALTER DATABASE " + quotedName + " SET ACCESS " + rollback + " WAIT"
		remoteErr := runRemoteDatabaseAdminCommand(remote, rollbackCommand)
		if remoteErr != nil {
			return fmt.Errorf("%w; remote access-mode rollback failed: %v", err, remoteErr)
		}
		return err
	}
	return nil
}

func (m *Manager) databaseAccessMode(name string, fallback bool) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	readOnly, exists := m.topology.AccessModes[name]
	if exists {
		return readOnly
	}
	return fallback
}

func (m *Manager) persistDatabaseAccessMode(name string, readOnly bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	if next.AccessModes == nil {
		next.AccessModes = make(map[string]bool)
	}
	next.AccessModes[name] = readOnly
	return m.saveTopologyLocked(next)
}

// RecreateDatabaseClearData atomically replaces a managed native single-file
// database with an empty store. Manager-level privileges, aliases, options,
// topology allocation, and access mode are retained. Cluster seeding and
// topology changes are deliberately not emulated by this local operation.
func (m *Manager) RecreateDatabaseClearData(name string) error {
	name = m.FoldName(name)
	return m.recreateDatabaseClearData(name, nativeDatabaseRecreateFileOps())
}

func (m *Manager) recreateDatabaseClearData(name string, fileOps databaseRecreateFileOps) error {
	name = m.CanonicalName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	if strings.EqualFold(name, "system") {
		return fmt.Errorf("cannot recreate the system database")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.composites[name] {
		return fmt.Errorf("cannot recreate composite database %q", name)
	}
	if m.remoteAliases[name].URI != "" {
		return fmt.Errorf("cannot recreate remote database alias %q with the standalone file runtime", name)
	}
	if _, quarantined := m.quarantined[name]; quarantined {
		return inQuarantine(name)
	}
	database, online := m.dbs[name]
	if !online && !m.offline[name] {
		return fmt.Errorf("database %q does not exist", name)
	}
	allocation := m.topology.Allocations[name]
	serverIndex := findManagedServer(m.topology, allocation)
	if serverIndex < 0 || !m.topology.Servers[serverIndex].Local || len(m.topology.Replicas[name]) != 0 {
		return fmt.Errorf("cannot recreate database %q: only locally allocated single-file databases without replicas are supported", name)
	}
	path, exists, err := m.managedDatabasePath(name)
	if err != nil {
		return err
	}
	nativePath := filepath.Join(m.root, ".databases", name+".gqlite")
	if !exists || path != nativePath {
		return fmt.Errorf("cannot recreate database %q: only native single-file stores are supported", name)
	}
	if database != nil {
		database.accessMu.Lock()
		defer database.accessMu.Unlock()
	}
	readOnly := m.topology.AccessModes[name]
	stageFile, err := fileOps.createTemp(filepath.Dir(path), ".recreate-stage-*")
	if err != nil {
		return fmt.Errorf("create recreation staging file: %w", err)
	}
	stagePath := stageFile.Name()
	if err := stageFile.Close(); err != nil {
		_ = fileOps.remove(stagePath)
		return err
	}
	if err := fileOps.remove(stagePath); err != nil {
		return err
	}
	staged, err := fileOps.openSingle(stagePath)
	if err != nil {
		return fmt.Errorf("initialize recreated database: %w", err)
	}
	staged.databaseName = name
	if err := applyStoredDatabaseOptions(staged, m.databaseOptions[name]); err != nil {
		_ = staged.Close()
		_ = fileOps.remove(stagePath)
		return fmt.Errorf("restore database options: %w", err)
	}
	if readOnly {
		if err := staged.SetReadOnly(true); err != nil {
			_ = staged.Close()
			_ = fileOps.remove(stagePath)
			return fmt.Errorf("restore read-only access mode: %w", err)
		}
	}
	if err := staged.Close(); err != nil {
		_ = fileOps.remove(stagePath)
		return err
	}
	backupFile, err := fileOps.createTemp(filepath.Dir(path), ".recreate-backup-*")
	if err != nil {
		_ = fileOps.remove(stagePath)
		return fmt.Errorf("reserve recreation rollback file: %w", err)
	}
	backupPath := backupFile.Name()
	if err := backupFile.Close(); err != nil {
		_ = fileOps.remove(backupPath)
		_ = fileOps.remove(stagePath)
		return err
	}
	if err := fileOps.remove(backupPath); err != nil {
		_ = fileOps.remove(stagePath)
		return err
	}
	if database != nil {
		if err := database.Close(); err != nil {
			_ = fileOps.remove(stagePath)
			return fmt.Errorf("close database before recreation: %w", err)
		}
		delete(m.dbs, name)
	}
	restoreOld := func(cause error) error {
		_ = fileOps.remove(path)
		if renameErr := fileOps.rename(backupPath, path); renameErr != nil {
			return fmt.Errorf("%w; restore original database file: %v", cause, renameErr)
		}
		if database != nil {
			reopened, reopenErr := fileOps.open(path)
			if reopenErr != nil {
				return fmt.Errorf("%w; reopen original database: %v", cause, reopenErr)
			}
			reopened.databaseName = name
			if applyErr := applyStoredDatabaseOptions(reopened, m.databaseOptions[name]); applyErr != nil {
				_ = reopened.Close()
				return fmt.Errorf("%w; restore original database options: %v", cause, applyErr)
			}
			m.dbs[name] = reopened
		}
		return cause
	}
	if err := fileOps.rename(path, backupPath); err != nil {
		if database != nil {
			reopened, reopenErr := fileOps.open(path)
			if reopenErr == nil {
				reopened.databaseName = name
				m.dbs[name] = reopened
			}
			if reopenErr != nil {
				return fmt.Errorf("rename database for recreation: %v; reopen original: %w", err, reopenErr)
			}
		}
		_ = fileOps.remove(stagePath)
		return fmt.Errorf("rename database for recreation: %w", err)
	}
	if err := fileOps.rename(stagePath, path); err != nil {
		return restoreOld(fmt.Errorf("install recreated database: %w", err))
	}
	recreated, err := fileOps.open(path)
	if err != nil {
		return restoreOld(fmt.Errorf("open recreated database: %w", err))
	}
	recreated.databaseName = name
	wasOffline := m.offline[name]
	delete(m.offline, name)
	if wasOffline {
		if err := m.persistOfflineLocked(); err != nil {
			m.offline[name] = true
			_ = recreated.Close()
			return restoreOld(fmt.Errorf("persist recreated database status: %w", err))
		}
	}
	m.dbs[name] = recreated
	delete(m.failed, name)
	if err := fileOps.syncDirectory(filepath.Dir(path)); err != nil {
		return fmt.Errorf("recreated database but could not sync its directory: %w", err)
	}
	if err := fileOps.remove(backupPath); err != nil {
		return fmt.Errorf("recreated database but could not remove rollback file %q: %w", backupPath, err)
	}
	return fileOps.syncDirectory(filepath.Dir(path))
}

func syncManagedDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func commitRoutedWorkingTransaction(database *DB, transaction *WorkingTxn, params cypher.Params) error {
	if accessDatabase, ok := params[databaseAccessLockInstanceParam].(*DB); ok && accessDatabase == database {
		return database.commitWorkingWithAccessHeld(transaction)
	}
	return database.CommitWorking(transaction)
}

// Stop closes a named database while retaining its backing store and catalog entry.
func (m *Manager) Stop(name string, bearerToken ...string) error {
	name = m.FoldName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	if composite, err := m.setCompositeStopped(name, true); composite || err != nil {
		return err
	}
	remote, remotelyAllocated, err := m.managedServerAlias(name)
	if err != nil {
		return err
	}
	if remotelyAllocated {
		if err := runRemoteDatabaseLifecycle(remote, "STOP", name, bearerToken...); err != nil {
			return fmt.Errorf("stop database %q on its allocated server: %w", name, err)
		}
	}
	restartRemote := func(cause error) error {
		if !remotelyAllocated {
			return cause
		}
		if restartErr := runRemoteDatabaseLifecycle(remote, "START", name, bearerToken...); restartErr != nil {
			return fmt.Errorf("%w; rollback START DATABASE on allocated server failed: %v", cause, restartErr)
		}
		return cause
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.dbs[name]
	if d == nil {
		if failure, failed := m.failed[name]; failed {
			delete(m.failed, name)
			if err := m.persistOfflineLocked(); err != nil {
				m.failed[name] = failure
				return restartRemote(err)
			}
			return nil
		}
		if entry, quarantined := m.quarantined[name]; quarantined {
			return m.stopInQuarantineLocked(name, entry, true)
		}
		if m.offline[name] {
			return nil
		}
		return restartRemote(fmt.Errorf("database %q does not exist", name))
	}
	if err := d.Close(); err != nil {
		return restartRemote(err)
	}
	delete(m.dbs, name)
	m.offline[name] = true
	if err := m.persistOfflineLocked(); err != nil {
		delete(m.offline, name)
		path, _, pathErr := m.managedDatabasePath(name)
		if pathErr != nil {
			return restartRemote(fmt.Errorf("persist stopped state: %v; resolve database path: %w", err, pathErr))
		}
		reopened, reopenErr := Open(path)
		if reopenErr == nil {
			m.dbs[name] = reopened
		}
		if reopenErr != nil {
			return restartRemote(fmt.Errorf("persist stopped state: %v; reopen database: %w", err, reopenErr))
		}
		return restartRemote(err)
	}
	return nil
}

// Start opens a previously stopped database and restores it to the active catalog.
func (m *Manager) Start(name string, bearerToken ...string) error {
	name = m.FoldName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	if composite, err := m.setCompositeStopped(name, false); composite || err != nil {
		return err
	}
	remote, remotelyAllocated, err := m.managedServerAlias(name)
	if err != nil {
		return err
	}
	if remotelyAllocated {
		if err := runRemoteDatabaseLifecycle(remote, "START", name, bearerToken...); err != nil {
			return fmt.Errorf("start database %q on its allocated server: %w", name, err)
		}
	}
	stopRemote := func(cause error) error {
		if !remotelyAllocated {
			return cause
		}
		if stopErr := runRemoteDatabaseLifecycle(remote, "STOP", name, bearerToken...); stopErr != nil {
			return fmt.Errorf("%w; rollback STOP DATABASE on allocated server failed: %v", cause, stopErr)
		}
		return cause
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.dbs[name]; ok {
		return nil
	}
	if entry, quarantined := m.quarantined[name]; quarantined {
		if err := m.stopInQuarantineLocked(name, entry, false); err != nil {
			return err
		}
		return inQuarantine(name)
	}
	path, exists, err := m.managedDatabasePath(name)
	if err != nil {
		return stopRemote(err)
	}
	if !exists {
		return stopRemote(fmt.Errorf("database %q does not exist", name))
	}
	d, err := Open(path)
	if err != nil {
		return stopRemote(err)
	}
	d.databaseName = name
	if err := applyStoredDatabaseOptions(d, m.databaseOptions[name]); err != nil {
		_ = d.Close()
		return stopRemote(fmt.Errorf("apply options for database %q: %w", name, err))
	}
	wasOffline := m.offline[name]
	delete(m.offline, name)
	if err := m.persistOfflineLocked(); err != nil {
		if wasOffline {
			m.offline[name] = true
		}
		_ = d.Close()
		return stopRemote(err)
	}
	m.dbs[name] = d
	delete(m.failed, name)
	return nil
}

// Create creates and opens a named database. It is safe to call concurrently
// with Get and with other Create calls.
func (m *Manager) Create(name string) error {
	name = m.FoldName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.dbs[name]; ok || m.offline[name] {
		return fmt.Errorf("database %q already exists", name)
	}
	if err := m.checkAmbiguousNameLocked(name, false); err != nil {
		return err
	}
	path, exists, err := m.managedDatabasePath(name)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("database %q already exists", name)
	}
	d, err := Open(path)
	if err != nil {
		return err
	}
	d.databaseName = name
	nextTopology := cloneTopology(m.topology)
	localIndex := -1
	for index, server := range nextTopology.Servers {
		if server.Local {
			localIndex = index
			break
		}
	}
	if localIndex < 0 {
		_ = d.Close()
		return fmt.Errorf("topology catalog has no local server")
	}
	nextTopology.Allocations[name] = nextTopology.Servers[localIndex].ID
	if err := persistTopology(filepath.Join(m.root, topologyCatalogFile), nextTopology); err != nil {
		_ = d.Close()
		return fmt.Errorf("persist allocation for database %q: %w", name, err)
	}
	m.topology = nextTopology
	m.dbs[name] = d
	delete(m.offline, name)
	return nil
}

// CreateFromArchive creates a managed database from a validated .gqlb backup.
// The restored database is opened and registered only after the archive has
// been installed successfully.
func (m *Manager) CreateFromArchive(name, source string) error {
	name = m.FoldName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	if strings.TrimSpace(source) == "" {
		return fmt.Errorf("database seed URI must not be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.dbs[name]; ok || m.offline[name] {
		return fmt.Errorf("database %q already exists", name)
	}
	destination, exists, err := m.managedDatabasePath(name)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("database %q already exists", name)
	}
	if err := RestoreArchive(source, destination); err != nil {
		return fmt.Errorf("restore database %q from seed archive: %w", name, err)
	}
	recoverSeed := func(cause error) error {
		backup := filepath.Join(m.root, ".failed-seed-"+name+"-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
		if strings.HasSuffix(destination, ".gqlite") {
			backup += ".gqlite"
		}
		if moveErr := os.Rename(destination, backup); moveErr != nil {
			return fmt.Errorf("%w; could not preserve failed seed at %q: %v", cause, backup, moveErr)
		}
		return cause
	}
	database, err := Open(destination)
	if err != nil {
		return recoverSeed(fmt.Errorf("open restored database %q: %w", name, err))
	}
	database.databaseName = name
	nextTopology := cloneTopology(m.topology)
	localIndex := -1
	for index, server := range nextTopology.Servers {
		if server.Local {
			localIndex = index
			break
		}
	}
	if localIndex < 0 {
		_ = database.Close()
		return recoverSeed(fmt.Errorf("topology catalog has no local server"))
	}
	nextTopology.Allocations[name] = nextTopology.Servers[localIndex].ID
	if err := persistTopology(filepath.Join(m.root, topologyCatalogFile), nextTopology); err != nil {
		_ = database.Close()
		return recoverSeed(fmt.Errorf("persist allocation for seeded database %q: %w", name, err))
	}
	m.topology = nextTopology
	m.dbs[name] = database
	delete(m.offline, name)
	return nil
}

// ValidateSeedArchive restores a backup into a private temporary directory and
// opens it through the normal database recovery path without changing the
// managed catalog.
func (m *Manager) ValidateSeedArchive(source string) error {
	if strings.TrimSpace(source) == "" {
		return fmt.Errorf("database seed URI must not be empty")
	}
	staging, err := os.MkdirTemp(m.root, ".seed-check-")
	if err != nil {
		return fmt.Errorf("create database seed validation directory: %w", err)
	}
	defer os.RemoveAll(staging)
	path := filepath.Join(staging, "seed.gqlite")
	if err := RestoreArchive(source, path); err != nil {
		return fmt.Errorf("validate database seed archive: %w", err)
	}
	database, err := Open(path)
	if err != nil {
		return fmt.Errorf("open database seed archive: %w", err)
	}
	return database.Close()
}

// Drop closes and removes a named database from the active catalog. Its backing
// store is moved aside instead of deleted, so an operator can recover it if a
// drop was accidental.
func (m *Manager) Drop(name string) error {
	return m.DropWithAliasCascade(name, false)
}

// DropWithAliasCascade drops a database, optionally removing local aliases
// that target it. Remote aliases are independent catalog entries and are not
// affected, matching Neo4j's DROP DATABASE ... CASCADE ALIASES behavior.
func (m *Manager) DropWithAliasCascade(name string, cascadeAliases bool) error {
	return m.DropWithOptions(name, cascadeAliases, "")
}

// DropWithOptions optionally dumps the database before removal or explicitly
// destroys the recoverable tombstone after the catalog commit. DUMP DATA uses
// the manager's dumps directory and the native .gqlb archive format.
func (m *Manager) DropWithOptions(name string, cascadeAliases bool, dataAction string) error {
	name = m.FoldName(name)
	if err := validateDatabaseName(name); err != nil {
		return err
	}
	dataAction = strings.ToUpper(strings.TrimSpace(dataAction))
	if dataAction != "" && dataAction != "DUMP" && dataAction != "DESTROY" {
		return fmt.Errorf("unsupported DROP DATABASE data action %q", dataAction)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d, online := m.dbs[name]
	if !online && !m.offline[name] {
		return fmt.Errorf("database %q does not exist", name)
	}
	var aliasesToDrop, compositeAliasesToDrop []string
	for alias, target := range m.aliases {
		if target == name {
			aliasesToDrop = append(aliasesToDrop, alias)
		}
	}
	for alias, target := range m.compositeAliases {
		if target == name {
			compositeAliasesToDrop = append(compositeAliasesToDrop, alias)
		}
	}
	if !cascadeAliases && len(aliasesToDrop)+len(compositeAliasesToDrop) > 0 {
		return hasAliases("database", name, slices.Concat(aliasesToDrop, compositeAliasesToDrop))
	}
	if dataAction == "DUMP" {
		primaryID := m.topology.Allocations[name]
		primaryIndex := findManagedServer(m.topology, primaryID)
		if primaryIndex < 0 {
			return fmt.Errorf("database %q is allocated to unknown server %q", name, primaryID)
		}
		primary := m.topology.Servers[primaryIndex]
		var err error
		if primary.Local {
			err = m.dumpDatabaseLocked(name, d, online)
		} else {
			err = m.dumpRemoteDatabaseLocked(name, primary)
		}
		if err != nil {
			return err
		}
	}
	if m.topology.Allocations[name] != "" || len(m.topology.Replicas[name]) > 0 {
		serverIDs := append([]string(nil), m.topology.Replicas[name]...)
		sort.Strings(serverIDs)
		serverIDs = append(serverIDs, m.topology.Allocations[name]) // remove the primary last
		seen := map[string]bool{}
		for _, serverID := range serverIDs {
			if serverID == "" || seen[serverID] {
				continue
			}
			seen[serverID] = true
			serverIndex := findManagedServer(m.topology, serverID)
			if serverIndex < 0 {
				return fmt.Errorf("database %q is allocated to unknown server %q", name, serverID)
			}
			server := m.topology.Servers[serverIndex]
			if server.Local {
				continue
			}
			if err := dropManagedServerDatabase(name, server); err != nil {
				return err
			}
		}
	}
	if online {
		if err := d.Close(); err != nil {
			return err
		}
	}
	source, exists, err := m.managedDatabasePath(name)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("database %q does not exist on disk", name)
	}
	backup := filepath.Join(m.root, ".dropped-"+name+"-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if strings.HasSuffix(source, ".gqlite") {
		backup += ".gqlite"
	}
	if name == m.defaultName {
		if err := persistDefaultName(m.root, name, true); err != nil {
			return err
		}
	}
	if err := os.Rename(source, backup); err != nil {
		return err
	}
	if _, quarantined := m.quarantined[name]; quarantined {
		if err := m.setQuarantineLocked(name, nil); err != nil {
			return err
		}
	}
	delete(m.dbs, name)
	delete(m.offline, name)
	delete(m.failed, name)
	delete(m.databaseOptions, name)
	delete(m.defaultLanguages, name)
	for _, alias := range aliasesToDrop {
		delete(m.aliases, alias)
	}
	if err := persistAliases(filepath.Join(m.root, "aliases.json"), m.aliases); err != nil {
		return err
	}
	for _, alias := range compositeAliasesToDrop {
		delete(m.compositeAliases, alias)
		delete(m.compositeAliasProperties, alias)
	}
	if len(compositeAliasesToDrop) > 0 {
		if err := m.persistCompositesLocked(); err != nil {
			return err
		}
	}
	if err := m.persistOfflineLocked(); err != nil {
		return err
	}
	if err := m.persistDatabaseOptionsLocked(m.databaseOptions); err != nil {
		return err
	}
	defaultLanguages, err := json.MarshalIndent(m.defaultLanguages, "", "  ")
	if err != nil {
		return err
	}
	if err := storage.ReplaceFile(filepath.Join(m.root, "default-languages.json"), defaultLanguages); err != nil {
		return err
	}
	nextTopology := cloneTopology(m.topology)
	delete(nextTopology.Allocations, name)
	delete(nextTopology.Replicas, name)
	delete(nextTopology.AccessModes, name)
	if err := m.saveTopologyLocked(nextTopology); err != nil {
		return err
	}
	if dataAction == "DESTROY" {
		if err := os.RemoveAll(backup); err != nil {
			return fmt.Errorf("destroy dropped database data at %q: %w", backup, err)
		}
	}
	return nil
}

func (m *Manager) dumpDatabaseLocked(name string, database *DB, online bool) error {
	temporary := false
	if !online {
		path, exists, err := m.managedDatabasePath(name)
		if err != nil {
			return fmt.Errorf("resolve stopped database %q for dump: %w", name, err)
		}
		if !exists {
			return fmt.Errorf("stopped database %q does not exist on disk", name)
		}
		database, err = Open(path)
		if err != nil {
			return fmt.Errorf("open stopped database %q for dump: %w", name, err)
		}
		temporary = true
	}
	if temporary {
		defer database.Close()
	}
	directory := filepath.Join(m.root, "dumps")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return fmt.Errorf("create database dumps directory: %w", err)
	}
	destination := filepath.Join(directory, name+"-"+time.Now().UTC().Format("20060102T150405.000000000Z")+".gqlb")
	if err := database.BackupArchive(destination); err != nil {
		return fmt.Errorf("dump database %q before drop: %w", name, err)
	}
	return nil
}

// dumpRemoteDatabaseLocked stages a fresh snapshot of a remotely allocated
// primary, including its schema, before writing the same native archive used
// for local databases. It deliberately does not use the manager's local DB
// handle, which may be absent or stale after a remote reallocation.
func (m *Manager) dumpRemoteDatabaseLocked(name string, primary ManagedServer) error {
	staging, err := os.MkdirTemp(m.root, ".dump-stage-")
	if err != nil {
		return fmt.Errorf("create remote database dump staging directory: %w", err)
	}
	defer os.RemoveAll(staging)

	alias, err := managedServerAlias(name, primary)
	if err != nil {
		return fmt.Errorf("database %q primary address: %w", name, err)
	}
	schema, err := snapshotRemoteSchema(alias, name)
	if err != nil {
		return fmt.Errorf("read schema from database %q primary: %w", name, err)
	}
	statements, err := topologySchemaStatements(schema)
	if err != nil {
		return fmt.Errorf("prepare schema for database %q dump: %w", name, err)
	}
	stage, err := Open(filepath.Join(staging, name))
	if err != nil {
		return fmt.Errorf("open staging database for remote dump of %q: %w", name, err)
	}
	stage.databaseName = name
	defer stage.Close()
	for _, statement := range statements {
		if _, err := stage.Query(statement); err != nil {
			return fmt.Errorf("restore schema for remote dump of database %q: %w (statement: %s)", name, err, statement)
		}
	}

	original := m.dbs[name]
	m.dbs[name] = stage
	defer func() { m.dbs[name] = original }()
	if err := m.transferRemoteDatabaseToLocal(name, primary); err != nil {
		return fmt.Errorf("snapshot remote primary for database %q dump: %w", name, err)
	}
	return m.dumpDatabaseLocked(name, stage, true)
}

// ShowAliases reports local aliases, including constituent aliases in composite databases.
func (m *Manager) ShowAliases() *cypher.Result {
	cols := []string{"name", "composite", "database", "location", "url", "credentials", "user", "driver", "defaultLanguage", "properties"}
	res := &cypher.Result{Columns: cols}
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.aliases)+len(m.compositeAliases)+len(m.remoteAliases))
	for name := range m.aliases {
		names = append(names, name)
	}
	for name := range m.compositeAliases {
		names = append(names, name)
	}
	for name := range m.remoteAliases {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		target, composite := m.aliases[name], nullableString(m.compositeOfLocked(name))
		if remote, ok := m.remoteAliases[name]; ok {
			language := any(nil)
			if remote.DefaultLanguage != "" {
				language = "CYPHER " + remote.DefaultLanguage
			}
			credentials := "STORED NATIVE CREDENTIALS"
			if remote.Username == "" {
				credentials = "OIDC CREDENTIAL FORWARDING"
			}
			row := []any{name, composite, remote.Database, "remote", remote.URI, credentials, nullableString(remote.Username), remoteDriverDisplay(remote.Driver), language, cloneAliasProperties(remote.Properties)}
			res.Rows = append(res.Rows, row)
			res.RawRows = append(res.RawRows, row)
			continue
		}
		if target == "" {
			target = m.compositeAliases[name]
		}
		properties := map[string]any{}
		if value, ok := m.compositeAliasProperties[name]; ok {
			properties = cloneAliasProperties(value)
		}
		row := []any{name, composite, target, "local", nil, nil, nil, nil, nil, properties}
		res.Rows = append(res.Rows, row)
		res.RawRows = append(res.RawRows, row)
	}
	return res
}

func persistOffline(path string, offline map[string]bool) error {
	data, err := json.MarshalIndent(offline, "", "  ")
	if err != nil {
		return err
	}
	return storage.ReplaceFile(path, data)
}

func persistAliases(path string, aliases map[string]string) error {
	data, err := json.MarshalIndent(aliases, "", "  ")
	if err != nil {
		return err
	}
	return storage.ReplaceFile(path, data)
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
