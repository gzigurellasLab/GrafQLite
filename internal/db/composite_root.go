package db

import (
	"maps"

	"os"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// Session returns the database that a session on a name works with. That of a
// composite database is always empty: the data is in its constituents.
func (m *Manager) Session(name string) (*DB, error) {
	if !m.IsCompositeDatabase(name) {
		return m.Get(name)
	}
	name = m.CanonicalName(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.composites[name] {
		return nil, &cypher.GraphNotFoundError{Name: name}
	}
	if m.stoppedComposites[name] {
		return nil, stoppedDatabase(name)
	}
	return m.emptyDatabaseLocked(name)
}

// System returns an empty database, for commands that a database executes but
// that are about the server.
func (m *Manager) System() (*DB, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.emptyDatabaseLocked("system")
}

func (m *Manager) emptyDatabaseLocked(name string) (*DB, error) {
	if root := m.compositeRoots[name]; root != nil {
		return root, nil
	}
	store := &emptyStore{graph: graph.New(), catalogs: map[string][]byte{lookupIndexesCatalogName: []byte("[]")}}
	root, err := openWithBackend(store, store)
	if err != nil {
		return nil, err
	}
	store.opened = true
	root.databaseName = name
	if m.compositeRoots == nil {
		m.compositeRoots = map[string]*DB{}
	}
	m.compositeRoots[name] = root
	return root, nil
}

// emptyStore is the storage of a composite database. It stays empty, except for
// the catalogs that a new database writes when it opens.
type emptyStore struct {
	graph    *graph.Graph
	catalogs map[string][]byte
	opened   bool
}

func storesNoData() error {
	const message = "A composite database stores no data. Select one of its graphs with USE."
	return NewCommandError("Neo.ClientError.Statement.AccessMode", message, nil)
}

func (s *emptyStore) Graph() *graph.Graph              { return s.graph }
func (s *emptyStore) Path() string                     { return "" }
func (s *emptyStore) Snapshot() (uint64, *graph.Graph) { return 0, s.graph }
func (s *emptyStore) CheckIntegrity() error            { return nil }
func (s *emptyStore) Checkpoint() error                { return nil }
func (s *emptyStore) Checkpoints() storage.Checkpoints { return storage.Checkpoints{} }
func (s *emptyStore) Backup(string) error              { return storesNoData() }
func (s *emptyStore) BackupArchive(string) error       { return storesNoData() }
func (s *emptyStore) Close() error                     { return nil }

func (s *emptyStore) CommitTx(_ uint64, changes []storage.Mutation) error {
	if len(changes) == 0 {
		return nil
	}
	return storesNoData()
}

func (s *emptyStore) Load(name string) ([]byte, error) {
	if data, ok := s.catalogs[name]; ok {
		return data, nil
	}
	return nil, os.ErrNotExist
}

func (s *emptyStore) Save(name string, data []byte) error {
	if s.opened {
		return storesNoData()
	}
	s.catalogs[name] = data
	return nil
}

func (s *emptyStore) Remove(string) error { return nil }

// stoppedDatabase is the error for the use of a database after STOP DATABASE.
func stoppedDatabase(name string) error {
	return NewCommandError("Neo.TransientError.General.DatabaseUnavailable", "Database '"+name+"' is unavailable.", gqlstatus.New("08N09", name))
}

// checkStartedLocked returns an error if the database with the name, or the
// composite database that it is a part of, is stopped.
func (m *Manager) checkStartedLocked(name string) error {
	name = m.foldNameLocked(name)
	composite := name
	if !m.composites[name] {
		composite = m.compositeOfLocked(name)
	}
	if m.stoppedComposites[composite] {
		return stoppedDatabase(composite)
	}
	if database := m.resolveNameLocked(name); m.offline[database] {
		return stoppedDatabase(database)
	}
	return nil
}

// IsStopped reports whether a database, or the composite database that it is a
// part of, is stopped.
func (m *Manager) IsStopped(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.checkStartedLocked(name) != nil
}

// setCompositeStopped starts or stops a composite database. Its constituents
// stay as they are. It reports false if the name is not that of one.
func (m *Manager) setCompositeStopped(name string, stopped bool) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.composites[name] {
		return false, nil
	}
	old := m.stoppedComposites
	m.stoppedComposites = maps.Clone(old)
	if m.stoppedComposites == nil {
		m.stoppedComposites = map[string]bool{}
	}
	if delete(m.stoppedComposites, name); stopped {
		m.stoppedComposites[name] = true
	}
	err := m.persistCompositesLocked()
	if err != nil {
		m.stoppedComposites = old
	}
	return true, err
}
