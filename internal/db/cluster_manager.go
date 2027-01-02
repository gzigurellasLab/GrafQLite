package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// In a cluster, all servers have the same catalogs of databases, aliases, and
// servers. They are in a file of their own, which is replicated like a
// database. The package cluster decides which copies a server opens.

// systemFile has the catalogs of a server in a cluster.
const systemFile = "system.gqlite"

// ClusterDatabase says which servers have a copy of a database.
type ClusterDatabase struct {
	// ID names the group of the copies and their files. A new database with
	// the same name has another one.
	ID      string          `json:"id"`
	Members []ClusterMember `json:"members"`
	// LastMember is the highest number that a member has had.
	LastMember uint64 `json:"lastMember"`
	// Formed means that the founder, which is the first member, must not
	// found the group again.
	Formed      bool `json:"formed,omitempty"`
	Primaries   int  `json:"primaries"`
	Secondaries int  `json:"secondaries"`
	// Seed is nil for a database that begins empty, and after the founder has
	// read it.
	Seed *Seed `json:"seed,omitempty"`
	// Replica is nil for a database that takes writes.
	Replica *ReplicaSource `json:"replica,omitempty"`
	// Replaces is the ID that the database had before it was recreated. The
	// servers keep the old copies until they have the new content.
	Replaces string `json:"replaces,omitempty"`
	// Stopped is in another catalog.
	Stopped bool `json:"-"`
}

// ClusterMember is one copy of a database.
type ClusterMember struct {
	// Number is the ID in the group. A copy that is made again has a new one,
	// as it has forgotten what it promised.
	Number  uint64 `json:"number"`
	Server  string `json:"server"`
	Primary bool   `json:"primary"`
}

func (d *ClusterDatabase) clone() *ClusterDatabase {
	next := *d
	next.Members = slices.Clone(d.Members)
	return &next
}

// On returns the member on a server.
func (d *ClusterDatabase) On(server string) (ClusterMember, bool) {
	for _, member := range d.Members {
		if member.Server == server {
			return member, true
		}
	}
	return ClusterMember{}, false
}

// clusterMember is the part of a manager that only servers in a cluster have.
type clusterMember struct {
	server   string
	file     *storage.SingleFileStore
	mayWrite func() error
	wake     chan struct{}
	stop     context.CancelFunc
	changed  func()                // is called after other servers have changed the catalogs
	failure  atomic.Pointer[error] // of readForeignCatalogs
	entries  []*SharedEntry
	started  time.Time
	// view is nil while this server is alone.
	view ClusterView
}

func (c *clusterMember) isLive(server string) bool { return c.view == nil || c.view.Live(server) }

func (c *clusterMember) copyOn(server, id string) (CopyState, bool) {
	if c.view == nil {
		return CopyState{}, false
	}
	return c.view.Copy(server, id)
}

func (c *clusterMember) raftMember(id string) (RaftMember, bool) {
	if c.view == nil {
		return RaftMember{}, false
	}
	return c.view.Member(id)
}

func (c *clusterMember) hasFiles(server, id string) bool {
	return c.view != nil && c.view.HasFiles(server, id)
}

// mayGet tells which servers can get a new copy of a database. One that still
// has an old copy must leave the group of the database before, as the others
// can need it until then.
func (c *clusterMember) mayGet(id string) func(server string) bool {
	return func(server string) bool { return c.isLive(server) && !c.hasFiles(server, id) }
}

func (c *clusterMember) store() clusterStore { return clusterStore{singleFileSchemaStore{c.file}, c} }

func (c *clusterMember) close() error {
	if c.stop != nil {
		c.stop()
	}
	return c.file.Close()
}

// clusterStore is the store of the catalogs. Only the leader may write.
type clusterStore struct {
	singleFileSchemaStore
	cluster *clusterMember
}

func (s clusterStore) check() error {
	if failure := s.cluster.failure.Load(); failure != nil {
		return *failure
	}
	if s.cluster.mayWrite == nil {
		return ErrNotLeader
	}
	return s.cluster.mayWrite()
}

