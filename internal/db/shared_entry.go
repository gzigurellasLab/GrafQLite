package db

import (
	"errors"
	"os"
)

// SharedEntry is an entry of the catalogs of a cluster that belongs to another
// package. It is used for the users.
type SharedEntry struct {
	name    string
	cluster *clusterMember
	read    func() error
	initial func() ([]byte, error)
}

// ShareEntry adds an entry to the catalogs, or returns nil without a cluster.
// The function read is called when another server has changed the entry, and
// initial gives its content in a new cluster. It is called before the manager
// is used.
func (m *Manager) ShareEntry(name string, read func() error, initial func() ([]byte, error)) *SharedEntry {
	if m.cluster == nil {
		return nil
	}
	e := &SharedEntry{name: name, cluster: m.cluster, read: read, initial: initial}
	m.cluster.entries = append(m.cluster.entries, e)
	return e
}

// Load returns os.ErrNotExist if the cluster does not have the entry yet.
func (e *SharedEntry) Load() ([]byte, error) {
	return singleFileSchemaStore{e.cluster.file}.Load(e.name)
}

// Save changes the entry on all servers. Only the leader can do that.
func (e *SharedEntry) Save(data []byte) error {
	return e.cluster.store().Save(e.name, data)
}

// SaveInitialEntries gives a new cluster the entries that it does not have yet.
func (m *Manager) SaveInitialEntries() error {
	for _, e := range m.cluster.entries {
		if _, err := e.Load(); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			continue
		}
		data, err := e.initial()
		if err != nil {
			return err
		}
		if data == nil {
			continue
		}
		if err := e.Save(data); err != nil {
			return err
		}
	}
	return nil
}

// SharedEntry returns the content of an entry of the catalogs, or os.ErrNotExist
// without a cluster and if the cluster does not have it.
func (m *Manager) SharedEntry(name string) ([]byte, error) {
	if m.cluster == nil {
		return nil, os.ErrNotExist
	}
	return (&SharedEntry{name: name, cluster: m.cluster}).Load()
}
