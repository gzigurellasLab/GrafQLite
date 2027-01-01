package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// The functions in this file turn the directory of a server on its own into
// the one of a server in a cluster. The caller notes what it has begun.

// standaloneCatalogs are the files of a server on its own. Those of a cluster
// have the same content.
var standaloneCatalogs = []string{
	aliasesCatalog, compositesCatalog, offlineCatalog, defaultDatabaseCatalog, defaultLanguagesCatalog, databaseOptionsCatalog,
	quarantineCatalog, databaseLifecycleCatalogFile, remoteAliasesFile, remoteAliasKeyFile, "auth.json",
}

// clusterDirectories are for a cluster. A server of an old version can have a
// database there.
var clusterDirectories = []string{"cluster", "standalone", "unbound"}

func isClusterDirectory(root, name string) bool {
	return slices.Contains(clusterDirectories, name) && checkExists(filepath.Join(root, name)) != nil
}

// IsStandalone tells whether a directory has the databases of a server on its
// own.
func IsStandalone(root string) bool {
	if _, err := os.Stat(filepath.Join(root, topologyCatalogFile)); err == nil {
		return true
	}
	native, _ := filepath.Glob(filepath.Join(root, ".databases", "*.gqlite"))
	old, _ := filepath.Glob(filepath.Join(root, "*", "wal"))
	return len(native)+len(old) != 0
}

// ReadStandalone returns the catalogs for a cluster that begins with a server
// and its databases, and the names of these by the IDs of their copies. It
// changes nothing.
func ReadStandalone(root string, server ManagedServer) (names map[string]string, catalogs []storage.MetadataEntry, err error) {
	m, err := openManagerAt(root)
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, m.Close()) }()
	if len(m.topology.Servers) != 1 {
		return nil, nil, errors.New("this server manages other servers. Remove them with DROP SERVER before it becomes one of a cluster")
	}
	for name := range m.failed {
		return nil, nil, fmt.Errorf("the database %q cannot be opened. Drop or restore it before the server becomes one of a cluster", name)
	}
	for name := range m.quarantined {
		return nil, nil, fmt.Errorf("the database %q is in quarantine. Use dbms.unquarantineDatabase before the server becomes one of a cluster", name)
	}
	for _, name := range clusterDirectories {
		if database := m.dbs[name]; database != nil && filepath.Dir(database.Path()) == filepath.Clean(root) {
			return nil, nil, fmt.Errorf("the cluster needs the directory of the database %q. Use gql convert to make a single file of it", name)
		}
	}
	next := cloneTopology(m.topology)
	server.State = "Enabled"
	next.Servers, next.Allocations, next.Replicas = []ManagedServer{server}, map[string]string{}, map[string][]string{}
	next.InitialServers, next.Begun = 1, true
	names = map[string]string{}
	for _, name := range m.namesLocked() {
		id := newCopyID()
		names[id] = name
		next.Databases[name] = &ClusterDatabase{
			ID: id, Members: []ClusterMember{{Number: 1, Server: server.ID, Primary: true}}, LastMember: 1, Primaries: 1,
		}
	}
	for _, name := range standaloneCatalogs {
		data, err := m.catalogs.Load(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		catalogs = append(catalogs, storage.MetadataEntry{Name: name, Data: data})
	}
	collected := &collectedEntries{}
	if err := persistTopology(collected, root, next); err != nil {
		return nil, nil, err
	}
	return names, append(catalogs, collected.entries...), nil
}

// WriteClusterCatalogs writes all catalogs of a server, or none.
func WriteClusterCatalogs(root string, catalogs []storage.MetadataEntry) error {
	if err := RemoveClusterCatalogs(root); err != nil {
		return err
	}
	file, err := storage.OpenSingleFile(ClusterCatalogs(root), 0)
	if err != nil {
		return err
	}
	return errors.Join(file.PutMetadataTogether(catalogs), file.Close())
}

// HasClusterCatalogs tells whether WriteClusterCatalogs has succeeded.
func HasClusterCatalogs(root string) (bool, error) {
	if _, err := os.Stat(ClusterCatalogs(root)); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	file, err := storage.OpenSingleFile(ClusterCatalogs(root), 0)
	if err != nil {
		return false, err
	}
	_, err = singleFileSchemaStore{file}.Load(topologyCatalogFile)
	if errors.Is(err, os.ErrNotExist) {
		return false, file.Close()
	}
	return err == nil, errors.Join(err, file.Close())
}

// ImportCopy gives the file of a database the name of a copy. It converts a
// database that has a directory. A second call does nothing.
func ImportCopy(root, name, id string) error {
	directory := filepath.Join(root, ".databases")
	target := filepath.Join(directory, id+".gqlite")
	if _, err := os.Stat(target); err == nil {
		return nil
	}
	source := filepath.Join(directory, name+".gqlite")
	if _, err := os.Stat(source); err == nil {
		return storage.MoveFile(source, target)
	}
	if _, err := os.Stat(filepath.Join(root, name)); errors.Is(err, os.ErrNotExist) {
		return nil // it was never opened
	}
	temporary := filepath.Join(directory, id+".import.gqlite")
	if err := storage.RemoveFile(temporary); err != nil {
		return err
	}
	if err := Convert(filepath.Join(root, name), temporary); err != nil {
		return fmt.Errorf("convert database %q: %w", name, err)
	}
	return storage.MoveFile(temporary, target)
}

// PutStandaloneAside moves what a cluster does not use to the directory
// standalone.
func PutStandaloneAside(root string, names []string) error {
	directory := filepath.Join(root, "standalone")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	move := slices.Concat(standaloneCatalogs, []string{topologyMoveFile, topologyCatalogFile})
	for _, name := range names { // the directories of old databases
		if !strings.HasPrefix(name, ".") && !slices.Contains(move, name) {
			move = append([]string{name}, move...)
		}
	}
	for _, name := range move { // the last one tells that there is something to import
		err := storage.MoveFile(filepath.Join(root, name), filepath.Join(directory, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