func (s clusterStore) Save(name string, data []byte) error {
	if err := s.check(); err != nil {
		return err
	}
	return lateChange(s.singleFileSchemaStore.Save(name, data))
}

func (s clusterStore) Remove(name string) error {
	if err := s.check(); err != nil {
		return err
	}
	return lateChange(s.singleFileSchemaStore.Remove(name))
}

func (s clusterStore) saveEntries(entries []schemaEntry) (bool, error) {
	if err := s.check(); err != nil {
		return true, err
	}
	return true, lateChange(s.cluster.file.PutMetadataTogether(entries))
}

// lateChange is the error of a change by a new leader that has not read yet
// what the last one wrote.
func lateChange(err error) error {
	if errors.Is(err, storage.ErrConflict) {
		return ErrLeaderChanged
	}
	return err
}

// OpenClusterManager opens the catalogs of a server in a cluster. It opens no
// databases.
func OpenClusterManager(root, server string) (*Manager, error) {
	if err := os.MkdirAll(filepath.Join(root, ".databases"), 0o755); err != nil {
		return nil, err
	}
	file, err := storage.OpenSingleFile(filepath.Join(root, systemFile), 0)
	if err != nil {
		return nil, err
	}
	cluster := &clusterMember{started: time.Now(), server: server, file: file, wake: make(chan struct{}, 1)}
	m := &Manager{root: root, dbs: map[string]*DB{}, failed: map[string]error{}, cluster: cluster}
	m.catalogs = cluster.store()
	if err := m.readCatalogsLocked(); err != nil {
		_ = file.Close()
		return nil, err
	}
	return m, nil
}

// ReplicateCatalogs connects the catalogs with a common log, like
// DB.Replicate. The function changed is called after other servers have changed
// them. It is called before the manager is used.
func (m *Manager) ReplicateCatalogs(propose func(command []byte) (any, error), mayWrite func() error, changed func()) (*Replica, error) {
	c := m.cluster
	c.mayWrite, c.changed = mayWrite, changed
	if c.stop == nil {
		var ctx context.Context
		ctx, c.stop = context.WithCancel(context.Background())
		go follow(ctx, c.wake, m.readForeignCatalogs)
	}
	return &Replica{c.file}, c.file.ReplicateWith("", propose, func(change storage.Foreign) {
		if change.Metadata {
			poke(c.wake)
		}
	})
}

func (m *Manager) readForeignCatalogs() {
	version := m.cluster.file.SchemaVersion()
	m.mu.Lock()
	err := m.readCatalogsLocked()
	m.mu.Unlock()
	for _, entry := range m.cluster.entries {
		if err == nil {
			err = entry.read()
		}
	}
	if err != nil {
		m.cluster.failure.Store(&err)
	} else {
		m.cluster.failure.Store(nil)
		m.cluster.file.SchemaIsRead(version)
	}
	m.cluster.changed()
}

func (m *Manager) readCatalogsLocked() error {
	catalogs, err := loadManagerCatalogs(m.catalogs, m.root)
	if err != nil {
		return err
	}
	topology := topologyCatalog{DefaultPrimariesCount: 1, PropertyShardReplicas: 1, Allocator: "EQUAL_NUMBERS"}
	if err := loadCatalog(m.catalogs, topologyCatalogFile, &topology); err != nil {
		return fmt.Errorf("load the servers and copies of the cluster: %w", err)
	}
	switch {
	case catalogs.defaultName != "":
	case topology.Begun: // by a server without the setting for another name
		catalogs.defaultName = cypher.DefaultDatabaseName
	default:
		catalogs.defaultName = cypher.FirstDatabaseName()
	}
	for i := range topology.Servers {
		topology.Servers[i].Local = topology.Servers[i].ID == m.cluster.server
	}
	m.managerCatalogs, m.topology = catalogs, cloneTopology(topology)
	m.applyClusterOptionsLocked()
	return nil
}

