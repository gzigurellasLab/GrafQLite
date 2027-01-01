package db

import (
	"os"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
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