// applyClusterOptionsLocked gives the open copies what the catalogs say.
func (m *Manager) applyClusterOptionsLocked() {
	for name, database := range m.dbs {
		database.readOnlyInCluster.Store(m.topology.readOnly(name))
	}
}

// SetClusterView connects the manager with what the other servers say. It is
// called before the manager is used.
func (m *Manager) SetClusterView(view ClusterView) { m.cluster.view = view }

// InCluster tells whether this is the manager of a server in a cluster.
func (m *Manager) InCluster() bool { return m.cluster != nil }

// CatalogState describes the copy of the catalogs on this server.
func (m *Manager) CatalogState() CopyState {
	return CopyState{Online: true, Version: m.cluster.file.Version(), Started: m.cluster.started}
}

// CatalogVersion returns the number of the last change of the catalogs, and
// whether commands see it already.
func (m *Manager) CatalogVersion() (version uint64, visible bool) {
	return m.cluster.file.Version(), m.cluster.file.SchemaIsCurrent()
}

// ClusterDatabases returns where the databases are.
func (m *Manager) ClusterDatabases() map[string]*ClusterDatabase {
	m.mu.RLock()
	defer m.mu.RUnlock()
	databases := make(map[string]*ClusterDatabase, len(m.topology.Databases))
	for name, database := range m.topology.Databases {
		databases[name] = database.clone()
		databases[name].Stopped = m.offline[name]
	}
	return databases
}

func newCopyID() string { return uuid.NewString() }

// copyPath returns the file of a copy.
func (m *Manager) copyPath(id string) string {
	return filepath.Join(m.root, ".databases", id+".gqlite")
}

// OpenCopy opens the copy of a database on this server. Queries find it after
// ShowCopy.
func (m *Manager) OpenCopy(id string) (*DB, error) {
	database, err := OpenSingleFile(m.copyPath(id))
	if err == nil {
		database.group = id
	}
	return database, err
}

// ShowCopy lets queries use a copy, or another one than before.
func (m *Manager) ShowCopy(name string, database *DB) {
	m.mu.Lock()
	defer m.mu.Unlock()
	database.databaseName = name
	m.dbs[name] = database
	m.applyClusterOptionsLocked()
}

// HideCopy ends what ShowCopy began. The caller closes the database.
func (m *Manager) HideCopy(name string, database *DB) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dbs[name] == database {
		delete(m.dbs, name)
	}
}

// RemoveCopy deletes the file of a closed copy.
func (m *Manager) RemoveCopy(id string) error {
	return errors.Join(storage.RemoveFile(m.copyPath(id)), storage.RemoveLog(m.copyPath(id)))
}

// LeaveCatalogGroup makes the catalogs of a server independent of the group
// that has replicated them. They keep the servers and databases. The manager
// has to be closed afterwards.
func (m *Manager) LeaveCatalogGroup() error {
	if err := m.cluster.file.ForgetReplication(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.readCatalogsLocked(); err != nil {
		return err
	}
	next := cloneTopology(m.topology)
	next.System = nil
	m.catalogs = singleFileSchemaStore{m.cluster.file}
	return m.saveTopologyLocked(next)
}

// ClusterCatalogs returns the file with the catalogs of a server in a cluster.
func ClusterCatalogs(root string) string { return filepath.Join(root, systemFile) }

// RemoveClusterCatalogs removes the catalogs of a server that is stopped.
func RemoveClusterCatalogs(root string) error { return storage.RemoveFile(ClusterCatalogs(root)) }

// ReleaseCopy makes the copy of a database that is not open independent of the
// cluster, and gives it another name.
func (m *Manager) ReleaseCopy(id, path string) error {
	file, err := storage.OpenSingleFile(m.copyPath(id), 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.ForgetReplication(), file.Close()); err != nil {
		return err
	}
	return storage.MoveFile(m.copyPath(id), path)
}
